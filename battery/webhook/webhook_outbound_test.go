package webhook

//gofastr:test-reads agents.md

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/queue"
	"github.com/DonaldMurillo/gofastr/core/deploy"
	"github.com/DonaldMurillo/gofastr/core/fanout"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/event"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/framework/owner"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func checkMatchCases(t *testing.T, cases []struct {
	event, pattern string
	want           bool
}) {
	t.Helper()
	for _, tc := range cases {
		if got := matchOne(tc.event, tc.pattern); got != tc.want {
			t.Errorf("matchOne(%q, %q) = %v want %v", tc.event, tc.pattern, got, tc.want)
		}
	}
}

func TestMatch_Patterns(t *testing.T) {
	checkMatchCases(t, []struct {
		event, pattern string
		want           bool
	}{
		{"a.b", "*", true}, {"a.b", "a.b", true}, {"a.b", "a.*", true}, {"a.b", "*.b", true},
		{"a.b", "a.c", false}, {"a.b.c", "a.*", false}, {"a.b.c", "a.*.c", true}, {"a", "a.*", false},
	})
}

func TestMatch_DoubleStarMatchesAnyDepth(t *testing.T) {
	checkMatchCases(t, []struct {
		event, pattern string
		want           bool
	}{
		{"orders.created", "orders.**", true}, {"orders.created.v2", "orders.**", true},
		{"orders.line.added", "orders.**", true}, {"users.created", "orders.**", false},
		{"a.b.c.d", "a.**.d", true}, {"a.b.c.d", "a.**.c", false},
	})
}

func TestManager_SuccessfulDeliverySignsBody(t *testing.T) {
	var c capture
	srv := c.server(t)
	mgr := newTestManager(t)
	defer mgr.Stop(context.Background())
	ctx := context.Background()
	_, err := mgr.Subscribe(ctx, Subscriber{URL: srv.URL, Secret: "shh", Events: []string{"orders.created"}})
	mustOK(t, err)
	body := []byte(`{"id":42}`)
	if queued, err := mgr.Publish(ctx, "orders.created", body); err != nil || queued != 1 {
		t.Fatalf("publish: %d, %v", queued, err)
	}
	waitFor(t, func() bool { c.mu.Lock(); defer c.mu.Unlock(); return len(c.reqs) > 0 }, time.Second, "delivery did not arrive")
	got := c.last(t)
	ev, id, sig := got.h.Get("X-GoFastr-Event"), got.h.Get(DeliveryIDHeader), got.h.Get(SignatureHeader)
	if !VerifyTimestamped("shh", sig, ev, id, got.body, 5*time.Minute) {
		t.Fatalf("delivered body did not verify: sig=%q", sig)
	}
	if ev != "orders.created" || string(got.body) != string(body) {
		t.Fatalf("event=%q body=%q", ev, got.body)
	}
}

func TestManager_NonMatchingEventIsNotDelivered(t *testing.T) {
	var hits atomic.Int32
	srv := okServer(t, &hits)
	mgr := newTestManager(t)
	defer mgr.Stop(context.Background())
	_, err := mgr.Subscribe(context.Background(), Subscriber{URL: srv.URL, Secret: "x", Events: []string{"orders.*"}})
	mustOK(t, err)
	if queued, _ := mgr.Publish(context.Background(), "users.created", []byte("{}")); queued != 0 {
		t.Fatalf("queued non-matching event: %d", queued)
	}
	time.Sleep(50 * time.Millisecond)
	if hits.Load() != 0 {
		t.Fatal("subscriber received non-matching event")
	}
}

func startFastManager(t *testing.T, store Store, opts Options) *Manager {
	t.Helper()
	opts.PollInterval = 5 * time.Millisecond
	opts.AllowPrivateNetworks = true
	mgr := New(store, opts)
	mgr.Start()
	t.Cleanup(func() { _ = mgr.Stop(context.Background()) })
	return mgr
}

func TestManager_RetriesOnFailureThenDead(t *testing.T) {
	var calls atomic.Int32
	srv := statusServer(t, http.StatusInternalServerError, &calls)
	store := NewMemoryStore()
	mgr := startFastManager(t, store, Options{MaxAttempts: 3, Backoff: []time.Duration{0, 0, 0}})
	ctx := context.Background()
	_, err := mgr.Subscribe(ctx, Subscriber{URL: srv.URL, Secret: "x", Events: []string{"*"}})
	mustOK(t, err)
	_, err = mgr.Publish(ctx, "x", []byte("{}"))
	mustOK(t, err)
	waitFor(t, func() bool {
		dl, _ := store.ListDeliveries(ctx, "", 0)
		return len(dl) == 1 && dl[0].Status == StatusDead
	},
		2*time.Second, "delivery never reached dead state")
	if calls.Load() != 3 {
		t.Fatalf("expected 3 attempts, got %d", calls.Load())
	}
}

func TestManager_SuccessfulDeliveryStopsRetrying(t *testing.T) {
	var calls atomic.Int32
	srv := okServer(t, &calls)
	store := NewMemoryStore()
	mgr := startFastManager(t, store, Options{MaxAttempts: 5, Backoff: []time.Duration{0}})
	ctx := context.Background()
	_, err := mgr.Subscribe(ctx, Subscriber{URL: srv.URL, Secret: "x"})
	mustOK(t, err)
	_, err = mgr.Publish(ctx, "x", []byte("{}"))
	mustOK(t, err)
	waitFor(t, func() bool {
		dl, _ := store.ListDeliveries(ctx, "", 0)
		return len(dl) == 1 && dl[0].Status == StatusSuccess
	},
		time.Second, "no successful delivery")
	time.Sleep(40 * time.Millisecond)
	if got := calls.Load(); got != 1 {
		t.Fatalf("should have stopped retrying after success; got %d calls", got)
	}
}

func TestManager_DeadIfSubscriberRemoved(t *testing.T) {
	store := NewMemoryStore()
	mgr := startFastManager(t, store, Options{MaxAttempts: 5, Backoff: []time.Duration{0}})
	ctx := context.Background()
	s, err := mgr.Subscribe(ctx, Subscriber{URL: "http://127.0.0.1:1", Secret: "x"})
	mustOK(t, err)
	_, err = mgr.Publish(ctx, "x", []byte("{}"))
	mustOK(t, err)
	mustOK(t, mgr.Unsubscribe(ctx, s.ID))
	waitFor(t, func() bool {
		dl, _ := store.ListDeliveries(ctx, "", 0)
		return len(dl) == 1 && dl[0].Status == StatusDead && dl[0].LastError != ""
	}, time.Second, "delivery should have been marked dead")
}

func TestSubscribe_RejectsBadInput(t *testing.T) {
	mgr := newTestManager(t)
	defer mgr.Stop(context.Background())
	ctx := context.Background()
	if _, err := mgr.Subscribe(ctx, Subscriber{Secret: "x"}); err == nil {
		t.Fatal("expected error on missing URL")
	}
	if _, err := mgr.Subscribe(ctx, Subscriber{URL: "http://x"}); err == nil {
		t.Fatal("expected error on missing secret")
	}
}

