package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/LinuxSuRen/face-recognition-server/internal/guard"
)

type cameraSnapshot struct {
	Configured guard.CameraConfig   `json:"configured"`
	Source     string               `json:"source"`
	Devices    []guard.SourceOption `json:"devices"`
	Modes      []guard.CameraMode   `json:"modes"`
	Actual     *guard.CameraMode    `json:"actual"`
	Streaming  bool                 `json:"streaming"`
	Message    string               `json:"message"`
}

func (api *guardAPI) cameraSettings(w http.ResponseWriter, r *http.Request) {
	api.writeCamera(w, r.URL.Query().Get("source"))
}
func (api *guardAPI) writeCamera(w http.ResponseWriter, path string) {
	w.Header().Set("Cache-Control", "no-store")
	config := api.manager.Settings().CameraConfig()
	if path == "" {
		path = config.Source
	}
	s := cameraSnapshot{Configured: config, Source: path, Devices: guard.CameraDevices(), Modes: []guard.CameraMode{}}
	for _, dev := range s.Devices {
		if dev.Value != path {
			continue
		}
		modes, actual, err := guard.InspectCamera(path)
		if err != nil {
			s.Message = "无法读取实际参数，请检查设备连接和访问权限。"
		} else {
			s.Modes = modes
			s.Actual = actual
			s.Streaming = api.manager.CameraStreaming(path)
		}
		writeJSON(w, http.StatusOK, s)
		return
	}
	if path != config.Source {
		writeError(w, http.StatusUnprocessableEntity, "所选摄像头不可用，请刷新设备列表")
		return
	}
	writeJSON(w, http.StatusOK, s)
}
func (api *guardAPI) applyCamera(w http.ResponseWriter, r *http.Request) {
	var config guard.CameraConfig
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	dec.DisallowUnknownFields()
	if dec.Decode(&config) != nil || dec.Decode(new(any)) != io.EOF {
		writeError(w, http.StatusBadRequest, "请提交完整的摄像头设置")
		return
	}
	if !api.configureMu.TryLock() {
		writeError(w, http.StatusConflict, "正在切换设备，请稍后再试")
		return
	}
	defer api.configureMu.Unlock()
	if err := api.manager.ApplyCamera(r.Context(), config, api.store); err != nil {
		status := http.StatusConflict
		switch {
		case errors.Is(err, guard.ErrInvalidMode):
			status = http.StatusUnprocessableEntity
		case errors.Is(err, guard.ErrCameraSave), errors.Is(err, guard.ErrCameraRestore):
			status = http.StatusInternalServerError
		}
		writeError(w, status, err.Error())
		return
	}
	api.writeCamera(w, config.Source)
}
func (api *guardAPI) cameraFrame(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	frame, err := api.manager.PreviewFrame(r.Context())
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "摄像头画面暂不可用，请检查服务器摄像头设置")
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	_, _ = w.Write(frame)
}
