package platform

import (
	"os"
	"path/filepath"
)

const native = `Add-Type -TypeDefinition @'
using System;
using System.Runtime.InteropServices;
public static class Desktop {
 [DllImport("user32.dll")] public static extern bool LockWorkStation();
 [DllImport("kernel32.dll")] public static extern uint SetThreadExecutionState(uint flags);
 [DllImport("wtsapi32.dll")] static extern bool WTSQuerySessionInformationW(IntPtr server, int session, int infoClass, out IntPtr data, out int size);
 [DllImport("wtsapi32.dll")] static extern void WTSFreeMemory(IntPtr data);
 // WTSINFOEXW: DWORD Level followed by the 8-byte aligned Level1 union.
 public static string State() {
  IntPtr p; int size;
  if (!WTSQuerySessionInformationW(IntPtr.Zero, -1, 25, out p, out size)) throw new InvalidOperationException();
  try {
   if (size < 20 || Marshal.ReadInt32(p) != 1) throw new InvalidOperationException();
   switch (Marshal.ReadInt32(p,16)) {
    case 0: return "true";
    case 1: return "false";
    default: throw new InvalidOperationException();
   }
  } finally { WTSFreeMemory(p); }
 }
}
'@
`

const capture = `Add-Type -AssemblyName System.Windows.Forms,System.Drawing
$b = [System.Windows.Forms.Screen]::PrimaryScreen.Bounds
if ($b.Width * $b.Height -gt 20000000) { throw 'frame too large' }
$image = [System.Drawing.Bitmap]::new($b.Width,$b.Height)
try {
 $g = [System.Drawing.Graphics]::FromImage($image)
 try { $g.CopyFromScreen($b.Location,[System.Drawing.Point]::Empty,$b.Size) } finally { $g.Dispose() }
 $image.Save($env:DESKTOP_CAPTURE_PATH,[System.Drawing.Imaging.ImageFormat]::Png)
} finally { $image.Dispose() }`

func command(feature, path string) (string, []string) {
	root := os.Getenv("SystemRoot")
	if root == "" {
		return "", nil
	}
	var script string
	switch feature {
	case "lock":
		script = native + `if (![Desktop]::LockWorkStation()) { throw 'lock failed' }`
	case "wake":
		script = native + `if (![Desktop]::SetThreadExecutionState(2)) { throw 'wake failed' }`
	case "unlock":
		if command := os.Getenv("DESKTOP_AGENT_UNLOCK_COMMAND"); command != "" {
			script = command
		} else {
			return "", nil
		}
	case "locked":
		script = native + `[Desktop]::State()`
	case "screenshot":
		script = capture
	default:
		return "", nil
	}
	return filepath.Join(root, `System32\WindowsPowerShell\v1.0\powershell.exe`), []string{"-NoLogo", "-NonInteractive", "-NoProfile", "-Command", `$ErrorActionPreference='Stop'; if (![Environment]::UserInteractive) { throw 'interactive session required' }; ` + script}
}
