package island

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/DonaldMurillo/gofastr/core/fanout"
	"github.com/DonaldMurillo/gofastr/internal/clientip"
)

// IslandUpdate represents an update to push to a client.
type IslandUpdate struct {
	IslandID string
	HTML     string
}

type streamEntry struct {
	subs map[uint64]*mailbox // subscriber id → its connection's mailbox
}

type streamCaps struct {
	perSession int // max streams sharing one session id (one per tab/connection)
	perPeer    int // max streams one client holds across all its sessions (see ClientKey)
	global     int // max streams across all sessions on this replica
}

// Default concurrent SSE stream ceilings; override with WithStreamCaps and WithPeerStreamCap.
const (
	DefaultStreamsPerSession = 16
	DefaultStreamsPerPeer    = 256
	DefaultGlobalStreams     = 4096
)

// Default SSE keepalive period and stream lifetime; override with WithSSEHeartbeat and WithSSEStreamBound.
const (
	DefaultSSEHeartbeat   = 15 * time.Second
	DefaultSSEStreamBound = 5 * time.Minute
)

// ErrSessionStreamLimit is returned when a session already holds its per-session cap of concurrent
// SSE streams.
var ErrSessionStreamLimit = errors.New("island: per-session SSE stream limit reached")

// ErrGlobalStreamLimit is returned when the replica already holds its global cap of concurrent SSE
// streams.
var ErrGlobalStreamLimit = errors.New("island: global SSE stream limit reached")

// ErrPeerStreamLimit is returned when one client (see ClientKey) already holds its per-client cap
// of concurrent SSE streams across its sessions.
var ErrPeerStreamLimit = errors.New("island: per-client SSE stream limit reached")

// ManagerOption configures a Manager at construction (NewManager).
type ManagerOption func(*Manager)

// WithStreamCaps overrides the concurrent-SSE-stream ceilings.
func WithStreamCaps(perSession, global int) ManagerOption {
	return func(m *Manager) {
		m.caps.perSession = perSession
		m.caps.global = global
	}
}

// WithPeerStreamCap overrides the per-client stream ceiling (DefaultStreamsPerPeer): how many
// streams one client may hold open across every session it has minted.
func WithPeerStreamCap(n int) ManagerOption {
	return func(m *Manager) {
		m.caps.perPeer = n
	}
}

// WithTrustedProxies names the reverse proxies (IPs or CIDRs) whose X-Forwarded-For an anonymous
// stream's client address is read from.
func WithTrustedProxies(entries ...string) ManagerOption {
	return func(m *Manager) {
		m.proxies = clientip.ParseProxies(entries)
		m.proxiesSet = len(entries) > 0
	}
}

// WithSSEHeartbeat sets the interval between SSE keepalive comment frames (": ping") written on an
// idle stream (default DefaultSSEHeartbeat = 15s).
func WithSSEHeartbeat(d time.Duration) ManagerOption {
	return func(m *Manager) {
		if d > 0 {
			m.sseHeartbeat = d
		}
	}
}

// WithSSEStreamBound sets the maximum lifetime of a single SSE stream (default
// DefaultSSEStreamBound = 5m).
func WithSSEStreamBound(d time.Duration) ManagerOption {
	return func(m *Manager) {
		if d > 0 {
			m.sseStreamBound = d
		}
	}
}

