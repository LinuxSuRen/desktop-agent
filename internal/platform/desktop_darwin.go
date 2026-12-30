package platform

import "os"

// CGSession omits the lock key when the console is unlocked.
const stateScript = `ObjC.import('CoreGraphics');
const s = ObjC.deepUnwrap($.CGSessionCopyCurrentDictionary());
if (!s || !(s.kCGSSessionOnConsoleKey || s.kCGSessionOnConsoleKey) ||
    !(s.kCGSSessionLoginDoneKey || s.kCGSessionLoginDoneKey)) throw Error('No console session');
String(s.CGSSessionScreenIsLocked === undefined ? false : s.CGSSessionScreenIsLocked);`

func command(feature, path string) (string, []string) {
	switch feature {
	case "lock":
		return "/usr/bin/osascript", []string{"-e", `tell application "System Events" to keystroke "q" using {control down, command down}`}
	case "wake":
		return "/usr/bin/pmset", []string{"touch"}
	case "unlock":
		if command := os.Getenv("DESKTOP_AGENT_UNLOCK_COMMAND"); command != "" {
			return "/bin/sh", []string{"-c", command}
		}
	case "locked":
		return "/usr/bin/osascript", []string{"-l", "JavaScript", "-e", stateScript}
	case "screenshot":
		return "/usr/sbin/screencapture", []string{"-x", "-m", "-t", "png", path}
	}
	return "", nil
}
