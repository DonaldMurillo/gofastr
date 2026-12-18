package livehub

import (
	"errors"
	"maps"
	"net/url"
	"sync"
	"time"
)

const (
	admitJoinBurst  = 2048 // joins a client's stream requests name at once: 32 full streams
	admitJoinRate   = 256  // joins a second a client's rate refills
	admitClientsMax = 4096 // clients with a rate of their own; the rest share one more
	admitSweepEvery = time.Second
)

var errAdmitRate = errors.New("live: this client asked for too many channel joins; try again shortly")

// LimitAdmission charges the joins q names to client and refuses one past its rate.
func (h *Hub) LimitAdmission(client string, q url.Values) error {
	addrs, err := decodeJoin(q.Get(JoinParam))
	if err != nil {
		return err
	}
	n := min(len(dedupe(addrs)), MaxJoin)
	if n > 0 && !h.rates.take(h.now(), client, n) {
		return errAdmitRate
	}
	return nil
}

type admitRates struct {
	mu      sync.Mutex
	clients map[string]*joinRate
	over    joinRate // the rate the clients past the table's bound share
	swept   time.Time
}

type joinRate struct {
	tokens float64
	at     time.Time
}

func (j *joinRate) refill(now time.Time) {
	if d := now.Sub(j.at); d > 0 {
		j.tokens = min(admitJoinBurst, j.tokens+d.Seconds()*admitJoinRate)
	}
	j.at = now
}

func (r *admitRates) take(now time.Time, client string, n int) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	j := r.rateOf(now, client)
	j.refill(now)
	if j.tokens < float64(n) {
		return false
	}
	j.tokens -= float64(n)
	return true
}

func (r *admitRates) rateOf(now time.Time, client string) *joinRate {
	if j := r.clients[client]; j != nil {
		return j
	}
	if len(r.clients) >= admitClientsMax && now.Sub(r.swept) >= admitSweepEvery {
		r.swept = now
		maps.DeleteFunc(r.clients, func(_ string, j *joinRate) bool {
			j.refill(now)
			return j.tokens >= admitJoinBurst
		})
	}
	if len(r.clients) >= admitClientsMax {
		return &r.over
	}
	if r.clients == nil {
		r.clients = map[string]*joinRate{}
	}
	j := &joinRate{}
	r.clients[client] = j
	return j
}

func (r *admitRates) size() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.clients)
}