// Manager tracks active islands across all client sessions.
type Manager struct {
	mu      sync.RWMutex
	streams map[string]*streamEntry // sessionID → update stream

	caps       streamCaps
	globalSubs int
	peerSubs   map[string]int
	proxies    clientip.Proxies
	proxiesSet bool
	proxyHint  sync.Once // hintUntrustedProxy logs once per manager

	sseHeartbeat   time.Duration
	sseStreamBound time.Duration

	presenceConns  map[uint64]*presenceConn
	nextPresenceID atomic.Uint64
	nextSubID      uint64 // stream-subscriber id source; guarded by mu

	onPresenceChange atomic.Pointer[func(string)]

	authorizeTopic atomic.Pointer[func(context.Context, string) bool]

	dropped atomic.Int64

	connHooks atomic.Pointer[connHooks]
	flushMin  atomic.Int64
	flushMax  atomic.Int64

	fanout     fanout.Fanout
	nodeID     string
	fanoutSend func([]byte)
	framesSend func([]byte)

	presenceSend      func([]byte)
	remoteRosters     map[string]map[string]remoteRosterEntry
	remoteRosterTouch map[string]time.Time
	presenceHeartbeat time.Duration
	presenceTTL       time.Duration
	presenceDone      chan struct{}
	presenceWG        sync.WaitGroup
}

// DroppedUpdates returns the cumulative number of frames a stream's mailbox dropped: an island
// update past its 64 pending island ids or byte budget, an expired or shed ephemeral frame, and an
// ordered overflow (which the client sees as a resync).
func (m *Manager) DroppedUpdates() int64 { return m.dropped.Load() }

// SetOnPresenceChange installs the roster-change callback.
func (m *Manager) SetOnPresenceChange(fn func(topic string)) {
	if fn == nil {
		m.onPresenceChange.Store(nil)
		return
	}
	m.onPresenceChange.Store(&fn)
}

// SetAuthorizeTopic installs the topic-authorization gate.
func (m *Manager) SetAuthorizeTopic(fn func(ctx context.Context, topic string) bool) {
	if fn == nil {
		m.authorizeTopic.Store(nil)
		return
	}
	m.authorizeTopic.Store(&fn)
}

func (m *Manager) presenceCallback() func(string) {
	if p := m.onPresenceChange.Load(); p != nil {
		return *p
	}
	return nil
}

func (m *Manager) topicAuthorizer() func(context.Context, string) bool {
	if p := m.authorizeTopic.Load(); p != nil {
		return *p
	}
	return nil
}

// NewManager creates a new island manager.
func NewManager(opts ...ManagerOption) *Manager {
	m := &Manager{
		streams:  make(map[string]*streamEntry),
		peerSubs: make(map[string]int),
		caps: streamCaps{
			perSession: DefaultStreamsPerSession,
			perPeer:    DefaultStreamsPerPeer,
			global:     DefaultGlobalStreams,
		},
		sseHeartbeat:   DefaultSSEHeartbeat,
		sseStreamBound: DefaultSSEStreamBound,
	}
	for _, o := range opts {
		o(m)
	}
	if m.sseStreamBound <= m.sseHeartbeat {
		m.sseStreamBound = DefaultSSEStreamBound
	}
	if m.sseStreamBound <= m.sseHeartbeat {
		m.sseStreamBound = m.sseHeartbeat + DefaultSSEStreamBound
	}
	return m
}

// Subscribe registers a new subscriber on the session's stream and returns its OWN update channel
// plus a cancel func that removes exactly this subscription (idempotent).
func (m *Manager) Subscribe(sessionID string) (<-chan IslandUpdate, func()) {
	ch, cancel, err := m.subscribeChan(sessionID, "")
	if err != nil {
		refused := make(chan IslandUpdate)
		close(refused)
		return refused, cancel
	}
	return ch, cancel
}

// subscribeChan adapts a connection's mailbox to the channel the public
// Subscribe and ConnectSession return: one goroutine per subscription
// moves island updates from the mailbox to the channel until cancel.
func (m *Manager) subscribeChan(sessionID, peer string) (<-chan IslandUpdate, func(), error) {
	mb, cancel, err := m.connect(sessionID, peer)
	if err != nil {
		return nil, cancel, err
	}
	ch := make(chan IslandUpdate, maxIslandSlots)
	done := make(chan struct{})
	var once sync.Once
	stop := func() {
		once.Do(func() {
			cancel()
			close(done)
		})
	}
	go pumpIslands(mb, ch, done)
	return ch, stop, nil
}

