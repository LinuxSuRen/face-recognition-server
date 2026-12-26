package guard

import (
	"context"
	"time"
)

const (
	// lockProbeInterval caches the "is the screen locked" probe: the guard
	// analyzes every ~700 ms and a D-Bus round trip per frame is wasteful.
	lockProbeInterval = 2 * time.Second
	// wakeLockMemory keeps our own lock authoritative on platforms without a
	// cheap probe (custom FACE_RECOGNITION_LOCK_COMMAND, non-GNOME desktops):
	// the display may be woken for a trusted face for this long after a lock.
	wakeLockMemory = 10 * time.Minute
)

// maybeWake turns the display back on when a trusted face stays in front of a
// locked screen. It never unlocks: the lock screen keeps requesting the
// password/biometrics. One wake per lock episode, debounced by the configured
// trusted-face delay and the wake cooldown.
func (r *run) maybeWake(ctx context.Context, verdict Verdict, settings Settings, now time.Time, frame []byte) {
	if SourceKindOf(settings.Source) == SourceKindAgent || !settings.WakeOnTrusted || r.manager.waker == nil {
		return
	}
	locked, known := r.lockState(ctx, now)
	if !known {
		// no probe: trust our own lock for a while instead of never waking
		r.mu.Lock()
		lastLock := r.lastLockAt
		r.mu.Unlock()
		locked = !lastLock.IsZero() && now.Sub(lastLock) < wakeLockMemory
	}
	if !locked {
		r.mu.Lock()
		r.wakeStreakSince = time.Time{}
		r.wokenSinceLock = false
		r.mu.Unlock()
		return
	}
	if verdict.Known == 0 {
		r.mu.Lock()
		r.wakeStreakSince = time.Time{}
		r.mu.Unlock()
		return
	}

	r.mu.Lock()
	if r.wakeStreakSince.IsZero() {
		r.wakeStreakSince = now
	}
	streak := now.Sub(r.wakeStreakSince)
	lastWake := r.lastWakeAt
	lastAttempt := r.lastWakeAttemptAt
	alreadyWoken := r.wokenSinceLock
	r.mu.Unlock()

	if alreadyWoken || streak < settings.wakeDelay() {
		return
	}
	// the cooldown throttles both successful wakes and retries after a
	// failure, so a broken wake command cannot flood the audit trail
	if !lastWake.IsZero() && now.Sub(lastWake) < settings.wakeCooldown() {
		return
	}
	if !lastAttempt.IsZero() && now.Sub(lastAttempt) < settings.wakeCooldown() {
		return
	}
	r.mu.Lock()
	r.lastWakeAttemptAt = now
	r.mu.Unlock()
	if err := r.manager.waker.Wake(ctx, r.revealUnlock(ctx)); err != nil {
		r.setError("唤醒屏幕失败：" + err.Error())
		r.manager.record(Event{
			Kind: "wake_failed", Reason: "wake_on_trusted",
			KnownCount: verdict.Known, UnknownCount: verdict.Unknown,
			BestSimilarity: bestKnownSimilarity(verdict),
			Image:          frame, ImageMimeType: "image/jpeg",
		})
		return
	}
	r.mu.Lock()
	r.lastWakeAt = now
	r.wokenSinceLock = true
	r.detail = "已点亮屏幕（保持锁定）"
	r.mu.Unlock()
	r.manager.record(Event{
		Kind: "wake", Reason: "wake_on_trusted",
		KnownCount: verdict.Known, UnknownCount: verdict.Unknown,
		BestSimilarity: bestKnownSimilarity(verdict),
		Image:          frame, ImageMimeType: "image/jpeg",
	})
	if r.manager.logger != nil {
		r.manager.logger.Info("[guard] display woken for a trusted face",
			"known_faces", verdict.Known, "unknown_faces", verdict.Unknown,
			"waker", r.manager.waker.Describe())
	}
}

// revealUnlock confirms the lock state right before waking: the analysis
// probe is cached, and between that probe and the wake the user may have
// unlocked, in which case Return would land in the focused application.
func (r *run) revealUnlock(ctx context.Context) bool {
	locker := r.manager.locker
	if locker == nil {
		return false
	}
	locked, known := locker.Locked(ctx)
	return known && locked
}

// lockState probes the lock state, caching the answer for a couple of seconds.
func (r *run) lockState(ctx context.Context, now time.Time) (bool, bool) {
	locker := r.manager.locker
	if locker == nil {
		return false, false
	}
	r.mu.Lock()
	probeAt, state, known := r.lastLockProbeAt, r.lockedState, r.lockedKnown
	r.mu.Unlock()
	if !probeAt.IsZero() && now.Sub(probeAt) < lockProbeInterval {
		return state, known
	}
	locked, known := locker.Locked(ctx)
	r.mu.Lock()
	r.lastLockProbeAt = now
	r.lockedState = locked
	r.lockedKnown = known
	r.mu.Unlock()
	return locked, known
}

// bestKnownSimilarity is the best similarity among trusted faces, kept on the
// wake event for the audit trail.
func bestKnownSimilarity(verdict Verdict) float64 {
	best := 0.0
	for _, face := range verdict.Faces {
		if face.Status == "known" && face.Similarity > best {
			best = face.Similarity
		}
	}
	return best
}
