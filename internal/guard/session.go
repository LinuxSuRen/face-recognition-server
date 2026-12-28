package guard

import (
	"math"
	"time"

	"github.com/LinuxSuRen/face-recognition-server/internal/engine"
)

// ReidSession tracks one trusted person across frames, including a whole-body
// appearance gallery. It is shared by the local guard and the fleet device
// guard, which need the same trusted-person session semantics.
//
// Positive IDs are employees, negative IDs are platform accounts. Names are
// display-only and never used for authorization.
type ReidSession struct {
	id           int64
	name         string
	since        time.Time
	lostSince    time.Time
	lowLastFrame bool
	gallery      gallery
	region       *trustedRegion
}

// ReidConfig is the part of the guard settings that controls a session.
type ReidConfig struct {
	// SessionMode lets a matching body keep trust after the face is gone.
	// The caller decides when this is meaningful: the no_known_face trigger
	// with whole-body detection and ReID both enabled.
	SessionMode   bool
	ReidThreshold float64
	// LockAfter bounds how long a session survives without trusted evidence
	// and how quickly a static historical region is rejected.
	LockAfter time.Duration
}

// ReidFrame is one analyzed frame's session input.
type ReidFrame struct {
	Image            *engine.Image
	Now              time.Time
	Faces            [][4]float32
	Persons          []engine.PersonBox
	TrustedFaceIndex int
	MatchedTrusted   bool
	IdentityID       int64
	IdentityName     string
	// Authorized answers whether a session identity is still allowed to be
	// trusted. A nil function imposes no restriction.
	Authorized    func(id int64) bool
	DetectorIssue string
}

// ReidResult is the session evidence for one frame. It never contains
// embeddings or identity values; indexes refer to the frame's face and
// person slices.
type ReidResult struct {
	TrustedPresent   bool
	SessionActive    bool
	TrustedName      string
	SessionSince     string
	GallerySize      int
	ReidSimilarity   *float64
	ReidScores       []*float64
	MatchedPerson    *int
	ReidLowThreshold float64
	ReidReason       string
	SessionMode      bool
	RegionBox        *[4]float32
	RegionThreshold  float64
}

// Reset forgets the session, its appearance gallery and its region anchor.
func (s *ReidSession) Reset() { *s = ReidSession{} }

// Identity returns the current session subject, or zero when no session is
// open.
func (s *ReidSession) Identity() int64 { return s.id }

