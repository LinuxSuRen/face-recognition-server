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
	// open-closed-eye-0001 classifier (32x32, normalized to (v-127)/255).
	eyeStateInputSize = 32
	// eyeStateOpenClass is the softmax index of "open". The Open Model Zoo
	// README lists [open, closed], but the artifact (and the original
	// training code: label 1 = filenames starting with 'o') emits
	// [closed, open].
	eyeStateOpenClass = 1
	// eyeStateOpenThreshold is the per-crop open probability threshold.
	eyeStateOpenThreshold = 0.5
	// eyeCropMinSide avoids degenerate crops on tiny faces.
	eyeCropMinSide = 12
)

// eyeCropScales are the crop sizes as a fraction of the interpupillary
// distance. Several sizes are tried because the tiny classifier is sensitive
// to how much brow/cheek enters the crop.
var eyeCropScales = []float64{0.45, 0.55, 0.65}

// eyeCropOffsets nudge the crop along the eye-line normal (in IPD units).
var eyeCropOffsets = []float64{-0.07, 0, 0.07}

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

// annotateEyes fills EyesOpen / EyeOpenProbability on accepted faces.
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

// classifyEyes decides whether both eyes are open. It is deliberately biased
// towards "open": a closed verdict requires every crop to disagree and no
// iris-like dark blob. A false "closed" is far more disruptive (locks the
// screen while the user is working) than a missed nap detection.
func (e *ortEngine) classifyEyes(img *engine.Image, face engine.Face) (bool, float64, bool) {
	ipd := math.Hypot(float64(face.Landmarks[1][0]-face.Landmarks[0][0]),
		float64(face.Landmarks[1][1]-face.Landmarks[0][1]))
	if ipd < 1 {
		return false, 0, false
	}
	roll := math.Atan2(float64(face.Landmarks[1][1]-face.Landmarks[0][1]),
		float64(face.Landmarks[1][0]-face.Landmarks[0][0]))
	skin := faceSkinLuminance(img, face)
	open := [2]bool{}
	probabilities := [2]float64{}
	for eye := 0; eye < 2; eye++ {
		landmark := face.Landmarks[eye]
		best := 0.0
		for _, scale := range eyeCropScales {
			for _, offset := range eyeCropOffsets {
				side := scale * ipd
				if side < eyeCropMinSide {
					continue
				}
				// the offset shifts along the eye-line normal
				nx, ny := -math.Sin(roll), math.Cos(roll)
				cx := float64(landmark[0]) + offset*ipd*nx
				cy := float64(landmark[1]) + offset*ipd*ny
				probability, ok := e.runEyeState(eyePatchInput(img, cx, cy, side, roll))
				if !ok {
					continue
				}
				if probability > best {
					best = probability
				}
			}
		}
		// an iris-like dark blob is direct evidence of an open eye
		if irisVisible(eyeLuminance(img, float64(landmark[0]), float64(landmark[1]),
			0.55*ipd, roll), skin) {
			best = 1
		}
		probabilities[eye] = best
		open[eye] = best >= eyeStateOpenThreshold
	}
	return open[0] && open[1], math.Min(probabilities[0], probabilities[1]), true
}

// faceSkinLuminance samples a cheek/forehead patch as the brightness baseline
// for the iris heuristic.
func faceSkinLuminance(img *engine.Image, face engine.Face) float64 {
	box := face.BBoxXYXY
	width := float64(box[2] - box[0])
	height := float64(box[3] - box[1])
	sum, count := 0.0, 0
	for y := int(float64(box[1]) + 0.55*height); y < int(float64(box[1])+0.8*height); y += 2 {
		for x := int(float64(box[0]) + 0.3*width); x < int(float64(box[0])+0.7*width); x += 2 {
			r, g, b := img.At(x, y)
			sum += 0.299*float64(r) + 0.587*float64(g) + 0.114*float64(b)
			count++
		}
	}
	if count == 0 {
		return 0
	}
	return sum / float64(count)
}

