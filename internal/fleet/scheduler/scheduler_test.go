package scheduler

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/jpeg"
	"math"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/LinuxSuRen/face-recognition-server/internal/engine"
	"github.com/LinuxSuRen/face-recognition-server/internal/store"
)

type model func(*engine.Image) ([]engine.ExtractedFace, error)

func (m model) Extract(img *engine.Image) ([]engine.ExtractedFace, error) { return m(img) }
func (model) ModelVersion() string                                        { return "v1" }
func (model) Close() error                                                { return nil }

// reidModel is an engine whose face extraction and person appearances tests
// can change between frames.
type reidModel struct {
	mu         sync.Mutex
	face       bool
	query      []float32
	persons    []engine.PersonBox
	appearance []float32
}

func (m *reidModel) Extract(*engine.Image) ([]engine.ExtractedFace, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.face {
		return nil, nil
	}
	return []engine.ExtractedFace{{
		Face:      engine.Face{BBoxXYXY: [4]float32{80, 20, 160, 90}, Score: 0.95},
		Quality:   engine.Quality{Accepted: true, Score: 0.9, FaceSize: 70},
		Embedding: append([]float32(nil), m.query...),
	}}, nil
}

func (*reidModel) ModelVersion() string { return "v1" }
func (*reidModel) Close() error         { return nil }

func (m *reidModel) PersonDetectionSupported() bool { return true }
func (m *reidModel) DetectPersons(*engine.Image) ([]engine.PersonBox, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.persons, nil
}

func (m *reidModel) PersonReidSupported() bool { return true }
func (m *reidModel) EmbedPerson(*engine.Image, engine.PersonBox) ([]float32, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.appearance, nil
}

func (m *reidModel) setFace(on bool, query []float32) {
	m.mu.Lock()
	m.face, m.query = on, query
	m.mu.Unlock()
}

func (m *reidModel) setAppearance(embedding []float32) {
	m.mu.Lock()
	m.appearance = embedding
	m.mu.Unlock()
}

func frame(t *testing.T, width int) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := jpeg.Encode(&b, image.NewGray(image.Rect(0, 0, width, 1)), nil); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func setup(t *testing.T, m model) (*Scheduler, store.Device) {
	t.Helper()
	return setupEngine(t, m)
}

func setupEngine(t *testing.T, e engine.Engine) (*Scheduler, store.Device) {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	u, err := db.CreateUser(t.Context(), "owner", "", "", "user", true)
	if err != nil {
		t.Fatal(err)
	}
	s := New(t.Context(), db, e, 0.8)
	t.Cleanup(s.Wait)
	return s, store.Device{ID: 1, OwnerID: u.ID, Policy: store.DevicePolicy{
		Enabled: true, CameraID: "cam", Trigger: "no_known_face", LockAfterSeconds: 1,
		CooldownSeconds: 5, FPS: 1, WakeOnTrusted: true,
	}}
}

func receive[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case got := <-ch:
		return got
	case <-time.After(3 * time.Second):
		t.Fatal("timeout")
	}
	var zero T
	return zero
}

func idle(t *testing.T, g *Guard) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		g.s.mu.Lock()
		busy := g.busy
		g.s.mu.Unlock()
		if !busy {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("command stalled")
		}
		runtime.Gosched()
	}
}

func unexpected(context.Context, string, store.DeviceDecision) error {
	return errors.New("unexpected command")
}

func TestFairLatestUnderLoad(t *testing.T) {
	calls := make(chan int, 16)
	release := make(chan struct{})
	ctx := t.Context()
	s, d := setup(t, func(img *engine.Image) ([]engine.ExtractedFace, error) {
		calls <- img.Width
		if img.Width == 1 {
			select {
			case <-release:
			case <-ctx.Done():
			}
		}
		return nil, nil
	})
	a := s.Attach(ctx, d, unexpected)
	d.ID++
	b := s.Attach(ctx, d, unexpected)
	d.ID++
	c := s.Attach(ctx, d, unexpected)
	a.Offer(frame(t, 1))
	if receive(t, calls) != 1 {
		t.Fatal("first frame")
	}
	// All replacements must finish even though the shared model is blocked.
	b.Offer(frame(t, 2))
	a.Offer(frame(t, 3))
	c.Offer(frame(t, 4))
	var wg sync.WaitGroup
	for _, g := range []*Guard{a, b, c, a, b, c} {
		wg.Add(1)
		data := frame(t, 5)
		go func() {
			defer wg.Done()
			for range 1000 {
				g.Offer(data)
				_ = g.State()
			}
		}()
	}
	wg.Wait()
	for idx, g := range []*Guard{b, a, c} {
		data := frame(t, 6+idx)
		g.Offer(data)
		clear(data) // caller can reuse the transport buffer immediately
	}
	s.mu.Lock()
	n := s.ready.Len()
	s.mu.Unlock()
	if n != 3 {
		t.Fatalf("queued %d guards", n)
	}
	close(release)
	for _, want := range []int{6, 7, 8} {
		if got := receive(t, calls); got != want {
			t.Fatalf("width %d, want %d", got, want)
		}
	}
}

