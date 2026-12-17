package livehub

import (
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/DonaldMurillo/gofastr/core/fanout"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
)

// fanoutTopic carries committed topic sets, marks for streams another
// replica holds, and closed streams between replicas. A message names
// entities, ids, By column values, stream ids and user ids, never a row's
// other data.
const fanoutTopic = "gofastr.live"

const (
	beatEvery   = 5 * time.Second // a quiet replica says its last sequence number this often
	silentAfter = 3 * beatEvery   // a replica not heard from this long is gone
	maxOrigins  = 1024            // replicas whose sequence this one tracks

	forwardsPerMsg = 64 // stream marks in one message, so a resync of every shadow stays small
)

type fanoutLane struct {
	mu       sync.Mutex
	f        fanout.Fanout
	send     func([]byte, func(error))
	nodeID   string
	seq      uint64
	cancel   func() // the subscription, once a UI host is attached
	attached bool
	onFail   func(error)

	seen  map[string]uint64    // origin → last sequence number received
	heard map[string]time.Time // origin → when its last message arrived
	order []string             // origins in the order first seen, for the bound
}

// wireMsg is one message on the lane. Seq numbers this replica's messages
// from 1; a beat repeats the last one without adding a message, so a
// receiver notices a lost message even when nothing follows it.
type wireMsg struct {
	Seq     uint64        `json:"n"`
	Beat    bool          `json:"b,omitempty"`
	Changes []wireChange  `json:"c,omitempty"`
	Forward []wireForward `json:"s,omitempty"`
	Closed  []string      `json:"x,omitempty"`
	Claims  []wireClaim   `json:"k,omitempty"`
	Resync  bool          `json:"r,omitempty"` // every stream resyncs
}

// wireClaim is what one sync registered: subscriptions Subs of stream Conn
// now live on the sending replica as of the page's sync Gen, and every
// other copy registered for an older sync goes.
type wireClaim struct {
	Conn string `json:"c"`
	User string `json:"u"`
	Gen  uint64 `json:"g"`
	Subs []int  `json:"s"`
}

type wireChange struct {
	Entity string              `json:"e"`
	ID     string              `json:"i,omitempty"`
	Values map[string][]string `json:"v,omitempty"`
	Wide   bool                `json:"w,omitempty"`
	Origin string              `json:"o,omitempty"`
}

// wireForward is what a replica asks of a stream another replica holds:
// mark Subs stale, or resync.
type wireForward struct {
	Conn   string `json:"c"`
	User   string `json:"u"`
	Subs   []int  `json:"s,omitempty"`
	Resync bool   `json:"r,omitempty"`
}

func (l *fanoutLane) active() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.send != nil
}

// emit numbers msg and queues it. Numbering and queueing happen under one
// lock, so the queue holds messages in sequence order.
func (l *fanoutLane) emit(msg wireMsg) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.send == nil {
		return
	}
	if !msg.Beat {
		l.seq++
	} else if l.seq == 0 {
		return
	}
	msg.Seq = l.seq
	body, err := json.Marshal(msg)
	if err != nil {
		return
	}
	l.send(fanout.Wrap(l.nodeID, body), l.onFail)
}

func (l *fanoutLane) publishChanges(changes []change) {
	if len(changes) == 0 {
		return
	}
	msg := wireMsg{Changes: make([]wireChange, len(changes))}
	for i, c := range changes {
		msg.Changes[i] = wireChange{c.entity, c.id, c.values, c.wide, c.origin}
	}
	l.emit(msg)
}

func (l *fanoutLane) publishForward(fw []wireForward) {
	for len(fw) > 0 {
		n := min(len(fw), forwardsPerMsg)
		l.emit(wireMsg{Forward: fw[:n]})
		fw = fw[n:]
	}
}

func (l *fanoutLane) publishResync() { l.emit(wireMsg{Resync: true}) }

func (l *fanoutLane) publishClosed(id string) { l.emit(wireMsg{Closed: []string{id}}) }

func (l *fanoutLane) publishClaim(k wireClaim) { l.emit(wireMsg{Claims: []wireClaim{k}}) }

// gap records seq from origin, heard at now, and reports whether a
// message from it went missing: a number skipped, a beat past the last
// message, or a first message that is not origin's first.
func (l *fanoutLane) gap(origin string, seq uint64, beat bool, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	last, known := l.seen[origin]
	if !known {
		if l.seen == nil {
			l.seen, l.heard = map[string]uint64{}, map[string]time.Time{}
		}
		for len(l.order) >= maxOrigins {
			l.forgetLocked(l.order[0])
		}
		l.order = append(l.order, origin)
	}
	l.heard[origin] = now
	if seq > last {
		l.seen[origin] = seq
	} else if known {
		return false
	}
	if beat {
		return seq > last
	}
	return seq > last+1
}

