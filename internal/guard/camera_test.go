package guard

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/LinuxSuRen/face-recognition-server/internal/engine"
)

func TestSourceKindOf(t *testing.T) {
	cases := map[string]SourceKind{
		"/dev/video0":      SourceKindCamera,
		"v4l2:/dev/video2": SourceKindCamera,
		"image:/tmp/a.jpg": SourceKindImage,
		"custom-thing":     SourceKindCustom,
		"":                 SourceKindCustom,
	}
	for spec, want := range cases {
		if got := SourceKindOf(spec); got != want {
			t.Fatalf("SourceKindOf(%q) = %q, want %q", spec, got, want)
		}
	}
}

func TestCameraStatusRefusesSelfTestSource(t *testing.T) {
	manager := New(Options{
		Settings: Settings{Source: "image:/tmp/still.jpg"},
		Analyzer: staticAnalyzer(Verdict{}),
	})
	t.Cleanup(manager.Stop)
	status := manager.CameraStatus()
	if status.Available {
		t.Fatalf("self-test source must not be available for login: %+v", status)
	}
	if status.SourceKind != SourceKindImage || status.Owner != "unavailable" || status.Reason == "" {
		t.Fatalf("unexpected self-test status: %+v", status)
	}
}

func TestCameraStatusAvailableForIdleCamera(t *testing.T) {
	manager := newCameraTestManager(t, DefaultSource)
	t.Cleanup(manager.Stop)
	status := manager.CameraStatus()
	if !status.Available || status.Owner != "idle" || status.SourceKind != SourceKindCamera {
		t.Fatalf("idle camera must be available on demand: %+v", status)
	}
}

func TestCameraStatusReportsTheGuardAsOwner(t *testing.T) {
	manager := newCameraTestManager(t, DefaultSource)
	t.Cleanup(manager.Stop)
	if err := manager.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	waitFor(t, 2*time.Second, "guard never produced a frame", func() bool {
		return manager.Latest() != nil
	})
	status := manager.CameraStatus()
	if !status.Available || status.Owner != "guard" || status.LastFrameAt == "" {
		t.Fatalf("running guard must own the camera: %+v", status)
	}
}

func TestCaptureFramesReusesTheRunningGuard(t *testing.T) {
	manager := newCameraTestManager(t, DefaultSource)
	t.Cleanup(manager.Stop)
	if err := manager.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	frames, err := manager.CaptureFrames(ctx, 3, 100*time.Millisecond)
	if err != nil {
		t.Fatalf("capture from the running guard: %v", err)
	}
	if len(frames) != 3 {
		t.Fatalf("frames = %d, want 3", len(frames))
	}
	for i, frame := range frames {
		if _, err := engine.DecodeImage(frame); err != nil {
			t.Fatalf("frame %d is not a decodable JPEG: %v", i, err)
		}
	}
}

func TestCaptureFramesOpensAShortSessionWhenIdle(t *testing.T) {
	manager := newCameraTestManager(t, DefaultSource)
	t.Cleanup(manager.Stop)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	frames, err := manager.CaptureFrames(ctx, 3, 80*time.Millisecond)
	if err != nil {
		t.Fatalf("idle capture: %v", err)
	}
	if len(frames) != 3 {
		t.Fatalf("frames = %d, want 3", len(frames))
	}
}

func TestCaptureFramesRefusesSelfTestSource(t *testing.T) {
	manager := New(Options{
		Settings: Settings{Source: "image:/tmp/still.jpg"},
		Analyzer: staticAnalyzer(Verdict{}),
	})
	t.Cleanup(manager.Stop)
	if _, err := manager.CaptureFrames(context.Background(), 1, 0); err == nil {
		t.Fatalf("self-test source must be rejected")
	}
}

func TestSelectFrameSamplesReturnsChronologicalSpacedFrames(t *testing.T) {
	base := time.Unix(1_700_000_000, 0)
	samples := make([]frameSample, 0, 10)
	for i := 0; i < 10; i++ {
		samples = append(samples, frameSample{
			at:   base.Add(time.Duration(i) * 100 * time.Millisecond),
			jpeg: []byte{byte(i)},
		})
	}
	frames := selectFrameSamples(samples, 3, 250*time.Millisecond)
	if len(frames) != 3 {
		t.Fatalf("frames = %d, want 3", len(frames))
	}
	// walking back from 9 picks 6 and 3 (300 ms apart), returned oldest first
	if frames[0][0] != 3 || frames[1][0] != 6 || frames[2][0] != 9 {
		t.Fatalf("unexpected selection: %v", [][]byte{frames[0], frames[1], frames[2]})
	}
	if got := selectFrameSamples(samples, 3, time.Minute); got != nil {
		t.Fatalf("insufficient history must return nil, got %v", got)
	}
}

func TestCameraSourceErrorIsActionable(t *testing.T) {
	busy := cameraSourceError("... Device or resource busy ...")
	if !strings.Contains(busy.Error(), "占用") {
		t.Fatalf("busy error must explain the conflict: %v", busy)
	}
	if got := cameraSourceError(""); got == nil {
		t.Fatalf("empty tail must still produce an error")
	}
}

// newCameraTestManager wires a fake camera source and a fake engine analyzer.
func newCameraTestManager(t *testing.T, source string) *Manager {
	t.Helper()
	return New(Options{
		Settings: Settings{
			Enabled:          true,
			Source:           source,
			LockAfterSeconds: 3,
			CooldownSeconds:  30,
			Trigger:          TriggerUnknownFace,
		},
		Analyzer:      staticAnalyzer(Verdict{}),
		Locker:        &fakeLocker{},
		NewSource:     tickerSourceFactory(testFrame(t), 20*time.Millisecond),
		AnalysisEvery: 20 * time.Millisecond,
	})
}
