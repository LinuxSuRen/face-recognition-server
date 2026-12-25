//go:build cgo

package onnxrt

import (
	"fmt"
	"math"
	"sort"
	"sync"

	"github.com/LinuxSuRen/face-recognition-server/internal/engine"
	ort "github.com/yalue/onnxruntime_go"
)

const (
	// yoloxInputSize is the fixed square input of the opencv_zoo YOLOX export.
	yoloxInputSize = 640
	// yoloxPadValue is the letterbox padding (YOLOX uses gray 114).
	yoloxPadValue = 114
	// yoloxConfThreshold gates raw person detections.
	yoloxConfThreshold = 0.4
	// yoloxNMSThreshold merges overlapping person boxes.
	yoloxNMSThreshold = 0.5
	// yoloxPersonClass is COCO class 0 (person).
	yoloxPersonClass = 0
)

// yoloxStrides are the three YOLOX output scales.
var yoloxStrides = []int{8, 16, 32}

// yoloxAnchors holds the per-anchor grid coordinates and strides for the
// three YOLOX heads, precomputed once. The opencv_zoo export lays anchors out
// as y-outer / x-inner per scale.
var (
	yoloxAnchorCount  int
	yoloxGridX        []float32
	yoloxGridY        []float32
	yoloxAnchorStride []float32
)

func init() {
	for _, stride := range yoloxStrides {
		size := yoloxInputSize / stride
		for y := 0; y < size; y++ {
			for x := 0; x < size; x++ {
				yoloxGridX = append(yoloxGridX, float32(x))
				yoloxGridY = append(yoloxGridY, float32(y))
				yoloxAnchorStride = append(yoloxAnchorStride, float32(stride))
			}
		}
	}
	yoloxAnchorCount = len(yoloxGridX)
}

// personDetector owns the optional YOLOX whole-body detector session.
type personDetector struct {
	mu    sync.Mutex
	onnx  *ort.DynamicAdvancedSession
	input *ort.Tensor[float32]
}

// loadPersonDetector opens the YOLOX session and allocates its input tensor.
func loadPersonDetector(path string) (*personDetector, error) {
	inputs, outputs, err := ort.GetInputOutputInfo(path)
	if err != nil {
		return nil, fmt.Errorf("inspecting person detector %s: %w", path, err)
	}
	if len(inputs) == 0 || len(outputs) == 0 {
		return nil, fmt.Errorf("person detector %s exposes no input/output", path)
	}
	dims := inputs[0].Dimensions
	if len(dims) != 4 || dims[1] != 3 || dims[2] != yoloxInputSize || dims[3] != yoloxInputSize {
		return nil, fmt.Errorf("person detector %s has unexpected input %v", path, dims)
	}
	session, err := ort.NewDynamicAdvancedSession(path,
		[]string{inputs[0].Name}, []string{outputs[0].Name}, nil)
	if err != nil {
		return nil, fmt.Errorf("loading person detector %s: %w", path, err)
	}
	tensor, err := ort.NewTensor[float32](
		ort.NewShape(1, 3, yoloxInputSize, yoloxInputSize),
		make([]float32, 3*yoloxInputSize*yoloxInputSize))
	if err != nil {
		session.Destroy()
		return nil, fmt.Errorf("creating person detector input tensor: %w", err)
	}
	return &personDetector{onnx: session, input: tensor}, nil
}

func (p *personDetector) close() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.input != nil {
		p.input.Destroy()
		p.input = nil
	}
	if p.onnx != nil {
		return p.onnx.Destroy()
	}
	return nil
}

// detectPersons runs YOLOX and returns person boxes in image coordinates.
func (p *personDetector) detectPersons(img *engine.Image) ([]engine.PersonBox, error) {
	input, ratio := letterboxRGB(img)
	p.mu.Lock()
	copy(p.input.GetData(), input)
	outputs := []ort.Value{nil}
	err := p.onnx.Run([]ort.Value{p.input}, outputs)
	p.mu.Unlock()
	if err != nil {
		return nil, fmt.Errorf("running person detector: %w", err)
	}
	output := outputs[0]
	defer output.Destroy()
	tensor, ok := output.(*ort.Tensor[float32])
	if !ok {
		return nil, fmt.Errorf("unexpected person detector output type %T", output)
	}
	return decodeYoloxPersons(tensor.GetData(), ratio), nil
}

