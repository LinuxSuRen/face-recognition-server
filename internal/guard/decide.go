package guard

import (
	"time"

	"github.com/LinuxSuRen/face-recognition-server/internal/engine"
)

// Verdict is the analysis of one camera frame.
type Verdict struct {
	SessionInfo
	// Faces lists every detected face, largest first.
	Faces []FaceInfo `json:"faces"`
	// Known counts enrolled faces (trusted people).
	Known int `json:"known"`
	// Unknown counts faces that belong to nobody enrolled.
	Unknown int `json:"unknown"`
	// Unusable counts detected faces whose quality was too poor to compare.
	Unusable int `json:"unusable"`
	// Present reports whether somebody is still in front of the camera: a
	// face was detected, or motion was seen within the presence linger
	// window. It distinguishes an empty room from a person looking away.
	Present bool `json:"present"`
	// Motion is the frame-difference score behind Present (diagnostics).
	Motion float64 `json:"motion,omitempty"`
	// Persons lists whole-body detections when a person detector is loaded.
	Persons []engine.PersonBox `json:"persons,omitempty"`
	// TrustedPresent is the fused "a trusted person is here" signal: a
	// recognised awake face, or a body in frame whose appearance matches the
	// session's recorded one.
	TrustedPresent bool `json:"trusted_present"`
	// SessionActive reports whether a trusted-person session is open (a trusted
	// awake face was seen and the person has not been judged gone or changed).
	SessionActive bool `json:"session_active"`
	// TrustedName is the enrolled name of the trusted person in the session.
	TrustedName string `json:"trusted_name,omitempty"`
	// ReidSimilarity is the best body appearance match against the session's
	// recorded appearance. nil means no comparison took place.
	ReidSimilarity *float64 `json:"reid_similarity"`
}

// FaceInfo is the display projection of one analyzed face.
type FaceInfo struct {
	// Status is known, unknown, unusable or eyes_closed (a trusted face that
	// is not awake; it counts as unknown for the trigger).
	Status string `json:"status"`
	// Name is the enrolled person for known faces.
	Name string `json:"name,omitempty"`
	// EmployeeID identifies the enrolled person for known faces; it keys the
	// body-appearance gallery. 0 for unknown or unusable faces.
	EmployeeID int64 `json:"employee_id,omitempty"`
	// Similarity is the best enrolled match.
	Similarity float64 `json:"similarity"`
	// EyeOpenProbability is the classifier's open-eye confidence (0 when the
	// engine has no eye model). Exposed for tuning and diagnostics.
	EyeOpenProbability float64 `json:"eye_open_probability,omitempty"`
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

// tracker accumulates how long the trigger condition has been observed and
// enforces the cooldown between locks.
type tracker struct {
	sessionTiming bool
	// streakSince is when the current trigger streak started.
	streakSince time.Time
	// cooldownUntil suppresses repeated locks while the trigger persists.
	cooldownUntil time.Time
	// lastTrusted is when a trusted face was last seen; the absence triggers
	// grant a grace period after it so turning the head does not lock.
	lastTrusted time.Time
}

// dwellOptions tunes how long an absence trigger must persist.
type dwellOptions struct {
	// PresentMultiplier extends the base delay while somebody is still in
	// front of the camera (a face was seen or the scene is moving).
	PresentMultiplier float64
	// TrustedGrace keeps the screen unlocked for this long after the last
	// trusted face, regardless of the base delay.
	TrustedGrace time.Duration
}

// decision is the outcome of one verdict.
type decision struct {
	Deadline time.Time
	// Lock requests a lock now.
	Lock bool
	// Armed reports that the trigger condition is being timed (or cooling down).
	Armed bool
}

// triggered reports whether this verdict keeps the streak alive for the
// configured trigger mode.
//
//   - TriggerUnknownFace: a face that belongs to nobody enrolled is in view
//     (the original stranger policy);
//   - TriggerNoKnownFace: nobody recognizable is in view, no matter whether
//     the frame shows a stranger or is empty ("the owner left");
//   - TriggerNoFace: the frame contains no face at all, so a momentary
//     mis-recognition of a sitting owner cannot lock the screen.
func triggered(trigger string, v Verdict) bool {
	switch trigger {
	case TriggerNoFace:
		return len(v.Faces) == 0
	case TriggerNoKnownFace:
		// A matched body can maintain, but never establish, trust.
		return v.Known == 0 && !v.TrustedPresent
	default: // TriggerUnknownFace
		return v.Known == 0 && v.Unknown > 0
	}
}

// observe consumes one verdict and decides whether to lock.
//
// Rules, in order:
//   - a verdict that does not satisfy the trigger mode disarms the guard: a
//     recognized owner stops the absence modes, and any known face stops the
//     stranger mode
//   - a matching streak starts the timer; the lock fires once it lasts
//     lockAfter seconds
//   - after a lock the cooldown blocks further locks, so the condition staying
//     true cannot spam the lock screen
func (t *tracker) observe(v Verdict, now time.Time, lockAfter, cooldown time.Duration, trigger string) decision {
	return t.observeWithDwell(v, now, lockAfter, cooldown, trigger, dwellOptions{})
}

// observeWithDwell is observe with the presence-aware dwell policy. It is
// used by the manager; the plain observe keeps the historical behaviour for
// the trigger modes that do not depend on presence.
func (t *tracker) observeWithDwell(v Verdict, now time.Time, lockAfter, cooldown time.Duration, trigger string, opts dwellOptions) decision {
	if !v.SessionMode || trigger != TriggerNoKnownFace {
		t.sessionTiming = false
	} else if v.SessionActive || v.ReidReason == "expired" {
		t.sessionTiming = true
	}
	if t.sessionTiming {
		// Missing frames already have a confirmation window. Never stack
		// motion or face grace on top of that window.
		opts = dwellOptions{}
	}
	if v.Known > 0 {
		t.lastTrusted = now
	}
	if !triggered(trigger, v) {
		t.streakSince = time.Time{}
		return decision{}
	}
	if t.streakSince.IsZero() {
		t.streakSince = now
	}
	required := lockAfter
	if trigger != TriggerUnknownFace {
		// absence triggers: an empty room may lock after the base delay, but
		// a person who is still there (face seen or scene moving) gets the
		// extended delay, and a recently trusted face gets an absolute grace
		present := v.Present
		if opts.TrustedGrace > 0 && !t.lastTrusted.IsZero() && now.Sub(t.lastTrusted) < opts.TrustedGrace {
			present = true
		}
		if present && opts.PresentMultiplier > 1 {
			required = time.Duration(float64(lockAfter) * opts.PresentMultiplier)
		}
	}
	deadline := t.streakSince.Add(required)
	if opts.TrustedGrace > 0 && !t.lastTrusted.IsZero() && t.lastTrusted.Add(opts.TrustedGrace).After(deadline) {
		deadline = t.lastTrusted.Add(opts.TrustedGrace)
	}
	if t.cooldownUntil.After(deadline) {
		deadline = t.cooldownUntil
	}
	if now.Before(deadline) {
		return decision{Armed: true, Deadline: deadline}
	}
	t.streakSince = time.Time{}
	t.cooldownUntil = now.Add(cooldown)
	return decision{Lock: true}
}
