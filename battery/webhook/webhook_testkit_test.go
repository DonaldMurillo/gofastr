package webhook

import (
	"bufio"
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/queue"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

var (
	utcBase      = time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)
	zoneW        = time.FixedZone("W", -10*3600)
	zoneE        = time.FixedZone("E", 10*3600)
	blankSecrets = []string{"", " ", "\t", " \n "}
	scopeMatrix  = []Scope{
		{}, {Owner: "a"}, {Owner: "b"}, {Tenant: "t1"}, {Tenant: "t2"},
		{Owner: "a", Tenant: "t1"}, {Owner: "a", Tenant: "t2"}, {Owner: "b", Tenant: "t1"},
	}
	_ LeasedStore     = (*SQLStore)(nil)
	_ LeasedStore     = (*MemoryStore)(nil)
	_ ReplayableStore = (*MemoryStore)(nil)
	_ ReplayableStore = (*SQLStore)(nil)
)

const formatSecret = "whsec-test-0123456789" // not-a-secret: test fixture

var acmeFormat = SignatureFormat{
	Header: "X-Acme-Signature", TimestampHeader: "X-Acme-Timestamp", Prefix: "sha256=", Signed: "{timestamp}.{body}",
}

func mustOK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func openSQLStore(t *testing.T) (*sql.DB, *SQLStore) {
	t.Helper()
	db := sqltest.OpenMemory(t)
	s, err := NewSQLStore(db, WithSQLAllowPlaintext())
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	return db, s
}

func openPlaintext(t *testing.T, db *sql.DB) *SQLStore {
	t.Helper()
	s, err := NewSQLStore(db, WithSQLAllowPlaintext())
	mustOK(t, err)
	return s
}

func openScopedSQLite(t *testing.T) *SQLStore {
	t.Helper()
	s, err := NewSQLStore(sqltest.OpenMemory(t), WithSQLAllowPlaintext(), WithSQLScoping())
	mustOK(t, err)
	return s
}

func openInboundSQLStore(t *testing.T) (*sql.DB, *SQLInboundStore) {
	t.Helper()
	db := sqltest.OpenMemory(t)
	s, err := NewSQLInboundStore(db)
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	return db, s
}

func openBusySQLite(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite3", "file:"+filepath.ToSlash(filepath.Join(t.TempDir(), "busy.db"))+"?_busy_timeout=1&_journal_mode=WAL")
	mustOK(t, err)
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(3)
	return db
}

func holdBusyLock(t *testing.T, ctx context.Context, db *sql.DB) <-chan error {
	t.Helper()
	blocker, err := db.Conn(ctx)
	mustOK(t, err)
	t.Cleanup(func() { _ = blocker.Close() })
	_, err = blocker.ExecContext(ctx, "BEGIN IMMEDIATE")
	mustOK(t, err)
	unlocked := make(chan error, 1)
	time.AfterFunc(75*time.Millisecond, func() {
		_, err := blocker.ExecContext(ctx, "ROLLBACK")
		unlocked <- err
	})
	return unlocked
}

func testCodec(t *testing.T) SecretCodec {
	t.Helper()
	c, err := NewAESGCMSecretCodec([]byte("0123456789abcdef0123456789abcdef"))
	mustOK(t, err)
	return c
}

func newTestManager(t *testing.T) *Manager {
	t.Helper()
	mgr := New(NewMemoryStore(), Options{
		MaxAttempts: 1, Backoff: []time.Duration{0}, PollInterval: 5 * time.Millisecond, AllowPrivateNetworks: true,
	})
	mgr.Start()
	return mgr
}

func waitFor(t *testing.T, fn func() bool, max time.Duration, msg string) {
	t.Helper()
	for deadline := time.Now().Add(max); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if fn() {
			return
		}
	}
	t.Fatalf("timed out: %s", msg)
}

