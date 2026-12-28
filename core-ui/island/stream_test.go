package island

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/internal/clientip"
	"github.com/DonaldMurillo/gofastr/internal/liveseam"
	"github.com/DonaldMurillo/gofastr/internal/streamtest"
)

var frameIDs = regexp.MustCompile(`(?m)^id: (\d+)$`)

func openStream(t *testing.T, rawURL string) (*http.Response, context.CancelFunc) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp, cancel
}

func readSSE(t *testing.T, body io.Reader, stop func(buf string) bool) (string, error) {
	t.Helper()
	var buf strings.Builder
	tmp := make([]byte, 4096)
	for {
		n, err := body.Read(tmp)
		if n > 0 {
			buf.Write(tmp[:n])
			if stop != nil && stop(buf.String()) {
				return buf.String(), nil
			}
		}
		if err != nil {
			return buf.String(), err
		}
	}
}

func readSSEAsync(t *testing.T, body io.Reader, timeout time.Duration, stop func(string) bool) (string, error) {
	t.Helper()
	type res struct {
		body string
		err  error
	}
	ch := make(chan res, 1)
	go func() {
		b, err := readSSE(t, body, stop)
		ch <- res{b, err}
	}()
	select {
	case r := <-ch:
		return r.body, r.err
	case <-time.After(timeout):
		t.Fatal("timed out reading SSE stream")
		return "", nil
	}
}

func waitForStreams(t *testing.T, m *Manager, session string, n int) {
	t.Helper()
	waitFor(t, 2*time.Second, "session streams", func() bool { return len(m.sessionMailboxes(session)) == n })
}

type fakeConn struct {
	mu       sync.Mutex
	mb       liveseam.Mailbox
	rechecks [][]string
	closed   int
	release  chan bool
}

func (c *fakeConn) Recheck(_ context.Context, addrs []string, _ bool) bool {
	c.mu.Lock()
	c.rechecks = append(c.rechecks, addrs)
	release := c.release
	c.mu.Unlock()
	if release == nil {
		return true
	}
	return <-release
}
func (c *fakeConn) AdmittedAs(context.Context) bool { return true }
func (c *fakeConn) Close() {
	c.mu.Lock()
	c.closed++
	c.mu.Unlock()
}
func (c *fakeConn) state() (int, int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.rechecks), c.closed
}
func (c *fakeConn) mailbox() liveseam.Mailbox {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.mb
}

type recheckConn struct {
	fakeConn
	fn func(ctx context.Context) bool
}

func (c *recheckConn) Recheck(ctx context.Context, _ []string, _ bool) bool { return c.fn(ctx) }

type checkRun struct {
	addrs []string
	tick  bool
	at    time.Time
}

type scriptedConn struct {
	delay  time.Duration
	putOff atomic.Int32
	mu     sync.Mutex
	runs   []checkRun
}

func (c *scriptedConn) Recheck(_ context.Context, addrs []string, tick bool) bool {
	time.Sleep(c.delay)
	c.mu.Lock()
	c.runs = append(c.runs, checkRun{addrs, tick, time.Now()})
	c.mu.Unlock()
	return !tick || c.putOff.Add(-1) < 0
}
func (c *scriptedConn) Close()                          {}
func (c *scriptedConn) AdmittedAs(context.Context) bool { return true }
func (c *scriptedConn) fullRuns() []checkRun {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []checkRun
	for _, r := range c.runs {
		if r.addrs == nil {
			out = append(out, r)
		}
	}
	return out
}

type panickyConn struct{ scriptedConn }

func (*panickyConn) AdmittedAs(context.Context) bool { panic("GetID blew up") }

type panicConn struct{ scriptedConn }

func (*panicConn) Recheck(context.Context, []string, bool) bool { panic("join blew up") }

type budgetConn struct{ left *atomic.Int32 }

func (c budgetConn) Recheck(_ context.Context, _ []string, tick bool) bool {
	return !tick || c.left.Add(-1) >= 0
}
func (budgetConn) Close()                          {}
func (budgetConn) AdmittedAs(context.Context) bool { return true }

type outageConn struct {
	mu            sync.Mutex
	joins, budget int
}

func (c *outageConn) Recheck(_ context.Context, _ []string, tick bool) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if tick {
		c.budget++
		return false
	}
	c.joins++
	return c.joins > 1
}
func (*outageConn) Close()                          {}
func (*outageConn) AdmittedAs(context.Context) bool { return true }
func (c *outageConn) counts() (int, int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.joins, c.budget
}

func installHooks(t *testing.T, m *Manager, conn *fakeConn) *int {
	t.Helper()
	isl, ok := liveseam.IslandsOf(m)
	if !ok {
		t.Fatal("manager not registered with liveseam")
	}
	var admits int
	var mu sync.Mutex
	isl.SetLiveHooks(&liveseam.Hooks{
		Check: func(q url.Values) error {
			if q.Get("bad") != "" {
				return errors.New("bad live query")
			}
			return nil
		},
		Admit: func(_ context.Context, _ url.Values, mb liveseam.Mailbox) (liveseam.Conn, string) {
			mu.Lock()
			admits++
			mu.Unlock()
			mb.Join(map[string]uint64{"a": 1})
			conn.mu.Lock()
			conn.mb = mb
			conn.mu.Unlock()
			return conn, `{"ready":1,"denied":[],"skipped":[]}`
		},
	})
	return &admits
}

