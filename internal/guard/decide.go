package guard

import "time"

// Verdict is the analysis of one camera frame.
type Verdict struct {
	// Faces lists every detected face, largest first.
	Faces []FaceInfo `json:"faces"`
	// Known counts enrolled faces (trusted people).
	Known int `json:"known"`
	// Unknown counts faces that belong to nobody enrolled.
	Unknown int `json:"unknown"`
	// Unusable counts detected faces whose quality was too poor to compare.
	Unusable int `json:"unusable"`
}

// FaceInfo is the display projection of one analyzed face.
type FaceInfo struct {
	// Status is known, unknown or unusable.
	Status string `json:"status"`
	// Name is the enrolled person for known faces.
	Name string `json:"name,omitempty"`
	// Similarity is the best enrolled match.
	Similarity float64 `json:"similarity"`
	// BBox is the face box in image coordinates (left, top, right, bottom).
	BBox [4]float32 `json:"bbox_xyxy"`
}

// BestUnknownSimilarity is the closest miss among the unknown faces, kept on
// the audit event so an admin can tell a near-miss from a total stranger.
func (v Verdict) BestUnknownSimilarity() float64 {
	best := 0.0
	for _, face := range v.Faces {
		if face.Status == "unknown" && face.Similarity > best {
			best = face.Similarity
		}
	}
	return best
}

// tracker accumulates how long an unknown-only frame sequence has been
// observed and enforces the cooldown between locks.
type tracker struct {
	// unknownSince is when the current unknown-face streak started.
	unknownSince time.Time
	// cooldownUntil suppresses repeated locks while a stranger stays.
	cooldownUntil time.Time
}

// decision is the outcome of one verdict.
type decision struct {
	// Lock requests a lock now.
	Lock bool
	// Armed reports that an unknown face is being timed (or is cooling down).
	Armed bool
}

// observe consumes one verdict and decides whether to lock.
//
// Rules, in order:
//   - any known face in the frame disarms the guard: someone enrolled is
//     looking at the screen (a colleague passing by behind the owner does not
//     count as a reason to lock)
//   - an unknown-only frame starts a streak; the lock fires once the streak
//     lasts lockAfter seconds
//   - after a lock the cooldown blocks further locks, so a stranger staying
//     in front of the camera cannot spam the lock screen
func (t *tracker) observe(v Verdict, now time.Time, lockAfter, cooldown time.Duration) decision {
	if v.Known > 0 || v.Unknown == 0 {
		t.unknownSince = time.Time{}
		return decision{}
	}
	if t.unknownSince.IsZero() {
		t.unknownSince = now
	}
	if now.Sub(t.unknownSince) < lockAfter {
		return decision{Armed: true}
	}
	if now.Before(t.cooldownUntil) {
		return decision{Armed: true}
	}
	t.unknownSince = time.Time{}
	t.cooldownUntil = now.Add(cooldown)
	return decision{Lock: true}
}
