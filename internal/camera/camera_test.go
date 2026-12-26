package camera

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image/jpeg"
	"maps"
	"os/exec"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestParseList(t *testing.T) {
	for _, test := range []struct {
		platform, out string
		want          []string
	}{
		{"linux", `Auto-detected sources for video4linux2,v4l2:
 /dev/video0 [USB Camera] (none)
 /dev/video0/../../file [bad]
 /etc/passwd [bad]`, []string{"/dev/video0"}},
		{"darwin", `[AVFoundation indev @ xyz] AVFoundation video devices:
[AVFoundation indev @ xyz] [0] Webcam [uid:abc]
[AVFoundation indev @ xyz] [1] Capture screen 0
[2] 1:screen
[3] +2 webcam
[4] default
[5] 4K Cam
[6] Webcam [uid:another]
[AVFoundation indev @ xyz] AVFoundation audio devices:
[AVFoundation indev @ xyz] [2] Mic`, []string{"0"}},
		{"windows", `[dshow @ xyz] DirectShow video devices (some may be both video and audio devices)
[dshow @ xyz]  "摄像头"
[dshow @ xyz] Alternative name "@device_xyz"
[dshow @ xyz] DirectShow audio devices
[dshow @ xyz] "Mic"`, []string{"摄像头"}},
		{"windows", `[dshow @ xyz] "Cam (USB)" (video)
[dshow @ xyz] "Cam (USB)" (video)
[dshow @ xyz] "HD" (video, audio)
[dshow @ xyz] "Bad:audio=Mic" (video)
[dshow @ xyz] "Mic" (audio)`, []string{"Cam (USB)", "HD"}},
	} {
		got, ok := parseList(test.platform, test.out)
		if !ok || !slices.Equal(slices.Sorted(maps.Keys(got)), test.want) {
			t.Errorf("%s: %q, recognized %v", test.platform, got, ok)
		}
		if test.platform == "darwin" && got["0"] != "Webcam" {
			t.Fatalf("unsafe selector: %q", got)
		}
	}
	if _, ok := parseList("windows", "Unknown input format: dshow"); ok {
		t.Fatal("accepted invalid backend")
	}
}

func TestSharing(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var starts atomic.Int32
	send := make(chan byte)
	stopped := make(chan struct{}, 2)
	r := registry{active: make(map[string]*capture)}
	r.list = func(context.Context) (map[string]string, error) { return map[string]string{"cam": "Webcam"}, nil }
	r.start = func(lifetime context.Context, id string) (pump, error) {
		if id != "Webcam" {
			t.Fatalf("selector %q", id)
		}
		starts.Add(1)
		return func(publish func([]byte)) {
			defer func() { stopped <- struct{}{} }()
			for {
				select {
				case b := <-send:
					publish([]byte{b})
				case <-lifetime.Done():
					return
				}
			}
		}, nil
	}
	for _, id := range []string{"", "/etc/passwd", "/dev/video0", "cam:audio=mic", "-i", "cam\x00"} {
		if _, err := r.subscribe(ctx, id); !errors.Is(err, ErrNotFound) {
			t.Fatalf("id %q: %v", id, err)
		}
	}
	subscribe := func(ctx context.Context) <-chan []byte {
		ch, err := r.subscribe(ctx, "cam")
		if err != nil {
			t.Fatal(err)
		}
		return ch
	}
	first, leave := context.WithCancel(ctx)
	defer leave()
	a, b := subscribe(first), subscribe(ctx)
	if starts.Load() != 1 {
		t.Fatal("capture not shared")
	}
	recv := func(ch <-chan []byte) []byte {
		select {
		case frame := <-ch:
			return frame
		case <-ctx.Done():
			t.Fatal("receive timeout")
			return nil
		}
	}
	for i := byte(1); i <= 4; i++ {
		select {
		case send <- i:
		case <-ctx.Done():
			t.Fatal("send timeout")
		}
		if !bytes.Equal(recv(a), []byte{i}) {
			t.Fatal("fast subscriber missed frame")
		}
	}
	if !bytes.Equal(recv(b), []byte{4}) {
		t.Fatal("slow subscriber retained stale frame")
	}
	leave()
	if recv(a) != nil {
		t.Fatal("first channel still open")
	}
	select {
	case send <- 5:
	case <-ctx.Done():
		t.Fatal("capture terminated prematurely")
	}
	if !bytes.Equal(recv(b), []byte{5}) {
		t.Fatal("remaining subscriber missed frame")
	}
	cancel()
	select {
	case <-stopped:
	case <-time.After(time.Second):
		t.Fatal("capture not released")
	}
}

func TestReopenAfterUnexpectedExit(t *testing.T) {
	r := registry{active: make(map[string]*capture)}
	r.list = func(context.Context) (map[string]string, error) { return map[string]string{"cam": "Webcam"}, nil }
	var starts int
	r.start = func(context.Context, string) (pump, error) {
		starts++
		return func(func([]byte)) {}, nil
	}
	for range 2 {
		ch, err := r.subscribe(t.Context(), "cam")
		if err != nil {
			t.Fatal(err)
		}
		select {
		case _, ok := <-ch:
			if ok {
				t.Fatal("expected closed channel")
			}
		case <-time.After(time.Second):
			t.Fatal("failed capture did not close channel")
		}
	}
	if starts != 2 {
		t.Fatalf("started %d captures", starts)
	}
}

func TestReadFrames(t *testing.T) {
	for _, size := range []int{-1, 3, 4, maxJPEG, maxJPEG + 1} {
		var src bytes.Buffer
		fmt.Fprintf(&src, "--ffmpeg\r\nContent-length: %d\r\n\r\n", size)
		valid := size >= 4 && size <= maxJPEG
		if valid {
			src.Write([]byte{255, 216})
			src.Write(make([]byte, size-4))
			src.Write([]byte{255, 217})
		}
		src.WriteString("\r\n--ffmpeg--\r\n")
		got := false
		readFrames(&src, func(frame []byte) { got = len(frame) == size })
		if got != valid {
			t.Fatalf("size %d: dispatched %v", size, got)
		}
	}
	for _, data := range []string{"xx", "abcd"} {
		readFrames(strings.NewReader("--ffmpeg\r\nContent-Length: 4\r\n\r\n"+data), func([]byte) { t.Fatal("invalid frame dispatched") })
	}
}

func TestFFmpegSynthetic(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	run, err := startCapture(ctx, []string{"-nostdin", "-v", "error", "-f", "lavfi", "-i", "color=size=32x32"})
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	run(func(frame []byte) {
		if _, err := jpeg.Decode(bytes.NewReader(frame)); err != nil {
			t.Error(err)
		}
		count++
		if count == 2 {
			cancel()
		}
	})
	if count < 2 {
		t.Fatalf("got %d synthetic frames", count)
	}
}