func TestMatchSegmentsLinearTime(t *testing.T) {
	for _, tc := range []struct {
		event, pattern string
		want           bool
	}{
		{"a.b.c", "a.**", true},
		{"a", "a.**", false},
		{"a.b.c", "**.c", true},
		{"c", "**.c", false},
		{"a.b.c.d", "a.**.d", true},
		{"a.d", "a.**.d", false},
		{"a.b.c.b.d", "**.b.**.d", true},
		{"a.b", "**.**", true},
		{"a", "**.**", false},
	} {
		if got := matchOne(tc.event, tc.pattern); got != tc.want {
			t.Errorf("matchOne(%q, %q) = %v, want %v", tc.event, tc.pattern, got, tc.want)
		}
	}
	pat := strings.Repeat("**.", 30) + "x"
	ev := strings.Repeat("a.", 60) + "y"
	done := make(chan bool, 1)
	go func() { done <- matchOne(ev, pat) }()
	select {
	case got := <-done:
		if got {
			t.Fatal("expected mismatch for adversarial pattern")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("matchOne backtracks exponentially on an adversarial pattern")
	}
}

func TestTestInCooldownSurvivesBusyDeliveryHistory(t *testing.T) {
	for _, tc := range []struct {
		name  string
		store func(t *testing.T) Store
	}{
		{"memory", func(*testing.T) Store { return NewMemoryStore() }},
		{"sqlite", func(t *testing.T) Store { return openScopedSQLite(t) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertTestInCooldownAfterDeliveries(t, tc.store(t))
		})
	}
}

func assertTestInCooldownAfterDeliveries(t *testing.T, store Store) {
	t.Helper()
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	mgr := New(store, Options{
		Scoped:               true,
		AllowPrivateNetworks: true,
		AuthorizeScoped:      func(context.Context, Subscriber, string) bool { return true },
	})
	mgr.nowFn = func() time.Time { return now }
	ctx := context.Background()
	sc := Scope{Owner: "alice", Tenant: "t1"}
	sub, err := mgr.SubscribeIn(ctx, sc, Subscriber{URL: "https://example.com/h", Secret: "s", Events: []string{"order.paid"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.TestIn(ctx, sc, sub.ID); err != nil {
		t.Fatalf("first TestIn: %v", err)
	}
	for i := range 25 {
		now = now.Add(50 * time.Millisecond)
		if err := store.AddDelivery(ctx, Delivery{
			ID: newID(), SubscriberID: sub.ID, Event: "order.paid",
			Payload: []byte(`{}`), Status: StatusSuccess,
			CreatedAt: now, UpdatedAt: now, Owner: sc.Owner,
		}); err != nil {
			t.Fatalf("add delivery %d: %v", i, err)
		}
	}
	if _, err := mgr.TestIn(ctx, sc, sub.ID); !errors.Is(err, ErrTooSoon) {
		t.Fatalf("second TestIn after 25 deliveries = %v, want ErrTooSoon", err)
	}
}

func TestNewDefaultsToTheDocumentedRetrySchedule(t *testing.T) {
	m := New(NewMemoryStore(), Options{})
	want := []time.Duration{30 * time.Second, time.Minute, 5 * time.Minute, 15 * time.Minute, time.Hour, 3 * time.Hour}
	if m.opts.MaxAttempts != 6 || !slices.Equal(m.opts.Backoff, want) {
		t.Errorf("MaxAttempts=%d Backoff=%v", m.opts.MaxAttempts, m.opts.Backoff)
	}
}

func retryWaits(t *testing.T, opts Options) (waits []time.Duration, posts int) {
	t.Helper()
	var calls atomic.Int32
	srv := statusServer(t, http.StatusInternalServerError, &calls)
	opts.AllowPrivateNetworks = true
	store := NewMemoryStore()
	mgr := New(store, opts)
	clock := time.Now().UTC()
	mgr.nowFn = func() time.Time { return clock }
	ctx := context.Background()
	_, err := mgr.Subscribe(ctx, Subscriber{ID: "s", URL: srv.URL, Secret: "s", Events: []string{"*"}})
	mustOK(t, err)
	_, err = mgr.Publish(ctx, "evt", []byte(`{}`))
	mustOK(t, err)
	clock = clock.Add(time.Second)
	for {
		due, err := store.ClaimDueDeliveries(ctx, clock, 10, 30*time.Second)
		if err != nil || len(due) != 1 {
			t.Fatalf("after %d requests: %d due, %v", calls.Load(), len(due), err)
		}
		mgr.attempt(ctx, due[0])
		rows, err := store.ListDeliveries(ctx, "s", 10)
		if err != nil || len(rows) != 1 {
			t.Fatalf("deliveries = %v, %v", rows, err)
		}
		if rows[0].Status == StatusDead {
			return waits, int(calls.Load())
		}
		waits = append(waits, rows[0].NextAttemptAt.Sub(clock))
		clock = rows[0].NextAttemptAt
	}
}

func TestDefaultRetrySchedule(t *testing.T) {
	five := []time.Duration{30 * time.Second, time.Minute, 5 * time.Minute, 15 * time.Minute, time.Hour}
	for _, c := range []struct {
		opts Options
		want []time.Duration
	}{
		{Options{}, five},
		{Options{MaxAttempts: 8}, append(slices.Clone(five), 3*time.Hour, 3*time.Hour)},
	} {
		if waits, posts := retryWaits(t, c.opts); !slices.Equal(waits, c.want) || posts != len(c.want)+1 {
			t.Errorf("MaxAttempts %d: %d attempts, waiting %v; want %d, waiting %v", c.opts.MaxAttempts, posts, waits, len(c.want)+1, c.want)
		}
	}
}

func TestManagerAsksItsStoresAboutTheDeployShape(t *testing.T) {
	m := New(NewMemoryStore(), Options{InboundStore: NewMemoryInboundStore()})
	for _, tc := range []struct {
		shape    deploy.Shape
		refusals int
	}{
		{deploy.Shape{Replicas: 1, Disk: deploy.Ephemeral}, 0},
		{deploy.Shape{Replicas: 2}, 2},
		{deploy.Shape{ScaleToZero: true}, 2},
	} {
		got := m.CheckDeployShape(tc.shape)
		refusals := 0
		for _, f := range got {
			if f.Refuse && f.Problem != "" && f.Fix != "" {
				refusals++
			}
		}
		if refusals != tc.refusals || len(got) != tc.refusals {
			t.Errorf("%v: %+v, want %d refusals", tc.shape, got, tc.refusals)
		}
	}
	if got := New(nil, Options{}).CheckDeployShape(deploy.Shape{Replicas: 2}); len(got) != 0 {
		t.Errorf("manager with no stores: %+v", got)
	}
}

func TestWebhookMetrics_CountersAndCollector(t *testing.T) {
	srv := statusServer(t, http.StatusInternalServerError, nil)
	mgr := New(NewMemoryStore(), Options{MaxAttempts: 5, Backoff: []time.Duration{0}, AllowPrivateNetworks: true})
	ctx := context.Background()
	_, err := mgr.Subscribe(ctx, Subscriber{URL: srv.URL, Secret: "x", Events: []string{"*"}})
	mustOK(t, err)
	_, err = mgr.Publish(ctx, "x", []byte("{}"))
	mustOK(t, err)
	mgr.tick(ctx)
	if mgr.DeliveriesTotal() != 1 || mgr.FailuresTotal() != 1 {
		t.Fatalf("totals = %d/%d, want 1/1", mgr.DeliveriesTotal(), mgr.FailuresTotal())
	}
	var buf bytes.Buffer
	mgr.MetricsCollector()(&buf)
	out := buf.String()
	for _, want := range []string{
		"# HELP webhook_deliveries_total Total webhook delivery attempts.",
		"# TYPE webhook_deliveries_total counter",
		"webhook_deliveries_total ",
		"# HELP webhook_failures_total Webhook delivery attempts that did not succeed (transport error, non-2xx, dead-lettered).",
		"# TYPE webhook_failures_total counter",
		"webhook_failures_total ",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("metrics output missing %q; got:\n%s", want, out)
		}
	}
}

func TestDeliveryRecordsClientSpan(t *testing.T) {
	prev := otel.GetTracerProvider()
	rec := tracetest.NewSpanRecorder()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec)))
	t.Cleanup(func() { otel.SetTracerProvider(prev) })

	var traceparent atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		traceparent.Store(r.Header.Get("traceparent"))
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	mgr := newTestManager(t)
	defer mgr.Stop(context.Background())
	ctx := context.Background()
	_, err := mgr.Subscribe(ctx, Subscriber{URL: srv.URL, Secret: "shh", Events: []string{"orders.created"}})
	mustOK(t, err)
	_, err = mgr.Publish(ctx, "orders.created", []byte(`{}`))
	mustOK(t, err)
	waitFor(t, func() bool {
		for _, s := range rec.Ended() {
			if s.Name() == "HTTP POST" {
				return true
			}
		}
		return false
	}, 2*time.Second, "no HTTP POST span for the delivery")
	if got, _ := traceparent.Load().(string); got != "" {
		t.Errorf("delivery sent traceparent %q to the subscriber", got)
	}
}

func TestClaimCopiesOnlyClaimedPayloads(t *testing.T) {
	const n = 300
	ctx, now := context.Background(), time.Now()
	m := NewMemoryStore()
	for i := range n {
		mustOK(t, m.AddDelivery(ctx, Delivery{
			ID: fmt.Sprintf("d%03d", i), SubscriberID: "s", Payload: make([]byte, 64),
			Status: StatusPending, NextAttemptAt: now.Add(-time.Minute),
		}))
	}
	got := testing.AllocsPerRun(1, func() {
		if _, err := m.ClaimDueDeliveries(ctx, now, 1, time.Minute); err != nil {
			t.Fatal(err)
		}
	})
	if got > n/2 {
		t.Fatalf("claiming 1 of %d pending deliveries made %.0f allocations", n, got)
	}
}

func TestWebhookAgentExampleCompiles(t *testing.T) {
	document, err := os.ReadFile("agents.md")
	mustOK(t, err)
	_, section, found := strings.Cut(string(document), "**Shape:**")
	if !found {
		t.Fatal("Shape example missing")
	}
	_, section, found = strings.Cut(section, "```go\n")
	if !found {
		t.Fatal("Shape example fence missing")
	}
	snippet, _, found := strings.Cut(section, "```")
	if !found {
		t.Fatal("Shape example fence unclosed")
	}
	source := "package sample\nimport (\n\"context\"\n\"database/sql\"\n\"time\"\n" +
		"\"github.com/DonaldMurillo/gofastr/battery/webhook\"\n\"github.com/DonaldMurillo/gofastr/framework/event\"\n)\n" +
		"type sampleApp struct{}\nfunc (sampleApp) Events() *event.EventBus { return nil }\n" +
		"func sample(db *sql.DB, ctx context.Context, payload []byte, key []byte, app sampleApp) error {\n" +
		snippet + "\nreturn nil\n}\n"
	filename := filepath.Join(t.TempDir(), "sample_test.go")
	mustOK(t, os.WriteFile(filename, []byte(source), 0600))
	if output, err := exec.CommandContext(t.Context(), "go", "test", "-run", "^$", filename).CombinedOutput(); err != nil {
		t.Fatalf("Shape example does not compile: %v\n%s", err, output)
	}
}

func TestBridge_FansEntityEventsToWebhookSubscribers(t *testing.T) {
	var (
		mu       sync.Mutex
		gotPath  string
		gotEvent string
		gotBody  map[string]any
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		gotPath, gotEvent = r.URL.Path, r.Header.Get("X-GoFastr-Event")
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &gotBody)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	mgr := startFastManager(t, NewMemoryStore(), Options{MaxAttempts: 1, Backoff: []time.Duration{0}})
	_, err := mgr.Subscribe(context.Background(), Subscriber{URL: srv.URL + "/hook", Secret: "s", Events: []string{event.EntityCreated}})
	mustOK(t, err)
	bus := event.NewEventBus()
	defer Bridge(bus, mgr)()
	_ = bus.Emit(context.Background(), event.Event{Type: event.EntityCreated, Data: map[string]any{"id": 42, "name": "thing"}})
	waitFor(t, func() bool { mu.Lock(); defer mu.Unlock(); return gotEvent != "" }, time.Second, "bridged event")
	mu.Lock()
	defer mu.Unlock()
	data, _ := gotBody["data"].(map[string]any)
	if gotPath != "/hook" || gotEvent != event.EntityCreated || gotBody["type"] != event.EntityCreated || data == nil || data["name"] != "thing" {
		t.Fatalf("path=%q event=%q body=%+v", gotPath, gotEvent, gotBody)
	}
}

func TestBridge_DefaultsToEntityLifecycle(t *testing.T) {
	var hits atomic.Int32
	mgr := startFastManager(t, NewMemoryStore(), Options{MaxAttempts: 1, Backoff: []time.Duration{0}})
	srv := okServer(t, &hits)
	_, _ = mgr.Subscribe(context.Background(), Subscriber{URL: srv.URL, Secret: "s"})
	bus := event.NewEventBus()
	defer Bridge(bus, mgr)()
	for _, typ := range []string{event.EntityCreated, event.EntityUpdated, event.EntityDeleted, "some.other.event"} {
		_ = bus.Emit(context.Background(), event.Event{Type: typ})
	}
	waitFor(t, func() bool { return hits.Load() >= 3 }, time.Second, "3 lifecycle deliveries")
	if got := hits.Load(); got != 3 {
		t.Fatalf("expected 3 deliveries, got %d", got)
	}
}

