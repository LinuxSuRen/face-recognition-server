package guard

import (
	"testing"
	"time"
)

func TestTrackerLocksOnlyAfterTheUnknownStreakLasts(t *testing.T) {
	base := time.Unix(1_700_000_000, 0)
	var tr tracker
	unknown := Verdict{Unknown: 1, Faces: []FaceInfo{{Status: "unknown", Similarity: 0.21}}}
	lockAfter := 3 * time.Second
	cooldown := 30 * time.Second

	first := tr.observe(unknown, base, lockAfter, cooldown, TriggerUnknownFace)
	if first.Lock || !first.Armed {
		t.Fatalf("first unknown frame must arm and not lock: %+v", first)
	}
	if d := tr.observe(unknown, base.Add(2*time.Second), lockAfter, cooldown, TriggerUnknownFace); d.Lock {
		t.Fatalf("a 2s streak must not lock yet")
	}
	if d := tr.observe(unknown, base.Add(3*time.Second), lockAfter, cooldown, TriggerUnknownFace); !d.Lock {
		t.Fatalf("a 3s streak must lock")
	}
}

func TestTrackerDisarmsOnKnownFace(t *testing.T) {
	base := time.Unix(1_700_000_000, 0)
	var tr tracker
	unknown := Verdict{Unknown: 1}
	mixed := Verdict{Known: 1, Unknown: 1}
	lockAfter := 3 * time.Second
	cooldown := 30 * time.Second

	tr.observe(unknown, base, lockAfter, cooldown, TriggerUnknownFace)
	tr.observe(unknown, base.Add(2*time.Second), lockAfter, cooldown, TriggerUnknownFace)
	// the owner steps into the frame: the streak restarts
	if d := tr.observe(mixed, base.Add(2500*time.Millisecond), lockAfter, cooldown, TriggerUnknownFace); d.Lock || d.Armed {
		t.Fatalf("a known face must disarm the guard: %+v", d)
	}
	if d := tr.observe(unknown, base.Add(3*time.Second), lockAfter, cooldown, TriggerUnknownFace); d.Lock {
		t.Fatalf("the streak must restart from zero")
	}
	if d := tr.observe(unknown, base.Add(6*time.Second), lockAfter, cooldown, TriggerUnknownFace); !d.Lock {
		t.Fatalf("a fresh full streak must lock")
	}
}

func TestTrackerDisarmsWhenNobodyIsInFrame(t *testing.T) {
	base := time.Unix(1_700_000_000, 0)
	var tr tracker
	unknown := Verdict{Unknown: 1}
	empty := Verdict{}
	lockAfter := 3 * time.Second
	cooldown := 30 * time.Second

	tr.observe(unknown, base, lockAfter, cooldown, TriggerUnknownFace)
	if d := tr.observe(empty, base.Add(time.Second), lockAfter, cooldown, TriggerUnknownFace); d.Lock || d.Armed {
		t.Fatalf("an empty frame must not keep the streak: %+v", d)
	}
	if d := tr.observe(unknown, base.Add(3*time.Second), lockAfter, cooldown, TriggerUnknownFace); d.Lock {
		t.Fatalf("streak must restart after an empty frame")
	}
}

func TestTrackerIgnoresUnusableFaces(t *testing.T) {
	base := time.Unix(1_700_000_000, 0)
	var tr tracker
	unusable := Verdict{Unusable: 2}
	if d := tr.observe(unusable, base, time.Second, time.Minute, TriggerUnknownFace); d.Lock || d.Armed {
		t.Fatalf("unusable faces must not arm the guard: %+v", d)
	}
}

func TestTrackerCooldownSuppressesRepeatedLocks(t *testing.T) {
	base := time.Unix(1_700_000_000, 0)
	var tr tracker
	unknown := Verdict{Unknown: 1}
	lockAfter := 2 * time.Second
	cooldown := 10 * time.Second

	tr.observe(unknown, base, lockAfter, cooldown, TriggerUnknownFace)
	if d := tr.observe(unknown, base.Add(2*time.Second), lockAfter, cooldown, TriggerUnknownFace); !d.Lock {
		t.Fatalf("first streak must lock")
	}
	// the stranger keeps standing there: no lock spam while cooling down
	for offset := 2; offset <= 10; offset++ {
		if d := tr.observe(unknown, base.Add(time.Duration(offset)*time.Second), lockAfter, cooldown, TriggerUnknownFace); d.Lock {
			t.Fatalf("lock at %ds must be suppressed by the cooldown", offset)
		}
	}
	if d := tr.observe(unknown, base.Add(12*time.Second), lockAfter, cooldown, TriggerUnknownFace); !d.Lock {
		t.Fatalf("after cooldown + a fresh streak the guard must lock again")
	}
}