func okServer(t *testing.T, hits *atomic.Int32) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if hits != nil {
			hits.Add(1)
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func statusServer(t *testing.T, code int, hits *atomic.Int32) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if hits != nil {
			hits.Add(1)
		}
		w.WriteHeader(code)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func loopbackScoped(m *Manager) {
	m.scopedClient, m.scopedCredClient = m.opts.HTTPClient, m.credClient
}

func storeScoped(t *testing.T, m *Manager, s Scope, sub Subscriber) Subscriber {
	t.Helper()
	if sub.ID == "" {
		sub.ID = newID()
	}
	if len(sub.Events) == 0 {
		sub.Events = []string{"*"}
	}
	sub.Owner, sub.Tenant, sub.Active, sub.Created = s.Owner, s.Tenant, !sub.Paused, m.nowFn()
	mustOK(t, m.store.AddSubscriber(context.Background(), sub))
	return sub
}

func eachLeasedStore(t *testing.T, body func(t *testing.T, s LeasedStore)) {
	t.Helper()
	for _, tc := range []struct {
		name string
		open func(t *testing.T) LeasedStore
	}{
		{"memory", func(*testing.T) LeasedStore { return NewMemoryStore() }},
		{"sqlite", func(t *testing.T) LeasedStore { _, s := openSQLStore(t); return s }},
		{"postgres", func(t *testing.T) LeasedStore { return openPlaintext(t, pgtest.DB(t)) }},
	} {
		t.Run(tc.name, func(t *testing.T) { body(t, tc.open(t)) })
	}
}

func eachScopedStore(t *testing.T, body func(t *testing.T, s ScopedStore)) {
	t.Helper()
	for _, tc := range []struct {
		name string
		open func(t *testing.T) ScopedStore
	}{
		{"memory", func(*testing.T) ScopedStore { return NewMemoryStore() }},
		{"sqlite", func(t *testing.T) ScopedStore { return openScopedSQLite(t) }},
		{"postgres", func(t *testing.T) ScopedStore {
			s, err := NewSQLStore(pgtest.DB(t), WithSQLAllowPlaintext(), WithSQLScoping())
			mustOK(t, err)
			return s
		}},
	} {
		t.Run(tc.name, func(t *testing.T) { body(t, tc.open(t)) })
	}
}

func eachInboundStore(t *testing.T, body func(t *testing.T, s InboundStore)) {
	t.Helper()
	for _, tc := range []struct {
		name string
		open func(t *testing.T) InboundStore
	}{
		{"memory", func(*testing.T) InboundStore { return NewMemoryInboundStore() }},
		{"sqlite", func(t *testing.T) InboundStore { _, s := openInboundSQLStore(t); return s }},
		{"postgres", func(t *testing.T) InboundStore {
			s, err := NewSQLInboundStore(pgtest.DB(t))
			mustOK(t, err)
			return s
		}},
	} {
		t.Run(tc.name, func(t *testing.T) { body(t, tc.open(t)) })
	}
}

func forWebhookSQL(t *testing.T, check func(*testing.T, *sql.DB, *SQLStore)) {
	t.Helper()
	t.Run("sqlite", func(t *testing.T) {
		db, store := openSQLStore(t)
		check(t, db, store)
	})
	t.Run("postgres", func(t *testing.T) {
		db := pgtest.DB(t)
		check(t, db, openPlaintext(t, db))
	})
}

func deliveryTransport(mgr *Manager) (*http.Transport, bool) {
	rt := mgr.opts.HTTPClient.Transport
	if u, ok := rt.(interface{ Unwrap() http.RoundTripper }); ok {
		rt = u.Unwrap()
	}
	tr, ok := rt.(*http.Transport)
	return tr, ok
}

func claimOne(t *testing.T, s LeasedStore, now time.Time) Delivery {
	t.Helper()
	got, err := s.ClaimDueDeliveries(context.Background(), now, 10, time.Minute)
	if err != nil || len(got) != 1 {
		t.Fatalf("claim at %v = %v, %v; want one delivery", now, got, err)
	}
	return got[0]
}

func pendingDelivery(id string, at time.Time) Delivery {
	return Delivery{ID: id, SubscriberID: "s", Event: "e", Payload: []byte("p"),
		Status: StatusPending, NextAttemptAt: at, CreatedAt: at, UpdatedAt: at}
}

func addPendingAt(t *testing.T, s Store, id string, at time.Time) {
	t.Helper()
	mustOK(t, s.AddDelivery(context.Background(), pendingDelivery(id, at)))
}

func listDelivery(s Store, id string) (Delivery, error) {
	all, err := s.ListDeliveries(context.Background(), "", 100)
	if err != nil {
		return Delivery{}, err
	}
	for _, d := range all {
		if d.ID == id {
			return d, nil
		}
	}
	return Delivery{}, nil
}

func findDelivery(t *testing.T, s Store, id string) Delivery {
	t.Helper()
	all, err := s.ListDeliveries(context.Background(), "", 100)
	mustOK(t, err)
	for _, d := range all {
		if d.ID == id {
			return d
		}
	}
	t.Fatalf("delivery %q not found", id)
	return Delivery{}
}

func deliveryIDs(rows []Delivery) []string {
	ids := make([]string, 0, len(rows))
	for _, d := range rows {
		ids = append(ids, d.ID)
	}
	return ids
}

func subscriberIDs(subs []Subscriber) []string {
	out := make([]string, 0, len(subs))
	for _, s := range subs {
		out = append(out, s.ID)
	}
	return out
}

func hexMAC(secret, material string) string {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte(material))
	return hex.EncodeToString(m.Sum(nil))
}

