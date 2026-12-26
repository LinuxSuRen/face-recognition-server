package guard

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"
)

// SourceKind classifies the configured video source.
type SourceKind string

const (
	// SourceKindCamera is a local V4L2 capture node.
	SourceKindCamera SourceKind = "camera"
	SourceKindAgent  SourceKind = "agent"
	// SourceKindImage is the still-picture self-test source.
	SourceKindImage SourceKind = "image"
	// SourceKindCustom is anything else (custom paths, future RTSP support).
	SourceKindCustom SourceKind = "custom"
)

// ErrCameraSelfTest marks requests made while the guard replays a still image.
var ErrCameraSelfTest = errors.New("当前视频源是静态图片自测模式，不能用于刷脸登录")

// ErrCameraUnavailable marks a camera that cannot serve frames right now.
var ErrCameraUnavailable = errors.New("摄像头不可用")

// maxRecentFrames bounds the frame ring buffer: at 10 fps this covers about
// four seconds, enough for the passive-liveness window (4 frames, 450 ms
// apart) while keeping memory at a few megabytes.
const maxRecentFrames = 40

// At 30 FPS a naive 40-frame window covers less than the 1.35 s needed
// for login. Keep the preview at full speed but sample the login ring.
func addSample(samples []frameSample, sample frameSample) []frameSample {
	if n := len(samples); n > 0 && sample.at.Sub(samples[n-1].at) < 75*time.Millisecond {
		return samples
	}
	samples = append(samples, sample)
	if len(samples) > maxRecentFrames {
		samples[0] = frameSample{}
		samples = samples[1:]
	}
	return samples
}

// frameSample is one JPEG frame with its capture time.
type frameSample struct {
	at   time.Time
	jpeg []byte
}

// CameraStatus describes whether the guarded camera can serve login frames.
type CameraStatus struct {
	// Available is true when a camera source is configured, the engine is
	// loaded and the capture pipeline can be used.
	Available bool `json:"available"`
	// Owner is guard, idle or unavailable: who holds (or would hold) the
	// device, which tells the UI whether a capture is instant or on demand.
	Owner string `json:"owner"`
	// Source is the configured source spec.
	Source string `json:"source"`
	// SourceKind is camera, image or custom.
	SourceKind SourceKind `json:"source_kind"`
	// Reason explains an unavailable camera or a self-test source.
	Reason string `json:"reason"`
	// LastFrameAt is the timestamp of the newest frame, when known.
	LastFrameAt string `json:"last_frame_at,omitempty"`
}

// CameraProvider is the read side of the guarded camera, shared with face
// login so a single process owns the device (UVC cameras usually allow only
// one streaming process at a time).
type CameraProvider interface {
	// CameraStatus reports whether frames can be served.
	CameraStatus() CameraStatus
	// Latest returns a copy of the newest frame, nil when none yet.
	Latest() []byte
	// CaptureFrames returns count chronological frames spaced at least
	// spacing apart: it reuses the running guard stream and falls back to a
	// short-lived capture session when the guard is idle.
	CaptureFrames(ctx context.Context, count int, spacing time.Duration) ([][]byte, error)
}

// SourceKindOf classifies a source spec.
func SourceKindOf(spec string) SourceKind {
	spec = strings.TrimSpace(spec)
	switch {
	case strings.HasPrefix(strings.ToLower(spec), "agent:"):
		return SourceKindAgent
	case strings.HasPrefix(spec, sourceImagePrefix):
		return SourceKindImage
	case strings.HasPrefix(spec, sourceV4L2Prefix), strings.HasPrefix(spec, "/dev/"):
		return SourceKindCamera
	case spec == "":
		return SourceKindCustom
	default:
		return SourceKindCustom
	}
}

// devicePath extracts the /dev node of a camera source spec.
func devicePath(spec string) string {
	spec = strings.TrimSpace(spec)
	if strings.HasPrefix(spec, sourceV4L2Prefix) {
		spec = strings.TrimPrefix(spec, sourceV4L2Prefix)
	}
	if strings.HasPrefix(spec, "/dev/") {
		return spec
	}
	return ""
}

// CameraStatus implements CameraProvider.
func (m *Manager) CameraStatus() CameraStatus {
	settings := m.Settings()
	kind := SourceKindOf(settings.Source)
	status := CameraStatus{Source: settings.Source, SourceKind: kind, Owner: "unavailable"}
	if kind == SourceKindAgent {
		status.Source = "" // login status is public; keep aliases and device IDs private
	}
	if kind != SourceKindCamera {
		status.Reason = "当前视频源不是本机摄像头，服务端相机刷脸登录不可用"
		return status
	}
	if !m.engineReady() {
		status.Reason = "识别引擎未加载，服务端相机刷脸登录不可用"
		return status
	}
	if _, err := m.newSourceFactory(settings); err != nil {
		status.Reason = err.Error()
		return status
	}
	// a configured /dev node that is not plugged in must not advertise an
	// available camera (the factory only validates the tooling)
	if m.sourceFactory == nil {
		if path := devicePath(settings.Source); path != "" {
			if _, err := os.Stat(path); err != nil {
				status.Reason = "未找到摄像头设备：" + path
				return status
			}
		}
	}
	status.Available = true
	status.Owner = "idle"

	m.mu.Lock()
	instance := m.run
	m.mu.Unlock()
	if instance != nil {
		status.Owner = "guard"
		instance.mu.Lock()
		if !instance.lastFrameAt.IsZero() {
			status.LastFrameAt = formatTime(instance.lastFrameAt)
		}
		instance.mu.Unlock()
	}
	return status
}

