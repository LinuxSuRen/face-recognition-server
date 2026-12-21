//go:build !linux

package guard

// normalizeCameraColor is a no-op outside Linux: the local camera capture is
// Linux-only (V4L2) and RTSP sources need no local control refresh.
func normalizeCameraColor(string) bool { return false }
