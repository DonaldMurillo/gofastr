package peerish

import (
	"net/http"
	"time"
)

type Lifecycle interface{ Start() }

type Firer interface{ Fire(n int) }

type impl struct{}

func (impl) Fire(n int) {}

func newFirer() Firer { return impl{} }

type hub struct {
	held    any
	now     func() time.Time
	onEvent func()
	events  chan int
}

func (h *hub) pump(in <-chan int) {
	for n := range in {
		if l, ok := h.held.(Lifecycle); ok {
			l.Start() // quiet: a capability probe of a value already held
		}
		newFirer().Fire(n) // quiet: a package-built implementation
		_ = h.now()        // quiet: a clock seam
	}
}

// A handler-shaped hold loop runs under net/http's recover.
func (h *hub) serveSSE(w http.ResponseWriter, r *http.Request) {
	for {
		select {
		case <-h.events:
			h.onEvent()
		case <-r.Context().Done():
			return
		}
	}
}

func (h *hub) later() {
	time.AfterFunc(time.Second, func() {
		h.onEvent() // want `recovercallback: h\.onEvent is invoked with no recover in scope`
	})
}
