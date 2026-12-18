//go:build linux

package screenlock

import (
	"os"
	"sync"
	"time"

	"github.com/BurntSushi/xgb"
	"github.com/BurntSushi/xgb/screensaver"
	"github.com/BurntSushi/xgb/xproto"
)

// x11Idle queries the MIT-SCREEN-SAVER idle counter of the X server, i.e. the
// same input activity the guard uses for its dwell logic.
type x11Idle struct {
	mu   sync.Mutex
	conn *xgb.Conn
	root xproto.Window
}

// detectIdle: X11 only. Wayland (including Xwayland sessions) exposes no
// compositor-wide idle counter to clients, so the caller must not gate on it.
func detectIdle() IdleFunc {
	if os.Getenv("XDG_SESSION_TYPE") == "wayland" || os.Getenv("WAYLAND_DISPLAY") != "" {
		return nil
	}
	if os.Getenv("DISPLAY") == "" {
		return nil
	}
	conn, err := xgb.NewConn()
	if err != nil {
		return nil
	}
	if err := screensaver.Init(conn); err != nil {
		conn.Close()
		return nil
	}
	root := xproto.Setup(conn).DefaultScreen(conn).Root
	probe := &x11Idle{conn: conn, root: root}
	return probe.query
}

func (x *x11Idle) query() (time.Duration, bool) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.conn == nil {
		return 0, false
	}
	reply, err := screensaver.QueryInfo(x.conn, xproto.Drawable(x.root)).Reply()
	if err != nil {
		// the X connection died (session restart): report unknown instead of
		// silently treating the user as idle
		x.conn.Close()
		x.conn = nil
		return 0, false
	}
	return time.Duration(reply.MsSinceUserInput) * time.Millisecond, true
}