// Latest implements CameraProvider: it returns a copy of the newest frame.
func (m *Manager) Latest() []byte {
	m.mu.Lock()
	if SourceKindOf(m.settings.Source) != SourceKindCamera {
		m.mu.Unlock()
		return nil
	}
	instance := m.run
	m.mu.Unlock()
	if instance == nil {
		return nil
	}
	instance.mu.Lock()
	defer instance.mu.Unlock()
	if instance.latestJPEG == nil {
		return nil
	}
	frame := make([]byte, len(instance.latestJPEG))
	copy(frame, instance.latestJPEG)
	return frame
}

// CaptureFrames implements CameraProvider.
func (m *Manager) CaptureFrames(ctx context.Context, count int, spacing time.Duration) ([][]byte, error) {
	m.captureMu.Lock()
	defer m.captureMu.Unlock()
	if count <= 0 {
		count = 1
	}
	if spacing < 0 {
		spacing = 0
	}
	settings := m.Settings()
	if SourceKindOf(settings.Source) != SourceKindCamera {
		return nil, ErrCameraSelfTest
	}
	if !m.engineReady() {
		return nil, ErrCameraUnavailable
	}

	m.mu.Lock()
	running := m.run
	m.mu.Unlock()
	if running == nil {
		running = m.preview
	}
	if running != nil {
		// the guard already streams: only wait for enough history
		if frames, ok := running.waitRecentFrames(ctx, count, spacing); ok {
			return frames, nil
		}
		return nil, errors.New("摄像头画面尚未就绪，请稍后重试")
	}
	// idle: open a short-lived capture session and release the device after
	return m.captureOnce(ctx, count, spacing)
}

// waitRecentFrames waits until the running guard has enough spaced frames.
func (instance *run) waitRecentFrames(ctx context.Context, count int, spacing time.Duration) ([][]byte, bool) {
	period := time.Second / time.Duration(instance.manager.Settings().CameraConfig().OutputFPS)
	deadline := time.Now().Add(time.Duration(count-1)*max(period, spacing) + 2*time.Second)
	for {
		instance.mu.Lock()
		samples := append([]frameSample(nil), instance.frames...)
		instance.mu.Unlock()
		if frames := selectFrameSamples(samples, count, spacing); len(frames) == count && instance.manager.now().Sub(samples[len(samples)-1].at) < 2*time.Second {
			return frames, true
		}
		if time.Now().After(deadline) {
			return nil, false
		}
		select {
		case <-ctx.Done():
			return nil, false
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// captureOnce opens the configured camera for one short session.
func (m *Manager) captureOnce(ctx context.Context, count int, spacing time.Duration) ([][]byte, error) {
	settings := m.Settings()
	factory, err := m.newSourceFactory(settings)
	if err != nil {
		return nil, err
	}
	sessionCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	source, err := factory(sessionCtx)
	if err != nil {
		return nil, fmt.Errorf("%w：%v", ErrCameraUnavailable, err)
	}
	defer func() {
		cancel()
		for range source.Frames() {
		}
	}()
	period := time.Second / time.Duration(settings.CameraConfig().OutputFPS)
	timeout := time.NewTimer(time.Duration(count-1)*max(period, spacing) + 3*time.Second)
	defer timeout.Stop()
	samples := make([]frameSample, 0, maxRecentFrames)
	for {
		select {
		case frame, open := <-source.Frames():
			if !open {
				return nil, cameraSourceError(source.StderrTail())
			}
			samples = addSample(samples, frameSample{at: time.Now(), jpeg: frame})
			if frames := selectFrameSamples(samples, count, spacing); len(frames) == count {
				return frames, nil
			}
		case <-timeout.C:
			return nil, errors.New("摄像头取流超时，请检查设备是否可用")
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// selectFrameSamples picks count frames spaced at least spacing apart, ending
// with the newest one, and returns them in chronological order so the first
// frame is the login photo and the rest feed passive liveness detection.
func selectFrameSamples(samples []frameSample, count int, spacing time.Duration) [][]byte {
	if count <= 0 || len(samples) == 0 {
		return nil
	}
	picked := make([][]byte, 0, count)
	newest := samples[len(samples)-1]
	picked = append(picked, newest.jpeg)
	lastAt := newest.at
	for i := len(samples) - 2; i >= 0 && len(picked) < count; i-- {
		if lastAt.Sub(samples[i].at) >= spacing {
			picked = append(picked, samples[i].jpeg)
			lastAt = samples[i].at
		}
	}
	if len(picked) < count {
		return nil
	}
	for i, j := 0, len(picked)-1; i < j; i, j = i+1, j-1 {
		picked[i], picked[j] = picked[j], picked[i]
	}
	return picked
}

// cameraSourceError maps an ffmpeg stderr tail to actionable copy.
func cameraSourceError(tail string) error {
	lower := strings.ToLower(tail)
	switch {
	case strings.Contains(lower, "resource busy"):
		return errors.New("摄像头正被其他程序占用（例如浏览器里的摄像头预览），请关闭后重试")
	case strings.Contains(lower, "permission denied"):
		return errors.New("没有权限访问摄像头设备，请把运行服务的用户加入 video 组")
	case strings.Contains(lower, "cannot open"), strings.Contains(lower, "no such file"):
		return errors.New("未找到摄像头设备，请检查屏幕守护的视频源配置")
	case tail == "":
		return errors.New("摄像头取流失败")
	default:
		return fmt.Errorf("摄像头取流失败：%s", firstLine(tail))
	}
}
