//go:build cgo

package onnxrt

import (
	"testing"

	"github.com/LinuxSuRen/face-recognition-server/internal/engine"
)

func TestEyePatchInputShapeAndChannels(t *testing.T) {
	img := engine.NewImage(64, 64)
	for y := 0; y < 64; y++ {
		for x := 0; x < 64; x++ {
			img.Set(x, y, 200, 120, 60)
		}
	}
	input := eyePatchInput(img, 32, 32, 24, 0)
	size := eyeStateInputSize * eyeStateInputSize
	if len(input) != 3*size {
		t.Fatalf("input length = %d", len(input))
	}
	// BGR order: blue channel first, red channel last
	if input[0] > -0.2 || input[2*size] < 0.2 {
		t.Fatalf("channels must be BGR: b=%v r=%v", input[0], input[2*size])
	}
}

func TestEyeLuminanceSamplesTheCrop(t *testing.T) {
	img := engine.NewImage(64, 64)
	for y := 0; y < 64; y++ {
		for x := 0; x < 64; x++ {
			img.Set(x, y, 0, 0, 0)
		}
	}
	lum := eyeLuminance(img, 32, 32, 20, 0)
	if len(lum) != eyeStateInputSize*eyeStateInputSize {
		t.Fatalf("luminance length = %d", len(lum))
	}
	if lum[0] != 0 {
		t.Fatalf("black image must sample as zero, got %v", lum[0])
	}
}

func TestIrisVisibleDetectsRoundDarkBlob(t *testing.T) {
	size := eyeStateInputSize
	flat := func() []float64 {
		lum := make([]float64, size*size)
		for i := range lum {
			lum[i] = 160
		}
		return lum
	}
	// round iris in the middle: open eye
	open := flat()
	for y := 12; y <= 20; y++ {
		for x := 12; x <= 20; x++ {
			if (x-16)*(x-16)+(y-16)*(y-16) <= 16 {
				open[y*size+x] = 30
			}
		}
	}
	if !irisVisible(open, 160) {
		t.Fatalf("a compact dark blob must count as an iris")
	}
	// horizontal lash line at the border: closed eye, not an iris
	closed := flat()
	for x := 0; x < size; x++ {
		for y := 3; y <= 5; y++ {
			closed[y*size+x] = 30
		}
	}
	if irisVisible(closed, 160) {
		t.Fatalf("a border lash line must not count as an iris")
	}
}
