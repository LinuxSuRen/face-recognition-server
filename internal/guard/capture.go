package guard

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image/jpeg"
	"math"
	"time"

	"github.com/LinuxSuRen/face-recognition-server/internal/store"
)

const settingCamera = "guard_camera_profile"

// CameraMode is one advertised V4L2 tuple, never a cartesian product of capabilities.
type CameraMode struct {
	Width      int     `json:"width"`
	Height     int     `json:"height"`
	Format     string  `json:"format"`
	CaptureFPS float64 `json:"capture_fps"`
}

type CameraConfig struct {
	Source string `json:"source"`
	CameraMode
	OutputFPS int `json:"output_fps"`
}

// Keep user preferences (including Auto) separate from the resolved FFmpeg input.
type captureProfile struct {
	Requested CameraConfig `json:"requested"`
	Input     CameraMode   `json:"input"`
}

func (s Settings) CameraConfig() CameraConfig {
	c := s.capture.Requested
	if c.Source == "" || c.Source != devicePath(s.Source) {
		c = CameraConfig{Source: s.Source, OutputFPS: analysisFPS}
		if path := devicePath(s.Source); path != "" {
			c.Source = path
		}
	}
	return c
}

func (s *Settings) loadCapture(raw any) {
	if raw == nil {
		return
	}
	data, err := json.Marshal(raw)
	if err != nil {
		return
	}
	var p captureProfile
	if json.Unmarshal(data, &p) == nil && p.Requested.Source == devicePath(s.Source) && p.Requested.OutputFPS >= 1 && p.Requested.OutputFPS <= 30 {
		s.capture = p
	}
}

var (
	ErrInvalidMode   = errors.New("摄像头不支持这组采集参数，请刷新设备列表后重选")
	ErrCameraApply   = errors.New("摄像头未能按指定参数出图，已保留原配置，请检查设备是否被占用")
	ErrCameraSave    = errors.New("无法保存摄像头参数，已保留原配置")
	ErrCameraRestore = errors.New("摄像头切换失败，原视频源暂时不可用，请检查设备连接")
)

func (c CameraConfig) resolve(modes []CameraMode) (captureProfile, error) {
	if c.OutputFPS < 1 || c.OutputFPS > 30 || (c.Width == 0) != (c.Height == 0) || c.CaptureFPS < 0 || math.IsNaN(c.CaptureFPS) || math.IsInf(c.CaptureFPS, 0) {
		return captureProfile{}, ErrInvalidMode
	}
	p := captureProfile{Requested: c}
	if c.CameraMode == (CameraMode{}) {
		return p, nil
	}
	best := -1
	for _, mode := range modes {
		if c.Width != 0 && (mode.Width != c.Width || mode.Height != c.Height) || c.Format != "" && mode.Format != c.Format || c.CaptureFPS != 0 && mode.CaptureFPS != c.CaptureFPS {
			continue
		}
		if mode.CaptureFPS > 0 && mode.CaptureFPS < float64(c.OutputFPS) {
			continue
		}
		rank := 0
		if mode.Width == 1280 && mode.Height == 720 {
			rank += 4
		}
		if mode.Format == "MJPG" {
			rank += 2
		}
		if mode.CaptureFPS == 25 {
			rank++
		}
		if rank > best {
			best = rank
			p.Input = mode
		}
	}
	if best < 0 {
		return captureProfile{}, ErrInvalidMode
	}
	return p, nil
}

// ApplyCamera validates before interrupting the current stream. A successful
// probe is handed directly to the running guard, avoiding a second device open.
func (m *Manager) ApplyCamera(ctx context.Context, c CameraConfig, st *store.Store) error {
	modes, _, err := InspectCamera(c.Source)
	if err != nil {
		return ErrInvalidMode
	}
	p, err := c.resolve(modes)
	if err != nil {
		return err
	}
	return m.switchCapture(ctx, p, ReadCameraMode, func(next Settings) error {
		return st.UpdateSettings(ctx, store.Settings{SettingSource: next.Source, settingCamera: next.capture})
	})
}

