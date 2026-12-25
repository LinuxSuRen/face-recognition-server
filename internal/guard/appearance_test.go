package guard

import (
	"testing"

	"github.com/LinuxSuRen/face-recognition-server/internal/engine"
)

// bodyImage draws a face (skin tone) above a torso of the given colour, so
// the face-derived torso window and the whole-body box both land on the torso.
func bodyImage(torso [3]uint8) *engine.Image {
	img := engine.NewImage(240, 320)
	for y := 0; y < 320; y++ {
		for x := 0; x < 240; x++ {
			img.Set(x, y, 60, 60, 60)
		}
	}
	for y := 20; y <= 90; y++ { // face
		for x := 80; x <= 160; x++ {
			img.Set(x, y, 200, 150, 120)
		}
	}
	for y := 95; y <= 280; y++ { // torso
		for x := 50; x <= 190; x++ {
			img.Set(x, y, torso[0], torso[1], torso[2])
		}
	}
	return img
}

func TestTorsoRectClampsToImage(t *testing.T) {
	face := engine.Face{BBoxXYXY: [4]float32{0, 0, 20, 20}}
	r := torsoFromFace(face, 200, 200)
	if r.x1 < 0 || r.y1 < 0 || r.x2 > 200 || r.y2 > 200 {
		t.Fatalf("torso rect must clamp to image: %+v", r)
	}
}

func TestPersonBoxFromFaceUsesContainingBody(t *testing.T) {
	face := engine.Face{BBoxXYXY: [4]float32{80, 20, 160, 90}}
	body := engine.PersonBox{BBoxXYXY: [4]float32{50, 10, 200, 300}}
	got := personBoxFromFace(face, []engine.PersonBox{body}, 240, 320)
	if got != body {
		t.Fatalf("a body containing the face centre must be preferred: %+v", got)
	}
}

func TestPersonBoxFromFaceFallsBackToTorso(t *testing.T) {
	face := engine.Face{BBoxXYXY: [4]float32{80, 20, 160, 90}}
	got := personBoxFromFace(face, nil, 240, 320)
	if got.BBoxXYXY[2]-got.BBoxXYXY[0] <= 0 || got.BBoxXYXY[3]-got.BBoxXYXY[1] <= 0 {
		t.Fatalf("face-only fallback must yield a non-empty torso box: %+v", got)
	}
}

func TestCosineSimilarity(t *testing.T) {
	if got := cosineSimilarity([]float32{1, 0}, []float32{1, 0}); got != 1 {
		t.Fatalf("identical vectors must have cosine 1, got %f", got)
	}
	if got := cosineSimilarity([]float32{1, 0}, []float32{0, 1}); got != 0 {
		t.Fatalf("orthogonal vectors must have cosine 0, got %f", got)
	}
	if got := cosineSimilarity([]float32{1}, []float32{1, 0}); got != 0 {
		t.Fatalf("mismatched lengths must have cosine 0, got %f", got)
	}
}