func serveJoined(t *testing.T, m *Manager, conn liveseam.Conn) (*streamtest.Tail, liveseam.Mailbox) {
	t.Helper()
	isl, _ := liveseam.IslandsOf(m)
	mbs := make(chan liveseam.Mailbox, 1)
	isl.SetLiveHooks(&liveseam.Hooks{Admit: func(_ context.Context, _ url.Values, mb liveseam.Mailbox) (liveseam.Conn, string) {
		mb.Join(map[string]uint64{"a": 1, "b": 2})
		mbs <- mb
		return conn, `{"ready":1,"denied":[],"skipped":[]}`
	}})
	server := httptest.NewServer(http.HandlerFunc(m.ServeSSE))
	t.Cleanup(server.Close)
	resp, cancel := openStream(t, server.URL+"?session=s1")
	t.Cleanup(func() { _ = resp.Body.Close() })
	t.Cleanup(cancel)
	log := streamtest.Read(resp.Body)
	waitFor(t, 2*time.Second, "ready frame", func() bool { return log.Has(`"ready":1`) })
	return log, <-mbs
}

func produce(mb liveseam.Mailbox, addr string, gen uint64, every time.Duration, stop <-chan struct{}) {
	for i := 0; ; i++ {
		select {
		case <-stop:
			return
		case <-time.After(every):
		}
		mb.Bump(liveseam.Bump{Addr: addr, Gen: gen, Commit: "c" + strconv.Itoa(i), Tags: []string{"t"}, Check: true})
	}
}

func busy(t *testing.T, mb liveseam.Mailbox) {
	stop := make(chan struct{})
	t.Cleanup(func() { close(stop) })
	go produce(mb, "b", 2, 20*time.Millisecond, stop)
}

func openBudgetedStreams(t *testing.T, streams, share int) ([]*streamtest.Tail, []liveseam.Mailbox, func(string) func() bool) {
	t.Helper()
	m := NewManager()
	m.recheckEvery, m.recheckSoon = time.Hour, time.Hour
	left := &atomic.Int32{}
	left.Store(int32(share))
	mbs := make(chan liveseam.Mailbox, streams)
	isl, _ := liveseam.IslandsOf(m)
	isl.SetLiveHooks(&liveseam.Hooks{Admit: func(_ context.Context, _ url.Values, mb liveseam.Mailbox) (liveseam.Conn, string) {
		mb.Join(map[string]uint64{"a": 1})
		mbs <- mb
		return budgetConn{left}, `{"ready":1,"denied":[],"skipped":[]}`
	}})
	server := httptest.NewServer(http.HandlerFunc(m.ServeSSE))
	t.Cleanup(server.Close)
	logs := make([]*streamtest.Tail, streams)
	for i := range logs {
		resp, cancel := openStream(t, server.URL+"?session=s"+strconv.Itoa(i))
		t.Cleanup(func() { _ = resp.Body.Close() })
		t.Cleanup(cancel)
		logs[i] = streamtest.Read(resp.Body)
	}
	every := func(frame string) func() bool {
		return func() bool {
			for _, l := range logs {
				if !l.Has(frame) {
					return false
				}
			}
			return true
		}
	}
	waitFor(t, 5*time.Second, "every ready frame", every(`"ready":1`))
	all := make([]liveseam.Mailbox, streams)
	for i := range all {
		all[i] = <-mbs
		all[i].Check(nil, liveseam.ThenReset)
	}
	waitFor(t, 2*time.Second, "every reset frame", every(`{"r":1}`))
	return logs, all, every
}

func TestStreamCapRejectsPerSessionOverflow(t *testing.T) {
	mgr := NewManager(WithStreamCaps(2, 0))
	_, c1, _ := mgr.ConnectSession("sess", "")
	defer c1()
	_, c2, _ := mgr.ConnectSession("sess", "")
	defer c2()
	if ch, _, err := mgr.ConnectSession("sess", ""); err != ErrSessionStreamLimit || ch != nil {
		t.Fatalf("3rd stream: ch=%v err=%v, want nil/ErrSessionStreamLimit", ch, err)
	}
	mgr.mu.RLock()
	n := len(mgr.streams["sess"].subs)
	mgr.mu.RUnlock()
	if n != 2 {
		t.Fatalf("reject-not-evict: %d surviving streams, want 2", n)
	}
}

func TestStreamCapRejectsGlobalOverflow(t *testing.T) {
	mgr := NewManager(WithStreamCaps(0, 2))
	_, c1, _ := mgr.ConnectSession("a", "")
	defer c1()
	_, c2, _ := mgr.ConnectSession("b", "")
	defer c2()
	if ch, _, err := mgr.ConnectSession("c", ""); err != ErrGlobalStreamLimit || ch != nil {
		t.Fatalf("3rd stream: ch=%v err=%v, want nil/ErrGlobalStreamLimit", ch, err)
	}
}

func TestStreamCapCancelReleasesSlot(t *testing.T) {
	mgr := NewManager(WithStreamCaps(1, 0))
	_, c1, _ := mgr.ConnectSession("sess", "")
	if _, _, err := mgr.ConnectSession("sess", ""); err == nil {
		t.Fatal("2nd stream should be refused")
	}
	c1()
	ch, c2, err := mgr.ConnectSession("sess", "")
	if err != nil || ch == nil {
		t.Fatalf("after release: ch=%v err=%v", ch, err)
	}
	c2()
}

func TestSSEStreamCapReturnsClearStatus(t *testing.T) {
	mgr := NewManager(WithStreamCaps(1, 0))
	_, occ, _ := mgr.ConnectSession("sess", "")
	defer occ()
	rec := httptest.NewRecorder()
	mgr.ServeSSEWithPresence(rec, httptest.NewRequest(http.MethodGet, "/__gofastr/sse?session=sess", nil), PresenceIdentity{}, PresenceTopics{})
	if rec.Code != http.StatusTooManyRequests || rec.Body.String() == "" {
		t.Fatalf("status=%d body=%q, want 429 with body", rec.Code, rec.Body.String())
	}
}