func TestBridge_CancelUnsubscribes(t *testing.T) {
	var hits atomic.Int32
	mgr := startFastManager(t, NewMemoryStore(), Options{MaxAttempts: 1, Backoff: []time.Duration{0}})
	srv := okServer(t, &hits)
	_, _ = mgr.Subscribe(context.Background(), Subscriber{URL: srv.URL, Secret: "s"})
	bus := event.NewEventBus()
	cancel := Bridge(bus, mgr, "thing.happened")
	cancel()
	_ = bus.Emit(context.Background(), event.Event{Type: "thing.happened"})
	time.Sleep(30 * time.Millisecond)
	if hits.Load() != 0 {
		t.Fatalf("cancel should have detached bridge; got %d hits", hits.Load())
	}
}

func TestBridgeRecordsEventOwner(t *testing.T) {
	store := NewMemoryStore()
	mgr := New(store, Options{AllowPrivateNetworks: true})
	sub, err := mgr.Subscribe(context.Background(), Subscriber{URL: "https://example.com/hook", Secret: "s"})
	mustOK(t, err)
	bus := event.NewEventBus()
	defer Bridge(bus, mgr)()
	_ = bus.Emit(context.Background(), event.Event{Type: event.EntityCreated, Data: map[string]any{event.DataKeyOwnerID: "u1", "record": map[string]any{"id": 1}}})
	_ = bus.Emit(context.Background(), event.Event{Type: event.EntityUpdated, Data: map[string]any{"record": map[string]any{"id": 2}}})
	got := map[string]string{}
	ds, err := store.ListDeliveries(context.Background(), sub.ID, 10)
	mustOK(t, err)
	for _, d := range ds {
		got[d.Event] = d.Owner
	}
	if got[event.EntityCreated] != "u1" || got[event.EntityUpdated] != "" || len(got) != 2 {
		t.Fatalf("delivery owners = %v", got)
	}
}

func TestBridgeOwnerSurvivesRedactor(t *testing.T) {
	store := NewMemoryStore()
	mgr := New(store, Options{AllowPrivateNetworks: true})
	sub, err := mgr.Subscribe(context.Background(), Subscriber{URL: "https://example.com/hook", Secret: "s"})
	mustOK(t, err)
	bus := event.NewEventBus()
	defer BridgeWithOptions(bus, mgr, nil, WithBridgeRedactor(func(_ string, ev event.Event) event.Event {
		return event.Event{Type: ev.Type, Data: map[string]any{"redacted": true}}
	}))()
	_ = bus.Emit(context.Background(), event.Event{Type: event.EntityCreated, Data: map[string]any{event.DataKeyOwnerID: "u1"}})
	ds, err := store.ListDeliveries(context.Background(), sub.ID, 10)
	mustOK(t, err)
	if len(ds) != 1 || ds[0].Owner != "u1" {
		t.Fatalf("deliveries %+v, want one owned by u1", ds)
	}
}

func TestBridgeQueuesOncePerEvent(t *testing.T) {
	ctx := context.Background()
	store, f := NewMemoryStore(), fanout.NewInProcess()
	var mgrs [2]*Manager
	var buses [2]*event.EventBus
	var seen [2]atomic.Int64
	for i := range buses {
		mgrs[i] = New(store, Options{AllowPrivateNetworks: true})
		buses[i] = event.NewEventBus()
		t.Cleanup(Bridge(buses[i], mgrs[i]))
		n := &seen[i]
		buses[i].On(event.EntityCreated, func(context.Context, event.Event) error { n.Add(1); return nil })
		stop, err := event.AttachFanout(buses[i], f)
		mustOK(t, err)
		t.Cleanup(stop)
	}
	sub, err := mgrs[0].Subscribe(ctx, Subscriber{URL: "http://127.0.0.1:9/hook", Secret: "s", Events: []string{event.EntityCreated}})
	mustOK(t, err)
	mustOK(t, buses[0].Emit(ctx, event.Event{Type: event.EntityCreated, Data: map[string]any{"id": 1}}))
	waitFor(t, func() bool { return seen[1].Load() >= 1 }, 2*time.Second, "replica 2 saw event")
	if seen[1].Load() != 1 {
		t.Fatalf("replica 2 saw event %d times, want 1", seen[1].Load())
	}
	ds, err := store.ListDeliveries(ctx, sub.ID, 10)
	mustOK(t, err)
	if len(ds) != 1 {
		t.Fatalf("got %d deliveries across two replicas, want 1", len(ds))
	}
}

func TestMemoryStore_DeadAndReset(t *testing.T) {
	s, ctx := NewMemoryStore(), context.Background()
	mustOK(t, s.AddDelivery(ctx, Delivery{ID: "d1", Status: StatusDead, Attempts: 3, LastError: "boom"}))
	mustOK(t, s.AddDelivery(ctx, Delivery{ID: "d2", Status: StatusPending}))
	dead, err := s.ListDeadDeliveries(ctx, 10)
	mustOK(t, err)
	if len(dead) != 1 || dead[0].ID != "d1" {
		t.Fatalf("ListDeadDeliveries = %+v", dead)
	}
	mustOK(t, s.ResetDelivery(ctx, "d1"))
	got := findDelivery(t, s, "d1")
	if got.Status != StatusPending || got.Attempts != 0 || got.LastError != "" {
		t.Fatalf("after reset: %+v", got)
	}
	mustOK(t, s.ResetDelivery(ctx, "d2"))
}

func TestManager_ReplayViaStore(t *testing.T) {
	s, ctx := NewMemoryStore(), context.Background()
	mgr := New(s, Options{})
	mustOK(t, s.AddDelivery(ctx, Delivery{ID: "d1", Status: StatusDead, Attempts: 5}))
	dead, err := mgr.DeadDeliveries(ctx, 10)
	mustOK(t, err)
	if len(dead) != 1 || dead[0].ID != "d1" {
		t.Fatalf("DeadDeliveries = %+v", dead)
	}
	mustOK(t, mgr.Replay(ctx, "d1"))
	if got := findDelivery(t, s, "d1"); got.Status != StatusPending {
		t.Fatalf("after Replay status=%s", got.Status)
	}
}

func TestAttempt_LimitsResponseBodyRead(t *testing.T) {
	junk := make([]byte, 4<<20)
	_, _ = rand.Read(junk)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(junk)
	}))
	defer srv.Close()
	store := NewMemoryStore()
	mgr := startFastManager(t, store, Options{MaxAttempts: 1, Backoff: []time.Duration{0}, MaxResponseBodyBytes: 64 << 10})
	ctx := context.Background()
	_, err := mgr.Subscribe(ctx, Subscriber{URL: srv.URL, Secret: "x"})
	mustOK(t, err)
	_, err = mgr.Publish(ctx, "x", []byte("{}"))
	mustOK(t, err)
	waitFor(t, func() bool {
		dl, _ := store.ListDeliveries(ctx, "", 0)
		return len(dl) == 1 && dl[0].Status == StatusSuccess
	},
		2*time.Second, "delivery never succeeded with capped body")
}

type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

func TestReadResponseStopsAtTheCap(t *testing.T) {
	m := New(NewMemoryStore(), Options{MaxResponseBodyBytes: 16, ResponseBodyLimit: 1024})
	body := &countingReader{r: strings.NewReader(strings.Repeat("a", 100))}
	kept := m.readResponse(body, Auth{})
	if body.n > 16 || len(kept) != 16 {
		t.Errorf("read=%d kept=%d, want <=16 and 16", body.n, len(kept))
	}
}

func TestSignWithTimestamp_RejectsTamperedTimestamp(t *testing.T) {
	body := []byte("abc")
	header := SignWithTimestamp("s", time.Now().Unix(), "", "", body)
	parts := strings.Split(header, ",")
	if len(parts) != 2 {
		t.Fatalf("expected t=...,v1=... header, got %q", header)
	}
	if VerifyTimestamped("s", "t=99999,"+parts[1], "", "", body, time.Hour) {
		t.Fatal("verifier must reject tampered timestamp")
	}
}

func TestVerifyTimestamped_RejectsNonPositiveTolerance(t *testing.T) {
	body := []byte("x")
	sig := SignWithTimestamp("k", time.Now().Unix(), "", "", body)
	if VerifyTimestamped("k", sig, "", "", body, 0) || VerifyTimestamped("k", sig, "", "", body, -time.Second) {
		t.Error("non-positive tolerance should reject")
	}
}

func TestVerifyTimestamped_RejectsExtremeTimestamps(t *testing.T) {
	body := []byte("x")
	for _, ts := range []int64{math.MaxInt64, math.MinInt64} {
		if VerifyTimestamped("k", SignWithTimestamp("k", ts, "", "", body), "", "", body, time.Hour) {
			t.Errorf("timestamp %d must be rejected", ts)
		}
	}
}

func TestVerifyTimestamped_RejectsEmptySecret(t *testing.T) {
	body := []byte("x")
	if VerifyTimestamped("", SignWithTimestamp("anything", time.Now().Unix(), "", "", body), "", "", body, time.Hour) {
		t.Error("empty secret must always reject")
	}
}

func TestAttempt_SignatureHeaderIsTimestampForm(t *testing.T) {
	var c capture
	srv := c.server(t)
	mgr := newTestManager(t)
	defer mgr.Stop(context.Background())
	ctx := context.Background()
	_, err := mgr.Subscribe(ctx, Subscriber{URL: srv.URL, Secret: "shh"})
	mustOK(t, err)
	_, err = mgr.Publish(ctx, "evt", []byte(`{"x":1}`))
	mustOK(t, err)
	waitFor(t, func() bool { c.mu.Lock(); defer c.mu.Unlock(); return len(c.reqs) > 0 }, time.Second, "no delivery")
	got := c.last(t)
	sig := got.h.Get(SignatureHeader)
	if !strings.Contains(sig, "t=") || !strings.Contains(sig, "v1=") {
		t.Fatalf("sig header should carry t= and v1=, got %q", sig)
	}
	if !VerifyTimestamped("shh", sig, got.h.Get(EventHeader), got.h.Get(DeliveryIDHeader), got.body, time.Hour) {
		t.Fatalf("delivered sig didn't verify; ts=%q sig=%q", got.h.Get("X-GoFastr-Timestamp"), sig)
	}
}

