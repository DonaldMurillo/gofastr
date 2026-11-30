package stream

import (
	"runtime"
	"testing"
)

func TestConnSetUnregisterEndsEachWatcher(t *testing.T) {
	const n = 200
	for name, site := range map[string]func() (register, unregister func(*WebSocketConn), count func() int, stop func()){
		"Hub": func() (func(*WebSocketConn), func(*WebSocketConn), func() int, func()) {
			h := NewHub()
			go h.Run()
			return h.Register, h.Unregister, h.Count, h.Stop
		},
		"StateChannel": func() (func(*WebSocketConn), func(*WebSocketConn), func() int, func()) {
			c := NewStateChannel[string, bannerState, bannerEvent](newBannerSource())
			go c.Run()
			return func(conn *WebSocketConn) { c.Connect("admin", conn) }, c.Unregister, c.Count, c.Stop
		},
	} {
		t.Run(name, func(t *testing.T) {
			register, unregister, count, stop := site()
			defer stop()
			conns := make([]*WebSocketConn, n)
			for i := range conns {
				conns[i] = newChannelConn(4)
			}
			runtime.GC()
			base := runtime.NumGoroutine()
			for _, conn := range conns {
				register(conn)
			}
			if got := count(); got != n {
				t.Fatalf("Count = %d after %d registrations, want %d", got, n, n)
			}
			for _, conn := range conns {
				unregister(conn)
			}
			if got := count(); got != 0 {
				t.Fatalf("Count = %d after unregistering all, want 0", got)
			}
			if grew := goroutineGrowth(base, 20); grew > 20 {
				t.Fatalf("%d live connections registered and unregistered left %d goroutines behind", n, grew)
			}
		})
	}
}
