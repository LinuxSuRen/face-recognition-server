package scheduler

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image/jpeg"
	"math"
	"slices"
	"time"

	"github.com/LinuxSuRen/face-recognition-server/internal/engine"
	"github.com/LinuxSuRen/face-recognition-server/internal/guard"
	"github.com/LinuxSuRen/face-recognition-server/internal/store"
)

type verdict struct {
	trusted, stranger bool
	width, height     int
	faces             []Detection
	persons           []engine.PersonBox
	jpeg              []byte
	ReidInfo
}

func (v verdict) triggered(trigger string) bool {
	switch trigger {
	case "unknown_face":
		return !v.trusted && v.stranger
	case "no_known_face":
		// A matched body can maintain, but never establish, trust.
		return !v.trusted && !v.TrustedPresent
	case "no_face":
		return !v.trusted && !v.stranger
	}
	return false
}

func (g *Guard) analyze(data []byte, at time.Time) (verdict, error) {
	// Compressed size alone does not bound decoded image allocations.
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > 4096 || cfg.Height > 4096 || cfg.Width*cfg.Height > 4096*2160 {
		return verdict{}, errors.New("invalid fleet frame")
	}
	img, err := jpeg.Decode(bytes.NewReader(data))
	if err != nil {
		return verdict{}, err
	}
	native := engine.FromGoImage(img)
	s := g.s
	version := s.model.ModelVersion()
	if version == "" || !g.live() {
		return verdict{}, engine.ErrEngineUnavailable
	}
	policy := g.device.Policy
	// Whole-body detections carry the presence of the trusted person while
	// the face is out of view. Without a model the session degrades to faces
	// and reports why; it never guesses trust from a missing detector.
	var persons []engine.PersonBox
	detectorIssue := ""
	if policy.PersonDetectionEnabled() {
		if s.person == nil || !s.person.PersonDetectionSupported() {
			detectorIssue = "detector_unavailable"
		} else if detected, detectErr := s.person.DetectPersons(native); detectErr != nil {
			detectorIssue = "inference_error"
		} else {
			persons = detected
		}
	}
	faces, err := s.model.Extract(native)
	if err != nil {
		return verdict{}, err
	}
	if !g.live() || version != s.model.ModelVersion() {
		return verdict{}, engine.ErrEngineUnavailable
	}
	owner, err := s.db.GetUser(g.ctx, g.device.OwnerID)
	if err != nil || !owner.Enabled {
		return verdict{}, errors.New("inactive fleet owner")
	}
	v := verdict{
		width: cfg.Width, height: cfg.Height, jpeg: data,
		faces: make([]Detection, 0, len(faces)), persons: persons,
	}
	// Login samples exclude disabled accounts, unbound employees, automatic
	// enrollment and personal samples made dormant by an employee binding.
	// An empty frame with no open session cannot start or maintain trust, so
	// it does not need the full sample set on every tick.
	var samples []store.UserFace
	var templates []store.MatchTemplate
	if len(faces) > 0 || g.session.Identity() != 0 {
		samples, err = s.db.AllUserFaces(g.ctx)
		if err != nil {
			return verdict{}, err
		}
		templates, err = s.db.ListUnboundEmployeeTemplates(g.ctx)
		if err != nil {
			return verdict{}, err
		}
	}
	// A session may only keep an identity that is still allowed and still has
	// live samples. Removing a trusted account therefore expires its session
	// on the next frame instead of waiting for the next policy change.
	trustedIDs := make(map[int64]struct{})
	for _, sample := range samples {
		if sample.UserID == owner.ID || slices.Contains(policy.TrustedUserIDs, sample.UserID) {
			trustedIDs[sample.UserID] = struct{}{}
		}
	}
	for _, template := range templates {
		if slices.Contains(policy.TrustedEmployeeIDs, template.EmployeeID) {
			trustedIDs[-template.EmployeeID] = struct{}{}
		}
	}
	// Resolve display names for the admin view: owner + trusted accounts +
	// trusted employees. Device owners never receive these names.
	names := map[int64]string{owner.ID: displayName(owner)}
	if len(policy.TrustedUserIDs) > 0 {
		accountNames, err := s.db.UserDisplayNames(g.ctx, policy.TrustedUserIDs)
		if err != nil {
			return verdict{}, err
		}
		for id, name := range accountNames {
			names[id] = name
		}
	}
	for _, template := range templates {
		if slices.Contains(policy.TrustedEmployeeIDs, template.EmployeeID) {
			names[-template.EmployeeID] = template.Name
		}
	}
	var identity int64
	trustedFaceIndex := -1
	var knownFaces []guard.LabelFace
	for i, face := range faces {
		det := Detection{Box: face.Face.BBoxXYXY, Status: "unknown"}
		id, score := identify(face.Embedding, samples, templates, version, s.threshold)
		// Accounts carry positive ids; employees carry negative ids so the two
		// id spaces never collide.
		trusted := (id > 0 && (id == owner.ID || slices.Contains(policy.TrustedUserIDs, id))) ||
			(id < 0 && slices.Contains(policy.TrustedEmployeeIDs, -id))
		if trusted {
			v.trusted = true
			det.Status = "known"
			det.Similarity = &score
			det.identity = id
			det.Name = names[id]
			knownFaces = append(knownFaces, guard.LabelFace{ID: id, BBox: face.Face.BBoxXYXY})
			// Keep the existing session when several trusted faces are visible.
			if trustedFaceIndex < 0 || id == g.session.Identity() {
				identity, trustedFaceIndex = id, i
			}
		} else {
			// Unusable faces are never evidence that the owner is alone.
			v.stranger = true
		}
		v.faces = append(v.faces, det)
	}
	// Label bodies with names for the admin view; pure display, never trust.
	if policy.PersonDetectionEnabled() && policy.PersonReidEnabled() {
		s.labeler.Label(g.ctx, s.db, s.reid, native, knownFaces, persons, names, policy.EffectiveReidThreshold())
	}
	faceBoxes := make([][4]float32, len(v.faces))
	for i := range v.faces {
		faceBoxes[i] = v.faces[i].Box
	}
	result := g.session.Update(s.reid, guard.ReidConfig{
		SessionMode:   policy.Trigger == "no_known_face" && policy.PersonDetectionEnabled() && policy.PersonReidEnabled(),
		ReidThreshold: policy.EffectiveReidThreshold(),
		LockAfter:     time.Duration(policy.LockAfterSeconds) * time.Second,
	}, guard.ReidFrame{
		Image:            native,
		Now:              at,
		Faces:            faceBoxes,
		Persons:          persons,
		TrustedFaceIndex: trustedFaceIndex,
		MatchedTrusted:   trustedFaceIndex >= 0,
		IdentityID:       identity,
		// The fleet projection deliberately carries no account names.
		IdentityName: "",
		Authorized: func(id int64) bool {
			_, ok := trustedIDs[id]
			return ok
		},
		DetectorIssue: detectorIssue,
	})
	v.ReidInfo = ReidInfo{
		TrustedPresent:   result.TrustedPresent,
		SessionActive:    result.SessionActive,
		SessionSince:     result.SessionSince,
		GallerySize:      result.GallerySize,
		ReidSimilarity:   result.ReidSimilarity,
		ReidScores:       result.ReidScores,
		MatchedPerson:    result.MatchedPerson,
		ReidLowThreshold: result.ReidLowThreshold,
		ReidReason:       result.ReidReason,
		SessionMode:      result.SessionMode,
		RegionBox:        result.RegionBox,
		RegionThreshold:  result.RegionThreshold,
	}
	return v, nil
}