func TestStop_CancelsInflightHTTPRequest(t *testing.T) {
	blocked := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-blocked:
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	defer close(blocked)

	mgr := New(NewMemoryStore(), Options{
		MaxAttempts: 1, Backoff: []time.Duration{0}, PollInterval: 5 * time.Millisecond,
		HTTPClient: &http.Client{Timeout: 30 * time.Second}, AllowPrivateNetworks: true,
	})
	mgr.Start()
	ctx := context.Background()
	_, err := mgr.Subscribe(ctx, Subscriber{URL: srv.URL, Secret: "x"})
	mustOK(t, err)
	_, err = mgr.Publish(ctx, "x", []byte("{}"))
	mustOK(t, err)
	time.Sleep(50 * time.Millisecond)

	stopCtx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	start := time.Now()
	mustOK(t, mgr.Stop(stopCtx))
	if took := time.Since(start); took > 600*time.Millisecond {
		t.Fatalf("Stop took %v", took)
	}
}

func TestNewID_NotAllZero(t *testing.T) {
	for i := range 200 {
		if newID() == "00000000000000000000000000000000" {
			t.Fatalf("newID returned all-zero id on iteration %d", i)
		}
	}
}

func TestSubscribe_HonorsPausedFlag(t *testing.T) {
	mgr := newTestManager(t)
	defer mgr.Stop(context.Background())
	s, err := mgr.Subscribe(context.Background(), Subscriber{URL: "https://example.com/hook", Secret: "x", Paused: true})
	mustOK(t, err)
	if s.Active {
		t.Fatal("Paused=true got Active=true")
	}
	s2, err := mgr.Subscribe(context.Background(), Subscriber{URL: "https://example.com/hook2", Secret: "x"})
	mustOK(t, err)
	if !s2.Active {
		t.Fatal("default subscriber must be Active")
	}
}

func TestPublish_SkipsPausedSubscribers(t *testing.T) {
	var calls atomic.Int32
	srv := okServer(t, &calls)
	mgr := newTestManager(t)
	defer mgr.Stop(context.Background())
	_, err := mgr.Subscribe(context.Background(), Subscriber{URL: srv.URL, Secret: "x", Paused: true})
	mustOK(t, err)
	if queued, _ := mgr.Publish(context.Background(), "x", []byte("{}")); queued != 0 {
		t.Fatalf("queued=%d for paused subscriber", queued)
	}
	time.Sleep(50 * time.Millisecond)
	if calls.Load() != 0 {
		t.Fatalf("paused subscriber received %d calls", calls.Load())
	}
}

func rotationManager(t *testing.T, sig *SignatureFormat) (*Manager, Subscriber, *capture) {
	t.Helper()
	c := &capture{}
	srv := c.server(t)
	m := New(NewMemoryStore(), Options{AllowPrivateNetworks: true, Signature: sig})
	sub, err := m.Subscribe(context.Background(), Subscriber{URL: srv.URL, Secret: "old-secret"})
	mustOK(t, err)
	return m, sub, c
}

func deliverOne(t *testing.T, m *Manager) {
	t.Helper()
	ctx := context.Background()
	if n, err := m.Publish(ctx, "order.paid", []byte(`{"id":1}`)); err != nil || n != 1 {
		t.Fatalf("Publish = %d, %v", n, err)
	}
	m.tick(ctx)
}

func TestRotationOverlapSignsWithBothSecrets(t *testing.T) {
	m, sub, c := rotationManager(t, nil)
	start := time.Now()
	m.nowFn = func() time.Time { return start }
	rotated, err := m.RotateSecret(context.Background(), sub.ID, "new-secret", time.Hour)
	mustOK(t, err)
	if rotated.Secret != "new-secret" || rotated.PreviousSecret != "old-secret" || !rotated.PreviousSecretUntil.Equal(start.Add(time.Hour)) {
		t.Fatalf("rotated = %+v", rotated)
	}
	deliverOne(t, m)
	during := c.last(t)
	if during.h.Get(NextSignatureHeader) == "" {
		t.Fatal("no next signature during the overlap")
	}
	if p, _ := during.verifies("old-secret"); !p {
		t.Error("old secret does not verify primary during overlap")
	}
	if p, either := during.verifies("new-secret"); p || !either {
		t.Errorf("new secret during overlap: primary=%v either=%v", p, either)
	}
	m.nowFn = func() time.Time { return start.Add(time.Hour) }
	deliverOne(t, m)
	after := c.last(t)
	if after.h.Get(NextSignatureHeader) != "" {
		t.Error("next signature after overlap ended")
	}
	if p, _ := after.verifies("new-secret"); !p {
		t.Error("new secret does not verify primary after overlap")
	}
	if _, either := after.verifies("old-secret"); either {
		t.Error("old secret still verifies after overlap")
	}
}

func TestRotationWithoutOverlapSwitchesAtOnce(t *testing.T) {
	custom := SignatureFormat{Header: "X-Acme-Sig", TimestampHeader: "X-Acme-Ts", Signed: "{timestamp}.{body}"}
	for name, tc := range map[string]struct {
		sig     *SignatureFormat
		overlap time.Duration
	}{
		"zero overlap":   {nil, 0},
		"no next header": {&custom, time.Hour},
	} {
		t.Run(name, func(t *testing.T) {
			m, sub, c := rotationManager(t, tc.sig)
			rotated, err := m.RotateSecret(context.Background(), sub.ID, "new-secret", tc.overlap)
			mustOK(t, err)
			if rotated.PreviousSecret != "" {
				t.Errorf("PreviousSecret = %q", rotated.PreviousSecret)
			}
			deliverOne(t, m)
			got := c.last(t)
			if got.h.Get(NextSignatureHeader) != "" {
				t.Error("next signature without overlap")
			}
			f := defaultSignatureFormat
			if tc.sig != nil {
				f = *tc.sig
			}
			if !f.Verify("new-secret", got.h, got.body, time.Minute) || f.Verify("old-secret", got.h, got.body, time.Minute) {
				t.Error("delivery not signed with new secret alone")
			}
		})
	}
}

func TestRotationRefusals(t *testing.T) {
	m, sub, _ := rotationManager(t, nil)
	ctx := context.Background()
	for name, tc := range map[string]struct {
		next    string
		overlap time.Duration
	}{
		"negative overlap": {"n", -time.Second},
		"overlap too long": {"n", MaxRotationOverlap + time.Second},
		"same secret":      {"old-secret", time.Hour},
		"empty secret":     {"", time.Hour},
	} {
		if _, err := m.RotateSecret(ctx, sub.ID, tc.next, tc.overlap); !errors.Is(err, ErrRefused) {
			t.Errorf("%s: err = %v, want ErrRefused", name, err)
		}
	}
	if _, err := m.RotateSecret(ctx, "missing", "n", 0); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown id: err = %v", err)
	}
	if got, _ := m.store.GetSubscriber(ctx, sub.ID); got.Secret != "old-secret" || got.PreviousSecret != "" {
		t.Errorf("refused rotation changed subscriber: %+v", got)
	}
}

func TestRotateSecretInRefusesOtherScopes(t *testing.T) {
	m := New(NewMemoryStore(), Options{Scoped: true})
	ctx, alice := context.Background(), Scope{Owner: "alice"}
	sub, err := m.SubscribeIn(ctx, alice, Subscriber{URL: "https://example.com/h", Secret: "s1"})
	mustOK(t, err)
	if _, err := m.RotateSecretIn(ctx, Scope{Owner: "bob"}, sub.ID, "evil", 0); !errors.Is(err, ErrNotFound) {
		t.Errorf("bob's rotate = %v, want ErrNotFound", err)
	}
	if got, _ := m.SubscriberIn(ctx, alice, sub.ID); got.Secret != "s1" {
		t.Error("another scope rotated alice's secret")
	}
}

func TestPreviousSecretRoundTripsOnEveryStore(t *testing.T) {
	until := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)
	eachScopedStore(t, func(t *testing.T, s ScopedStore) {
		ctx := context.Background()
		sub := Subscriber{ID: "r1", URL: "https://example.com/h", Secret: "cur", Events: []string{"*"}, Active: true,
			PreviousSecret: "prev", PreviousSecretUntil: until}
		mustOK(t, s.AddSubscriber(ctx, sub))
		got, err := s.GetSubscriber(ctx, "r1")
		if err != nil || got == nil || got.PreviousSecret != "prev" || !got.PreviousSecretUntil.Equal(until) {
			t.Fatalf("read back = %+v, %v", got, err)
		}
		sub.PreviousSecret, sub.PreviousSecretUntil = "", time.Time{}
		mustOK(t, s.AddSubscriber(ctx, sub))
		if got, _ := s.GetSubscriber(ctx, "r1"); got.PreviousSecret != "" || !got.PreviousSecretUntil.IsZero() {
			t.Errorf("cleared previous secret read back as %q until %v", got.PreviousSecret, got.PreviousSecretUntil)
		}
	})

	db := sqltest.OpenMemory(t)
	store, err := NewSQLStore(db, WithSQLSecretCodec(testCodec(t)))
	mustOK(t, err)
	ctx := context.Background()
	mustOK(t, store.AddSubscriber(ctx, Subscriber{
		ID: "sealed", URL: "https://example.com/h", Secret: "cur", Active: true,
		PreviousSecret: "previous-plaintext", PreviousSecretUntil: until,
	}))
	var raw string
	mustOK(t, db.QueryRow("SELECT previous_secret FROM webhook_subscribers WHERE id = 'sealed'").Scan(&raw))
	if raw == "" || strings.Contains(raw, "previous-plaintext") {
		t.Errorf("previous_secret stored as %q, want sealed", raw)
	}
	if got, _ := store.GetSubscriber(ctx, "sealed"); got.PreviousSecret != "previous-plaintext" {
		t.Errorf("sealed previous secret read back as %q", got.PreviousSecret)
	}
}

