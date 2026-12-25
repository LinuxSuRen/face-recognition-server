package guard

import (
	"math"
	"time"

	"github.com/LinuxSuRen/face-recognition-server/internal/engine"
)

// trustedRegion is a fixed reference from a real, matched detection. A crop
// can neither move the reference nor teach the session a new appearance.
type trustedRegion struct {
	box           engine.PersonBox
	width, height int
	reference     []float32
	previous      regionGrid
	lastMotion    time.Time
}

func newTrustedRegion(img *engine.Image, box engine.PersonBox, emb []float32) *trustedRegion {
	b := box.BBoxXYXY
	for i, x := range b {
		limit := img.Width
		if i%2 == 1 {
			limit = img.Height
		}
		if math.IsNaN(float64(x)) || math.IsInf(float64(x), 0) {
			return nil
		}
		b[i] = max(0, min(x, float32(limit)))
	}
	if b[2]-b[0] < 32 || b[3]-b[1] < 32 {
		return nil
	}
	box.BBoxXYXY = b
	return &trustedRegion{box: box, width: img.Width, height: img.Height, reference: append([]float32(nil), emb...), previous: sampleRegion(img, b)}
}

func (r *trustedRegion) check(provider engine.PersonReidProvider, img *engine.Image, v *Verdict, now time.Time, settings Settings, samples gallery) {
	if img.Width != r.width || img.Height != r.height {
		return
	}
	b := r.box.BBoxXYXY
	v.RegionBox = &b
	// Background crops have no detector confidence. Require a stronger match
	// than ordinary detections, against both the last body and a face sample.
	v.RegionThreshold = math.Max(0.80, settings.ReidThreshold)
	emb, err := provider.EmbedPerson(img, r.box)
	if err != nil || len(emb) != len(r.reference) || !validAppearance(emb) {
		v.ReidReason = "inference_error"
		return
	}
	score := math.Min(cosineSimilarity(r.reference, emb), samples.best(emb))
	v.ReidSimilarity = &score
	if score < v.RegionThreshold {
		v.ReidReason = "region_low"
		return
	}
	current := sampleRegion(img, b)
	if current.moved(r.previous) {
		r.lastMotion = now
	}
	r.previous = current
	// A stationary crop, even a high-scoring one, cannot keep the desktop
	// unlocked indefinitely. Motion alone is never sufficient either.
	if r.lastMotion.IsZero() || now.Sub(r.lastMotion) >= min(3*time.Second, settings.lockAfter()) {
		v.ReidReason = "region_static"
		return
	}
	v.TrustedPresent = true
	v.ReidReason = "region_match"
}

// Average small patches on a 16x16 grid inside the box, excluding its edges.
// Compare mean-centered luma to reject global exposure changes and JPEG noise.
type regionGrid [256]int

func sampleRegion(img *engine.Image, b [4]float32) (out regionGrid) {
	total := 0
	for i := range out {
		x := int(b[0] + (b[2]-b[0])*float32(i%16+2)/19)
		y := int(b[1] + (b[3]-b[1])*float32(i/16+2)/19)
		for dy := -1; dy <= 1; dy++ {
			for dx := -1; dx <= 1; dx++ {
				red, g, blue := img.At(x+dx, y+dy)
				out[i] += int(red) + 2*int(g) + int(blue)
			}
		}
		out[i] /= 36
		total += out[i]
	}
	for i := range out {
		out[i] -= total / len(out)
	}
	return out
}
func (g regionGrid) moved(prev regionGrid) bool {
	changed, texture := 0, 0
	for i, x := range g {
		if x > 12 || x < -12 {
			texture++
		}
		if d := x - prev[i]; d > 16 || d < -16 {
			changed++
		}
	}
	return texture >= 16 && changed >= 8
}
