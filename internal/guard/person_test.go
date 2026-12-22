package guard

import (
	"context"
	"testing"
	"time"

	"github.com/LinuxSuRen/face-recognition-server/internal/engine"
	"github.com/LinuxSuRen/face-recognition-server/internal/recognizer"
	"github.com/LinuxSuRen/face-recognition-server/internal/store"
)

// personTestEngine returns one trusted face while its embedding is non-nil.
type personTestEngine struct {
	embedding []float32
}

func (e *personTestEngine) Extract(_ *engine.Image) ([]engine.ExtractedFace, error) {
	if e.embedding == nil {
		return nil, nil
	}
	return []engine.ExtractedFace{{
		Face:      engine.Face{BBoxXYXY: [4]float32{80, 20, 160, 90}, Score: 0.95},
		Quality:   engine.Quality{Accepted: true, Score: 0.9, FaceSize: 70},
		Embedding: e.embedding,
	}}, nil
}

func (e *personTestEngine) ModelVersion() string { return "sface:test" }
func (e *personTestEngine) Close() error         { return nil }

// personTestProvider returns the configured person boxes.
type personTestProvider struct {
	boxes []engine.PersonBox
}

func (p personTestProvider) PersonDetectionSupported() bool { return true }
func (p personTestProvider) DetectPersons(*engine.Image) ([]engine.PersonBox, error) {
	return p.boxes, nil
}

func newPersonAnalyzer(t *testing.T, embedding []float32, persons []engine.PersonBox,
	idle func() (time.Duration, bool), clock func() time.Time) (*FaceAnalyzer, *store.Store) {
	t.Helper()
	st := trustTestStore(t)
	addEmployeeWithTemplate(t, st, "E001", "Alice", []float32{1, 0, 0})
	if err := st.UpdateSettings(context.Background(), store.Settings{
		SettingActivitySeconds:     float64(120),
		SettingIdentityHoldSeconds: float64(300),
		SettingAppearanceThreshold: 0.6,
		SettingPersonDetection:     true,
	}); err != nil {
		t.Fatalf("saving settings: %v", err)
	}
	return &FaceAnalyzer{
		engine:         &personTestEngine{embedding: embedding},
		store:          st,
		thresholds:     recognizer.Thresholds{Known: 0.45, Unknown: 0.35},
		idle:           idle,
		now:            clock,
		personProvider: personTestProvider{boxes: persons},
	}, st
}

func TestAnalyzerTrustsAwakeFace(t *testing.T) {
	ctx := context.Background()
	analyzer, _ := newPersonAnalyzer(t, []float32{1, 0, 0}, nil,
		func() (time.Duration, bool) { return 0, false }, time.Now)
	verdict, err := analyzer.analyze(ctx, bodyImage([3]uint8{200, 40, 40}))
	if err != nil {
		t.Fatalf("analyze: %v", err)
	}
	if verdict.Known != 1 || !verdict.TrustedPresent {
		t.Fatalf("a recognised awake face must be trusted present: %+v", verdict)
	}
	if analyzer.lastTrustedAt.IsZero() {
		t.Fatalf("identity must be recorded for a trusted face")
	}
}

func TestAnalyzerUserActivityKeepsTrustWhileABodyIsVisible(t *testing.T) {
	ctx := context.Background()
	person := engine.PersonBox{BBoxXYXY: [4]float32{50, 60, 190, 280}}
	analyzer, _ := newPersonAnalyzer(t, nil, []engine.PersonBox{person},
		func() (time.Duration, bool) { return 10 * time.Second, true }, time.Now)
	verdict, err := analyzer.analyze(ctx, bodyImage([3]uint8{200, 40, 40}))
	if err != nil {
		t.Fatalf("analyze: %v", err)
	}
	if verdict.Known != 0 || !verdict.TrustedPresent || !verdict.UserActive {
		t.Fatalf("active keyboard/mouse with a body in view must keep trust: %+v", verdict)
	}
}

func TestAnalyzerEmptyRoomDropsTrustDespiteActivity(t *testing.T) {
	ctx := context.Background()
	// no face, no body, but the keyboard was used seconds ago: this is the
	// owner leaving, not a head turn, so the guard must arm
	analyzer, _ := newPersonAnalyzer(t, nil, nil,
		func() (time.Duration, bool) { return 10 * time.Second, true }, time.Now)
	verdict, err := analyzer.analyze(ctx, bodyImage([3]uint8{200, 40, 40}))
	if err != nil {
		t.Fatalf("analyze: %v", err)
	}
	if verdict.TrustedPresent {
		t.Fatalf("an empty room must drop trust even with recent activity: %+v", verdict)
	}
}

func TestAnalyzerIdentityHoldMatchesAppearance(t *testing.T) {
	ctx := context.Background()
	now := time.Now()
	clock := func() time.Time { return now }
	person := engine.PersonBox{BBoxXYXY: [4]float32{50, 60, 190, 280}}
	analyzer, _ := newPersonAnalyzer(t, []float32{1, 0, 0}, []engine.PersonBox{person},
		func() (time.Duration, bool) { return 500 * time.Second, true }, clock)

	// 1. recognise the trusted face and record its appearance
	if verdict, err := analyzer.analyze(ctx, bodyImage([3]uint8{200, 40, 40})); err != nil || !verdict.TrustedPresent {
		t.Fatalf("step 1 must be trusted: %+v err=%v", verdict, err)
	}
	// 2. face disappears; the same person is still detected with a matching appearance
	now = now.Add(30 * time.Second)
	analyzer.engine = &personTestEngine{embedding: nil}
	verdict, err := analyzer.analyze(ctx, bodyImage([3]uint8{200, 40, 40}))
	if err != nil {
		t.Fatalf("analyze: %v", err)
	}
	if !verdict.TrustedPresent {
		t.Fatalf("identity hold with a matching appearance must stay trusted: %+v", verdict)
	}
	// 3. somebody else takes the seat: the appearance no longer matches
	verdict, err = analyzer.analyze(ctx, bodyImage([3]uint8{40, 40, 200}))
	if err != nil {
		t.Fatalf("analyze: %v", err)
	}
	if verdict.TrustedPresent {
		t.Fatalf("a changed appearance must drop the trusted presence: %+v", verdict)
	}
}

func TestAnalyzerIdentityHoldExpires(t *testing.T) {
	ctx := context.Background()
	now := time.Now()
	clock := func() time.Time { return now }
	person := engine.PersonBox{BBoxXYXY: [4]float32{50, 60, 190, 280}}
	analyzer, _ := newPersonAnalyzer(t, []float32{1, 0, 0}, []engine.PersonBox{person},
		func() (time.Duration, bool) { return 500 * time.Second, true }, clock)

	if verdict, err := analyzer.analyze(ctx, bodyImage([3]uint8{200, 40, 40})); err != nil || !verdict.TrustedPresent {
		t.Fatalf("step 1 must be trusted: %+v err=%v", verdict, err)
	}
	now = now.Add(400 * time.Second) // beyond IdentityHoldSeconds (300)
	analyzer.engine = &personTestEngine{embedding: nil}
	verdict, err := analyzer.analyze(ctx, bodyImage([3]uint8{200, 40, 40}))
	if err != nil {
		t.Fatalf("analyze: %v", err)
	}
	if verdict.TrustedPresent {
		t.Fatalf("identity hold must expire after the window: %+v", verdict)
	}
}