func TestPolicyReplacementCancelsInferenceAndPending(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	ctx := t.Context()
	processed := make(chan int, 4)
	s, d := setup(t, func(img *engine.Image) ([]engine.ExtractedFace, error) {
		if img.Width == 1 {
			close(started)
			select {
			case <-release:
			case <-ctx.Done():
			}
		}
		processed <- img.Width
		return nil, nil
	})
	old := s.Attach(ctx, d, func(context.Context, string, store.DeviceDecision) error { t.Error("obsolete command"); return nil })
	old.observe(time.Now().Add(-time.Second), verdict{}, nil)
	old.Offer(frame(t, 1))
	receive(t, started)
	old.Offer(frame(t, 2))
	d.Policy.Trigger = "unknown_face"
	current := s.Attach(ctx, d, unexpected)
	old.Close()
	old.Offer(frame(t, 3))
	current.Offer(frame(t, 4))
	close(release)
	for _, want := range []int{1, 4} {
		if got := receive(t, processed); got != want {
			t.Fatalf("processed %d want %d", got, want)
		}
	}
	if old.State() != "error" {
		t.Fatal("old guard still live")
	}
}

func TestAutoLockWakeAndCommandIsolation(t *testing.T) {
	s, d := setup(t, func(img *engine.Image) ([]engine.ExtractedFace, error) { return nil, nil })
	actions := make(chan string, 10)
	command := func(ctx context.Context, action string, _ store.DeviceDecision) error { actions <- action; return nil }
	g := s.Attach(t.Context(), d, command)
	d.ID++
	other := s.Attach(t.Context(), d, command)
	trusted := verdict{trusted: true}
	stranger := verdict{stranger: true}
	g.observe(time.Now().Add(-time.Second), stranger, nil)
	g.Offer(frame(t, 1))
	if receive(t, actions) != "lock" {
		t.Fatal("expected lock")
	}
	idle(t, g)
	other.observe(time.Now(), trusted, nil)
	g.observe(time.Now(), verdict{trusted: true, stranger: true}, nil)
	idle(t, other)
	idle(t, g)
	if len(actions) != 0 {
		t.Fatal("woke another device or with stranger present")
	}
	g.observe(time.Now(), trusted, nil)
	if receive(t, actions) != "wake" {
		t.Fatal("expected wake")
	}
	idle(t, g)
	g.observe(time.Now(), trusted, nil)
	g.observe(time.Now().Add(-time.Second), stranger, nil)
	g.observe(time.Now(), stranger, nil)
	idle(t, g)
	if len(actions) != 0 {
		t.Fatal("duplicate wake or ignored cooldown")
	}
}

func TestFailedLockDoesNotArmWake(t *testing.T) {
	s, d := setup(t, nil)
	actions := make(chan string, 3)
	g := s.Attach(t.Context(), d, func(_ context.Context, action string, _ store.DeviceDecision) error {
		actions <- action
		return errors.New("denied")
	})
	g.observe(time.Now().Add(-time.Second), verdict{}, nil)
	g.observe(time.Now(), verdict{}, nil)
	idle(t, g)
	if receive(t, actions) != "lock" || g.State() != "error" {
		t.Fatal("failed lock not reported")
	}
	g.observe(time.Now(), verdict{trusted: true}, nil)
	idle(t, g)
	if len(actions) != 0 {
		t.Fatal("woke after failed lock")
	}
}

