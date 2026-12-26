package platform

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/jpeg"
	"image/png"
	"testing"
)

func TestState(t *testing.T) {
	for input, want := range map[string]bool{"yes\n": true, "no": false, "true\r\n": true, "false": false} {
		if got, err := parseState(input); err != nil || got != want {
			t.Errorf("%q: %v %v", input, got, err)
		}
	}
	for _, input := range []string{"", "unknown", "no\nyes"} {
		if _, err := parseState(input); err == nil {
			t.Errorf("accepted %q", input)
		}
	}
}

func TestCanceled(t *testing.T) {
	if Supported("camera") || Supported("unknown") {
		t.Fatal("unexpected desktop feature")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, stateErr := Locked(ctx)
	_, imageErr := Screenshot(ctx)
	for _, err := range []error{Lock(ctx), Wake(ctx), stateErr, imageErr} {
		if !errors.Is(err, context.Canceled) {
			t.Errorf("got %v", err)
		}
	}
}

func TestFrame(t *testing.T) {
	var src bytes.Buffer
	if err := png.Encode(&src, image.NewRGBA(image.Rect(0, 0, 12, 8))); err != nil {
		t.Fatal(err)
	}
	data, err := encodeFrame(t.Context(), bytes.NewReader(src.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	img, err := jpeg.Decode(bytes.NewReader(data))
	if err != nil || img.Bounds() != image.Rect(0, 0, 12, 8) {
		t.Fatalf("bad JPEG: %v", err)
	}
	if _, err = encodeFrame(t.Context(), bytes.NewReader(src.Bytes()[:20])); err == nil {
		t.Fatal("accepted truncated image")
	}
	dst := limitedBuffer{limit: 3}
	if _, err = dst.Write([]byte("abcd")); err == nil || dst.buf.Len() != 0 {
		t.Fatal("output limit ignored")
	}
}
