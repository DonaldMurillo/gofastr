package island

import (
	"crypto/rand"
	"encoding/base64"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/liveseam"
)

// liveConn is one open SSE stream as the live data layer addresses it:
// an unguessable id the page learns from the stream's first live frame,
// the signed-in user the stream was opened for, and its mailbox.
type liveConn struct {
	id     string
	userID string
	mb     *mailbox
}

func (c *liveConn) ID() string        { return c.id }
func (c *liveConn) UserID() string    { return c.userID }
func (c *liveConn) Stale(subs ...int) { c.mb.markStale(subs) }
func (c *liveConn) Resync()           { c.mb.markResync() }

func newConnID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return base64.RawURLEncoding.EncodeToString(b[:])
}

type connHooks struct {
	open, close func(liveseam.Conn)
}

// liveIslands is the manager as live data sees it, through liveseam.
type liveIslands struct{ m *Manager }

func init() {
	liveseam.RegisterIslands(func(manager any) (liveseam.Islands, bool) {
		m, ok := manager.(*Manager)
		if !ok || m == nil {
			return nil, false
		}
		return liveIslands{m}, true
	})
}

// SetConnHooks installs the callbacks run when a stream opens and when it
// closes; a nil open clears both.
func (l liveIslands) SetConnHooks(open, close func(liveseam.Conn)) {
	if open == nil {
		l.m.connHooks.Store(nil)
		return
	}
	l.m.connHooks.Store(&connHooks{open: open, close: close})
}

// SetStaleWindow bounds the window live stale frames wait out during a
// burst. Non-positive or inverted bounds keep the defaults (100 ms to
// 400 ms).
func (l liveIslands) SetStaleWindow(minWindow, maxWindow time.Duration) {
	if minWindow <= 0 || maxWindow < minWindow {
		return
	}
	l.m.flushMin.Store(int64(minWindow))
	l.m.flushMax.Store(int64(maxWindow))
}

func (m *Manager) flushWindow() (time.Duration, time.Duration) {
	lo, hi := time.Duration(m.flushMin.Load()), time.Duration(m.flushMax.Load())
	if lo <= 0 {
		return defaultFlushMin, defaultFlushMax
	}
	return lo, hi
}
