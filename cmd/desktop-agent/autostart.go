package main

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// Only the explicit local autostart command calls this. An empty path disables
// the per-user entry. Never install a privileged service or copy credentials.
func autostart(config string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if runtime.GOOS == "windows" {
		const key = `HKCU\Software\Microsoft\Windows\CurrentVersion\Run`
		args := []string{"delete", key, "/v", "DesktopAgentFleet", "/f"}
		if config != "" {
			line := fmt.Sprintf(`"%s" start --config "%s"`, exe, config)
			if strings.ContainsAny(exe+config, "\"\r\n") || len(line) > 260 {
				return errors.New("invalid or too long Windows login command")
			}
			args = []string{"add", key, "/v", "DesktopAgentFleet", "/t", "REG_SZ", "/d", line, "/f"}
		}
		return exec.Command("reg.exe", args...).Run()
	}
	var path string
	switch runtime.GOOS {
	case "linux":
		dir, err := os.UserConfigDir()
		if err != nil {
			return err
		}
		path = filepath.Join(dir, "autostart", "desktop-agent-fleet.desktop")
	case "darwin":
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		path = filepath.Join(home, "Library", "LaunchAgents", "io.github.linuxsuren.desktop-agent.plist")
	default:
		return errors.ErrUnsupported
	}
	if config == "" {
		err := os.Remove(path)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	data, err := loginEntry(runtime.GOOS, exe, config)
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err = os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".desktop-agent-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.WriteString(data)
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), path)
}

func loginEntry(platform, exe, config string) (string, error) {
	if strings.ContainsAny(exe+config, "\r\n\t") {
		return "", errors.New("unsupported login path")
	}
	if platform == "darwin" {
		var args bytes.Buffer
		for _, value := range []string{exe, "start", "--config", config} {
			args.WriteString("<string>")
			if err := xml.EscapeText(&args, []byte(value)); err != nil {
				return "", err
			}
			args.WriteString("</string>")
		}
		return `<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
<key>Label</key><string>io.github.linuxsuren.desktop-agent</string>
<key>EnvironmentVariables</key><dict><key>PATH</key><string>/usr/bin:/bin:/usr/sbin:/sbin:/opt/homebrew/bin:/usr/local/bin</string></dict>
<key>ProgramArguments</key><array>` + args.String() + `</array>
<key>RunAtLoad</key><true/>
</dict></plist>
`, nil
	}
	// Desktop Entry Exec has both string escapes and command-line quoting.
	quote := strings.NewReplacer(`\`, `\\\\`, `"`, `\\"`, "`", "\\\\`", `$`, `\\$`, `%`, `%%`)
	return fmt.Sprintf("[Desktop Entry]\nType=Application\nName=Desktop Agent Fleet\nExec=\"%s\" start --config \"%s\"\nTerminal=false\n", quote.Replace(exe), quote.Replace(config)), nil
}