func TestVerifiersAcceptTheNextHeader(t *testing.T) {
	body, ts := []byte(`{"a":1}`), time.Now().Unix()
	h := http.Header{}
	h.Set(EventHeader, "order.paid")
	h.Set(DeliveryIDHeader, "d1")
	h.Set("X-GoFastr-Timestamp", strconv.FormatInt(ts, 10))
	h.Set(SignatureHeader, SignWithTimestamp("old", ts, "order.paid", "d1", body))
	h.Set(NextSignatureHeader, SignWithTimestamp("new", ts, "order.paid", "d1", body))
	req := httptest.NewRequest(http.MethodPost, "/in", nil)
	req.Header = h
	for _, secret := range []string{"old", "new"} {
		if err := TimestampedVerifier(secret, time.Minute)(req, body); err != nil {
			t.Errorf("TimestampedVerifier(%s) = %v", secret, err)
		}
		if !defaultSignatureFormat.Verify(secret, h, body, time.Minute) {
			t.Errorf("Verify(%s) refused", secret)
		}
	}
	if TimestampedVerifier("other", time.Minute)(req, body) == nil {
		t.Error("third secret verified")
	}
	bad := defaultSignatureFormat
	bad.NextHeader = SignatureHeader
	if bad.Validate() == nil {
		t.Error("NextHeader == Header passed Validate")
	}
}

func TestDeliverySignsInReceiverFormat(t *testing.T) {
	var c capture
	srv := c.server(t)
	f := acmeFormat
	mgr := startFastManager(t, NewMemoryStore(), Options{MaxAttempts: 1, Backoff: []time.Duration{0}, Signature: &f})
	ctx := context.Background()
	_, err := mgr.Subscribe(ctx, Subscriber{URL: srv.URL, Secret: formatSecret})
	mustOK(t, err)
	_, err = mgr.Publish(ctx, "order.created", []byte(`{"id":7}`))
	mustOK(t, err)
	waitFor(t, func() bool { c.mu.Lock(); defer c.mu.Unlock(); return len(c.reqs) > 0 }, 2*time.Second, "no delivery")
	got := c.last(t)
	ts := got.h.Get("X-Acme-Timestamp")
	if _, err := strconv.ParseInt(ts, 10, 64); err != nil {
		t.Fatalf("timestamp header %q is not unix seconds", ts)
	}
	if want := "sha256=" + hexMAC(formatSecret, ts+"."+string(got.body)); got.h.Get("X-Acme-Signature") != want {
		t.Fatalf("signature %q, want %q", got.h.Get("X-Acme-Signature"), want)
	}
	if got.h.Get(SignatureHeader) != "" || got.h.Get("X-GoFastr-Timestamp") != "" {
		t.Errorf("default signature headers sent alongside custom format: %v", got.h)
	}
	if got.h.Get(EventHeader) != "order.created" || got.h.Get(DeliveryIDHeader) == "" || !f.Verify(formatSecret, got.h, got.body, time.Minute) {
		t.Errorf("event/id or verify failed: %v", got.h)
	}
}

func TestDefaultFormatIsSignWithTimestamp(t *testing.T) {
	body := []byte(`{"id":1}`)
	want := "t=1700000000,v1=" + hexMAC(formatSecret, "1700000000\na.b\nd1\n"+string(body))
	if got := SignWithTimestamp(formatSecret, 1700000000, "a.b", "d1", body); got != want {
		t.Fatalf("SignWithTimestamp = %q, want %q", got, want)
	}
	mustOK(t, defaultSignatureFormat.Validate())
}

func TestFormatValidateRefuses(t *testing.T) {
	mustOK(t, acmeFormat.Validate())
	cases := map[string]func(*SignatureFormat){
		"no header":             func(f *SignatureFormat) { f.Header = "" },
		"bad header name":       func(f *SignatureFormat) { f.Header = "X Acme" },
		"reserved header":       func(f *SignatureFormat) { f.Header = "content-type" },
		"duplicate header":      func(f *SignatureFormat) { f.TimestampHeader = "x-acme-signature" },
		"event on event id":     func(f *SignatureFormat) { f.EventHeader = DeliveryIDHeader },
		"no body":               func(f *SignatureFormat) { f.Signed = "{timestamp}" },
		"body twice":            func(f *SignatureFormat) { f.Signed = "{timestamp}.{body}{body}" },
		"no timestamp":          func(f *SignatureFormat) { f.Signed = "{body}" },
		"unknown placeholder":   func(f *SignatureFormat) { f.Signed = "{timestamp}.{id}.{body}" },
		"unclosed brace":        func(f *SignatureFormat) { f.Signed = "{timestamp}.{body" },
		"stray close brace":     func(f *SignatureFormat) { f.Signed = "{timestamp}}.{body}" },
		"prefix body":           func(f *SignatureFormat) { f.Prefix = "{body}" },
		"prefix ts twice":       func(f *SignatureFormat) { f.Prefix = "{timestamp}{timestamp}" },
		"prefix control byte":   func(f *SignatureFormat) { f.Prefix = "sha256=\n" },
		"timestamp unreachable": func(f *SignatureFormat) { f.TimestampHeader = "" },
	}
	for name, mutate := range cases {
		f := acmeFormat
		mutate(&f)
		if f.Validate() == nil {
			t.Errorf("%s: accepted %+v", name, f)
		}
	}
}

func TestNewPanicsOnBadFormat(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("New accepted a format with no {body}")
		}
	}()
	New(NewMemoryStore(), Options{Signature: &SignatureFormat{Header: "X-Sig", TimestampHeader: "X-Ts", Signed: "{timestamp}"}})
}

func TestFormatVerifyRefusesTampering(t *testing.T) {
	body, now := []byte(`{"id":1}`), time.Now().Unix()
	signed := func(ts int64) http.Header {
		h := http.Header{}
		acmeFormat.setHeaders(h, formatSecret, ts, "order.created", "d1", body)
		return h
	}
	h := signed(now)
	if !acmeFormat.Verify(formatSecret, h, body, time.Minute) {
		t.Fatal("genuine request refused")
	}
	moved, plus := h.Clone(), h.Clone()
	moved.Set("X-Acme-Timestamp", strconv.FormatInt(now+1, 10))
	plus.Set("X-Acme-Timestamp", "+"+h.Get("X-Acme-Timestamp"))
	for name, ok := range map[string]bool{
		"altered body":   acmeFormat.Verify(formatSecret, h, []byte(`{"id":2}`), time.Minute),
		"wrong secret":   acmeFormat.Verify("other-secret-0123", h, body, time.Minute),
		"stale ts":       acmeFormat.Verify(formatSecret, signed(now-3600), body, time.Minute),
		"moved ts":       acmeFormat.Verify(formatSecret, moved, body, time.Minute),
		"plus ts":        acmeFormat.Verify(formatSecret, plus, body, time.Minute),
		"blank secret":   acmeFormat.Verify(" ", h, body, time.Minute),
		"zero tolerance": acmeFormat.Verify(formatSecret, h, body, 0),
	} {
		if ok {
			t.Errorf("%s verified", name)
		}
	}
}

func TestFormatVerifyPrefixTimestamp(t *testing.T) {
	stripe := SignatureFormat{Header: "X-Sig", Prefix: "t={timestamp},v1=", Signed: "{timestamp}.{event}.{body}"}
	body, now := []byte(`{}`), time.Now().Unix()
	h := http.Header{}
	stripe.setHeaders(h, formatSecret, now, "ping", "d1", body)
	if !strings.HasPrefix(h.Get("X-Sig"), "t="+strconv.FormatInt(now, 10)+",v1=") || !stripe.Verify(formatSecret, h, body, time.Minute) {
		t.Fatalf("signature %q did not carry timestamp or verify", h.Get("X-Sig"))
	}
	h.Set(EventHeader, "pong")
	if stripe.Verify(formatSecret, h, body, time.Minute) {
		t.Error("relabelled event verified")
	}
	both := stripe
	both.TimestampHeader = "X-Ts"
	hb := http.Header{}
	both.setHeaders(hb, formatSecret, now, "ping", "d1", body)
	if !both.Verify(formatSecret, hb, body, time.Minute) {
		t.Fatal("genuine request with both timestamps refused")
	}
	hb.Set("X-Ts", strconv.FormatInt(now+1, 10))
	if both.Verify(formatSecret, hb, body, time.Minute) {
		t.Error("disagreeing timestamp header verified")
	}
	req := httptest.NewRequest(http.MethodPost, "/hook", nil)
	stripe.setHeaders(req.Header, formatSecret, now, "ping", "d1", body)
	mustOK(t, stripe.Verifier(formatSecret, time.Minute)(req, body))
}

func TestFormatVerifyRequiresConfiguredTimestampHeader(t *testing.T) {
	body := []byte(`{}`)
	for _, prefix := range []string{"sha256=", "ts={timestamp},mac="} {
		t.Run(prefix, func(t *testing.T) {
			f := acmeFormat
			f.Prefix = prefix
			h := http.Header{}
			f.setHeaders(h, formatSecret, time.Now().Unix(), "ping", "d1", body)
			if !f.Verify(formatSecret, h, body, time.Minute) {
				t.Fatal("genuine request refused")
			}
			h.Del(f.TimestampHeader)
			if f.Verify(formatSecret, h, body, time.Minute) {
				t.Error("verified without configured timestamp header")
			}
			h.Set(f.TimestampHeader, "")
			if f.Verify(formatSecret, h, body, time.Minute) {
				t.Error("verified with empty timestamp header")
			}
		})
	}
}

func TestFormatVerifyRequiresExactCustomSignature(t *testing.T) {
	body := []byte(`{}`)
	for _, prefix := range []string{"sha256=", "t={timestamp},v1="} {
		t.Run(prefix, func(t *testing.T) {
			f := acmeFormat
			f.Prefix = prefix
			h := http.Header{}
			f.setHeaders(h, formatSecret, time.Now().Unix(), "ping", "d1", body)
			if !f.Verify(formatSecret, h, body, time.Minute) {
				t.Fatal("genuine request refused")
			}
			h.Set(f.Header, h.Get(f.Header)+",kid=other-key")
			if f.Verify(formatSecret, h, body, time.Minute) {
				t.Error("custom signature verified with unsigned field appended")
			}
		})
	}
}

