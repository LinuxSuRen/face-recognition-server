//go:build windows

package screenlock

import "os"

// detect uses the Windows station lock entry point (no extra tooling).
func detect() (Locker, error) {
	windir := os.Getenv("SystemRoot")
	if windir == "" {
		windir = `C:\Windows`
	}
	return &commandLocker{
		name: "LockWorkStation",
		lock: []string{windir + `\System32\rundll32.exe`, "user32.dll,LockWorkStation"},
	}, nil
}
