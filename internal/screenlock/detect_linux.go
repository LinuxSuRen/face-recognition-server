//go:build linux

package screenlock

import (
	"context"
	"os"
)

// gnomeScreensaverName is the D-Bus well-known name of GNOME/Mutter's
// screensaver service.
const gnomeScreensaverName = "org.gnome.ScreenSaver"

// detect picks the first lock mechanism that works on this Linux desktop.
func detect() (Locker, error) {
	// GNOME (Mutter) exposes both a Lock method and a cheap GetActive probe
	// on the session bus; prefer it because the guard can then tell whether
	// the screen is already locked.
	if hasCommand("gdbus") && os.Getenv("DBUS_SESSION_BUS_ADDRESS") != "" {
		probe := []string{
			"gdbus", "call", "--session",
			"--dest", gnomeScreensaverName,
			"--object-path", "/org/gnome/ScreenSaver",
			"--method", gnomeScreensaverName + ".GetActive",
		}
		ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
		_, err := run(ctx, probe)
		cancel()
		if err == nil {
			return &commandLocker{
				name: "GNOME 屏保（gdbus）",
				lock: []string{
					"gdbus", "call", "--session",
					"--dest", gnomeScreensaverName,
					"--object-path", "/org/gnome/ScreenSaver",
					"--method", gnomeScreensaverName + ".Lock",
				},
				probe: probe,
			}, nil
		}
	}
	// systemd-logind covers most other desktops (KDE, XFCE, sway, …).
	if hasCommand("loginctl") {
		return &commandLocker{name: "loginctl", lock: []string{"loginctl", "lock-session"}}, nil
	}
	if hasCommand("xdg-screensaver") {
		return &commandLocker{name: "xdg-screensaver", lock: []string{"xdg-screensaver", "lock"}}, nil
	}
	return nil, errNoMechanism()
}
