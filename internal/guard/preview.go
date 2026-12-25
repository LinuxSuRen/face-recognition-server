package guard

import (
	"context"
	"time"
)

// PreviewFrame leases the same camera used by login. Without a running guard
// only the reader is started, never the analysis/lock loop. Repeated preview
// requests keep one FFmpeg process alive rather than opening the camera per JPEG.
func (m *Manager) PreviewFrame(ctx context.Context) ([]byte, error) {
	m.captureMu.Lock()
	defer m.captureMu.Unlock()
	if ctx.Err() != nil || SourceKindOf(m.Settings().Source) != SourceKindCamera {
		return nil, ErrCameraUnavailable
	}
	m.mu.Lock()
	r := m.run
	m.mu.Unlock()
	if r == nil {
		if m.preview == nil {
			streamCtx, cancel := context.WithCancel(context.Background())
			reader := &run{manager: m, cancel: cancel, done: make(chan struct{})}
			m.preview = reader
			go func() { defer close(reader.done); reader.readerLoop(streamCtx, nil) }()
		}
		r = m.preview
		if m.previewTimer != nil {
			m.previewTimer.Stop()
		}
		var timer *time.Timer
		timer = time.AfterFunc(4*time.Second, func() {
			m.captureMu.Lock()
			defer m.captureMu.Unlock()
			if m.previewTimer == timer {
				m.stopPreview()
			}
		})
		m.previewTimer = timer
	}
	if frames, ok := r.waitRecentFrames(ctx, 1, 0); ok {
		return frames[0], nil
	}
	return nil, ErrCameraUnavailable
}

// Caller holds captureMu. Wait for FFmpeg to release the exclusive V4L2 node.
func (m *Manager) stopPreview() {
	if m.preview != nil {
		m.previewTimer.Stop()
		m.previewTimer = nil
		m.preview.cancel()
		<-m.preview.done
		m.preview = nil
	}
}

func (m *Manager) CameraStreaming(path string) bool {
	m.captureMu.Lock()
	defer m.captureMu.Unlock()
	m.mu.Lock()
	r := m.run
	active := devicePath(m.settings.Source)
	m.mu.Unlock()
	if active == "" || path != active {
		return false
	}
	if r == nil {
		r = m.preview
	}
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.latestJPEG != nil && m.now().Sub(r.lastFrameAt) < 3*time.Second
}
