package guard

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"

	"github.com/LinuxSuRen/face-recognition-server/internal/desktop"
)

// SourceOption is one entry of the source dropdown in the admin UI.
type SourceOption struct {
	// Value is what gets persisted as the guard source spec.
	Value string `json:"value"`
	// Label is the human-readable name shown in the select.
	Label string `json:"label"`
	// Kind is camera, agent, image or custom; the UI uses it for hints.
	Kind string `json:"kind"`
}

// AvailableSources lists the sources an admin can pick: the V4L2 capture nodes
// discovered on this host plus the currently configured one, so a still-picture
// self-test path (or a device on another host) never disappears from the
// dropdown when discovery finds nothing.
func AvailableSources(current string) []SourceOption {
	current = strings.TrimSpace(current)
	options := CameraDevices()
	if current == "" || containsSource(options, current) {
		return options
	}
	option := SourceOption{Value: current, Kind: "custom", Label: "当前配置：" + current}
	if SourceKindOf(current) == SourceKindAgent {
		option.Kind = "agent"
	}
	if strings.HasPrefix(current, sourceImagePrefix) {
		option.Kind = "image"
		option.Label = "静态图片自测：" + strings.TrimPrefix(current, sourceImagePrefix)
	}
	return append(options, option)
}

func (m *Manager) Sources(ctx context.Context, current string) []SourceOption {
	options, _ := m.DiscoverSources(ctx, current)
	return options
}

func (m *Manager) DiscoverSources(ctx context.Context, current string) ([]SourceOption, []desktop.Diagnostic) {
	options := AvailableSources(current)
	sources, diagnostics := m.agents.Discover(ctx)
	for _, spec := range sources {
		if !containsSource(options, spec) {
			options = append(options, SourceOption{Value: spec, Label: spec, Kind: "agent"})
		}
	}
	return options, diagnostics
}

func containsSource(options []SourceOption, value string) bool {
	for _, option := range options {
		if option.Value == value {
			return true
		}
	}
	return false
}

// discoverCameras finds the local V4L2 nodes. Only Linux exposes them, so
// other platforms return an empty list and the UI falls back to the still
// picture / custom source.
func discoverCameras() []SourceOption {
	if runtime.GOOS != "linux" {
		return nil
	}
	matches, err := filepath.Glob("/dev/video*")
	if err != nil {
		return nil
	}
	sort.Slice(matches, func(i, j int) bool {
		return videoNodeNumber(matches[i]) < videoNodeNumber(matches[j])
	})
	options := make([]SourceOption, 0, len(matches))
	for _, device := range matches {
		options = append(options, SourceOption{
			Value: device,
			Label: cameraLabel(device),
			Kind:  "camera",
		})
	}
	return options
}

// cameraLabel prefers the kernel name (/sys/class/video4linux/videoX/name) so
// the dropdown shows the real device instead of a bare node number.
func cameraLabel(device string) string {
	base := filepath.Base(device)
	name, err := os.ReadFile(filepath.Join("/sys/class/video4linux", base, "name"))
	if err != nil {
		return "摄像头 " + device
	}
	trimmed := strings.TrimSpace(string(name))
	if trimmed == "" {
		return "摄像头 " + device
	}
	return trimmed + "（" + device + "）"
}

// videoNodeNumber orders /dev/video10 after /dev/video2.
func videoNodeNumber(device string) int {
	digits := strings.TrimPrefix(filepath.Base(device), "video")
	number, err := strconv.Atoi(digits)
	if err != nil {
		return 1 << 30
	}
	return number
}
