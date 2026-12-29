package store

import (
	"context"
	"math"
	"path/filepath"
	"testing"
)

func TestPersonAppearanceLifecycleAndBounds(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)

	if err := store.AddPersonAppearance(ctx, "guard", 7, []float32{1, 0, 0}); err != nil {
		t.Fatalf("add: %v", err)
	}
	if err := store.AddPersonAppearance(ctx, "guard", -3, []float32{0, 1, 0}); err != nil {
		t.Fatalf("add negative subject: %v", err)
	}
	// a non-finite embedding must be rejected
	if err := store.AddPersonAppearance(ctx, "guard", 7, []float32{float32(math.NaN())}); err == nil {
		t.Fatalf("NaN embedding must be rejected")
	}
	// an empty embedding must be rejected
	if err := store.AddPersonAppearance(ctx, "guard", 7, nil); err == nil {
		t.Fatalf("empty embedding must be rejected")
	}

	samples, err := store.ListPersonAppearances(ctx, "guard")
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(samples) != 2 || len(samples[7]) != 1 || len(samples[-3]) != 1 {
		t.Fatalf("unexpected samples: %+v", samples)
	}
	if len(samples[7][0]) != 3 || samples[7][0][0] != 1 || samples[7][0][1] != 0 || samples[7][0][2] != 0 {
		t.Fatalf("embedding not round-tripped: %+v", samples[7])
	}
}

func TestPersonAppearanceScopesAreIsolated(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	if err := store.AddPersonAppearance(ctx, "guard", 1, []float32{1, 0}); err != nil {
		t.Fatal(err)
	}
	if err := store.AddPersonAppearance(ctx, "fleet", 1, []float32{0, 1}); err != nil {
		t.Fatal(err)
	}
	guard, err := store.ListPersonAppearances(ctx, "guard")
	if err != nil || len(guard) != 1 || len(guard[1]) != 1 || guard[1][0][0] != 1 {
		t.Fatalf("guard scope: %+v %v", guard, err)
	}
	fleet, err := store.ListPersonAppearances(ctx, "fleet")
	if err != nil || len(fleet) != 1 || len(fleet[1]) != 1 || fleet[1][0][1] != 1 {
		t.Fatalf("fleet scope: %+v %v", fleet, err)
	}
}

func TestPersonAppearancePrunesToNewest(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)

	// each embedding is a distinct unit vector; the newest maxN must survive
	for i := 0; i < maxPersonAppearancesPerSubject+5; i++ {
		emb := make([]float32, maxPersonAppearancesPerSubject+5)
		emb[i] = 1
		if err := store.AddPersonAppearance(ctx, "guard", 1, emb); err != nil {
			t.Fatalf("add %d: %v", i, err)
		}
	}
	samples, err := store.ListPersonAppearances(ctx, "guard")
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if got := len(samples[1]); got != maxPersonAppearancesPerSubject {
		t.Fatalf("kept %d samples, want %d", got, maxPersonAppearancesPerSubject)
	}
	// the oldest embeddings (index 0..4) must have been evicted, so the first
	// kept sample is the one written at index 5.
	if samples[1][0][5] != 1 {
		t.Fatalf("oldest samples must be evicted, first kept = %+v", samples[1][0])
	}
}

func TestPersonAppearanceScopeColumnMigration(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "legacy.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	// simulate a database created before the scope column existed
	if _, err := s.db.Exec(`ALTER TABLE person_appearances DROP COLUMN scope`); err != nil {
		t.Fatal(err)
	}
	s.Close()

	reopened, err := Open(path)
	if err != nil {
		t.Fatalf("migrating legacy schema: %v", err)
	}
	defer reopened.Close()
	if err := reopened.AddPersonAppearance(ctx, "guard", 1, []float32{1, 0}); err != nil {
		t.Fatalf("add after migration: %v", err)
	}
	if samples, err := reopened.ListPersonAppearances(ctx, "guard"); err != nil || len(samples) != 1 || len(samples[1]) != 1 {
		t.Fatalf("list after migration: %+v %v", samples, err)
	}
}
