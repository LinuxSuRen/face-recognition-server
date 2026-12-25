package guard

import "github.com/LinuxSuRen/face-recognition-server/internal/engine"

// appearanceRect is an axis-aligned sampling rectangle.
type appearanceRect struct {
	x1, y1, x2, y2 int
}

// torsoFromFace derives the chest/torso window under a face box, used as the
// re-identification crop when no whole-body box contains the face.
func torsoFromFace(face engine.Face, width, height int) appearanceRect {
	box := face.BBoxXYXY
	w := float64(box[2] - box[0])
	h := float64(box[3] - box[1])
	cx := float64(box[0]+box[2]) / 2
	top := float64(box[3])
	tw := w * 1.8
	th := h * 2.2
	return clampRect(appearanceRect{
		x1: int(cx - tw/2),
		y1: int(top),
		x2: int(cx + tw/2),
		y2: int(top + th),
	}, width, height)
}

func clampRect(r appearanceRect, width, height int) appearanceRect {
	if r.x1 < 0 {
		r.x1 = 0
	}
	if r.y1 < 0 {
		r.y1 = 0
	}
	if r.x2 > width {
		r.x2 = width
	}
	if r.y2 > height {
		r.y2 = height
	}
	return r
}

// personBoxFromRect converts a sampling rectangle into a whole-body box for
// the re-identification embedder.
func personBoxFromRect(r appearanceRect) engine.PersonBox {
	return engine.PersonBox{BBoxXYXY: [4]float32{
		float32(r.x1), float32(r.y1), float32(r.x2), float32(r.y2),
	}}
}

// personBoxFromFace returns the whole-body box that contains the face centre;
// when none does, it falls back to the torso window under the face so a
// face-only frame can still seed the re-identification appearance.
func personBoxFromFace(face engine.Face, persons []engine.PersonBox, width, height int) engine.PersonBox {
	cx := (face.BBoxXYXY[0] + face.BBoxXYXY[2]) / 2
	cy := (face.BBoxXYXY[1] + face.BBoxXYXY[3]) / 2
	for _, person := range persons {
		if cx >= person.BBoxXYXY[0] && cx <= person.BBoxXYXY[2] &&
			cy >= person.BBoxXYXY[1] && cy <= person.BBoxXYXY[3] {
			return person
		}
	}
	return personBoxFromRect(torsoFromFace(face, width, height))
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
	return dot
}
