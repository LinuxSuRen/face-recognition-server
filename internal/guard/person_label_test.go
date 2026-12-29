package guard

import (
	"context"
	"testing"
	"time"

	"github.com/LinuxSuRen/face-recognition-server/internal/engine"
	"github.com/LinuxSuRen/face-recognition-server/internal/recognizer"
)

func TestLabelPersonsAssignsAndRemembersName(t *testing.T) {
	person := engine.PersonBox{BBoxXYXY: [4]float32{50, 10, 190, 280}}
	reid := &personTestReid{emb: reidA}
	analyzer, _ := newPersonAnalyzer(t, reidA, []engine.PersonBox{person}, reid, time.Now)

	// a face-confirmed body learns and is labelled in the same frame
	if v := analyzer.recognizeOnce(t); v.Persons[0].Name != "Alice" {
		t.Fatalf("body must be labelled with the face-confirmed name: %+v", v)
	}
	// the face turns away; the learned gallery keeps the label
	analyzer.engine = &personTestEngine{embedding: nil}
	if v := analyzer.recognizeOnce(t); v.Persons[0].Name != "Alice" {
		t.Fatalf("body must keep its label while the face is hidden: %+v", v)
	}
}

func TestLabelPersonsPersistsAcrossRestart(t *testing.T) {
	person := engine.PersonBox{BBoxXYXY: [4]float32{50, 10, 190, 280}}
	analyzer, st := newPersonAnalyzer(t, reidA, []engine.PersonBox{person}, &personTestReid{emb: reidA}, time.Now)
	if v := analyzer.recognizeOnce(t); v.Persons[0].Name != "Alice" {
		t.Fatalf("first run must learn and label: %+v", v)
	}

	// a fresh analyzer on the same store (simulating a restart) with no face
	// must still label the body from the persisted gallery
	fresh := &FaceAnalyzer{
		engine:         &personTestEngine{embedding: nil},
		store:          st,
		thresholds:     recognizer.Thresholds{Known: 0.45, Unknown: 0.35},
		now:            time.Now,
		personProvider: personTestProvider{boxes: []engine.PersonBox{person}},
		reidProvider:   &personTestReid{emb: reidA},
	}
	if v := fresh.recognizeOnce(t); v.Persons[0].Name != "Alice" {
		t.Fatalf("persisted gallery must label the body after restart: %+v", v)
	}
}

func TestLabelPersonsDistinguishesMultiplePeople(t *testing.T) {
	alice := engine.PersonBox{BBoxXYXY: [4]float32{50, 10, 190, 280}}
	bob := engine.PersonBox{BBoxXYXY: [4]float32{200, 10, 320, 280}}
	reid := &personTestReid{byBox: map[float32][]float32{50: reidA, 200: reidB}}
	analyzer, st := newPersonAnalyzer(t, reidA, []engine.PersonBox{alice, bob}, reid, time.Now)
	addEmployeeWithTemplate(t, st, "E002", "Bob", []float32{0, 1, 0})

	// only Alice's face is visible this frame, so only her body can be learned;
	// Bob's body has no gallery yet and must stay unlabelled.
	v := analyzer.recognizeOnce(t)
	if v.Persons[0].Name != "Alice" {
		t.Fatalf("Alice's body must be labelled: %+v", v.Persons)
	}
	if v.Persons[1].Name != "" {
		t.Fatalf("Bob's body must stay unlabelled until his face is seen: %+v", v.Persons)
	}
}

func TestPersonGalleriesBestMatchThresholdAndScope(t *testing.T) {
	var p personGalleries
	reidC := []float32{0, 0, 1}
	p.learn(context.Background(), nil, "guard", 1, reidA)
	p.learn(context.Background(), nil, "guard", 2, reidB)
	// negative ids are valid platform accounts and must be learned and matched
	p.learn(context.Background(), nil, "guard", -3, reidC)
	names := map[int64]string{1: "Alice", 2: "Bob", -3: "Carol"}

	if id, name := p.bestMatch(reidA, names, 0.5); id != 1 || name != "Alice" {
		t.Fatalf("reidA must match Alice: %d %q", id, name)
	}
	if id, name := p.bestMatch(reidB, names, 0.5); id != 2 || name != "Bob" {
		t.Fatalf("reidB must match Bob: %d %q", id, name)
	}
	if id, name := p.bestMatch(reidC, names, 0.5); id != -3 || name != "Carol" {
		t.Fatalf("reidC must match the negative-id account: %d %q", id, name)
	}
	// an embedding close to nothing must be rejected by the threshold (the
	// 4-wide vector has a different length and matches no gallery)
	if id, name := p.bestMatch([]float32{1, 1, 1, 1}, names, 0.5); id != 0 || name != "" {
		t.Fatalf("unrelated embedding must not match: %d %q", id, name)
	}
	// a subject outside the trust index must never be labelled
	if id, name := p.bestMatch(reidB, map[int64]string{1: "Alice"}, 0.5); id != 0 || name != "" {
		t.Fatalf("untrusted subject must not be labelled: %d %q", id, name)
	}
	// a zero id is never learned
	p.learn(context.Background(), nil, "guard", 0, reidA)
	if len(p.byID) != 3 {
		t.Fatalf("zero id must not create a gallery: %+v", p.byID)
	}
	// a near-duplicate sample must not grow the gallery
	before := len(*p.byID[1])
	p.learn(context.Background(), nil, "guard", 1, reidA)
	if len(*p.byID[1]) != before {
		t.Fatalf("near-duplicate must not grow the gallery")
	}
}