func TestStreamBoundRestoresDefaultSubHeartbeat(t *testing.T) {
	for _, tc := range []struct {
		name  string
		opts  []ManagerOption
		check func(*Manager) bool
	}{
		{"bound below heartbeat", []ManagerOption{WithSSEHeartbeat(DefaultSSEHeartbeat), WithSSEStreamBound(time.Second)}, func(m *Manager) bool { return m.sseStreamBound == DefaultSSEStreamBound }},
		{"bound equals heartbeat", []ManagerOption{WithSSEHeartbeat(DefaultSSEHeartbeat), WithSSEStreamBound(DefaultSSEHeartbeat)}, func(m *Manager) bool { return m.sseStreamBound == DefaultSSEStreamBound }},
		{"sub-ns bound", []ManagerOption{WithSSEStreamBound(time.Nanosecond)}, func(m *Manager) bool { return m.sseStreamBound == DefaultSSEStreamBound }},
		{"heartbeat raised above bound", []ManagerOption{WithSSEStreamBound(30 * time.Second), WithSSEHeartbeat(time.Hour)}, func(m *Manager) bool { return m.sseStreamBound > m.sseHeartbeat }},
	} {
		m := NewManager(tc.opts...)
		if !tc.check(m) {
			t.Errorf("SECURITY: [island] %s: heartbeat=%v bound=%v", tc.name, m.sseHeartbeat, m.sseStreamBound)
		}
	}
}

func TestPeerCapRefusesOneClient(t *testing.T) {
	mgr := NewManager(WithStreamCaps(0, 0), WithPeerStreamCap(2))
	_, c1, _ := mgr.ConnectSession("a", "ip:203.0.113.7")
	_, c2, _ := mgr.ConnectSession("b", "ip:203.0.113.7")
	defer c2()
	if ch, _, err := mgr.ConnectSession("c", "ip:203.0.113.7"); err != ErrPeerStreamLimit || ch != nil {
		t.Fatalf("3rd stream: ch=%v err=%v", ch, err)
	}
	_, other, err := mgr.ConnectSession("d", "ip:198.51.100.1")
	if err != nil {
		t.Fatalf("other client refused: %v", err)
	}
	defer other()
	c1()
	_, c3, err := mgr.ConnectSession("c", "ip:203.0.113.7")
	if err != nil {
		t.Fatalf("released slot not reusable: %v", err)
	}
	c3()
	mgr.mu.RLock()
	left := mgr.peerSubs["ip:203.0.113.7"]
	mgr.mu.RUnlock()
	if left != 1 {
		t.Fatalf("peer count = %d, want 1", left)
	}
}

func TestRefusedConnectTakesNoPeerSlot(t *testing.T) {
	mgr := NewManager(WithStreamCaps(1, 0), WithPeerStreamCap(4))
	_, c1, _ := mgr.ConnectSession("a", "ip:203.0.113.7")
	if _, _, err := mgr.ConnectSession("a", "ip:203.0.113.7"); err != ErrSessionStreamLimit {
		t.Fatalf("second stream: %v, want ErrSessionStreamLimit", err)
	}
	c1()
	mgr.mu.RLock()
	_, kept := mgr.peerSubs["ip:203.0.113.7"]
	mgr.mu.RUnlock()
	if kept {
		t.Fatal("client with no live stream still has peer entry")
	}
}

func TestSubscribeHasNoPeer(t *testing.T) {
	mgr := NewManager(WithStreamCaps(0, 0), WithPeerStreamCap(1))
	_, c1 := mgr.Subscribe("a")
	defer c1()
	second, c2 := mgr.Subscribe("b")
	defer c2()
	mgr.PushUpdate(IslandUpdate{IslandID: "x"}, "b")
	if _, open := <-second; !open {
		t.Fatal("second server subscription refused by peer cap")
	}
	if _, _, err := mgr.ConnectSession("c", "ip:203.0.113.7"); err != nil {
		t.Fatalf("server subscriptions counted against client: %v", err)
	}
}

func clientKeyReq(remote, xff string) *http.Request {
	r := httptest.NewRequest(http.MethodGet, "/__gofastr/sse?session=s", nil)
	r.RemoteAddr = remote
	if xff != "" {
		r.Header.Set("X-Forwarded-For", xff)
	}
	return r
}