// pumpIslands moves the island updates mb holds to ch until done.
func pumpIslands(mb *mailbox, ch chan<- IslandUpdate, done <-chan struct{}) {
	for {
		select {
		case <-done:
			return
		case <-mb.wake:
		}
		for _, f := range mb.drain() {
			u, ok := islandUpdateOf(f)
			if !ok {
				continue
			}
			select {
			case ch <- u:
			case <-done:
				return
			}
		}
	}
}

func islandUpdateOf(f eventFrame) (IslandUpdate, bool) {
	if f.event != islandEvent {
		return IslandUpdate{}, false
	}
	var p ssePayload
	if json.Unmarshal([]byte(f.data), &p) != nil {
		return IslandUpdate{}, false
	}
	return IslandUpdate{IslandID: p.Island, HTML: p.HTML}, true
}

func (m *Manager) connect(sessionID, peer string) (*mailbox, func(), error) {
	m.mu.Lock()
	entry, ok := m.streams[sessionID]
	if err := m.streamCapLocked(entry, peer); err != nil {
		m.mu.Unlock()
		return nil, func() {}, err
	}
	if !ok {
		entry = &streamEntry{subs: make(map[uint64]*mailbox)}
		m.streams[sessionID] = entry
	}
	m.nextSubID++
	id := m.nextSubID
	lo, hi := m.flushWindow()
	mb := newMailbox(time.Now, lo, hi, &m.dropped)
	entry.subs[id] = mb
	m.globalSubs++
	if peer != "" {
		m.peerSubs[peer]++
	}
	m.mu.Unlock()

	var once sync.Once
	cancel := func() {
		once.Do(func() { m.disconnect(sessionID, peer, id) })
	}
	return mb, cancel, nil
}

// streamCapLocked refuses a stream past the per-session, per-peer or
// global cap. entry is the session's current entry, or nil.
func (m *Manager) streamCapLocked(entry *streamEntry, peer string) error {
	if m.caps.perSession > 0 && entry != nil && len(entry.subs) >= m.caps.perSession {
		return ErrSessionStreamLimit
	}
	if m.caps.perPeer > 0 && m.peerSubs[peer] >= m.caps.perPeer {
		return ErrPeerStreamLimit
	}
	if m.caps.global > 0 && m.globalSubs >= m.caps.global {
		return ErrGlobalStreamLimit
	}
	return nil
}

// disconnect removes subscription id from the session's stream and the
// counts it held.
func (m *Manager) disconnect(sessionID, peer string, id uint64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.streams[sessionID]
	if !ok {
		return
	}
	if _, sub := e.subs[id]; sub {
		delete(e.subs, id)
		m.globalSubs--
		if peer != "" {
			if m.peerSubs[peer]--; m.peerSubs[peer] <= 0 {
				delete(m.peerSubs, peer)
			}
		}
	}
	if len(e.subs) == 0 {
		delete(m.streams, sessionID)
	}
}

// PushUpdate sends a direct update to a session's SSE stream.
func (m *Manager) PushUpdate(update IslandUpdate, sessionID string) {
	m.deliver(update, sessionID)
	m.publishFanout(sessionID, update)
}

const islandFanoutTopic = "gofastr.islands"

type islandFanoutMsg struct {
	SessionID string `json:"s"`
	IslandID  string `json:"i"`
	HTML      string `json:"h"`
}

func (m *Manager) deliver(update IslandUpdate, sessionID string) {
	for _, mb := range m.sessionMailboxes(sessionID) {
		mb.island(update.IslandID, update.HTML)
	}
}

func (m *Manager) sessionMailboxes(sessionID string) []*mailbox {
	m.mu.RLock()
	defer m.mu.RUnlock()
	entry, ok := m.streams[sessionID]
	if !ok {
		return nil
	}
	out := make([]*mailbox, 0, len(entry.subs))
	for _, mb := range entry.subs {
		out = append(out, mb)
	}
	return out
}

