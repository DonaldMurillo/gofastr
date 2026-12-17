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

// fanoutTopic carries committed topic sets and the installs of syncs
// served for streams another replica holds. A message names entities,
// ids, By column values, stream ids, user ids and topics, never a row's
// other data.
const fanoutTopic = "gofastr.live"

const (
	beatEvery   = 5 * time.Second // a quiet replica says its last sequence number this often
	silentAfter = 3 * beatEvery   // a replica not heard from this long is gone
	maxOrigins  = 1024            // replicas whose sequence this one tracks

	listenRetryMax = time.Minute     // the longest wait between tries to subscribe again
	installWait    = 5 * time.Second // how long a sync waits for its install to leave
)

// Why a sync for a stream another replica holds answered 503.
var (
	errLaneDown       = errors.New("live: no fanout to carry the install")
	errInstallTimeout = errors.New("live: the install was not published in time")
)

type fanoutLane struct {
	mu       sync.Mutex
	f        fanout.Fanout
	send     func([]byte, func(error))
	nodeID   string
	seq      uint64
	cancel   func() // the subscription, once a UI host is attached
	attached bool
	deaf     bool          // a subscription failed; the next one that succeeds resyncs
	retryAt  time.Time     // when a failed subscription is tried again
	retryGap time.Duration // the wait after the last failed try
	onFail   func(error)
	wait     time.Duration // installWait, shorter in tests

	seen  map[string]uint64    // origin → last sequence number received
	heard map[string]time.Time // origin → when its last message arrived
	order []string             // origins in the order first seen, for the bound
}

// wireMsg is one message on the lane. Seq numbers this replica's messages
// from 1; a beat repeats the last one without adding a message, so a
// receiver notices a lost message even when nothing follows it.
type wireMsg struct {
	Seq     uint64       `json:"n"`
	Beat    bool         `json:"b,omitempty"`
	Changes []wireChange `json:"c,omitempty"`
	Install *wireInstall `json:"i,omitempty"`
	Resync  bool         `json:"r,omitempty"` // every stream resyncs
}

// wireInstall is what a sync served here registered for a stream another
// replica holds: the whole topic set of each subscription it touched, the
// ones it dropped, and, per sender, the last message this replica had
// heard before it read, so the stream's replica can match the changes
// the read may have missed (live/install-replays-what-the-read-may-have-missed).
type wireInstall struct {
	Conn string            `json:"c"`
	User string            `json:"u"`
	Gen  uint64            `json:"g"`
	Subs map[int][]string  `json:"s,omitempty"`
	Drop []int             `json:"d,omitempty"`
	Seen map[string]uint64 `json:"v,omitempty"`
}

type wireChange struct {
	Entity string              `json:"e"`
	ID     string              `json:"i,omitempty"`
	Values map[string][]string `json:"v,omitempty"`
	Wide   bool                `json:"w,omitempty"`
	Origin string              `json:"o,omitempty"`
}

func (l *fanoutLane) active() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.send != nil
}

func (l *fanoutLane) node() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.nodeID
}

// emit numbers msg, queues it and returns its number, 0 when no lane is
// set. Numbering and queueing happen under one lock, so the queue holds
// messages in sequence order. done, when set, hears how the publish
// went; otherwise a failure is logged.
func (l *fanoutLane) emit(msg wireMsg, done func(error)) uint64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.send == nil {
		return 0
	}
	if !msg.Beat {
		l.seq++
	}
	msg.Seq = l.seq
	body, err := json.Marshal(msg)
	if err != nil {
		if done != nil {
			done(err)
		}
		return 0
	}
	if done == nil {
		onFail := l.onFail
		done = func(err error) {
			if err != nil && onFail != nil {
				onFail(err)
			}
		}
	}
	l.send(fanout.Wrap(l.nodeID, body), done)
	return msg.Seq
}

// publishChanges sends changes and returns the message's number, 0 when
// nothing was sent.
func (l *fanoutLane) publishChanges(changes []change) uint64 {
	if len(changes) == 0 {
		return 0
	}
	msg := wireMsg{Changes: make([]wireChange, len(changes))}
	for i, c := range changes {
		msg.Changes[i] = wireChange{c.entity, c.id, c.values, c.wide, c.origin}
	}
	return l.emit(msg, nil)
}

func (l *fanoutLane) publishResync() { l.emit(wireMsg{Resync: true}, nil) }

// publishInstall sends in and waits until the backend took it.
func (l *fanoutLane) publishInstall(in wireInstall) error {
	res := make(chan error, 1)
	if l.emit(wireMsg{Install: &in}, func(err error) { res <- err }) == 0 {
		return errLaneDown
	}
	l.mu.Lock()
	wait := l.wait
	l.mu.Unlock()
	if wait <= 0 {
		wait = installWait
	}
	t := time.NewTimer(wait)
	defer t.Stop()
	select {
	case err := <-res:
		return err
	case <-t.C:
		return errInstallTimeout
	}
}