func TestClientKey(t *testing.T) {
	plain, proxied := NewManager(), NewManager(WithTrustedProxies("10.0.0.0/8"))
	other, blank := NewManager(WithTrustedProxies("192.168.0.0/16")), NewManager(WithTrustedProxies("", " "))
	viaApp := func(remote, xff string) *http.Request {
		r := clientKeyReq(remote, xff)
		return r.WithContext(clientip.WithTrusted(r.Context(), clientip.ParseProxies([]string{"10.0.0.0/8"})))
	}
	for _, tc := range []struct {
		name string
		m    *Manager
		a, b *http.Request
		same bool
	}{
		{"port", plain, clientKeyReq("203.0.113.7:1", ""), clientKeyReq("203.0.113.7:2", ""), true},
		{"address", plain, clientKeyReq("203.0.113.7:1", ""), clientKeyReq("203.0.113.8:1", ""), false},
		{"ipv6 /64", plain, clientKeyReq("[2001:db8::1]:1", ""), clientKeyReq("[2001:db8::ffff]:1", ""), true},
		{"ipv6 other /64", plain, clientKeyReq("[2001:db8::1]:1", ""), clientKeyReq("[2001:db8:0:1::1]:1", ""), false},
		{"v4-mapped", plain, clientKeyReq("203.0.113.7:1", ""), clientKeyReq("[::ffff:203.0.113.7]:1", ""), true},
		{"xff untrusted", plain, clientKeyReq("10.0.0.1:1", "198.51.100.1"), clientKeyReq("10.0.0.1:1", "198.51.100.2"), true},
		{"xff trusted", proxied, clientKeyReq("10.0.0.1:1", "198.51.100.1"), clientKeyReq("10.0.0.1:1", "198.51.100.2"), false},
		{"xff outside list", proxied, clientKeyReq("203.0.113.7:1", "198.51.100.1"), clientKeyReq("203.0.113.7:1", "198.51.100.2"), true},
		{"xff names peer", proxied, clientKeyReq("10.0.0.1:1", "198.51.100.1"), clientKeyReq("198.51.100.1:9", ""), true},
		{"xff via App", plain, viaApp("10.0.0.1:1", "198.51.100.1"), viaApp("10.0.0.1:1", "198.51.100.2"), false},
		{"xff outside App", plain, viaApp("203.0.113.7:1", "198.51.100.1"), viaApp("203.0.113.7:1", "198.51.100.2"), true},
		{"manager replaces App", other, viaApp("10.0.0.1:1", "198.51.100.1"), viaApp("10.0.0.1:1", "198.51.100.2"), true},
		{"blank falls back to App", blank, viaApp("10.0.0.1:1", "198.51.100.1"), viaApp("10.0.0.1:1", "198.51.100.2"), false},
	} {
		ka, kb := tc.m.ClientKey(tc.a, PresenceIdentity{}), tc.m.ClientKey(tc.b, PresenceIdentity{})
		if (ka == kb) != tc.same {
			t.Errorf("%s: ka=%q kb=%q want same=%v", tc.name, ka, kb, tc.same)
		}
	}
	user := PresenceIdentity{UserID: "u1"}
	if plain.ClientKey(clientKeyReq("203.0.113.7:1", ""), user) != plain.ClientKey(clientKeyReq("198.51.100.1:1", ""), user) {
		t.Error("signed-in user keys differed across addresses")
	}
	if plain.ClientKey(clientKeyReq("203.0.113.7:1", ""), user) == plain.ClientKey(clientKeyReq("203.0.113.7:1", ""), PresenceIdentity{}) {
		t.Error("signed-in user shared anonymous key")
	}
}

func TestSSEPeerCapAnswers429(t *testing.T) {
	mgr := NewManager(WithPeerStreamCap(1))
	r := clientKeyReq("203.0.113.7:4711", "")
	_, held, err := mgr.ConnectSession("first", mgr.ClientKey(r, PresenceIdentity{}))
	if err != nil {
		t.Fatal(err)
	}
	defer held()
	rec := httptest.NewRecorder()
	mgr.ServeSSEWithPresence(rec, r, PresenceIdentity{}, PresenceTopics{})
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("got %d Retry-After=%q, want 429", rec.Code, rec.Header().Get("Retry-After"))
	}
}

func TestDefaultPeerCap(t *testing.T) {
	if got := NewManager().caps.perPeer; got != DefaultStreamsPerPeer || got <= 0 || got >= DefaultGlobalStreams {
		t.Fatalf("default per-client cap = %d", got)
	}
}

func TestPeerCapHintsAtAnUnlistedProxy(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	refuse := func(m *Manager, remote string) {
		r := clientKeyReq(remote, "")
		_, held, err := m.ConnectSession("a", m.ClientKey(r, PresenceIdentity{}))
		if err != nil {
			t.Fatal(err)
		}
		defer held()
		m.ServeSSEWithPresence(httptest.NewRecorder(), r, PresenceIdentity{}, PresenceTopics{})
	}
	refuse(NewManager(WithPeerStreamCap(1)), "203.0.113.7:1")
	refuse(NewManager(WithPeerStreamCap(1), WithTrustedProxies("192.0.2.1")), "10.0.0.1:1")
	if buf.Len() != 0 {
		t.Fatalf("unexpected log: %s", buf.String())
	}
	m := NewManager(WithPeerStreamCap(1))
	refuse(m, "10.0.0.1:1")
	refuse(m, "10.0.0.1:2")
	if n := strings.Count(buf.String(), "WithTrustedProxies"); n != 1 {
		t.Fatalf("hint logged %d times, want 1: %s", n, buf.String())
	}
}

func TestIslandStreamClosesOnRevocation(t *testing.T) {
	mgr := NewManager()
	var revoked atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := handler.WithPrincipalCheck(r.Context(), func(c context.Context) (context.Context, bool) { return c, !revoked.Load() })
		mgr.ServeSSE(w, r.WithContext(ctx))
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"?session=s-rev", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	mgr.PushUpdate(IslandUpdate{IslandID: "i", HTML: "<p>before-revoke</p>"}, "s-rev")
	br := bufio.NewReader(resp.Body)
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			t.Fatalf("stream ended before pre-revocation update: %v", err)
		}
		if strings.Contains(line, "before-revoke") {
			break
		}
	}
	revoked.Store(true)
	mgr.PushUpdate(IslandUpdate{IslandID: "i", HTML: "<p>after-revoke-secret</p>"}, "s-rev")
	rest, err := io.ReadAll(br)
	if ctx.Err() != nil {
		t.Fatalf("SECURITY: stream still open after revocation (%v)", err)
	}
	if strings.Contains(string(rest), "after-revoke-secret") {
		t.Fatalf("SECURITY: delivered update after revocation: %q", rest)
	}
}

func TestSSEStreamOutlivesRequestDeadline(t *testing.T) {
	mgr := NewManager(WithSSEHeartbeat(100*time.Millisecond), WithSSEStreamBound(time.Second))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 100*time.Millisecond)
		defer cancel()
		mgr.ServeSSE(w, r.WithContext(ctx))
	}))
	defer server.Close()
	resp, cancel := openStream(t, server.URL+"?session=deadline")
	defer cancel()
	defer resp.Body.Close()
	time.Sleep(300 * time.Millisecond)
	mgr.PushUpdate(IslandUpdate{IslandID: "after-deadline", HTML: "<p>survived</p>"}, "deadline")
	body, err := readSSEAsync(t, resp.Body, 3*time.Second, func(s string) bool { return strings.Contains(s, "after-deadline") })
	if !strings.Contains(body, "after-deadline") {
		t.Fatalf("did not deliver post-deadline update: body=%q err=%v", body, err)
	}
}

