//go:build linux

package guard

import (
	"encoding/binary"
	"errors"
	"strings"
	"syscall"
	"unsafe"
)

// Read-only requests from linux/videodev2.h. None of these starts a stream,
// changes the device format, or touches the UVC color controls.
const (
	vidiocQueryCap           = 0x80685600
	vidiocEnumFmt            = 0xc0405602
	vidiocGFmt               = 0xc0005604 | unsafe.Sizeof(cameraFormat{})<<16
	vidiocGParm              = 0xc0cc5615
	vidiocEnumFrameSizes     = 0xc02c564a
	vidiocEnumFrameIntervals = 0xc034564b

	videoCapture    = 1 // V4L2_BUF_TYPE_VIDEO_CAPTURE (single-plane, as used by ffmpeg)
	capVideoCapture = 1
	capDeviceCaps   = 0x80000000
	discrete        = 1
	continuous      = 2
	stepwise        = 3
)

type cameraCapability struct {
	_                        [84]byte
	Capabilities, DeviceCaps uint32
	_                        [3]uint32
}

type cameraFormat struct {
	Type                       uint32
	_                          [0]uintptr // v4l2_format's 200-byte union includes pointers
	Width, Height, PixelFormat uint32
	_                          [188]byte
}

type cameraParams struct {
	Type         uint32
	_            [2]uint32
	TimePerFrame frameInterval
	_            [184]byte
}

type cameraFormatDesc struct {
	Index, Type uint32
	_           [36]byte
	PixelFormat uint32
	_           [4]uint32
}

type cameraFrameSize struct {
	Index, PixelFormat, Type uint32
	Size                     [6]uint32 // discrete width/height or min/max/step for each axis
	_                        [2]uint32
}

type frameInterval struct{ Numerator, Denominator uint32 }

type cameraIntervals struct {
	Index, PixelFormat, Width, Height, Type uint32
	Min, Max, Step                          frameInterval // discrete time per frame occupies Min
	_                                       [2]uint32
}

func (f frameInterval) fps() float64 {
	if f.Numerator == 0 {
		return 0
	}
	return float64(f.Denominator) / float64(f.Numerator)
}

func cameraFourCC(pixel uint32) string {
	var code [4]byte
	binary.LittleEndian.PutUint32(code[:], pixel)
	return string(code[:])
}

func (c cameraCapability) capturesVideo() bool {
	caps := c.Capabilities
	// The global capability mask can include video capture even on a
	// metadata-only sibling of /dev/video0. Check the specific node.
	if caps&capDeviceCaps != 0 {
		caps = c.DeviceCaps
	}
	return caps&capVideoCapture != 0
}

func openCaptureNode(source string) (int, error) {
	digits, ok := strings.CutPrefix(source, "/dev/video")
	if !ok || digits == "" || strings.Trim(digits, "0123456789") != "" {
		return -1, errors.New("摄像头设备路径无效")
	}
	fd, err := syscall.Open(source, syscall.O_RDONLY|syscall.O_NONBLOCK|syscall.O_CLOEXEC|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return -1, err
	}
	var caps cameraCapability
	err = v4l2Ioctl(uintptr(fd), vidiocQueryCap, unsafe.Pointer(&caps))
	if err == nil && !caps.capturesVideo() {
		err = errors.New("该设备不是视频采集节点")
	}
	if err != nil {
		syscall.Close(fd)
		return -1, err
	}
	return fd, nil
}

// CameraDevices lists only accessible V4L2 video capture nodes.
func CameraDevices() []SourceOption {
	options := []SourceOption{}
	for _, option := range discoverCameras() {
		fd, err := openCaptureNode(option.Value)
		if err != nil {
			continue
		}
		syscall.Close(fd)
		options = append(options, option)
	}
	return options
}

// ReadCameraMode reads the current driver format without enumerating modes.
func ReadCameraMode(source string) (*CameraMode, error) {
	fd, err := openCaptureNode(source)
	if err != nil {
		return nil, err
	}
	defer syscall.Close(fd)
	return currentCameraMode(uintptr(fd), v4l2Ioctl)
}