func ghSignature(body []byte, secret string) string { return "sha256=" + hexMAC(secret, string(body)) }

func newIngestRequest(method, body string, headers map[string]string) *http.Request {
	req := httptest.NewRequest(method, "/hook", strings.NewReader(body))
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	return req
}

func signedHeaders(body []byte, secret string) map[string]string {
	return map[string]string{SignatureHeader: SignWithTimestamp(secret, time.Now().Unix(), "", "", body)}
}

func sampleEnvelope(id string) InboundEnvelope {
	now := time.Now().UTC().Truncate(time.Second)
	return InboundEnvelope{
		ID: id, Source: "github", DedupeKey: "del-" + id,
		Headers: map[string]string{"X-Github-Event": "push"}, Payload: []byte(`{"event":"push"}`),
		Status: InboundStatusReceived, ReceivedAt: now, UpdatedAt: now,
	}
}

func respID(t *testing.T, body []byte) string {
	t.Helper()
	var m struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(body, &m); err != nil || m.ID == "" {
		t.Fatalf("decode id from %q: %v", body, err)
	}
	return m.ID
}

func jobEnvelopeID(t *testing.T, j queue.Job) string {
	t.Helper()
	var p struct {
		EnvelopeID string `json:"envelope_id"`
	}
	mustOK(t, json.Unmarshal(j.Payload, &p))
	return p.EnvelopeID
}

func deliverOnce(t *testing.T, sub Subscriber, opts Options) Delivery {
	t.Helper()
	opts.AllowPrivateNetworks, opts.AllowPlaintextAuth, opts.MaxAttempts = true, true, 3
	opts.Backoff = []time.Duration{time.Hour}
	store := NewMemoryStore()
	mgr := New(store, opts)
	ctx := context.Background()
	if sub.Secret == "" {
		sub.Secret = "shh"
	}
	saved, err := mgr.Subscribe(ctx, sub)
	mustOK(t, err)
	if n, err := mgr.Publish(ctx, "orders.created", []byte(`{"id":1}`)); err != nil || n != 1 {
		t.Fatalf("publish = %d, %v", n, err)
	}
	mgr.tick(ctx)
	ds, err := store.ListDeliveries(ctx, saved.ID, 0)
	if err != nil || len(ds) != 1 {
		t.Fatalf("deliveries = %v, %v", ds, err)
	}
	return ds[0]
}

type capture struct {
	mu   sync.Mutex
	reqs []captured
}

type captured struct {
	h    http.Header
	body []byte
}

func (c *capture) server(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		c.mu.Lock()
		c.reqs = append(c.reqs, captured{h: r.Header.Clone(), body: body})
		c.mu.Unlock()
	}))
	t.Cleanup(srv.Close)
	return srv
}

func (c *capture) last(t *testing.T) captured {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.reqs) == 0 {
		t.Fatal("no delivery arrived")
	}
	return c.reqs[len(c.reqs)-1]
}

func (r captured) verifies(secret string) (primary, either bool) {
	ev, id := r.h.Get(EventHeader), r.h.Get(DeliveryIDHeader)
	return VerifyTimestamped(secret, r.h.Get(SignatureHeader), ev, id, r.body, 24*time.Hour),
		VerifyRequest(secret, r.h, ev, id, r.body, 24*time.Hour)
}

type headerCatcher struct {
	mu   sync.Mutex
	seen []http.Header
}

func (c *headerCatcher) handler(status int, body string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		c.seen = append(c.seen, r.Header.Clone())
		c.mu.Unlock()
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	})
}

func (c *headerCatcher) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.seen)
}

