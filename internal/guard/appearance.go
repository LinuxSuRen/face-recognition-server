package guard

import (
	"math"

	"github.com/LinuxSuRen/face-recognition-server/internal/engine"
)

// appearanceBins quantizes HSV into hue x saturation x value bins. The
// histogram over a person's torso is the cheap appearance signature used to
// tell "the same person is still here" from "somebody else took the seat"
// while the face is out of view. A full re-identification model can replace
// this later without changing the guard decision logic.
const (
	appearanceHueBins        = 8
	appearanceSaturationBins = 4
	appearanceValueBins      = 4
	appearanceBinCount       = appearanceHueBins * appearanceSaturationBins * appearanceValueBins
)

// appearanceRect is an axis-aligned sampling rectangle.
type appearanceRect struct {
	x1, y1, x2, y2 int
}

// torsoFromFace derives the chest/torso window under a face box.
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

// torsoFromPerson derives the torso window from a whole-body box.
func torsoFromPerson(box engine.PersonBox, width, height int) appearanceRect {
	x1, y1, x2, y2 := box.BBoxXYXY[0], box.BBoxXYXY[1], box.BBoxXYXY[2], box.BBoxXYXY[3]
	top := y1 + (y2-y1)*0.15
	bottom := y1 + (y2-y1)*0.55
	return clampRect(appearanceRect{
		x1: int(x1),
		y1: int(top),
		x2: int(x2),
		y2: int(bottom),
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

// appearanceSignature builds the normalized HSV histogram of a rectangle.
func appearanceSignature(img *engine.Image, r appearanceRect) []float32 {
	if r.x2 <= r.x1 || r.y2 <= r.y1 {
		return nil
	}
	hist := make([]float32, appearanceBinCount)
	total := 0
	for y := r.y1; y < r.y2; y += 2 {
		for x := r.x1; x < r.x2; x += 2 {
			r8, g8, b8 := img.At(x, y)
			index := hsvBin(float64(r8), float64(g8), float64(b8))
			hist[index]++
			total++
		}
	}
	if total == 0 {
		return nil
	}
	for i := range hist {
		hist[i] /= float32(total)
	}
	return hist
}

// hsvBin maps an RGB pixel to the quantized appearance bin.
func hsvBin(r, g, b float64) int {
	r /= 255
	g /= 255
	b /= 255
	maxV := math.Max(r, math.Max(g, b))
	minV := math.Min(r, math.Min(g, b))
	delta := maxV - minV

	value := maxV
	saturation := 0.0
	if maxV > 0 {
		saturation = delta / maxV
	}

	hue := 0.0
	if delta > 0 {
		switch {
		case maxV == r:
			hue = 60 * (g - b) / delta
		case maxV == g:
			hue = 60*(b-r)/delta + 120
		default:
			hue = 60*(r-g)/delta + 240
		}
		if hue < 0 {
			hue += 360
		}
	}

	hueBin := int(hue / (360.0 / appearanceHueBins))
	satBin := int(saturation * appearanceSaturationBins)
	valBin := int(value * appearanceValueBins)
	if hueBin >= appearanceHueBins {
		hueBin = appearanceHueBins - 1
	}
	if satBin >= appearanceSaturationBins {
		satBin = appearanceSaturationBins - 1
	}
	if valBin >= appearanceValueBins {
		valBin = appearanceValueBins - 1
	}
	return (hueBin*appearanceSaturationBins+satBin)*appearanceValueBins + valBin
}

// appearanceSimilarity is the histogram intersection in [0,1].
func appearanceSimilarity(a, b []float32) float64 {
	if len(a) != appearanceBinCount || len(b) != appearanceBinCount {
		return 0
	}
	similarity := 0.0
	for i := range a {
		if a[i] < b[i] {
			similarity += float64(a[i])
		} else {
			similarity += float64(b[i])
		}
	}
	return similarity
}
