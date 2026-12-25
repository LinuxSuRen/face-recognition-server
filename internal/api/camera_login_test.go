package api

import (
	"bytes"
	"context"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/LinuxSuRen/face-recognition-server/internal/auth"
	"github.com/LinuxSuRen/face-recognition-server/internal/config"
	"github.com/LinuxSuRen/face-recognition-server/internal/engine"
	"github.com/LinuxSuRen/face-recognition-server/internal/guard"
	"github.com/LinuxSuRen/face-recognition-server/internal/store"
)

// fakeCamera is a CameraProvider with canned frames.
type fakeCamera struct {
	status guard.CameraStatus
	latest []byte
	frames [][]byte
	err    error

	mu               sync.Mutex
	requestedCount   int
	requestedSpacing time.Duration
}

func (c *fakeCamera) CameraStatus() guard.CameraStatus { return c.status }

func (c *fakeCamera) Latest() []byte { return c.latest }

func (c *fakeCamera) CaptureFrames(_ context.Context, count int, spacing time.Duration) ([][]byte, error) {
	c.mu.Lock()
	c.requestedCount = count
	c.requestedSpacing = spacing
	c.mu.Unlock()
	if c.err != nil {
		return nil, c.err
	}
	if len(c.frames) < count {
		return nil, guard.ErrCameraUnavailable
	}
	return c.frames[:count], nil
}

// availableCameraStatus is a usable local camera owned by nobody yet.
func availableCameraStatus() guard.CameraStatus {
	return guard.CameraStatus{
		Available:  true,
		Owner:      "idle",
		Source:     "/dev/video0",
		SourceKind: guard.SourceKindCamera,
	}
}

// testJPEGFrame builds a decodable JPEG frame for the fake camera.
func testJPEGFrame(t *testing.T) []byte {
	t.Helper()
	img := engine.NewImage(32, 32)
	for y := 0; y < img.Height; y++ {
		for x := 0; x < img.Width; x++ {
			img.Set(x, y, uint8(x*7), uint8(y*7), 120)
		}
	}
	frame, err := engine.EncodeJPEG(img, 80)
	if err != nil {
		t.Fatalf("encoding frame: %v", err)
	}
	return frame
}

// loopbackOnly mirrors the default server-camera login scope.
func loopbackOnly() config.ServerCameraLogin {
	_, network, err := net.ParseCIDR("127.0.0.0/8")
	if err != nil {
		panic(err)
	}
	return config.ServerCameraLogin{Networks: []*net.IPNet{network}}
}

// newCameraRouter builds the API with a fake camera provider.
func newCameraRouter(t *testing.T, faceEngine engine.Engine, camera guard.CameraProvider) (http.Handler, *store.Store) {
	t.Helper()
	faces, err := store.Open(filepath.Join(t.TempDir(), "faces.sqlite3"))
	if err != nil {
		t.Fatalf("opening store: %v", err)
	}
	t.Cleanup(func() { faces.Close() })
	return NewRouter(Deps{
		Config: config.Config{
			MaxImageBytes:     1 << 20,
			KnownThreshold:    0.45,
			UnknownThreshold:  0.35,
			ServerCameraLogin: loopbackOnly(),
		},
		Logger: slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)),
		Store:  faces,
		Engine: faceEngine,
		Camera: camera,
	}), faces
}

// cameraRequest issues a request from the given peer address.
func cameraRequest(handler http.Handler, method, path, remoteAddr string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, path, nil)
	request.Host = "localhost:8080"
	request.RemoteAddr = remoteAddr
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder
}

// bindLoginUser stores an account whose bound face matches goodFace().
func bindLoginUser(t *testing.T, faces *store.Store) *store.User {
	t.Helper()
	ctx := context.Background()
	user, err := faces.CreateUser(ctx, "alice", "Alice", "hash", "user", true)
	if err != nil {
		t.Fatalf("creating user: %v", err)
	}
	if _, err := faces.AddUserFace(ctx, user.ID, store.UserFaceEnrollment{
		Embedding:     []float32{1, 0, 0, 0},
		ModelVersion:  "sface:test",
		QualityScore:  0.9,
		Image:         []byte{1, 2, 3},
		ImageMimeType: "image/jpeg",
	}); err != nil {
		t.Fatalf("binding user face: %v", err)
	}
	return user
}

