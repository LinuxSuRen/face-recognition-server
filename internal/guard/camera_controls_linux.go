//go:build linux

package guard

import (
	"syscall"
	"unsafe"
)

// V4L2 ioctl numbers and control ids used to refresh a UVC camera's color
// pipeline before streaming starts. See linux/videodev2.h.
const (
	vidiocQueryctrl = 0xC0445624 // VIDIOC_QUERYCTRL
	vidiocGctrl     = 0xC008561B // VIDIOC_G_CTRL
	vidiocSctrl     = 0xC008561C // VIDIOC_S_CTRL

	v4l2CIDSaturation              = 0x00980902
	v4l2CIDHue                     = 0x00980903
	v4l2CIDAutoWhiteBalance        = 0x0098090c
	v4l2CIDWhiteBalanceTemperature = 0x0098091a
)

type v4l2Queryctrl struct {
	ID           uint32
	Type         uint32
	Name         [32]byte
	Minimum      int32
	Maximum      int32
	Step         int32
	DefaultValue int32
	Flags        uint32
	Reserved     [2]uint32
}

type v4l2Control struct {
	ID    uint32
	Value int32
}

// normalizeCameraColor refreshes the color controls of a V4L2 camera before
// the guard starts streaming. Some UVC cameras (e.g. the HIK 720P) freeze
// their white balance / chroma state and then deliver all-green frames for
// every pixel format; rewriting the color controls and re-enabling automatic
// white balance brings them back. Errors are deliberately ignored: a camera
// without these controls must still stream.
func normalizeCameraColor(device string) bool {
	fd, err := syscall.Open(device, syscall.O_RDWR|syscall.O_NONBLOCK, 0)
	if err != nil {
		return false
	}
	defer syscall.Close(fd)

	refreshed := false
	// cycle saturation and hue and settle them on neutral 128: the SET_CUR
	// requests make the camera firmware re-run its color pipeline
	for _, id := range []uint32{v4l2CIDSaturation, v4l2CIDHue} {
		first := setControl(uintptr(fd), id, 127)
		second := setControl(uintptr(fd), id, 128)
		if first || second {
			refreshed = true
		}
	}
	if setControl(uintptr(fd), v4l2CIDAutoWhiteBalance, 1) {
		refreshed = true
	}
	if fallback, ok := queryDefault(uintptr(fd), v4l2CIDWhiteBalanceTemperature); ok {
		if setControl(uintptr(fd), v4l2CIDWhiteBalanceTemperature, fallback) {
			refreshed = true
		}
	}
	return refreshed
}

func v4l2Ioctl(fd uintptr, request uintptr, value unsafe.Pointer) error {
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, fd, request, uintptr(value))
	if errno != 0 {
		return errno
	}
	return nil
}

func getControl(fd uintptr, id uint32) (int32, bool) {
	control := v4l2Control{ID: id}
	if err := v4l2Ioctl(fd, vidiocGctrl, unsafe.Pointer(&control)); err != nil {
		return 0, false
	}
	return control.Value, true
}

func setControl(fd uintptr, id uint32, value int32) bool {
	control := v4l2Control{ID: id, Value: value}
	return v4l2Ioctl(fd, vidiocSctrl, unsafe.Pointer(&control)) == nil
}

func queryDefault(fd uintptr, id uint32) (int32, bool) {
	query := v4l2Queryctrl{ID: id}
	if err := v4l2Ioctl(fd, vidiocQueryctrl, unsafe.Pointer(&query)); err != nil {
		return 0, false
	}
	return query.DefaultValue, true
}