// Update runs the session state machine for one frame. Expire the session
// before considering the current body: the first frame after a long absence
// must not revive an old gallery.
func (s *ReidSession) Update(provider engine.PersonReidProvider, cfg ReidConfig, frame ReidFrame) ReidResult {
	v := ReidResult{
		TrustedPresent:   frame.TrustedFaceIndex >= 0,
		ReidLowThreshold: 0.8 * cfg.ReidThreshold,
		ReidScores:       make([]*float64, len(frame.Persons)),
		SessionMode:      cfg.SessionMode,
	}
	if !cfg.SessionMode {
		*s = ReidSession{}
		v.ReidReason = "disabled"
		if frame.MatchedTrusted && !v.TrustedPresent {
			v.ReidReason = "eyes_closed"
		}
		return v
	}
	if s.id != 0 && ((frame.Authorized != nil && !frame.Authorized(s.id)) ||
		(!s.lostSince.IsZero() && frame.Now.Sub(s.lostSince) >= cfg.LockAfter)) {
		*s = ReidSession{}
		if !v.TrustedPresent {
			v.ReidReason = "expired"
			return v
		}
	}
	if v.TrustedPresent && frame.IdentityID != s.id {
		*s = ReidSession{id: frame.IdentityID, name: frame.IdentityName, since: frame.Now}
	}
	// Only a clean detector miss may reuse the last confirmed position.
	previous := s.region
	s.region = nil
	switch {
	case frame.MatchedTrusted && !v.TrustedPresent:
		v.ReidReason = "eyes_closed"
	case frame.DetectorIssue != "":
		v.ReidReason = frame.DetectorIssue
	case provider == nil || !provider.PersonReidSupported():
		v.ReidReason = "reid_unavailable"
	case s.id == 0:
		v.ReidReason = "no_session"
	case v.TrustedPresent:
		i := associatedPersonBoxes(frame.Faces, frame.TrustedFaceIndex, frame.Persons)
		if i < 0 {
			v.ReidReason = "face_only"
			// The detector can lose the shoulders a frame before the face.
			// Keep the anchor only while that face is still inside it.
			if previous != nil && len(frame.Persons) == 0 && frame.Image != nil &&
				frame.Image.Width == previous.width && frame.Image.Height == previous.height &&
				associatedPersonBoxes(frame.Faces, frame.TrustedFaceIndex, []engine.PersonBox{previous.box}) == 0 {
				s.region = previous
			}
		} else {
			s.compare(provider, frame.Image, &v, i, frame.Persons, cfg.ReidThreshold)
		}
	case len(frame.Persons) == 0:
		v.ReidReason = "missing"
		if previous != nil && len(frame.Faces) == 0 && len(s.gallery) > 0 {
			previous.check(provider, frame.Image, &v, frame.Now, cfg, s.gallery)
			if v.ReidReason == "region_match" || v.ReidReason == "region_static" {
				s.region = previous
			}
		}
	case len(s.gallery) == 0:
		v.ReidReason = "no_session"
	default:
		s.compare(provider, frame.Image, &v, -1, frame.Persons, cfg.ReidThreshold)
	}
	if s.id == 0 {
		return v
	}
	// Low scores need two consecutive observations to report a mismatch.
	// Neither a borderline result nor a model fault cancels the original timer.
	s.lowLastFrame = !v.TrustedPresent && v.ReidSimilarity != nil && *v.ReidSimilarity < v.ReidLowThreshold && v.ReidReason != "inference_error"
	if v.TrustedPresent {
		s.lostSince = time.Time{}
	} else if s.lostSince.IsZero() {
		s.lostSince = frame.Now
	}
	v.SessionActive = true
	v.SessionSince = s.since.UTC().Format(time.RFC3339)
	v.TrustedName = s.name
	v.GallerySize = len(s.gallery)
	return v
}

// compare computes each crop once against the pre-frame gallery. Only a
// face-confirmed, unambiguous crop may become a new sample after scoring.
func (s *ReidSession) compare(provider engine.PersonReidProvider, img *engine.Image, v *ReidResult, owner int, persons []engine.PersonBox, high float64) {
	var sample []float32
	var bestEmbedding []float32
	best := -1
	failed := false
	for i, box := range persons {
		if len(s.gallery) == 0 && i != owner {
			continue
		}
		emb, err := provider.EmbedPerson(img, box)
		if err != nil || !validAppearance(emb) || (len(s.gallery) > 0 && len(emb) != len(s.gallery[0])) {
			failed = true
			continue
		}
		if i == owner {
			sample = append([]float32(nil), emb...)
		}
		if len(s.gallery) == 0 {
			continue
		}
		score := s.gallery.best(emb)
		v.ReidScores[i] = &score
		if best == -1 || score > *v.ReidScores[best] {
			best = i
			bestEmbedding = emb
		}
	}
	if owner >= 0 {
		v.MatchedPerson = &owner
		v.ReidSimilarity = v.ReidScores[owner]
		switch {
		case sample == nil:
			v.ReidReason = "inference_error"
		case len(s.gallery) == 0:
			v.ReidReason = "face_seed"
		default:
			v.ReidReason = "face_update"
		}
		if sample != nil {
			s.gallery.add(sample)
			s.region = newTrustedRegion(img, persons[owner], sample)
		}
		return
	}
	if best >= 0 {
		v.ReidSimilarity = v.ReidScores[best]
	}
	switch {
	case best >= 0 && *v.ReidSimilarity >= high:
		v.ReidReason = "match"
		v.TrustedPresent = true
		v.MatchedPerson = &best
		s.region = newTrustedRegion(img, persons[best], bestEmbedding)
	case failed:
		v.ReidReason = "inference_error"
	case s.lowLastFrame && *v.ReidSimilarity < v.ReidLowThreshold:
		v.ReidReason = "mismatch"
	default:
		v.ReidReason = "uncertain"
	}
}

func validAppearance(emb []float32) bool {
	var norm float64
	for _, x := range emb {
		norm += float64(x) * float64(x)
	}
	return norm > 0 && !math.IsInf(norm, 0)
}
