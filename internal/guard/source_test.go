package guard

import (
	"context"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/LinuxSuRen/face-recognition-server/internal/engine"
)

// testFrame builds a tiny valid JPEG frame for the fake sources.
func testFrame(t *testing.T) []byte {
	t.Helper()
	img := engine.NewImage(32, 24)
	for y := 0; y < img.Height; y++ {
		for x := 0; x < img.Width; x++ {
			img.Set(x, y, uint8(x*8), uint8(y*8), 128)
		}
	}
	frame, err := engine.EncodeJPEG(img, 80)
	if err != nil {
		t.Fatalf("encoding test frame: %v", err)
	}
	return frame
}

func TestSourceFactoryRejectsBadSpecs(t *testing.T) {
	for _, spec := range []string{"", "video0", "image:", "image:/no/such/photo.jpg"} {
		if _, err := DefaultSourceFactory(spec); err == nil {
			t.Fatalf("spec %q must be rejected", spec)
		}
	}
}

func TestImageSourceReplaysTheStillPicture(t *testing.T) {
	path := filepath.Join(t.TempDir(), "photo.png")
	file, err := os.Create(path)
	if err != nil {
		t.Fatalf("creating photo: %v", err)
	}
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	img.Set(1, 1, color.RGBA{R: 200, G: 10, B: 10, A: 255})
	if err := png.Encode(file, img); err != nil {
		t.Fatalf("encoding photo: %v", err)
	}
	file.Close()

	factory, err := DefaultSourceFactory("image:" + path)
	if err != nil {
		t.Fatalf("factory: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	source, err := factory(ctx)
	if err != nil {
		t.Fatalf("source: %v", err)
	}
	select {
	case frame := <-source.Frames():
		if _, err := engine.DecodeImage(frame); err != nil {
			t.Fatalf("replayed frame must be a decodable JPEG: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("image source never produced a frame")
	}
	if tail := source.StderrTail(); tail != "" {
		t.Fatalf("image source must not report stderr, got %q", tail)
	}
}

func TestDeviceSourceNeedsFFmpegAndAV4L2Path(t *testing.T) {
	if runtime.GOOS != "linux" {
		// device sources are V4L2-only; other platforms reject the spec before
		// the ffmpeg check ever runs, so this assertion is Linux-specific
		t.Skip("device capture is Linux-only")
	}
	if _, err := DefaultSourceFactory("v4l2:/dev/video0"); err != nil {
		// ffmpeg is absent on this host, which must surface as a friendly error
		if !strings.Contains(err.Error(), "ffmpeg") {
			t.Fatalf("missing ffmpeg must be named in the error, got %v", err)
		}
	}
	if _, err := DefaultSourceFactory("/dev/video0"); err != nil && !strings.Contains(err.Error(), "ffmpeg") {
		t.Fatalf("unexpected device error: %v", err)
	}
}
