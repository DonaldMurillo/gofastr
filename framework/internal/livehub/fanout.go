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

// fanoutTopic carries each outer commit's changes, bumps, value patches
// and checks to the other replicas. A change names an entity, a record
// id and By column values; a Send carries its patch, so brokers see
// channel values.
const fanoutTopic = "gofastr.live"

const (
	beatEvery   = 5 * time.Second // a quiet replica says its last sequence number this often
	silentAfter = 3 * beatEvery   // a replica not heard from this long is gone
	maxOrigins  = 1024            // replicas whose sequence this one tracks

	listenRetryMax = time.Minute     // the longest wait between tries to subscribe again
	lastBeatWait   = 5 * time.Second // how long a stopping replica waits for its last beat to leave
)

// errNotListening is what listen answers while a try runs or the wait
// after a failed one lasts.
var errNotListening = errors.New("live: not hearing the other replicas yet")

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

// envelopeVersion is the version of the envelope this build sends; a
// message of another version counts for gap detection and is otherwise
// ignored.
const envelopeVersion = 2

// envelope is one message on the lane: one outer commit, grouped by
// tenant, or a beat. Seq numbers this replica's messages from 1; a beat
// repeats the last one without adding a message, so a receiver notices a
// lost message even when nothing follows it.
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

// emit numbers env, queues it and returns its number, 0 when no lane is
// set. Numbering and queueing happen under one lock, so the queue holds
// messages in sequence order. done, when set, hears how the publish
// went; otherwise a failure is logged.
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

// fitEnvelope encodes env within MaxEnvelope bytes, in the batch's steps,
// the next only when the last did not fit: every group goes as a reset of
// its tenant with its checks; then each tenant's checks go as one check of
// that whole tenant; then the envelope is one reset of every tenant.
func fitEnvelope(env envelope) ([]byte, error) {
	body, err := json.Marshal(env)
	for _, shrink := range []func([]*group) []*group{resetGroups, wholeTenantChecks, resetEverything} {
		if err != nil || len(body) <= MaxEnvelope {
			break
		}
		env.By = shrink(env.By)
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

// wholeTenantChecks is resetGroups with each tenant's checks as one check
// of every stream of that tenant.
func wholeTenantChecks(groups []*group) []*group {
	out := resetGroups(groups)
	for _, g := range out {
		g.Check = wholeTenantCheck(g.Check)
	}
	return out
}

// resetEverything keeps the checks of groups as a check of every stream.
func resetEverything(groups []*group) []*group {
	all := &group{R: true, A: true}
	if slices.ContainsFunc(groups, func(g *group) bool { return g.Check != nil }) {
		all.Check = &wireCheck{All: true}
	}
	return []*group{all}
}

// publish sends one commit's groups to the other replicas.
func (l *fanoutLane) publish(commit string, groups []*group) {
	l.emit(envelope{Commit: commit, By: groups}, nil)
}

// lastBeat says this replica's last number on its way out and waits, at
// most the lane's wait, for the backend to take it, so a replica that
// missed its last commit sees the gap and resets.
func (l *fanoutLane) lastBeat() {
	if !l.active() {
		return
	}
	res := make(chan error, 1)
	l.emit(envelope{Beat: true}, func(err error) { res <- err })
	_ = l.await(res)
}

// await waits for res, at most the lane's wait.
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

// gap records seq from origin, heard at now. It reports whether a
// message from it went missing: a number skipped, a beat past the last
// message, or a first message that is not origin's first.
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

// addOriginLocked starts tracking origin, first forgetting the oldest
// origins past maxOrigins. An origin forgotten while it still sends comes
// back as a first message that is not its first, so the streams here
// reset for whatever it sent meanwhile.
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

// SetFanout attaches the cross-replica lane: commits here go out on it,
// and once a UI host is attached (Attach) messages from other replicas
// reach this one. It returns the stop that detaches it.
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

// tick sends one beat, tries again a subscription that failed, and
// resets every stream here when another replica went silent: it may have
// dropped a commit it never sent. A panic in any of them is logged and
// the next tick runs.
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

// retryListen subscribes again, with a growing wait between tries, when
// a UI host is attached and the subscription failed.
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

// listen subscribes to the other replicas' messages, once. A failure
// sets when the next try is due, and until then, or while a try is under
// way, it answers errNotListening without trying; the first success
// after a failure resets every stream here, which heard nothing
// meanwhile.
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
	// Say this replica's number at once, so the others track it from its
	// first commit.
	h.fan.emit(envelope{Beat: true}, nil)
	if recovered {
		h.checkEveryStream(liveseam.ThenReset)
	}
	return nil
}

// startTry marks a subscription under way and returns the fanout and
// node to make it with, or a nil fanout when none is due: nil error when
// the lane is down or already subscribed, errNotListening while another
// try runs or the wait after a failed one lasts.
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

// receive applies one message from another replica: a gap rechecks and
// resets every stream here first, then a commit is delivered.
func (h *Hub) receive(origin string, env envelope) {
	missed, first := h.fan.gap(origin, env.Seq, env.Beat, h.now())
	if first {
		// A new replica learns this one's number before its next commit.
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
