package screenlock

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"
)

// EnvWakeCommand overrides the detected wake mechanism with a shell command.
// It follows EnvLockCommand: CI and the E2E suite use a marker command instead
// of touching a real desktop.
const EnvWakeCommand = "FACE_RECOGNITION_WAKE_COMMAND"

// ErrWakeUnavailable marks an environment with no known wake mechanism.
var ErrWakeUnavailable = errors.New("没有可用的唤醒屏幕命令")

// wakeTimeout bounds one wake attempt; a wedged display helper must not stall
// the guard's analysis loop.
const wakeTimeout = 5 * time.Second

// Waker lights the display up again without unlocking the session. A wake
// must never authenticate the user: the lock screen stays in charge.
type Waker interface {
	// Describe names the mechanism for the UI (e.g. "X11 输入模拟（XTest）").
	Describe() string
	// Wake asks the platform to turn the display back on (or report user
	// activity). revealUnlock may be true only when the screen is known to be
	// locked: implementations may then send a key such as Return that brings
	// the unlock prompt forward. When the lock state is unknown callers must
	// pass false so the injected input cannot reach a normal application.
	Wake(ctx context.Context, revealUnlock bool) error
}

// DetectWaker returns the platform wake mechanism, honoring EnvWakeCommand.
func DetectWaker() (Waker, error) {
	if raw := strings.TrimSpace(os.Getenv(EnvWakeCommand)); raw != "" {
		return &commandWaker{name: "自定义命令", wake: shellCommand(raw)}, nil
	}
	return detectWaker()
}

// commandWaker runs one argv to wake the display.
type commandWaker struct {
	name string
	wake []string
}

// Describe implements Waker.
func (w *commandWaker) Describe() string { return w.name }

// Wake implements Waker.
func (w *commandWaker) Wake(ctx context.Context, _ bool) error {
	ctx, cancel := context.WithTimeout(ctx, wakeTimeout)
	defer cancel()
	output, err := run(ctx, w.wake)
	if err == nil {
		return nil
	}
	if detail := strings.TrimSpace(output); detail != "" {
		return fmt.Errorf("%s 唤醒屏幕失败：%w（%s）", w.name, err, firstLine(detail))
	}
	return fmt.Errorf("%s 唤醒屏幕失败：%w", w.name, err)
}

// errWakeNoMechanism explains what the admin can do when detection fails.
func errWakeNoMechanism() error {
	return fmt.Errorf("%w：未找到本平台可用的唤醒机制，可设置 %s 指定唤醒命令",
		ErrWakeUnavailable, EnvWakeCommand)
}
