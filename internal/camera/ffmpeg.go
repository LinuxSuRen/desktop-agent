package camera

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"mime/multipart"
	"os/exec"
	"runtime"
	"strconv"
)

const maxJPEG = 8 << 20

func input(platform, id string) []string {
	switch platform {
	case "darwin":
		return []string{"-f", "avfoundation", "-framerate", "30", "-i", id + ":none"}
	case "windows":
		return []string{"-f", "dshow", "-i", "video=" + id}
	default:
		return []string{"-f", "v4l2", "-i", id}
	}
}

func startFFmpeg(ctx context.Context, id string) (pump, error) {
	args := []string{"-nostdin", "-hide_banner", "-loglevel", "error"}
	args = append(args, input(runtime.GOOS, id)...)
	return startCapture(ctx, args)
}

func startCapture(ctx context.Context, args []string) (pump, error) {
	args = append(args, "-an", "-c:v", "mjpeg", "-threads", "1", "-f", "mpjpeg", "pipe:1")
	cmd := exec.CommandContext(ctx, "ffmpeg", args...)
	var stderr errorTail
	cmd.Stderr = &stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err = cmd.Start(); err != nil {
		return nil, err
	}
	return func(publish func([]byte)) {
		readErr := readFrames(out, publish)
		if readErr != nil {
			_ = cmd.Process.Kill()
		}
		waitErr := cmd.Wait()
		if ctx.Err() == nil {
			slog.Warn("camera capture ended", "read", readErr, "exit", waitErr, "stderr", string(stderr))
		}
	}, nil
}

// mpjpeg carries explicit lengths; never scan JPEG metadata for end markers.
func readFrames(src io.Reader, publish func([]byte)) error {
	r := multipart.NewReader(src, "ffmpeg")
	for {
		p, err := r.NextPart()
		if err != nil {
			return err
		}
		size, err := strconv.Atoi(p.Header.Get("Content-Length"))
		if err != nil || size < 4 || size > maxJPEG {
			return errors.New("camera: invalid JPEG size")
		}
		frame := make([]byte, size)
		if _, err = io.ReadFull(p, frame); err != nil {
			return err
		}
		if !bytes.HasPrefix(frame, []byte{0xff, 0xd8}) || !bytes.HasSuffix(frame, []byte{0xff, 0xd9}) {
			return errors.New("camera: invalid JPEG markers")
		}
		publish(frame)
	}
}

type errorTail []byte

func (t *errorTail) Write(p []byte) (int, error) {
	*t = append(*t, p...)
	if len(*t) > 512 {
		*t = (*t)[len(*t)-512:]
	}
	return len(p), nil
}
