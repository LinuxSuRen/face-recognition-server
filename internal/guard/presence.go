package guard

import (
	"math"
	"time"

	"github.com/LinuxSuRen/face-recognition-server/internal/engine"
)

const (
	// presenceGridWidth/Height is the downscaled grid used for frame-difference
	// motion detection; it is cheap and insensitive to pixel noise.
	presenceGridWidth  = 64
	presenceGridHeight = 48
	// motionThreshold is the mean absolute luma difference (0-255) between
	// two consecutive frames that counts as "the scene is moving". A head
	// turn or a person shifting in the chair is well above this; camera
	// sensor noise and auto-exposure drift stay below it after the global
	// brightness offset is removed.
	motionThreshold = 2.5
	// presenceLinger keeps "somebody is here" true for a while after the
	// last face or movement: a brief head turn must not look like an empty
	// room.
	presenceLinger = 10 * time.Second
)

// motionDetector compares downscaled grayscale frames to tell whether
// something moved in front of the camera even when no face is detected.
type motionDetector struct {
	prev []float64
}

// observe returns the frame-difference score between the current image and
// the previous one (0 on the first frame).
func (d *motionDetector) observe(img *engine.Image) float64 {
	current := downscaleLuma(img)
	if len(current) == 0 {
		return 0
	}
	if d.prev == nil {
		d.prev = current
		return 0
	}
	// subtract the global brightness so auto-exposure changes do not count
	// as movement
	currentMean, previousMean := average(current), average(d.prev)
	sum := 0.0
	for index := range current {
		sum += math.Abs((current[index] - currentMean) - (d.prev[index] - previousMean))
	}
	score := sum / float64(len(current))
	d.prev = current
	return score
}

// downscaleLuma averages the image into a small grayscale grid.
func downscaleLuma(img *engine.Image) []float64 {
	if img == nil || img.Width < presenceGridWidth || img.Height < presenceGridHeight {
		return nil
	}
	grid := make([]float64, presenceGridWidth*presenceGridHeight)
	for oy := 0; oy < presenceGridHeight; oy++ {
		y0 := oy * img.Height / presenceGridHeight
		y1 := (oy + 1) * img.Height / presenceGridHeight
		for ox := 0; ox < presenceGridWidth; ox++ {
			x0 := ox * img.Width / presenceGridWidth
			x1 := (ox + 1) * img.Width / presenceGridWidth
			sum, count := 0.0, 0
			for y := y0; y < y1; y++ {
				for x := x0; x < x1; x++ {
					r, g, b := img.At(x, y)
					sum += 0.299*float64(r) + 0.587*float64(g) + 0.114*float64(b)
					count++
				}
			}
			if count > 0 {
				grid[oy*presenceGridWidth+ox] = sum / float64(count)
			}
		}
	}
	return grid
}

func average(values []float64) float64 {
	if len(values) == 0 {
		return 0
	}
	sum := 0.0
	for _, value := range values {
		sum += value
	}
	return sum / float64(len(values))
}
