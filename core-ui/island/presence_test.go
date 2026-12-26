package island

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/fanout"
	"github.com/DonaldMurillo/gofastr/core/handler"
)

type fakeAuthUser struct{ id, email string }

func (u *fakeAuthUser) GetID() string    { return u.id }
func (u *fakeAuthUser) GetEmail() string { return u.email }

type dropFirstN struct {
	Fanout  fanout.Fanout
	Topic   string
	Drop    int
	mu      sync.Mutex
	dropped int
}

func (d *dropFirstN) Publish(ctx context.Context, topic string, payload []byte) error {
	if topic == d.Topic {
		d.mu.Lock()
		if d.dropped < d.Drop {
			d.dropped++
			d.mu.Unlock()
			return nil
		}
		d.mu.Unlock()
	}
	return d.Fanout.Publish(ctx, topic, payload)
}

func (d *dropFirstN) Subscribe(topic string, fn func([]byte)) (func(), error) {
	return d.Fanout.Subscribe(topic, fn)
}

type holdRoster struct {
	fanout.Fanout
	entered, release, landed chan struct{}
	once                     sync.Once
	mu                       sync.Mutex
	order                    []int
}

func newHoldRoster(f fanout.Fanout) *holdRoster {
	return &holdRoster{Fanout: f, entered: make(chan struct{}), release: make(chan struct{}), landed: make(chan struct{})}
}

func (h *holdRoster) Publish(ctx context.Context, topic string, payload []byte) error {
	if topic == presenceFanoutTopic {
		if _, body, err := fanout.Unwrap(payload); err == nil {
			var msg presenceFanoutMsg
			if json.Unmarshal(body, &msg) == nil {
				if len(msg.Members) > 0 {
					held := false
					h.once.Do(func() { held = true })
					if held {
						close(h.entered)
						<-h.release
						defer close(h.landed)
					}
				}
				h.mu.Lock()
				h.order = append(h.order, len(msg.Members))
				h.mu.Unlock()
			}
		}
	}
	return h.Fanout.Publish(ctx, topic, payload)
}

type cancelGoodbyeFanout struct {
	*holdRoster
	goodbye chan struct{}
}

func (f *cancelGoodbyeFanout) Publish(ctx context.Context, topic string, payload []byte) error {
	if topic == presenceFanoutTopic {
		if _, body, err := fanout.Unwrap(payload); err == nil {
			var msg presenceFanoutMsg
			if json.Unmarshal(body, &msg) == nil && len(msg.Members) == 0 {
				close(f.goodbye)
				<-ctx.Done()
				return ctx.Err()
			}
		}
	}
	return f.holdRoster.Publish(ctx, topic, payload)
}

type unsubscribeSignal struct {
	fanout.Fanout
	island, presence chan struct{}
}

func (f *unsubscribeSignal) Subscribe(topic string, fn func([]byte)) (func(), error) {
	cancel, err := f.Fanout.Subscribe(topic, fn)
	if err != nil {
		return cancel, err
	}
	var ch chan struct{}
	switch topic {
	case islandFanoutTopic:
		ch = f.island
	case presenceFanoutTopic:
		ch = f.presence
	default:
		return cancel, nil
	}
	return func() { cancel(); close(ch) }, nil
}

func waitFor(t *testing.T, deadline time.Duration, what string, cond func() bool) {
	t.Helper()
	end := time.Now().Add(deadline)
	for time.Now().Before(end) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for: %s", what)
}

func awaitSignal(t *testing.T, ch <-chan struct{}, d time.Duration, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(d):
		t.Fatalf("timed out waiting for %s", what)
	}
}

func twoManagersOnOneBus(t *testing.T, heartbeat, ttl time.Duration) (a, b *Manager, f *fanout.InProcess, stopA, stopB func()) {
	t.Helper()
	bus := fanout.NewInProcess()
	ra, rb := NewManager(), NewManager()
	sa, err := ra.SetFanout(bus)
	if err != nil {
		t.Fatalf("SetFanout A: %v", err)
	}
	sb, err := rb.SetFanout(bus)
	if err != nil {
		sa()
		t.Fatalf("SetFanout B: %v", err)
	}
	ra.reconfigurePresence(heartbeat, ttl)
	rb.reconfigurePresence(heartbeat, ttl)
	return ra, rb, bus, sa, sb
}

func fanoutManager(t *testing.T) (*Manager, func()) {
	t.Helper()
	m := NewManager()
	stop, err := m.SetFanout(fanout.NewInProcess())
	if err != nil {
		t.Fatal(err)
	}
	m.reconfigurePresence(time.Hour, time.Hour)
	return m, stop
}

func panickyHook(bad string, fired *[]string) func(string) {
	return func(topic string) {
		*fired = append(*fired, topic)
		if topic == bad {
			panic("app hook failed for " + topic)
		}
	}
}

func seedFullRemoteRosters(m *Manager, now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range maxRemoteRosterTopics {
		topic := "t:" + strconv.Itoa(i)
		entry := remoteRosterEntry{members: []PresenceMember{{UserID: "u"}}, expiresAt: now.Add(time.Hour)}
		touched := now
		if i == 0 {
			entry.expiresAt = now.Add(-time.Second)
			touched = now.Add(-time.Minute)
		}
		m.remoteRosters[topic] = map[string]remoteRosterEntry{"r1": entry}
		m.remoteRosterTouch[topic] = touched
	}
}

func fillRemoteTopics(m *Manager, now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range maxRemoteRosterTopics {
		topic := "t:" + strconv.Itoa(i)
		m.remoteRosters[topic] = map[string]remoteRosterEntry{
			"r1": {members: []PresenceMember{{UserID: "u" + strconv.Itoa(i)}}, expiresAt: now.Add(time.Hour)},
		}
		m.remoteRosterTouch[topic] = now.Add(-time.Duration(maxRemoteRosterTopics-i) * time.Second)
	}
}

