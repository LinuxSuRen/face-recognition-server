package guard

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/LinuxSuRen/face-recognition-server/internal/engine"
	"github.com/LinuxSuRen/face-recognition-server/internal/jpegstream"
)

// FrameSource produces the JPEG frames of the guarded camera.
type FrameSource interface {
	// Frames streams complete JPEG frames until the stream ends.
	Frames() <-chan []byte
	// StderrTail explains why the source stopped (ffmpeg output tail).
	StderrTail() string
}

// SourceFactory starts one frame producer; a fresh source is created on every
// reconnect attempt.
type SourceFactory func(ctx context.Context) (FrameSource, error)

// Source spec syntax:
//
//	/dev/video0        first V4L2 camera (Linux, pulled with ffmpeg)
//	v4l2:/dev/video2   explicit V4L2 camera
//	image:/path/a.jpg  replay one still picture — the self-test mode when no
//	                   camera is attached
const (
	sourceImagePrefix = "image:"
	sourceV4L2Prefix  = "v4l2:"

	// analysisFPS is the sampling ffmpeg applies to the camera; the guard
	// only analyzes the newest frame, so this only bounds CPU use.
	analysisFPS = 10

	// imageSourceInterval paces the still-picture replay.
	imageSourceInterval = time.Second
)

// DefaultSourceFactory builds the factory for a source spec, validating it
// eagerly so configuration errors surface before the guard starts.
func DefaultSourceFactory(spec string) (SourceFactory, error) {
	spec = strings.TrimSpace(spec)
	switch {
	case spec == "":
		return nil, errors.New("视频源不能为空（示例：/dev/video0 或 image:/path/photo.jpg）")
	case strings.HasPrefix(spec, sourceImagePrefix):
		return newImageSourceFactory(strings.TrimPrefix(spec, sourceImagePrefix))
	case strings.HasPrefix(spec, sourceV4L2Prefix):
		return newDeviceSourceFactory(strings.TrimPrefix(spec, sourceV4L2Prefix))
	default:
		return newDeviceSourceFactory(spec)
	}
}

// newDeviceSourceFactory pulls a V4L2 device through ffmpeg.
func newDeviceSourceFactory(device string) (SourceFactory, error) {
	return deviceSource(device, captureProfile{})
}

func deviceSource(device string, p captureProfile) (SourceFactory, error) {
	if !strings.HasPrefix(device, "/dev/") {
		return nil, fmt.Errorf("摄像头设备路径无效：%s（示例：/dev/video0）", device)
	}
	if runtime.GOOS != "linux" {
		return nil, errors.New("本机摄像头采集目前只支持 Linux（V4L2）；其他系统请改用 image: 自测模式或 RTSP 视频源")
	}
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		return nil, errors.New("未找到 ffmpeg，无法采集摄像头画面；Ubuntu 可执行 sudo apt install ffmpeg")
	}
	return func(ctx context.Context) (FrameSource, error) {
		// refresh the UVC color pipeline: a frozen white balance leaves the
		// camera delivering all-green frames in every pixel format
		_ = normalizeCameraColor(device)
		return startCommandSource(ctx, captureArgs(device, p))
	}, nil
}

// deviceArgs is the ffmpeg command line for a V4L2 camera.
func deviceArgs(device string) []string {
	return captureArgs(device, captureProfile{})
}

func captureArgs(device string, p captureProfile) []string {
	args := []string{
		"-hide_banner", "-loglevel", "warning",
		"-fflags", "nobuffer", "-flags", "low_delay",
		"-f", "v4l2",
	}
	mode := p.Input
	if format := map[string]string{"MJPG": "mjpeg", "YUYV": "yuyv422"}[mode.Format]; format != "" {
		args = append(args, "-input_format", format)
	}
	if mode.Width > 0 {
		args = append(args, "-video_size", fmt.Sprintf("%dx%d", mode.Width, mode.Height))
	}
	if mode.CaptureFPS > 0 {
		args = append(args, "-framerate", fmt.Sprintf("%g", mode.CaptureFPS))
	}
	fps := p.Requested.OutputFPS
	if fps == 0 {
		fps = analysisFPS
	}
	return append(args, "-i", device, "-an", "-vf", fmt.Sprintf("fps=%d", fps), "-f", "mjpeg", "-")
}

// startCommandSource runs ffmpeg and exposes its concatenated JPEG output.
func startCommandSource(ctx context.Context, args []string) (FrameSource, error) {
	command := exec.CommandContext(ctx, "ffmpeg", args...)
	stdout, err := command.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("创建 ffmpeg 管道失败：%w", err)
	}
	stderr := jpegstream.NewTailBuffer(2048)
	command.Stderr = stderr
	if err := command.Start(); err != nil {
		return nil, fmt.Errorf("启动 ffmpeg 失败：%w", err)
	}
	out := make(chan []byte, 4)
	go func() {
		defer close(out)
		defer func() { _ = command.Wait() }()
		for frame := range jpegstream.ReadFrames(ctx, stdout) {
			select {
			case out <- frame:
			case <-ctx.Done():
				return
			}
		}
	}()
	return &pipeSource{frames: out, stderr: stderr}, nil
}

// newImageSourceFactory replays one still picture at a fixed interval. It is
// the honest self-test path: no camera and no ffmpeg needed, the whole
// recognition → verdict → lock chain still runs for real.
func newImageSourceFactory(path string) (SourceFactory, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil, errors.New("自测图片路径不能为空")
	}
	if info, err := os.Stat(path); err != nil || info.IsDir() {
		return nil, fmt.Errorf("自测图片不存在：%s", path)
	}
	return func(ctx context.Context) (FrameSource, error) {
		content, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("读取自测图片失败：%w", err)
		}
		img, err := engine.DecodeImage(content)
		if err != nil {
			return nil, fmt.Errorf("自测图片无法解析：%w", err)
		}
		frame, err := engine.EncodeJPEG(img, 85)
		if err != nil {
			return nil, fmt.Errorf("编码自测图片失败：%w", err)
		}
		out := make(chan []byte, 1)
		go func() {
			defer close(out)
			ticker := time.NewTicker(imageSourceInterval)
			defer ticker.Stop()
			for {
				select {
				case out <- frame:
				case <-ctx.Done():
					return
				}
				select {
				case <-ticker.C:
				case <-ctx.Done():
					return
				}
			}
		}()
		return &pipeSource{frames: out}, nil
	}, nil
}

// pipeSource is a frame channel plus an optional diagnostics tail.
type pipeSource struct {
	frames <-chan []byte
	stderr *jpegstream.TailBuffer
}

// Frames implements FrameSource.
func (s *pipeSource) Frames() <-chan []byte { return s.frames }

// StderrTail implements FrameSource.
func (s *pipeSource) StderrTail() string {
	if s.stderr == nil {
		return ""
	}
	return s.stderr.String()
}

// firstLine keeps subprocess output from flooding a user-facing message.
func firstLine(text string) string {
	if index := strings.IndexAny(text, "\r\n"); index >= 0 {
		return text[:index]
	}
	return text
}
