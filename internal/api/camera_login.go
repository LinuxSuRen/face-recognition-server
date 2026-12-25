package api

import (
	"errors"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/LinuxSuRen/face-recognition-server/internal/engine"
	"github.com/LinuxSuRen/face-recognition-server/internal/guard"
	"github.com/LinuxSuRen/face-recognition-server/internal/liveness"
)

// Server-camera face login reuses the guard's camera stream: UVC cameras
// usually allow only one streaming process, so the browser can no longer open
// the device once the guard holds it. These handlers ask the server for
// frames instead, and the browser camera stays the fallback for remote
// clients.
const (
	// cameraLoginLivenessFrames mirrors the browser flow: a primary frame
	// plus three liveness frames, 450 ms apart (about 1.35 s in total).
	cameraLoginLivenessFrames = 4
	cameraLoginFrameSpacing   = 450 * time.Millisecond
	// cameraLoginMinGap throttles capture attempts per client address.
	cameraLoginMinGap = 900 * time.Millisecond
	// cameraLoginMaxClients bounds the limiter map.
	cameraLoginMaxClients = 512
)

// loginAttemptLimiter keeps server-camera login attempts from being hammered.
type loginAttemptLimiter struct {
	mu   sync.Mutex
	last map[string]time.Time
}

// newLoginAttemptLimiter creates an empty limiter.
func newLoginAttemptLimiter() *loginAttemptLimiter {
	return &loginAttemptLimiter{last: map[string]time.Time{}}
}

// allow reports whether the client may start another attempt now.
func (l *loginAttemptLimiter) allow(client string) bool {
	now := time.Now()
	l.mu.Lock()
	defer l.mu.Unlock()
	if previous, exists := l.last[client]; exists && now.Sub(previous) < cameraLoginMinGap {
		return false
	}
	l.last[client] = now
	if len(l.last) > cameraLoginMaxClients {
		for key, at := range l.last {
			if now.Sub(at) > time.Minute {
				delete(l.last, key)
			}
		}
	}
	return true
}

// cameraLoginAllowed reports whether the caller may use the server camera.
// It deliberately reads the peer address instead of X-Forwarded-For: a
// client-controlled header must never grant access to the machine camera.
func (api *authAPI) cameraLoginAllowed(r *http.Request) bool {
	ip := net.ParseIP(directClientIP(r))
	// A loopback reverse proxy must not grant a remote browser the default
	// localhost privilege. Explicit non-loopback CIDR policy remains intact.
	if ip.IsLoopback() && !directLocal(r) {
		return false
	}
	return api.deps.Config.ServerCameraLogin.Allowed(ip)
}

// serverCamera resolves the camera provider, preferring the explicit one.
func (api *authAPI) serverCamera() guard.CameraProvider {
	if api.deps.Camera != nil {
		return api.deps.Camera
	}
	return api.deps.Guard
}

// cameraStatus tells the login page whether it can use the server camera.
func (api *authAPI) cameraStatus(w http.ResponseWriter, r *http.Request) {
	allowed := api.cameraLoginAllowed(r)
	status := guard.CameraStatus{Owner: "unavailable", Reason: "屏幕守护不可用"}
	if camera := api.serverCamera(); camera != nil {
		status = camera.CameraStatus()
	}
	available := allowed && status.Available
	reason := status.Reason
	if status.Available && !allowed {
		reason = "服务端摄像头刷脸登录仅限本机访问"
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"allowed":          allowed,
		"local":            directLocal(r),
		"available":        available,
		"owner":            status.Owner,
		"source":           status.Source,
		"source_kind":      status.SourceKind,
		"reason":           reason,
		"last_frame_at":    status.LastFrameAt,
		"liveness_enabled": api.deps.Store.GetSettingBool(r.Context(), "liveness_enabled", false),
	})
}

