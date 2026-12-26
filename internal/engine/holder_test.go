package engine

import (
	"errors"
	"testing"
)

// holderStub is a minimal Engine used to verify Holder delegation.
type holderStub struct {
	version string
}

func (s *holderStub) Extract(_ *Image) ([]ExtractedFace, error) { return nil, nil }
func (s *holderStub) ModelVersion() string                      { return s.version }
func (s *holderStub) Close() error                              { return nil }

func TestHolderStartsUnavailableAndSwapsIn(t *testing.T) {
	holder := NewHolder(nil, "models_missing")
	if holder.Available() {
		t.Fatalf("an empty holder must report unavailable")
	}
	if holder.Reason() != "models_missing" {
		t.Fatalf("reason = %q", holder.Reason())
	}
	if _, err := holder.Extract(nil); !errors.Is(err, ErrEngineUnavailable) {
		t.Fatalf("empty Extract must return ErrEngineUnavailable, got %v", err)
	}
	if version := holder.ModelVersion(); version != "" {
		t.Fatalf("empty ModelVersion = %q", version)
	}

	engine := &holderStub{version: "sface:test"}
	holder.Set(engine, "")
	if !holder.Available() {
		t.Fatalf("holder must report available after Set")
	}
	if holder.Reason() != "" {
		t.Fatalf("reason must clear after Set, got %q", holder.Reason())
	}
	if holder.Get() != engine {
		t.Fatalf("Get must return the swapped engine")
	}
	if version := holder.ModelVersion(); version != "sface:test" {
		t.Fatalf("ModelVersion = %q", version)
	}
	if _, err := holder.Extract(nil); err != nil {
		t.Fatalf("Extract delegation failed: %v", err)
	}
}

func TestHolderProviderMethodsAreSafeWhenEmpty(t *testing.T) {
	holder := NewHolder(nil, "")
	if holder.EyesOpenSupported() || holder.PersonDetectionSupported() || holder.PersonReidSupported() {
		t.Fatalf("empty holder must report no optional capabilities")
	}
	if _, err := holder.DetectPersons(nil); !errors.Is(err, ErrEngineUnavailable) {
		t.Fatalf("empty DetectPersons = %v", err)
	}
	if _, err := holder.EmbedPerson(nil, PersonBox{}); !errors.Is(err, ErrEngineUnavailable) {
		t.Fatalf("empty EmbedPerson = %v", err)
	}
}
