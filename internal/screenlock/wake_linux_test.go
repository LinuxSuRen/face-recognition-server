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
	if err := waker.Wake(context.Background(), false); err != nil {
		t.Fatalf("waking the display failed: %v", err)
	}
}

func TestWakeKeycode(t *testing.T) {
	if got := wakeKeycode(true); got != 36 {
		t.Fatalf("a confirmed locked screen must get Return (36), got %d", got)
	}
	if got := wakeKeycode(false); got != 50 {
		t.Fatalf("an unknown lock state must get Shift_L (50), got %d", got)
	}
}