func (m *Manager) switchCapture(ctx context.Context, p captureProfile, readMode func(string) (*CameraMode, error), save func(Settings) error) error {
	m.captureMu.Lock()
	defer m.captureMu.Unlock()
	old := m.Settings()
	next := old
	next.Source = p.Requested.Source
	next.capture = p
	if err := m.Check(next); err != nil {
		return ErrCameraApply
	}
	factory, err := m.newSourceFactory(next)
	if err != nil {
		return ErrCameraApply
	}
	if ctx.Err() != nil {
		return ErrCameraApply
	}
	m.mu.Lock()
	running := m.run != nil
	m.mu.Unlock()
	// Auto means "use driver defaults". Opening the candidate may change
	// those defaults, so remember the running format before releasing it.
	if running && devicePath(old.Source) == next.Source && old.capture.Input == (CameraMode{}) {
		if actual, e := readMode(next.Source); e == nil && actual != nil {
			old.capture.Input = *actual
		}
	}
	m.stopPreview()
	if running {
		m.stop()
	}
	streamCtx, cancel := context.WithCancel(context.Background())
	source, err := factory(streamCtx)
	if err == nil {
		err = confirmCapture(ctx, source, p, readMode)
	}
	failure := ErrCameraApply
	if err == nil {
		failure = ErrCameraSave
		err = save(next)
	}
	if err != nil {
		cancel()
		if source != nil {
			for range source.Frames() {
			}
		}
		if m.logger != nil {
			m.logger.Warn("[camera] apply failed", "error", err)
		}
		if running && !m.restoreCapture(old) {
			return ErrCameraRestore
		}
		return failure
	}
	m.mu.Lock()
	m.settings = next
	if running {
		m.launch(streamCtx, cancel, source)
		m.mu.Unlock()
	} else {
		m.mu.Unlock()
		cancel()
		for range source.Frames() {
		}
	}
	return nil
}

// Restore even if the client has disconnected. Keep the normal reconnect
// loop running if the original camera is also temporarily unavailable.
func (m *Manager) restoreCapture(old Settings) bool {
	factory, err := m.newSourceFactory(old)
	if err != nil {
		_ = m.start()
		return false
	}
	ctx, cancel := context.WithCancel(context.Background())
	source, err := factory(ctx)
	if err != nil {
		cancel()
		_ = m.start()
		return false
	}
	m.mu.Lock()
	m.launch(ctx, cancel, source)
	r := m.run
	m.mu.Unlock()
	_, ok := r.waitRecentFrames(ctx, 1, 0)
	return ok
}

func confirmCapture(ctx context.Context, source FrameSource, p captureProfile, readMode func(string) (*CameraMode, error)) error {
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return ErrCameraApply
	case frame, ok := <-source.Frames():
		if !ok {
			return ErrCameraApply
		}
		image, err := jpeg.DecodeConfig(bytes.NewReader(frame))
		if err != nil {
			return err
		}
		mode := p.Input
		if mode.Width != 0 && (mode.Width != image.Width || mode.Height != image.Height) {
			return ErrCameraApply
		}
		if _, err := jpeg.Decode(bytes.NewReader(frame)); err != nil {
			return err
		}
		actual, err := readMode(p.Requested.Source)
		if err != nil || actual == nil {
			return ErrCameraApply
		}
		if actual.Width != image.Width || actual.Height != image.Height ||
			mode.Format != "" && actual.Format != mode.Format ||
			actual.CaptureFPS > 0 && actual.CaptureFPS < float64(p.Requested.OutputFPS)-0.1 ||
			mode.CaptureFPS > 0 && actual.CaptureFPS > 0 && math.Abs(actual.CaptureFPS-mode.CaptureFPS) > 0.1 {
			return ErrCameraApply
		}
		return nil
	}
}
