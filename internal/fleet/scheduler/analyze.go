package scheduler

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image/jpeg"
	"math"
	"slices"

	"github.com/LinuxSuRen/face-recognition-server/internal/engine"
	"github.com/LinuxSuRen/face-recognition-server/internal/store"
)

type verdict struct {
	trusted, stranger bool
	width, height     int
	faces             []Detection
	jpeg              []byte
}

func (v verdict) triggered(trigger string) bool {
	switch trigger {
	case "unknown_face":
		return !v.trusted && v.stranger
	case "no_known_face":
		return !v.trusted
	case "no_face":
		return !v.trusted && !v.stranger
	}
	return false
}

func (g *Guard) analyze(data []byte) (verdict, error) {
	// Compressed size alone does not bound decoded image allocations.
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > 4096 || cfg.Height > 4096 || cfg.Width*cfg.Height > 4096*2160 {
		return verdict{}, errors.New("invalid fleet frame")
	}
	img, err := jpeg.Decode(bytes.NewReader(data))
	if err != nil {
		return verdict{}, err
	}
	s := g.s
	version := s.model.ModelVersion()
	if version == "" || !g.live() {
		return verdict{}, engine.ErrEngineUnavailable
	}
	faces, err := s.model.Extract(engine.FromGoImage(img))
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
	v := verdict{width: cfg.Width, height: cfg.Height, jpeg: data, faces: make([]Detection, 0, len(faces))}
	if len(faces) == 0 {
		return v, nil
	}
	// Login samples exclude disabled accounts, unbound employees, automatic
	// enrollment and personal samples made dormant by an employee binding.
	samples, err := s.db.AllUserFaces(g.ctx)
	if err != nil {
		return verdict{}, err
	}
	for _, face := range faces {
		det := Detection{Box: face.Face.BBoxXYXY, Status: "unknown"}
		id, score := identify(face.Embedding, samples, version, s.threshold)
		if id > 0 && (id == owner.ID || slices.Contains(g.device.Policy.TrustedUserIDs, id)) {
			v.trusted = true
			det.Status = "known"
			det.Similarity = &score
		} else {
			// Unusable faces are never evidence that the owner is alone.
			v.stranger = true
		}
		v.faces = append(v.faces, det)
	}
	return v, nil
}

// Rank all enabled account samples before applying the device allowlist. A
// better match to an outsider, or a tie across accounts, must not grant trust.
// Use the unrounded known threshold (recognizer.Match uses the unknown gate).
func identify(query []float32, samples []store.UserFace, version string, threshold float64) (int64, float64) {
	var id int64
	best := math.Inf(-1)
	for _, f := range samples {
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
		if a <= 1e-12 || b <= 1e-12 {
			continue
		}
		score := dot / math.Sqrt(a*b)
		if !(score >= threshold) || math.IsInf(score, 0) {
			continue
		}
		if score > best {
			best, id = score, f.UserID
		} else if score == best && id != f.UserID {
			id = 0
		}
	}
	return id, best
}