func (l *fanoutLane) forgetLocked(origin string) {
	delete(l.seen, origin)
	delete(l.heard, origin)
	if i := slices.Index(l.order, origin); i >= 0 {
		l.order = slices.Delete(l.order, i, i+1)
	}
}

// silent forgets the origins not heard from since before cutoff and
// reports whether there were any.
func (l *fanoutLane) silent(cutoff time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	gone := false
	for origin, at := range l.heard {
		if at.Before(cutoff) {
			l.forgetLocked(origin)
			gone = true
		}
	}
	return gone
}

// SetFanout attaches the cross-replica lane: changes committed here go out
// on it, and once a UI host is attached (Attach) or a sync lands for a
// stream another replica holds, messages from other replicas reach this
// one. It returns the stop that detaches it.
func (h *Hub) SetFanout(f fanout.Fanout) (stop func(), err error) {
	if f == nil {
		return nil, errors.New("live: SetFanout: nil fanout")
	}
	node := fanout.NewNodeID()
	send, stopQueue := fanout.PublishQueueReporting(f, fanoutTopic, 0)
	h.fan.mu.Lock()
	h.fan.f, h.fan.send, h.fan.nodeID = f, send, node
	h.fan.onFail = func(err error) {
		h.env.Logger.Warn("live: a message to the other replicas was lost; they resync on the next one", "err", err)
	}
	listen := h.fan.attached
	h.fan.mu.Unlock()
	if listen {
		if err := h.listen(); err != nil {
			h.fan.mu.Lock()
			h.fan.f, h.fan.send = nil, nil
			h.fan.mu.Unlock()
			stopQueue()
			return nil, err
		}
	}
	done := make(chan struct{})
	go h.beat(done)
	var once sync.Once
	return func() {
		once.Do(func() {
			close(done)
			h.fan.mu.Lock()
			cancel := h.fan.cancel
			h.fan.f, h.fan.send, h.fan.cancel = nil, nil, nil
			h.fan.mu.Unlock()
			if cancel != nil {
				cancel()
			}
			stopQueue()
		})
	}, nil
}

// beat repeats this replica's last sequence number and expires idle
// shadows until done closes.
func (h *Hub) beat(done <-chan struct{}) {
	t := time.NewTicker(beatEvery)
	defer t.Stop()
	for {
		select {
		case <-done:
			return
		case <-t.C:
			h.tick()
		}
	}
}

// tick sends one beat, sweeps expired shadows, and resyncs every stream
// this replica tracks when another replica went silent: it may have held
// the only registration of a region, or dropped a change it never sent.
// A panic in any of them is logged and the next tick runs.
func (h *Hub) tick() {
	defer func() {
		if r := recover(); r != nil {
			h.env.Logger.Error("live: replica beat panicked", "panic", textsafe.Recovered(r))
		}
	}()
	h.fan.emit(wireMsg{Beat: true})
	h.sweepShadows()
	if h.fan.silent(h.now().Add(-silentAfter)) {
		h.env.Logger.Warn("live: a replica went silent; every stream here resyncs")
		h.resyncAll()
	}
}

// listen subscribes to the other replicas' messages, once.
func (h *Hub) listen() error {
	h.fan.mu.Lock()
	f, node := h.fan.f, h.fan.nodeID
	h.fan.attached = true
	if f == nil || h.fan.cancel != nil {
		h.fan.mu.Unlock()
		return nil
	}
	h.fan.mu.Unlock()
	cancel, err := f.Subscribe(fanoutTopic, func(raw []byte) {
		origin, body, ok := fanout.UnwrapForeign(node, raw)
		if !ok {
			return
		}
		var msg wireMsg
		if json.Unmarshal(body, &msg) != nil {
			return
		}
		h.receive(origin, msg)
	})
	if err != nil {
		return err
	}
	h.fan.mu.Lock()
	defer h.fan.mu.Unlock()
	if h.fan.f != f || h.fan.cancel != nil {
		cancel()
		return nil
	}
	h.fan.cancel = cancel
	return nil
}

// receive applies one message from another replica.
func (h *Hub) receive(origin string, msg wireMsg) {
	if h.fan.gap(origin, msg.Seq, msg.Beat, h.now()) {
		h.resyncAll()
	}
	if msg.Beat {
		return
	}
	if msg.Resync {
		h.resyncLocal()
	}
	changes := make([]change, 0, len(msg.Changes))
	for _, w := range msg.Changes {
		if w.Entity == "" {
			continue
		}
		changes = append(changes, change{entity: w.Entity, id: w.ID, values: w.Values, wide: w.Wide, origin: w.Origin})
	}
	h.deliver(changes)
	h.applyForward(msg.Forward)
	h.applyClaims(msg.Claims)
	for _, id := range msg.Closed {
		h.dropShadow(id)
	}
}

// deliver applies changes on this replica only.
func (h *Hub) deliver(changes []change) {
	if len(changes) > 0 {
		h.publish(changes)
	}
}
