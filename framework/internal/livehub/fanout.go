package livehub

import (
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/DonaldMurillo/gofastr/core/fanout"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/internal/liveseam"
)

const fanoutTopic = "gofastr.live"

const (
	beatEvery   = 5 * time.Second // a quiet replica says its last sequence number this often
	silentAfter = 3 * beatEvery   // a replica not heard from this long is gone
	maxOrigins  = 1024            // replicas whose sequence this one tracks

	listenRetryMax = time.Minute     // the longest wait between tries to subscribe again
	lastBeatWait   = 5 * time.Second // how long a stopping replica waits for its last beat to leave
)

const errNotListening sentinelError = "live: not hearing the other replicas yet"

type fanoutLane struct {
	mu       sync.Mutex
	f        fanout.Fanout
	send     func([]byte, func(error))
	nodeID   string
	seq      uint64
	cancel   func() // the subscription, once a UI host is attached
	attached bool
	deaf     bool          // a subscription failed; the next one that succeeds resets every stream here
	trying   bool          // a subscription is being made
	retryAt  time.Time     // when a failed subscription is tried again
	retryGap time.Duration // the wait after the last failed try
	onFail   func(error)
	wait     time.Duration // lastBeatWait, shorter in tests

	seen  map[string]uint64    // origin → last sequence number received
	heard map[string]time.Time // origin → when its last message arrived
	order []string             // origins in the order first seen, for the bound
}

const envelopeVersion = 2

type envelope struct {
	Ver    int      `json:"ver"`
	Seq    uint64   `json:"n"`
	Beat   bool     `json:"beat,omitempty"`
	Commit string   `json:"x,omitempty"`
	By     []*group `json:"by,omitempty"`
}

func (l *fanoutLane) active() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.send != nil
}

// emit numbers and queues env under one lock, so the queue holds sequence order.
func (l *fanoutLane) emit(env envelope, done func(error)) uint64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.send == nil {
		return 0
	}
	if !env.Beat {
		l.seq++
	}
	env.Ver, env.Seq = envelopeVersion, l.seq
	body, err := fitEnvelope(env)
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
	return env.Seq
}

func fitEnvelope(env envelope) ([]byte, error) {
	body, err := json.Marshal(env)
	over := func() bool { return err == nil && len(body) > MaxEnvelope }
	if over() {
		env.By = resetGroups(env.By)
		body, err = json.Marshal(env)
	}
	if over() {
		widenLargestFirst(env.By, len(body)-MaxEnvelope)
		body, err = json.Marshal(env)
	}
	if over() {
		env.By = resetEverything(env.By)
		body, err = json.Marshal(env)
	}
	return body, err
}

func resetGroups(groups []*group) []*group {
	out := make([]*group, len(groups))
	for i, g := range groups {
		out[i] = resetOf(g)
	}
	return out
}

func resetEverything(groups []*group) []*group {
	all := &group{R: true, A: true}
	if slices.ContainsFunc(groups, func(g *group) bool { return g.Check != nil }) {
		all.Check = &wireCheck{All: true}
	}
	return []*group{all}
}

func (l *fanoutLane) publish(commit string, groups []*group) {
	l.emit(envelope{Commit: commit, By: groups}, nil)
}

func (l *fanoutLane) lastBeat() {
	if !l.active() {
		return
	}
	res := make(chan error, 1)
	l.emit(envelope{Beat: true}, func(err error) { res <- err })
	_ = l.await(res)
}

func (l *fanoutLane) await(res <-chan error) error {
	l.mu.Lock()
	wait := l.wait
	l.mu.Unlock()
	if wait <= 0 {
		wait = lastBeatWait
	}
	t := time.NewTimer(wait)
	defer t.Stop()
	select {
	case err := <-res:
		return err
	case <-t.C:
		return errors.New("live: the last beat was not published in time")
	}
}

func (l *fanoutLane) gap(origin string, seq uint64, beat bool, now time.Time) (missed, first bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	last, known := l.seen[origin]
	if !known {
		l.addOriginLocked(origin)
	}
	l.heard[origin] = now
	if seq > last {
		l.seen[origin] = seq
	} else if known {
		return false, false
	}
	return seq > last+1 || beat && seq > last, !known
}

