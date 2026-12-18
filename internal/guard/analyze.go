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
	// platform cannot measure idleness and the policy stays inactive.
	idle screenlock.IdleFunc
	// now overrides the clock in tests.
	now func() time.Time

	mu         sync.Mutex
	eyeSamples []eyeSample

	motion       motionDetector
	lastPresence time.Time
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
	return analyzer.analyze
}

// analyze extracts the faces of one frame and classifies each one.
//
// The guard is stricter than the interactive recognition view: a similarity
// between the unknown and known thresholds is a suspicious near-miss, so it
// counts as a stranger and can arm the lock. Only a similarity at or above
// the known threshold is a trusted face.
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
	verdict := Verdict{Faces: make([]FaceInfo, 0, len(faces)), Present: present, Motion: motion}
	matchedTrusted := false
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
			}
		} else {
			info.Status = "unknown"
			info.Similarity = result.Similarity
			verdict.Unknown++
		}
		verdict.Faces = append(verdict.Faces, info)
	}
	if !matchedTrusted {
		// no trusted face in this frame: a returning face starts with a clean
		// eye-state window instead of inheriting an old closed streak
		a.resetEyes()
	}
	return verdict, nil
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
