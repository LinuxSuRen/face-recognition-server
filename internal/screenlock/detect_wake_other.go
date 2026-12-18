//go:build !linux && !darwin && !windows

package screenlock

// detectWaker: unknown platform, the admin has to provide a command.
func detectWaker() (Waker, error) {
	return nil, errWakeNoMechanism()
}