// heardSoFar is, per sender, this replica included, the last message
// number this replica has heard.
func (l *fanoutLane) heardSoFar() map[string]uint64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make(map[string]uint64, len(l.seen)+1)
	for origin, seq := range l.seen {
		out[origin] = seq
	}
	out[l.nodeID] = l.seq
	return out
}

// gap records seq from origin, heard at now. It reports whether a
// message from it went missing (a number skipped, a beat past the last
// message, or a first message that is not origin's first) and whether
// origin is new.
func (l *fanoutLane) gap(origin string, seq uint64, beat bool, now time.Time) (missed, first bool) {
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
		l.seen[origin] = 0
	}
	l.heard[origin] = now
	if seq > last {
		l.seen[origin] = seq
	} else if known {
		return false, false
	}
	if beat {
		return seq > last, !known
	}
	return seq > last+1, !known
}

func (l *fanoutLane) forgetLocked(origin string) {
	delete(l.seen, origin)
	delete(l.heard, origin)
	if i := slices.Index(l.order, origin); i >= 0 {
		l.order = slices.Delete(l.order, i, i+1)
	}
}

// silent forgets the origins not heard from since before cutoff and
// returns them.
func (l *fanoutLane) silent(cutoff time.Time) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var gone []string
	for origin, at := range l.heard {
		if at.Before(cutoff) {
			l.forgetLocked(origin)
			gone = append(gone, origin)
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
	send, stopQueue := fanout.PublishQueueAcked(f, fanoutTopic, 0)
	h.fan.mu.Lock()
	h.fan.f, h.fan.send, h.fan.nodeID = f, send, node
	h.fan.onFail = func(err error) {
		h.env.Logger.Warn("live: a message to the other replicas was lost; they resync on the next one", "err", err)
	}
	listen := h.fan.attached
	h.fan.mu.Unlock()
	// The ring holds this replica's own changes from its first message, so
	// an install naming any of its numbers can be replayed.
	h.ring.heard(node, 0)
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

// beat runs tick every beatEvery until done closes.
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

// tick sends one beat, drops old changes from the ring, tries again a
// subscription that failed, and resyncs every stream here when another
// replica went silent: it may have dropped a change it never sent. A
// panic in any of them is logged and the next tick runs.
func (h *Hub) tick() {
	defer func() {
		if r := recover(); r != nil {
			h.env.Logger.Error("live: replica beat panicked", "panic", textsafe.Recovered(r))
		}
	}()
	now := h.now()
	h.fan.emit(wireMsg{Beat: true}, nil)
	h.ring.expire(now)
	h.retryListen(now)
	if gone := h.fan.silent(now.Add(-silentAfter)); len(gone) > 0 {
		for _, origin := range gone {
			h.ring.forget(origin)
		}
		h.env.Logger.Warn("live: a replica went silent; every stream here resyncs")
		h.resyncLocal()
	}
}

// retryListen subscribes again, with a growing wait between tries, when
// a UI host is attached and the subscription failed.
func (h *Hub) retryListen(now time.Time) {
	h.fan.mu.Lock()
	due := h.fan.attached && h.fan.f != nil && h.fan.cancel == nil && !now.Before(h.fan.retryAt)
	h.fan.mu.Unlock()
	if !due {
		return
	}
	if err := h.listen(); err != nil {
		h.env.Logger.Warn("live: subscribing to other replicas' changes failed again", "err", err)
	}
}

// listen subscribes to the other replicas' messages, once. A failure
// sets when the next try is due; the first success after one resyncs
// every stream here, which heard nothing meanwhile.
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
	h.fan.mu.Lock()
	if err != nil {
		h.fan.deaf = true
		h.fan.retryGap = min(max(2*h.fan.retryGap, beatEvery), listenRetryMax)
		h.fan.retryAt = h.now().Add(h.fan.retryGap)
		h.fan.mu.Unlock()
		return err
	}
	if h.fan.f != f || h.fan.cancel != nil {
		h.fan.mu.Unlock()
		cancel()
		return nil
	}
	h.fan.cancel = cancel
	recovered := h.fan.deaf
	h.fan.deaf, h.fan.retryGap = false, 0
	h.fan.mu.Unlock()
	// Say this replica's number at once, so the others know it before its
	// first install names them.
	h.fan.emit(wireMsg{Beat: true}, nil)
	if recovered {
		h.resyncLocal()
	}
	return nil
}

// receive applies one message from another replica.
func (h *Hub) receive(origin string, msg wireMsg) {
	missed, first := h.fan.gap(origin, msg.Seq, msg.Beat, h.now())
	// Every message before this one went unheard; a beat repeats the
	// number of the last message, which went unheard too.
	unheard := msg.Seq
	if !msg.Beat && unheard > 0 {
		unheard--
	}
	if first {
		h.ring.heard(origin, unheard)
		// A new replica learns this one's number before it reads.
		h.fan.emit(wireMsg{Beat: true}, nil)
	}
	if missed {
		h.ring.lost(origin, unheard)
		h.resyncLocal()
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
	h.publishFrom(origin, msg.Seq, changes)
	if msg.Install != nil {
		h.applyInstall(*msg.Install)
	}
}
