package stream

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/DonaldMurillo/gofastr/core/fanout"
	"github.com/DonaldMurillo/gofastr/core/handler"
)

type closedSSEWriter struct{ header http.Header }

func (w *closedSSEWriter) Header() http.Header       { return w.header }
func (w *closedSSEWriter) WriteHeader(int)           {}
func (w *closedSSEWriter) Write([]byte) (int, error) { return 0, http.ErrHandlerTimeout }
func (w *closedSSEWriter) Flush()                    {}

type syncRecorder struct {
	mu  sync.Mutex
	rr  *httptest.ResponseRecorder
	buf strings.Builder
}

func (s *syncRecorder) Header() http.Header { return s.rr.Header() }
func (s *syncRecorder) WriteHeader(c int)   { s.rr.WriteHeader(c) }
func (s *syncRecorder) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.buf.Write(p)
	return len(p), nil
}
func (s *syncRecorder) Flush() {}
func (s *syncRecorder) snapshot() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.String()
}

type gatedSSEWriter struct {
	h       http.Header
	mu      sync.Mutex
	buf     bytes.Buffer
	gate    chan struct{}
	entered chan struct{}
	once    sync.Once
}

func (g *gatedSSEWriter) Header() http.Header { return g.h }
func (g *gatedSSEWriter) WriteHeader(int)     {}
func (g *gatedSSEWriter) Flush()              {}
func (g *gatedSSEWriter) Write(p []byte) (int, error) {
	g.once.Do(func() { close(g.entered) })
	<-g.gate
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.buf.Write(p)
}
func (g *gatedSSEWriter) body() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.buf.String()
}

func waitForSubscribers(t *testing.T, b *SSEBroker, want int) {
	t.Helper()
	for range 200 {
		if b.SubscriberCount() >= want {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %d subscribers (have %d)", want, b.SubscriberCount())
}

func waitUntil(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatal("condition never held within timeout")
}

func blockedFor(sub *subscriber, d time.Duration) bool {
	end := time.Now().Add(d)
	for time.Now().Before(end) {
		if len(sub.ch) < cap(sub.ch) {
			return false
		}
		time.Sleep(5 * time.Millisecond)
	}
	return true
}

func TestBrokerReleasesSubscriberOnOpeningFlushFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := NewSSEBroker(SSEBrokerConfig{HeartbeatInterval: -1})
		defer b.Close()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		rec := &chunkResponse{ResponseRecorder: httptest.NewRecorder(), flushErr: io.ErrClosedPipe}
		go b.Subscribe(rec, httptest.NewRequestWithContext(ctx, http.MethodGet, "/", nil))
		synctest.Wait()
		if n := b.SubscriberCount(); n != 0 {
			t.Fatalf("%d subscriptions remained after opening flush failed", n)
		}
	})
}

func TestSSEBrokerDefaultBuffer(t *testing.T) {
	if b := NewSSEBroker(SSEBrokerConfig{Topic: "test"}); b.defaultBuf != 64 {
		t.Errorf("defaultBuf = %d, want 64", b.defaultBuf)
	}
}

func TestSSEBrokerCustomBuffer(t *testing.T) {
	if b := NewSSEBroker(SSEBrokerConfig{Topic: "test", DefaultBuf: 128, MaxBuf: 512}); b.defaultBuf != 128 {
		t.Errorf("defaultBuf = %d, want 128", b.defaultBuf)
	}
}

func TestSSEBrokerPublishDeliversToSubscriber(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		broker := NewSSEBroker(SSEBrokerConfig{Topic: "test", DefaultBuf: 16})
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			broker.Subscribe(httptest.NewRecorder(), httptest.NewRequest("GET", "/events", nil).WithContext(ctx))
		}()
		synctest.Wait()
		broker.Publish("message", "hello")
		synctest.Wait()
		if broker.SubscriberCount() != 1 {
			t.Errorf("SubscriberCount = %d, want 1", broker.SubscriberCount())
		}
		cancel()
		<-done
	})
}