func TestSSEHeartbeatKeepsIdleStreamAlive(t *testing.T) {
	mgr := NewManager(WithSSEHeartbeat(50*time.Millisecond), WithSSEStreamBound(30*time.Second))
	server := httptest.NewServer(http.HandlerFunc(mgr.ServeSSE))
	defer server.Close()
	resp, cancel := openStream(t, server.URL+"?session=heartbeat")
	defer cancel()
	defer resp.Body.Close()
	body, _ := readSSEAsync(t, resp.Body, 2*time.Second, func(s string) bool { return strings.Contains(s, "ping") })
	if !strings.Contains(body, "ping") {
		t.Fatalf("no heartbeat ping; body=%q", body)
	}
}

func TestSSEStreamBoundReclaimsStream(t *testing.T) {
	mgr := NewManager(WithSSEHeartbeat(50*time.Millisecond), WithSSEStreamBound(150*time.Millisecond))
	server := httptest.NewServer(http.HandlerFunc(mgr.ServeSSE))
	defer server.Close()
	resp, cancel := openStream(t, server.URL+"?session=bound")
	defer cancel()
	defer resp.Body.Close()
	if _, err := readSSEAsync(t, resp.Body, 2*time.Second, nil); err == nil {
		t.Fatal("expected EOF when bound closed stream")
	}
}

func TestSSEStreamClosesOnClientDisconnect(t *testing.T) {
	mgr := NewManager(WithSSEHeartbeat(50*time.Millisecond), WithSSEStreamBound(30*time.Second))
	server := httptest.NewServer(http.HandlerFunc(mgr.ServeSSE))
	defer server.Close()
	resp, cancel := openStream(t, server.URL+"?session=disconnect")
	defer resp.Body.Close()
	time.Sleep(100 * time.Millisecond)
	cancel()
	_, _ = readSSEAsync(t, resp.Body, 2*time.Second, nil)
}

func TestSSEStreamBoundReclaimsNoGoroutineLeak(t *testing.T) {
	mgr := NewManager(WithSSEHeartbeat(20*time.Millisecond), WithSSEStreamBound(80*time.Millisecond))
	server := httptest.NewServer(http.HandlerFunc(mgr.ServeSSE))
	defer server.Close()
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	baseline := runtime.NumGoroutine()
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+"?session=noleak", nil)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := readSSE(t, resp.Body, nil); err == nil {
		resp.Body.Close()
		t.Fatal("expected bound to close stream")
	}
	resp.Body.Close()
	waitFor(t, 3*time.Second, "watcher goroutine unwinds", func() bool {
		runtime.Gosched()
		return runtime.NumGoroutine() <= baseline
	})
}

func TestStreamSendsReadyFirstAndClosesItsConn(t *testing.T) {
	mgr := NewManager()
	conn := &fakeConn{}
	installHooks(t, mgr, conn)
	server := httptest.NewServer(http.HandlerFunc(mgr.ServeSSE))
	defer server.Close()
	resp, cancel := openStream(t, server.URL+"?session=s1")
	defer resp.Body.Close()
	out, err := readSSE(t, resp.Body, func(s string) bool { return strings.Contains(s, `"ready":1`) })
	if err != nil || !strings.Contains(out, "id: 1\nevent: live\ndata: {\"ready\":1") {
		t.Fatalf("first frame not ready id 1: err=%v out=%s", err, out)
	}
	conn.mailbox().Bump(liveseam.Bump{Addr: "a", Gen: 1, Commit: "c1"})
	mgr.PushUpdate(IslandUpdate{IslandID: "i", HTML: "<p>i</p>"}, "s1")
	out, err = readSSE(t, resp.Body, func(s string) bool { return strings.Contains(s, `"island":"i"`) })
	if err != nil || !strings.Contains(out, `data: {"b":[{"k":"a","x":"c1"}]}`) {
		t.Fatalf("bump missing: err=%v out=%s", err, out)
	}
	for i, m := range frameIDs.FindAllStringSubmatch(out, -1) {
		if n, _ := strconv.Atoi(m[1]); n != i+2 {
			t.Fatalf("non-consecutive frame id %d at %d:\n%s", n, i, out)
		}
	}
	cancel()
	waitFor(t, 2*time.Second, "conn closed", func() bool { _, closed := conn.state(); return closed == 1 })
}

func TestStreamRefusesAMalformedLiveQuery(t *testing.T) {
	mgr := NewManager()
	admits := installHooks(t, mgr, &fakeConn{})
	server := httptest.NewServer(http.HandlerFunc(mgr.ServeSSE))
	defer server.Close()
	resp, cancel := openStream(t, server.URL+"?session=s1&bad=1")
	defer cancel()
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest || len(mgr.sessionMailboxes("s1")) != 0 || *admits != 0 {
		t.Fatalf("status=%d seats=%d admits=%d", resp.StatusCode, len(mgr.sessionMailboxes("s1")), *admits)
	}
}

func TestStreamWithoutHooksSendsNoLiveFrame(t *testing.T) {
	mgr := NewManager()
	server := httptest.NewServer(http.HandlerFunc(mgr.ServeSSE))
	defer server.Close()
	resp, cancel := openStream(t, server.URL+"?session=s1")
	defer cancel()
	defer resp.Body.Close()
	waitForStreams(t, mgr, "s1", 1)
	mgr.PushUpdate(IslandUpdate{IslandID: "a", HTML: "x"}, "s1")
	out, err := readSSE(t, resp.Body, func(s string) bool { return strings.Contains(s, "event: island") })
	if err != nil || strings.Contains(out, "event: live") || !strings.Contains(out, "id: 1\nevent: island") {
		t.Fatalf("unexpected frames: err=%v\n%s", err, out)
	}
}