func TestPreLockFrameCannotWake(t *testing.T) {
	ctx := t.Context()
	started, release := make(chan struct{}), make(chan struct{})
	processed := make(chan int, 4)
	s, d := setup(t, func(img *engine.Image) ([]engine.ExtractedFace, error) {
		if img.Width == 1 {
			close(started)
			select {
			case <-release:
			case <-ctx.Done():
			}
		} else {
			processed <- img.Width
		}
		return nil, nil
	})
	actions := make(chan string, 2)
	g := s.Attach(ctx, d, func(_ context.Context, action string, _ store.DeviceDecision) error { actions <- action; return nil })
	g.observe(time.Now().Add(-time.Second), verdict{}, nil)
	g.Offer(frame(t, 1))
	receive(t, started)
	g.Offer(frame(t, 2))
	close(release)
	if receive(t, actions) != "lock" {
		t.Fatal("expected lock")
	}
	idle(t, g)
	g.Offer(frame(t, 3))
	if receive(t, processed) != 3 {
		t.Fatal("stale pre-lock frame was analyzed")
	}
}

func TestCloseDuringCommandDoesNotBlockOtherDevices(t *testing.T) {
	processed := make(chan struct{}, 1)
	s, d := setup(t, func(*engine.Image) ([]engine.ExtractedFace, error) { processed <- struct{}{}; return nil, nil })
	started, canceled := make(chan struct{}), make(chan struct{})
	g := s.Attach(t.Context(), d, func(ctx context.Context, action string, _ store.DeviceDecision) error {
		close(started)
		<-ctx.Done()
		if ctx.Err() == context.Canceled {
			close(canceled)
		}
		return ctx.Err()
	})
	g.observe(time.Now().Add(-time.Second), verdict{}, nil)
	g.observe(time.Now(), verdict{}, nil)
	receive(t, started)
	d.ID++
	other := s.Attach(t.Context(), d, unexpected)
	other.Offer(frame(t, 1))
	receive(t, processed)
	go g.Close()
	g.Close()
	receive(t, canceled)
}

func TestFrameGapAndErrorsBreakStreak(t *testing.T) {
	s, d := setup(t, nil)
	g := s.Attach(t.Context(), d, func(context.Context, string, store.DeviceDecision) error { t.Error("stale lock"); return nil })
	now := time.Now()
	g.observe(now.Add(-time.Second), verdict{}, nil)
	g.observe(now, verdict{}, engine.ErrEngineUnavailable)
	g.observe(now, verdict{}, nil)
	g.observe(now.Add(maxGap+time.Second), verdict{}, nil)
	g.observe(now.Add(-time.Hour), verdict{}, nil)
	idle(t, g)
	if g.State() != "error" {
		t.Fatal("accepted expired result")
	}
}

func TestBounds(t *testing.T) {
	s, d := setup(t, func(*engine.Image) ([]engine.ExtractedFace, error) {
		t.Error("inference on rejected input")
		return nil, nil
	})
	first := s.Attach(t.Context(), d, unexpected)
	for range maxGuards - 1 {
		d.ID++
		if s.Attach(t.Context(), d, unexpected) == nil {
			t.Fatal("early refusal")
		}
	}
	d.ID++
	if s.Attach(t.Context(), d, unexpected) != nil {
		t.Fatal("no capacity bound")
	}
	first.Close()
	g := s.Attach(t.Context(), d, unexpected)
	if g == nil {
		t.Fatal("slot not reclaimed")
	}
	for _, data := range [][]byte{nil, []byte("not jpeg"), frame(t, 4097)} {
		if _, err := g.analyze(data, time.Now()); err == nil {
			t.Fatal("bad frame accepted")
		}
	}
	g.Offer(append(frame(t, 1), make([]byte, maxJPEG)...))
}

