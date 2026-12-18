//go:build windows

package screenlock

import "fmt"

// detectWaker cannot wake a Windows lock screen: the secure desktop ignores
// synthetic input from user processes, and there is no public wake API. The
// env override stays as the escape hatch for kiosk software that provides one.
func detectWaker() (Waker, error) {
	return nil, fmt.Errorf("%w：Windows 安全桌面不接受注入输入，可设置 %s 指定唤醒命令",
		ErrWakeUnavailable, EnvWakeCommand)
}