func serveDeclared(t *testing.T, m *Manager, declared ...string) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.ServeSSEWithPresence(w, r, PresenceIdentity{UserID: "u1"}, PresenceTopics{
			Declared:  declared,
			Requested: ParsePresenceTopics(r.URL.Query().Get("presence")),
		})
	}))
	t.Cleanup(server.Close)
	return server.URL
}

func connectSSE(t *testing.T, rawURL string) {
	t.Helper()
	resp, cancel := openStream(t, rawURL)
	t.Cleanup(cancel)
	t.Cleanup(func() { _ = resp.Body.Close() })
}

func TestPresenceJoinAddsToRoster(t *testing.T) {
	m := NewManager()
	defer m.PresenceJoin("sess-1", PresenceIdentity{UserID: "u1", DisplayName: "Alice"}, []string{"doc:42"}).Leave()
	if r := m.PresenceRoster("doc:42"); len(r) != 1 || r[0].UserID != "u1" || r[0].DisplayName != "Alice" {
		t.Fatalf("unexpected roster: %+v", r)
	}
}

func TestPresenceLeaveRemovesMember(t *testing.T) {
	m := NewManager()
	m.PresenceJoin("sess-1", PresenceIdentity{UserID: "u1", DisplayName: "Alice"}, []string{"doc:42"}).Leave()
	if got := m.PresenceRoster("doc:42"); len(got) != 0 {
		t.Errorf("expected empty roster after leave, got %+v", got)
	}
}

func TestPresenceMultiTabRefCount(t *testing.T) {
	m := NewManager()
	id := PresenceIdentity{UserID: "u1", DisplayName: "Alice"}
	h1 := m.PresenceJoin("sess-1", id, []string{"doc:42"})
	h2 := m.PresenceJoin("sess-2", id, []string{"doc:42"})
	if len(m.PresenceRoster("doc:42")) != 1 {
		t.Fatal("same user should dedup to 1")
	}
	h1.Leave()
	if len(m.PresenceRoster("doc:42")) != 1 {
		t.Fatal("member must persist until last tab leaves")
	}
	h2.Leave()
	if got := m.PresenceRoster("doc:42"); len(got) != 0 {
		t.Errorf("roster must be empty after last tab leaves: %+v", got)
	}
}

func TestPresenceAnonymousHandled(t *testing.T) {
	m := NewManager()
	defer m.PresenceJoin("sess-anon", PresenceIdentity{}, []string{"room"}).Leave()
	r := m.PresenceRoster("room")
	if len(r) != 1 || !strings.HasPrefix(r[0].UserID, "anon:") || !strings.HasPrefix(r[0].DisplayName, "Guest ") {
		t.Fatalf("unexpected anonymous member: %+v", r)
	}
}

func TestPresenceMultipleTopics(t *testing.T) {
	m := NewManager()
	defer m.PresenceJoin("sess-1", PresenceIdentity{UserID: "u1", DisplayName: "A"}, []string{"a", "b"}).Leave()
	if r := m.PresenceRoster("a"); len(r) != 1 || r[0].UserID != "u1" {
		t.Errorf("topic a = %+v", r)
	}
	if r := m.PresenceRoster("b"); len(r) != 1 || r[0].UserID != "u1" {
		t.Errorf("topic b = %+v", r)
	}
	if r := m.PresenceRoster("c"); len(r) != 0 {
		t.Errorf("topic c = %+v, want empty", r)
	}
}

func TestParsePresenceTopicsBounds(t *testing.T) {
	if got := ParsePresenceTopics(""); got != nil {
		t.Errorf("empty = %v, want nil", got)
	}
	if got := ParsePresenceTopics("a,b,a"); len(got) != 2 || got[0] != "a" || got[1] != "b" {
		t.Errorf("dedup = %v", got)
	}
	if got := ParsePresenceTopics("ok," + strings.Repeat("x", maxPresenceTopicLen+1)); len(got) != 1 || got[0] != "ok" {
		t.Errorf("oversize = %v", got)
	}
	many := make([]string, maxPresenceTopics+5)
	for i := range many {
		many[i] = "t" + string(rune('a'+i%26)) + string(rune('0'+i))
	}
	if got := ParsePresenceTopics(strings.Join(many, ",")); len(got) > maxPresenceTopics {
		t.Errorf("count = %d, want <= %d", len(got), maxPresenceTopics)
	}
}

func TestPresenceIdentityServerDerived(t *testing.T) {
	ctx := handler.SetUser(context.Background(), &fakeAuthUser{id: "real-alice", email: "alice@test.com"})
	id := PresenceIdentityFromContext(ctx)
	if id.UserID != "real-alice" || id.DisplayName != "alice@test.com" {
		t.Fatalf("identity = %+v", id)
	}
	m := NewManager()
	defer m.PresenceJoin("sess-1", id, []string{"doc:42"}).Leave()
	if r := m.PresenceRoster("doc:42"); len(r) != 1 || r[0].UserID != "real-alice" {
		t.Fatalf("SPOOF: roster = %+v", r)
	}
}

func TestPresenceIdentityNoUserAnonymous(t *testing.T) {
	if id := PresenceIdentityFromContext(context.Background()); id.UserID != "" {
		t.Errorf("empty ctx yielded %+v", id)
	}
}

