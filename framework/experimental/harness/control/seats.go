package control

import (
	"sync"

	"github.com/DonaldMurillo/gofastr/core/stream"
)

// DefaultStreamSeats is the per-principal cap on long-lived control streams, stream.SeatCap(0).
const DefaultStreamSeats = 16

// Seat is one admitted control stream; Done closes once when it is evicted.
type Seat struct {
	principal string
	Done      chan struct{}
}

func (s *Seat) SeatDone() chan struct{} { return s.Done }

// SeatTable tracks live control-plane stream seats per principal as a FIFO.
type SeatTable struct {
	mu    sync.Mutex
	order map[string][]*Seat
}

var defaultSeatTable = NewSeatTable()

func NewSeatTable() *SeatTable     { return &SeatTable{order: map[string][]*Seat{}} }
func DefaultSeatTable() *SeatTable { return defaultSeatTable }

// AcquireSeat seats a stream for principal under max (0 default, negative unlimited); false means refused.
func (t *SeatTable) AcquireSeat(principal string, max int, overflow stream.SeatOverflowPolicy) (*Seat, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return stream.AdmitSeat(t.order, principal, max, overflow, func(p string) *Seat { return &Seat{p, make(chan struct{})} })
}

// ReleaseSeat removes a seat; releasing an already-evicted seat is a no-op.
func (t *SeatTable) ReleaseSeat(seat *Seat) {
	t.mu.Lock()
	stream.SpliceSeat(t.order, seat.principal, seat)
	t.mu.Unlock()
}