func TestTrustUsesLivePlatformAccounts(t *testing.T) {
	ctx := t.Context()
	query := []float32{1, 0}
	s, d := setup(t, func(*engine.Image) ([]engine.ExtractedFace, error) {
		return []engine.ExtractedFace{{Embedding: query}}, nil
	})
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	add := func(uid int64, embedding []float32, version string) {
		_, err := s.db.AddUserFace(ctx, uid, store.UserFaceEnrollment{Embedding: embedding, ModelVersion: version, Image: []byte{1}})
		check(err)
	}
	colleague, err := s.db.CreateUser(ctx, "other", "", "", "user", true)
	check(err)
	add(d.OwnerID, query, "old")
	add(colleague.ID, query, "v1")
	add(colleague.ID, []float32{0, 1}, "v1")
	add(d.OwnerID, []float32{0.9, 0.1}, "v1") // above threshold, but not the best match
	g := s.Attach(ctx, d, unexpected)
	data := frame(t, 1)
	assert := func(want bool) {
		t.Helper()
		v, err := g.analyze(data, time.Now())
		check(err)
		if v.trusted != want || v.stranger == want {
			t.Fatalf("trust=%v, want %v", v, want)
		}
	}
	assert(false)
	d.Policy.TrustedUserIDs = []int64{colleague.ID}
	g = s.Attach(ctx, d, unexpected)
	d.Policy.TrustedUserIDs[0] = 999
	assert(true)
	add(d.OwnerID, query, "v1")
	assert(false) // tied accounts are ambiguous even with both on the list
	off := false
	_, err = s.db.UpdateUser(ctx, colleague.ID, store.UserUpdate{Enabled: &off})
	check(err)
	assert(true)
	query = []float32{0, 1}
	e, err := s.db.CreateEmployee(ctx, "A", "A", "", true)
	check(err)
	_, err = s.db.AddTemplate(ctx, e.ID, store.Enrollment{Embedding: query, ModelVersion: "v1"})
	check(err)
	assert(false)
	check(s.db.SetBoundEmployee(ctx, d.OwnerID, &e.ID))
	assert(true)
	for _, bad := range [][]float32{{1, 0}, {0, 0}, {0, 1, 0}, {1, 1}, {0, float32(math.NaN())}, nil} {
		query = bad
		assert(false)
	}
	_, err = s.db.UpdateUser(ctx, d.OwnerID, store.UserUpdate{Enabled: &off})
	check(err)
	if _, err := g.analyze(data, time.Now()); err == nil {
		t.Fatal("disabled owner accepted")
	}
}

func TestTriggerModes(t *testing.T) {
	for _, tc := range []struct {
		v                      verdict
		unknown, absent, empty bool
	}{
		{verdict{}, false, true, true},
		{verdict{stranger: true}, true, true, false},
		{verdict{trusted: true}, false, false, false},
		{verdict{trusted: true, stranger: true}, false, false, false},
		{verdict{ReidInfo: ReidInfo{TrustedPresent: true}}, false, false, true},
	} {
		if tc.v.triggered("unknown_face") != tc.unknown || tc.v.triggered("no_known_face") != tc.absent || tc.v.triggered("no_face") != tc.empty {
			t.Errorf("wrong trigger for %+v", tc.v)
		}
	}
}

func enrollOwnerFace(t *testing.T, s *Scheduler, ownerID int64, embedding []float32) {
	t.Helper()
	if _, err := s.db.AddUserFace(t.Context(), ownerID, store.UserFaceEnrollment{
		Embedding: embedding, ModelVersion: "v1", Image: []byte{1},
	}); err != nil {
		t.Fatal(err)
	}
}

func newReidTest(t *testing.T, body []engine.PersonBox, appearance []float32) (*Scheduler, store.Device, *reidModel) {
	t.Helper()
	m := &reidModel{persons: body, appearance: appearance}
	s, d := setupEngine(t, m)
	enrollOwnerFace(t, s, d.OwnerID, []float32{1, 0})
	return s, d, m
}

