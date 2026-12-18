package recognizer

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/LinuxSuRen/face-recognition-server/internal/store"
)

func TestStrangerTrackerPromotesAfterRepeatedSightings(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "faces.sqlite3"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()
	tracker := &StrangerTracker{Store: st, KnowmThreshold: 0.45, ModelVersion: "sface:test"}

	embedding := []float32{1, 0, 0, 0}
	if _, employee, err := tracker.Track(ctx, embedding, []byte{1, 2, 3}, "image/jpeg", 0.9, 3); err != nil || employee != nil {
		t.Fatalf("first sighting must only create a track: %v %v", err, employee)
	}
	if _, employee, err := tracker.Track(ctx, embedding, []byte{1, 2, 3}, "image/jpeg", 0.9, 3); err != nil || employee != nil {
		t.Fatalf("second sighting must not promote yet: %v %v", err, employee)
	}
	_, employee, err := tracker.Track(ctx, embedding, []byte{1, 2, 3}, "image/jpeg", 0.9, 3)
	if err != nil {
		t.Fatalf("third sighting: %v", err)
	}
	if employee == nil {
		t.Fatalf("third sighting must promote the stranger")
	}
	if !employee.AutoEnrolled {
		t.Fatalf("promoted employee must be auto-enrolled: %+v", employee)
	}
	templates, err := st.ListTemplates(ctx, employee.ID)
	if err != nil || len(templates) != 1 {
		t.Fatalf("promoted employee must get one template: %v %+v", err, templates)
	}
	if templates[0].ModelVersion != "sface:test" {
		t.Fatalf("template model version = %q, want the tracker version", templates[0].ModelVersion)
	}
}
