//go:build cgo

package onnxrt

import (
	"fmt"
	"math"

	"github.com/LinuxSuRen/face-recognition-server/internal/engine"
	ort "github.com/yalue/onnxruntime_go"
)

const (
	// eyeStateInputSize is the fixed input edge of the OpenVINO
	// open-closed-eye-0001 classifier (32x32 RGB/BGR, normalized to
	// (v-127)/255 by the Open Model Zoo adapter).
	eyeStateInputSize = 32
	// eyeStateOpenClass is the softmax index of "open". The Open Model Zoo
	// README lists [open, closed], but the artifact (and the original
	// training code: label 1 = filenames starting with 'o') emits
	// [closed, open].
	eyeStateOpenClass = 1
	// eyeStateOpenThreshold is the per-eye open probability threshold. A
	// face counts as awake only when both eyes clear it.
	eyeStateOpenThreshold = 0.5
	// eyeCropIPDRatio sizes the square eye crop as a fraction of the
	// interpupillary distance; this window fills the classifier input with
	// the eye and its lids rather than brow or cheek.
	eyeCropIPDRatio = 0.60
	// eyeCropMinSide avoids degenerate crops on tiny faces.
	eyeCropMinSide = 12
)

// loadEyeStateSession opens the eye classifier and allocates its input tensor.
func loadEyeStateSession(path string) (*ort.DynamicAdvancedSession, *ort.Tensor[float32], error) {
	inputs, outputs, err := ort.GetInputOutputInfo(path)
	if err != nil {
		return nil, nil, fmt.Errorf("inspecting eye state model %s: %w", path, err)
	}
	if len(inputs) == 0 || len(outputs) == 0 {
		return nil, nil, fmt.Errorf("eye state model %s exposes no input/output", path)
	}
	dims := inputs[0].Dimensions
	if len(dims) != 4 || dims[1] != 3 ||
		dims[2] != eyeStateInputSize || dims[3] != eyeStateInputSize {
		return nil, nil, fmt.Errorf("eye state model %s has unexpected input %v", path, dims)
	}
	session, err := ort.NewDynamicAdvancedSession(path,
		[]string{inputs[0].Name}, []string{outputs[0].Name}, nil)
	if err != nil {
		return nil, nil, fmt.Errorf("loading eye state model %s: %w", path, err)
	}
	tensor, err := ort.NewTensor[float32](
		ort.NewShape(1, 3, eyeStateInputSize, eyeStateInputSize),
		make([]float32, 3*eyeStateInputSize*eyeStateInputSize))
	if err != nil {
		session.Destroy()
		return nil, nil, fmt.Errorf("creating eye state input tensor: %w", err)
	}
	return session, tensor, nil
}

// annotateEyes fills EyesOpen / EyeOpenProbability on accepted faces. Faces
// that fail the quality gates are left unknown: the guard only trusts faces
// that could be embedded anyway.
func (e *ortEngine) annotateEyes(img *engine.Image, faces []engine.ExtractedFace) {
	for index := range faces {
		if !faces[index].Quality.Accepted {
			continue
		}
		open, probability, ok := e.classifyEyes(img, faces[index].Face)
		if !ok {
			continue
		}
		state := open
		faces[index].EyesOpen = &state
		faces[index].EyeOpenProbability = probability
	}
}

// classifyEyes runs the classifier on both eye crops. ok is false when the
// crops or the model output are unusable.
func (e *ortEngine) classifyEyes(img *engine.Image, face engine.Face) (bool, float64, bool) {
	ipd := math.Abs(float64(face.Landmarks[1][0] - face.Landmarks[0][0]))
	if ipd < 1 {
		return false, 0, false
	}
	side := eyeCropSide(ipd)
	probabilities := [2]float64{}
	for eye := 0; eye < 2; eye++ {
		x1, y1, x2, y2, ok := eyeCropBox(face.Landmarks[eye], side, img.Width, img.Height)
		if !ok {
			return false, 0, false
		}
		input := eyePatchInput(img, x1, y1, x2, y2)
		probability, ok := e.runEyeState(input)
		if !ok {
			return false, 0, false
		}
		probabilities[eye] = probability
	}
	open := probabilities[0] >= eyeStateOpenThreshold && probabilities[1] >= eyeStateOpenThreshold
	return open, math.Min(probabilities[0], probabilities[1]), true
}