// eyeSample reads one pixel rotated around the eye center.
func eyeSample(img *engine.Image, cx, cy, side, roll, u, v float64) (float64, float64, float64) {
	cosA, sinA := math.Cos(-roll), math.Sin(-roll)
	lx := (u+0.5)/eyeStateInputSize*side - side/2
	ly := (v+0.5)/eyeStateInputSize*side - side/2
	x := cx + lx*cosA - ly*sinA
	y := cy + lx*sinA + ly*cosA
	if x < 0 {
		x = 0
	}
	if y < 0 {
		y = 0
	}
	if x > float64(img.Width-1) {
		x = float64(img.Width - 1)
	}
	if y > float64(img.Height-1) {
		y = float64(img.Height - 1)
	}
	x0, y0 := int(x), int(y)
	x1, y1 := x0+1, y0+1
	if x1 >= img.Width {
		x1 = img.Width - 1
	}
	if y1 >= img.Height {
		y1 = img.Height - 1
	}
	fx, fy := x-float64(x0), y-float64(y0)
	r00, g00, b00 := img.At(x0, y0)
	r10, g10, b10 := img.At(x1, y0)
	r01, g01, b01 := img.At(x0, y1)
	r11, g11, b11 := img.At(x1, y1)
	blend := func(a, b, c, d uint8) float64 {
		top := float64(a) + (float64(b)-float64(a))*fx
		bottom := float64(c) + (float64(d)-float64(c))*fx
		return top + (bottom-top)*fy
	}
	return blend(r00, r10, r01, r11), blend(g00, g10, g01, g11), blend(b00, b10, b01, b11)
}

// eyePatchInput samples a roll-aligned crop into BGR, normalized to
// (value-127)/255 as the Open Model Zoo adapter expects.
func eyePatchInput(img *engine.Image, cx, cy, side, roll float64) []float32 {
	input := make([]float32, 3*eyeStateInputSize*eyeStateInputSize)
	for v := 0; v < eyeStateInputSize; v++ {
		for u := 0; u < eyeStateInputSize; u++ {
			r, g, b := eyeSample(img, cx, cy, side, roll, float64(u), float64(v))
			offset := v*eyeStateInputSize + u
			input[offset] = float32((b - 127) / 255)
			input[eyeStateInputSize*eyeStateInputSize+offset] = float32((g - 127) / 255)
			input[2*eyeStateInputSize*eyeStateInputSize+offset] = float32((r - 127) / 255)
		}
	}
	return input
}

// eyeLuminance samples the same crop as a 32x32 grayscale grid for the iris
// heuristic.
func eyeLuminance(img *engine.Image, cx, cy, side, roll float64) []float64 {
	lum := make([]float64, eyeStateInputSize*eyeStateInputSize)
	for v := 0; v < eyeStateInputSize; v++ {
		for u := 0; u < eyeStateInputSize; u++ {
			r, g, b := eyeSample(img, cx, cy, side, roll, float64(u), float64(v))
			lum[v*eyeStateInputSize+u] = 0.299*r + 0.587*g + 0.114*b
		}
	}
	return lum
}

// irisVisible reports a compact, round-ish dark blob (iris/pupil) that does
// not touch the crop border. Eyelashes or a skin fold produce a thin or
// border-touching line instead.
func irisVisible(lum []float64, skin float64) bool {
	const size = eyeStateInputSize
	if skin <= 0 {
		return false
	}
	threshold := skin * 0.45
	visited := make([]bool, len(lum))
	for index := range lum {
		if visited[index] || lum[index] >= threshold {
			continue
		}
		stack := []int{index}
		visited[index] = true
		area, minX, maxX, minY, maxY, border := 0, size, -1, size, -1, false
		for len(stack) > 0 {
			current := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			x, y := current%size, current/size
			area++
			if x < minX {
				minX = x
			}
			if x > maxX {
				maxX = x
			}
			if y < minY {
				minY = y
			}
			if y > maxY {
				maxY = y
			}
			if x == 0 || y == 0 || x == size-1 || y == size-1 {
				border = true
			}
			for _, delta := range [][2]int{{1, 0}, {-1, 0}, {0, 1}, {0, -1}} {
				nx, ny := x+delta[0], y+delta[1]
				if nx < 0 || ny < 0 || nx >= size || ny >= size {
					continue
				}
				next := ny*size + nx
				if !visited[next] && lum[next] < threshold {
					visited[next] = true
					stack = append(stack, next)
				}
			}
		}
		if border || area < 6 {
			continue
		}
		width, height := maxX-minX+1, maxY-minY+1
		aspect := float64(width) / float64(height)
		if aspect < 1 {
			aspect = 1 / aspect
		}
		if aspect <= 2.2 {
			return true
		}
	}
	return false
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