func TestSSEBrokerBufferParamFromQuery(t *testing.T) {
	for name, set := range map[string]func(*http.Request){
		"query":  func(r *http.Request) { r.URL.RawQuery = "buffer=256&subscriber_id=sub" },
		"header": func(r *http.Request) { r.URL.RawQuery = "subscriber_id=sub"; r.Header.Set("X-SSE-Buffer", "256") },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				broker := NewSSEBroker(SSEBrokerConfig{Topic: "test"})
				ctx, cancel := context.WithCancel(context.Background())
				r := httptest.NewRequest("GET", "/events", nil).WithContext(ctx)
				set(r)
				done := make(chan struct{})
				go func() { broker.Subscribe(httptest.NewRecorder(), r); close(done) }()
				synctest.Wait()
				broker.mu.RLock()
				sub := broker.subscribers["sub"]
				broker.mu.RUnlock()
				if sub == nil || cap(sub.ch) != 256 {
					t.Fatalf("sub=%v, want cap 256", sub)
				}
				cancel()
				<-done
			})
		})
	}
}

func TestSSEBrokerPublishToMultipleSubscribers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		broker := NewSSEBroker(SSEBrokerConfig{Topic: "test", DefaultBuf: 32})
		ctx, cancel := context.WithCancel(context.Background())
		for range 3 {
			go broker.Subscribe(httptest.NewRecorder(), httptest.NewRequest("GET", "/events", nil).WithContext(ctx))
		}
		synctest.Wait()
		if count := broker.SubscriberCount(); count != 3 {
			t.Errorf("SubscriberCount = %d, want 3", count)
		}
		broker.Publish("update", "payload")
		synctest.Wait()
		cancel()
	})
}

func TestSSEBrokerDropOnFullBuffer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		broker := NewSSEBroker(SSEBrokerConfig{Topic: "test", DefaultBuf: 2})
		ctx, cancel := context.WithCancel(context.Background())
		go broker.Subscribe(httptest.NewRecorder(), httptest.NewRequest("GET", "/events?buffer=2", nil).WithContext(ctx))
		synctest.Wait()
		for range 10 {
			broker.Publish("burst", strings.Repeat("x", 100))
		}
		cancel()
	})
}

func TestSSEBrokerBackpressureDropsOldestAndKeepsLatest(t *testing.T) {
	broker := NewSSEBroker(SSEBrokerConfig{Topic: "test", DefaultBuf: 3})
	sub := &subscriber{ch: make(chan sseEvent, 3), done: make(chan struct{})}
	broker.mu.Lock()
	broker.subscribers["slow"] = sub
	broker.mu.Unlock()
	for i := range 10 {
		broker.Publish("burst", "payload", fmt.Sprintf("%d", i))
	}
	var got []string
	for len(sub.ch) > 0 {
		got = append(got, (<-sub.ch).ID)
	}
	if want := []string{"7", "8", "9"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("retained %v, want %v", got, want)
	}
}

func TestSSEBrokerSlowBlockWaitsForBufferSpace(t *testing.T) {
	broker := NewSSEBroker(SSEBrokerConfig{Topic: "test", DefaultBuf: 2})
	sub := &subscriber{ch: make(chan sseEvent, 2), done: make(chan struct{}), slowMode: sseSlowBlock}
	broker.mu.Lock()
	broker.subscribers["block"] = sub
	broker.mu.Unlock()
	broker.Publish("burst", "payload", "0")
	broker.Publish("burst", "payload", "1")
	published := make(chan struct{})
	go func() {
		broker.Publish("burst", "payload", "2")
		close(published)
	}()
	select {
	case <-published:
		t.Fatal("slow=block publish returned before buffer space opened")
	case <-time.After(25 * time.Millisecond):
	}
	if got := (<-sub.ch).ID; got != "0" {
		t.Fatalf("first event = %q, want 0", got)
	}
	select {
	case <-published:
	case <-time.After(time.Second):
		t.Fatal("slow=block publish did not resume")
	}
	var got []string
	for len(sub.ch) > 0 {
		got = append(got, (<-sub.ch).ID)
	}
	if want := []string{"1", "2"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("retained %v, want %v", got, want)
	}
}

