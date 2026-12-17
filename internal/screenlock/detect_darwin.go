//go:build darwin

package screenlock

import "os"

// cgSessionPath is Apple's private "suspend to login window" helper.
const cgSessionPath = "/System/Library/CoreServices/Menu Extras/User.menu/Contents/Resources/CGSession"

// detect uses CGSession on macOS (no extra tooling required).
func detect() (Locker, error) {
	if _, err := os.Stat(cgSessionPath); err == nil {
		return &commandLocker{name: "CGSession", lock: []string{cgSessionPath, "-suspend"}}, nil
	}
	return nil, errNoMechanism()
}
