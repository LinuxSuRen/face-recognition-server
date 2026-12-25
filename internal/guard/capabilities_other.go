//go:build !linux

package guard

import "errors"

var errCameraPlatform = errors.New("服务器摄像头参数仅支持 Linux V4L2 设备")

func CameraDevices() []SourceOption { return []SourceOption{} }

func InspectCamera(string) ([]CameraMode, *CameraMode, error) {
	return nil, nil, errCameraPlatform
}

func ReadCameraMode(string) (*CameraMode, error) { return nil, errCameraPlatform }