func TestSSEBrokerSlowBlockParsedFromRequest(t *testing.T) {
	opted := NewSSEBroker(SSEBrokerConfig{Topic: "t", AllowClientSlowMode: true})
	if got := opted.parseSlowMode(httptest.NewRequest("GET", "/events?slow=block", nil)); got != sseSlowBlock {
		t.Fatalf("query slow mode = %v, want block", got)
	}
	req := httptest.NewRequest("GET", "/events", nil)
	req.Header.Set("X-SSE-Slow", "block")
	if got := opted.parseSlowMode(req); got != sseSlowBlock {
		t.Fatalf("header slow mode = %v, want block", got)
	}
	if got := opted.parseSlowMode(httptest.NewRequest("GET", "/events", nil)); got != sseSlowDropOldest {
		t.Fatalf("default slow mode = %v, want drop-oldest", got)
	}
}

func TestSSESlowModeIgnoredWhenNotOptedIn(t *testing.T) {
	b := NewSSEBroker(SSEBrokerConfig{Topic: "t"})
	for _, target := range []string{"/events?slow=block", "/events"} {
		req := httptest.NewRequest("GET", target, nil)
		req.Header.Set("X-SSE-Slow", "block")
		if got := b.parseSlowMode(req); got != sseSlowDropOldest {
			t.Errorf("%s: got %v, want drop-oldest", target, got)
		}
	}
}

func TestSSEBrokerEventFilter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		broker := NewSSEBroker(SSEBrokerConfig{Topic: "test"})
		ctx, cancel := context.WithCancel(context.Background())
		w := httptest.NewRecorder()
		r := httptest.NewRequest("GET", "/events?event=alert", nil).WithContext(ctx)
		go func() {
			time.Sleep(50 * time.Millisecond)
			broker.Publish("info", "should-be-filtered")
			broker.Publish("alert", "should-pass")
		}()
		done := make(chan struct{})
		go func() { broker.Subscribe(w, r); close(done) }()
		time.Sleep(100 * time.Millisecond)
		synctest.Wait()
		body := w.Body.String()
		if strings.Contains(body, "should-be-filtered") || !strings.Contains(body, "should-pass") {
			t.Fatalf("unexpected filtered body: %q", body)
		}
		cancel()
		<-done
	})
}

func TestBrokerClosesRevokedStream(t *testing.T) {
	for _, tc := range []struct {
		name      string
		heartbeat time.Duration
		publish   bool
	}{
		{"on delivery", time.Hour, true},
		{"on heartbeat", 20 * time.Millisecond, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := NewSSEBroker(SSEBrokerConfig{Topic: "t", HeartbeatInterval: tc.heartbeat})
			defer b.Close()
			var revoked atomic.Bool
			ctx := handler.WithPrincipalCheck(t.Context(), func(c context.Context) (context.Context, bool) {
				return c, !revoked.Load()
			})
			done := make(chan struct{})
			go func() {
				b.Subscribe(httptest.NewRecorder(), httptest.NewRequest("GET", "/events", nil).WithContext(ctx))
				close(done)
			}()
			waitForSubscribers(t, b, 1)
			revoked.Store(true)
			if tc.publish {
				b.Publish("note", "secret")
			}
			select {
			case <-done:
			case <-time.After(3 * time.Second):
				t.Fatal("stream stayed open after principal revoked")
			}
		})
	}
}

