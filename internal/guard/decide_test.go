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

	first := tr.observe(unknown, base, lockAfter, cooldown)
	if first.Lock || !first.Armed {
		t.Fatalf("first unknown frame must arm and not lock: %+v", first)
	}
	if d := tr.observe(unknown, base.Add(2*time.Second), lockAfter, cooldown); d.Lock {
		t.Fatalf("a 2s streak must not lock yet")
	}
	if d := tr.observe(unknown, base.Add(3*time.Second), lockAfter, cooldown); !d.Lock {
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

	tr.observe(unknown, base, lockAfter, cooldown)
	tr.observe(unknown, base.Add(2*time.Second), lockAfter, cooldown)
	// the owner steps into the frame: the streak restarts
	if d := tr.observe(mixed, base.Add(2500*time.Millisecond), lockAfter, cooldown); d.Lock || d.Armed {
		t.Fatalf("a known face must disarm the guard: %+v", d)
	}
	if d := tr.observe(unknown, base.Add(3*time.Second), lockAfter, cooldown); d.Lock {
		t.Fatalf("the streak must restart from zero")
	}
	if d := tr.observe(unknown, base.Add(6*time.Second), lockAfter, cooldown); !d.Lock {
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

	tr.observe(unknown, base, lockAfter, cooldown)
	if d := tr.observe(empty, base.Add(time.Second), lockAfter, cooldown); d.Lock || d.Armed {
		t.Fatalf("an empty frame must not keep the streak: %+v", d)
	}
	if d := tr.observe(unknown, base.Add(3*time.Second), lockAfter, cooldown); d.Lock {
		t.Fatalf("streak must restart after an empty frame")
	}
}

func TestTrackerIgnoresUnusableFaces(t *testing.T) {
	base := time.Unix(1_700_000_000, 0)
	var tr tracker
	unusable := Verdict{Unusable: 2}
	if d := tr.observe(unusable, base, time.Second, time.Minute); d.Lock || d.Armed {
		t.Fatalf("unusable faces must not arm the guard: %+v", d)
	}
}

func TestTrackerCooldownSuppressesRepeatedLocks(t *testing.T) {
	base := time.Unix(1_700_000_000, 0)
	var tr tracker
	unknown := Verdict{Unknown: 1}
	lockAfter := 2 * time.Second
	cooldown := 10 * time.Second

	tr.observe(unknown, base, lockAfter, cooldown)
	if d := tr.observe(unknown, base.Add(2*time.Second), lockAfter, cooldown); !d.Lock {
		t.Fatalf("first streak must lock")
	}
	// the stranger keeps standing there: no lock spam while cooling down
	for offset := 2; offset <= 10; offset++ {
		if d := tr.observe(unknown, base.Add(time.Duration(offset)*time.Second), lockAfter, cooldown); d.Lock {
			t.Fatalf("lock at %ds must be suppressed by the cooldown", offset)
		}
	}
	if d := tr.observe(unknown, base.Add(12*time.Second), lockAfter, cooldown); !d.Lock {
		t.Fatalf("after cooldown + a fresh streak the guard must lock again")
	}
}
