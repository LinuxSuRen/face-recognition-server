package guard

import (
	"testing"

	"github.com/LinuxSuRen/face-recognition-server/internal/engine"
)

// bodyImage draws a face (skin tone) above a torso of the given colour, so
// the face-derived and person-derived torso windows both land on the torso.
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

func TestAppearanceSimilarity(t *testing.T) {
	red := bodyImage([3]uint8{200, 40, 40})
	blue := bodyImage([3]uint8{40, 40, 200})

	face := engine.Face{BBoxXYXY: [4]float32{80, 20, 160, 90}}
	person := engine.PersonBox{BBoxXYXY: [4]float32{50, 60, 190, 280}}

	redFaceSig := appearanceSignature(red, torsoFromFace(face, red.Width, red.Height))
	redPersonSig := appearanceSignature(red, torsoFromPerson(person, red.Width, red.Height))
	bluePersonSig := appearanceSignature(blue, torsoFromPerson(person, blue.Width, blue.Height))

	if redFaceSig == nil || redPersonSig == nil || bluePersonSig == nil {
		t.Fatalf("torso signatures must sample the torso: %v %v %v", redFaceSig, redPersonSig, bluePersonSig)
	}
	same := appearanceSimilarity(redFaceSig, redPersonSig)
	diff := appearanceSimilarity(redFaceSig, bluePersonSig)
	if same < 0.9 {
		t.Fatalf("same torso similarity = %.3f, want >= 0.9", same)
	}
	if diff > 0.5 {
		t.Fatalf("different torso similarity = %.3f, want <= 0.5", diff)
	}
}

func TestTorsoRectClampsToImage(t *testing.T) {
	face := engine.Face{BBoxXYXY: [4]float32{0, 0, 20, 20}}
	r := torsoFromFace(face, 200, 200)
	if r.x1 < 0 || r.y1 < 0 || r.x2 > 200 || r.y2 > 200 {
		t.Fatalf("torso rect must clamp to image: %+v", r)
	}
}