// cameraFrame serves the newest guarded frame as a login preview.
func (api *authAPI) cameraFrame(w http.ResponseWriter, r *http.Request) {
	if !api.cameraLoginAllowed(r) {
		writeError(w, http.StatusForbidden, "服务端摄像头刷脸登录仅限本机访问")
		return
	}
	camera := api.serverCamera()
	if camera == nil {
		writeError(w, http.StatusServiceUnavailable, "屏幕守护不可用")
		return
	}
	if status := camera.CameraStatus(); !status.Available {
		writeError(w, http.StatusConflict, status.Reason)
		return
	}
	frame := camera.Latest()
	if len(frame) == 0 {
		writeError(w, http.StatusNotFound, "暂无摄像头画面")
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	if _, err := w.Write(frame); err != nil {
		api.deps.Logger.Warn("[auth][camera] writing preview failed", "error", err)
	}
}

// faceLoginCapture logs a user in with frames captured by the server camera,
// so face login keeps working while the screen guard owns the device.
func (api *authAPI) faceLoginCapture(w http.ResponseWriter, r *http.Request) {
	if !api.cameraLoginAllowed(r) {
		writeError(w, http.StatusForbidden, "服务端摄像头刷脸登录仅限本机访问")
		return
	}
	if !engineReady(api.deps.Engine) {
		writeError(w, http.StatusServiceUnavailable, engineUnavailableDetail)
		return
	}
	camera := api.serverCamera()
	if camera == nil {
		writeError(w, http.StatusServiceUnavailable, "屏幕守护不可用，请使用浏览器摄像头或密码登录")
		return
	}
	if status := camera.CameraStatus(); !status.Available {
		writeError(w, http.StatusConflict, status.Reason)
		return
	}
	if !api.cameraLoginLimiter.allow(directClientIP(r)) {
		writeError(w, http.StatusTooManyRequests, "操作过于频繁，请稍后再试")
		return
	}

	livenessEnabled := api.deps.Store.GetSettingBool(r.Context(), "liveness_enabled", false)
	count, spacing := 1, time.Duration(0)
	if livenessEnabled {
		count, spacing = cameraLoginLivenessFrames, cameraLoginFrameSpacing
	}
	frames, err := camera.CaptureFrames(r.Context(), count, spacing)
	if err != nil {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	primaryImage, err := engine.DecodeImage(frames[0])
	if err != nil {
		writeError(w, http.StatusBadGateway, "摄像头画面无法解析")
		return
	}
	if livenessEnabled {
		threshold := api.deps.Store.GetSettingFloat(r.Context(), "liveness_threshold", 0.3)
		faces, faceErr := api.livenessFaces(frames)
		if faceErr != nil {
			writeError(w, http.StatusUnauthorized, faceErr.Error())
			return
		}
		result := liveness.Check(faces, threshold)
		if !result.Live {
			api.deps.Logger.Info("[auth][face-login] server camera liveness failed",
				"score", result.Score, "reason", result.Reason)
			writeError(w, http.StatusUnauthorized, "活体验证未通过："+result.Reason)
			return
		}
		api.deps.Logger.Info("[auth][face-login] server camera liveness passed",
			"score", result.Score)
	}

	token, user, similarity, err := api.auth.FaceLogin(r.Context(), primaryImage,
		api.deps.Engine, api.deps.Config.KnownThreshold)
	if err != nil {
		api.deps.Logger.Info("[auth][face-login] server camera failed", "reason", err.Error())
		writeError(w, http.StatusUnauthorized, err.Error())
		return
	}
	api.completeFaceLogin(w, r, token, user, similarity, frames[0], "image/jpeg")
}

// livenessFaces extracts the largest usable face from every captured frame.
func (api *authAPI) livenessFaces(frames [][]byte) ([]engine.ExtractedFace, error) {
	faces := make([]engine.ExtractedFace, 0, len(frames))
	for _, frame := range frames {
		img, err := engine.DecodeImage(frame)
		if err != nil {
			return nil, errors.New("摄像头画面无法解析")
		}
		extracted, err := api.deps.Engine.Extract(img)
		if err != nil {
			return nil, errors.New("人脸分析失败")
		}
		if len(extracted) == 0 || extracted[0].Embedding == nil {
			continue
		}
		faces = append(faces, extracted[0])
	}
	if len(faces) < liveness.MinFrames {
		return nil, errors.New("未检测到清晰人脸，请正对摄像头")
	}
	return faces, nil
}

// directClientIP returns the peer address without trusting proxy headers.
func directClientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}
