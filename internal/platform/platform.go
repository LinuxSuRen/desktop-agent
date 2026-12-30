// Package platform controls the local interactive desktop, never a remote shell.
package platform

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image/jpeg"
	"image/png"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const (
	maxJPEG   = 8 << 20
	maxPNG    = 64 << 20
	maxPixels = 20_000_000
)

// Supported checks local prerequisites, not permissions or desktop policy.
func Supported(feature string) bool {
	name, _ := command(feature, "")
	if name == "" {
		return false
	}
	_, err := exec.LookPath(name)
	return err == nil
}

// Lock requests a session lock. Completion may be asynchronous.
func Lock(ctx context.Context) error { _, err := run(ctx, "lock", ""); return err }

// Wake requests display power only, never session unlock.
func Wake(ctx context.Context) error { _, err := run(ctx, "wake", ""); return err }

// Unlock executes the locally configured unlock integration. Operating
// systems intentionally do not expose a portable passwordless unlock API, so
// the agent only enables this capability when the signed-in user explicitly
// provides a trusted local command through DESKTOP_AGENT_UNLOCK_COMMAND.
func Unlock(ctx context.Context) error { _, err := run(ctx, "unlock", ""); return err }

// Locked reports the session's lock indication; callers must check the error.
func Locked(ctx context.Context) (bool, error) {
	value, err := run(ctx, "locked", "")
	if err != nil {
		return false, err
	}
	return parseState(value)
}

func parseState(value string) (bool, error) {
	switch strings.TrimSpace(value) {
	case "yes", "true":
		return true, nil
	case "no", "false":
		return false, nil
	default:
		return false, errors.New("unknown desktop lock state")
	}
}

func run(ctx context.Context, feature, path string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	name, args := command(feature, path)
	if name == "" {
		return "", fmt.Errorf("%s: %w", feature, errors.ErrUnsupported)
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.WaitDelay = time.Second
	if path != "" {
		cmd.Env = append(os.Environ(), "DESKTOP_CAPTURE_PATH="+path)
	}
	var output limitedBuffer
	output.limit = 4096
	cmd.Stdout = &output
	err := cmd.Run()
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if errors.Is(err, exec.ErrNotFound) || errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("%s: %w", feature, errors.ErrUnsupported)
	}
	if err != nil {
		return "", fmt.Errorf("%s: %w", feature, err)
	}
	return output.buf.String(), nil
}

type limitedBuffer struct {
	buf   bytes.Buffer
	limit int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if len(p) > b.limit-b.buf.Len() {
		return 0, errors.New("desktop output too large")
	}
	return b.buf.Write(p)
}

// Screenshot captures a single frame within the protocol's JPEG size limit.
func Screenshot(ctx context.Context) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp("", "desktop-agent-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "frame.png")
	if _, err = run(ctx, "screenshot", path); err != nil {
		return nil, err
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return encodeFrame(ctx, file)
}

func encodeFrame(ctx context.Context, file io.ReadSeeker) ([]byte, error) {
	cfg, err := png.DecodeConfig(file)
	if err != nil {
		return nil, err
	}
	if cfg.Height <= 0 || cfg.Width <= 0 || cfg.Width > maxPixels/cfg.Height {
		return nil, errors.New("desktop frame too large")
	}
	if _, err = file.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	img, err := png.Decode(io.LimitReader(file, maxPNG))
	if err != nil {
		return nil, err
	}
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	dst := limitedBuffer{limit: maxJPEG}
	if err = jpeg.Encode(&dst, img, &jpeg.Options{Quality: 85}); err != nil {
		return nil, err
	}
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	return dst.buf.Bytes(), nil
}