// addOriginLocked forgets the oldest origins past maxOrigins; one that sends again resets.
func (l *fanoutLane) addOriginLocked(origin string) {
	if l.seen == nil {
		l.seen, l.heard = map[string]uint64{}, map[string]time.Time{}
	}
	for len(l.order) >= maxOrigins {
		l.forgetLocked(l.order[0])
	}
	l.order = append(l.order, origin)
	l.seen[origin] = 0
}

func (l *fanoutLane) forgetLocked(origin string) {
	delete(l.seen, origin)
	delete(l.heard, origin)
	if i := slices.Index(l.order, origin); i >= 0 {
		l.order = slices.Delete(l.order, i, i+1)
	}
}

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

// SetFanout attaches the cross-replica lane and returns the stop that detaches it.
func (h *Hub) SetFanout(f fanout.Fanout) (stop func(), err error) {
	if f == nil {
		return nil, errors.New("live: SetFanout: nil fanout")
	}
	node := fanout.NewNodeID()
	send, stopQueue := fanout.PublishQueueAcked(f, fanoutTopic, 0)
	h.fan.mu.Lock()
	h.fan.f, h.fan.send, h.fan.nodeID = f, send, node
	h.fan.retryAt, h.fan.retryGap = time.Time{}, 0
	h.fan.onFail = func(err error) {
		h.env.Logger.Warn("live: a message to the other replicas was lost; they reset on the next one", "err", err)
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
			h.fan.lastBeat()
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

func (h *Hub) tick() {
	defer func() {
		if r := recover(); r != nil {
			h.env.Logger.Error("live: replica beat panicked", "panic", textsafe.Recovered(r))
		}
	}()
	now := h.now()
	h.fan.emit(envelope{Beat: true}, nil)
	h.retryListen(now)
	if gone := h.fan.silent(now.Add(-silentAfter)); len(gone) > 0 {
		h.env.Logger.Warn("live: a replica went silent; every stream here rechecks and resets")
		h.checkEveryStream(liveseam.ThenReset)
	}
}

func (h *Hub) retryListen(now time.Time) {
	h.fan.mu.Lock()
	due := h.fan.attached && h.fan.f != nil && h.fan.cancel == nil && !h.fan.trying && !now.Before(h.fan.retryAt)
	h.fan.mu.Unlock()
	if !due {
		return
	}
	if err := h.listen(); err != nil && !errors.Is(err, errNotListening) {
		h.env.Logger.Warn("live: subscribing to other replicas' changes failed again", "err", err)
	}
}

func (h *Hub) listen() error {
	f, node, err := h.fan.startTry(h.now())
	if f == nil {
		return err
	}
	cancel, err := f.Subscribe(fanoutTopic, func(raw []byte) {
		origin, body, ok := fanout.UnwrapForeign(node, raw)
		if !ok {
			return
		}
		var env envelope
		if json.Unmarshal(body, &env) != nil {
			return
		}
		h.receive(origin, env)
	})
	h.fan.mu.Lock()
	h.fan.trying = false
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
	h.fan.emit(envelope{Beat: true}, nil)
	if recovered {
		h.checkEveryStream(liveseam.ThenReset)
	}
	return nil
}

func (l *fanoutLane) startTry(now time.Time) (fanout.Fanout, string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.attached = true
	switch {
	case l.f == nil || l.cancel != nil:
		return nil, "", nil
	case l.trying || now.Before(l.retryAt):
		return nil, "", errNotListening
	}
	l.trying = true
	return l.f, l.nodeID, nil
}

func (h *Hub) receive(origin string, env envelope) {
	missed, first := h.fan.gap(origin, env.Seq, env.Beat, h.now())
	if first {
		h.fan.emit(envelope{Beat: true}, nil)
	}
	if missed {
		h.checkEveryStream(liveseam.ThenReset)
	}
	if env.Beat || env.Ver != envelopeVersion {
		return
	}
	h.deliver(env.Commit, env.By)
}
