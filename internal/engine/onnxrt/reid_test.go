//go:build cgo

package onnxrt

import (
	"testing"

	ort "github.com/yalue/onnxruntime_go"
)

func TestReidTensorMatches(t *testing.T) {
	shape := ort.NewShape(8, 512)
	valid := ort.InputOutputInfo{OrtValueType: ort.ONNXTypeTensor, DataType: ort.TensorElementDataTypeFloat, Dimensions: shape}
	if !reidTensorMatches([]ort.InputOutputInfo{valid}, shape) {
		t.Fatal("valid float32 output rejected")
	}
	wrongBatch, wrongDim, wrongType, nonTensor := valid, valid, valid, valid
	wrongBatch.Dimensions = ort.NewShape(1, 512)
	wrongDim.Dimensions = ort.NewShape(8, 256)
	wrongType.DataType = ort.TensorElementDataTypeFloat16
	nonTensor.OrtValueType = ort.ONNXTypeSequence
	for _, invalid := range [][]ort.InputOutputInfo{nil, {valid, valid}, {wrongBatch}, {wrongDim}, {wrongType}, {nonTensor}} {
		if reidTensorMatches(invalid, shape) {
			t.Errorf("invalid metadata accepted: %v", invalid)
		}
	}
}