func TestSubscribeRefusesAuthOnSigHeader(t *testing.T) {
	f := acmeFormat
	mgr := New(NewMemoryStore(), Options{AllowPrivateNetworks: true, Signature: &f})
	_, err := mgr.Subscribe(context.Background(), Subscriber{
		URL: "https://example.com/hook", Secret: formatSecret,
		Auth: Auth{Kind: AuthAPIKey, Header: "x-acme-signature", Token: "key-0123456789"}, // not-a-secret: test fixture
	})
	if !errors.Is(err, errAuthOnSignatureHeader) || !errors.Is(err, ErrRefused) {
		t.Fatalf("Subscribe err = %v", err)
	}
}

func TestStoredAuthOnSigHeaderFails(t *testing.T) {
	var hits atomic.Int32
	srv := statusServer(t, http.StatusNoContent, &hits)
	store := NewMemoryStore()
	f := acmeFormat
	ctx := context.Background()
	mustOK(t, store.AddSubscriber(ctx, Subscriber{
		ID: "s1", URL: srv.URL, Secret: formatSecret, Events: []string{"*"}, Active: true,
		Auth: Auth{Kind: AuthAPIKey, Header: "X-Acme-Timestamp", Token: "key-0123456789"}, // not-a-secret: test fixture
	}))
	mgr := startFastManager(t, store, Options{MaxAttempts: 1, Backoff: []time.Duration{0}, AllowPlaintextAuth: true, Signature: &f})
	_, err := mgr.Publish(ctx, "order.created", []byte(`{}`))
	mustOK(t, err)
	waitFor(t, func() bool {
		ds, _ := store.ListDeliveries(ctx, "s1", 1)
		return len(ds) == 1 && ds[0].Status == StatusDead
	},
		2*time.Second, "delivery never settled dead")
	ds, _ := store.ListDeliveries(ctx, "s1", 1)
	if ds[0].LastError != errAuthOnSignatureHeader.Error() || hits.Load() != 0 {
		t.Errorf("LastError=%q hits=%d", ds[0].LastError, hits.Load())
	}
}

func TestPrefixTimestampAtPrefixEnd(t *testing.T) {
	f := SignatureFormat{Header: "X-Sig", Prefix: "v1,{timestamp}", Signed: "{timestamp}.{body}"}
	body, now := []byte(`{}`), time.Now().Unix()
	for i := int64(0); i < 64; i++ {
		h := http.Header{}
		f.setHeaders(h, formatSecret, now+i%3, "ping", "d1", body)
		mac := h.Get("X-Sig")[len("v1,")+len(strconv.FormatInt(now+i%3, 10)):]
		if mac[0] < '0' || mac[0] > '9' {
			body = append(body, ' ')
			continue
		}
		if !f.Verify(formatSecret, h, body, time.Minute) {
			t.Fatalf("genuine signature %q refused", h.Get("X-Sig"))
		}
		return
	}
	t.Fatal("no MAC starting with a digit found")
}

func TestPrefixDigitAfterTimestamp(t *testing.T) {
	now := time.Now().Unix()
	for _, suffix := range []string{"0,", strconv.FormatInt(now, 10)[:1]} {
		t.Run(suffix, func(t *testing.T) {
			body := []byte(`{}`)
			f := SignatureFormat{Header: "X-Sig", TimestampHeader: "X-Ts", Prefix: "t={timestamp}" + suffix, Signed: "{timestamp}.{body}"}
			mustOK(t, f.Validate())
			h := http.Header{}
			f.setHeaders(h, formatSecret, now, "ping", "d1", body)
			if !f.Verify(formatSecret, h, body, time.Minute) {
				t.Fatalf("genuine signature %q refused", h.Get("X-Sig"))
			}
		})
	}
}

func TestPausedSubscriberSurvivesReadModifySubscribe(t *testing.T) {
	_, sqlStore := openSQLStore(t)
	for name, store := range map[string]Store{"memory": NewMemoryStore(), "sql": sqlStore} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			m := New(store, Options{AllowPrivateNetworks: true})
			_, err := m.Subscribe(ctx, Subscriber{ID: "s1", URL: "https://example.com/h", Secret: "sek", Paused: true})
			mustOK(t, err)
			got, err := store.GetSubscriber(ctx, "s1")
			if err != nil || got == nil || !got.Paused || got.Active {
				t.Fatalf("read back = %+v, %v", got, err)
			}
			got.Secret = "rotated"
			_, err = m.Subscribe(ctx, *got)
			mustOK(t, err)
			if n, _ := m.Publish(ctx, "order.created", []byte(`{}`)); n != 0 {
				t.Fatalf("queued %d deliveries to paused subscriber", n)
			}
		})
	}
}

func TestInboundSettlesRetrySQLiteBusy(t *testing.T) {
	for _, arm := range []string{"processing", "update", "dedupe"} {
		t.Run(arm, func(t *testing.T) {
			ctx, db := context.Background(), openBusySQLite(t)
			store, err := NewSQLInboundStore(db)
			mustOK(t, err)
			now := time.Now().UTC()
			env := InboundEnvelope{ID: "e1", Source: "src", Payload: []byte("{}"), Status: InboundStatusReceived, ReceivedAt: now, UpdatedAt: now}
			mustOK(t, store.AddEnvelope(ctx, env))
			unlocked := holdBusyLock(t, ctx, db)
			switch arm {
			case "processing":
				var ok bool
				if ok, err = store.MarkEnvelopeProcessing(ctx, "e1"); err == nil && !ok {
					err = errors.New("no row matched")
				}
			case "update":
				env.Status = InboundStatusProcessed
				err = store.UpdateEnvelope(ctx, env)
			case "dedupe":
				err = store.RegisterDedupeKey(ctx, "e1", "k")
			}
			mustOK(t, <-unlocked)
			mustOK(t, err)
		})
	}
}

func TestDeliveryRedactsCredentialCutByBodyLimit(t *testing.T) {
	const token = "tok-SUPERSECRETVALUE-0123456789abcdef" // not-a-secret: test fixture credential
	for pad := 20; pad <= 64; pad++ {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(strings.Repeat("x", pad) + r.Header.Get("Authorization") + " tail"))
		}))
		d := deliverOnce(t, Subscriber{URL: srv.URL, Auth: Auth{Kind: AuthBearer, Token: token}}, Options{ResponseBodyLimit: 64})
		srv.Close()
		if strings.Contains(strings.ReplaceAll(d.ResponseBody, redactedCredential, ""), "tok-") || len(d.ResponseBody) > 64 {
			t.Fatalf("pad %d: leaked or over limit: %q", pad, d.ResponseBody)
		}
	}
}

func TestDeliveryRedactsRepeatedCredentialEcho(t *testing.T) {
	token := "tok-" + strings.Repeat("S3CR3T", 11) // not-a-secret: test fixture credential
	for gap := 0; gap <= 70; gap++ {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(token + strings.Repeat("x", gap) + token + "tail"))
		}))
		d := deliverOnce(t, Subscriber{URL: srv.URL, Auth: Auth{Kind: AuthBearer, Token: token}}, Options{ResponseBodyLimit: 64})
		srv.Close()
		if strings.Contains(d.ResponseBody, "S3CR3T") || len(d.ResponseBody) > 64 {
			t.Fatalf("gap %d: leaked or over limit: %q", gap, d.ResponseBody)
		}
	}
}

type failingClaimStore struct{ *MemoryStore }

func (failingClaimStore) DueDeliveries(context.Context, time.Time, int) ([]Delivery, error) {
	return nil, errors.New("db down")
}
func (failingClaimStore) ClaimDueDeliveries(context.Context, time.Time, int, time.Duration) ([]Delivery, error) {
	return nil, errors.New("db down")
}

func TestTickLogsDueDeliveriesError(t *testing.T) {
	var log safeLogBuf
	m := New(failingClaimStore{NewMemoryStore()}, Options{Logger: log.logf})
	m.tick(context.Background())
	if !strings.Contains(log.String(), "db down") {
		t.Fatalf("logs = %q; want the store error", log.String())
	}
}

func seedZeroAttemptFixture(t *testing.T, store Store, now time.Time) {
	t.Helper()
	ctx := context.Background()
	for _, d := range []Delivery{
		{ID: "unset", Status: StatusPending},
		{ID: "cleared", Status: StatusPending, NextAttemptAt: now.Add(time.Hour)},
		{ID: "future", Status: StatusPending, NextAttemptAt: now.Add(time.Hour)},
		{ID: "dead", Status: StatusDead},
		{ID: "success", Status: StatusSuccess},
	} {
		d.SubscriberID, d.Event, d.Payload = "s", "event", []byte(`{}`)
		d.CreatedAt, d.UpdatedAt = now, now
		mustOK(t, store.AddDelivery(ctx, d))
		if d.ID == "cleared" {
			d.NextAttemptAt = time.Time{}
			mustOK(t, store.UpdateDelivery(ctx, d))
		}
	}
}

func runZeroAttemptCase(t *testing.T, store Store, mode string, fetch func(context.Context, Store, time.Time) ([]Delivery, error)) {
	t.Helper()
	now := time.Now().UTC()
	seedZeroAttemptFixture(t, store, now)
	due, err := fetch(context.Background(), store, now)
	mustOK(t, err)
	found := map[string]bool{}
	for _, d := range due {
		found[d.ID] = true
		if mode == "claim" && (d.Attempts != 1 || !d.NextAttemptAt.Equal(now.Add(time.Minute))) {
			t.Fatalf("claim did not lease and count attempt: %+v", d)
		}
	}
	if len(due) != 2 || !found["unset"] || !found["cleared"] {
		t.Fatalf("due IDs = %v, want unset and cleared only", found)
	}
}

func TestZeroAttemptIsDue(t *testing.T) {
	modes := map[string]func(context.Context, Store, time.Time) ([]Delivery, error){
		"due": func(ctx context.Context, s Store, now time.Time) ([]Delivery, error) {
			return s.DueDeliveries(ctx, now, 10)
		},
		"claim": func(ctx context.Context, s Store, now time.Time) ([]Delivery, error) {
			return s.(LeasedStore).ClaimDueDeliveries(ctx, now, 10, time.Minute)
		},
	}
	for mode, fetch := range modes {
		t.Run("memory/"+mode, func(t *testing.T) { runZeroAttemptCase(t, NewMemoryStore(), mode, fetch) })
		t.Run("sql/"+mode, func(t *testing.T) { _, s := openSQLStore(t); runZeroAttemptCase(t, s, mode, fetch) })
	}
}

