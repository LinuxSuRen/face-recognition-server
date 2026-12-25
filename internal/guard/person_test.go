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
	mu    sync.Mutex
	emb   []float32
	calls int
	byBox map[float32][]float32
}

func (r *personTestReid) PersonReidSupported() bool { return true }
func (r *personTestReid) EmbedPerson(_ *engine.Image, box engine.PersonBox) ([]float32, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls++
	if r.byBox != nil {
		return r.byBox[box.BBoxXYXY[0]], nil
	}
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
		SettingTrigger:         TriggerNoKnownFace,
		SettingLockAfter:       6,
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
	verdict, err := a.analyze(context.Background(), engine.NewImage(240, 320))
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
	person := engine.PersonBox{BBoxXYXY: [4]float32{50, 10, 190, 280}}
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
	if verdict.ReidSimilarity == nil || *verdict.ReidSimilarity < 0.5 {
		t.Fatalf("reid similarity must clear the threshold: %+v", verdict)
	}
}

func TestAnalyzerChangedPersonRequiresConfirmation(t *testing.T) {
	person := engine.PersonBox{BBoxXYXY: [4]float32{50, 10, 190, 280}}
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
	if !verdict.SessionActive || verdict.ReidReason != "uncertain" || verdict.ReidSimilarity == nil || *verdict.ReidSimilarity != 0 {
		t.Fatalf("first low frame must retain the gallery and show zero: %+v", verdict)
	}
	if v := analyzer.recognizeOnce(t); v.ReidReason != "mismatch" || v.TrustedPresent || !v.SessionActive {
		t.Fatalf("second low frame: %+v", v)
	}
	reid.set(reidA)
	if v := analyzer.recognizeOnce(t); v.ReidReason != "match" || !v.TrustedPresent {
		t.Fatalf("matching body must recover: %+v", v)
	}
}