func TestPresenceRosterSorted(t *testing.T) {
	m := NewManager()
	_ = m.PresenceJoin("s1", PresenceIdentity{UserID: "charlie", DisplayName: "C"}, []string{"t"})
	_ = m.PresenceJoin("s2", PresenceIdentity{UserID: "alpha", DisplayName: "A"}, []string{"t"})
	_ = m.PresenceJoin("s3", PresenceIdentity{UserID: "bravo", DisplayName: "B"}, []string{"t"})
	r := m.PresenceRoster("t")
	if len(r) != 3 || r[0].UserID != "alpha" || r[1].UserID != "bravo" || r[2].UserID != "charlie" {
		t.Fatalf("roster = %+v, want sorted", r)
	}
}

func TestPresenceSessionsForTopic(t *testing.T) {
	m := NewManager()
	_ = m.PresenceJoin("sess-b", PresenceIdentity{UserID: "u2"}, []string{"t"})
	_ = m.PresenceJoin("sess-a", PresenceIdentity{UserID: "u1"}, []string{"t"})
	_ = m.PresenceJoin("sess-c", PresenceIdentity{UserID: "u3"}, []string{"other"})
	if got := m.PresenceSessions("t"); !slices.Equal(got, []string{"sess-a", "sess-b"}) {
		t.Errorf("sessions = %v, want [sess-a sess-b]", got)
	}
}

func TestPresenceOnChangeFires(t *testing.T) {
	m := NewManager()
	var events []string
	m.SetOnPresenceChange(func(topic string) { events = append(events, topic) })
	m.PresenceJoin("s1", PresenceIdentity{UserID: "u1"}, []string{"doc:1", "doc:2"}).Leave()
	if len(events) != 4 {
		t.Fatalf("got %d change events (%v), want 4", len(events), events)
	}
}

func TestPresenceDedupByUserID(t *testing.T) {
	m := NewManager()
	id := PresenceIdentity{UserID: "shared-user", DisplayName: "Same Person"}
	_ = m.PresenceJoin("sess-1", id, []string{"t"})
	_ = m.PresenceJoin("sess-2", id, []string{"t"})
	if len(m.PresenceRoster("t")) != 1 {
		t.Errorf("expected 1 deduped member")
	}
}

func TestPresenceJoinNoTopicsReturnsNil(t *testing.T) {
	if h := NewManager().PresenceJoin("s1", PresenceIdentity{UserID: "u1"}, nil); h != nil {
		t.Errorf("expected nil handle, got %v", h)
	}
	var nilHandle *PresenceHandle
	nilHandle.Leave()
}

func TestPresenceRosterEmptyTopic(t *testing.T) {
	if got := NewManager().PresenceRoster(""); got != nil {
		t.Errorf("empty topic = %v, want nil", got)
	}
}

func TestPresenceFanoutJoinVisibleCrossReplica(t *testing.T) {
	a, b, _, stopA, stopB := twoManagersOnOneBus(t, 50*time.Millisecond, 200*time.Millisecond)
	defer stopA()
	defer stopB()
	defer a.PresenceJoin("sess-a1", PresenceIdentity{UserID: "u1", DisplayName: "Alice"}, []string{"doc:1"}).Leave()
	waitFor(t, time.Second, "B sees A's member", func() bool {
		r := b.PresenceRoster("doc:1")
		return len(r) == 1 && r[0].UserID == "u1"
	})
}

func TestPresenceFanoutLeaveDropsCrossReplica(t *testing.T) {
	a, b, _, stopA, stopB := twoManagersOnOneBus(t, 50*time.Millisecond, 200*time.Millisecond)
	defer stopA()
	defer stopB()
	h := a.PresenceJoin("sess-a1", PresenceIdentity{UserID: "u1", DisplayName: "Alice"}, []string{"doc:1"})
	waitFor(t, time.Second, "B sees member", func() bool { return len(b.PresenceRoster("doc:1")) == 1 })
	h.Leave()
	waitFor(t, time.Second, "B drops member", func() bool { return len(b.PresenceRoster("doc:1")) == 0 })
}

func TestPresenceFanoutDeathExpiresByTTL(t *testing.T) {
	a, b, _, stopA, stopB := twoManagersOnOneBus(t, 20*time.Millisecond, 80*time.Millisecond)
	defer stopA()
	defer stopB()
	defer a.PresenceJoin("sess-a1", PresenceIdentity{UserID: "u1"}, []string{"doc:1"}).Leave()
	waitFor(t, time.Second, "B sees member", func() bool { return len(b.PresenceRoster("doc:1")) == 1 })
	a.haltPresenceHeartbeat()
	waitFor(t, 2*time.Second, "B expires member", func() bool { return len(b.PresenceRoster("doc:1")) == 0 })
}

func TestTTLExpiryFiresPresenceChange(t *testing.T) {
	a, b, _, stopA, stopB := twoManagersOnOneBus(t, 20*time.Millisecond, 80*time.Millisecond)
	defer stopA()
	defer stopB()
	defer a.PresenceJoin("sess-a1", PresenceIdentity{UserID: "u1"}, []string{"doc:1"}).Leave()
	waitFor(t, time.Second, "B sees member", func() bool { return len(b.PresenceRoster("doc:1")) == 1 })
	var fired atomic.Int32
	b.SetOnPresenceChange(func(topic string) {
		if topic == "doc:1" {
			fired.Add(1)
		}
	})
	a.haltPresenceHeartbeat()
	waitFor(t, 2*time.Second, "TTL expiry fires hook", func() bool {
		return fired.Load() > 0 && len(b.PresenceRoster("doc:1")) == 0
	})
}

func TestCapEvictOfExpiredFiresChange(t *testing.T) {
	m, stop := fanoutManager(t)
	defer stop()
	seedFullRemoteRosters(m, time.Now())
	var fired []string
	m.SetOnPresenceChange(func(topic string) { fired = append(fired, topic) })
	m.mergeRemotePresence("r2", presenceFanoutMsg{ReplicaID: "r2", Topic: "new", Members: []PresenceMember{{UserID: "u2"}}})
	if !slices.Contains(fired, "t:0") {
		t.Fatalf("OnPresenceChange fired %v, want t:0", fired)
	}
}