// InspectCamera returns selectable modes and the current driver format. A
// device may support auto capture without exposing any discrete selections.
func InspectCamera(source string) ([]CameraMode, *CameraMode, error) {
	fd, err := openCaptureNode(source)
	if err != nil {
		return nil, nil, err
	}
	defer syscall.Close(fd)
	actual, err := currentCameraMode(uintptr(fd), v4l2Ioctl)
	return enumerateCameraModes(uintptr(fd), v4l2Ioctl), actual, err
}

type cameraIoctl func(uintptr, uintptr, unsafe.Pointer) error

func currentCameraMode(fd uintptr, ioctl cameraIoctl) (*CameraMode, error) {
	f := cameraFormat{Type: videoCapture}
	if err := ioctl(fd, vidiocGFmt, unsafe.Pointer(&f)); err != nil {
		return nil, err
	}
	mode := &CameraMode{Width: int(f.Width), Height: int(f.Height), Format: cameraFourCC(f.PixelFormat)}
	p := cameraParams{Type: videoCapture}
	if ioctl(fd, vidiocGParm, unsafe.Pointer(&p)) == nil {
		mode.CaptureFPS = p.TimePerFrame.fps()
	}
	return mode, nil
}

func enumerateCameraModes(fd uintptr, ioctl cameraIoctl) []CameraMode {
	modes := []CameraMode{}
	seen := make(map[CameraMode]bool)
	// Drivers terminate each enumeration with EINVAL. Also bound the loops
	// for devices that repeat their last entry beyond the end of the list.
	for i := uint32(0); i < 64; i++ {
		f := cameraFormatDesc{Index: i, Type: videoCapture}
		if ioctl(fd, vidiocEnumFmt, unsafe.Pointer(&f)) != nil {
			break
		}
		format := cameraFourCC(f.PixelFormat)
		if format != "MJPG" && format != "YUYV" {
			continue
		}
		for j := uint32(0); j < 128; j++ {
			s := cameraFrameSize{Index: j, PixelFormat: f.PixelFormat}
			if ioctl(fd, vidiocEnumFrameSizes, unsafe.Pointer(&s)) != nil {
				break
			}
			for _, size := range s.dimensions() {
				mode := CameraMode{Format: format, Width: int(size[0]), Height: int(size[1])}
				if mode.Width <= 0 || mode.Height <= 0 || seen[mode] {
					continue
				}
				seen[mode] = true
				for _, rate := range cameraRates(fd, ioctl, f.PixelFormat, size) {
					mode.CaptureFPS = rate
					modes = append(modes, mode)
				}
			}
			if s.Type != discrete {
				break
			}
		}
	}
	return modes
}

func cameraRates(fd uintptr, ioctl cameraIoctl, pixel uint32, size [2]uint32) []float64 {
	var rates []float64
	seen := make(map[float64]bool)
	for k := uint32(0); k < 128; k++ {
		iv := cameraIntervals{Index: k, PixelFormat: pixel, Width: size[0], Height: size[1]}
		if ioctl(fd, vidiocEnumFrameIntervals, unsafe.Pointer(&iv)) != nil {
			break
		}
		for _, rate := range iv.rates() {
			if rate > 0 && !seen[rate] {
				rates = append(rates, rate)
				seen[rate] = true
			}
		}
		if iv.Type != discrete {
			break
		}
	}
	if len(rates) == 0 {
		return []float64{0} // unknown interval: auto FPS only
	}
	return rates
}

// Ranges can contain millions of combinations. Offer only their advertised
// endpoints rather than guessing common resolutions or frame intervals.
func (s cameraFrameSize) dimensions() [][2]uint32 {
	switch s.Type {
	case discrete:
		return [][2]uint32{{s.Size[0], s.Size[1]}}
	case continuous, stepwise:
		return [][2]uint32{{s.Size[0], s.Size[3]}, {s.Size[1], s.Size[4]}}
	}
	return nil
}

func (iv cameraIntervals) rates() []float64 {
	switch iv.Type {
	case discrete:
		return []float64{iv.Min.fps()}
	case continuous, stepwise:
		return []float64{iv.Min.fps(), iv.Max.fps()}
	}
	return nil
}