// Rank all enabled account samples and employee templates before applying the
// device allowlist. A better match to an outsider, or a tie across identities,
// must not grant trust. Accounts return positive ids, employees negative ids.
// Use the unrounded known threshold (recognizer.Match uses the unknown gate).
func identify(query []float32, accounts []store.UserFace, employees []store.MatchTemplate, version string, threshold float64) (int64, float64) {
	var id int64
	best := math.Inf(-1)
	consider := func(candidate int64, dot, a, b float64) {
		if a <= 1e-12 || b <= 1e-12 {
			return
		}
		score := dot / math.Sqrt(a*b)
		if !(score >= threshold) || math.IsInf(score, 0) {
			return
		}
		if score > best {
			best, id = score, candidate
		} else if score == best && id != candidate {
			id = 0
		}
	}
	for _, f := range accounts {
		if f.ModelVersion != version || f.EmbeddingDim != len(query) || len(f.Embedding) != 4*len(query) {
			continue
		}
		var dot, a, b float64
		for i, value := range query {
			x := float64(value)
			y := float64(math.Float32frombits(binary.LittleEndian.Uint32(f.Embedding[4*i:])))
			dot += x * y
			a += x * x
			b += y * y
		}
		consider(f.UserID, dot, a, b)
	}
	for _, t := range employees {
		if t.ModelVersion != version || len(t.Embedding) != len(query) {
			continue
		}
		var dot, a, b float64
		for i, value := range query {
			x := float64(value)
			y := float64(t.Embedding[i])
			dot += x * y
			a += x * x
			b += y * y
		}
		consider(-t.EmployeeID, dot, a, b)
	}
	return id, best
}

func displayName(u *store.User) string {
	if u.DisplayName != "" {
		return u.DisplayName
	}
	return u.Username
}