func TestPresenceFanoutGracefulLeavePrompt(t *testing.T) {
	a, b, _, stopA, stopB := twoManagersOnOneBus(t, 50*time.Millisecond, 5*time.Second)
	defer stopA()
	defer stopB()
	defer a.PresenceJoin("sess-a1", PresenceIdentity{UserID: "u1"}, []string{"doc:1"}).Leave()
	waitFor(t, time.Second, "B sees member", func() bool { return len(b.PresenceRoster("doc:1")) == 1 })
	stopA()
	waitFor(t, time.Second, "B drops A on graceful leave", func() bool { return len(b.PresenceRoster("doc:1")) == 0 })
}

func TestPresenceFanoutHeartbeatReconverges(t *testing.T) {
	drop := &dropFirstN{Fanout: fanout.NewInProcess(), Topic: presenceFanoutTopic, Drop: 1}
	a, b := NewManager(), NewManager()
	stopA, err := a.SetFanout(drop)
	if err != nil {
		t.Fatal(err)
	}
	defer stopA()
	stopB, err := b.SetFanout(drop)
	if err != nil {
		t.Fatal(err)
	}
	defer stopB()
	a.reconfigurePresence(40*time.Millisecond, 200*time.Millisecond)
	b.reconfigurePresence(40*time.Millisecond, 200*time.Millisecond)
	defer a.PresenceJoin("sess-a1", PresenceIdentity{UserID: "u1"}, []string{"doc:1"}).Leave()
	waitFor(t, time.Second, "heartbeat heals dropped announce", func() bool { return len(b.PresenceRoster("doc:1")) == 1 })
}

func TestPresenceFanoutOnChangeFiresOnRemote(t *testing.T) {
	a, b, _, stopA, stopB := twoManagersOnOneBus(t, 50*time.Millisecond, 200*time.Millisecond)
	defer stopA()
	defer stopB()
	var mu sync.Mutex
	var firedOn []string
	b.SetOnPresenceChange(func(topic string) {
		mu.Lock()
		firedOn = append(firedOn, topic)
		mu.Unlock()
	})
	defer a.PresenceJoin("sess-a1", PresenceIdentity{UserID: "u1"}, []string{"doc:9"}).Leave()
	waitFor(t, time.Second, "B hook fires for doc:9", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return slices.Contains(firedOn, "doc:9")
	})
}

func TestPresenceFanoutMergedRosterDedup(t *testing.T) {
	a, b, _, stopA, stopB := twoManagersOnOneBus(t, 50*time.Millisecond, 200*time.Millisecond)
	defer stopA()
	defer stopB()
	id := PresenceIdentity{UserID: "shared", DisplayName: "Same Person"}
	defer a.PresenceJoin("sess-a", id, []string{"doc:5"}).Leave()
	defer b.PresenceJoin("sess-b", id, []string{"doc:5"}).Leave()
	waitFor(t, time.Second, "deduped merged roster", func() bool {
		r := b.PresenceRoster("doc:5")
		return len(r) == 1 && r[0].UserID == "shared"
	})
}

func TestPresenceFanoutNoFanoutByteIdentical(t *testing.T) {
	m := NewManager()
	if m.PresenceRoster("") != nil {
		t.Fatal("empty topic must yield nil")
	}
	defer m.PresenceJoin("s1", PresenceIdentity{UserID: "zeta", DisplayName: "Z"}, []string{"t"}).Leave()
	defer m.PresenceJoin("s2", PresenceIdentity{UserID: "alpha", DisplayName: "A"}, []string{"t"}).Leave()
	r := m.PresenceRoster("t")
	if len(r) != 2 || r[0].UserID != "alpha" || r[1].UserID != "zeta" {
		t.Fatalf("roster = %+v", r)
	}
	m.mu.RLock()
	remote := m.remoteRosters
	m.mu.RUnlock()
	if remote != nil {
		t.Errorf("remoteRosters must be nil without fanout")
	}
}

func TestPresenceFanoutStopDetachesCleanly(t *testing.T) {
	a, _, _, stopA, stopB := twoManagersOnOneBus(t, 50*time.Millisecond, 200*time.Millisecond)
	stopA()
	stopB()
	a.mu.RLock()
	ok := a.presenceDone == nil && a.remoteRosters == nil && a.presenceSend == nil
	a.mu.RUnlock()
	if !ok {
		t.Fatal("presence fanout state not cleared after stop")
	}
	if _, err := a.SetFanout(fanout.NewInProcess()); err != nil {
		t.Fatalf("re-attach after stop: %v", err)
	}
}

func TestPresenceFanoutRosterExcludesExpired(t *testing.T) {
	a, b, _, stopA, stopB := twoManagersOnOneBus(t, 50*time.Millisecond, 200*time.Millisecond)
	defer stopA()
	defer stopB()
	defer a.PresenceJoin("sess-a1", PresenceIdentity{UserID: "u1"}, []string{"doc:7"}).Leave()
	waitFor(t, time.Second, "B sees member", func() bool { return len(b.PresenceRoster("doc:7")) == 1 })
	b.mu.Lock()
	if b.remoteRosters["doc:7"] == nil {
		b.remoteRosters["doc:7"] = map[string]remoteRosterEntry{}
	}
	b.remoteRosters["doc:7"]["stale-replica"] = remoteRosterEntry{
		members:   []PresenceMember{{UserID: "ghost", DisplayName: "G"}},
		expiresAt: time.Now().Add(-time.Hour),
	}
	b.mu.Unlock()
	for _, mem := range b.PresenceRoster("doc:7") {
		if mem.UserID == "ghost" {
			t.Errorf("expired remote member appeared: %+v", mem)
		}
	}
}