// letterboxRGB resizes the RGB image into the 640x640 YOLOX letterbox and
// returns the normalized NCHW tensor plus the scale to map boxes back.
func letterboxRGB(img *engine.Image) ([]float32, float64) {
	ratio := math.Min(float64(yoloxInputSize)/float64(img.Width),
		float64(yoloxInputSize)/float64(img.Height))
	newW := int(math.Floor(float64(img.Width) * ratio))
	newH := int(math.Floor(float64(img.Height) * ratio))
	input := make([]float32, 3*yoloxInputSize*yoloxInputSize)
	for i := 0; i < 3*yoloxInputSize*yoloxInputSize; i++ {
		input[i] = yoloxPadValue
	}
	for v := 0; v < newH; v++ {
		sy := (float64(v)+0.5)/ratio - 0.5
		y0 := int(math.Floor(sy))
		fy := sy - float64(y0)
		if y0 < 0 {
			y0 = 0
			fy = 0
		}
		if y0 >= img.Height-1 {
			y0 = img.Height - 2
			fy = 1
		}
		for u := 0; u < newW; u++ {
			sx := (float64(u)+0.5)/ratio - 0.5
			x0 := int(math.Floor(sx))
			fx := sx - float64(x0)
			if x0 < 0 {
				x0 = 0
				fx = 0
			}
			if x0 >= img.Width-1 {
				x0 = img.Width - 2
				fx = 1
			}
			r00, g00, b00 := img.At(x0, y0)
			r10, g10, b10 := img.At(x0+1, y0)
			r01, g01, b01 := img.At(x0, y0+1)
			r11, g11, b11 := img.At(x0+1, y0+1)
			blend := func(a, b, c, d uint8) float32 {
				top := float32(a) + (float32(b)-float32(a))*float32(fx)
				bottom := float32(c) + (float32(d)-float32(c))*float32(fx)
				return top + (bottom-top)*float32(fy)
			}
			offset := v*yoloxInputSize + u
			// RGB NCHW (the opencv_zoo demo feeds RGB)
			input[offset] = blend(r00, r10, r01, r11)
			input[yoloxInputSize*yoloxInputSize+offset] = blend(g00, g10, g01, g11)
			input[2*yoloxInputSize*yoloxInputSize+offset] = blend(b00, b10, b01, b11)
		}
	}
	return input, ratio
}

// decodeYoloxPersons turns the raw [8400, 85] output into person boxes.
func decodeYoloxPersons(data []float32, ratio float64) []engine.PersonBox {
	candidates := make([]engine.PersonBox, 0, 16)
	for i := 0; i < yoloxAnchorCount; i++ {
		base := i * 85
		obj := data[base+4]
		if obj < 0.1 {
			continue
		}
		classScore := data[base+5+yoloxPersonClass]
		score := obj * classScore
		if score < yoloxConfThreshold {
			continue
		}
		cx := (data[base] + yoloxGridX[i]) * yoloxAnchorStride[i]
		cy := (data[base+1] + yoloxGridY[i]) * yoloxAnchorStride[i]
		width := float32(math.Exp(float64(data[base+2]))) * yoloxAnchorStride[i]
		height := float32(math.Exp(float64(data[base+3]))) * yoloxAnchorStride[i]
		if width <= 0 || height <= 0 || width > 4096 || height > 4096 {
			continue
		}
		x1 := (cx - width/2) / float32(ratio)
		y1 := (cy - height/2) / float32(ratio)
		x2 := (cx + width/2) / float32(ratio)
		y2 := (cy + height/2) / float32(ratio)
		candidates = append(candidates, engine.PersonBox{
			BBoxXYXY: [4]float32{x1, y1, x2, y2}, Score: score,
		})
	}
	return nmsPersons(candidates)
}

// nmsPersons suppresses overlapping person boxes (single class).
func nmsPersons(boxes []engine.PersonBox) []engine.PersonBox {
	sort.SliceStable(boxes, func(i, j int) bool { return boxes[i].Score > boxes[j].Score })
	kept := make([]engine.PersonBox, 0, len(boxes))
	for _, box := range boxes {
		suppressed := false
		for _, chosen := range kept {
			if iouBox(chosen.BBoxXYXY, box.BBoxXYXY) > yoloxNMSThreshold {
				suppressed = true
				break
			}
		}
		if !suppressed {
			kept = append(kept, box)
		}
	}
	return kept
}

// iouBox is the intersection-over-union of two XYXY boxes.
func iouBox(a, b [4]float32) float32 {
	x1 := max32(a[0], b[0])
	y1 := max32(a[1], b[1])
	x2 := min32(a[2], b[2])
	y2 := min32(a[3], b[3])
	iw := x2 - x1
	ih := y2 - y1
	if iw <= 0 || ih <= 0 {
		return 0
	}
	inter := iw * ih
	areaA := (a[2] - a[0]) * (a[3] - a[1])
	areaB := (b[2] - b[0]) * (b[3] - b[1])
	return inter / (areaA + areaB - inter)
}

func max32(a, b float32) float32 {
	if a > b {
		return a
	}
	return b
}

func min32(a, b float32) float32 {
	if a < b {
		return a
	}
	return b
}
