package livehub

import (
	"sync"
	"time"
)

// Bounds on the recent changes a replica keeps for installs to replay
// (live/install-replays-what-the-read-may-have-missed).
const (
	RingChanges = 4096             // changes held across every sender
	RingAge     = 30 * time.Second // a message older than this leaves
)

// ringMsg is one sender's message of committed changes, settled against
// this replica's registry.
type ringMsg struct {
	sender  string
	seq     uint64
	at      time.Time
	changes []change
}

// changeRing holds the changes this replica matched lately, its own and
// every other replica's, by sender and sequence number, so an install
// can match the ones its sync's read may have missed.
type changeRing struct {
	mu   sync.Mutex
	msgs []ringMsg // oldest first
	n    int       // changes held
	// floor is, per sender, the highest sequence number whose changes the
	// ring cannot replay: evicted, lost on the way, or sent before this
	// replica heard the sender.
	floor map[string]uint64
}

// add keeps a sender's message, evicting by count and age.
func (r *changeRing) add(sender string, seq uint64, at time.Time, changes []change) {
	if len(changes) == 0 {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.floor == nil {
		r.floor = map[string]uint64{}
	}
	if _, known := r.floor[sender]; !known {
		r.floor[sender] = seq - 1
	}
	r.msgs = append(r.msgs, ringMsg{sender: sender, seq: seq, at: at, changes: changes})
	r.n += len(changes)
	r.expireLocked(at)
}

// heard records a sender's first message, which is no change: nothing
// before seq can be replayed.
func (r *changeRing) heard(sender string, seq uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.floor == nil {
		r.floor = map[string]uint64{}
	}
	if _, known := r.floor[sender]; !known {
		r.floor[sender] = seq
	}
}

// lost records that sender's messages up to seq went missing.
func (r *changeRing) lost(sender string, seq uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.floor == nil {
		r.floor = map[string]uint64{}
	}
	r.floor[sender] = max(r.floor[sender], seq)
}

// forget drops a sender gone silent.
func (r *changeRing) forget(sender string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.floor, sender)
	kept := r.msgs[:0]
	for _, m := range r.msgs {
		if m.sender == sender {
			r.n -= len(m.changes)
			continue
		}
		kept = append(kept, m)
	}
	clear(r.msgs[len(kept):])
	r.msgs = kept
}

// expire drops messages older than RingAge.
func (r *changeRing) expire(now time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.expireLocked(now)
}

func (r *changeRing) expireLocked(now time.Time) {
	cutoff := now.Add(-RingAge)
	drop := 0
	for drop < len(r.msgs) && (r.n > RingChanges || r.msgs[drop].at.Before(cutoff)) {
		m := r.msgs[drop]
		r.n -= len(m.changes)
		r.floor[m.sender] = max(r.floor[m.sender], m.seq)
		drop++
	}
	if drop > 0 {
		clear(r.msgs[:drop])
		r.msgs = r.msgs[drop:]
	}
}

// since calls fn with every held change each sender sent after the
// number seen names for it, a sender seen leaves out counting from 0.
// It reports false, calling nothing, when the ring no longer holds all of
// them for some sender.
func (r *changeRing) since(seen map[string]uint64, fn func(change)) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for sender, floor := range r.floor {
		if floor > seen[sender] {
			return false
		}
	}
	for _, m := range r.msgs {
		if m.seq > seen[m.sender] {
			for _, c := range m.changes {
				fn(c)
			}
		}
	}
	return true
}