func TestCameraStatusEndpoint(t *testing.T) {
	camera := &fakeCamera{status: availableCameraStatus()}
	handler, _ := newCameraRouter(t, &fakeEngine{}, camera)

	recorder := cameraRequest(handler, http.MethodGet, "/api/v1/auth/camera", "127.0.0.1:5555")
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", recorder.Code, recorder.Body.String())
	}
	payload := decodeBody(t, recorder)
	if payload["allowed"] != true || payload["available"] != true || payload["owner"] != "idle" {
		t.Fatalf("loopback client must be allowed: %v", payload)
	}
	proxy := httptest.NewRequest(http.MethodGet, "https://face.example.com/api/v1/auth/camera/frame", nil)
	proxy.RemoteAddr = "127.0.0.1:5555"
	blocked := httptest.NewRecorder()
	handler.ServeHTTP(blocked, proxy)
	if blocked.Code != http.StatusForbidden {
		t.Fatalf("loopback proxy must not grant preview: %d", blocked.Code)
	}

	recorder = cameraRequest(handler, http.MethodGet, "/api/v1/auth/camera", "192.0.2.9:5555")
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d", recorder.Code)
	}
	payload = decodeBody(t, recorder)
	if payload["allowed"] != false || payload["available"] != false {
		t.Fatalf("remote client must not be allowed: %v", payload)
	}
	if reason, _ := payload["reason"].(string); !strings.Contains(reason, "仅限本机") {
		t.Fatalf("remote client needs a reason, got %v", payload["reason"])
	}
}

func TestCameraFrameEndpoint(t *testing.T) {
	frame := testJPEGFrame(t)
	camera := &fakeCamera{status: availableCameraStatus(), latest: frame}
	handler, _ := newCameraRouter(t, &fakeEngine{}, camera)

	recorder := cameraRequest(handler, http.MethodGet, "/api/v1/auth/camera/frame", "127.0.0.1:5555")
	if recorder.Code != http.StatusOK {
		t.Fatalf("frame = %d: %s", recorder.Code, recorder.Body.String())
	}
	if contentType := recorder.Header().Get("Content-Type"); contentType != "image/jpeg" {
		t.Fatalf("content type = %q", contentType)
	}

	camera.latest = nil
	recorder = cameraRequest(handler, http.MethodGet, "/api/v1/auth/camera/frame", "127.0.0.1:5555")
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("missing frame must be 404, got %d", recorder.Code)
	}

	camera.latest = frame
	recorder = cameraRequest(handler, http.MethodGet, "/api/v1/auth/camera/frame", "192.0.2.9:5555")
	if recorder.Code != http.StatusForbidden {
		t.Fatalf("remote client must be 403, got %d", recorder.Code)
	}

	camera.status = guard.CameraStatus{Owner: "unavailable", SourceKind: guard.SourceKindImage, Reason: "自测模式"}
	recorder = cameraRequest(handler, http.MethodGet, "/api/v1/auth/camera/frame", "127.0.0.1:5555")
	if recorder.Code != http.StatusConflict {
		t.Fatalf("self-test source must be 409, got %d", recorder.Code)
	}
}

func TestServerCameraFaceLoginSuccess(t *testing.T) {
	fake := &fakeEngine{faces: []engine.ExtractedFace{goodFace()}}
	camera := &fakeCamera{status: availableCameraStatus(), frames: [][]byte{testJPEGFrame(t)}}
	handler, faces := newCameraRouter(t, fake, camera)
	bindLoginUser(t, faces)

	recorder := cameraRequest(handler, http.MethodPost, "/api/v1/auth/face-login/capture", "127.0.0.1:5555")
	if recorder.Code != http.StatusOK {
		t.Fatalf("capture login = %d: %s", recorder.Code, recorder.Body.String())
	}
	cookieFound := false
	for _, cookie := range recorder.Result().Cookies() {
		if cookie.Name == auth.SessionCookie && cookie.Value != "" {
			cookieFound = true
		}
	}
	if !cookieFound {
		t.Fatalf("server-camera login must set the session cookie")
	}
	if camera.requestedCount != 1 || camera.requestedSpacing != 0 {
		t.Fatalf("without liveness one frame is enough, got count=%d spacing=%v",
			camera.requestedCount, camera.requestedSpacing)
	}
	events, total, err := faces.ListLoginEvents(context.Background(), 1, 10)
	if err != nil {
		t.Fatalf("listing login events: %v", err)
	}
	if total != 1 || events[0].Method != "face" {
		t.Fatalf("login audit missing: total=%d events=%+v", total, events)
	}
}

