//go:build linux

package guard

import "testing"

// TestNormalizeCameraColorMissingDevice ensures the refresh probe never fails
// a capture when the device path is wrong or the control set is absent.
func TestNormalizeCameraColorMissingDevice(t *testing.T) {
	normalizeCameraColor("/dev/does-not-exist-xyz")
}
