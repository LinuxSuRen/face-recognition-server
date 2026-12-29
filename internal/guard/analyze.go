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
	// idle gates the eyes policy on keyboard/mouse inactivity; nil means the
	// platform cannot measure idleness.
	idle screenlock.IdleFunc
	// now overrides the clock in tests.
	now func() time.Time

	// personProvider detects whole bodies, the presence signal that survives a
	// head turned out of frame.
	personProvider engine.PersonDetectorProvider
	// reidProvider embeds a whole-body crop into an appearance feature so the
	// guard can tell "the same person is still here" from "somebody else".
	reidProvider engine.PersonReidProvider

	mu         sync.Mutex
	eyeSamples []eyeSample

	motion       motionDetector
	lastPresence time.Time

	// Protect the entire frame, including motion and gallery updates, from
	// concurrent analysis or cleanup when a run stops.
	frameMu sync.Mutex
	epoch   uint64
	session ReidSession
	// labeler learns whole-body appearance galleries and labels bodies with
	// names. It survives run resets and is backed by the store. Lazily
	// initialised to the local guard scope on first use.
	labeler *BodyLabeler
}

func (a *FaceAnalyzer) resetFrameState() {
	a.session = ReidSession{}
	a.motion = motionDetector{}
	a.lastPresence = time.Time{}
	a.resetEyes()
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
	if provider, ok := eng.(engine.PersonReidProvider); ok {
		analyzer.reidProvider = provider
	}
	return analyzer.analyze
}

// analyze extracts the faces of one frame, classifies each one, and fuses the
// per-frame results with a whole-body "session": a trusted awake face opens a
// session for that person, and the session keeps the screen unlocked while the
// person's body stays in frame with a matching appearance — no matter whether
// the face is visible.
func (a *FaceAnalyzer) analyze(ctx context.Context, img *engine.Image) (Verdict, error) {
	a.frameMu.Lock()
	defer a.frameMu.Unlock()
	epoch := sessionEpoch(ctx)
	registerSessionReset(ctx, func() {
		a.frameMu.Lock()
		defer a.frameMu.Unlock()
		if a.epoch == epoch {
			a.resetFrameState()
		}
	})
	if a.epoch != epoch {
		a.resetFrameState()
		a.epoch = epoch
	}
	faces, err := a.engine.Extract(img)
	if err != nil {
		return Verdict{}, err
	}
	now := time.Now()
	if a.now != nil {
		now = a.now()
	}
	if frame, ok := ctx.Value(analysisKey{}).(*analysisContext); ok && !frame.at.IsZero() {
		now = frame.at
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
	eyesPolicy := settings.RequireEyesOpen && SourceKindOf(settings.Source) != SourceKindAgent && a.eyesOpenSupported() && a.idleAllows(settings.EyesIdleSeconds)
	if !eyesPolicy {
		a.resetEyes()
	}

	// whole-body detections carry the presence of the trusted person while the
	// face is out of view (head down, turned away)
	var persons []engine.PersonBox
	var detectorIssue string
	if settings.PersonDetection {
		if a.personProvider == nil || !a.personProvider.PersonDetectionSupported() {
			detectorIssue = "detector_unavailable"
		} else if detected, detectErr := a.personProvider.DetectPersons(img); detectErr != nil {
			detectorIssue = "inference_error"
		} else {
			persons = detected
		}
	}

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
		Faces:   make([]FaceInfo, 0, len(faces)),
		Present: present,
		Motion:  motion,
		Persons: persons,
	}
	matchedTrusted := false
	var identity recognizer.Result
	identityIndex := -1
	for i, face := range faces {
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
			info.EmployeeID = result.EmployeeID
			info.EyeOpenProbability = face.EyeOpenProbability
			closed := face.EyesOpen != nil && !*face.EyesOpen
			confirmed := eyesPolicy && a.eyesClosedConfirmed(closed, face.EyesOpen != nil,
				time.Duration(settings.EyesConfirmSeconds)*time.Second)
			if confirmed {
				// resting with eyes closed is not a present user: the identity
				// stays in the audit, but the trigger arms regardless of the
				// body session
				info.Status = "eyes_closed"
				info.Name = result.Name
				info.Similarity = result.Similarity
				verdict.Unknown++
			} else {
				info.Status = "known"
				info.Name = result.Name
				info.Similarity = result.Similarity
				verdict.Known++
				// Keep the existing owner if several trusted faces are visible.
				if identityIndex < 0 || result.EmployeeID == a.session.id {
					identity, identityIndex = result, i
				}
			}
		} else {
			info.Status = "unknown"
			info.Similarity = result.Similarity
			verdict.Unknown++
		}
		verdict.Faces = append(verdict.Faces, info)
	}

	a.updateSession(&verdict, img, now, settings, index, identity, identityIndex, matchedTrusted, detectorIssue)
	a.labelPersons(ctx, &verdict, img, index, settings)
	if !matchedTrusted {
		// no trusted face in this frame: a returning face starts with a clean
		// eye-state window instead of inheriting an old closed streak
		a.resetEyes()
	}
	return verdict, nil
}

// updateSession maps the guard's verdict onto the shared trusted-person
// session tracker used by both the local guard and the fleet device guard.
func (a *FaceAnalyzer) updateSession(v *Verdict, img *engine.Image, now time.Time, settings Settings, index []recognizer.Template, identity recognizer.Result, faceIndex int, matchedTrusted bool, detectorIssue string) {
	boxes := make([][4]float32, len(v.Faces))
	for i := range v.Faces {
		boxes[i] = v.Faces[i].BBox
	}
	result := a.session.Update(a.reidProvider, ReidConfig{
		SessionMode:   settings.Trigger == TriggerNoKnownFace && settings.PersonDetection && settings.PersonReid,
		ReidThreshold: settings.ReidThreshold,
		LockAfter:     settings.lockAfter(),
	}, ReidFrame{
		Image:            img,
		Now:              now,
		Faces:            boxes,
		Persons:          v.Persons,
		TrustedFaceIndex: faceIndex,
		MatchedTrusted:   matchedTrusted,
		IdentityID:       identity.EmployeeID,
		IdentityName:     identity.Name,
		Authorized: func(id int64) bool {
			for _, template := range index {
				if template.EmployeeID == id {
					return true
				}
			}
			return false
		},
		DetectorIssue: detectorIssue,
	})
	v.TrustedPresent = result.TrustedPresent
	v.SessionMode = result.SessionMode
	v.ReidLowThreshold = result.ReidLowThreshold
	v.ReidScores = result.ReidScores
	v.ReidReason = result.ReidReason
	v.SessionActive = result.SessionActive
	v.TrustedName = result.TrustedName
	v.SessionSince = result.SessionSince
	v.GallerySize = result.GallerySize
	v.ReidSimilarity = result.ReidSimilarity
	v.MatchedPerson = result.MatchedPerson
	v.RegionBox = result.RegionBox
	v.RegionThreshold = result.RegionThreshold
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
	now := time.Now()
	if a.now != nil {
		now = a.now()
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
