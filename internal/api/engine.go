package api

import "github.com/LinuxSuRen/face-recognition-server/internal/engine"

// engineReady reports whether the (possibly dynamic) inference engine is
// usable right now. A *engine.Holder backs a background model download: it
// stays non-nil while the engine itself is still loading.
func engineReady(e engine.Engine) bool {
	if e == nil {
		return false
	}
	if holder, ok := e.(*engine.Holder); ok {
		return holder.Available()
	}
	return true
}

// engineReasonOf returns the classified unavailability reason for an engine,
// preferring the holder's live reason over the startup-time fallback.
func engineReasonOf(e engine.Engine, fallback string) string {
	if holder, ok := e.(*engine.Holder); ok {
		return holder.Reason()
	}
	if e == nil {
		return fallback
	}
	return ""
}