func TestStreamRecheckRunsOffTheWriter(t *testing.T) {
	mgr := NewManager()
	conn := &fakeConn{release: make(chan bool)}
	installHooks(t, mgr, conn)
	server := httptest.NewServer(http.HandlerFunc(mgr.ServeSSE))
	defer server.Close()
	resp, cancel := openStream(t, server.URL+"?session=s1")
	defer cancel()
	defer resp.Body.Close()
	if _, err := readSSE(t, resp.Body, func(s string) bool { return strings.Contains(s, `"ready":1`) }); err != nil {
		t.Fatal(err)
	}
	conn.mailbox().Bump(liveseam.Bump{Addr: "a", Gen: 1, Commit: "c1", Check: true})
	waitFor(t, 2*time.Second, "recheck starts", func() bool { n, _ := conn.state(); return n == 1 })
	mgr.PushUpdate(IslandUpdate{IslandID: "i", HTML: "x"}, "s1")
	out, err := readSSE(t, resp.Body, func(s string) bool { return strings.Contains(s, `"island":"i"`) })
	if err != nil || strings.Contains(out, `"c1"`) {
		t.Fatalf("held bump leaked or error: err=%v out=%s", err, out)
	}
	conn.release <- true
	if _, err := readSSE(t, resp.Body, func(s string) bool { return strings.Contains(s, `"c1"`) }); err != nil {
		t.Fatalf("held bump never sent: %v", err)
	}
	conn.mu.Lock()
	got := conn.rechecks[0]
	conn.mu.Unlock()
	if len(got) != 1 || got[0] != "a" {
		t.Fatalf("recheck addrs = %v, want [a]", got)
	}
}

func TestSlowStreamKeepsTheNewestIsland(t *testing.T) {
	m := NewManager()
	ch, cancel := m.Subscribe("s")
	defer cancel()
	for i := range 500 {
		m.PushUpdate(IslandUpdate{IslandID: "counter", HTML: strconv.Itoa(i)}, "s")
	}
	var last string
	deadline := time.After(2 * time.Second)
	for last != "499" {
		select {
		case u := <-ch:
			last = u.HTML
		case <-deadline:
			t.Fatalf("newest HTML never arrived; last=%q", last)
		}
	}
	if m.DroppedUpdates() != 0 {
		t.Fatalf("DroppedUpdates = %d", m.DroppedUpdates())
	}
}

func TestIslandPushCutsThePacedBump(t *testing.T) {
	mgr := NewManager()
	conn := &fakeConn{}
	installHooks(t, mgr, conn)
	isl, _ := liveseam.IslandsOf(mgr)
	isl.SetStaleWindow(5*time.Second, 5*time.Second)
	server := httptest.NewServer(http.HandlerFunc(mgr.ServeSSE))
	defer server.Close()
	resp, cancel := openStream(t, server.URL+"?session=s1")
	defer cancel()
	defer resp.Body.Close()
	if _, err := readSSE(t, resp.Body, func(s string) bool { return strings.Contains(s, `"ready":1`) }); err != nil {
		t.Fatal(err)
	}
	mb := conn.mailbox()
	mb.Bump(liveseam.Bump{Addr: "a", Gen: 1, Commit: "c1"})
	if _, err := readSSE(t, resp.Body, func(s string) bool { return strings.Contains(s, `"c1"`) }); err != nil {
		t.Fatal(err)
	}
	mb.Bump(liveseam.Bump{Addr: "a", Gen: 1, Commit: "c2"})
	time.Sleep(50 * time.Millisecond)
	start := time.Now()
	mgr.PushUpdate(IslandUpdate{IslandID: "i", HTML: "x"}, "s1")
	out, err := readSSE(t, resp.Body, func(s string) bool { return strings.Contains(s, `"island":"i"`) })
	if err != nil || time.Since(start) > 2*time.Second || !strings.Contains(out, `"c2"`) {
		t.Fatalf("err=%v took=%v out=%s", err, time.Since(start), out)
	}
}

func TestSubscribeCancelLeaksNoGoroutine(t *testing.T) {
	m := NewManager()
	before := runtime.NumGoroutine()
	for range 50 {
		_, cancel := m.Subscribe("s")
		m.PushUpdate(IslandUpdate{IslandID: "a", HTML: "x"}, "s")
		cancel()
	}
	waitFor(t, 2*time.Second, "goroutines settle", func() bool { return runtime.NumGoroutine() <= before+2 })
}

func TestRecheckIsBoundedAndRecovered(t *testing.T) {
	req, cancel := context.WithCancel(context.Background())
	cancel()
	bounded := &recheckConn{fn: func(ctx context.Context) bool {
		d, ok := ctx.Deadline()
		return ok && ctx.Err() == nil && time.Until(d) <= liveRecheckBound
	}}
	if runRecheck(req, bounded, nil, false) != checkDone {
		t.Fatal("check lacked live bounded context")
	}
	if runRecheck(context.Background(), &recheckConn{fn: func(context.Context) bool { panic("boom") }}, nil, false) != checkFailed {
		t.Fatal("panicking check kept stream")
	}
}

