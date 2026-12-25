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

	// session state: once a trusted awake face is seen, the guard keeps
	// trusting the person while a body is in frame and its appearance matches
	// the recorded re-identification embedding. There is no fixed expiry; the
	// session ends only when the body leaves the frame (the trigger arms) or
	// the appearance changes (somebody else took the seat).
	sessionMu         sync.Mutex
	sessionActive     bool
	sessionPersonName string
	sessionEmbedding  []float32
	sessionSince      time.Time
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

	// whole-body detections carry the presence of the trusted person while the
	// face is out of view (head down, turned away)
	var persons []engine.PersonBox
	if settings.PersonDetection && a.personProvider != nil && a.personProvider.PersonDetectionSupported() {
		if detected, detectErr := a.personProvider.DetectPersons(img); detectErr == nil {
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
	trustedAwake := false
	eyesClosedTrusted := false
	var identityFace engine.Face
	var identityName string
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
				// resting with eyes closed is not a present user: the identity
				// stays in the audit, but the trigger arms regardless of the
				// body session
				info.Status = "eyes_closed"
				info.Name = result.Name
				info.Similarity = result.Similarity
				verdict.Unknown++
				eyesClosedTrusted = true
			} else {
				info.Status = "known"
				info.Name = result.Name
				info.Similarity = result.Similarity
				verdict.Known++
				trustedAwake = true
				identityFace = face.Face
				identityName = result.Name
			}
		} else {
			info.Status = "unknown"
			info.Similarity = result.Similarity
			verdict.Unknown++
		}
		verdict.Faces = append(verdict.Faces, info)
	}

	// Open (or refresh) the trusted-person session from a recognised awake
	// face, recording the person's re-identification appearance.
	if trustedAwake {
		a.recordSession(now, identityName, a.embedIdentity(img, identityFace, persons))
	}

	// Compute the body-vs-session appearance similarity every frame (even
	// while a face is in view) so the UI can show the re-identification
	// decision as it happens, not only when the face is hidden.
	reidSimilarity := -1.0
	if settings.PersonReid && a.reidProvider != nil && a.reidProvider.PersonReidSupported() &&
		a.hasSession() && len(persons) > 0 {
		reidSimilarity = a.bestPersonMatch(img, persons)
	}

	// Maintain the session. A trusted awake face is present by definition.
	// Otherwise, while the body is still in frame, the session keeps trust if
	// its appearance matches the recorded one (or re-identification is
	// disabled). A stranger's face in the frame does not end the session — the
	// guard only cares whether the trusted person is present.
	trustedPresent := false
	switch {
	case trustedAwake:
		trustedPresent = true
	case eyesClosedTrusted:
		// the trusted person is resting with closed eyes: treat as absent
		trustedPresent = false
	case a.hasSession() && settings.PersonDetection && len(persons) > 0:
		if !settings.PersonReid || a.reidProvider == nil || !a.reidProvider.PersonReidSupported() {
			// re-identification disabled: any body keeps the trust
			trustedPresent = true
		} else if reidSimilarity >= settings.ReidThreshold {
			trustedPresent = true
		} else {
			// somebody else took the seat: drop the session
			a.endSession()
		}
	}
	verdict.TrustedPresent = trustedPresent
	verdict.SessionActive = a.hasSession()
	verdict.TrustedName = a.sessionName()
	verdict.ReidSimilarity = reidSimilarity

	if !matchedTrusted {
		// no trusted face in this frame: a returning face starts with a clean
		// eye-state window instead of inheriting an old closed streak
		a.resetEyes()
	}
	return verdict, nil
}

// embedIdentity returns the re-identification embedding of the person the
// trusted face belongs to: the whole-body box containing the face, or the
// torso window under the face when no body box is available.
func (a *FaceAnalyzer) embedIdentity(img *engine.Image, face engine.Face, persons []engine.PersonBox) []float32 {
	if a.reidProvider == nil || !a.reidProvider.PersonReidSupported() {
		return nil
	}
	box := personBoxFromFace(face, persons, img.Width, img.Height)
	embedding, err := a.reidProvider.EmbedPerson(img, box)
	if err != nil {
		return nil
	}
	return embedding
}

// bestPersonMatch returns the highest cosine similarity between the session
// embedding and any detected person's embedding, or -1 when nothing matches.
func (a *FaceAnalyzer) bestPersonMatch(img *engine.Image, persons []engine.PersonBox) float64 {
	template := a.sessionEmbeddingCopy()
	if template == nil {
		return -1
	}
	best := -1.0
	for _, person := range persons {
		embedding, err := a.reidProvider.EmbedPerson(img, person)
		if err != nil || embedding == nil {
			continue
		}
		if similarity := cosineSimilarity(template, embedding); similarity > best {
			best = similarity
		}
	}
	return best
}

func (a *FaceAnalyzer) recordSession(now time.Time, name string, embedding []float32) {
	a.sessionMu.Lock()
	defer a.sessionMu.Unlock()
	a.sessionActive = true
	a.sessionSince = now
	if name != "" {
		a.sessionPersonName = name
	}
	if embedding != nil {
		a.sessionEmbedding = embedding
	}
}

func (a *FaceAnalyzer) endSession() {
	a.sessionMu.Lock()
	a.sessionActive = false
	a.sessionEmbedding = nil
	a.sessionSince = time.Time{}
	a.sessionMu.Unlock()
}

func (a *FaceAnalyzer) hasSession() bool {
	a.sessionMu.Lock()
	defer a.sessionMu.Unlock()
	return a.sessionActive
}

func (a *FaceAnalyzer) sessionName() string {
	a.sessionMu.Lock()
	defer a.sessionMu.Unlock()
	return a.sessionPersonName
}

func (a *FaceAnalyzer) sessionEmbeddingCopy() []float32 {
	a.sessionMu.Lock()
	defer a.sessionMu.Unlock()
	if a.sessionEmbedding == nil {
		return nil
	}
	return append([]float32(nil), a.sessionEmbedding...)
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
