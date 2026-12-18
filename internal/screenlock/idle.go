package screenlock

import "time"

// IdleFunc reports how long the user has been idle (no keyboard/mouse input)
// and whether the platform could measure it. A nil IdleFunc means the
// platform has no probe; callers must not assume the user is idle.
type IdleFunc func() (time.Duration, bool)

// DetectIdle returns the platform idle probe, or nil when unsupported.
func DetectIdle() IdleFunc {
	return detectIdle()
}
