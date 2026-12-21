//go:build linux

package guard

import "testing"

// TestNormalizeCameraColorMissingDevice ensures the refresh probe never fails
// a capture when the device path is wrong or the control set is absent.
func TestNormalizeCameraColorMissingDevice(t *testing.T) {
	if normalizeCameraColor("/dev/does-not-exist-xyz") {
		t.Fatalf("a missing device cannot be refreshed")
	}
}

func TestRefreshCameraColorIgnoresNonCameraSources(t *testing.T) {
	for _, spec := range []string{"image:/tmp/photo.jpg", "/tmp/photo.jpg", "rtsp://example/stream", ""} {
		if RefreshCameraColor(spec) {
			t.Fatalf("%q must not touch camera controls", spec)
		}
	}
	if RefreshCameraColor("v4l2:/dev/does-not-exist-xyz") {
		t.Fatalf("a missing camera node cannot be refreshed")
	}
}
