//go:build linux

package screenlock

import (
	"context"
	"fmt"
	"os"

	"github.com/BurntSushi/xgb"
	"github.com/BurntSushi/xgb/xproto"
	"github.com/BurntSushi/xgb/xtest"
)

// x11Waker wakes a blanked X11 display the way a real user would: it injects
// a harmless key tap through XTest. This matters on GNOME/mutter because
// mutter owns screen blanking: `xset dpms force off/on` has no visible effect
// there, while a synthetic input event resets the compositor's idle timer and
// turns the display back on (the lock screen stays locked).
type x11Waker struct{}

// Describe implements Waker.
func (w *x11Waker) Describe() string { return "X11 输入模拟（XTest）" }

// Wake implements Waker. XTest is the reliable path; the xset calls remain as
// a best-effort fallback for setups that really use plain DPMS.
func (w *x11Waker) Wake(ctx context.Context, revealUnlock bool) error {
	ctx, cancel := context.WithTimeout(ctx, wakeTimeout)
	defer cancel()

	xsetErr := runQuiet(ctx, "xset", "dpms", "force", "on")
	runQuiet(ctx, "xset", "s", "reset")

	err := fakeUserActivity(revealUnlock)
	if err == nil {
		return nil
	}
	if xsetErr == nil {
		// XTest failed but the DPMS path was accepted
		return nil
	}
	return fmt.Errorf("X11 唤醒屏幕失败：%w（DPMS 也失败：%v）", err, xsetErr)
}

// fakeUserActivity wakes the display with one synthetic key tap. When the
// screen is known to be locked it taps Return, which brings the unlock prompt
// forward ("press a key to unlock"); otherwise it taps Shift_L, a harmless
// modifier that cannot activate, submit or type anything in a focused app.
func fakeUserActivity(revealUnlock bool) error {
	conn, err := xgb.NewConn()
	if err != nil {
		return fmt.Errorf("连接 X server：%w", err)
	}
	defer conn.Close()
	if err := xtest.Init(conn); err != nil {
		return err
	}
	setup := xproto.Setup(conn)
	root := setup.DefaultScreen(conn).Root
	keycode := wakeKeycode(revealUnlock)
	const currentTime = 0
	if err := xtest.FakeInputChecked(conn, xproto.KeyPress, keycode,
		currentTime, root, 0, 0, 0).Check(); err != nil {
		return fmt.Errorf("注入按键：%w", err)
	}
	if err := xtest.FakeInputChecked(conn, xproto.KeyRelease, keycode,
		currentTime, root, 0, 0, 0).Check(); err != nil {
		return fmt.Errorf("释放按键：%w", err)
	}
	conn.Sync()
	return nil
}

// wakeKeycode is the synthetic key sent by the X11 waker. Return reveals the
// unlock prompt on a locked GNOME screen; Shift_L only produces user activity.
func wakeKeycode(revealUnlock bool) byte {
	if revealUnlock {
		return 36 // Return
	}
	return 50 // Shift_L
}

// runQuiet runs one helper command, returning its error for diagnostics.
func runQuiet(ctx context.Context, name string, args ...string) error {
	_, err := run(ctx, append([]string{name}, args...))
	return err
}

// detectWaker: X11 with the XTEST extension can synthesize input. Wayland
// sessions (including Xwayland ones) cannot inject compositor input, so the
// admin has to provide EnvWakeCommand.
func detectWaker() (Waker, error) {
	if os.Getenv("XDG_SESSION_TYPE") == "wayland" || os.Getenv("WAYLAND_DISPLAY") != "" {
		return nil, fmt.Errorf("%w：Wayland 会话没有标准的屏幕唤醒接口，可设置 %s 指定唤醒命令",
			ErrWakeUnavailable, EnvWakeCommand)
	}
	if os.Getenv("DISPLAY") == "" {
		return nil, errWakeNoMechanism()
	}
	conn, err := xgb.NewConn()
	if err != nil {
		return nil, fmt.Errorf("%w：无法连接 X server（%v），可设置 %s 指定唤醒命令",
			ErrWakeUnavailable, err, EnvWakeCommand)
	}
	defer conn.Close()
	if err := xtest.Init(conn); err != nil {
		return nil, fmt.Errorf("%w：X server 未提供 XTEST 扩展，可设置 %s 指定唤醒命令",
			ErrWakeUnavailable, EnvWakeCommand)
	}
	return &x11Waker{}, nil
}
