package guard

import (
	"context"
	"time"
)

// maybeUnlock sends a one-shot unlock request to a remote desktop agent after
// the server has observed a live, trusted face and the matching body in the
// same frame for the configured delay. The agent owns the actual OS action.
func (r *run) maybeUnlock(ctx context.Context, verdict Verdict, settings Settings, now time.Time, frame []byte) {
	if !settings.AutoUnlockOnTrusted || SourceKindOf(settings.Source) != SourceKindAgent {
		return
	}
	// A face-only match is deliberately insufficient. The body detector and
	// ReID result must both participate in the current trusted observation.
	if verdict.Known == 0 || !verdict.TrustedPresent || verdict.MatchedPerson == nil ||
		(verdict.ReidReason != "face_seed" && verdict.ReidReason != "face_update" && verdict.ReidReason != "match") {
		r.mu.Lock()
		r.unlockStreakSince = time.Time{}
		r.mu.Unlock()
		return
	}
	locked, known := r.lockState(ctx, now)
	if !known || !locked {
		r.mu.Lock()
		r.unlockStreakSince = time.Time{}
		r.unlockedSinceLock = false
		r.mu.Unlock()
		return
	}
	client, err := r.manager.unlockControl(settings)
	if err != nil || client == nil {
		r.setError("解锁 Agent 不可用")
		return
	}
	r.mu.Lock()
	if r.unlockStreakSince.IsZero() {
		r.unlockStreakSince = now
	}
	streak := now.Sub(r.unlockStreakSince)
	lastUnlock := r.lastUnlockAt
	lastAttempt := r.lastUnlockAttemptAt
	alreadyUnlocked := r.unlockedSinceLock
	r.mu.Unlock()
	if alreadyUnlocked || streak < settings.wakeDelay() ||
		(!lastUnlock.IsZero() && now.Sub(lastUnlock) < settings.wakeCooldown()) ||
		(!lastAttempt.IsZero() && now.Sub(lastAttempt) < settings.wakeCooldown()) {
		return
	}
	r.mu.Lock()
	r.lastUnlockAttemptAt = now
	r.mu.Unlock()
	if err := client.Unlock(ctx); err != nil {
		r.setError("Agent 解锁失败：" + err.Error())
		r.manager.record(Event{Kind: "unlock_failed", Reason: "auto_unlock_on_trusted", KnownCount: verdict.Known,
			UnknownCount: verdict.Unknown, BestSimilarity: bestKnownSimilarity(verdict), Image: frame, ImageMimeType: "image/jpeg"})
		return
	}
	r.mu.Lock()
	r.lastUnlockAt = now
	r.unlockedSinceLock = true
	r.unlockStreakSince = time.Time{}
	r.detail = "已发送解锁请求"
	r.mu.Unlock()
	r.manager.record(Event{Kind: "unlock", Reason: "auto_unlock_on_trusted", KnownCount: verdict.Known,
		UnknownCount: verdict.Unknown, BestSimilarity: bestKnownSimilarity(verdict), Image: frame, ImageMimeType: "image/jpeg"})
}