// eyeCropSide is the square crop edge for the given interpupillary distance.
func eyeCropSide(ipd float64) int {
	side := int(math.Round(eyeCropIPDRatio * ipd))
	if side < eyeCropMinSide {
		side = eyeCropMinSide
	}
	return side
}

// eyeCropBox centers a square crop on one YuNet eye landmark and clamps it to
// the image. ok is false when the crop would be degenerate.
func eyeCropBox(landmark [2]float32, side, width, height int) (int, int, int, int, bool) {
	if side < eyeCropMinSide {
		side = eyeCropMinSide
	}
	cx, cy := int(math.Round(float64(landmark[0]))), int(math.Round(float64(landmark[1])))
	x1, y1 := cx-side/2, cy-side/2
	x2, y2 := x1+side, y1+side
	if x1 < 0 {
		x1 = 0
	}
	if y1 < 0 {
		y1 = 0
	}
	if x2 > width {
		x2 = width
	}
	if y2 > height {
		y2 = height
	}
	if x2-x1 < eyeCropMinSide || y2-y1 < eyeCropMinSide {
		return 0, 0, 0, 0, false
	}
	return x1, y1, x2, y2, true
}

// eyePatchInput resizes the crop to 32x32 RGB->BGR and normalizes it the way
// the Open Model Zoo adapter expects: (value-127)/255 per channel.
func eyePatchInput(img *engine.Image, x1, y1, x2, y2 int) []float32 {
	input := make([]float32, 3*eyeStateInputSize*eyeStateInputSize)
	scaleX := float64(x2-x1) / eyeStateInputSize
	scaleY := float64(y2-y1) / eyeStateInputSize
	for y := 0; y < eyeStateInputSize; y++ {
		fy := (float64(y)+0.5)*scaleY - 0.5
		if fy < 0 {
			fy = 0
		}
		y0 := int(math.Floor(fy))
		y1f := fy - float64(y0)
		if y0 >= y2-y1-1 {
			y0 = y2 - y1 - 2
			y1f = 1
		}
		for x := 0; x < eyeStateInputSize; x++ {
			fx := (float64(x)+0.5)*scaleX - 0.5
			if fx < 0 {
				fx = 0
			}
			x0 := int(math.Floor(fx))
			x1f := fx - float64(x0)
			if x0 >= x2-x1-1 {
				x0 = x2 - x1 - 2
				x1f = 1
			}
			px := func(ox, oy int) (float64, float64, float64) {
				r, g, b := img.At(x1+x0+ox, y1+y0+oy)
				return float64(r), float64(g), float64(b)
			}
			r00, g00, b00 := px(0, 0)
			r10, g10, b10 := px(1, 0)
			r01, g01, b01 := px(0, 1)
			r11, g11, b11 := px(1, 1)
			interp := func(v00, v10, v01, v11 float64) float64 {
				top := v00 + (v10-v00)*x1f
				bottom := v01 + (v11-v01)*x1f
				return top + (bottom-top)*y1f
			}
			r := interp(r00, r10, r01, r11)
			g := interp(g00, g10, g01, g11)
			b := interp(b00, b10, b01, b11)
			offset := y*eyeStateInputSize + x
			input[0*eyeStateInputSize*eyeStateInputSize+offset] = float32((b - 127) / 255)
			input[1*eyeStateInputSize*eyeStateInputSize+offset] = float32((g - 127) / 255)
			input[2*eyeStateInputSize*eyeStateInputSize+offset] = float32((r - 127) / 255)
		}
	}
	return input
}

// runEyeState feeds one 32x32 patch through the classifier and returns the
// probability that the eye is open.
func (e *ortEngine) runEyeState(input []float32) (float64, bool) {
	e.eyeMu.Lock()
	defer e.eyeMu.Unlock()
	copy(e.eyeInput.GetData(), input)
	outputs := []ort.Value{nil}
	if err := e.eyeSession.Run([]ort.Value{e.eyeInput}, outputs); err != nil {
		return 0, false
	}
	output := outputs[0]
	defer output.Destroy()
	tensor, ok := output.(*ort.Tensor[float32])
	if !ok {
		return 0, false
	}
	probabilities := tensor.GetData()
	if len(probabilities) < 2 {
		return 0, false
	}
	return float64(probabilities[eyeStateOpenClass]), true
}
