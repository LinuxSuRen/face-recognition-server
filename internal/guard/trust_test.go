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

// trustTestEngine returns one canned face for every image.
type trustTestEngine struct {
	embedding []float32
}

func (e *trustTestEngine) Extract(_ *engine.Image) ([]engine.ExtractedFace, error) {
	return []engine.ExtractedFace{{
		Face:      engine.Face{BBoxXYXY: [4]float32{10, 10, 50, 50}, Score: 0.95},
		Quality:   engine.Quality{Accepted: true, Score: 0.9, FaceSize: 40},
		Embedding: e.embedding,
	}}, nil
}

func (e *trustTestEngine) ModelVersion() string { return "sface:test" }

func (e *trustTestEngine) Close() error { return nil }

// trustTestStore builds a store with two employees and one bound account face.
func trustTestStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "faces.sqlite3"))
	if err != nil {
		t.Fatalf("opening store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func addEmployeeWithTemplate(t *testing.T, st *store.Store, employeeNo, name string,
	embedding []float32) *store.Employee {
	t.Helper()
	ctx := context.Background()
	employee, err := st.CreateEmployee(ctx, employeeNo, name, "", true)
	if err != nil {
		t.Fatalf("creating employee %s: %v", employeeNo, err)
	}
	if _, err := st.AddTemplate(ctx, employee.ID, store.Enrollment{
		Embedding:     embedding,
		ModelVersion:  "sface:test",
		QualityScore:  0.9,
		Image:         []byte{1, 2, 3},
		ImageMimeType: "image/jpeg",
	}); err != nil {
		t.Fatalf("adding template: %v", err)
	}
	return employee
}

func TestGuardTrustPolicyFiltersRecognisedFaces(t *testing.T) {
	ctx := context.Background()
	st := trustTestStore(t)
	alice := addEmployeeWithTemplate(t, st, "E001", "Alice", []float32{1, 0, 0})
	bob := addEmployeeWithTemplate(t, st, "E002", "Bob", []float32{0, 1, 0})

	faceEngine := &trustTestEngine{embedding: []float32{1, 0, 0}}
	analyzer := NewFaceAnalyzer(faceEngine, st, recognizer.Thresholds{Known: 0.45, Unknown: 0.35}, nil)
	img := engine.NewImage(64, 64)

	analyze := func() Verdict {
		t.Helper()
		verdict, err := analyzer(ctx, img)
		if err != nil {
			t.Fatalf("analyze: %v", err)
		}
		return verdict
	}

	// default policy: everybody enrolled is trusted
	verdict := analyze()
	if verdict.Known != 1 || verdict.Unknown != 0 {
		t.Fatalf("trust mode all must recognise Alice: %+v", verdict)
	}

	// allowlist containing Alice keeps her trusted
	if err := st.UpdateSettings(ctx, store.Settings{
		SettingTrustMode:        TrustModeAllowlist,
		SettingTrustedEmployees: []int64{alice.ID},
	}); err != nil {
		t.Fatalf("saving trust policy: %v", err)
	}
	verdict = analyze()
	if verdict.Known != 1 || verdict.Faces[0].Name != "Alice" {
		t.Fatalf("Alice must stay trusted: %+v", verdict)
	}

	// allowlist containing only Bob turns Alice into an untrusted stranger
	if err := st.UpdateSettings(ctx, store.Settings{
		SettingTrustedEmployees: []int64{bob.ID},
	}); err != nil {
		t.Fatalf("saving trust policy: %v", err)
	}
	verdict = analyze()
	if verdict.Known != 0 || verdict.Unknown != 1 {
		t.Fatalf("an employee outside the allowlist must be a stranger: %+v", verdict)
	}
	if verdict.Faces[0].Name != "" {
		t.Fatalf("untrusted faces must not leak the employee name: %+v", verdict.Faces[0])
	}
}

func TestGuardTrustPolicyExcludesAccountFacesInAllowlistMode(t *testing.T) {
	ctx := context.Background()
	st := trustTestStore(t)
	other := addEmployeeWithTemplate(t, st, "E009", "Other", []float32{0, 1, 0})
	user, err := st.CreateUser(ctx, "carol", "Carol", "hash", "user", true)
	if err != nil {
		t.Fatalf("creating user: %v", err)
	}
	if _, err := st.AddUserFace(ctx, user.ID, store.UserFaceEnrollment{
		Embedding:     []float32{1, 0, 0},
		ModelVersion:  "sface:test",
		QualityScore:  0.9,
		Image:         []byte{1, 2, 3},
		ImageMimeType: "image/jpeg",
	}); err != nil {
		t.Fatalf("binding account face: %v", err)
	}

	faceEngine := &trustTestEngine{embedding: []float32{1, 0, 0}}
	analyzer := NewFaceAnalyzer(faceEngine, st, recognizer.Thresholds{Known: 0.45, Unknown: 0.35}, nil)
	img := engine.NewImage(64, 64)

	// trust mode all: the bound account face is trusted
	if verdict, err := analyzer(ctx, img); err != nil || verdict.Known != 1 {
		t.Fatalf("account face must be trusted in all mode: %v %+v", err, verdict)
	}

	// allowlist mode: only employees count, account-bound faces do not
	if err := st.UpdateSettings(ctx, store.Settings{
		SettingTrustMode:        TrustModeAllowlist,
		SettingTrustedEmployees: []int64{other.ID},
	}); err != nil {
		t.Fatalf("saving trust policy: %v", err)
	}
	verdict, err := analyzer(ctx, img)
	if err != nil {
		t.Fatalf("analyze: %v", err)
	}
	if verdict.Known != 0 || verdict.Unknown != 1 {
		t.Fatalf("account faces must not be trusted by an employee allowlist: %+v", verdict)
	}
}

func TestGuardTrustSettingsRoundTrip(t *testing.T) {
	ctx := context.Background()
	st := trustTestStore(t)
	settings := DefaultSettings()
	settings.TrustMode = TrustModeAllowlist
	settings.TrustedEmployeeIDs = []int64{7, 5, 7}
	if err := SaveSettings(ctx, st, settings); err != nil {
		t.Fatalf("save: %v", err)
	}
	loaded := LoadSettings(ctx, st)
	if loaded.TrustMode != TrustModeAllowlist {
		t.Fatalf("trust mode = %q", loaded.TrustMode)
	}
	if len(loaded.TrustedEmployeeIDs) != 2 || loaded.TrustedEmployeeIDs[0] != 7 || loaded.TrustedEmployeeIDs[1] != 5 {
		t.Fatalf("trusted ids = %v, want the de-duplicated [7 5]", loaded.TrustedEmployeeIDs)
	}
}

func TestGuardTrustValidateRejectsEmptyAllowlist(t *testing.T) {
	settings := DefaultSettings()
	// Validate also checks the video source, so use a still picture: CI lanes
	// have no ffmpeg and no camera, and this test is only about the allowlist.
	photo := filepath.Join(t.TempDir(), "face.jpg")
	if err := os.WriteFile(photo, []byte{1, 2, 3}, 0o644); err != nil {
		t.Fatalf("writing self-test photo: %v", err)
	}
	settings.Source = "image:" + photo
	settings.TrustMode = TrustModeAllowlist
	if err := settings.Validate(); err == nil {
		t.Fatalf("an empty allowlist must be rejected")
	}
	settings.TrustedEmployeeIDs = []int64{1}
	if err := settings.Validate(); err != nil {
		t.Fatalf("a populated allowlist must be accepted: %v", err)
	}
	// an unknown mode falls back to "all" during normalisation
	settings.TrustMode = "nonsense"
	if err := settings.Validate(); err != nil {
		t.Fatalf("unknown trust mode must normalise to all: %v", err)
	}
}