func TestFanoutReceiveSurvivesBlockSubscriber(t *testing.T) {
	f := fanout.NewInProcess()
	brokerA := NewSSEBroker(SSEBrokerConfig{Topic: "t", Fanout: f})
	brokerB := NewSSEBroker(SSEBrokerConfig{Topic: "t", Fanout: f})
	defer brokerA.Close()
	defer brokerB.Close()
	blockSub := &subscriber{ch: make(chan sseEvent, 1), done: make(chan struct{}), slowMode: sseSlowBlock}
	healthySub := &subscriber{ch: make(chan sseEvent, 8), done: make(chan struct{}), slowMode: sseSlowDropOldest}
	brokerB.mu.Lock()
	brokerB.subscribers["block"] = blockSub
	brokerB.subscribers["healthy"] = healthySub
	brokerB.mu.Unlock()
	blockSub.ch <- sseEvent{Name: "msg", Data: "fill"}
	brokerA.Publish("msg", "marker")
	select {
	case evt := <-healthySub.ch:
		if evt.Data != "marker" {
			t.Fatalf("got %q, want marker", evt.Data)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("fanout receive wedged behind stalled block subscriber")
	}
}

func TestBlockSubDisconnectUnblocksLocalPublish(t *testing.T) {
	b := NewSSEBroker(SSEBrokerConfig{Topic: "t"})
	blockSub := &subscriber{ch: make(chan sseEvent, 1), done: make(chan struct{}), slowMode: sseSlowBlock}
	blockSub.ch <- sseEvent{Name: "msg", Data: "fill"}
	b.mu.Lock()
	b.subscribers["block"] = blockSub
	b.mu.Unlock()
	go func() {
		time.Sleep(50 * time.Millisecond)
		b.mu.Lock()
		if cur, ok := b.subscribers["block"]; ok && cur == blockSub {
			delete(b.subscribers, "block")
			close(blockSub.done)
		}
		b.mu.Unlock()
	}()
	done := make(chan struct{})
	go func() { b.deliverLocal("msg", "after-disconnect", ""); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("deliverLocal stayed blocked after block subscriber removed")
	}
}

func TestSSEPerPrincipalSubscriberCap(t *testing.T) {
	b := NewSSEBroker(SSEBrokerConfig{
		Topic:     "t",
		Principal: func(r *http.Request) string { return r.Header.Get("X-User") },
	})
	defer b.Close()
	const streams = 64
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	codes := make(chan int, streams)
	for i := range streams {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/events?subscriber_id=s"+strconv.Itoa(i), nil).WithContext(ctx)
		req.Header.Set("X-User", "user-1")
		go func() { b.Subscribe(rec, req); codes <- rec.Code }()
	}
	waitForSubscribers(t, b, defaultSeatsPerPrincipal)
	if got := b.SubscriberCount(); got != defaultSeatsPerPrincipal {
		t.Errorf("principal holds %d seats, want %d", got, defaultSeatsPerPrincipal)
	}
	deadline := time.After(3 * time.Second)
	for refused := 0; refused < streams-defaultSeatsPerPrincipal; refused++ {
		select {
		case code := <-codes:
			if code != http.StatusTooManyRequests {
				t.Errorf("seat-refused stream answered %d, want 429", code)
			}
		case <-deadline:
			t.Fatalf("only %d/%d streams refused", refused, streams-defaultSeatsPerPrincipal)
		}
	}
	cancel()
	waitUntil(t, func() bool { return b.SubscriberCount() == 0 })
}

func TestSSEPerPrincipalCapEvictOldest(t *testing.T) {
	b := NewSSEBroker(SSEBrokerConfig{
		Topic: "t", MaxSeatsPerPrincipal: 2, SeatOverflow: SeatOverflowEvictOldest,
		Principal: func(r *http.Request) string { return r.Header.Get("X-User") },
	})
	defer b.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	open := func(id string) {
		req := httptest.NewRequest(http.MethodGet, "/events?subscriber_id="+id, nil).WithContext(ctx)
		req.Header.Set("X-User", "user-1")
		go b.Subscribe(httptest.NewRecorder(), req)
	}
	open("a")
	waitForSubscribers(t, b, 1)
	open("b")
	waitForSubscribers(t, b, 2)
	open("c")
	waitForSubscribers(t, b, 2)
	if got := b.SubscriberCount(); got != 2 {
		t.Errorf("principal holds %d seats, want 2", got)
	}
	cancel()
	waitUntil(t, func() bool { return b.SubscriberCount() == 0 })
}

func TestSubscriberIDCannotEvictOther(t *testing.T) {
	b := NewSSEBroker(SSEBrokerConfig{Topic: "t"})
	defer b.Close()
	victim := httptest.NewRequest("GET", "/events?subscriber_id=shared", nil).WithContext(t.Context())
	victim.RemoteAddr = "10.0.0.1:5000"
	go b.Subscribe(httptest.NewRecorder(), victim)
	waitForSubscribers(t, b, 1)
	attacker := httptest.NewRequest("GET", "/events?subscriber_id=shared", nil).WithContext(t.Context())
	attacker.RemoteAddr = "10.0.0.99:6000"
	go b.Subscribe(httptest.NewRecorder(), attacker)
	waitForSubscribers(t, b, 2)
	b.mu.RLock()
	_, stillThere := b.subscribers["shared"]
	b.mu.RUnlock()
	if !stillThere {
		t.Fatal("attacker subscriber_id evicted incumbent")
	}
}

func TestMaxSubscribersRejectsRatherThanEvicts(t *testing.T) {
	b := NewSSEBroker(SSEBrokerConfig{Topic: "t", MaxSubscribers: 1})
	defer b.Close()
	first := httptest.NewRequest("GET", "/events?subscriber_id=a", nil).WithContext(t.Context())
	first.RemoteAddr = "10.0.0.1:5000"
	go b.Subscribe(httptest.NewRecorder(), first)
	waitForSubscribers(t, b, 1)
	second := httptest.NewRequest("GET", "/events?subscriber_id=b", nil)
	second.RemoteAddr = "10.0.0.2:5000"
	rec := httptest.NewRecorder()
	b.Subscribe(rec, second)
	if rec.Code != 503 || b.SubscriberCount() != 1 {
		t.Errorf("code=%d count=%d, want 503 and 1", rec.Code, b.SubscriberCount())
	}
}

func TestSubscriberCapIsExact(t *testing.T) {
	b := NewSSEBroker(SSEBrokerConfig{Topic: "t", MaxSubscribers: 1, HeartbeatInterval: time.Hour})
	go b.Subscribe(newFlushRecorder(), httptest.NewRequest("GET", "/events?subscriber_id=a", nil).WithContext(t.Context()))
	waitForSubscribers(t, b, 1)
	for _, q := range []string{"/events?subscriber_id=a", "/events?subscriber_id=zzz", "/events"} {
		rec := httptest.NewRecorder()
		b.Subscribe(rec, httptest.NewRequest("GET", q, nil))
		if rec.Code != http.StatusServiceUnavailable {
			t.Errorf("%s at cap = %d, want 503", q, rec.Code)
		}
	}
	if got := b.SubscriberCount(); got != 1 {
		t.Errorf("subscriber count = %d, want 1", got)
	}
}

func TestHeartbeatReclaimsDeadSubscriberSeat(t *testing.T) {
	b := NewSSEBroker(SSEBrokerConfig{Topic: "t", MaxSubscribers: 1, HeartbeatInterval: 10 * time.Millisecond})
	done := make(chan struct{})
	go func() {
		defer close(done)
		b.Subscribe(&closedSSEWriter{header: http.Header{}}, httptest.NewRequest("GET", "/events?subscriber_id=a", nil))
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("dead subscriber never retired by heartbeat")
	}
	if got := b.SubscriberCount(); got != 0 {
		t.Fatalf("subscriber count = %d, want 0", got)
	}
	go b.Subscribe(newFlushRecorder(), httptest.NewRequest("GET", "/events?subscriber_id=a", nil).WithContext(t.Context()))
	waitForSubscribers(t, b, 1)
}

func fillUntilBlocked(t *testing.T, b *SSEBroker, sub *subscriber) {
	t.Helper()
	chunk := strings.Repeat("x", 64<<10)
	for range 512 {
		b.Publish("big", chunk)
	}
	deadline := time.Now().Add(10 * time.Second)
	for !blockedFor(sub, 200*time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("stalled subscriber never blocked in write")
		}
		b.Publish("big", chunk)
	}
}

