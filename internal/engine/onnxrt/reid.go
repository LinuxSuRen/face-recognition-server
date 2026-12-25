//go:build cgo

package onnxrt

import (
	"fmt"
	"math"
	"sync"

	"github.com/LinuxSuRen/face-recognition-server/internal/engine"
	ort "github.com/yalue/onnxruntime_go"
)

const (
	reidInputHeight = 256
	reidInputWidth  = 128
	reidChannels    = 3
	reidBatch       = 8
	reidEmbedDim    = 512
)

// reidMean / reidStd are the ImageNet normalization the ViT-Tiny ReID export
// expects over an RGB, 0-255 input.
var reidMean = [3]float64{0.485, 0.456, 0.406}
var reidStd = [3]float64{0.229, 0.224, 0.225}

// personReid owns the optional re-identification session. The export has a
// static batch of 8, so a single crop is written into row 0 and the other rows
// stay at zero (the "mean pixel" after normalization).
type personReid struct {
	mu    sync.Mutex
	onnx  *ort.DynamicAdvancedSession
	input *ort.Tensor[float32]
}

func reidTensorMatches(info []ort.InputOutputInfo, shape ort.Shape) bool {
	return len(info) == 1 && info[0].OrtValueType == ort.ONNXTypeTensor &&
		info[0].DataType == ort.TensorElementDataTypeFloat && info[0].Dimensions.Equals(shape)
}

func loadPersonReid(path string) (*personReid, error) {
	inputs, outputs, err := ort.GetInputOutputInfo(path)
	if err != nil {
		return nil, fmt.Errorf("inspecting person reid %s: %w", path, err)
	}
	inputShape := ort.NewShape(reidBatch, reidChannels, reidInputHeight, reidInputWidth)
	if !reidTensorMatches(inputs, inputShape) {
		return nil, fmt.Errorf("person reid %s requires one float32 input %v, got %v", path, inputShape, inputs)
	}
	outputShape := ort.NewShape(reidBatch, reidEmbedDim)
	if !reidTensorMatches(outputs, outputShape) {
		return nil, fmt.Errorf("person reid %s requires one float32 output %v, got %v", path, outputShape, outputs)
	}
	session, err := ort.NewDynamicAdvancedSession(path,
		[]string{inputs[0].Name}, []string{outputs[0].Name}, nil)
	if err != nil {
		return nil, fmt.Errorf("loading person reid %s: %w", path, err)
	}
	tensor, err := ort.NewEmptyTensor[float32](inputShape)
	if err != nil {
		session.Destroy()
		return nil, fmt.Errorf("creating person reid input tensor: %w", err)
	}
	return &personReid{onnx: session, input: tensor}, nil
}

func (r *personReid) close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.input != nil {
		r.input.Destroy()
		r.input = nil
	}
	if r.onnx != nil {
		err := r.onnx.Destroy()
		r.onnx = nil
		return err
	}
	return nil
}

// embed returns the 512-dimensional L2-normalized appearance embedding of the
// crop, or nil if the box is degenerate (the caller treats nil as "unknown").
func (r *personReid) embed(img *engine.Image, box engine.PersonBox) ([]float32, error) {
	// The input is shared with every caller and destroyed by close.
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.input == nil || r.onnx == nil {
		return nil, engine.ErrEngineUnavailable
	}
	row := r.input.GetData()[:reidChannels*reidInputHeight*reidInputWidth]
	if !fillReidCrop(row, img, box) {
		return nil, nil
	}
	outputs := []ort.Value{nil}
	if err := r.onnx.Run([]ort.Value{r.input}, outputs); err != nil {
		return nil, fmt.Errorf("running person reid: %w", err)
	}
	output := outputs[0]
	defer output.Destroy()
	tensor, ok := output.(*ort.Tensor[float32])
	if !ok {
		return nil, fmt.Errorf("unexpected person reid output type %T", output)
	}
	data := tensor.GetData()
	if len(data) != reidBatch*reidEmbedDim {
		return nil, fmt.Errorf("unexpected person reid output length: %d", len(data))
	}
	return append([]float32(nil), data[:reidEmbedDim]...), nil
}

// fillReidCrop crops the box out of the RGB image, bilinearly resizes it to the
// 256x128 model input and writes the ImageNet-normalized NCHW row. It returns
// false for a degenerate box.
func fillReidCrop(dst []float32, img *engine.Image, box engine.PersonBox) bool {
	x1 := float64(box.BBoxXYXY[0])
	y1 := float64(box.BBoxXYXY[1])
	x2 := float64(box.BBoxXYXY[2])
	y2 := float64(box.BBoxXYXY[3])
	if x1 < 0 {
		x1 = 0
	}
	if y1 < 0 {
		y1 = 0
	}
	if x2 > float64(img.Width) {
		x2 = float64(img.Width)
	}
	if y2 > float64(img.Height) {
		y2 = float64(img.Height)
	}
	cw := x2 - x1
	ch := y2 - y1
	if cw < 1 || ch < 1 {
		return false
	}
	stride := reidInputHeight * reidInputWidth
	for oy := 0; oy < reidInputHeight; oy++ {
		sy := y1 + (float64(oy)+0.5)*ch/float64(reidInputHeight) - 0.5
		for ox := 0; ox < reidInputWidth; ox++ {
			sx := x1 + (float64(ox)+0.5)*cw/float64(reidInputWidth) - 0.5
			for c := 0; c < reidChannels; c++ {
				v := sampleBilinear(img, c, sx, sy)
				dst[c*stride+oy*reidInputWidth+ox] = float32((v/255.0 - reidMean[c]) / reidStd[c])
			}
		}
	}
	return true
}

// sampleBilinear reads one channel at a sub-pixel position with bilinear
// interpolation and edge clamping.
func sampleBilinear(img *engine.Image, c int, sx, sy float64) float64 {
	x0 := int(math.Floor(sx))
	y0 := int(math.Floor(sy))
	fx := sx - float64(x0)
	fy := sy - float64(y0)
	cx0 := clampInt(x0, 0, img.Width-1)
	cy0 := clampInt(y0, 0, img.Height-1)
	cx1 := clampInt(x0+1, 0, img.Width-1)
	cy1 := clampInt(y0+1, 0, img.Height-1)
	v00 := px(img, cx0, cy0, c)
	v10 := px(img, cx1, cy0, c)
	v01 := px(img, cx0, cy1, c)
	v11 := px(img, cx1, cy1, c)
	top := v00*(1-fx) + v10*fx
	bot := v01*(1-fx) + v11*fx
	return top*(1-fy) + bot*fy
}

func px(img *engine.Image, x, y, c int) float64 {
	return float64(img.Pixels[(y*img.Width+x)*3+c])
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
