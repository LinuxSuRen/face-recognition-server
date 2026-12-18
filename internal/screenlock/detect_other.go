//go:build !linux && !darwin && !windows

package screenlock

// detect has no implementation on this platform; the env override still
// works, so exotic targets can supply their own command.
func detect() (Locker, error) {
	return nil, errNoMechanism()
}
