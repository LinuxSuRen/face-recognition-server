//go:build cgo

package onnxrt

import (
	"testing"

	"github.com/LinuxSuRen/face-recognition-server/internal/engine"
)

func TestEyeCropSide(t *testing.T) {
	cases := []struct {
		ipd  float64
		want int
	}{
		{60, 36},
		{10, eyeCropMinSide},
		{200, 120},
	}
	for _, c := range cases {
		if got := eyeCropSide(c.ipd); got != c.want {
			t.Fatalf("eyeCropSide(%v) = %d, want %d", c.ipd, got, c.want)
		}
	}
}

func TestEyeCropBoxClampsToImage(t *testing.T) {
	// a landmark near the top-left corner must clamp instead of going negative
	x1, y1, x2, y2, ok := eyeCropBox([2]float32{2, 3}, 36, 100, 100)
	if !ok {
		t.Fatalf("crop should be usable")
	}
	if x1 != 0 || y1 != 0 || x2 != 20 || y2 != 21 {
		t.Fatalf("clamped crop = [%d %d %d %d], want [0 0 20 21]", x1, y1, x2, y2)
	}
	// a face smaller than the minimum crop is rejected
	if _, _, _, _, ok := eyeCropBox([2]float32{3, 3}, 36, 8, 8); ok {
		t.Fatalf("tiny image must not produce a crop")
	}
}

func TestEyePatchInputShapeAndChannels(t *testing.T) {
	img := engine.NewImage(8, 8)
	for y := 0; y < 8; y++ {
		for x := 0; x < 8; x++ {
			img.Set(x, y, uint8(200), uint8(120), uint8(60))
		}
	}
	input := eyePatchInput(img, 0, 0, 8, 8)
	if len(input) != 3*eyeStateInputSize*eyeStateInputSize {
		t.Fatalf("input length = %d", len(input))
	}
	// first channel is B, last is R
	if input[0] > -0.2 || input[2*eyeStateInputSize*eyeStateInputSize] < 0.2 {
		t.Fatalf("channels must be BGR: b=%v r=%v", input[0], input[2*eyeStateInputSize*eyeStateInputSize])
	}
}