func runBlockedEvictionCase(t *testing.T, cfg SSEBrokerConfig, nextID string) {
	t.Helper()
	cfg.Topic = "t"
	cfg.HeartbeatInterval = time.Hour
	cfg.Principal = func(r *http.Request) string { return r.Header.Get("X-User") }
	b := NewSSEBroker(cfg)
	defer b.Close()
	var resident atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		resident.Add(1)
		defer resident.Add(-1)
		b.Subscribe(w, r)
	}))
	defer srv.Close()
	defer srv.CloseClientConnections()
	stalled, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer stalled.Close()
	if _, err := io.WriteString(stalled, "GET /?subscriber_id=a&buffer=1 HTTP/1.1\r\nHost: x\r\nX-User: u\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	waitForSubscribers(t, b, 1)
	var sub *subscriber
	b.mu.RLock()
	for _, s := range b.subscribers {
		sub = s
	}
	b.mu.RUnlock()
	fillUntilBlocked(t, b, sub)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/?subscriber_id="+nextID, nil)
	req.Header.Set("X-User", "u")
	go func() {
		if resp, err := http.DefaultClient.Do(req); err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
		}
	}()
	waitUntil(t, func() bool {
		b.mu.RLock()
		defer b.mu.RUnlock()
		_, aSeated := b.subscribers[sub.regID]
		return len(b.subscribers) == 1 && (!aSeated || b.subscribers[sub.regID] != sub)
	})
	waitUntil(t, func() bool { return resident.Load() == 1 })
}