type errDeliveryUpdateStore struct{ *MemoryStore }

func (errDeliveryUpdateStore) UpdateDelivery(context.Context, Delivery) error {
	return errors.New("db update down")
}

func TestManager_DeliveryUpdateFailureLogged(t *testing.T) {
	srv := okServer(t, nil)
	var log safeLogBuf
	mgr := New(&errDeliveryUpdateStore{MemoryStore: NewMemoryStore()}, Options{
		MaxAttempts: 1, Backoff: []time.Duration{0}, PollInterval: time.Hour, AllowPrivateNetworks: true, Logger: log.logf,
	})
	ctx := context.Background()
	_, err := mgr.Subscribe(ctx, Subscriber{URL: srv.URL, Secret: "x"})
	mustOK(t, err)
	_, err = mgr.Publish(ctx, "evt", []byte(`{}`))
	mustOK(t, err)
	mgr.tick(ctx)
	if log.String() == "" {
		t.Fatal("delivery-state update failure was not logged")
	}
}

type failOnFailedEnvelopeStore struct{ envs map[string]InboundEnvelope }

func (s *failOnFailedEnvelopeStore) AddEnvelope(_ context.Context, e InboundEnvelope) error {
	if s.envs == nil {
		s.envs = map[string]InboundEnvelope{}
	}
	s.envs[e.ID] = e
	return nil
}
func (s *failOnFailedEnvelopeStore) GetEnvelope(_ context.Context, id string) (*InboundEnvelope, error) {
	e, ok := s.envs[id]
	if !ok {
		return nil, nil
	}
	return &e, nil
}
func (s *failOnFailedEnvelopeStore) UpdateEnvelope(_ context.Context, e InboundEnvelope) error {
	if e.Status == InboundStatusFailed {
		return errors.New("db update down")
	}
	s.envs[e.ID] = e
	return nil
}
func (*failOnFailedEnvelopeStore) ListEnvelopes(context.Context, string, int) ([]InboundEnvelope, error) {
	return nil, nil
}
func (*failOnFailedEnvelopeStore) SeenDedupeKey(context.Context, string, string) (bool, error) {
	return false, nil
}

func TestProcessInbound_FailedStateUpdateLogged(t *testing.T) {
	store := &failOnFailedEnvelopeStore{}
	now := time.Now()
	_ = store.AddEnvelope(context.Background(), InboundEnvelope{
		ID: "env-x", Source: "github", Status: InboundStatusReceived, Payload: []byte(`{}`), ReceivedAt: now, UpdatedAt: now,
	})
	var log safeLogBuf
	boom := errors.New("downstream exploded")
	h := ProcessInbound(store, func(context.Context, InboundEnvelope) error { return boom }, WithProcessInboundLogger(log.logf))
	payload, _ := json.Marshal(map[string]string{"envelope_id": "env-x"})
	if err := h(context.Background(), queue.Job{Payload: payload}); !errors.Is(err, boom) {
		t.Fatalf("returned err = %v, want %v", err, boom)
	}
	if log.String() == "" {
		t.Fatal("failed-state update failure was not logged")
	}
}

type projectionApp struct {
	app              *framework.App
	store            *MemoryStore
	global, aliceSub Subscriber
}

func newProjectionApp(t *testing.T, opts ...BridgeOption) projectionApp {
	t.Helper()
	db := sqltest.OpenMemory(t)
	owner.SetExtractor(func(ctx context.Context) (any, bool) { return handler.GetUser(ctx) })
	t.Cleanup(func() { owner.SetExtractor(nil) })
	app := framework.NewApp(framework.WithDB(db), framework.WithoutDefaultMiddleware())
	app.Entity("orders", entity.EntityConfig{
		Table: "orders",
		Fields: []schema.Field{
			{Name: "title", Type: schema.String},
			{Name: "internal_note", Type: schema.String, Hidden: true},
			{Name: "card", Type: schema.String, Mask: func(context.Context, any) any { return "****" }},
			{Name: "user_id", Type: schema.String},
		},
		Scope: &entity.ScopeConfig{OwnerField: "user_id"},
	})
	mustOK(t, framework.AutoMigrate(db, app.Registry))
	ctx, store := context.Background(), NewMemoryStore()
	m := New(store, Options{Scoped: true, Logger: func(string, ...any) {}})
	global, err := m.Subscribe(ctx, Subscriber{URL: "https://example.com/app", Secret: "x"})
	mustOK(t, err)
	aliceSub, err := m.SubscribeIn(ctx, Scope{Owner: "alice"}, Subscriber{URL: "https://example.com/alice", Secret: "x"})
	mustOK(t, err)
	t.Cleanup(BridgeWithOptions(app.Events(), m, nil, opts...))
	return projectionApp{app: app, store: store, global: global, aliceSub: aliceSub}
}

func (p projectionApp) createAsAlice(t *testing.T) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/orders",
		strings.NewReader(`{"title":"t","internal_note":"SECRET-NOTE","card":"4111111111111111"}`))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(handler.SetUser(req.Context(), "alice"))
	rec := httptest.NewRecorder()
	p.app.Router().ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create = %d %s", rec.Code, rec.Body.String())
	}
}

func (p projectionApp) settle(t *testing.T, want int) {
	t.Helper()
	p.waitFor(t, p.global, want)
	if got := len(p.payloads(t, p.global)); got != want {
		t.Fatalf("global got %d deliveries, want %d", got, want)
	}
}

func (p projectionApp) waitFor(t *testing.T, sub Subscriber, want int) {
	t.Helper()
	waitFor(t, func() bool { return len(p.payloads(t, sub)) >= want }, 3*time.Second, "projection deliveries")
}

func (p projectionApp) payloads(t *testing.T, sub Subscriber) []string {
	t.Helper()
	ds, err := p.store.ListDeliveries(context.Background(), sub.ID, 0)
	mustOK(t, err)
	out := make([]string, 0, len(ds))
	for _, d := range ds {
		out = append(out, string(d.Payload))
	}
	return out
}

func signInOwner(ctx context.Context, s Scope) context.Context {
	if s.Owner == "" {
		return ctx
	}
	return handler.SetUser(ctx, s.Owner)
}

func TestScopedBridgeDeliversTheReadShape(t *testing.T) {
	var p projectionApp
	p = newProjectionApp(t, WithBridgeViewer(signInOwner), WithBridgeProjector(func(ctx context.Context, ev event.Event) (event.Event, bool) {
		return p.app.ProjectEvent(ctx, ev)
	}))
	p.app.HookRegistry("orders").RegisterHook(hook.AfterGet, func(ctx context.Context, data any) error {
		if gp, ok := data.(*hook.GetPayload); ok && gp.Result != nil {
			who, _ := handler.GetUser(ctx)
			gp.Result["read_by"] = who
		}
		return nil
	})
	p.createAsAlice(t)
	p.settle(t, 1)
	p.waitFor(t, p.aliceSub, 1)
	got := p.payloads(t, p.aliceSub)
	if len(got) != 1 || strings.Contains(got[0], "4111111111111111") || !strings.Contains(got[0], `"card":"****"`) || !strings.Contains(got[0], `"read_by":"alice"`) {
		t.Errorf("alice payload = %v", got)
	}
	if app := p.payloads(t, p.global); len(app) != 1 || !strings.Contains(app[0], "4111111111111111") || strings.Contains(app[0], "read_by") {
		t.Errorf("app subscriber payload = %v", app)
	}
}

func TestScopedBridgeWithoutViewerFailsClosed(t *testing.T) {
	var p projectionApp
	p = newProjectionApp(t, WithBridgeProjector(func(ctx context.Context, ev event.Event) (event.Event, bool) {
		return p.app.ProjectEvent(ctx, ev)
	}))
	p.createAsAlice(t)
	p.settle(t, 1)
	if got := p.payloads(t, p.aliceSub); len(got) != 0 {
		t.Errorf("anonymous projection reached alice: %v", got)
	}
}

func TestScopedBridgeRedactsAfterProjecting(t *testing.T) {
	var p projectionApp
	p = newProjectionApp(t, WithBridgeViewer(signInOwner),
		WithBridgeProjector(func(ctx context.Context, ev event.Event) (event.Event, bool) {
			return p.app.ProjectEvent(ctx, ev)
		}),
		WithBridgeRedactor(func(_ string, ev event.Event) event.Event {
			data := map[string]any{}
			for k, v := range ev.Data.(map[string]any) {
				data[k] = v
			}
			rec := map[string]any{}
			for k, v := range data["record"].(map[string]any) {
				if k != "title" {
					rec[k] = v
				}
			}
			data["record"] = rec
			ev.Data = data
			return ev
		}))
	p.createAsAlice(t)
	p.settle(t, 1)
	p.waitFor(t, p.aliceSub, 1)
	got := p.payloads(t, p.aliceSub)
	if len(got) != 1 || strings.Contains(got[0], `"title"`) || !strings.Contains(got[0], `"card":"****"`) {
		t.Errorf("alice payload = %v", got)
	}
}

type viewerKey struct{}