func TestServerCameraFaceLoginRejectsRemoteClients(t *testing.T) {
	fake := &fakeEngine{faces: []engine.ExtractedFace{goodFace()}}
	camera := &fakeCamera{status: availableCameraStatus(), frames: [][]byte{testJPEGFrame(t)}}
	handler, _ := newCameraRouter(t, fake, camera)

	recorder := cameraRequest(handler, http.MethodPost, "/api/v1/auth/face-login/capture", "192.0.2.9:5555")
	if recorder.Code != http.StatusForbidden {
		t.Fatalf("remote client must be 403, got %d: %s", recorder.Code, recorder.Body.String())
	}
	if camera.requestedCount != 0 {
		t.Fatalf("remote clients must not trigger a capture")
	}
}

func TestServerCameraFaceLoginSurfacesCameraProblems(t *testing.T) {
	fake := &fakeEngine{faces: []engine.ExtractedFace{goodFace()}}
	camera := &fakeCamera{status: availableCameraStatus(), err: guard.ErrCameraSelfTest}
	handler, _ := newCameraRouter(t, fake, camera)
	recorder := cameraRequest(handler, http.MethodPost, "/api/v1/auth/face-login/capture", "127.0.0.1:5555")
	if recorder.Code != http.StatusConflict {
		t.Fatalf("self-test capture must be 409, got %d", recorder.Code)
	}
	if detail := decodeBody(t, recorder)["detail"].(string); !strings.Contains(detail, "自测") {
		t.Fatalf("self-test detail must explain itself: %q", detail)
	}

	camera = &fakeCamera{status: guard.CameraStatus{Owner: "unavailable", SourceKind: guard.SourceKindImage, Reason: "自测模式"}}
	handler, _ = newCameraRouter(t, fake, camera)
	recorder = cameraRequest(handler, http.MethodPost, "/api/v1/auth/face-login/capture", "127.0.0.1:5555")
	if recorder.Code != http.StatusConflict {
		t.Fatalf("unavailable camera must be 409, got %d", recorder.Code)
	}
}

func TestServerCameraFaceLoginLiveness(t *testing.T) {
	fake := &fakeEngine{faces: []engine.ExtractedFace{goodFace()}}
	frame := testJPEGFrame(t)
	camera := &fakeCamera{status: availableCameraStatus(),
		frames: [][]byte{frame, frame, frame, frame}}
	handler, faces := newCameraRouter(t, fake, camera)
	bindLoginUser(t, faces)
	if err := faces.UpdateSettings(context.Background(), store.Settings{
		"liveness_enabled": true, "liveness_threshold": 0.3,
	}); err != nil {
		t.Fatalf("enabling liveness: %v", err)
	}

	recorder := cameraRequest(handler, http.MethodPost, "/api/v1/auth/face-login/capture", "127.0.0.1:5555")
	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("a static frame sequence must fail liveness, got %d: %s",
			recorder.Code, recorder.Body.String())
	}
	if detail := decodeBody(t, recorder)["detail"].(string); !strings.Contains(detail, "活体") {
		t.Fatalf("liveness failure must be explicit: %q", detail)
	}
	if camera.requestedCount != cameraLoginLivenessFrames || camera.requestedSpacing != cameraLoginFrameSpacing {
		t.Fatalf("liveness needs %d frames spaced %v, got %d/%v",
			cameraLoginLivenessFrames, cameraLoginFrameSpacing,
			camera.requestedCount, camera.requestedSpacing)
	}
}

func TestServerCameraFaceLoginRequiresEngine(t *testing.T) {
	camera := &fakeCamera{status: availableCameraStatus(), frames: [][]byte{testJPEGFrame(t)}}
	handler, _ := newCameraRouter(t, nil, camera)
	recorder := cameraRequest(handler, http.MethodPost, "/api/v1/auth/face-login/capture", "127.0.0.1:5555")
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("missing engine must be 503, got %d: %s", recorder.Code, recorder.Body.String())
	}
}

func TestServerCameraFaceLoginIsRateLimited(t *testing.T) {
	fake := &fakeEngine{faces: []engine.ExtractedFace{goodFace()}}
	camera := &fakeCamera{status: availableCameraStatus(), frames: [][]byte{testJPEGFrame(t)}}
	handler, faces := newCameraRouter(t, fake, camera)
	bindLoginUser(t, faces)

	first := cameraRequest(handler, http.MethodPost, "/api/v1/auth/face-login/capture", "127.0.0.1:5555")
	if first.Code != http.StatusOK {
		t.Fatalf("first attempt = %d: %s", first.Code, first.Body.String())
	}
	second := cameraRequest(handler, http.MethodPost, "/api/v1/auth/face-login/capture", "127.0.0.1:5555")
	if second.Code != http.StatusTooManyRequests {
		t.Fatalf("second immediate attempt must be throttled, got %d", second.Code)
	}
}