func TestEvictionEndsBlockedHandler(t *testing.T) {
	for name, tc := range map[string]struct {
		cfg    SSEBrokerConfig
		nextID string
	}{
		"evict oldest":    {cfg: SSEBrokerConfig{MaxSeatsPerPrincipal: 1, SeatOverflow: SeatOverflowEvictOldest}, nextID: "b"},
		"replace same id": {nextID: "a"},
	} {
		t.Run(name, func(t *testing.T) { runBlockedEvictionCase(t, tc.cfg, tc.nextID) })
	}
}

func TestLateCutSkipsReturnedHandler(t *testing.T) {
	cuts := 0
	sub := &subscriber{cut: func() { cuts++ }}
	sub.interruptWrite()
	if cuts != 1 {
		t.Fatalf("live handler: %d cuts, want 1", cuts)
	}
	sub.returned = true
	sub.interruptWrite()
	if cuts != 1 {
		t.Fatalf("returned handler was cut (%d cuts)", cuts)
	}
}

func TestFilteredOutEventsDoNotEvictWantedOnes(t *testing.T) {
	b := NewSSEBroker(SSEBrokerConfig{HeartbeatInterval: -1})
	w := &gatedSSEWriter{h: http.Header{}, gate: make(chan struct{}), entered: make(chan struct{})}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		b.Subscribe(w, httptest.NewRequest("GET", "/?buffer=1&event=alert", nil).WithContext(ctx))
		close(done)
	}()
	defer func() { cancel(); <-done }()
	waitForSubscribers(t, b, 1)
	b.Publish("alert", "first")
	select {
	case <-w.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("handler never wrote")
	}
	b.Publish("alert", "second")
	b.Publish("tick", "noise")
	close(w.gate)
	waitUntil(t, func() bool { return strings.Contains(w.body(), "data: second") })
	if strings.Contains(w.body(), "noise") {
		t.Fatalf("filtered-out event reached subscriber: %q", w.body())
	}
}

