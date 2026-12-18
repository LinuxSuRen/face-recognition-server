package guard

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/LinuxSuRen/face-recognition-server/internal/engine"
	"github.com/LinuxSuRen/face-recognition-server/internal/recognizer"
	"github.com/LinuxSuRen/face-recognition-server/internal/store"
)

// eyeTestEngine is a fake engine that can also report eye state.
type eyeTestEngine struct {
	embedding []float32
	eyesOpen  *bool
}

func (e *eyeTestEngine) Extract(_ *engine.Image) ([]engine.ExtractedFace, error) {
	return []engine.ExtractedFace{{
		Face:      engine.Face{BBoxXYXY: [4]float32{10, 10, 50, 50}, Score: 0.95},
		Quality:   engine.Quality{Accepted: true, Score: 0.9, FaceSize: 40},
		Embedding: e.embedding,
		EyesOpen:  e.eyesOpen,
	}}, nil
}

func (e *eyeTestEngine) ModelVersion() string    { return "sface:test" }
func (e *eyeTestEngine) Close() error            { return nil }
func (e *eyeTestEngine) EyesOpenSupported() bool { return true }

func TestFaceAnalyzerTreatsClosedEyesAsNotPresent(t *testing.T) {
	ctx := context.Background()
	st := trustTestStore(t)
	addEmployeeWithTemplate(t, st, "E001", "Alice", []float32{1, 0, 0})
	if err := st.UpdateSettings(ctx, store.Settings{SettingRequireEyesOpen: true}); err != nil {
		t.Fatalf("saving setting: %v", err)
	}
	closed := false
	analyzer := NewFaceAnalyzer(&eyeTestEngine{embedding: []float32{1, 0, 0}, eyesOpen: &closed}, st,
		recognizer.Thresholds{Known: 0.45, Unknown: 0.35})
	verdict, err := analyzer(ctx, engine.NewImage(64, 64))
	if err != nil {
		t.Fatalf("analyze: %v", err)
	}
	if verdict.Known != 0 || verdict.Unknown != 1 {
		t.Fatalf("closed eyes must count as not present: %+v", verdict)
	}
	if len(verdict.Faces) != 1 || verdict.Faces[0].Status != "eyes_closed" || verdict.Faces[0].Name != "Alice" {
		t.Fatalf("eyes_closed face info: %+v", verdict.Faces)
	}

	open := true
	analyzer = NewFaceAnalyzer(&eyeTestEngine{embedding: []float32{1, 0, 0}, eyesOpen: &open}, st,
		recognizer.Thresholds{Known: 0.45, Unknown: 0.35})
	verdict, err = analyzer(ctx, engine.NewImage(64, 64))
	if err != nil {
		t.Fatalf("analyze: %v", err)
	}
	if verdict.Known != 1 || verdict.Unknown != 0 || verdict.Faces[0].Status != "known" {
		t.Fatalf("open eyes must count as present: %+v", verdict)
	}
}

func TestFaceAnalyzerIgnoresEyesWhenModelMissing(t *testing.T) {
	ctx := context.Background()
	st := trustTestStore(t)
	addEmployeeWithTemplate(t, st, "E001", "Alice", []float32{1, 0, 0})
	if err := st.UpdateSettings(ctx, store.Settings{SettingRequireEyesOpen: true}); err != nil {
		t.Fatalf("saving setting: %v", err)
	}
	// trustTestEngine does not implement EyeStateProvider; the setting must be
	// ignored rather than locking everybody
	analyzer := NewFaceAnalyzer(&trustTestEngine{embedding: []float32{1, 0, 0}}, st,
		recognizer.Thresholds{Known: 0.45, Unknown: 0.35})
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
}
