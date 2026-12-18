//go:build linux

package screenlock

import (
	"context"
	"os"
	"testing"
)

// TestX11WakerInjectsInput exercises the real XTest path on developer
// machines; CI has no X server and skips it.
func TestX11WakerInjectsInput(t *testing.T) {
	if os.Getenv("DISPLAY") == "" || os.Getenv("XDG_SESSION_TYPE") == "wayland" ||
		os.Getenv("WAYLAND_DISPLAY") != "" {
		t.Skip("no X11 session available")
	}
	waker, err := DetectWaker()
	if err != nil {
		t.Skipf("no waker detected: %v", err)
	}
	if err := waker.Wake(context.Background()); err != nil {
		t.Fatalf("waking the display failed: %v", err)
	}
}