func TestLiveJoinsPastTheClientRateAreRefused(t *testing.T) {
	m := NewManager()
	isl, _ := liveseam.IslandsOf(m)
	var mu sync.Mutex
	var charged []string
	admitted := false
	isl.SetLiveHooks(&liveseam.Hooks{
		Limit: func(client string, _ url.Values) error {
			mu.Lock()
			defer mu.Unlock()
			charged = append(charged, client)
			return errors.New("past the rate")
		},
		Admit: func(context.Context, url.Values, liveseam.Mailbox) (liveseam.Conn, string) {
			mu.Lock()
			defer mu.Unlock()
			admitted = true
			return nil, ""
		},
	})
	server := httptest.NewServer(http.HandlerFunc(m.ServeSSE))
	t.Cleanup(server.Close)
	resp, cancel := openStream(t, server.URL+"?session=s1")
	defer cancel()
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusTooManyRequests || resp.Header.Get("Retry-After") == "" {
		t.Fatalf("status=%d Retry-After=%q, want 429", resp.StatusCode, resp.Header.Get("Retry-After"))
	}
	mu.Lock()
	defer mu.Unlock()
	if admitted || len(charged) != 1 || charged[0] != "ip:127.0.0.1" {
		t.Fatalf("admitted=%v charged=%v", admitted, charged)
	}
}

func TestPeriodicCheckRunsBesideABusyEachChangeAddress(t *testing.T) {
	m := NewManager()
	m.recheckEvery, m.recheckSoon = 300*time.Millisecond, 100*time.Millisecond
	conn := &scriptedConn{delay: 5 * time.Millisecond}
	_, mb := serveJoined(t, m, conn)
	busy(t, mb)
	waitFor(t, 3*time.Second, "two periodic checks", func() bool { return len(conn.fullRuns()) >= 2 })
}

func TestDeferredResetRetriesBesideABusyEachChangeAddress(t *testing.T) {
	m := NewManager()
	m.recheckEvery, m.recheckSoon = time.Hour, 100*time.Millisecond
	conn := &scriptedConn{delay: 5 * time.Millisecond}
	conn.putOff.Store(1)
	log, mb := serveJoined(t, m, conn)
	mb.Check(nil, liveseam.ThenReset)
	waitFor(t, 2*time.Second, "reset check", func() bool { return len(conn.fullRuns()) == 1 })
	busy(t, mb)
	waitFor(t, 3*time.Second, "put-off retry", func() bool { return len(conn.fullRuns()) >= 2 })
	runs := conn.fullRuns()
	if !log.Has(`{"r":1}`) || len(runs) < 2 || !runs[0].tick || runs[1].at.Sub(runs[0].at) < 80*time.Millisecond {
		t.Fatalf("reset/retry mismatch: runs=%+v", runs)
	}
}

func TestEachChangeBurstDeliversWhileItLasts(t *testing.T) {
	m := NewManager()
	log, mb := serveJoined(t, m, &scriptedConn{delay: 50 * time.Millisecond})
	var ended atomic.Bool
	stop := make(chan struct{})
	timer := time.AfterFunc(1500*time.Millisecond, func() { ended.Store(true); close(stop) })
	t.Cleanup(func() {
		if timer.Stop() {
			close(stop)
		}
	})
	go produce(mb, "a", 1, 10*time.Millisecond, stop)
	waitFor(t, 4*time.Second, "delivery of a", func() bool { return log.Has(`"k":"a"`) })
	if ended.Load() {
		t.Fatal("delivery waited until writes stopped")
	}
}

func TestIdentityCheckPanicClosesTheStream(t *testing.T) {
	if admittedAs(&panickyConn{}, context.Background()) {
		t.Fatal("panicking identity check admitted stream")
	}
	log, mb := serveJoined(t, NewManager(), &panickyConn{})
	mb.Bump(liveseam.Bump{Addr: "a", Gen: 1, Commit: "c1"})
	waitFor(t, 2*time.Second, "stream closes", log.Done)
	if log.Has(`"c1"`) {
		t.Fatal("bump went out despite identity check panic")
	}
}

func TestEveryStreamGetsItsResetPastTheBudget(t *testing.T) {
	const streams, share = 40, 8
	logs, all, every := openBudgetedStreams(t, streams, share)
	for _, mb := range all {
		mb.Bump(liveseam.Bump{Addr: "a", Gen: 1, Commit: "p1", Prev: "1", Rev: "2", Patch: []byte(`{}`)})
		mb.Bump(liveseam.Bump{Addr: "a", Gen: 1, Commit: "c1", Tags: []string{"t"}})
	}
	waitFor(t, 2*time.Second, "every bump", every(`"c1"`))
	patched := 0
	for _, l := range logs {
		if l.Has(`"pv"`) {
			patched++
		}
	}
	if patched > share {
		t.Fatalf("%d streams got patch, want <= %d", patched, share)
	}
}

func TestPutOffStreamGetsEachValueWithoutItsData(t *testing.T) {
	const streams, share = 40, 8
	logs, all, every := openBudgetedStreams(t, streams, share)
	for _, mb := range all {
		secretPatch(mb, "p1")
	}
	waitFor(t, 2*time.Second, "value on every stream", every(`"x":"p1"`))
	patched := 0
	for i, l := range logs {
		switch {
		case l.Has(`"secret"`):
			patched++
		case !l.Has(`"x":"p1","r":[],"q":1`):
			t.Fatalf("stream %d got neither patch nor quiet bump", i)
		}
	}
	if patched > share {
		t.Fatalf("%d streams got patch data, want <= %d", patched, share)
	}
}

func TestRecheckPanicClosesWithoutHeldWork(t *testing.T) {
	log, mb := serveJoined(t, NewManager(), &panicConn{})
	mb.Bump(liveseam.Bump{Addr: "a", Gen: 1, Commit: "held", Tags: []string{"t"}, Check: true})
	waitFor(t, 2*time.Second, "stream closes", log.Done)
	if log.Has(`"held"`) {
		t.Fatal("held bump leaked on recheck panic")
	}
}

