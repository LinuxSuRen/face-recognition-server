//go:build linux

package screenlock

import "os"

// detectWaker prefers the X server utility: on X11 it turns a DPMS-blanked
// monitor back on without touching the lock state. Wayland sessions report no
// DISPLAY and have no standard way to wake a blanked output, so the admin has
// to provide EnvWakeCommand.
func detectWaker() (Waker, error) {
	if os.Getenv("DISPLAY") == "" {
		return nil, errWakeNoMechanism()
	}
	if hasCommand("xset") {
		return &commandWaker{
			name: "X11 DPMS（xset）",
			wake: []string{"xset", "dpms", "force", "on"},
		}, nil
	}
	if hasCommand("xdg-screensaver") {
		return &commandWaker{
			name: "xdg-screensaver（reset）",
			wake: []string{"xdg-screensaver", "reset"},
		}, nil
	}
	return nil, errWakeNoMechanism()
}
