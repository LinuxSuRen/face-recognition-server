package engine

import "sync"

// Holder swaps the live engine behind a stable interface. It lets the server
// start immediately (reporting the engine as unavailable) and light the engine
// up later once the background model download finishes, without re-wiring every
// consumer that captured an engine.Engine value.
type Holder struct {
	mu     sync.RWMutex
	engine Engine
	reason string
}

// NewHolder wraps an initial engine (possibly nil) and the classified reason it
// is unavailable, if any.
func NewHolder(eng Engine, reason string) *Holder {
	return &Holder{engine: eng, reason: reason}
}

// Available reports whether a usable engine is loaded.
func (h *Holder) Available() bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.engine != nil
}

// Get returns the current engine, or nil.
func (h *Holder) Get() Engine {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.engine
}

// Reason returns the classified unavailability reason when the engine is nil.
func (h *Holder) Reason() string {
	h.mu.RLock()
	defer h.mu.RUnlock()
	if h.engine != nil {
		return ""
	}
	return h.reason
}

// Set swaps in a new engine and its reason. The previous engine is left for the
// caller to Close, so shutdown can still release the original.
func (h *Holder) Set(eng Engine, reason string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.engine = eng
	h.reason = reason
}

// Extract delegates to the current engine.
func (h *Holder) Extract(img *Image) ([]ExtractedFace, error) {
	eng := h.Get()
	if eng == nil {
		return nil, ErrEngineUnavailable
	}
	return eng.Extract(img)
}

// ModelVersion delegates to the current engine.
func (h *Holder) ModelVersion() string {
	eng := h.Get()
	if eng == nil {
		return ""
	}
	return eng.ModelVersion()
}

// Close closes the current engine, if any.
func (h *Holder) Close() error {
	eng := h.Get()
	if eng == nil {
		return nil
	}
	return eng.Close()
}

// EyesOpenSupported delegates to the current engine's optional provider.
func (h *Holder) EyesOpenSupported() bool {
	eng := h.Get()
	provider, ok := eng.(EyeStateProvider)
	return ok && provider.EyesOpenSupported()
}

// PersonDetectionSupported delegates to the current engine's optional provider.
func (h *Holder) PersonDetectionSupported() bool {
	eng := h.Get()
	provider, ok := eng.(PersonDetectorProvider)
	return ok && provider.PersonDetectionSupported()
}

// DetectPersons delegates to the current engine's optional provider.
func (h *Holder) DetectPersons(img *Image) ([]PersonBox, error) {
	eng := h.Get()
	provider, ok := eng.(PersonDetectorProvider)
	if !ok {
		return nil, ErrEngineUnavailable
	}
	return provider.DetectPersons(img)
}

// PersonReidSupported delegates to the current engine's optional provider.
func (h *Holder) PersonReidSupported() bool {
	eng := h.Get()
	provider, ok := eng.(PersonReidProvider)
	return ok && provider.PersonReidSupported()
}

// EmbedPerson delegates to the current engine's optional provider.
func (h *Holder) EmbedPerson(img *Image, box PersonBox) ([]float32, error) {
	eng := h.Get()
	provider, ok := eng.(PersonReidProvider)
	if !ok {
		return nil, ErrEngineUnavailable
	}
	return provider.EmbedPerson(img, box)
}
