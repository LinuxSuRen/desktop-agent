package platform

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestDesktopCommands(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	t.Setenv("DISPLAY", ":1")
	t.Setenv("XDG_SESSION_ID", "c2")
	t.Setenv("WAYLAND_DISPLAY", "")
	t.Setenv("XDG_SESSION_TYPE", "x11")
	if Supported("lock") || !errors.Is(Lock(t.Context()), errors.ErrUnsupported) {
		t.Fatal("missing loginctl")
	}
	fake := func(name, script string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+script), 0700); err != nil {
			t.Fatal(err)
		}
	}
	fake("loginctl", `case "$*" in
 'lock-session -- c2') exit 0;;
 'show-session -p LockedHint --value -- c2') echo yes;;
 *) exit 1;; esac`)
	fake("xset", `[ "$*" = 'dpms force on' ]`)
	if !Supported("lock") || Lock(t.Context()) != nil || Wake(t.Context()) != nil {
		t.Fatal("desktop request failed")
	}
	if locked, err := Locked(t.Context()); err != nil || !locked {
		t.Fatalf("state %v %v", locked, err)
	}
	fake("loginctl", "exit 1")
	if _, err := Locked(t.Context()); err == nil {
		t.Fatal("ignored failure")
	}
	fake("loginctl", "exec /bin/sleep 15")
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if err := Lock(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("deadline: %v", err)
	}
	t.Setenv("WAYLAND_DISPLAY", "wayland-0")
	if Supported("wake") || !errors.Is(Wake(t.Context()), errors.ErrUnsupported) {
		t.Fatal("Xwayland cannot control DPMS")
	}
}
