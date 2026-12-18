package guard

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/LinuxSuRen/face-recognition-server/internal/engine"
	"github.com/LinuxSuRen/face-recognition-server/internal/recognizer"
	"github.com/LinuxSuRen/face-recognition-server/internal/store"
)

// eyeTestEngine is a fake engine that can also report eye state.
type eyeTestEngine struct {
	embedding   []float32
	eyesOpen    *bool
	probability float64
}

func (e *eyeTestEngine) Extract(_ *engine.Image) ([]engine.ExtractedFace, error) {
	return []engine.ExtractedFace{{
		Face:               engine.Face{BBoxXYXY: [4]float32{10, 10, 50, 50}, Score: 0.95},
		Quality:            engine.Quality{Accepted: true, Score: 0.9, FaceSize: 40},
		Embedding:          e.embedding,
		EyesOpen:           e.eyesOpen,
		EyeOpenProbability: e.probability,
	}}, nil
}

func (e *eyeTestEngine) ModelVersion() string    { return "sface:test" }
func (e *eyeTestEngine) Close() error            { return nil }
func (e *eyeTestEngine) EyesOpenSupported() bool { return true }

func eyeTestSetup(t *testing.T) *store.Store {
	t.Helper()
	st := trustTestStore(t)
	addEmployeeWithTemplate(t, st, "E001", "Alice", []float32{1, 0, 0})
	if err := st.UpdateSettings(context.Background(), store.Settings{
		SettingRequireEyesOpen:    true,
		SettingEyesIdleSeconds:    float64(60),
		SettingEyesConfirmSeconds: float64(2),
	}); err != nil {
		t.Fatalf("saving settings: %v", err)
	}
	return st
}

func newEyeAnalyzer(t *testing.T, st *store.Store, eyesOpen *bool,
	idle func() (time.Duration, bool), clock func() time.Time) *FaceAnalyzer {
	t.Helper()
	return &FaceAnalyzer{
		engine:     &eyeTestEngine{embedding: []float32{1, 0, 0}, eyesOpen: eyesOpen, probability: 0.1},
		store:      st,
		thresholds: recognizer.Thresholds{Known: 0.45, Unknown: 0.35},
		idle:       idle,
		now:        clock,
	}
}

func TestFaceAnalyzerEyesInactiveWhileUserIsActive(t *testing.T) {
	st := eyeTestSetup(t)
	closed := false
	analyzer := newEyeAnalyzer(t, st, &closed,
		func() (time.Duration, bool) { return 5 * time.Second, true }, time.Now)
	verdict, err := analyzer.analyze(context.Background(), engine.NewImage(64, 64))
	if err != nil {
		t.Fatalf("analyze: %v", err)
	}
	if verdict.Known != 1 || verdict.Unknown != 0 || verdict.Faces[0].Status != "known" {
		t.Fatalf("active input must keep the eyes policy inactive: %+v", verdict)
	}
}

func TestFaceAnalyzerConfirmsClosedEyesAfterThreshold(t *testing.T) {
	ctx := context.Background()
	st := eyeTestSetup(t)
	closed := false
	now := time.Now()
	clock := func() time.Time { return now }
	analyzer := newEyeAnalyzer(t, st, &closed,
		func() (time.Duration, bool) { return 120 * time.Second, true }, clock)
	for step := 0; step < 3; step++ {
		now = now.Add(time.Second)
		verdict, err := analyzer.analyze(ctx, engine.NewImage(64, 64))
		if err != nil {
			t.Fatalf("analyze: %v", err)
		}
		if step < 2 {
			if verdict.Known != 1 {
				t.Fatalf("step %d: closed eyes must not fire before the confirmation time: %+v", step, verdict)
			}
			continue
		}
		if verdict.Unknown != 1 || verdict.Faces[0].Status != "eyes_closed" || verdict.Faces[0].Name != "Alice" {
			t.Fatalf("closed eyes must arm the lock after the confirmation: %+v", verdict)
		}
	}
	// blink: one readable open frame drops the closed ratio below 80 %
	open := true
	analyzer.engine = &eyeTestEngine{embedding: []float32{1, 0, 0}, eyesOpen: &open, probability: 0.9}
	now = now.Add(time.Second)
	verdict, err := analyzer.analyze(ctx, engine.NewImage(64, 64))
	if err != nil {
		t.Fatalf("analyze: %v", err)
	}
	if verdict.Known != 1 {
		t.Fatalf("an open frame must restore trust: %+v", verdict)
	}
}

func TestFaceAnalyzerIgnoresUnreadableEyeState(t *testing.T) {
	ctx := context.Background()
	st := eyeTestSetup(t)
	now := time.Now()
	analyzer := newEyeAnalyzer(t, st, nil,
		func() (time.Duration, bool) { return 120 * time.Second, true },
		func() time.Time { return now })
	for step := 0; step < 5; step++ {
		now = now.Add(time.Second)
		verdict, err := analyzer.analyze(ctx, engine.NewImage(64, 64))
		if err != nil {
			t.Fatalf("analyze: %v", err)
		}
		if verdict.Known != 1 {
			t.Fatalf("an unreadable eye state must not lock the screen: %+v", verdict)
		}
	}
}

func TestFaceAnalyzerIgnoresEyesWhenModelMissing(t *testing.T) {
	ctx := context.Background()
	st := eyeTestSetup(t)
	// trustTestEngine does not implement EyeStateProvider; the setting must be
	// ignored rather than locking everybody
	analyzer := NewFaceAnalyzer(&trustTestEngine{embedding: []float32{1, 0, 0}}, st,
		recognizer.Thresholds{Known: 0.45, Unknown: 0.35}, nil)
	verdict, err := analyzer(ctx, engine.NewImage(64, 64))
	if err != nil {
		t.Fatalf("analyze: %v", err)
	}
	if verdict.Known != 1 {
		t.Fatalf("missing eye model must not change trust: %+v", verdict)
	}
}

func TestManagerRejectsEyesRequirementWithoutModel(t *testing.T) {
	settings := DefaultSettings()
	settings.Enabled = true
	settings.RequireEyesOpen = true
	// Check also validates the video source; CI has no ffmpeg, so use a
	// still picture for this policy-only test.
	photo := filepath.Join(t.TempDir(), "still.jpg")
	if err := os.WriteFile(photo, []byte{1, 2, 3}, 0o644); err != nil {
		t.Fatalf("writing self-test photo: %v", err)
	}
	settings.Source = "image:" + photo
	manager := New(Options{
		Settings: DefaultSettings(),
		Analyzer: staticAnalyzer(Verdict{}),
		Locker:   &fakeLocker{},
	})
	if err := manager.Check(settings); err == nil {
		t.Fatalf("requiring eyes without an eye model must be rejected")
	}
	withModel := New(Options{
		Settings:          DefaultSettings(),
		Analyzer:          staticAnalyzer(Verdict{}),
		Locker:            &fakeLocker{},
		EyesOpenSupported: true,
	})
	if err := withModel.Check(settings); err != nil {
		t.Fatalf("a supported engine must accept the setting: %v", err)
	}
	if !withModel.Status().EyesOpenSupported {
		t.Fatalf("status must expose eye support")
	}
	// the new numeric knobs are validated too
	badIdle := settings
	badIdle.EyesIdleSeconds = -1
	if err := withModel.Check(badIdle); err == nil {
		t.Fatalf("negative idle gate must be rejected")
	}
	badConfirm := settings
	badConfirm.EyesConfirmSeconds = 61
	if err := withModel.Check(badConfirm); err == nil {
		t.Fatalf("confirmation time above one minute must be rejected")
	}
}