func TestPresenceFanoutAnnouncementCarriesNoSessionID(t *testing.T) {
	a, _, f, stopA, stopB := twoManagersOnOneBus(t, 50*time.Millisecond, 200*time.Millisecond)
	defer stopA()
	defer stopB()
	var captured []byte
	var mu sync.Mutex
	cancel, _ := f.Subscribe(presenceFanoutTopic, func(payload []byte) {
		mu.Lock()
		captured = append([]byte(nil), payload...)
		mu.Unlock()
	})
	defer cancel()
	defer a.PresenceJoin("sess-secret", PresenceIdentity{UserID: "u1", DisplayName: "Alice"}, []string{"doc:1"}).Leave()
	waitFor(t, time.Second, "announcement observed", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return captured != nil
	})
	mu.Lock()
	s := string(captured)
	mu.Unlock()
	if strings.Contains(s, "sess-secret") || !strings.Contains(s, "u1") || !strings.Contains(s, "Alice") {
		t.Errorf("unexpected announcement: %s", s)
	}
}

func TestLeaveOverExpiredFiresChange(t *testing.T) {
	m, stop := fanoutManager(t)
	defer stop()
	m.mu.Lock()
	m.remoteRosters["doc:1"] = map[string]remoteRosterEntry{
		"r1": {members: []PresenceMember{{UserID: "u1"}}, expiresAt: time.Now().Add(-time.Second)},
	}
	m.remoteRosterTouch["doc:1"] = time.Now().Add(-time.Minute)
	m.mu.Unlock()
	var fired []string
	m.SetOnPresenceChange(func(topic string) { fired = append(fired, topic) })
	m.mergeRemotePresence("r1", presenceFanoutMsg{ReplicaID: "r1", Topic: "doc:1"})
	if !slices.Contains(fired, "doc:1") {
		t.Fatalf("OnPresenceChange fired %v, want doc:1", fired)
	}
}

func TestFanoutStopContextAlreadyExpired(t *testing.T) {
	h := newHoldRoster(fanout.NewInProcess())
	close(h.release)
	m := NewManager()
	stop, err := m.SetFanoutContext(h)
	if err != nil {
		t.Fatal(err)
	}
	defer m.PresenceJoin("session", PresenceIdentity{UserID: "user"}, []string{"doc:1"}).Leave()
	expired, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	for range 64 {
		if err := stop(expired); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("stop(expired) = %v, want DeadlineExceeded", err)
		}
	}
	if err := stop(context.Background()); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("later stop = %v, want DeadlineExceeded", err)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if slices.Contains(h.order, 0) {
		t.Fatalf("goodbye sent after context ended: %v", h.order)
	}
}

func TestFanoutStopReportsInterruptedGoodbye(t *testing.T) {
	f := &cancelGoodbyeFanout{holdRoster: newHoldRoster(fanout.NewInProcess()), goodbye: make(chan struct{})}
	release := sync.OnceFunc(func() { close(f.release) })
	defer release()
	m := NewManager()
	stop, err := m.SetFanoutContext(f)
	if err != nil {
		t.Fatal(err)
	}
	defer m.PresenceJoin("session", PresenceIdentity{UserID: "user"}, []string{"doc:1"}).Leave()
	awaitSignal(t, f.entered, 2*time.Second, "queued roster")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	result := make(chan error, 1)
	go func() { result <- stop(ctx) }()
	release()
	awaitSignal(t, f.goodbye, 2*time.Second, "goodbye Publish")
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "island fanout stop interrupted") {
			t.Errorf("stop = %v, want interrupted wrapping Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("stop did not return")
	}
}