func TestAnalyzerEmptyRoomDropsTrust(t *testing.T) {
	person := engine.PersonBox{BBoxXYXY: [4]float32{50, 10, 190, 280}}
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
	person := engine.PersonBox{BBoxXYXY: [4]float32{50, 10, 190, 280}}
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

var sessionBody = engine.PersonBox{BBoxXYXY: [4]float32{50, 10, 190, 280}}

func TestSessionOnlyComparesAgainstHistory(t *testing.T) {
	now := time.Now()
	r := &personTestReid{emb: reidA}
	a, _ := newPersonAnalyzer(t, nil, []engine.PersonBox{sessionBody}, r, func() time.Time { return now })
	if v := a.recognizeOnce(t); !v.SessionMode || v.SessionActive || v.TrustedPresent || v.ReidReason != "no_session" || r.calls != 0 {
		t.Fatalf("cold start: %+v", v)
	}
	a.engine = &personTestEngine{embedding: reidA}
	first := a.recognizeOnce(t)
	if first.ReidSimilarity != nil || first.ReidReason != "face_seed" || first.GallerySize != 1 || r.calls != 1 {
		t.Fatalf("self-comparison or redundant inference: %+v", first)
	}
	now = now.Add(time.Minute)
	r.set(reidB)
	if v := a.recognizeOnce(t); v.ReidReason != "face_update" || v.ReidSimilarity == nil || *v.ReidSimilarity != 0 || v.GallerySize != 2 || v.SessionSince != first.SessionSince || r.calls != 2 {
		t.Fatalf("not compared to previous sample: %+v", v)
	}
	a.engine = &personTestEngine{}
	r.set(reidA)
	if v := a.recognizeOnce(t); !v.TrustedPresent || v.GallerySize != 2 || r.calls != 3 {
		t.Fatalf("old sample lost: %+v", v)
	}
}

func TestSessionDoesNotReviveAfterDeadline(t *testing.T) {
	now := time.Now()
	r := &personTestReid{emb: reidA}
	a, _ := newPersonAnalyzer(t, reidA, []engine.PersonBox{sessionBody}, r, func() time.Time { return now })
	a.recognizeOnce(t)
	a.engine = &personTestEngine{}
	a.personProvider = personTestProvider{}
	if v := a.recognizeOnce(t); v.ReidReason != "region_static" || v.TrustedPresent || v.RegionBox == nil {
		t.Fatalf("first loss: %+v", v)
	}
	a.personProvider = personTestProvider{boxes: []engine.PersonBox{sessionBody}}
	r.set([]float32{0.45, 0.893, 0})
	for i := 0; i < 3; i++ {
		now = now.Add(time.Second)
		if v := a.recognizeOnce(t); v.ReidReason != "uncertain" || v.ReidLowThreshold != 0.4 || v.TrustedPresent {
			t.Fatalf("borderline: %+v", v)
		}
	}
	now = now.Add(3 * time.Second)
	r.set(reidA)
	if v := a.recognizeOnce(t); v.SessionActive || v.TrustedPresent || v.ReidReason != "expired" || v.GallerySize != 0 || v.TrustedName != "" {
		t.Fatalf("late body revived session: %+v", v)
	}
	if v := a.recognizeOnce(t); v.TrustedPresent || v.ReidReason != "no_session" {
		t.Fatalf("body seeded without a face: %+v", v)
	}
}

func TestSessionRejectsAmbiguousSeedAndHandlesBystander(t *testing.T) {
	other := engine.PersonBox{BBoxXYXY: [4]float32{195, 10, 235, 300}}
	r := &personTestReid{byBox: map[float32][]float32{50: reidA, 195: reidB}}
	a, _ := newPersonAnalyzer(t, reidA, []engine.PersonBox{sessionBody, sessionBody}, r, time.Now)
	if v := a.recognizeOnce(t); !v.SessionActive || !v.TrustedPresent || v.GallerySize != 0 || v.ReidReason != "face_only" || v.MatchedPerson != nil || r.calls != 0 {
		t.Fatalf("ambiguous crop learned: %+v", v)
	}
	a.personProvider = personTestProvider{boxes: []engine.PersonBox{sessionBody}}
	a.recognizeOnce(t)
	a.personProvider = personTestProvider{boxes: []engine.PersonBox{other, sessionBody}}
	a.engine = &personTestEngine{embedding: reidB}
	v := a.recognizeOnce(t)
	if !v.TrustedPresent || v.Unknown != 1 || v.MatchedPerson == nil || *v.MatchedPerson != 1 || len(v.ReidScores) != 2 || *v.ReidScores[0] != 0 || *v.ReidScores[1] != 1 || r.calls != 3 {
		t.Fatalf("bystander affected owner: %+v", v)
	}
}

func TestSessionNoFallbackToAnyBody(t *testing.T) {
	for _, reason := range []string{"reid_unavailable", "detector_unavailable", "inference_error", "disabled"} {
		t.Run(reason, func(t *testing.T) {
			r := &personTestReid{emb: reidA}
			a, st := newPersonAnalyzer(t, reidA, []engine.PersonBox{sessionBody}, r, time.Now)
			a.recognizeOnce(t)
			a.engine = &personTestEngine{}
			switch reason {
			case "reid_unavailable":
				a.reidProvider = nil
			case "detector_unavailable":
				a.personProvider = nil
			case "inference_error":
				r.set(nil)
			case "disabled":
				if err := st.UpdateSettings(context.Background(), store.Settings{SettingPersonReid: false}); err != nil {
					t.Fatal(err)
				}
			}
			if v := a.recognizeOnce(t); v.TrustedPresent || v.ReidReason != reason || v.ReidSimilarity != nil || (reason == "disabled" && v.SessionActive) {
				t.Fatalf("unexpected fallback: %+v", v)
			}
		})
	}
}

func TestSessionBoundToAuthorizedID(t *testing.T) {
	for _, revocation := range []string{"allowlist", "delete", "switch"} {
		t.Run(revocation, func(t *testing.T) {
			r := &personTestReid{emb: reidA}
			a, st := newPersonAnalyzer(t, reidA, []engine.PersonBox{sessionBody}, r, time.Now)
			other := addEmployeeWithTemplate(t, st, "E002", "Alice", reidB)
			a.recognizeOnce(t)
			ctx := context.Background()
			switch revocation {
			case "delete":
				if err := st.DeleteEmployee(ctx, a.session.id); err != nil {
					t.Fatal(err)
				}
			case "allowlist":
				if err := st.UpdateSettings(ctx, store.Settings{SettingTrustMode: TrustModeAllowlist, SettingTrustedEmployees: []int64{other.ID}}); err != nil {
					t.Fatal(err)
				}
			case "switch":
				a.engine = &personTestEngine{embedding: reidB}
				r.set(nil)
				if v := a.recognizeOnce(t); !v.TrustedPresent || a.session.id != other.ID || v.GallerySize != 0 {
					t.Fatalf("same name inherited previous template: %+v", v)
				}
				r.set(reidA)
			}
			a.engine = &personTestEngine{}
			if v := a.recognizeOnce(t); v.TrustedPresent || v.GallerySize != 0 || (revocation != "switch" && v.SessionActive) {
				t.Fatalf("old ID reused: %+v", v)
			}
		})
	}
}

func TestSessionResetAndEpoch(t *testing.T) {
	a, _ := newPersonAnalyzer(t, reidA, []engine.PersonBox{sessionBody}, &personTestReid{emb: reidA}, time.Now)
	state := &analysisContext{epoch: 1}
	ctx := context.WithValue(context.Background(), analysisKey{}, state)
	analyze := func() Verdict {
		v, err := a.analyze(ctx, engine.NewImage(240, 320))
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	analyze()
	a.engine = &personTestEngine{}
	state.epoch++
	if v := analyze(); v.SessionActive || v.TrustedPresent {
		t.Fatalf("retained across epoch: %+v", v)
	}
	a.engine = &personTestEngine{embedding: reidA}
	analyze()
	state.reset()
	if a.session.id != 0 || len(a.session.gallery) != 0 {
		t.Fatal("teardown retained appearance")
	}
}
