// Package screenlock runs the operating system's own lock so the face guard
// can protect the desktop when an unknown person appears in front of the
// camera.
//
// The mechanism is detected per platform (GNOME's screensaver D-Bus
// interface, systemd-logind or xdg-screensaver on Linux, CGSession on macOS,
// LockWorkStation on Windows). FACE_RECOGNITION_LOCK_COMMAND overrides the
// detection with a shell command, which also lets tests and CI replace the
// real lock with a harmless stand-in.
package screenlock

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

// EnvLockCommand overrides the detected lock mechanism with a shell command.
const EnvLockCommand = "FACE_RECOGNITION_LOCK_COMMAND"

// ErrUnavailable marks an environment with no known lock mechanism.
var ErrUnavailable = errors.New("没有可用的锁屏命令")

// errNoMechanism explains what the admin can do when detection fails.
func errNoMechanism() error {
	return fmt.Errorf("%w：未找到 loginctl / GNOME 屏保 / xdg-screensaver，可设置 %s 指定锁屏命令",
		ErrUnavailable, EnvLockCommand)
}

// lockTimeout bounds one lock attempt; lockers that block until unlock
// (swaylock & friends) must be wrapped, so the env override is the escape
// hatch for those setups.
const lockTimeout = 15 * time.Second

// probeTimeout bounds the "is the screen already locked" probe.
const probeTimeout = 3 * time.Second

// Locker locks the local screen.
type Locker interface {
	// Describe names the mechanism for the UI (e.g. "gnome-screensaver").
	Describe() string
	// Lock locks the screen; it returns once the request was accepted.
	Lock(ctx context.Context) error
	// Locked reports whether the screen is already locked. known is false
	// when the platform offers no cheap probe (a lock is still attempted).
	Locked(ctx context.Context) (locked bool, known bool)
}

// Detect returns the platform lock mechanism, honoring EnvLockCommand.
func Detect() (Locker, error) {
	if raw := strings.TrimSpace(os.Getenv(EnvLockCommand)); raw != "" {
		return &commandLocker{name: "自定义命令", lock: shellCommand(raw)}, nil
	}
	return detect()
}

// commandLocker runs one argv to lock the screen and optionally probes the
// lock state.
type commandLocker struct {
	name  string
	lock  []string
	probe []string
}

// Describe implements Locker.
func (l *commandLocker) Describe() string { return l.name }

// Lock implements Locker.
func (l *commandLocker) Lock(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, lockTimeout)
	defer cancel()
	output, err := run(ctx, l.lock)
	if err == nil {
		return nil
	}
	if detail := strings.TrimSpace(output); detail != "" {
		return fmt.Errorf("%s 锁屏失败：%w（%s）", l.name, err, firstLine(detail))
	}
	return fmt.Errorf("%s 锁屏失败：%w", l.name, err)
}

// Locked implements Locker.
func (l *commandLocker) Locked(ctx context.Context) (bool, bool) {
	if len(l.probe) == 0 {
		return false, false
	}
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	output, err := run(ctx, l.probe)
	if err != nil {
		return false, false
	}
	text := strings.ToLower(strings.TrimSpace(output))
	switch {
	case strings.Contains(text, "true"):
		return true, true
	case strings.Contains(text, "false"):
		return false, true
	default:
		return false, false
	}
}

// run executes argv and returns its combined output.
func run(ctx context.Context, argv []string) (string, error) {
	if len(argv) == 0 {
		return "", errors.New("empty lock command")
	}
	command := exec.CommandContext(ctx, argv[0], argv[1:]...)
	output, err := command.CombinedOutput()
	return string(output), err
}

// hasCommand reports whether name resolves on PATH.
func hasCommand(name string) bool {
	_, err := exec.LookPath(name)
	return err == nil
}

// firstLine keeps subprocess output from flooding a user-facing message.
func firstLine(text string) string {
	if index := strings.IndexAny(text, "\r\n"); index >= 0 {
		return text[:index]
	}
	return text
}