func TestTrackerNoKnownFaceLocksWhenTheOwnerLeaves(t *testing.T) {
	base := time.Unix(1_700_000_000, 0)
	lockAfter := 3 * time.Second
	cooldown := 30 * time.Second

	known := Verdict{Known: 1, Faces: []FaceInfo{{Status: "known"}}}
	empty := Verdict{}

	var tr tracker
	if d := tr.observe(known, base, lockAfter, cooldown, TriggerNoKnownFace); d.Lock || d.Armed {
		t.Fatalf("a recognized owner must not arm the absence mode: %+v", d)
	}
	if d := tr.observe(empty, base.Add(time.Second), lockAfter, cooldown, TriggerNoKnownFace); !d.Armed || d.Lock {
		t.Fatalf("an empty frame must start the absence streak: %+v", d)
	}
	if d := tr.observe(empty, base.Add(4*time.Second), lockAfter, cooldown, TriggerNoKnownFace); !d.Lock {
		t.Fatalf("a 3s absence streak must lock")
	}

	// a stranger is also "nobody recognizable", so it keeps the streak
	var stranger tracker
	strangerOnly := Verdict{Unknown: 1, Faces: []FaceInfo{{Status: "unknown"}}}
	if d := stranger.observe(strangerOnly, base, lockAfter, cooldown, TriggerNoKnownFace); !d.Armed {
		t.Fatalf("a stranger must arm the absence mode: %+v", d)
	}
	if d := stranger.observe(strangerOnly, base.Add(3*time.Second), lockAfter, cooldown, TriggerNoKnownFace); !d.Lock {
		t.Fatalf("a stranger-only streak must lock in the absence mode")
	}
}

func TestTrackerNoFaceModeNeedsAnEmptyFrame(t *testing.T) {
	base := time.Unix(1_700_000_000, 0)
	lockAfter := 3 * time.Second
	cooldown := 30 * time.Second

	var tr tracker
	stranger := Verdict{Unknown: 1, Faces: []FaceInfo{{Status: "unknown"}}}
	// a stranger keeps the guard disarmed: only a truly empty frame counts
	if d := tr.observe(stranger, base, lockAfter, cooldown, TriggerNoFace); d.Lock || d.Armed {
		t.Fatalf("a stranger must not arm the no_face mode: %+v", d)
	}
	// a mis-recognized owner (unusable face) still counts as present
	unusable := Verdict{Unusable: 1, Faces: []FaceInfo{{Status: "unusable"}}}
	if d := tr.observe(unusable, base.Add(time.Second), lockAfter, cooldown, TriggerNoFace); d.Lock || d.Armed {
		t.Fatalf("an unusable face must not arm the no_face mode: %+v", d)
	}
	empty := Verdict{}
	if d := tr.observe(empty, base.Add(2*time.Second), lockAfter, cooldown, TriggerNoFace); !d.Armed {
		t.Fatalf("an empty frame must arm the no_face mode: %+v", d)
	}
	if d := tr.observe(empty, base.Add(5*time.Second), lockAfter, cooldown, TriggerNoFace); !d.Lock {
		t.Fatalf("a 3s empty streak must lock")
	}
}

func TestTriggeredModes(t *testing.T) {
	known := Verdict{Known: 1, Faces: []FaceInfo{{Status: "known"}}}
	unknown := Verdict{Unknown: 1, Faces: []FaceInfo{{Status: "unknown"}}}
	empty := Verdict{}
	unusable := Verdict{Unusable: 1, Faces: []FaceInfo{{Status: "unusable"}}}

	cases := []struct {
		trigger string
		verdict Verdict
		want    bool
	}{
		{TriggerUnknownFace, unknown, true},
		{TriggerUnknownFace, known, false},
		{TriggerUnknownFace, empty, false},
		{TriggerUnknownFace, unusable, false},
		{TriggerNoKnownFace, empty, true},
		{TriggerNoKnownFace, unknown, true},
		{TriggerNoKnownFace, unusable, true},
		{TriggerNoKnownFace, known, false},
		{TriggerNoFace, empty, true},
		{TriggerNoFace, unknown, false},
		{TriggerNoFace, unusable, false},
		{TriggerNoFace, known, false},
	}
	for _, testCase := range cases {
		if got := triggered(testCase.trigger, testCase.verdict); got != testCase.want {
			t.Fatalf("triggered(%s, %+v) = %v, want %v", testCase.trigger, testCase.verdict, got, testCase.want)
		}
	}
}
