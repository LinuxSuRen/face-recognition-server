package guard

import (
	"context"
	"sync"
	"time"

	"github.com/LinuxSuRen/face-recognition-server/internal/engine"
	"github.com/LinuxSuRen/face-recognition-server/internal/recognizer"
	"github.com/LinuxSuRen/face-recognition-server/internal/screenlock"
	"github.com/LinuxSuRen/face-recognition-server/internal/store"
)

const (
	// eyeSampleWindow bounds the temporal voting window for eye state.
	eyeSampleWindow = 15 * time.Second
	// eyeMinSamples is the minimum number of readable frames before the
	// eyes policy may fire; a single frame can never lock the screen.
	eyeMinSamples = 3
	// eyeClosedRatio is the fraction of closed frames required in the window.
	eyeClosedRatio = 0.8
)

// eyeSample is one readable eye-state observation of the trusted face.
type eyeSample struct {
	at     time.Time
	closed bool
}

// Analyzer turns one camera frame into a guard verdict.
type Analyzer func(ctx context.Context, img *engine.Image) (Verdict, error)

// FaceAnalyzer matches the faces of a frame against every enrolled face: the
// enabled employees of the face library and the enabled platform accounts
// that bound a face under "我的人脸". Both sources count as "自己人".
type FaceAnalyzer struct {
	engine     engine.Engine
	store      *store.Store
	thresholds recognizer.Thresholds
	// idle gates the eyes policy on keyboard/mouse inactivity and powers the
	// "active use = trusted presence" signal; nil means the platform cannot
	// measure idleness.
	idle screenlock.IdleFunc
	// now overrides the clock in tests.
	now func() time.Time

	// personProvider detects whole bodies so the identity survives a head
	// that turns out of frame.
	personProvider engine.PersonDetectorProvider

	mu         sync.Mutex
	eyeSamples []eyeSample

	motion       motionDetector
	lastPresence time.Time

	identityMu        sync.Mutex
	lastTrustedAt     time.Time
	trustedAppearance []float32
}

// eyesOpenSupported reports whether the engine can classify eye state.
func (a *FaceAnalyzer) eyesOpenSupported() bool {
	provider, ok := a.engine.(engine.EyeStateProvider)
	return ok && provider.EyesOpenSupported()
}

// NewFaceAnalyzer builds the production analyzer from the live engine and
// the face registry.
func NewFaceAnalyzer(eng engine.Engine, st *store.Store, thresholds recognizer.Thresholds, idle screenlock.IdleFunc) Analyzer {
	if eng == nil || st == nil {
		return nil
	}
	analyzer := &FaceAnalyzer{engine: eng, store: st, thresholds: thresholds, idle: idle, now: time.Now}
	if provider, ok := eng.(engine.PersonDetectorProvider); ok {
		analyzer.personProvider = provider
	}
	return analyzer.analyze
}

// analyze extracts the faces of one frame, classifies each one, and fuses the
// per-frame results with person presence, appearance continuity and input
// activity into one "trusted person is here" signal.
func (a *FaceAnalyzer) analyze(ctx context.Context, img *engine.Image) (Verdict, error) {
	faces, err := a.engine.Extract(img)
	if err != nil {
		return Verdict{}, err
	}
	now := time.Now()
	if a.now != nil {
		now = a.now()
	}
	motion := a.motion.observe(img)
	presentNow := len(faces) > 0 || motion >= motionThreshold
	if presentNow {
		a.lastPresence = now
	}
	present := presentNow || (!a.lastPresence.IsZero() && now.Sub(a.lastPresence) <= presenceLinger)
	templates, err := a.store.ListGuardTemplates(ctx)
	if err != nil {
		return Verdict{}, err
	}
	// only the configured trust set may be recognised as "known": with an
	// allowlist everybody else is a stranger for the guard
	policy := LoadTrustPolicy(ctx, a.store)
	settings := LoadSettings(ctx, a.store)
	// The eyes policy is only meaningful with the classifier loaded and only
	// while the user is actually idle; otherwise it is ignored (Check prevents
	// enabling it without the model, and a service started without it must not
	// lock everybody).
	eyesPolicy := settings.RequireEyesOpen && a.eyesOpenSupported() && a.idleAllows(settings.EyesIdleSeconds)
	if !eyesPolicy {
		a.resetEyes()
	}

	// whole-body detections keep the identity attached to the owner when the
	// face briefly leaves the frame
	var persons []engine.PersonBox
	if settings.PersonDetection && a.personProvider != nil && a.personProvider.PersonDetectionSupported() {
		if detected, detectErr := a.personProvider.DetectPersons(img); detectErr == nil {
			persons = detected
		}
	}
	userActive := a.userActive(settings.ActivitySeconds)

	version := a.engine.ModelVersion()
	index := make([]recognizer.Template, 0, len(templates))
	for _, template := range templates {
		if template.ModelVersion != version || len(template.Embedding) == 0 {
			continue
		}
		if policy.IsAllowlist() && !policy.Trusts(template.EmployeeID) {
			continue
		}
		index = append(index, recognizer.Template{
			EmployeeID:   template.EmployeeID,
			EmployeeNo:   template.EmployeeNo,
			Name:         template.Name,
			Embedding:    template.Embedding,
			ModelVersion: template.ModelVersion,
		})
	}
	verdict := Verdict{
		Faces:      make([]FaceInfo, 0, len(faces)),
		Present:    present,
		Motion:     motion,
		Persons:    persons,
		UserActive: userActive,
	}
	matchedTrusted := false
	trustedAwake := false
	var identityFace engine.Face
	for _, face := range faces {
		info := FaceInfo{BBox: face.Face.BBoxXYXY}
		if face.Embedding == nil {
			info.Status = "unusable"
			verdict.Unusable++
			verdict.Faces = append(verdict.Faces, info)
			continue
		}
		result := recognizer.Match(face.Embedding, index, a.thresholds)
		if result.Status == "known" && result.Similarity >= a.thresholds.Known {
			matchedTrusted = true
			info.EyeOpenProbability = face.EyeOpenProbability
			closed := face.EyesOpen != nil && !*face.EyesOpen
			confirmed := eyesPolicy && a.eyesClosedConfirmed(closed, face.EyesOpen != nil,
				time.Duration(settings.EyesConfirmSeconds)*time.Second)
			if confirmed {
				// resting with eyes closed is not a present user: the
				// identity stays in the audit, but the trigger arms like an
				// unknown face
				info.Status = "eyes_closed"
				info.Name = result.Name
				info.Similarity = result.Similarity
				verdict.Unknown++
			} else {
				info.Status = "known"
				info.Name = result.Name
				info.Similarity = result.Similarity
				verdict.Known++
				trustedAwake = true
				identityFace = face.Face
			}
		} else {
			info.Status = "unknown"
			info.Similarity = result.Similarity
			verdict.Unknown++
		}
		verdict.Faces = append(verdict.Faces, info)
	}

	// fuse the "a trusted person is here" signal across face, input activity
	// and appearance continuity. An explicit stranger (a recognised face that
	// is not in the trust list) always wins: while a stranger is in view the
	// screen locks, even if somebody is typing at the machine.
	trustedPresent := false
	if trustedAwake {
		trustedPresent = true
		a.recordIdentity(now, img, identityFace)
	} else if verdict.Unknown == 0 && (len(persons) > 0 || len(faces) > 0) {
		// activity and identity hold only keep trust while somebody is still
		// in the frame: an empty room is "the owner left", even if the
		// keyboard was used seconds ago. A head-down owner still has a body
		// in view, so the hold keeps working for them.
		trustedPresent = userActive
		if !trustedPresent {
			trustedPresent = a.identityHolds(now, settings, img, persons)
		}
	}
	verdict.TrustedPresent = trustedPresent

	if !matchedTrusted {
		// no trusted face in this frame: a returning face starts with a clean
		// eye-state window instead of inheriting an old closed streak
		a.resetEyes()
	}
	return verdict, nil
}