func (c *headerCatcher) last(t *testing.T) http.Header {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.seen) == 0 {
		t.Fatal("no request received")
	}
	return c.seen[len(c.seen)-1]
}

type stubQueue struct {
	mu   sync.Mutex
	jobs []queue.Job
	err  error
}

func (q *stubQueue) Enqueue(_ context.Context, job queue.Job) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.err != nil {
		return q.err
	}
	q.jobs = append(q.jobs, job)
	return nil
}
func (*stubQueue) Dequeue(context.Context, ...string) (queue.Job, error) {
	return queue.Job{}, queue.ErrNoJob
}
func (*stubQueue) Ack(context.Context, queue.Job) error  { return nil }
func (*stubQueue) Nack(context.Context, queue.Job) error { return nil }
func (*stubQueue) Close() error                          { return nil }
func (q *stubQueue) count() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.jobs)
}

type hookQueue struct {
	stubQueue
	onEnqueue func(queue.Job)
}

func (q *hookQueue) Enqueue(ctx context.Context, job queue.Job) error {
	if err := q.stubQueue.Enqueue(ctx, job); err != nil {
		return err
	}
	q.onEnqueue(job)
	return nil
}

type hangUpQueue struct {
	stubQueue
	hangUp context.CancelFunc
}

func (q *hangUpQueue) Enqueue(ctx context.Context, job queue.Job) error {
	defer q.hangUp()
	return q.stubQueue.Enqueue(ctx, job)
}

type storeOnly struct{ Store }

type unleasedStore struct{}

func (unleasedStore) AddSubscriber(context.Context, Subscriber) error            { return nil }
func (unleasedStore) GetSubscriber(context.Context, string) (*Subscriber, error) { return nil, nil }
func (unleasedStore) ListSubscribers(context.Context) ([]Subscriber, error)      { return nil, nil }
func (unleasedStore) DeleteSubscriber(context.Context, string) error             { return nil }
func (unleasedStore) AddDelivery(context.Context, Delivery) error                { return nil }
func (unleasedStore) UpdateDelivery(context.Context, Delivery) error             { return nil }
func (unleasedStore) ListDeliveries(context.Context, string, int) ([]Delivery, error) {
	return nil, nil
}
func (unleasedStore) DueDeliveries(context.Context, time.Time, int) ([]Delivery, error) {
	return nil, nil
}

type interleavingStore struct {
	*MemoryStore
	armed atomic.Bool
	write func(Subscriber)
}

func (s *interleavingStore) GetSubscriber(ctx context.Context, id string) (*Subscriber, error) {
	sub, err := s.MemoryStore.GetSubscriber(ctx, id)
	if sub != nil && s.armed.CompareAndSwap(true, false) {
		s.write(*sub)
	}
	return sub, err
}

type slowReceiverRT struct {
	mu     sync.Mutex
	clock  *time.Time
	step   time.Duration
	hookAt int
	hook   func()
	n      int
	byID   map[string]int
}

func (rt *slowReceiverRT) now() time.Time {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return *rt.clock
}

func (rt *slowReceiverRT) RoundTrip(req *http.Request) (*http.Response, error) {
	rt.mu.Lock()
	rt.n++
	rt.byID[req.Header.Get(DeliveryIDHeader)]++
	*rt.clock = rt.clock.Add(rt.step)
	fire := rt.n == rt.hookAt && rt.hook != nil
	rt.mu.Unlock()
	if fire {
		rt.hook()
	}
	return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Request: req}, nil
}

type safeLogBuf struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *safeLogBuf) logf(format string, args ...any) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(args) == 0 {
		b.buf.WriteString(format)
	} else {
		fmt.Fprintf(&b.buf, format, args...)
	}
	b.buf.WriteByte('\n')
}

func (b *safeLogBuf) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func exportLines(t *testing.T, app *framework.App, name string) int {
	t.Helper()
	dir := t.TempDir()
	mustOK(t, app.ExportData(context.Background(), dir))
	f, err := os.Open(filepath.Join(dir, name+".ndjson"))
	if err != nil {
		t.Errorf("export missing %s: %v", name, err)
		return 0
	}
	defer f.Close()
	n := 0
	for sc := bufio.NewScanner(f); sc.Scan(); {
		n++
	}
	return n
}

func execAll(t *testing.T, db *sql.DB, stmts []string) {
	t.Helper()
	for _, q := range stmts {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
}
