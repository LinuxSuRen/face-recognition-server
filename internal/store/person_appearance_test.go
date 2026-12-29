package store

import (
	"context"
	"math"
	"testing"
)

func TestPersonAppearanceLifecycleAndBounds(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)

	if err := store.AddPersonAppearance(ctx, 7, []float32{1, 0, 0}); err != nil {
		t.Fatalf("add: %v", err)
	}
	if err := store.AddPersonAppearance(ctx, -3, []float32{0, 1, 0}); err != nil {
		t.Fatalf("add negative subject: %v", err)
	}
	// a non-finite embedding must be rejected
	if err := store.AddPersonAppearance(ctx, 7, []float32{float32(math.NaN())}); err == nil {
		t.Fatalf("NaN embedding must be rejected")
	}
	// an empty embedding must be rejected
	if err := store.AddPersonAppearance(ctx, 7, nil); err == nil {
		t.Fatalf("empty embedding must be rejected")
	}

	samples, err := store.ListPersonAppearances(ctx)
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

func TestPersonAppearancePrunesToNewest(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)

	// each embedding is a distinct unit vector; the newest maxN must survive
	for i := 0; i < maxPersonAppearancesPerSubject+5; i++ {
		emb := make([]float32, maxPersonAppearancesPerSubject+5)
		emb[i] = 1
		if err := store.AddPersonAppearance(ctx, 1, emb); err != nil {
			t.Fatalf("add %d: %v", i, err)
		}
	}
	samples, err := store.ListPersonAppearances(ctx)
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