func TestSSESubscribeExitsOnCtxDone(t *testing.T) {
	broker := NewSSEBroker(SSEBrokerConfig{Topic: "t", DefaultBuf: 4})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		broker.Subscribe(httptest.NewRecorder(), httptest.NewRequest("GET", "/events?subscriber_id=ctx-test", nil).WithContext(ctx))
		close(done)
	}()
	waitForSubscribers(t, broker, 1)
	cancel()
	select {
	case <-done:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("Subscribe did not return on ctx cancel")
	}
	if got := broker.SubscriberCount(); got != 0 {
		t.Fatalf("SubscriberCount = %d, want 0", got)
	}
}

func subscribeBufCap(t *testing.T, id, query string) (int, func()) {
	t.Helper()
	broker := NewSSEBroker(SSEBrokerConfig{Topic: "t", DefaultBuf: 8, MaxBuf: 32})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	done := make(chan struct{})
	go func() {
		broker.Subscribe(httptest.NewRecorder(), httptest.NewRequest("GET", query, nil).WithContext(ctx))
		close(done)
	}()
	waitForSubscribers(t, broker, 1)
	broker.mu.RLock()
	sub := broker.subscribers[id]
	broker.mu.RUnlock()
	if sub == nil {
		t.Fatal("subscriber not found")
	}
	return cap(sub.ch), func() { cancel(); <-done }
}

func TestSSEBufferClampedToMax(t *testing.T) {
	t.Run("oversize clamped", func(t *testing.T) {
		bufCap, cleanup := subscribeBufCap(t, "clamp-test", "/events?buffer=99999&subscriber_id=clamp-test")
		defer cleanup()
		if bufCap > 32 {
			t.Fatalf("buffer cap = %d, want <= 32", bufCap)
		}
	})
	t.Run("in-bounds honored", func(t *testing.T) {
		bufCap, cleanup := subscribeBufCap(t, "in-bounds", "/events?buffer=16&subscriber_id=in-bounds")
		defer cleanup()
		if bufCap != 16 {
			t.Fatalf("buffer cap = %d, want 16", bufCap)
		}
	})
}

func TestSSESubscriberIDLengthCap(t *testing.T) {
	broker := NewSSEBroker(SSEBrokerConfig{Topic: "t"})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		broker.Subscribe(httptest.NewRecorder(), httptest.NewRequest("GET", "/events?subscriber_id="+strings.Repeat("x", 1024), nil).WithContext(ctx))
		close(done)
	}()
	time.Sleep(50 * time.Millisecond)
	broker.mu.RLock()
	for k := range broker.subscribers {
		if len(k) > maxSubscriberID {
			broker.mu.RUnlock()
			t.Fatalf("subscriber id length = %d > %d", len(k), maxSubscriberID)
		}
	}
	broker.mu.RUnlock()
	cancel()
	<-done
}

func TestSSESubscriberIDCollision(t *testing.T) {
	broker := NewSSEBroker(SSEBrokerConfig{Topic: "t"})
	ctx1, cancel1 := context.WithCancel(context.Background())
	defer cancel1()
	done1 := make(chan struct{})
	go func() {
		broker.Subscribe(httptest.NewRecorder(), httptest.NewRequest("GET", "/events?subscriber_id=dup", nil).WithContext(ctx1))
		close(done1)
	}()
	waitForSubscribers(t, broker, 1)
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	done2 := make(chan struct{})
	go func() {
		broker.Subscribe(httptest.NewRecorder(), httptest.NewRequest("GET", "/events?subscriber_id=dup", nil).WithContext(ctx2))
		close(done2)
	}()
	waitForSubscribers(t, broker, 2)
	select {
	case <-done1:
		t.Fatal("incumbent evicted without Principal")
	case <-time.After(50 * time.Millisecond):
	}
	cancel1()
	cancel2()
	<-done1
	<-done2
	if got := broker.SubscriberCount(); got != 0 {
		t.Fatalf("subscribers leaked: %d", got)
	}
}

