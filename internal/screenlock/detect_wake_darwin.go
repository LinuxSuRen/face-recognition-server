//go:build darwin

package screenlock

// detectWaker uses caffeinate's user-activity assertion: it wakes the display
// but macOS keeps the login window in charge, which is exactly the contract.
func detectWaker() (Waker, error) {
	if hasCommand("caffeinate") {
		return &commandWaker{
			name: "macOS caffeinate",
			wake: []string{"caffeinate", "-u", "-t", "1"},
		}, nil
	}
	return nil, errWakeNoMechanism()
}
