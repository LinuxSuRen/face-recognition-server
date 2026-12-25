package guard

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LinuxSuRen/face-recognition-server/internal/engine"
)

func TestCaptureArgsAndModes(t *testing.T) {
	modes := []CameraMode{{640, 480, "YUYV", 30}, {1280, 720, "MJPG", 30}, {1280, 720, "MJPG", 25}, {1280, 720, "YUYV", 15}}
	c := CameraConfig{Source: "/dev/video0", OutputFPS: 10}
	p, err := c.resolve(modes)
	if err != nil || strings.Contains(strings.Join(captureArgs(c.Source, p), " "), "-video_size") {
		t.Fatal("auto must retain old behavior")
	}
	c.Width = 1280
	c.Height = 720
	p, err = c.resolve(modes)
	if err != nil || p.Input != modes[2] {
		t.Fatal(p, err)
	}
	if args := strings.Join(captureArgs(c.Source, p), " "); !strings.Contains(args, "-input_format mjpeg -video_size 1280x720 -framerate 25 -i /dev/video0 -an -vf fps=10") {
		t.Fatal(args)
	}
	c.Format = "YUYV"
	c.CaptureFPS = 30
	if _, err := c.resolve(modes); err == nil {
		t.Fatal("unsupported cross-product")
	}
	c.CaptureFPS = 15
	c.OutputFPS = 16
	if _, err := c.resolve(modes); err == nil {
		t.Fatal("cannot duplicate frames")
	}
	c.OutputFPS = 10
	p, err = c.resolve(modes)
	if err != nil || !strings.Contains(strings.Join(captureArgs(c.Source, p), " "), "-input_format yuyv422") {
		t.Fatal(p, err)
	}
}

func TestCaptureProfileRoundTrip(t *testing.T) {
	ctx := context.Background()
	st := trustTestStore(t)
	s := DefaultSettings()
	s.Source = "/dev/video3"
	s.capture = captureProfile{Requested: CameraConfig{Source: s.Source, OutputFPS: 12}, Input: CameraMode{1280, 720, "MJPG", 25}}
	if err := SaveSettings(ctx, st, s); err != nil {
		t.Fatal(err)
	}
	got := LoadSettings(ctx, st)
	if got.capture != s.capture {
		t.Fatal(got.capture)
	}
	got.Source = "/dev/video4"
	if got.Normalized().capture != (captureProfile{}) {
		t.Fatal("profile leaked to new camera")
	}
}

func TestCameraSwitchCommitAndRollback(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("V4L2 requires Linux")
	}
	// The production validation checks LookPath, but our injected factory
	// never launches a process, even on a machine with a camera attached.
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "ffmpeg"), []byte("#!/bin/sh\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	for _, failure := range []string{"", "driver", "storage", "invalid-jpeg"} {
		t.Run("apply-"+failure, func(t *testing.T) {
			ctx := context.Background()
			s := DefaultSettings()
			s.Enabled = true
			s.Source = "/dev/video0"
			jpg, err := engine.EncodeJPEG(engine.NewImage(48, 32), 80)
			if err != nil {
				t.Fatal(err)
			}
			var opens atomic.Int32
			factory := func(ctx context.Context) (FrameSource, error) {
				frame := jpg
				if opens.Add(1) == 2 && failure == "invalid-jpeg" {
					frame = jpg[:len(jpg)/2]
				}
				return tickerSourceFactory(frame, 10*time.Millisecond)(ctx)
			}
			m := New(Options{Settings: s, NewSource: factory, Locker: &fakeLocker{}, Analyzer: staticAnalyzer(Verdict{Known: 1})})
			defer m.Stop()
			if err := m.Start(); err != nil {
				t.Fatal(err)
			}
			if _, err := m.PreviewFrame(ctx); err != nil {
				t.Fatal(err)
			}
			p := captureProfile{Requested: CameraConfig{Source: "/dev/video2", OutputFPS: 10}, Input: CameraMode{48, 32, "MJPG", 25}}
			saved := false
			err = m.switchCapture(ctx, p, func(path string) (*CameraMode, error) {
				mode := p.Input
				if failure == "driver" {
					mode.Format = "YUYV"
				}
				return &mode, nil
			}, func(next Settings) error {
				if failure == "storage" {
					return errors.New("disk full")
				}
				saved = true
				return nil
			})
			if (err != nil) != (failure != "") || saved != (failure == "") {
				t.Fatal(err, saved)
			}
			if _, err := m.PreviewFrame(ctx); err != nil {
				t.Fatal(err)
			}
			if failure == "" {
				if m.Settings().capture != p || opens.Load() != 2 {
					t.Fatal("verified stream reopened or profile lost")
				}
			} else if m.Settings().Source != s.Source || opens.Load() != 3 {
				t.Fatal("original stream not restored")
			}
		})
	}
}

func TestPreviewSharesCameraWithoutStartingGuard(t *testing.T) {
	var opens atomic.Int32
	m := New(Options{Settings: DefaultSettings(), Analyzer: staticAnalyzer(Verdict{}), NewSource: func(ctx context.Context) (FrameSource, error) {
		opens.Add(1)
		return tickerSourceFactory([]byte("frame"), 10*time.Millisecond)(ctx)
	}})
	defer m.Close()
	for i := 0; i < 2; i++ {
		if _, err := m.PreviewFrame(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := m.CaptureFrames(context.Background(), 1, 0); err != nil {
		t.Fatal(err)
	}
	if opens.Load() != 1 || m.Status().Running {
		t.Fatal("camera should be shared without starting lock loop")
	}
}

func TestCameraProbeCancellation(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	err := confirmCapture(ctx, &testSource{frames: make(chan []byte)}, captureProfile{}, nil)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
}

func TestHighFPSLoginHistory(t *testing.T) {
	var samples []frameSample
	for i := 0; i < 200; i++ {
		samples = addSample(samples, frameSample{at: time.Unix(10, 0).Add(time.Duration(i) * time.Second / 30)})
	}
	if len(samples) > maxRecentFrames || len(selectFrameSamples(samples, 4, 450*time.Millisecond)) != 4 {
		t.Fatal(len(samples))
	}
}