func (m *Manager) publishFanout(sessionID string, update IslandUpdate) {
	m.mu.RLock()
	send := m.fanoutSend
	nodeID := m.nodeID
	m.mu.RUnlock()
	if send == nil {
		return
	}
	msg := islandFanoutMsg{SessionID: sessionID, IslandID: update.IslandID, HTML: update.HTML}
	body, err := json.Marshal(msg)
	if err != nil {
		return
	}
	send(wrapFanout(nodeID, body))
}

func wrapFanout(nodeID string, body []byte) []byte { return fanout.Wrap(nodeID, body) }

// SetFanout attaches a fanout so PushUpdate updates cross replicas and updates originating on other
// replicas are re-delivered to the local session stream (topic "gofastr.islands").
func (m *Manager) SetFanout(f fanout.Fanout) (stop func(), err error) {
	stopCtx, err := m.SetFanoutContext(f)
	if err != nil {
		return nil, err
	}
	return func() { _ = stopCtx(context.Background()) }, nil
}

// SetFanoutContext is [Manager.SetFanout] with a stop that sends goodbyes only
// while ctx lasts and returns ctx's error if it ended first. The stop runs
// once; later calls wait for it and return its result.
func (m *Manager) SetFanoutContext(f fanout.Fanout) (stop func(context.Context) error, err error) {
	detach, err := m.attachFanout(f)
	if err != nil {
		return nil, err
	}
	var once sync.Once
	var stopErr error
	return func(ctx context.Context) error {
		once.Do(func() { stopErr = detach(ctx) })
		return stopErr
	}, nil
}

func (m *Manager) attachFanout(f fanout.Fanout) (func(context.Context) error, error) {
	if f == nil {
		return nil, errors.New("island: SetFanout: nil fanout")
	}
	l := newFanoutLink(f)
	if !m.claimFanout(l) {
		l.stopQueues()
		return nil, errors.New("island: fanout already attached")
	}
	subs := []struct {
		topic, what string
		fn          func([]byte)
	}{
		{islandFanoutTopic, "subscribe", m.onIslandFanout(l.nodeID)},
		{presenceFanoutTopic, "presence subscribe", m.onPresenceFanout(l.nodeID)},
		{framesFanoutTopic, "frames subscribe", m.onFramesFanout(l.nodeID)},
	}
	for _, sub := range subs {
		cancel, err := f.Subscribe(sub.topic, sub.fn)
		if err != nil {
			l.cancelAll()
			l.stopQueues()
			m.releaseFanout()
			return nil, fmt.Errorf("island: SetFanout: %s: %w", sub.what, err)
		}
		l.cancels = append(l.cancels, cancel)
	}

	m.mu.RLock()
	presenceDone := m.presenceDone
	m.mu.RUnlock()
	m.presenceWG.Add(1)
	go m.presenceHeartbeatLoop(presenceDone)
	m.broadcastAllLocalTopics()

	return func(ctx context.Context) error { return m.detachFanout(ctx, l) }, nil
}

// fanoutLink is one attached fanout: its publish queues and the
// subscriptions to cancel on detach.
type fanoutLink struct {
	f                                    fanout.Fanout
	nodeID                               string
	islandSend, presenceSend, framesSend func([]byte)
	stopIsland, stopPresence, stopFrames func()
	cancels                              []func()
}

func newFanoutLink(f fanout.Fanout) *fanoutLink {
	l := &fanoutLink{f: f, nodeID: fanout.NewNodeID()}
	l.islandSend, l.stopIsland = fanout.PublishQueue(f, islandFanoutTopic, 0)
	l.presenceSend, l.stopPresence = fanout.PublishQueue(f, presenceFanoutTopic, 0)
	l.framesSend, l.stopFrames = fanout.PublishQueue(f, framesFanoutTopic, 0)
	return l
}

func (l *fanoutLink) stopQueues() {
	l.stopIsland()
	l.stopPresence()
	l.stopFrames()
}

func (l *fanoutLink) cancelAll() {
	for _, cancel := range l.cancels {
		cancel()
	}
}

