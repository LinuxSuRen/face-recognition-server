//go:build !windows

package screenlock

// shellCommand wraps a user supplied command for the platform shell.
func shellCommand(raw string) []string {
	return []string{"/bin/sh", "-c", raw}
}
