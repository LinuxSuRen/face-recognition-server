package guard

import (
	"context"
	"sync"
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

// personTestReid returns a programmable appearance embedding, standing in for
// the re-identification model in unit tests.
type personTestReid struct {
	mu  sync.Mutex
	emb []float32
}

func (r *personTestReid) PersonReidSupported() bool { return true }
func (r *personTestReid) EmbedPerson(_ *engine.Image, _ engine.PersonBox) ([]float32, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.emb, nil
}

func (r *personTestReid) set(emb []float32) {
	r.mu.Lock()
	r.emb = emb
	r.mu.Unlock()
}

// reidA and reidB are orthogonal embeddings: cosine(A, B) = 0.
var (
	reidA = []float32{1, 0, 0}
	reidB = []float32{0, 1, 0}
)

func newPersonAnalyzer(t *testing.T, embedding []float32, persons []engine.PersonBox,
	reid *personTestReid, clock func() time.Time) (*FaceAnalyzer, *store.Store) {
	t.Helper()
	st := trustTestStore(t)
	addEmployeeWithTemplate(t, st, "E001", "Alice", []float32{1, 0, 0})
	if err := st.UpdateSettings(context.Background(), store.Settings{
		SettingPersonDetection: true,
		SettingPersonReid:      true,
		SettingReidThreshold:   0.5,
	}); err != nil {
		t.Fatalf("saving settings: %v", err)
	}
	return &FaceAnalyzer{
		engine:         &personTestEngine{embedding: embedding},
		store:          st,
		thresholds:     recognizer.Thresholds{Known: 0.45, Unknown: 0.35},
		now:            clock,
		personProvider: personTestProvider{boxes: persons},
		reidProvider:   reid,
	}, st
}

// recognizeOnce runs one frame and returns the verdict, failing the test on an
// analyze error.
func (a *FaceAnalyzer) recognizeOnce(t *testing.T) Verdict {
	t.Helper()
	verdict, err := a.analyze(context.Background(), bodyImage([3]uint8{200, 40, 40}))
	if err != nil {
		t.Fatalf("analyze: %v", err)
	}
	return verdict
}

func TestAnalyzerTrustedFaceOpensSession(t *testing.T) {
	person := engine.PersonBox{BBoxXYXY: [4]float32{50, 10, 200, 300}}
	reid := &personTestReid{emb: reidA}
	analyzer, _ := newPersonAnalyzer(t, []float32{1, 0, 0}, []engine.PersonBox{person}, reid, time.Now)

	verdict := analyzer.recognizeOnce(t)
	if verdict.Known != 1 || !verdict.TrustedPresent {
		t.Fatalf("a recognised awake face must be trusted present: %+v", verdict)
	}
	if !verdict.SessionActive || verdict.TrustedName != "Alice" {
		t.Fatalf("a trusted face must open a named session: %+v", verdict)
	}
}

func TestAnalyzerSessionKeepsTrustWhileBodyMatches(t *testing.T) {
	person := engine.PersonBox{BBoxXYXY: [4]float32{50, 60, 190, 280}}
	reid := &personTestReid{emb: reidA}
	analyzer, _ := newPersonAnalyzer(t, []float32{1, 0, 0}, []engine.PersonBox{person}, reid, time.Now)

	if verdict := analyzer.recognizeOnce(t); !verdict.TrustedPresent {
		t.Fatalf("step 1 must open the session: %+v", verdict)
	}
	// the face turns away; the same body with the same appearance stays
	analyzer.engine = &personTestEngine{embedding: nil}
	verdict := analyzer.recognizeOnce(t)
	if !verdict.TrustedPresent || !verdict.SessionActive {
		t.Fatalf("a matching body must keep the session trusted while the face is hidden: %+v", verdict)
	}
	if verdict.ReidSimilarity < 0.5 {
		t.Fatalf("reid similarity must clear the threshold: %+v", verdict)
	}
}

func TestAnalyzerChangedPersonEndsSession(t *testing.T) {
	person := engine.PersonBox{BBoxXYXY: [4]float32{50, 60, 190, 280}}
	reid := &personTestReid{emb: reidA}
	analyzer, _ := newPersonAnalyzer(t, []float32{1, 0, 0}, []engine.PersonBox{person}, reid, time.Now)

	if verdict := analyzer.recognizeOnce(t); !verdict.TrustedPresent {
		t.Fatalf("step 1 must open the session: %+v", verdict)
	}
	// somebody else takes the seat: the face is gone and the body appearance
	// no longer matches the recorded one
	analyzer.engine = &personTestEngine{embedding: nil}
	reid.set(reidB)
	verdict := analyzer.recognizeOnce(t)
	if verdict.TrustedPresent {
		t.Fatalf("a changed appearance must drop the trusted presence: %+v", verdict)
	}
	if verdict.SessionActive {
		t.Fatalf("a changed person must end the session: %+v", verdict)
	}
}

func TestAnalyzerEmptyRoomDropsTrust(t *testing.T) {
	person := engine.PersonBox{BBoxXYXY: [4]float32{50, 60, 190, 280}}
	reid := &personTestReid{emb: reidA}
	analyzer, _ := newPersonAnalyzer(t, []float32{1, 0, 0}, []engine.PersonBox{person}, reid, time.Now)

	if verdict := analyzer.recognizeOnce(t); !verdict.TrustedPresent {
		t.Fatalf("step 1 must open the session: %+v", verdict)
	}
	// the person leaves the frame entirely
	analyzer.engine = &personTestEngine{embedding: nil}
	analyzer.personProvider = personTestProvider{boxes: nil}
	verdict := analyzer.recognizeOnce(t)
	if verdict.TrustedPresent {
		t.Fatalf("an empty room must drop the trusted presence: %+v", verdict)
	}
	if !verdict.SessionActive {
		t.Fatalf("the session must survive a brief absence so a returning person stays trusted: %+v", verdict)
	}
}

func TestAnalyzerSessionHasNoFixedExpiry(t *testing.T) {
	person := engine.PersonBox{BBoxXYXY: [4]float32{50, 60, 190, 280}}
	reid := &personTestReid{emb: reidA}
	now := time.Now()
	clock := func() time.Time { return now }
	analyzer, _ := newPersonAnalyzer(t, []float32{1, 0, 0}, []engine.PersonBox{person}, reid, clock)

	if verdict := analyzer.recognizeOnce(t); !verdict.TrustedPresent {
		t.Fatalf("step 1 must open the session: %+v", verdict)
	}
	// hours later, with the same body still in frame, the session must still
	// hold: there is no fixed identity-hold window anymore
	now = now.Add(2 * time.Hour)
	analyzer.engine = &personTestEngine{embedding: nil}
	verdict := analyzer.recognizeOnce(t)
	if !verdict.TrustedPresent {
		t.Fatalf("the session must have no fixed expiry: %+v", verdict)
	}
}
