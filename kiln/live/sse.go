package live

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"

	"github.com/DonaldMurillo/gofastr/core/stream"
)

// Event is one SSE notification published when a journal entry is applied.
type Event struct {
	EntryID string `json:"entry_id"`
	Kind    string `json:"kind"`
	Op      string `json:"op,omitempty"`
	Summary string `json:"summary,omitempty"`
}

// Broadcaster fans out Events to subscribers, dropping on full buffers.
type Broadcaster struct {
	mu   sync.Mutex
	subs map[chan Event]struct{}
}

// NewBroadcaster returns an empty Broadcaster.
func NewBroadcaster() *Broadcaster {
	return &Broadcaster{subs: map[chan Event]struct{}{}}
}

// Subscribe returns an event channel and an idempotent unsubscribe func.
func (b *Broadcaster) Subscribe() (<-chan Event, func()) {
	ch := make(chan Event, 16)
	b.mu.Lock()
	b.subs[ch] = struct{}{}
	b.mu.Unlock()
	once := sync.Once{}
	return ch, func() {
		once.Do(func() {
			b.mu.Lock()
			delete(b.subs, ch)
			b.mu.Unlock()
			close(ch)
		})
	}
}

// Send delivers e to all subscribers without blocking.
func (b *Broadcaster) Send(e Event) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for ch := range b.subs {
		select {
		case ch <- e:
		default:
		}
	}
}

var sseSeatsPerPrincipal = stream.SeatCap(0)

type sseSeat struct{ principal string }

type sseSeatRegistry struct {
	mu    sync.Mutex
	order map[string][]*sseSeat
}

func (r *sseSeatRegistry) admit(principal string) (*sseSeat, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.order == nil {
		r.order = map[string][]*sseSeat{}
	}
	return stream.AdmitSeatFunc(r.order, principal, sseSeatsPerPrincipal, stream.SeatOverflowRefuse,
		func(principal string) *sseSeat { return &sseSeat{principal: principal} },
		func(*sseSeat) {})
}

func (r *sseSeatRegistry) release(seat *sseSeat) {
	r.mu.Lock()
	defer r.mu.Unlock()
	stream.SpliceSeat(r.order, seat.principal, seat)
}

func sseSeatPrincipal(r *http.Request) string {
	host := r.RemoteAddr
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	return strings.Trim(host, "[]")
}

// ServeSSE streams live Events as Server-Sent Events behind per-peer seat caps.
func (l *Live) ServeSSE(w http.ResponseWriter, r *http.Request) {
	seat, ok := l.sseSeats.admit(sseSeatPrincipal(r))
	if !ok {
		w.Header().Set("Retry-After", "1")
		http.Error(w, "too many event streams", http.StatusTooManyRequests)
		return
	}
	defer l.sseSeats.release(seat)

	if _, ok := w.(http.Flusher); !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	ch, unsub := l.Subscribe()
	defer unsub()

	l.mu.RLock()
	stamp := l.stamp
	l.mu.RUnlock()
	sse := stream.NewSSEWriter(w)
	if err := sse.WriteEvent("ready", fmt.Sprintf("{\"world\":%q}", stamp)); err != nil {
		return
	}

	for {
		select {
		case <-r.Context().Done():
			return
		case ev, ok := <-ch:
			if !ok {
				return
			}
			data, err := json.Marshal(ev)
			if err != nil {
				continue
			}
			if err := sse.WriteEvent(ev.Kind, string(data)); err != nil {
				return
			}
		}
	}
}