func TestScopedBridgeProjectsLazilyPerScope(t *testing.T) {
	ctx, store := context.Background(), NewMemoryStore()
	m := New(store, Options{Scoped: true, Logger: func(string, ...any) {}})
	global, _ := m.Subscribe(ctx, Subscriber{URL: "https://example.com/app", Secret: "x"})
	var subs []Subscriber
	for _, sc := range []Scope{{Tenant: "t1"}, {Tenant: "t1"}, {Owner: "u1", Tenant: "t1"}, {Owner: "u2", Tenant: "t1"}} {
		sub, err := m.Subscribe(ctx, Subscriber{URL: "https://example.com/h", Secret: "x", Owner: sc.Owner, Tenant: sc.Tenant})
		mustOK(t, err)
		subs = append(subs, sub)
	}
	var viewed []Scope
	var tenants []string
	bus := event.NewEventBus()
	defer BridgeWithOptions(bus, m, []string{event.EntityCreated},
		WithBridgeViewer(func(ctx context.Context, s Scope) context.Context {
			tenants = append(tenants, tenant.GetTenantID(ctx))
			return context.WithValue(ctx, viewerKey{}, s)
		}),
		WithBridgeProjector(func(ctx context.Context, ev event.Event) (event.Event, bool) {
			s := ctx.Value(viewerKey{}).(Scope)
			viewed = append(viewed, s)
			if s.Owner == "u1" {
				ev.Data = map[string]any{"unmarshalable": make(chan int)}
			}
			return ev, s.Tenant == "t1" && s.Owner != "u2"
		}))()
	emit := func(own, tnt string) {
		_ = bus.Emit(ctx, event.Event{Type: event.EntityCreated, Data: map[string]any{
			event.DataKeyOwnerID: own, event.DataKeyTenantID: tnt, "record": map[string]any{"id": 1},
		}})
	}
	emit("u9", "t2")
	if len(viewed) != 0 {
		t.Errorf("unadmitted event projected %d times", len(viewed))
	}
	emit("u1", "t1")
	if len(viewed) != 2 || !slices.Contains(viewed, Scope{Tenant: "t1"}) || !slices.Contains(viewed, Scope{Owner: "u1", Tenant: "t1"}) {
		t.Errorf("projected for %v", viewed)
	}
	for _, tn := range tenants {
		if tn != "t1" {
			t.Errorf("viewer tenant = %q, want t1", tn)
		}
	}
	emit("u2", "t1")
	count := func(s Subscriber) int { ds, _ := store.ListDeliveries(ctx, s.ID, 0); return len(ds) }
	if count(global) != 3 || count(subs[0]) != 2 || count(subs[1]) != 2 || count(subs[2]) != 0 || count(subs[3]) != 0 {
		t.Errorf("counts = global:%d s0:%d s1:%d s2:%d s3:%d", count(global), count(subs[0]), count(subs[1]), count(subs[2]), count(subs[3]))
	}
}

func TestScopedBridgeWithoutProjectorSkipsScoped(t *testing.T) {
	p := newProjectionApp(t)
	p.createAsAlice(t)
	p.settle(t, 1)
	if got := p.payloads(t, p.aliceSub); len(got) != 0 {
		t.Errorf("alice got %d deliveries with no projector", len(got))
	}
}

func TestScopedBridgeHonoursReadHooks(t *testing.T) {
	var p projectionApp
	p = newProjectionApp(t, WithBridgeViewer(signInOwner), WithBridgeProjector(func(ctx context.Context, ev event.Event) (event.Event, bool) {
		return p.app.ProjectEvent(ctx, ev)
	}))
	p.app.HookRegistry("orders").RegisterHook(hook.BeforeGet, func(ctx context.Context, _ any) error {
		if who, _ := handler.GetUser(ctx); who != "auditor" {
			return errors.New("only the auditor reads orders")
		}
		return nil
	})
	p.createAsAlice(t)
	p.settle(t, 1)
	if got := p.payloads(t, p.aliceSub); len(got) != 0 {
		t.Errorf("row hidden by BeforeGet reached alice: %v", got)
	}
}

func TestProjectEventRefusesUnknownEntity(t *testing.T) {
	app := framework.NewApp(framework.WithDB(sqltest.OpenMemory(t)), framework.WithoutDefaultMiddleware())
	ctx := context.Background()
	if _, ok := app.ProjectEvent(ctx, event.Event{Type: event.EntityCreated, Data: map[string]any{event.DataKeyEntity: "nope"}}); ok {
		t.Error("unregistered entity was shown")
	}
	if _, ok := app.ProjectEvent(ctx, event.Event{Type: event.EntityCreated, Data: map[string]any{}}); ok {
		t.Error("unnamed entity was shown")
	}
	if got, ok := app.ProjectEvent(ctx, event.Event{Type: "order.paid", Data: map[string]any{"total": 3}}); !ok || got.Type != "order.paid" {
		t.Errorf("custom event = %+v, %v", got, ok)
	}
}

func TestBridgeReportsWhatItCouldNotMarshalOrPublish(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryStore()
	mgr := New(store, Options{AllowPrivateNetworks: true})
	sub, err := mgr.Subscribe(ctx, Subscriber{URL: "https://example.com/hook", Secret: "s"})
	mustOK(t, err)
	const unnameable = "order\x00paid"
	var reports []string
	note := func(kind string) func(string, error) {
		return func(eventType string, err error) { reports = append(reports, kind+" "+eventType+": "+err.Error()) }
	}
	emit := func(bus *event.EventBus) {
		_ = bus.Emit(ctx, event.Event{Type: "order.paid", Data: map[string]any{"reply": make(chan int)}})
		_ = bus.Emit(ctx, event.Event{Type: unnameable, Data: map[string]any{"id": 1}})
	}
	quiet := event.NewEventBus()
	defer Bridge(quiet, mgr, "order.paid", unnameable)()
	emit(quiet)
	if len(reports) != 0 {
		t.Fatalf("a bridge with no callbacks reported %v", reports)
	}
	loud := event.NewEventBus()
	defer BridgeWithOptions(loud, mgr, []string{"order.paid", unnameable}, WithBridgeMarshalError(note("marshal")), WithBridgePublishError(note("publish")))()
	emit(loud)
	if len(reports) != 2 || !strings.HasPrefix(reports[0], "marshal order.paid: json: unsupported type") ||
		reports[1] != "publish "+unnameable+": webhook: event name contains forbidden control character" {
		t.Fatalf("reports = %q", reports)
	}
	if ds, err := store.ListDeliveries(ctx, sub.ID, 10); err != nil || len(ds) != 0 {
		t.Fatalf("events the bridge could not send were queued: %+v, %v", ds, err)
	}
}

func TestScopedDeliveryCanBeReadReplayedAndNotTestedWhilePaused(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryStore()
	m := New(store, Options{Scoped: true, AuthorizeScoped: func(context.Context, Subscriber, string) bool { return true }})
	plain := New(NewMemoryStore(), Options{})
	if !m.Scoped() || !m.AuthorizesScoped() || plain.Scoped() || plain.AuthorizesScoped() {
		t.Fatalf("Scoped/AuthorizesScoped = %t/%t and %t/%t", m.Scoped(), m.AuthorizesScoped(), plain.Scoped(), plain.AuthorizesScoped())
	}
	alice := Scope{Owner: "alice", Tenant: "t1"}
	sub, err := m.SubscribeIn(ctx, alice, Subscriber{URL: "https://example.com/h", Secret: "x"})
	mustOK(t, err)
	now := time.Now().UTC()
	mustOK(t, store.AddDelivery(ctx, Delivery{ID: "d-dead", SubscriberID: sub.ID, Event: "order.paid", Payload: []byte(`{}`), Status: StatusDead, Attempts: 6, LastError: "410", CreatedAt: now, UpdatedAt: now, Owner: "alice"}))
	got, err := m.DeliveryIn(ctx, alice, "d-dead")
	if err != nil || got.ID != "d-dead" || got.Status != StatusDead || got.LastError != "410" {
		t.Fatalf("DeliveryIn = %+v, %v", got, err)
	}
	if err := m.ReplayIn(ctx, Scope{Owner: "bob", Tenant: "t1"}, "d-dead"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("another owner's ReplayIn = %v, want ErrNotFound", err)
	}
	mustOK(t, m.ReplayIn(ctx, alice, "d-dead"))
	if again, _ := m.DeliveryIn(ctx, alice, "d-dead"); again.Status != StatusPending || again.Attempts != 0 || again.LastError != "" {
		t.Fatalf("after ReplayIn the delivery is %+v, want pending with no attempts", again)
	}
	sub.Paused = true
	_, err = m.SubscribeIn(ctx, alice, sub)
	mustOK(t, err)
	if _, err := m.TestIn(ctx, alice, sub.ID); !errors.Is(err, ErrPaused) {
		t.Fatalf("TestIn on a paused subscriber = %v, want ErrPaused", err)
	}
	if ds, _ := store.ListDeliveries(ctx, sub.ID, 10); len(ds) != 1 {
		t.Fatalf("a refused test queued a delivery: %+v", ds)
	}
}

func TestMemoryStoresAnswerTheirEdges(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryStore()
	if d, err := store.GetDelivery(ctx, "never-queued"); d != nil || err != nil {
		t.Fatalf("GetDelivery of an unknown id = %+v, %v; want nil, nil", d, err)
	}
	now := time.Now().UTC()
	for i := range 40 {
		mustOK(t, store.AddDelivery(ctx, Delivery{ID: fmt.Sprintf("d%02d", i), SubscriberID: "s", Event: "order.paid", Status: StatusPending, NextAttemptAt: now.Add(-time.Minute), CreatedAt: now, UpdatedAt: now}))
	}
	claimed, err := store.ClaimDueDeliveries(ctx, now, 0, 0)
	if err != nil || len(claimed) != 32 || !claimed[0].claimedUntil.Equal(now.Add(30*time.Second)) {
		t.Fatalf("a claim with no limit or lease took %d, %v; want 32 leased for 30s", len(claimed), err)
	}
	if _, err := store.ClaimDueDeliveries(ctx, now, 1, -time.Second); err == nil || !strings.Contains(err.Error(), "leasePeriod must be >= 0") {
		t.Fatalf("a claim with a negative lease = %v", err)
	}

	inbound := NewMemoryInboundStore()
	for i, status := range []string{InboundStatusReceived, InboundStatusProcessed, InboundStatusReceived} {
		mustOK(t, inbound.AddEnvelope(ctx, InboundEnvelope{ID: fmt.Sprintf("e%d", i), Source: "github", Status: status, ReceivedAt: now.Add(time.Duration(i) * time.Minute)}))
	}
	newest, err := inbound.ListEnvelopes(ctx, InboundStatusReceived, 1)
	if err != nil || len(newest) != 1 || newest[0].ID != "e2" {
		t.Fatalf("ListEnvelopes(received, 1) = %+v, %v; want the newest received one", newest, err)
	}
	if all, _ := inbound.ListEnvelopes(ctx, "", 0); len(all) != 3 || all[0].ID != "e2" || all[2].ID != "e0" {
		t.Fatalf("ListEnvelopes of everything = %+v, want newest first", all)
	}
	if seen, err := inbound.SeenDedupeKey(ctx, "github", ""); seen || err != nil {
		t.Fatalf("SeenDedupeKey of no key = %t, %v", seen, err)
	}
}
