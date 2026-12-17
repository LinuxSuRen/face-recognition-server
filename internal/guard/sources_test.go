package guard

import (
	"runtime"
	"strings"
	"testing"
)

func TestAvailableSourcesKeepsTheConfiguredSource(t *testing.T) {
	current := "image:/tmp/me.jpg"
	options := AvailableSources(current)
	if len(options) == 0 {
		t.Fatalf("the configured source must always be selectable")
	}
	last := options[len(options)-1]
	if last.Value != current {
		t.Fatalf("last option = %+v, want the configured source", last)
	}
	if last.Kind != "image" || !strings.Contains(last.Label, "/tmp/me.jpg") {
		t.Fatalf("unexpected option for an image source: %+v", last)
	}
}

func TestAvailableSourcesDoesNotDuplicateDiscoveredCameras(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("camera discovery is Linux-only")
	}
	devices := discoverCameras()
	if len(devices) == 0 {
		t.Skip("no V4L2 device on this host")
	}
	options := AvailableSources(devices[0].Value)
	count := 0
	for _, option := range options {
		if option.Value == devices[0].Value {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("the configured camera must appear exactly once, got %d", count)
	}
}

func TestVideoNodeOrdering(t *testing.T) {
	if videoNodeNumber("/dev/video2") >= videoNodeNumber("/dev/video10") {
		t.Fatalf("video10 must sort after video2")
	}
	if videoNodeNumber("/dev/videoX") != 1<<30 {
		t.Fatalf("unparsable nodes must sort last")
	}
}