func TestFanoutStopUnsubscribesBeforeQueuedRosters(t *testing.T) {
	bus := fanout.NewInProcess()
	h := newHoldRoster(bus)
	f := &unsubscribeSignal{Fanout: h, island: make(chan struct{}), presence: make(chan struct{})}
	m := NewManager()
	stop, err := m.SetFanoutContext(f)
	if err != nil {
		t.Fatal(err)
	}
	ch, unsub := m.Subscribe("session")
	defer unsub()
	defer m.PresenceJoin("session", PresenceIdentity{UserID: "user"}, []string{"doc:1"}).Leave()
	awaitSignal(t, h.entered, 2*time.Second, "roster Publish")
	stopped := make(chan error, 1)
	go func() { stopped <- stop(context.Background()) }()
	defer func() {
		close(h.release)
		select {
		case err := <-stopped:
			if err != nil {
				t.Errorf("stop = %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Error("stop did not return")
		}
	}()
	awaitSignal(t, f.island, 2*time.Second, "island unsubscribe")
	awaitSignal(t, f.presence, 2*time.Second, "presence unsubscribe")
	body, _ := json.Marshal(islandFanoutMsg{SessionID: "session", IslandID: "isl", HTML: "<p>late</p>"})
	if err := bus.Publish(context.Background(), islandFanoutTopic, fanout.Wrap("peer", body)); err != nil {
		t.Fatal(err)
	}
	select {
	case upd := <-ch:
		t.Fatalf("peer update arrived after stop began: %+v", upd)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestStopGoodbyeLandsLast(t *testing.T) {
	h := newHoldRoster(fanout.NewInProcess())
	m := NewManager()
	stop, err := m.SetFanout(h)
	if err != nil {
		t.Fatal(err)
	}
	m.reconfigurePresence(time.Hour, time.Hour)
	defer m.PresenceJoin("sess-1", PresenceIdentity{UserID: "u1"}, []string{"doc:1"}).Leave()
	awaitSignal(t, h.entered, 2*time.Second, "join roster Publish")
	stopped := make(chan struct{})
	go func() { stop(); close(stopped) }()
	select {
	case <-stopped:
	case <-time.After(100 * time.Millisecond):
	}
	close(h.release)
	awaitSignal(t, stopped, 5*time.Second, "stop return")
	awaitSignal(t, h.landed, 2*time.Second, "held roster")
	h.mu.Lock()
	order := append([]int(nil), h.order...)
	h.mu.Unlock()
	if len(order) == 0 || order[len(order)-1] != 0 {
		t.Fatalf("order = %v, want goodbye (0) last", order)
	}
}

func TestAuthorizeTopic_NilHookKeepsJoined(t *testing.T) {
	if got := NewManager().filterAuthorizedTopics(context.Background(), []string{"a", "b"}); len(got) != 2 {
		t.Fatalf("nil hook got %v, want 2", got)
	}
}

func TestAuthorizeTopic_FiltersTopics(t *testing.T) {
	m := NewManager()
	m.SetAuthorizeTopic(func(_ context.Context, topic string) bool { return topic == "room:public" })
	if got := m.filterAuthorizedTopics(context.Background(), []string{"room:public", "room:secret"}); !slices.Equal(got, []string{"room:public"}) {
		t.Fatalf("got %v, want [room:public]", got)
	}
}

func TestAuthorizeTopic_UnauthorizedTopicHasNoRoster(t *testing.T) {
	m := NewManager()
	m.SetAuthorizeTopic(func(_ context.Context, topic string) bool { return topic == "room:public" })
	topics := m.filterAuthorizedTopics(context.Background(), []string{"room:public", "room:secret"})
	defer m.PresenceJoin("sess-1", PresenceIdentity{UserID: "u1", DisplayName: "alice@x.com"}, topics).Leave()
	if len(m.PresenceRoster("room:public")) != 1 {
		t.Fatal("authorized topic missing")
	}
	if len(m.PresenceRoster("room:secret")) != 0 || len(m.PresenceSessions("room:secret")) != 0 {
		t.Fatal("SECURITY: unauthorized topic leaked roster or sessions")
	}
}

func TestAuthorizeTopic_AllRejectedIsSafe(t *testing.T) {
	m := NewManager()
	m.SetAuthorizeTopic(func(context.Context, string) bool { return false })
	topics := m.filterAuthorizedTopics(context.Background(), []string{"a", "b"})
	if len(topics) != 0 {
		t.Fatalf("got %v, want empty", topics)
	}
	m.PresenceJoin("sess-1", PresenceIdentity{UserID: "u1"}, topics).Leave()
}

func TestServeSSEWithPresence_AuthorizeTopicGate(t *testing.T) {
	m := NewManager()
	m.SetAuthorizeTopic(func(_ context.Context, topic string) bool { return topic == "room:public" })
	base := serveDeclared(t, m)
	connectSSE(t, base+"?session=sess-1&presence=room:public,room:secret")
	waitFor(t, 5*time.Second, "authorized topic joins", func() bool { return len(m.PresenceRoster("room:public")) == 1 })
	if len(m.PresenceRoster("room:secret")) != 0 || len(m.PresenceSessions("room:secret")) != 0 {
		t.Fatal("SECURITY: unauthorized topic leaked via ServeSSEWithPresence")
	}
	if r := m.PresenceRoster("room:public"); len(r) != 1 || r[0].UserID != "u1" {
		t.Fatalf("authorized roster = %v, want [u1]", r)
	}
}

func TestServeSSEWithPresence_PanickingHookLeaksNoSubscription(t *testing.T) {
	m := NewManager()
	m.SetAuthorizeTopic(func(context.Context, string) bool { panic("boom") })
	base := serveDeclared(t, m)
	if resp, err := http.Get(base + "?session=leak-sess&presence=room:x"); err == nil {
		resp.Body.Close()
	}
	waitFor(t, 2*time.Second, "no ghost stream entry", func() bool {
		m.mu.RLock()
		_, leaked := m.streams["leak-sess"]
		m.mu.RUnlock()
		return !leaked
	})
}

func seedRemotePair(m *Manager, expiresAt time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, topic := range []string{"doc:1", "doc:2"} {
		m.remoteRosters[topic] = map[string]remoteRosterEntry{
			"r1": {members: []PresenceMember{{UserID: "u1"}}, expiresAt: expiresAt},
		}
		m.remoteRosterTouch[topic] = time.Now().Add(-time.Minute)
	}
}

func TestExpirySweepRecoversHookPanic(t *testing.T) {
	m, stop := fanoutManager(t)
	defer stop()
	seedRemotePair(m, time.Now().Add(-time.Second))
	var fired []string
	m.SetOnPresenceChange(panickyHook("doc:1", &fired))
	m.presenceBeat()
	if !slices.Contains(fired, "doc:2") {
		t.Fatalf("hook fired %v, panic on doc:1 skipped doc:2", fired)
	}
}

func TestRemoteMergeRecoversHookPanic(t *testing.T) {
	m, stop := fanoutManager(t)
	defer stop()
	seedFullRemoteRosters(m, time.Now())
	var fired []string
	m.SetOnPresenceChange(panickyHook("t:0", &fired))
	m.mergeRemotePresence("r2", presenceFanoutMsg{ReplicaID: "r2", Topic: "new", Members: []PresenceMember{{UserID: "u2"}}})
	if !slices.Contains(fired, "t:0") || !slices.Contains(fired, "new") {
		t.Fatalf("hook fired %v, want t:0 and new", fired)
	}
}

func TestFanoutStopRecoversHookPanic(t *testing.T) {
	m, stop := fanoutManager(t)
	seedRemotePair(m, time.Now().Add(time.Hour))
	var fired []string
	m.SetOnPresenceChange(panickyHook("doc:1", &fired))
	stop()
	if !slices.Contains(fired, "doc:2") {
		t.Fatalf("hook fired %v, panic on doc:1 skipped doc:2", fired)
	}
}

func TestNilHookRefusesRequestedTopic(t *testing.T) {
	m := NewManager()
	connectSSE(t, serveDeclared(t, m, "doc:1")+"?session=sess-1&presence=doc:2")
	waitFor(t, 3*time.Second, "declared topic joins", func() bool { return len(m.PresenceRoster("doc:1")) == 1 })
	if len(m.PresenceRoster("doc:2")) != 0 || len(m.PresenceSessions("doc:2")) != 0 {
		t.Fatal("SECURITY: requested topic joined with nil hook")
	}
}

func TestHookGatesDeclaredTopics(t *testing.T) {
	m := NewManager()
	m.SetAuthorizeTopic(func(_ context.Context, topic string) bool { return topic == "doc:2" })
	connectSSE(t, serveDeclared(t, m, "doc:1")+"?session=sess-1&presence=doc:2")
	waitFor(t, 3*time.Second, "authorized requested topic joins", func() bool { return len(m.PresenceRoster("doc:2")) == 1 })
	if r := m.PresenceRoster("doc:1"); len(r) != 0 {
		t.Fatalf("declared topic refused by hook joined: %v", r)
	}
}

func TestDeclaredTopicsBounded(t *testing.T) {
	m := NewManager()
	m.SetAuthorizeTopic(func(context.Context, string) bool { return true })
	got := m.admitTopics(context.Background(), PresenceTopics{
		Declared:  []string{"a", "a", string(make([]byte, maxPresenceTopicLen+1))},
		Requested: []string{"a", "b"},
	})
	if !slices.Equal(got, []string{"a", "b"}) {
		t.Fatalf("admitted = %q, want [a b]", got)
	}
	many := make([]string, 0, 2*maxPresenceTopics)
	for i := range 2 * maxPresenceTopics {
		many = append(many, "t"+string(rune('A'+i)))
	}
	if got := m.admitTopics(context.Background(), PresenceTopics{Declared: many}); len(got) != maxPresenceTopics {
		t.Fatalf("admitted %d topics, want %d", len(got), maxPresenceTopics)
	}
}

func TestSetFanoutStartsHeartbeat(t *testing.T) {
	m := NewManager()
	stop, err := m.SetFanout(fanout.NewInProcess())
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	m.mu.RLock()
	hb := m.presenceHeartbeat
	m.mu.RUnlock()
	if hb != defaultPresenceHeartbeat {
		t.Fatalf("heartbeat = %v, want %v", hb, defaultPresenceHeartbeat)
	}
}

func TestDetachFanoutNotifiesViewers(t *testing.T) {
	a, b, _, stopA, stopB := twoManagersOnOneBus(t, 50*time.Millisecond, time.Second)
	defer stopA()
	var mu sync.Mutex
	var fired []string
	b.SetOnPresenceChange(func(topic string) {
		mu.Lock()
		fired = append(fired, topic)
		mu.Unlock()
	})
	defer a.PresenceJoin("sess-a1", PresenceIdentity{UserID: "u1", DisplayName: "Alice"}, []string{"doc:1"}).Leave()
	waitFor(t, time.Second, "B sees member", func() bool { return len(b.PresenceRoster("doc:1")) == 1 })
	mu.Lock()
	fired = nil
	mu.Unlock()
	stopB()
	if len(b.PresenceRoster("doc:1")) != 0 {
		t.Fatal("roster not empty after detach")
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Contains(fired, "doc:1") {
		t.Fatalf("OnPresenceChange after detach = %v, want doc:1", fired)
	}
}

func TestPresenceHooksConcurrentSetAndRead(t *testing.T) {
	m := NewManager()
	ctx := context.Background()
	allow := func(context.Context, string) bool { return true }
	deny := func(context.Context, string) bool { return false }
	cb := func(string) {}
	var wg sync.WaitGroup
	for range 200 {
		wg.Go(func() { m.SetAuthorizeTopic(allow) })
		wg.Go(func() { m.SetAuthorizeTopic(deny) })
		wg.Go(func() { m.SetOnPresenceChange(cb) })
		wg.Go(func() { _ = m.filterAuthorizedTopics(ctx, []string{"a", "b"}) })
	}
	wg.Wait()
}

func TestLeaveNotOvertakenByHeartbeat(t *testing.T) {
	m, stop := fanoutManager(t)
	defer stop()
	h := m.PresenceJoin("sess-1", PresenceIdentity{UserID: "u1"}, []string{"doc:1"})
	var mu sync.Mutex
	var sent []presenceFanoutMsg
	var calls int
	left := make(chan struct{})
	m.mu.Lock()
	m.presenceSend = func(raw []byte) {
		mu.Lock()
		calls++
		first := calls == 1
		mu.Unlock()
		if first {
			go func() { h.Leave(); close(left) }()
			select {
			case <-left:
			case <-time.After(200 * time.Millisecond):
			}
		}
		_, body, err := fanout.Unwrap(raw)
		var msg presenceFanoutMsg
		if err != nil || json.Unmarshal(body, &msg) != nil {
			t.Errorf("decode presence msg: %v", err)
			return
		}
		mu.Lock()
		sent = append(sent, msg)
		mu.Unlock()
	}
	m.mu.Unlock()
	m.broadcastAllLocalTopics()
	<-left
	mu.Lock()
	defer mu.Unlock()
	if len(sent) == 0 || len(sent[len(sent)-1].Members) != 0 {
		t.Fatalf("last announcement must be empty, got %v", sent)
	}
}

func TestPresenceLeavesRevokedTopic(t *testing.T) {
	m := NewManager(WithSSEHeartbeat(50 * time.Millisecond))
	var revoked atomic.Bool
	m.SetAuthorizeTopic(func(_ context.Context, topic string) bool { return topic == "room:a" && !revoked.Load() })
	connectSSE(t, serveDeclared(t, m)+"?session=sess-1&presence=room:a")
	waitFor(t, 3*time.Second, "viewer joins room:a", func() bool { return len(m.PresenceRoster("room:a")) == 1 })
	revoked.Store(true)
	waitFor(t, 3*time.Second, "SECURITY: revoked viewer leaves room:a", func() bool { return len(m.PresenceRoster("room:a")) == 0 })
}

func TestTopicCapKeepsLiveTopics(t *testing.T) {
	m, stop := fanoutManager(t)
	defer stop()
	fillRemoteTopics(m, time.Now())
	var fired []string
	m.SetOnPresenceChange(func(topic string) { fired = append(fired, topic) })
	for i := range 64 {
		m.mergeRemotePresence("flood", presenceFanoutMsg{ReplicaID: "flood", Topic: "x:" + strconv.Itoa(i), Members: []PresenceMember{{UserID: "f"}}})
	}
	for i := range maxRemoteRosterTopics {
		if len(m.PresenceRoster("t:"+strconv.Itoa(i))) != 1 {
			t.Fatalf("SECURITY: live topic t:%d evicted by flood", i)
		}
	}
	if len(m.PresenceRoster("x:0")) != 0 || len(fired) != 0 {
		t.Errorf("flood admitted topic or fired hooks: fired=%v", fired)
	}
	m.mu.RLock()
	n := len(m.remoteRosters)
	m.mu.RUnlock()
	if n > maxRemoteRosterTopics {
		t.Errorf("remote table grew to %d past cap %d", n, maxRemoteRosterTopics)
	}
}

func TestTopicCapReclaimsOnlyExpired(t *testing.T) {
	m, stop := fanoutManager(t)
	defer stop()
	now := time.Now()
	fillRemoteTopics(m, now)
	m.mu.Lock()
	m.remoteRosters["t:0"]["r0"] = remoteRosterEntry{members: []PresenceMember{{UserID: "old"}}, expiresAt: now.Add(-time.Second)}
	m.remoteRosters["t:1"]["r1"] = remoteRosterEntry{members: []PresenceMember{{UserID: "u1"}}, expiresAt: now.Add(-time.Second)}
	m.mu.Unlock()
	m.mergeRemotePresence("r2", presenceFanoutMsg{ReplicaID: "r2", Topic: "new", Members: []PresenceMember{{UserID: "n"}}})
	if got := m.PresenceRoster("t:0"); len(got) != 1 || got[0].UserID != "u0" {
		t.Errorf("SECURITY: live topic t:0 reclaimed: %v", got)
	}
	if len(m.PresenceRoster("new")) != 1 {
		t.Error("new topic not admitted into expired slot")
	}
	m.mu.RLock()
	_, kept := m.remoteRosters["t:1"]
	m.mu.RUnlock()
	if kept {
		t.Error("expired topic t:1 kept its slot")
	}
}

func TestRosterRedBoundsForgedPeer(t *testing.T) {
	m, stop := fanoutManager(t)
	defer stop()
	for i := range 2048 {
		m.mergeRemotePresence("peer-1", presenceFanoutMsg{Topic: fmt.Sprintf("forged-%d", i), Members: []PresenceMember{{UserID: "u0", DisplayName: "forged"}}})
	}
	m.mu.RLock()
	topics := len(m.remoteRosters)
	m.mu.RUnlock()
	if topics > 1024 {
		t.Errorf("SECURITY: [island-roster-unbounded] %d topics > 1024", topics)
	}
	members := make([]PresenceMember, 100_000)
	for i := range members {
		members[i] = PresenceMember{UserID: fmt.Sprintf("u%063d", i), DisplayName: "n"}
	}
	m.mergeRemotePresence("peer-1", presenceFanoutMsg{Topic: "forged-big", Members: members})
	m.mu.RLock()
	stored := len(m.remoteRosters["forged-big"]["peer-1"].members)
	m.mu.RUnlock()
	if stored > 4096 {
		t.Errorf("SECURITY: [island-roster-unbounded] %d members > 4096", stored)
	}
	m2, stop2 := fanoutManager(t)
	defer stop2()
	m2.mergeRemotePresence("legit-1", presenceFanoutMsg{Topic: "doc:1", Members: []PresenceMember{{UserID: "u1", DisplayName: "Alice"}}})
	if r := m2.PresenceRoster("doc:1"); len(r) != 1 || r[0].UserID != "u1" {
		t.Errorf("positive control failed: %v", r)
	}
}

func TestSSESessionRedKeyBounded(t *testing.T) {
	m := NewManager()
	serve := func(session string) *httptest.ResponseRecorder {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		req := httptest.NewRequest(http.MethodGet, "/islands/sse?session="+session, nil).WithContext(ctx)
		rec := httptest.NewRecorder()
		done := make(chan struct{})
		go func() { m.ServeSSE(rec, req); close(done) }()
		awaitSignal(t, done, 5*time.Second, "ServeSSE")
		return rec
	}
	if rec := serve(strings.Repeat("x", 1<<20)); rec.Code < 400 {
		t.Errorf("SECURITY: [island-sse-session-key] 1MiB session got %d, want >=400", rec.Code)
	}
	if rec := serve(strings.Repeat("s", 32)); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "connected") {
		t.Errorf("positive control: 32B session got %d body %q", rec.Code, rec.Body.String())
	}
}