func TestSSEEvictionScopedByPrincipal(t *testing.T) {
	broker := NewSSEBroker(SSEBrokerConfig{
		Topic:     "t",
		Principal: func(r *http.Request) string { return r.Header.Get("X-User") },
	})
	start := func(user string) (chan struct{}, context.CancelFunc) {
		ctx, cancel := context.WithCancel(context.Background())
		r := httptest.NewRequest("GET", "/events?subscriber_id=dup", nil).WithContext(ctx)
		r.Header.Set("X-User", user)
		done := make(chan struct{})
		go func() { broker.Subscribe(httptest.NewRecorder(), r); close(done) }()
		return done, cancel
	}
	alice1, cancelA1 := start("alice")
	defer cancelA1()
	waitForSubscribers(t, broker, 1)
	bob, cancelB := start("bob")
	defer cancelB()
	waitForSubscribers(t, broker, 2)
	select {
	case <-alice1:
		t.Fatal("bob evicted alice")
	case <-time.After(50 * time.Millisecond):
	}
	alice2, cancelA2 := start("alice")
	defer cancelA2()
	select {
	case <-alice1:
	case <-time.After(time.Second):
		t.Fatal("alice reconnect did not replace her entry")
	}
	waitUntil(t, func() bool { return broker.SubscriberCount() == 2 })
	cancelA2()
	cancelB()
	<-alice2
	<-bob
}

func TestSSEPublishConcurrentSafe(t *testing.T) {
	broker := NewSSEBroker(SSEBrokerConfig{Topic: "t", DefaultBuf: 4})
	const n = 8
	cancels := make([]context.CancelFunc, n)
	dones := make([]chan struct{}, n)
	for i := range n {
		ctx, cancel := context.WithCancel(context.Background())
		cancels[i] = cancel
		done := make(chan struct{})
		dones[i] = done
		go func() {
			broker.Subscribe(httptest.NewRecorder(), httptest.NewRequest("GET", "/events", nil).WithContext(ctx))
			close(done)
		}()
	}
	waitForSubscribers(t, broker, n)
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			for range 200 {
				broker.Publish("burst", "x")
			}
		})
	}
	finished := make(chan struct{})
	go func() { wg.Wait(); close(finished) }()
	select {
	case <-finished:
	case <-time.After(3 * time.Second):
		t.Fatal("publishers blocked under concurrent fan-out")
	}
	for _, c := range cancels {
		c()
	}
	for _, d := range dones {
		<-d
	}
}

func TestSSEHeartbeatEmits(t *testing.T) {
	broker := NewSSEBroker(SSEBrokerConfig{Topic: "t", HeartbeatInterval: 50 * time.Millisecond})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rec := &syncRecorder{rr: httptest.NewRecorder()}
	done := make(chan struct{})
	go func() {
		broker.Subscribe(rec, httptest.NewRequest("GET", "/events", nil).WithContext(ctx))
		close(done)
	}()
	waitUntil(t, func() bool {
		b := rec.snapshot()
		return strings.Contains(b, ":\n\n") || strings.Contains(b, ": heartbeat")
	})
	cancel()
	<-done
}

func TestSSEGeneratedIDUnguessable(t *testing.T) {
	seen := make(map[string]struct{}, 100)
	for range 100 {
		id := generateSubscriberID()
		if len(id) < 16 {
			t.Fatalf("generated id %q len %d < 16", id, len(id))
		}
		for _, c := range id {
			if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
				t.Fatalf("non-hex char %q in %q", c, id)
			}
		}
		if _, dup := seen[id]; dup {
			t.Fatalf("duplicate id %q", id)
		}
		seen[id] = struct{}{}
	}
}
