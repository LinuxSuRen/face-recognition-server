package guard

import (
	"testing"

	"github.com/LinuxSuRen/face-recognition-server/internal/engine"
)

func TestAssociatedPersonRequiresOneToOneMatch(t *testing.T) {
	face := FaceInfo{BBox: [4]float32{80, 20, 160, 90}}
	body := engine.PersonBox{BBoxXYXY: [4]float32{50, 10, 200, 300}}
	other := engine.PersonBox{BBoxXYXY: [4]float32{200, 10, 230, 300}}
	for _, tc := range []struct {
		faces   []FaceInfo
		persons []engine.PersonBox
		want    int
	}{
		{[]FaceInfo{face}, []engine.PersonBox{other, body}, 1},
		{[]FaceInfo{face}, []engine.PersonBox{other}, -1},
		{[]FaceInfo{face}, nil, -1},
		{[]FaceInfo{face}, []engine.PersonBox{body, body}, -1},
		{[]FaceInfo{face, face}, []engine.PersonBox{body}, -1},
	} {
		if got := associatedPerson(tc.faces, 0, tc.persons); got != tc.want {
			t.Fatalf("association: got %d, want %d", got, tc.want)
		}
	}
}

func TestGalleryBoundsAndClonesDistinctSamples(t *testing.T) {
	var g gallery
	for i := 0; i <= galleryLimit; i++ {
		emb := make([]float32, galleryLimit+1)
		emb[i] = 1
		g.add(emb)
		g.add(emb)
		emb[i] = 0
	}
	if len(g) != galleryLimit || g[0][1] != 1 || g[galleryLimit-1][galleryLimit] != 1 {
		t.Fatal("gallery must keep distinct owned samples, newest 24 only")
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
