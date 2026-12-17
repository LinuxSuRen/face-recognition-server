//go:build darwin

package screenlock

import (
	"context"
	"os"
)

// cgSessionPath is Apple's legacy "suspend to login window" helper. It was
// removed in macOS 10.13, so modern systems fall through to the private login
// framework below.
const cgSessionPath = "/System/Library/CoreServices/Menu Extras/User.menu/Contents/Resources/CGSession"

// loginFrameworkPath is the private framework that still exposes the lock
// primitive the login window itself uses.
const loginFrameworkPath = "/System/Library/PrivateFrameworks/login.framework/login"

// sacProbeScript only checks that the framework loads and exports the lock
// function; it never locks, so detection stays side-effect free.
const sacProbeScript = `import ctypes, sys
lib = ctypes.cdll.LoadLibrary("` + loginFrameworkPath + `")
sys.exit(0 if lib.SACLockScreenImmediate else 1)`

// sacLockScript invokes the same private primitive the login window uses.
// Unlike the AppleScript keystroke approach it needs no Accessibility
// permission, so it works from a launcher or daemon process.
const sacLockScript = `import ctypes
ctypes.cdll.LoadLibrary("` + loginFrameworkPath + `").SACLockScreenImmediate()`

// detect picks the first lock mechanism available on this Mac:
//
//  1. CGSession (macOS 10.12 and older),
//  2. the private login framework through python3 + ctypes (modern macOS),
//  3. the System Events keystroke fallback (needs Accessibility permission),
//  4. pmset displaysleepnow (locks only when the password delay is immediate).
func detect() (Locker, error) {
	if _, err := os.Stat(cgSessionPath); err == nil {
		return &commandLocker{name: "CGSession", lock: []string{cgSessionPath, "-suspend"}}, nil
	}
	if hasCommand("python3") && pythonLockAvailable() {
		return &commandLocker{
			name: "login.framework（SACLockScreenImmediate）",
			lock: []string{"python3", "-c", sacLockScript},
		}, nil
	}
	if hasCommand("osascript") {
		return &commandLocker{
			name: "osascript（Ctrl+Cmd+Q）",
			lock: []string{"osascript", "-e",
				`tell application "System Events" to keystroke "q" using {control down, command down}`},
		}, nil
	}
	if hasCommand("pmset") {
		return &commandLocker{name: "pmset displaysleepnow", lock: []string{"pmset", "displaysleepnow"}}, nil
	}
	return nil, errNoMechanism()
}

// pythonLockAvailable runs the probe with the same timeout as any other lock
// state probe, so a broken python3 shim cannot stall startup.
func pythonLockAvailable() bool {
	ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
	defer cancel()
	_, err := run(ctx, []string{"python3", "-c", sacProbeScript})
	return err == nil
}