// claimFanout installs l, or reports false when a fanout is attached.
func (m *Manager) claimFanout(l *fanoutLink) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fanout != nil {
		return false
	}
	m.fanout = l.f
	m.nodeID = l.nodeID
	m.fanoutSend = l.islandSend
	m.framesSend = l.framesSend
	m.presenceSend = l.presenceSend
	m.remoteRosters = make(map[string]map[string]remoteRosterEntry)
	m.remoteRosterTouch = make(map[string]time.Time)
	m.presenceTTL = defaultPresenceTTL
	m.presenceHeartbeat = defaultPresenceHeartbeat
	m.presenceDone = make(chan struct{})
	return true
}

// releaseFanout undoes claimFanout after a subscribe failed.
func (m *Manager) releaseFanout() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.fanout = nil
	m.nodeID = ""
	m.fanoutSend = nil
	m.framesSend = nil
	m.clearPresenceFanoutLocked()
}

func (m *Manager) onIslandFanout(nodeID string) func([]byte) {
	return func(raw []byte) {
		_, body, ok := fanout.UnwrapForeign(nodeID, raw)
		if !ok {
			return
		}
		var msg islandFanoutMsg
		if jerr := json.Unmarshal(body, &msg); jerr != nil {
			return
		}
		m.deliver(IslandUpdate{IslandID: msg.IslandID, HTML: msg.HTML}, msg.SessionID)
	}
}

func (m *Manager) onPresenceFanout(nodeID string) func([]byte) {
	return func(raw []byte) {
		origin, body, ok := fanout.UnwrapForeign(nodeID, raw)
		if !ok {
			return
		}
		var msg presenceFanoutMsg
		if jerr := json.Unmarshal(body, &msg); jerr != nil {
			return
		}
		m.mergeRemotePresence(origin, msg)
	}
}

func (m *Manager) onFramesFanout(nodeID string) func([]byte) {
	return func(raw []byte) {
		_, body, ok := fanout.UnwrapForeign(nodeID, raw)
		if !ok {
			return
		}
		var msg frameMsg
		if json.Unmarshal(body, &msg) != nil || checkEvent(msg.Event) != nil {
			return
		}
		m.deliverFrame(msg.SessionID, msg)
	}
}

// detachFanout stops l: subscriptions first, then each queue once the
// work that feeds it has finished.
func (m *Manager) detachFanout(ctx context.Context, l *fanoutLink) error {
	l.cancelAll()
	m.mu.Lock()
	done := m.presenceDone
	m.presenceSend = nil
	m.fanoutSend = nil
	m.framesSend = nil
	m.mu.Unlock()
	l.stopFrames()
	if done != nil {
		close(done)
	}
	m.presenceWG.Wait()
	l.stopPresence()
	m.gracefulLeaveLocalTopics(ctx, l.f)
	l.stopIsland()
	m.forgetRemoteRosters()
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("island fanout stop interrupted: %w", err)
	}
	return nil
}

// forgetRemoteRosters drops the other replicas' presence and tells the
// roster callback which topics that changed.
func (m *Manager) forgetRemoteRosters() {
	m.mu.Lock()
	topics := slices.Sorted(maps.Keys(m.remoteRosters))
	before := make([][]PresenceMember, len(topics))
	for i, topic := range topics {
		before[i] = shownRosterLocked(m, topic)
	}
	m.fanout = nil
	m.nodeID = ""
	m.fanoutSend = nil
	m.clearPresenceFanoutLocked()
	var changed []string
	for i, topic := range topics {
		if !membersEqual(before[i], shownRosterLocked(m, topic)) {
			changed = append(changed, topic)
		}
	}
	cb := m.presenceCallback()
	m.mu.Unlock()
	firePresenceChange(cb, changed)
}

func (m *Manager) clearPresenceFanoutLocked() {
	m.presenceSend = nil
	m.remoteRosters = nil
	m.remoteRosterTouch = nil
	m.presenceTTL = 0
	m.presenceDone = nil
}