func TestTenantsWithOneUserIDDoNotShareTheAdmissionRate(t *testing.T) {
	m := NewManager()
	isl, _ := liveseam.IslandsOf(m)
	var mu sync.Mutex
	charged := map[string]bool{}
	isl.SetLiveHooks(&liveseam.Hooks{Limit: func(client string, _ url.Values) error {
		mu.Lock()
		defer mu.Unlock()
		if charged[client] {
			return errors.New("past the rate")
		}
		charged[client] = true
		return nil
	}})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		m.ServeSSEWithPresence(w, r.WithContext(handler.SetTenantID(r.Context(), q.Get("tenant"))), PresenceIdentity{UserID: q.Get("user")}, PresenceTopics{})
	}))
	t.Cleanup(server.Close)
	status := func(session, tnt, user string) int {
		resp, cancel := openStream(t, server.URL+"?session="+session+"&tenant="+tnt+"&user="+user)
		t.Cleanup(cancel)
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	if status("s1", "t1", "1") != http.StatusOK || status("s2", "t2", "1") != http.StatusOK || status("s3", "t1", "1") != http.StatusTooManyRequests {
		t.Fatal("tenant admission rate isolation failed")
	}
	r := httptest.NewRequest(http.MethodGet, "/__gofastr/sse?session=s", nil)
	if m.ClientKey(r.WithContext(handler.SetTenantID(r.Context(), "t1")), PresenceIdentity{}) != m.ClientKey(r.WithContext(handler.SetTenantID(r.Context(), "t2")), PresenceIdentity{}) {
		t.Fatal("anonymous address got distinct keys across tenants")
	}
}

func TestStreamClosesWhenItsTenantMoves(t *testing.T) {
	m := NewManager()
	var tnt atomic.Value
	tnt.Store("t1")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := handler.AddPrincipalCheck(handler.SetTenantID(r.Context(), "t1"), func(c context.Context) (context.Context, bool) {
			return handler.SetTenantID(c, tnt.Load().(string)), true
		})
		m.ServeSSEWithPresence(w, r.WithContext(ctx), PresenceIdentity{UserID: "u1"}, PresenceTopics{})
	}))
	t.Cleanup(server.Close)
	resp, cancel := openStream(t, server.URL+"?session=s1")
	t.Cleanup(cancel)
	t.Cleanup(func() { _ = resp.Body.Close() })
	log := streamtest.Read(resp.Body)
	waitForStreams(t, m, "s1", 1)
	m.PushUpdate(IslandUpdate{IslandID: "i", HTML: "before"}, "s1")
	waitFor(t, 2*time.Second, "first update", func() bool { return log.Has("before") })
	tnt.Store("t2")
	m.PushUpdate(IslandUpdate{IslandID: "i", HTML: "after"}, "s1")
	waitFor(t, 2*time.Second, "stream closes", log.Done)
	if log.Has("after") {
		t.Fatal("stream sent frame after tenant moved")
	}
}

func TestUnansweredCheckRetriesOutsideASpentBudget(t *testing.T) {
	m := NewManager()
	m.recheckEvery, m.recheckSoon = time.Hour, 50*time.Millisecond
	conn := &outageConn{}
	log, mb := serveJoined(t, m, conn)
	mb.Bump(liveseam.Bump{Addr: "a", Gen: 1, Commit: "c1", Prev: "1", Rev: "2", Patch: []byte(`{"secret":1}`), Check: true})
	waitFor(t, 2*time.Second, "retried join", func() bool { joins, _ := conn.counts(); return joins >= 2 })
	waitFor(t, 2*time.Second, "held patch delivered", func() bool { return log.Has(`"secret"`) })
	if _, budget := conn.counts(); budget != 0 {
		t.Fatalf("explicit retry used spent budget %d times", budget)
	}
}

func TestStreamNewFailureCanOnlyAdvanceRetry(t *testing.T) {
	for _, tc := range []struct {
		name, addr                string
		failures                  int
		elapsed, earliest, latest time.Duration
	}{
		{"new address shortens a long wait", "b", 4, time.Second, 5500 * time.Millisecond, 6500 * time.Millisecond},
		{"same address keeps its backoff", "a", 4, time.Second, 54 * time.Second, 66 * time.Second},
		{"new address cannot postpone an earlier retry", "b", 1, 8 * time.Second, 9 * time.Second, 11 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				got := sharedRetryDelay(t, tc.addr, tc.failures, tc.elapsed)
				if got < tc.earliest || got > tc.latest {
					t.Fatalf("retry after %v, want %v..%v", got, tc.earliest, tc.latest)
				}
			})
		})
	}
}

func sharedRetryDelay(t *testing.T, addr string, failures int, elapsed time.Duration) time.Duration {
	t.Helper()
	mb := newMailbox(time.Now, 0, 0, &atomic.Int64{})
	mb.Join(joined("a", "b"))
	s := &sseStream{m: &Manager{recheckSoon: liveRecheckSoon}, mb: mb}
	retry := time.NewTimer(time.Hour)
	defer retry.Stop()
	fail := func() {
		t.Helper()
		if c := mb.startCheck(); c == nil || c.tick {
			t.Fatalf("check %+v, want explicit", c)
		}
		s.checkEnded(checkPutOff, nil, retry, nil)
	}
	mb.Check([]string{"a"}, liveseam.ThenNothing)
	for range failures {
		fail()
		<-retry.C
		s.retryDue()
	}
	start := time.Now()
	fail()
	time.Sleep(elapsed)
	mb.Check([]string{addr}, liveseam.ThenNothing)
	fail()
	delay := (<-retry.C).Sub(start)
	s.retryDue()
	if c := mb.startCheck(); c == nil || c.tick || !c.covers("a") || !c.covers(addr) {
		t.Fatalf("retry %+v, want both failures covered", c)
	}
	return delay
}
