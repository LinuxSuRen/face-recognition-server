package guard

import (
	"math"

	"github.com/LinuxSuRen/face-recognition-server/internal/engine"
)

// associatedPerson requires a one-to-one association in both directions.
// In particular don't guess at a torso crop when two people overlap.
func associatedPerson(faces []FaceInfo, faceIndex int, persons []engine.PersonBox) int {
	contains := func(box engine.PersonBox, face FaceInfo) bool {
		x, y := (face.BBox[0]+face.BBox[2])/2, (face.BBox[1]+face.BBox[3])/2
		b := box.BBoxXYXY
		return b[0] <= x && x <= b[2] && b[1] <= y && y <= b[3]
	}
	found := -1
	for i, box := range persons {
		if !contains(box, faces[faceIndex]) {
			continue
		}
		if found >= 0 {
			return -1
		}
		for j, face := range faces {
			if j != faceIndex && contains(box, face) {
				return -1
			}
		}
		found = i
	}
	return found
}

// cosineSimilarity is the dot product of two L2-normalized embeddings.
func cosineSimilarity(a, b []float32) float64 {
	if len(a) != len(b) || len(a) == 0 {
		return 0
	}
	dot := 0.0
	for i := range a {
		dot += float64(a[i]) * float64(b[i])
	}
	return math.Max(-1, math.Min(1, dot))
}

const galleryLimit = 24

type gallery [][]float32

func (g gallery) best(embedding []float32) float64 {
	best := -1.0
	for _, sample := range g {
		best = math.Max(best, cosineSimilarity(sample, embedding))
	}
	return best
}

func (g *gallery) add(embedding []float32) {
	if g.best(embedding) >= 0.98 {
		return
	}
	if len(*g) == galleryLimit {
		copy(*g, (*g)[1:])
		*g = (*g)[:galleryLimit-1]
	}
	*g = append(*g, append([]float32(nil), embedding...))
}
