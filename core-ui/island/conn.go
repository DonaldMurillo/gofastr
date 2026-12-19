package island

import (
	"time"

	"github.com/DonaldMurillo/gofastr/internal/liveseam"
)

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

func (l liveIslands) SetLiveHooks(h *liveseam.Hooks) { l.m.liveHooks.Store(h) }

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