func TestFleetSessionKeepsTrustWhileBodyMatches(t *testing.T) {
	body := []engine.PersonBox{{BBoxXYXY: [4]float32{50, 10, 200, 300}}}
	s, d, m := newReidTest(t, body, []float32{1, 0, 0})
	g := s.Attach(t.Context(), d, unexpected)
	data := frame(t, 240)
	now := time.Now()
	m.setFace(true, []float32{1, 0})
	v, err := g.analyze(data, now)
	if err != nil {
		t.Fatal(err)
	}
	if !v.trusted || !v.TrustedPresent || !v.SessionMode || !v.SessionActive || v.GallerySize != 1 || v.ReidReason != "face_seed" {
		t.Fatalf("trusted face must open a session: %+v", v)
	}
	// The face leaves the frame but the same body and appearance stay.
	m.setFace(false, nil)
	v, err = g.analyze(data, now.Add(100*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	if v.trusted || !v.TrustedPresent || !v.SessionActive || v.ReidReason != "match" ||
		v.ReidSimilarity == nil || *v.ReidSimilarity < 0.5 || v.triggered("no_known_face") {
		t.Fatalf("a matching body must keep the session trusted: %+v", v)
	}
}

func TestFleetSessionDropsTrustWhenAppearanceChanges(t *testing.T) {
	body := []engine.PersonBox{{BBoxXYXY: [4]float32{50, 10, 200, 300}}}
	s, d, m := newReidTest(t, body, []float32{1, 0, 0})
	g := s.Attach(t.Context(), d, unexpected)
	data := frame(t, 240)
	now := time.Now()
	m.setFace(true, []float32{1, 0})
	if _, err := g.analyze(data, now); err != nil {
		t.Fatal(err)
	}
	m.setFace(false, nil)
	m.setAppearance([]float32{0, 1, 0})
	v, err := g.analyze(data, now.Add(50*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	if v.TrustedPresent || !v.SessionActive || v.ReidReason != "uncertain" || !v.triggered("no_known_face") {
		t.Fatalf("first low frame must wait for confirmation: %+v", v)
	}
	v, err = g.analyze(data, now.Add(100*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	if v.TrustedPresent || !v.SessionActive || v.ReidReason != "mismatch" || !v.triggered("no_known_face") {
		t.Fatalf("second low frame must drop trust: %+v", v)
	}
	m.setAppearance([]float32{1, 0, 0})
	v, err = g.analyze(data, now.Add(150*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	if !v.TrustedPresent || v.ReidReason != "match" {
		t.Fatalf("a matching body must recover trust: %+v", v)
	}
}

func TestFleetSessionHonorsReidPolicy(t *testing.T) {
	body := []engine.PersonBox{{BBoxXYXY: [4]float32{50, 10, 200, 300}}}
	s, d, m := newReidTest(t, body, []float32{1, 0, 0})
	off := false
	d.Policy.PersonReid = &off
	g := s.Attach(t.Context(), d, unexpected)
	data := frame(t, 240)
	now := time.Now()
	m.setFace(true, []float32{1, 0})
	v, err := g.analyze(data, now)
	if err != nil {
		t.Fatal(err)
	}
	if v.SessionMode || v.ReidReason != "disabled" || !v.TrustedPresent {
		t.Fatalf("disabled ReID still opened a session mode: %+v", v)
	}
	m.setFace(false, nil)
	v, err = g.analyze(data, now.Add(100*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	if v.TrustedPresent || v.SessionMode || v.ReidReason != "disabled" || !v.triggered("no_known_face") {
		t.Fatalf("disabled ReID must stay face-only: %+v", v)
	}
}

func TestFleetSessionResetsOnStreamError(t *testing.T) {
	body := []engine.PersonBox{{BBoxXYXY: [4]float32{50, 10, 200, 300}}}
	s, d, m := newReidTest(t, body, []float32{1, 0, 0})
	g := s.Attach(t.Context(), d, unexpected)
	data := frame(t, 240)
	now := time.Now()
	m.setFace(true, []float32{1, 0})
	v, err := g.analyze(data, now)
	if err != nil {
		t.Fatal(err)
	}
	if g.session.Identity() == 0 {
		t.Fatal("trusted face did not open a session")
	}
	g.observe(now, v, errors.New("stream interrupted"))
	if g.session.Identity() != 0 {
		t.Fatal("session survived a stream error")
	}
}

func TestLockEventCarriesReidReason(t *testing.T) {
	s, d := setup(t, nil)
	decisions := make(chan store.DeviceDecision, 1)
	g := s.Attach(t.Context(), d, func(_ context.Context, _ string, decision store.DeviceDecision) error {
		decisions <- decision
		return nil
	})
	now := time.Now()
	v := verdict{ReidInfo: ReidInfo{SessionMode: true, ReidReason: "missing"}}
	g.observe(now.Add(-time.Second), v, nil)
	g.observe(now, v, nil)
	decision := receive(t, decisions)
	if decision.ReidReason != "missing" || decision.Reason != "no_face" {
		t.Fatalf("lock decision lost the ReID reason: %+v", decision)
	}
	idle(t, g)
}

func TestPreviewBoundToAnalysisAndGeneration(t *testing.T) {
	s, d := setup(t, func(*engine.Image) ([]engine.ExtractedFace, error) {
		return []engine.ExtractedFace{{Face: engine.Face{BBoxXYXY: [4]float32{0, 0, 1, 1}}}}, nil
	})
	decisions := make(chan store.DeviceDecision, 1)
	g := s.Attach(t.Context(), d, func(_ context.Context, _ string, v store.DeviceDecision) error { decisions <- v; return nil })
	first := frame(t, 2)
	v, err := g.analyze(first, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	g.observe(time.Now().Add(-time.Second), v, nil)
	if g.Analysis().HasFrame {
		t.Fatal("retained JPEG without viewer")
	}
	g.observe(time.Now(), v, nil)
	a := g.Analysis()
	if a.Width != 2 || a.Height != 1 || a.Unknown != 1 || a.Known != 0 || a.Faces[0].Similarity != nil || a.Faces[0].Box[2] != 1 || a.Deadline == "" || !a.Triggering || a.Reason != "untrusted" || a.ID == "" {
		t.Fatalf("invalid preview %+v", a)
	}
	decision := receive(t, decisions)
	if decision.Trigger != "no_known_face" || decision.Reason != "untrusted" || decision.ElapsedMS < 1000 || decision.LockAfterSeconds != 1 {
		t.Fatal(decision)
	}
	idle(t, g)
	v, err = g.analyze(frame(t, 3), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	g.observe(time.Now(), v, nil)
	if !bytes.Equal(first, g.Frame(a.ID)) {
		t.Fatal("new analysis replaced the requested frame")
	}
	next := g.Analysis()
	if next.ID == a.ID || next.Width != 3 || next.Cooldown == "" || g.Frame("wrong") != nil {
		t.Fatal(next)
	}
	d.ID++
	other := s.Attach(t.Context(), d, unexpected)
	if other.Frame(next.ID) != nil {
		t.Fatal("cross-device frame")
	}
	d.ID--
	replacement := s.Attach(t.Context(), d, unexpected)
	if g.Frame(next.ID) != nil || replacement.Frame(next.ID) != nil || g.Analysis().HasFrame {
		t.Fatal("obsolete frame survived replacement")
	}
}

func TestTrustIncludesUnboundEmployees(t *testing.T) {
	ctx := t.Context()
	query := []float32{1, 0}
	s, d := setup(t, func(*engine.Image) ([]engine.ExtractedFace, error) {
		return []engine.ExtractedFace{{Embedding: query}}, nil
	})
	e, err := s.db.CreateEmployee(ctx, "E001", "张三", "", true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.AddTemplate(ctx, e.ID, store.Enrollment{Embedding: query, ModelVersion: "v1"}); err != nil {
		t.Fatal(err)
	}
	analyze := func(g *Guard) verdict {
		t.Helper()
		v, err := g.analyze(frame(t, 1), time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	// unlisted unbound employee is a stranger
	if v := analyze(s.Attach(ctx, d, unexpected)); v.trusted || !v.stranger {
		t.Fatalf("unbound employee must be a stranger by default: %+v", v)
	}
	// listed unbound employee is trusted
	d.Policy.TrustedEmployeeIDs = []int64{e.ID}
	if v := analyze(s.Attach(ctx, d, unexpected)); !v.trusted || v.stranger {
		t.Fatalf("listed employee must be trusted: %+v", v)
	}
	// binding the employee to the owner makes it match as the account, never
	// as a duplicate employee id (which would be an ambiguous id=0)
	if err := s.db.SetBoundEmployee(ctx, d.OwnerID, &e.ID); err != nil {
		t.Fatal(err)
	}
	if v := analyze(s.Attach(ctx, d, unexpected)); !v.trusted {
		t.Fatalf("bound employee must stay trusted as its account: %+v", v)
	}
}

func TestFleetAnalysisLabelsNamesForTrustedPeople(t *testing.T) {
	ctx := t.Context()
	query := []float32{1, 0}
	body := []engine.PersonBox{{BBoxXYXY: [4]float32{50, 10, 200, 300}}}
	m := &reidModel{face: true, query: query, persons: body, appearance: []float32{1, 0}}
	s, d := setupEngine(t, m)
	e, err := s.db.CreateEmployee(ctx, "E001", "张三", "", true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.AddTemplate(ctx, e.ID, store.Enrollment{Embedding: query, ModelVersion: "v1"}); err != nil {
		t.Fatal(err)
	}
	d.Policy.TrustedEmployeeIDs = []int64{e.ID}
	v, err := s.Attach(ctx, d, unexpected).analyze(frame(t, 240), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(v.faces) != 1 || v.faces[0].Name != "张三" {
		t.Fatalf("face name: %+v", v.faces)
	}
	if len(v.persons) != 1 || v.persons[0].Name != "张三" {
		t.Fatalf("body name: %+v", v.persons)
	}
}
