package guard

import (
	"math"
	"time"

	"github.com/LinuxSuRen/face-recognition-server/internal/engine"
	"github.com/LinuxSuRen/face-recognition-server/internal/recognizer"
)

// personSession belongs to one run and one trusted subject. Positive IDs are
// employees, negative IDs are platform accounts. Names are display-only.
type personSession struct {
	id           int64
	name         string
	since        time.Time
	lostSince    time.Time
	lowLastFrame bool
	gallery      gallery
	region       *trustedRegion
}

func (s *personSession) authorized(index []recognizer.Template) bool {
	for _, t := range index {
		if t.EmployeeID == s.id {
			s.name = t.Name
			return true
		}
	}
	return false
}

// updateSession runs under frameMu. Expire before considering the current
// body: the first frame after a long absence must not revive an old gallery.
func (a *FaceAnalyzer) updateSession(v *Verdict, img *engine.Image, now time.Time, settings Settings, index []recognizer.Template, identity recognizer.Result, faceIndex int, matchedTrusted bool, detectorIssue string) {
	s := &a.session
	v.ReidLowThreshold = 0.8 * settings.ReidThreshold
	v.ReidScores = make([]*float64, len(v.Persons))
	v.TrustedPresent = faceIndex >= 0
	v.SessionMode = settings.Trigger == TriggerNoKnownFace && settings.PersonDetection && settings.PersonReid
	if !v.SessionMode {
		*s = personSession{}
		v.ReidReason = "disabled"
		if matchedTrusted && !v.TrustedPresent {
			v.ReidReason = "eyes_closed"
		}
		return
	}
	if s.id != 0 && (!s.authorized(index) || (!s.lostSince.IsZero() && now.Sub(s.lostSince) >= settings.lockAfter())) {
		*s = personSession{}
		if !v.TrustedPresent {
			v.ReidReason = "expired"
			return
		}
	}
	if v.TrustedPresent && identity.EmployeeID != s.id {
		*s = personSession{id: identity.EmployeeID, name: identity.Name, since: now}
	}
	// Only a clean detector miss may reuse the last confirmed position.
	previous := s.region
	s.region = nil
	switch {
	case matchedTrusted && !v.TrustedPresent:
		v.ReidReason = "eyes_closed"
	case detectorIssue != "":
		v.ReidReason = detectorIssue
	case a.reidProvider == nil || !a.reidProvider.PersonReidSupported():
		v.ReidReason = "reid_unavailable"
	case s.id == 0:
		v.ReidReason = "no_session"
	case v.TrustedPresent:
		i := associatedPerson(v.Faces, faceIndex, v.Persons)
		if i < 0 {
			v.ReidReason = "face_only"
			// The detector can lose the shoulders a frame before the face.
			// Keep the anchor only while that face is still inside it.
			if previous != nil && len(v.Persons) == 0 && img.Width == previous.width && img.Height == previous.height &&
				associatedPerson(v.Faces, faceIndex, []engine.PersonBox{previous.box}) == 0 {
				s.region = previous
			}
		} else {
			s.compare(a.reidProvider, img, v, i, settings.ReidThreshold)
		}
	case len(v.Persons) == 0:
		v.ReidReason = "missing"
		if previous != nil && len(v.Faces) == 0 && len(s.gallery) > 0 {
			previous.check(a.reidProvider, img, v, now, settings, s.gallery)
			if v.ReidReason == "region_match" || v.ReidReason == "region_static" {
				s.region = previous
			}
		}
	case len(s.gallery) == 0:
		v.ReidReason = "no_session"
	default:
		s.compare(a.reidProvider, img, v, -1, settings.ReidThreshold)
	}
	if s.id == 0 {
		return
	}
	// Low scores need two consecutive observations to report a mismatch.
	// Neither a borderline result nor a model fault cancels the original timer.
	s.lowLastFrame = !v.TrustedPresent && v.ReidSimilarity != nil && *v.ReidSimilarity < v.ReidLowThreshold && v.ReidReason != "inference_error"
	if v.TrustedPresent {
		s.lostSince = time.Time{}
	} else if s.lostSince.IsZero() {
		s.lostSince = now
	}
	v.SessionActive = true
	v.SessionSince = s.since.UTC().Format(time.RFC3339)
	v.TrustedName = s.name
	v.GallerySize = len(s.gallery)
}

// compare computes each crop once against the pre-frame gallery. Only a
// face-confirmed, unambiguous crop may become a new sample after scoring.
func (s *personSession) compare(provider engine.PersonReidProvider, img *engine.Image, v *Verdict, owner int, high float64) {
	var sample []float32
	var bestEmbedding []float32
	best := -1
	failed := false
	for i, box := range v.Persons {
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
			s.region = newTrustedRegion(img, v.Persons[owner], sample)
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
		s.region = newTrustedRegion(img, v.Persons[best], bestEmbedding)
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
