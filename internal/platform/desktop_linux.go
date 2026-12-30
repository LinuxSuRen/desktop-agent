package platform

import (
	"os"
	"os/exec"
)

func command(feature, path string) (string, []string) {
	wayland := os.Getenv("WAYLAND_DISPLAY") != "" || os.Getenv("XDG_SESSION_TYPE") == "wayland"
	x11 := os.Getenv("DISPLAY") != "" && !wayland
	if !x11 && !wayland {
		return "", nil
	}
	id := os.Getenv("XDG_SESSION_ID")
	if id == "" {
		id = "auto"
	}
	switch feature {
	case "lock":
		return "loginctl", []string{"lock-session", "--", id}
	case "locked":
		return "loginctl", []string{"show-session", "-p", "LockedHint", "--value", "--", id}
	case "wake":
		if x11 {
			return "xset", []string{"dpms", "force", "on"}
		}
	case "unlock":
		if command := os.Getenv("DESKTOP_AGENT_UNLOCK_COMMAND"); command != "" {
			return "/bin/sh", []string{"-c", command}
		}
	case "screenshot":
		if _, err := exec.LookPath("gnome-screenshot"); err == nil {
			return "gnome-screenshot", []string{"-f", path}
		}
		if wayland {
			return "grim", []string{path}
		}
		return "scrot", []string{path}
	}
	return "", nil
}
