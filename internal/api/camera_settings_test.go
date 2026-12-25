package api

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/LinuxSuRen/face-recognition-server/internal/store"
)

func TestCameraSettingsAccess(t *testing.T) {
	handler, manager, st, _, _ := guardTestServer(t)
	ordinary := NewRouter(Deps{AuthEnabled: true, Store: st, Guard: manager, SessionUser: func(*http.Request) *store.User { return &store.User{Role: "user"} }})
	for _, endpoint := range []struct{ method, path string }{{"GET", "/api/v1/camera/settings"}, {"PUT", "/api/v1/camera/settings"}, {"GET", "/api/v1/camera/frame"}} {
		if r := doJSON(t, ordinary, endpoint.method, endpoint.path, nil); r.Code != 403 {
			t.Fatal(endpoint, r.Code)
		}
	}
	const path = "/api/v1/camera/settings"
	r := doJSON(t, handler, "GET", path, nil)
	var s cameraSnapshot
	if r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &s) != nil || s.Configured.OutputFPS != 10 || s.Streaming {
		t.Fatal(r.Code, r.Body.String())
	}
	for _, body := range []map[string]any{{"source": "image:/tmp/test.jpg", "output_fps": 10}, {"source": "/dev/zero", "output_fps": 10}, {"source": "/dev/video0", "output_fps": -1}} {
		if r := doJSON(t, handler, "PUT", path, body); r.Code != 422 {
			t.Fatal(r.Code, r.Body.String())
		}
	}
	if r := doJSON(t, handler, "PUT", path, map[string]any{"extra": 1}); r.Code != 400 {
		t.Fatal(r.Code)
	}
	if manager.Settings().CameraConfig() != s.Configured {
		t.Fatal("invalid request changed active device")
	}
}
