//go:build linux

package guard

import (
	"encoding/binary"
	"os"
	"slices"
	"syscall"
	"testing"
	"unsafe"
)

func TestCameraCapABI(t *testing.T) {
	// A shorter Go struct than the request size would let ioctl overrun it.
	for request, size := range map[uintptr]uintptr{
		vidiocQueryCap:           unsafe.Sizeof(cameraCapability{}),
		vidiocEnumFmt:            unsafe.Sizeof(cameraFormatDesc{}),
		vidiocGFmt:               unsafe.Sizeof(cameraFormat{}),
		vidiocGParm:              unsafe.Sizeof(cameraParams{}),
		vidiocEnumFrameSizes:     unsafe.Sizeof(cameraFrameSize{}),
		vidiocEnumFrameIntervals: unsafe.Sizeof(cameraIntervals{}),
	} {
		if encoded := request >> 16 & 0x3fff; encoded != size {
			t.Fatalf("ioctl %#x expects %d bytes, got %d", request, encoded, size)
		}
	}
	if unsafe.Offsetof(cameraFormat{}.Width) != unsafe.Sizeof(uintptr(0)) || unsafe.Offsetof(cameraParams{}.TimePerFrame) != 12 {
		t.Fatal("unexpected format or interval offset")
	}
}

func TestCameraCapFilter(t *testing.T) {
	if !(cameraCapability{Capabilities: capVideoCapture}).capturesVideo() {
		t.Fatal("legacy capture node dropped")
	}
	if (cameraCapability{Capabilities: capVideoCapture | capDeviceCaps, DeviceCaps: 0x00800000}).capturesVideo() {
		t.Fatal("metadata-only node offered")
	}
	for _, invalid := range []string{"", "/dev/video", "/dev/video-1", "/dev/video0/../video1", "/dev/null", "image:test", "v4l2:/dev/video0"} {
		if _, _, err := InspectCamera(invalid); err == nil {
			t.Errorf("accepted invalid source %q", invalid)
		}
	}
}

func TestCameraCapModes(t *testing.T) {
	fourcc := func(s string) uint32 { return binary.LittleEndian.Uint32([]byte(s)) }
	mock := func(_ uintptr, req uintptr, p unsafe.Pointer) error {
		switch req {
		case vidiocEnumFmt:
			f := (*cameraFormatDesc)(p)
			if f.Type != videoCapture {
				t.Fatal("not capture")
			}
			formats := []string{"NV12", "MJPG", "YUYV"}
			if int(f.Index) >= len(formats) {
				return syscall.EINVAL
			}
			f.PixelFormat = fourcc(formats[f.Index])
		case vidiocEnumFrameSizes:
			s := (*cameraFrameSize)(p)
			if s.PixelFormat == fourcc("NV12") {
				t.Fatal("unsupported pixel format queried")
			}
			if s.Index >= 2 {
				return syscall.EINVAL
			}
			s.Type = discrete
			s.Size = [6]uint32{1280, 720} // duplicate from some UVC cameras
		case vidiocEnumFrameIntervals:
			iv := (*cameraIntervals)(p)
			if iv.Width != 1280 || iv.Height != 720 {
				t.Fatal("wrong size")
			}
			if iv.PixelFormat == fourcc("YUYV") {
				return syscall.ENOTTY
			}
			iv.Type = discrete
			intervals := []frameInterval{{1001, 30000}, {0, 25}, {1, 25}, {2, 50}}
			if int(iv.Index) >= len(intervals) {
				return syscall.EINVAL
			}
			iv.Min = intervals[iv.Index]
		default:
			t.Fatalf("unexpected ioctl %#x", req)
		}
		return nil
	}
	want := []CameraMode{
		{Width: 1280, Height: 720, Format: "MJPG", CaptureFPS: 30000.0 / 1001},
		{Width: 1280, Height: 720, Format: "MJPG", CaptureFPS: 25},
		{Width: 1280, Height: 720, Format: "YUYV"},
	}
	if got := enumerateCameraModes(0, mock); !slices.Equal(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestCameraCapRanges(t *testing.T) {
	s := cameraFrameSize{Type: stepwise, Size: [6]uint32{320, 1920, 16, 240, 1080, 8}}
	if !slices.Equal(s.dimensions(), [][2]uint32{{320, 240}, {1920, 1080}}) {
		t.Fatal(s.dimensions())
	}
	iv := cameraIntervals{Type: continuous, Min: frameInterval{1, 60}, Max: frameInterval{1, 10}}
	if !slices.Equal(iv.rates(), []float64{60, 10}) {
		t.Fatal(iv.rates())
	}
}

func TestCameraCapReadOnly(t *testing.T) {
	for _, fps := range []uint32{0, 15} {
		actual, err := currentCameraMode(0, func(_ uintptr, req uintptr, p unsafe.Pointer) error {
			switch req {
			case vidiocGFmt:
				f := (*cameraFormat)(p)
				f.Width = 640
				f.Height = 480
				f.PixelFormat = binary.LittleEndian.Uint32([]byte("YUYV"))
			case vidiocGParm:
				if fps == 0 {
					return syscall.ENOTTY
				}
				(*cameraParams)(p).TimePerFrame = frameInterval{1, fps}
			default:
				t.Fatalf("unexpected ioctl %#x", req)
			}
			return nil
		})
		if err != nil || actual == nil || *actual != (CameraMode{Width: 640, Height: 480, Format: "YUYV", CaptureFPS: float64(fps)}) {
			t.Fatal(actual, err)
		}
	}
}

func TestCameraCapDevice(t *testing.T) {
	path := os.Getenv("FRS_TEST_CAMERA")
	if path == "" {
		t.Skip("set FRS_TEST_CAMERA=/dev/video0 for a read-only V4L2 test")
	}
	devices := CameraDevices()
	if !containsSource(devices, path) {
		t.Fatalf("%s not in %+v", path, devices)
	}
	before, err := ReadCameraMode(path)
	if err != nil {
		t.Fatal(err)
	}
	modes, actual, err := InspectCamera(path)
	if err != nil {
		t.Fatal(err)
	}
	after, err := ReadCameraMode(path)
	if err != nil {
		t.Fatal(err)
	}
	if *before != *actual || *after != *actual || actual.Width <= 0 || actual.Height <= 0 {
		t.Fatalf("before=%+v actual=%+v after=%+v", before, actual, after)
	}
	t.Logf("devices=%+v actual=%+v modes=%+v", devices, *actual, modes)
}