// userActive reports recent keyboard/mouse activity, which counts as the
// trusted owner being present even when the face is out of view.
func (a *FaceAnalyzer) userActive(seconds int) bool {
	if a.idle == nil || seconds <= 0 {
		return false
	}
	idle, known := a.idle()
	if !known {
		return false
	}
	return idle < time.Duration(seconds)*time.Second
}

// recordIdentity stores the time and torso appearance of the trusted, awake
// owner; it is the anchor for the identity hold.
func (a *FaceAnalyzer) recordIdentity(now time.Time, img *engine.Image, face engine.Face) {
	signature := appearanceSignature(img, torsoFromFace(face, img.Width, img.Height))
	a.identityMu.Lock()
	a.lastTrustedAt = now
	if signature != nil {
		a.trustedAppearance = signature
	}
	a.identityMu.Unlock()
}

// identityHolds reports whether the trusted owner is still there: the hold
// window has not expired, at least one person is detected, and that person's
// torso appearance matches the recorded one.
func (a *FaceAnalyzer) identityHolds(now time.Time, settings Settings, img *engine.Image, persons []engine.PersonBox) bool {
	if settings.IdentityHoldSeconds <= 0 || !settings.PersonDetection || len(persons) == 0 {
		return false
	}
	a.identityMu.Lock()
	last := a.lastTrustedAt
	appearance := a.trustedAppearance
	a.identityMu.Unlock()
	if last.IsZero() || appearance == nil {
		return false
	}
	if now.Sub(last) > time.Duration(settings.IdentityHoldSeconds)*time.Second {
		return false
	}
	for _, person := range persons {
		signature := appearanceSignature(img, torsoFromPerson(person, img.Width, img.Height))
		if signature != nil && appearanceSimilarity(signature, appearance) >= settings.AppearanceThreshold {
			return true
		}
	}
	return false
}

// idleAllows reports whether the user has been idle long enough to apply the
// eyes policy. An unmeasurable idle state keeps the policy inactive: a false
// lock is worse than a missed nap.
func (a *FaceAnalyzer) idleAllows(seconds int) bool {
	if a.idle == nil {
		return false
	}
	idle, known := a.idle()
	if !known {
		return false
	}
	if seconds <= 0 {
		return true
	}
	return idle >= time.Duration(seconds)*time.Second
}

// eyesClosedConfirmed feeds one readable observation into the temporal vote
// and reports whether the eyes have been closed consistently long enough.
// Unreadable frames are ignored instead of counting as closed.
func (a *FaceAnalyzer) eyesClosedConfirmed(closed, readable bool, confirm time.Duration) bool {
	if !readable {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.now()
	if a.now == nil {
		now = time.Now()
	}
	cutoff := now.Add(-eyeSampleWindow)
	kept := a.eyeSamples[:0]
	for _, sample := range a.eyeSamples {
		if sample.at.After(cutoff) {
			kept = append(kept, sample)
		}
	}
	a.eyeSamples = append(kept, eyeSample{at: now, closed: closed})
	if len(a.eyeSamples) < eyeMinSamples {
		return false
	}
	closedCount := 0
	for _, sample := range a.eyeSamples {
		if sample.closed {
			closedCount++
		}
	}
	if float64(closedCount)/float64(len(a.eyeSamples)) < eyeClosedRatio {
		return false
	}
	return now.Sub(a.eyeSamples[0].at) >= confirm
}

func (a *FaceAnalyzer) resetEyes() {
	a.mu.Lock()
	a.eyeSamples = nil
	a.mu.Unlock()
}
