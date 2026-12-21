package guard

// RefreshCameraColor normalizes the UVC color controls of a configured
// camera source. Non-camera sources (still pictures, RTSP, commands) and
// platforms without a local V4L2 camera are ignored. It returns true when a
// camera device was opened and its controls were refreshed.
//
// The guard also calls this every time it starts a capture session; running it
// once at service start repairs a camera whose white balance is stuck before
// any stream (and before a user opens the guard page) without waiting for the
// guard to be enabled.
func RefreshCameraColor(spec string) bool {
	if SourceKindOf(spec) != SourceKindCamera {
		return false
	}
	device := devicePath(spec)
	if device == "" {
		return false
	}
	return normalizeCameraColor(device)
}
