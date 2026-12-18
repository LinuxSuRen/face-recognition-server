//go:build linux

package screenlock

import (
	"os"
	"testing"
)

// TestDetectIdleReadsX11 reports success on a developer X11 session; CI has no
// display and skips it.
func TestDetectIdleReadsX11(t *testing.T) {
	if os.Getenv("DISPLAY") == "" || os.Getenv("XDG_SESSION_TYPE") == "wayland" ||
		os.Getenv("WAYLAND_DISPLAY") != "" {
		t.Skip("no X11 session available")
	}
	probe := DetectIdle()
	if probe == nil {
		t.Skip("no idle probe detected")
	}
	idle, known := probe()
	if !known || idle < 0 {
		t.Fatalf("idle probe = %v/%v", idle, known)
	}
}
