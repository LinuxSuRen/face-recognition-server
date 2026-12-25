package guard

import (
	"testing"
	"time"
)

func TestSessionSingleDeadline(t *testing.T) {
	var tr tracker
	start := time.Unix(100, 0)
	observe := func(sec int, v Verdict) decision {
		v.SessionMode = true
		return tr.observeWithDwell(v, start.Add(time.Duration(sec)*time.Second), 6*time.Second, 30*time.Second, TriggerNoKnownFace, dwellOptions{PresentMultiplier: 2, TrustedGrace: 10 * time.Second})
	}
	observe(0, Verdict{Known: 1, SessionActive: true})
	lost := Verdict{SessionActive: true, Present: true}
	if got := observe(1, lost); !got.Armed || got.Deadline != start.Add(7*time.Second) {
		t.Fatal(got)
	}
	if got := observe(5, Verdict{TrustedPresent: true, SessionActive: true, Unknown: 1}); got.Armed || got.Lock {
		t.Fatal(got)
	}
	observe(6, lost)
	if observe(11, lost).Lock {
		t.Fatal("early lock")
	}
	lost.SessionActive = false
	lost.ReidReason = "expired"
	if !observe(12, lost).Lock {
		t.Fatal("grace or multiplier extended the session")
	}
	if got := observe(13, lost); got.Lock || got.Deadline != start.Add(42*time.Second) {
		t.Fatal(got)
	}
}

func TestAnalysisSnapshotBoundedAndInvalidated(t *testing.T) {
	r := &run{epoch: nextEpoch.Add(1)}
	m := &Manager{run: r}
	start := time.Unix(100, 0)
	var first string
	for i := 0; i < 140; i++ {
		r.analyzedSeq += 4
		r.verdict.ReidReason = []string{"match", "missing"}[i%2]
		r.publish(start.Add(time.Duration(i)*time.Second), []byte{byte(i)}, 640, 480, decision{})
		if i == 0 {
			first = r.diagnostics.AnalysisID
		}
		if i == 3 {
			if b, ok := m.AnalyzedFrame(first); !ok || b[0] != 0 {
				t.Fatal("wrong JPEG after skipped camera frames")
			}
		}
	}
	if _, ok := m.AnalyzedFrame(first); ok {
		t.Fatal("expired id must not fall back to latest")
	}
	s := m.Status()
	if len(s.Timeline) != 32 || len(s.History) != 61 || s.FrameWidth != 640 || s.FrameHeight != 480 {
		t.Fatalf("snapshot: %+v", s)
	}
	r.invalidate(start.Add(141*time.Second), "reset")
	if _, ok := m.AnalyzedFrame(s.AnalysisID); ok || m.Status().AnalysisID != "" {
		t.Fatal("stale preview after reset")
	}
}
