//go:build !linux

package screenlock

// detectIdle: no portable idle probe on this platform.
func detectIdle() IdleFunc {
	return nil
}
