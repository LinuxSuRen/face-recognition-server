package guard

import (
	"context"
	"github.com/LinuxSuRen/face-recognition-server/internal/engine"
	"testing"
	"time"
)

// The mock returns the same embedding even for a vacant, static chair.
// A fixed appearance without recent local change must not renew trust forever.
func TestRegionFallback(t *testing.T) {
	now := time.Unix(100, 0)
	reid := &personTestReid{emb: reidA}
	a, _ := newPersonAnalyzer(t, reidA, []engine.PersonBox{sessionBody}, reid, func() time.Time { return now })
	frame := func(shift int) Verdict {
		img := engine.NewImage(240, 320)
		for y := 50 + shift; y < 180+shift; y++ {
			for x := 80; x < 160; x++ {
				img.Set(x, y, 150, 150, 150)
			}
		}
		v, err := a.analyze(context.Background(), img)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	frame(0)
	a.personProvider = personTestProvider{}
	if v := frame(0); v.ReidReason != "face_only" || v.RegionBox != nil {
		t.Fatal(v)
	}
	a.engine = &personTestEngine{}
	reid.set([]float32{0.88, 0.475, 0})
	for i := 0; i < 12; i++ {
		now = now.Add(time.Second)
		v := frame(30 + 20*(i%2))
		if !v.TrustedPresent || v.ReidReason != "region_match" || v.RegionBox == nil || *v.RegionBox != sessionBody.BBoxXYXY || len(v.Persons) != 0 || v.MatchedPerson != nil || v.GallerySize != 1 || v.RegionThreshold != 0.8 {
			t.Fatalf("frame %d: %+v", i, v)
		}
	}
	now = now.Add(3 * time.Second)
	if v := frame(50); v.TrustedPresent || v.ReidReason != "region_static" {
		t.Fatal(v)
	}
	now = now.Add(6 * time.Second)
	if v := frame(10); v.TrustedPresent || v.SessionActive || v.RegionBox != nil || v.ReidReason != "expired" {
		t.Fatal(v)
	}
}

func TestRegionRejectsWeakOrConflictingEvidence(t *testing.T) {
	for _, tc := range []struct {
		name   string
		emb    []float32
		reason string
	}{
		{"weak", []float32{0.6, 0.8, 0}, "region_low"}, {"replacement", reidB, "region_low"}, {"failed", nil, "inference_error"}, {"static", reidA, "region_static"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &personTestReid{emb: reidA}
			a, _ := newPersonAnalyzer(t, reidA, []engine.PersonBox{sessionBody}, r, time.Now)
			a.recognizeOnce(t)
			a.engine = &personTestEngine{}
			a.personProvider = personTestProvider{}
			r.set(tc.emb)
			if v := a.recognizeOnce(t); v.TrustedPresent || v.ReidReason != tc.reason || v.GallerySize != 1 {
				t.Fatal(v)
			}
			if tc.reason != "region_static" && a.session.region != nil {
				t.Fatal("conflicting evidence retained old position")
			}
		})
	}
}

func TestRegionNotUsedAfterStrangerOrResolutionChange(t *testing.T) {
	for _, stranger := range []bool{false, true} {
		r := &personTestReid{emb: reidA}
		a, _ := newPersonAnalyzer(t, reidA, []engine.PersonBox{sessionBody}, r, time.Now)
		a.recognizeOnce(t)
		a.personProvider = personTestProvider{}
		a.engine = &personTestEngine{}
		img := engine.NewImage(1280, 720)
		if stranger {
			a.engine = &personTestEngine{embedding: reidB}
			img = engine.NewImage(240, 320)
		}
		v, err := a.analyze(context.Background(), img)
		if err != nil || v.TrustedPresent || v.RegionBox != nil || r.calls != 1 || a.session.region != nil {
			t.Fatal(v, err)
		}
	}
}
