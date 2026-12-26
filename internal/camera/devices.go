package camera

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// List returns opaque camera IDs for use with Subscribe.
func List(ctx context.Context) ([]string, error) {
	devices, err := enumerate(ctx)
	return slices.Sorted(maps.Keys(devices)), err
}

// Map opaque IDs to trusted local FFmpeg selectors, never to caller input.
func enumerate(ctx context.Context) (map[string]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var args []string
	switch runtime.GOOS {
	case "linux":
		args = []string{"-sources", "v4l2"}
	case "darwin":
		args = []string{"-f", "avfoundation", "-list_devices", "true", "-i", ""}
	case "windows":
		args = []string{"-f", "dshow", "-list_devices", "true", "-i", "dummy"}
	default:
		return nil, errors.New("camera: unsupported platform")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "ffmpeg", append([]string{"-hide_banner", "-nostdin"}, args...)...).CombinedOutput()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	// dshow and avfoundation deliberately exit non-zero after listing devices.
	var exit *exec.ExitError
	if err != nil && (!errors.As(err, &exit) || runtime.GOOS == "linux") {
		return nil, fmt.Errorf("camera: enumerate: %w", err)
	}
	ids, ok := parseList(runtime.GOOS, string(out))
	if !ok {
		return nil, errors.New("camera: unrecognized ffmpeg device list")
	}
	if runtime.GOOS == "linux" {
		maps.DeleteFunc(ids, func(id, _ string) bool { return !videoNode(id) })
	}
	return ids, nil
}

var (
	linuxNode   = regexp.MustCompile(`^(/dev/video[0-9]+)\s+\[`)
	macCamera   = regexp.MustCompile(`^\[([0-9]+)\]\s+(.+)$`)
	macReserved = regexp.MustCompile(`(?i)^(?:[+-]?[0-9]|default|none|capture screen)`)
	winCamera   = regexp.MustCompile(`^"([^":\x00]+)"(?:\s+\((video|audio|video, audio|audio, video)\))?$`)
)

func videoNode(id string) bool {
	info, err := os.Lstat(id)
	if err != nil || info.Mode()&os.ModeCharDevice == 0 {
		return false
	}
	// UVC also exports metadata nodes; only select primary video endpoints.
	index, err := os.ReadFile("/sys/class/video4linux/" + strings.TrimPrefix(id, "/dev/") + "/index")
	return err == nil && strings.TrimSpace(string(index)) == "0"
}

func parseList(platform, output string) (map[string]string, bool) {
	ids := make(map[string]string)
	seen := make(map[string]bool)
	var video, recognized bool
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "[") && !macCamera.MatchString(line) {
			_, line, _ = strings.Cut(line, "] ")
			line = strings.TrimSpace(line)
		}
		var id, selector string
		switch platform {
		case "linux":
			if strings.HasPrefix(line, "Auto-detected sources for video4linux2") || strings.HasPrefix(line, "Auto-detected sources for v4l2") {
				recognized = true
			}
			if m := linuxNode.FindStringSubmatch(line); m != nil {
				id = m[1]
			}
		case "darwin":
			if line == "AVFoundation video devices:" {
				video, recognized = true, true
			} else if line == "AVFoundation audio devices:" {
				video = false
			}
			if m := macCamera.FindStringSubmatch(line); video && m != nil {
				// AVFoundation includes screens after cameras in the same index
				// space. An unplug between discovery and open can shift indices.
				name, _, _ := strings.Cut(m[2], " [uid:")
				name, _, _ = strings.Cut(name, " [serial:")
				name = strings.TrimSpace(name)
				if name == "" || macReserved.MatchString(name) || strings.ContainsAny(name, ":\x00") {
					continue
				}
				id, selector = m[1], name
			}
		case "windows":
			switch {
			case strings.HasPrefix(line, "DirectShow video devices"):
				video, recognized = true, true
			case strings.HasPrefix(line, "DirectShow audio devices"):
				video = false
			case strings.HasPrefix(line, "Could not enumerate video devices"):
				recognized = true
			}
			if m := winCamera.FindStringSubmatch(line); m != nil {
				if m[2] != "" {
					recognized = true
				}
				if (m[2] == "" && video) || strings.Contains(m[2], "video") {
					id = m[1]
				}
			}
		}
		if id != "" && utf8.ValidString(id) && utf8.ValidString(selector) {
			if selector == "" {
				selector = id
			}
			// Name-based inputs cannot distinguish identically named devices.
			if seen[selector] {
				continue
			}
			seen[selector] = true
			ids[id] = selector
			recognized = true
		}
	}
	return ids, recognized
}
