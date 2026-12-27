package webhook

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/DonaldMurillo/gofastr/battery/queue"
	"github.com/DonaldMurillo/gofastr/core/bodylimit"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
)

func TestNewSQLStores_TransientDialectProbeFailsClosed(t *testing.T) {
	t.Run("outbound store", func(t *testing.T) {
		sqltest.AssertTransientDialectProbeFailsClosed(t, func(_ context.Context, db *sql.DB) error {
			_, err := NewSQLStore(db, WithSQLAllowPlaintext())
			return err
		})
	})
	t.Run("inbound store", func(t *testing.T) {
		sqltest.AssertTransientDialectProbeFailsClosed(t, func(_ context.Context, db *sql.DB) error {
			_, err := NewSQLInboundStore(db)
			return err
		})
	})
}

type failingStore struct{ *MemoryInboundStore }

func (failingStore) AddEnvelope(context.Context, InboundEnvelope) error {
	return errors.New("store down")
}

type failingUpdateStore struct{ InboundStore }

func (*failingUpdateStore) UpdateEnvelope(context.Context, InboundEnvelope) error {
	return errors.New("db update down")
}

func mustIngestHandler(t *testing.T, cfg IngestConfig) http.Handler {
	t.Helper()
	h, err := IngestHandler(cfg)
	mustOK(t, err)
	return h
}

func postIngest(h http.Handler, body string, headers map[string]string) *httptest.ResponseRecorder {
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, newIngestRequest(http.MethodPost, body, headers))
	return rr
}

func TestIngest_HappyPath(t *testing.T) {
	const secret = "s3cr3t"
	body := []byte(`{"event":"push"}`)
	store, q := NewMemoryInboundStore(), &stubQueue{}
	h := mustIngestHandler(t, IngestConfig{
		Source: "github", Verifier: TimestampedVerifier(secret, 5*time.Minute),
		Store: store, Queue: q, JobType: "webhook.inbound",
		KeepHeaders:   []string{"X-GitHub-Event", "X-GitHub-Delivery"},
		DedupeKeyFunc: func(r *http.Request, _ []byte) string { return r.Header.Get("X-GitHub-Delivery") },
	})
	hdrs := signedHeaders(body, secret)
	hdrs["X-GitHub-Event"] = "push"
	hdrs["X-GitHub-Delivery"] = "abc-123"
	hdrs["X-Secret-Leak-Attempt"] = "should-not-persist"
	rr := postIngest(h, string(body), hdrs)
	if rr.Code != http.StatusAccepted || rr.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("status=%d cc=%q", rr.Code, rr.Header().Get("Cache-Control"))
	}
	id := respID(t, rr.Body.Bytes())
	env, err := store.GetEnvelope(context.Background(), id)
	if err != nil || env == nil || env.Status != InboundStatusReceived || string(env.Payload) != string(body) || env.DedupeKey != "abc-123" {
		t.Fatalf("envelope = %+v, %v", env, err)
	}
	if len(env.Headers) != 2 || env.Headers["X-Github-Event"] != "push" || env.Headers["X-Github-Delivery"] != "abc-123" {
		t.Errorf("headers = %v", env.Headers)
	}
	if q.count() != 1 || jobEnvelopeID(t, q.jobs[0]) != id {
		t.Fatalf("jobs=%d envID=%q want %q", q.count(), jobEnvelopeID(t, q.jobs[0]), id)
	}
}

func TestIngest_BadSignature_401_NoPersist(t *testing.T) {
	store := NewMemoryInboundStore()
	h := mustIngestHandler(t, IngestConfig{Source: "github", Verifier: TimestampedVerifier("secret", 5*time.Minute), Store: store, JobType: "webhook.inbound", Queue: &stubQueue{}})
	rr := postIngest(h, `{"x":1}`, map[string]string{SignatureHeader: "t=1,v1=deadbeef"})
	if rr.Code != http.StatusUnauthorized || rr.Header().Get("Cache-Control") != "no-store" || !strings.Contains(rr.Body.String(), "signature verification failed") {
		t.Fatalf("status=%d cc=%q body=%q", rr.Code, rr.Header().Get("Cache-Control"), rr.Body.String())
	}
	if all, _ := store.ListEnvelopes(context.Background(), "", 0); len(all) != 0 {
		t.Errorf("unverified payload persisted: %d", len(all))
	}
}

func TestIngest_OversizeBody_413(t *testing.T) {
	h := mustIngestHandler(t, IngestConfig{Source: "github", Verifier: TimestampedVerifier("secret", 5*time.Minute), Store: NewMemoryInboundStore(), MaxBodyBytes: 8})
	if rr := postIngest(h, strings.Repeat("x", 1024), nil); rr.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413", rr.Code)
	}
}

func TestIngest_NonPost_405(t *testing.T) {
	h := mustIngestHandler(t, IngestConfig{Source: "github", Verifier: TimestampedVerifier("secret", 5*time.Minute), Store: NewMemoryInboundStore()})
	for _, m := range []string{http.MethodGet, http.MethodPut, http.MethodDelete} {
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, newIngestRequest(m, "", nil))
		if rr.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s: status = %d, want 405", m, rr.Code)
		}
	}
}

func checkIngestDedupe(t *testing.T, q *stubQueue) {
	t.Helper()
	const secret = "s3cr3t"
	body := []byte(`{"e":1}`)
	store := NewMemoryInboundStore()
	cfg := IngestConfig{
		Source: "github", Verifier: TimestampedVerifier(secret, 5*time.Minute), Store: store,
		DedupeKeyFunc: func(*http.Request, []byte) string { return "delivery-7" },
	}
	if q != nil {
		cfg.Queue, cfg.JobType = q, "webhook.inbound"
	}
	h := mustIngestHandler(t, cfg)
	if rr := postIngest(h, string(body), signedHeaders(body, secret)); rr.Code != http.StatusAccepted {
		t.Fatalf("first status = %d, want 202", rr.Code)
	}
	if rr := postIngest(h, string(body), signedHeaders(body, secret)); rr.Code != http.StatusOK {
		t.Fatalf("dup status = %d, want 200", rr.Code)
	}
	if all, _ := store.ListEnvelopes(context.Background(), "", 0); len(all) != 1 {
		t.Errorf("envelopes = %d, want 1", len(all))
	}
	if q != nil && q.count() != 1 {
		t.Errorf("jobs = %d, want 1", q.count())
	}
}

func TestIngest_Dedupe_SecondGets200(t *testing.T) { checkIngestDedupe(t, &stubQueue{}) }
func TestIngest_QueueNil_Dedupes(t *testing.T)     { checkIngestDedupe(t, nil) }

func TestIngest_KeepHeadersAllowlist(t *testing.T) {
	const secret = "s3cr3t"
	body := []byte(`{}`)
	store := NewMemoryInboundStore()
	h := mustIngestHandler(t, IngestConfig{Source: "github", Verifier: TimestampedVerifier(secret, 5*time.Minute), Store: store, KeepHeaders: []string{"X-GitHub-Event"}})
	hdrs := signedHeaders(body, secret)
	hdrs["X-GitHub-Event"], hdrs["X-Random-Header"] = "push", "nope"
	rr := postIngest(h, string(body), hdrs)
	if rr.Code != http.StatusAccepted {
		t.Fatalf("status = %d", rr.Code)
	}
	env, _ := store.GetEnvelope(context.Background(), respID(t, rr.Body.Bytes()))
	if _, ok := env.Headers["X-Random-Header"]; ok || env.Headers["X-Github-Event"] != "push" {
		t.Errorf("headers = %v", env.Headers)
	}
}

func TestIngest_QueueNil_Persists_202(t *testing.T) {
	const secret = "s3cr3t"
	body := []byte(`{}`)
	store := NewMemoryInboundStore()
	h := mustIngestHandler(t, IngestConfig{Source: "stripe", Verifier: TimestampedVerifier(secret, 5*time.Minute), Store: store})
	if rr := postIngest(h, string(body), signedHeaders(body, secret)); rr.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202", rr.Code)
	}
	if all, _ := store.ListEnvelopes(context.Background(), "", 0); len(all) != 1 {
		t.Errorf("envelopes = %d, want 1", len(all))
	}
}

func TestIngest_StoreFailure_500(t *testing.T) {
	const secret = "s3cr3t"
	body := []byte(`{}`)
	h := mustIngestHandler(t, IngestConfig{Source: "stripe", Verifier: TimestampedVerifier(secret, 5*time.Minute), Store: failingStore{NewMemoryInboundStore()}})
	if rr := postIngest(h, string(body), signedHeaders(body, secret)); rr.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rr.Code)
	}
}

func TestIngest_EnqueueFailure_500_NoOrphan(t *testing.T) {
	const secret = "s3cr3t"
	body := []byte(`{}`)
	store, q := NewMemoryInboundStore(), &stubQueue{err: errors.New("queue down")}
	h := mustIngestHandler(t, IngestConfig{Source: "github", Verifier: TimestampedVerifier(secret, 5*time.Minute), Store: store, Queue: q, JobType: "webhook.inbound"})
	if rr := postIngest(h, string(body), signedHeaders(body, secret)); rr.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rr.Code)
	}
	all, _ := store.ListEnvelopes(context.Background(), "", 0)
	if len(all) != 1 || all[0].Status != InboundStatusFailed || all[0].LastError == "" {
		t.Fatalf("envelopes = %+v, want 1 failed with LastError", all)
	}
}

func checkRedeliveryAfterEnqueueErr(t *testing.T, store InboundStore) {
	t.Helper()
	const secret = "s3cr3t"
	body := []byte(`{}`)
	q := &stubQueue{err: errors.New("queue down")}
	h := mustIngestHandler(t, IngestConfig{
		Source: "github", Verifier: TimestampedVerifier(secret, 5*time.Minute), Store: store, Queue: q, JobType: "webhook.inbound",
		DedupeKeyFunc: func(r *http.Request, _ []byte) string { return r.Header.Get("X-GitHub-Delivery") },
	})
	send := func() *httptest.ResponseRecorder {
		hdrs := signedHeaders(body, secret)
		hdrs["X-GitHub-Delivery"] = "abc-123"
		return postIngest(h, string(body), hdrs)
	}
	if rr := send(); rr.Code != http.StatusInternalServerError {
		t.Fatalf("first status = %d, want 500", rr.Code)
	}
	q.err = nil
	if rr := send(); rr.Code != http.StatusAccepted || q.count() != 1 {
		t.Fatalf("redelivery status=%d jobs=%d, want 202/1", rr.Code, q.count())
	}
}

func TestIngest_RedeliveryAfterEnqueueFailure(t *testing.T) {
	store := NewMemoryInboundStore()
	checkRedeliveryAfterEnqueueErr(t, store)
	if received, _ := store.ListEnvelopes(context.Background(), InboundStatusReceived, 0); len(received) != 1 {
		t.Fatalf("received envelopes = %d, want 1", len(received))
	}
}

func TestRedeliverySurvivesFailedCleanup(t *testing.T) {
	checkRedeliveryAfterEnqueueErr(t, &failingUpdateStore{InboundStore: NewMemoryInboundStore()})
}

func TestIngestHandler_Validation(t *testing.T) {
	v, st, q := TimestampedVerifier("x", time.Minute), NewMemoryInboundStore(), &stubQueue{}
	for name, cfg := range map[string]IngestConfig{
		"missing source":        {Verifier: v, Store: st},
		"missing verifier":      {Source: "s", Store: st},
		"missing store":         {Source: "s", Verifier: v},
		"queue without jobtype": {Source: "s", Verifier: v, Store: st, Queue: q},
	} {
		if _, err := IngestHandler(cfg); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
	mustIngestHandler(t, IngestConfig{Source: "s", Verifier: v, Store: st, Queue: q, JobType: "jt"})
}

func TestTimestampedVerifier_AcceptsFresh(t *testing.T) {
	body := []byte(`{"a":1}`)
	req := newIngestRequest(http.MethodPost, string(body), signedHeaders(body, "sek"))
	mustOK(t, TimestampedVerifier("sek", 5*time.Minute)(req, body))
}

func TestTimestampedVerifier_RejectsStale(t *testing.T) {
	body := []byte(`{"a":1}`)
	req := newIngestRequest(http.MethodPost, string(body), map[string]string{
		SignatureHeader: SignWithTimestamp("sek", time.Now().Add(-2*time.Hour).Unix(), "", "", body),
	})
	if TimestampedVerifier("sek", 5*time.Minute)(req, body) == nil {
		t.Error("stale signature accepted")
	}
}

func TestHMACSHA256Verifier(t *testing.T) {
	body := []byte(`{"push":true}`)
	const header, prefix, secret = "X-Hub-Signature-256", "sha256=", "topsecret"
	for _, c := range []struct {
		name, header, value string
		wantOK              bool
	}{
		{"valid", header, ghSignature(body, secret), true},
		{"invalid hex", header, prefix + "deadbeef", false},
		{"wrong prefix", header, "sha1=" + strings.TrimPrefix(ghSignature(body, secret), "sha256="), false},
		{"missing header", "", "", false},
		{"empty header", header, "", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			hdrs := map[string]string{}
			if c.header != "" {
				hdrs[c.header] = c.value
			}
			err := HMACSHA256Verifier(header, prefix, secret)(newIngestRequest(http.MethodPost, string(body), hdrs), body)
			if (err == nil) != c.wantOK {
				t.Errorf("err = %v, wantOK = %v", err, c.wantOK)
			}
		})
	}
}

func TestProcessInbound_Success(t *testing.T) {
	store, now := NewMemoryInboundStore(), time.Now()
	_ = store.AddEnvelope(context.Background(), InboundEnvelope{ID: "env-1", Source: "github", Status: InboundStatusReceived, Payload: []byte(`{}`), ReceivedAt: now, UpdatedAt: now})
	called := false
	h := ProcessInbound(store, func(_ context.Context, e InboundEnvelope) error {
		called = true
		if e.ID != "env-1" {
			t.Errorf("handler got id %q", e.ID)
		}
		return nil
	})
	payload, _ := json.Marshal(map[string]string{"envelope_id": "env-1", "source": "github"})
	mustOK(t, h(context.Background(), queue.Job{Type: "webhook.inbound", Payload: payload}))
	got, _ := store.GetEnvelope(context.Background(), "env-1")
	if !called || got.Status != InboundStatusProcessed || got.Attempts != 1 {
		t.Errorf("called=%v envelope=%+v", called, got)
	}
}

func TestProcessInbound_Failure(t *testing.T) {
	store, now := NewMemoryInboundStore(), time.Now()
	_ = store.AddEnvelope(context.Background(), InboundEnvelope{ID: "env-2", Source: "github", Status: InboundStatusReceived, Payload: []byte(`{}`), ReceivedAt: now, UpdatedAt: now})
	boom := errors.New("downstream exploded")
	h := ProcessInbound(store, func(context.Context, InboundEnvelope) error { return boom })
	payload, _ := json.Marshal(map[string]string{"envelope_id": "env-2"})
	if err := h(context.Background(), queue.Job{Payload: payload}); !errors.Is(err, boom) {
		t.Errorf("err = %v, want %v", err, boom)
	}
	if got, _ := store.GetEnvelope(context.Background(), "env-2"); got.Status != InboundStatusFailed || got.Attempts != 1 || got.LastError != boom.Error() {
		t.Errorf("envelope = %+v", got)
	}
}

func TestProcessInbound_MissingEnvelope(t *testing.T) {
	h := ProcessInbound(NewMemoryInboundStore(), func(context.Context, InboundEnvelope) error { return nil })
	payload, _ := json.Marshal(map[string]string{"envelope_id": "nope"})
	if h(context.Background(), queue.Job{Payload: payload}) == nil {
		t.Error("expected error for missing envelope")
	}
}

func TestProcessInbound_AgainstRealQueue(t *testing.T) {
	store, now := NewMemoryInboundStore(), time.Now()
	_ = store.AddEnvelope(context.Background(), InboundEnvelope{ID: "env-3", Source: "github", Status: InboundStatusReceived, Payload: []byte(`{"k":"v"}`), ReceivedAt: now, UpdatedAt: now})
	q := queue.NewMemoryQueue(1)
	q.RegisterHandler("webhook.inbound", ProcessInbound(store, func(context.Context, InboundEnvelope) error { return nil }))
	q.Start()
	defer q.Close()
	payload, _ := json.Marshal(map[string]string{"envelope_id": "env-3", "source": "github"})
	mustOK(t, q.Enqueue(context.Background(), queue.Job{Type: "webhook.inbound", Payload: payload}))
	waitFor(t, func() bool {
		got, _ := store.GetEnvelope(context.Background(), "env-3")
		return got != nil && got.Status == InboundStatusProcessed
	},
		2*time.Second, "envelope never reached processed")
}

func TestIngest_BodyReadOnceForVerify(t *testing.T) {
	const secret = "s3cr3t"
	body := []byte(`{"once":true}`)
	h := mustIngestHandler(t, IngestConfig{Source: "github", Verifier: TimestampedVerifier(secret, 5*time.Minute), Store: NewMemoryInboundStore()})
	if rr := postIngest(h, string(body), signedHeaders(body, secret)); rr.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202", rr.Code)
	}
}

func TestSQLInbound_RoundTrip(t *testing.T) {
	_, s := openInboundSQLStore(t)
	ctx, env := context.Background(), sampleEnvelope("e-1")
	mustOK(t, s.AddEnvelope(ctx, env))
	got, err := s.GetEnvelope(ctx, "e-1")
	if err != nil || got == nil || got.Source != env.Source || got.Status != InboundStatusReceived || string(got.Payload) != string(env.Payload) || got.DedupeKey != env.DedupeKey || got.Headers["X-Github-Event"] != "push" || !got.ReceivedAt.Equal(env.ReceivedAt) {
		t.Fatalf("round-trip mismatch: %+v, %v", got, err)
	}
}

func TestSQLInbound_GetMissing(t *testing.T) {
	_, s := openInboundSQLStore(t)
	if got, err := s.GetEnvelope(context.Background(), "nope"); err != nil || got != nil {
		t.Errorf("missing id = %v, %v", got, err)
	}
}

func TestSQLInbound_UpdateLifecycle(t *testing.T) {
	_, s := openInboundSQLStore(t)
	ctx := context.Background()
	_ = s.AddEnvelope(ctx, sampleEnvelope("e-2"))
	for range 2 {
		_, err := s.MarkEnvelopeProcessing(ctx, "e-2")
		mustOK(t, err)
	}
	up, _ := s.GetEnvelope(ctx, "e-2")
	up.Status, up.Attempts, up.LastError, up.UpdatedAt = InboundStatusFailed, 99, "boom", time.Now().UTC().Truncate(time.Second)
	mustOK(t, s.UpdateEnvelope(ctx, *up))
	if got, _ := s.GetEnvelope(ctx, "e-2"); got.Status != InboundStatusFailed || got.Attempts != 2 || got.LastError != "boom" {
		t.Errorf("update not applied: %+v", got)
	}
}

func TestSQLInbound_ClearedDedupeKeyPersists(t *testing.T) {
	_, s := openInboundSQLStore(t)
	ctx := context.Background()
	_ = s.AddEnvelope(ctx, sampleEnvelope("e-9"))
	up, _ := s.GetEnvelope(ctx, "e-9")
	up.Status, up.DedupeKey = InboundStatusFailed, ""
	mustOK(t, s.UpdateEnvelope(ctx, *up))
	if got, _ := s.GetEnvelope(ctx, "e-9"); got.DedupeKey != "del-e-9" {
		t.Fatalf("dedupe key = %q after keyless update", got.DedupeKey)
	}
	mustOK(t, s.RegisterDedupeKey(ctx, "e-9", ""))
	if got, _ := s.GetEnvelope(ctx, "e-9"); got.DedupeKey != "" {
		t.Fatalf("dedupe key = %q after clear", got.DedupeKey)
	}
	if seen, err := s.SeenDedupeKey(ctx, "github", "del-e-9"); err != nil || seen {
		t.Fatalf("cleared dedupe key still seen: %v, %v", seen, err)
	}
}

func TestSQLInbound_ListByStatusAndLimit(t *testing.T) {
	_, s := openInboundSQLStore(t)
	ctx := context.Background()
	for i, st := range []string{InboundStatusReceived, InboundStatusProcessed, InboundStatusReceived} {
		e := sampleEnvelope("e-l-" + string(rune('a'+i)))
		e.Status, e.ReceivedAt = st, time.Now().Add(time.Duration(i)*time.Second).UTC()
		_ = s.AddEnvelope(ctx, e)
	}
	got, err := s.ListEnvelopes(ctx, InboundStatusReceived, 0)
	mustOK(t, err)
	if len(got) != 2 || !got[0].ReceivedAt.After(got[1].ReceivedAt) {
		t.Errorf("received list = %+v", got)
	}
	if limited, _ := s.ListEnvelopes(ctx, "", 1); len(limited) != 1 {
		t.Errorf("limit = %d, want 1", len(limited))
	}
}

func TestSQLInbound_SeenDedupeKey(t *testing.T) {
	_, s := openInboundSQLStore(t)
	ctx := context.Background()
	e := sampleEnvelope("e-d")
	e.DedupeKey = "k-9"
	_ = s.AddEnvelope(ctx, e)
	for _, tc := range []struct {
		src, key string
		want     bool
	}{{"github", "k-9", true}, {"github", "other", false}, {"stripe", "k-9", false}, {"github", "", false}} {
		if seen, err := s.SeenDedupeKey(ctx, tc.src, tc.key); err != nil || seen != tc.want {
			t.Errorf("SeenDedupeKey(%s, %q) = %v, %v; want %v", tc.src, tc.key, seen, err, tc.want)
		}
	}
}

func TestSQLInbound_EmptyDedupeKeyAllowed(t *testing.T) {
	_, s := openInboundSQLStore(t)
	ctx := context.Background()
	for _, id := range []string{"e-x", "e-y"} {
		e := sampleEnvelope(id)
		e.DedupeKey = ""
		mustOK(t, s.AddEnvelope(ctx, e))
	}
	if all, _ := s.ListEnvelopes(ctx, "", 0); len(all) != 2 {
		t.Errorf("empty-key envelopes = %d, want 2", len(all))
	}
}

func TestSQLInbound_UnsafeTableRejected(t *testing.T) {
	if _, err := NewSQLInboundStore(sqltest.OpenMemory(t), WithInboundTable("t; DROP TABLE x")); err == nil {
		t.Error("expected error for unsafe table name")
	}
}

func TestSQLInbound_NilDBRejected(t *testing.T) {
	if _, err := NewSQLInboundStore(nil); err == nil {
		t.Error("expected error for nil DB")
	}
}

func TestSQLInbound_CustomTable(t *testing.T) {
	s, err := NewSQLInboundStore(sqltest.OpenMemory(t), WithInboundTable("custom_inbound"))
	mustOK(t, err)
	if s.table != "custom_inbound" {
		t.Errorf("table = %q", s.table)
	}
	mustOK(t, s.AddEnvelope(context.Background(), sampleEnvelope("e-c")))
	if got, _ := s.GetEnvelope(context.Background(), "e-c"); got == nil {
		t.Fatal("envelope not found in custom table")
	}
}

func TestSQLInbound_HeadersJSON(t *testing.T) {
	_, s := openInboundSQLStore(t)
	ctx := context.Background()
	for i, c := range []struct {
		name string
		h    map[string]string
	}{
		{"nil", nil}, {"empty", map[string]string{}},
		{"single", map[string]string{"X-Github-Event": "ping"}},
		{"multi", map[string]string{"X-Github-Event": "push", "X-Foo": "bar"}},
	} {
		e := sampleEnvelope("hdr-" + string(rune('a'+i)))
		e.Headers = c.h
		mustOK(t, s.AddEnvelope(ctx, e))
		got, _ := s.GetEnvelope(ctx, e.ID)
		if len(c.h) == 0 && got.Headers != nil {
			t.Errorf("%s: got %v, want nil", c.name, got.Headers)
		} else if len(got.Headers) != len(c.h) {
			t.Errorf("%s: got %v", c.name, got.Headers)
		}
	}
}

func TestSQLInbound_IngestHandlerIntegration(t *testing.T) {
	_, store := openInboundSQLStore(t)
	const secret = "s3cr3t"
	body := []byte(`{"sql":true}`)
	h := mustIngestHandler(t, IngestConfig{
		Source: "github", Verifier: TimestampedVerifier(secret, 5*time.Minute),
		Store: store, JobType: "webhook.inbound", KeepHeaders: []string{"X-Github-Event"},
		DedupeKeyFunc: func(*http.Request, []byte) string { return "sql-delivery" },
	})
	hdrs := signedHeaders(body, secret)
	hdrs["X-GitHub-Event"] = "push"
	if rr := postIngest(h, string(body), hdrs); rr.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202", rr.Code)
	}
	if seen, _ := store.SeenDedupeKey(context.Background(), "github", "sql-delivery"); !seen {
		t.Error("dedupe key not persisted by SQL store")
	}
}

func ingestOnce(t *testing.T, s InboundStore, q queue.Queue) {
	t.Helper()
	h := mustIngestHandler(t, IngestConfig{
		Source: "github", Verifier: TimestampedVerifier("secret", 5*time.Minute), Store: s, Queue: q, JobType: "webhook.inbound",
		DedupeKeyFunc: func(*http.Request, []byte) string { return "evt-1" },
	})
	body := `{"n":1}`
	if rec := postIngest(h, body, signedHeaders([]byte(body), "secret")); rec.Code != http.StatusAccepted {
		t.Fatalf("ingest = %d %s", rec.Code, rec.Body)
	}
}

func assertKeyAndProcessed(t *testing.T, s InboundStore) {
	t.Helper()
	ctx := context.Background()
	if seen, err := s.SeenDedupeKey(ctx, "github", "evt-1"); err != nil || !seen {
		t.Fatalf("SeenDedupeKey = %v, %v", seen, err)
	}
	if all, err := s.ListEnvelopes(ctx, "", 0); err != nil || len(all) != 1 || all[0].Status != InboundStatusProcessed {
		t.Fatalf("envelopes = %+v, %v", all, err)
	}
}

func TestDedupeKeySurvivesWorkerSettle(t *testing.T) {
	eachInboundStore(t, func(t *testing.T, s InboundStore) {
		entered, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
		worker := ProcessInbound(s, func(context.Context, InboundEnvelope) error { close(entered); <-release; return nil })
		q := &hookQueue{onEnqueue: func(job queue.Job) {
			go func() {
				defer close(done)
				if err := worker(context.Background(), job); err != nil {
					t.Errorf("worker: %v", err)
				}
			}()
			<-entered
		}}
		ingestOnce(t, s, q)
		close(release)
		<-done
		assertKeyAndProcessed(t, s)
	})
}

func TestDedupeKeyRegistersAfterProcessed(t *testing.T) {
	eachInboundStore(t, func(t *testing.T, s InboundStore) {
		worker := ProcessInbound(s, func(context.Context, InboundEnvelope) error { return nil })
		ingestOnce(t, s, &hookQueue{onEnqueue: func(job queue.Job) {
			if err := worker(context.Background(), job); err != nil {
				t.Errorf("worker: %v", err)
			}
		}})
		assertKeyAndProcessed(t, s)
	})
}

func TestIngestConcurrentDedupeRace(t *testing.T) {
	eachInboundStore(t, func(t *testing.T, s InboundStore) {
		assertConcurrentDedupeRace(t, s)
	})
}

func assertConcurrentDedupeRace(t *testing.T, s InboundStore) {
	t.Helper()
	q := &stubQueue{}
	h := newKeyedIngestHandler(t, s, q, "race-evt-1")
	const workers = 16
	accepted, deduped, retryable, other := fireConcurrentIngest(h, workers, `{"race":true}`)
	if accepted != 1 || deduped+retryable != workers-1 || other != 0 {
		t.Fatalf("statuses: accepted=%d deduped=%d retryable=%d other=%d; want 1 accepted and %d deduped/retryable",
			accepted, deduped, retryable, other, workers-1)
	}
	if q.count() != 1 {
		t.Fatalf("enqueued = %d, want 1", q.count())
	}
	all, err := s.ListEnvelopes(context.Background(), "", 0)
	if err != nil || len(all) != 1 {
		t.Fatalf("envelopes = %d, err=%v; want 1", len(all), err)
	}
	body := `{"race":true}`
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, newIngestRequest(http.MethodPost, body, signedHeaders([]byte(body), "secret")))
	if rec.Code != http.StatusOK || q.count() != 1 {
		t.Fatalf("post-commit duplicate = %d, enqueued=%d; want 200 and 1", rec.Code, q.count())
	}
}

func fireConcurrentIngest(h http.Handler, workers int, body string) (int32, int32, int32, int32) {
	start := make(chan struct{})
	var accepted, deduped, retryable, other atomic.Int32
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, newIngestRequest(http.MethodPost, body, signedHeaders([]byte(body), "secret")))
			switch rec.Code {
			case http.StatusAccepted:
				accepted.Add(1)
			case http.StatusOK:
				deduped.Add(1)
			case http.StatusServiceUnavailable:
				retryable.Add(1)
			default:
				other.Add(1)
			}
		}()
	}
	close(start)
	wg.Wait()
	return accepted.Load(), deduped.Load(), retryable.Load(), other.Load()
}

func TestIngestEnqueueFailureReleasesDedupeKeyOnEveryStore(t *testing.T) {
	eachInboundStore(t, func(t *testing.T, s InboundStore) {
		q := &stubQueue{err: errors.New("queue outage")}
		h := newKeyedIngestHandler(t, s, q, "retry-evt-1")
		body := `{"retry":true}`
		rec1 := httptest.NewRecorder()
		h.ServeHTTP(rec1, newIngestRequest(http.MethodPost, body, signedHeaders([]byte(body), "secret")))
		if rec1.Code != http.StatusInternalServerError {
			t.Fatalf("first status = %d, want 500", rec1.Code)
		}
		q.err = nil
		rec2 := httptest.NewRecorder()
		h.ServeHTTP(rec2, newIngestRequest(http.MethodPost, body, signedHeaders([]byte(body), "secret")))
		if rec2.Code != http.StatusAccepted || q.count() != 1 {
			t.Fatalf("retry status = %d, enqueued=%d; want 202 and 1", rec2.Code, q.count())
		}
	})
}

type blockingFailOnceQueue struct {
	stubQueue
	entered chan struct{}
	release chan struct{}
	armed   atomic.Bool
}

func (q *blockingFailOnceQueue) Enqueue(ctx context.Context, job queue.Job) error {
	if q.armed.CompareAndSwap(true, false) {
		close(q.entered)
		<-q.release
		return errors.New("queue outage")
	}
	return q.stubQueue.Enqueue(ctx, job)
}

func TestIngestInFlightDuplicateDoesNotAckBeforeEnqueueFailure(t *testing.T) {
	eachInboundStore(t, func(t *testing.T, s InboundStore) {
		assertInFlightDuplicateRetryable(t, s)
	})
}

func assertInFlightDuplicateRetryable(t *testing.T, s InboundStore) {
	t.Helper()
	q := &blockingFailOnceQueue{entered: make(chan struct{}), release: make(chan struct{})}
	q.armed.Store(true)
	h := newKeyedIngestHandler(t, s, q, "inflight-evt-1")
	body := `{"inflight":true}`

	firstRec := httptest.NewRecorder()
	firstDone := make(chan struct{})
	go func() {
		defer close(firstDone)
		h.ServeHTTP(firstRec, newIngestRequest(http.MethodPost, body, signedHeaders([]byte(body), "secret")))
	}()
	<-q.entered

	dupRec := httptest.NewRecorder()
	h.ServeHTTP(dupRec, newIngestRequest(http.MethodPost, body, signedHeaders([]byte(body), "secret")))
	if dupRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("in-flight duplicate status = %d, want 503", dupRec.Code)
	}

	close(q.release)
	<-firstDone
	if firstRec.Code != http.StatusInternalServerError {
		t.Fatalf("failed first delivery status = %d, want 500", firstRec.Code)
	}

	retryRec := httptest.NewRecorder()
	h.ServeHTTP(retryRec, newIngestRequest(http.MethodPost, body, signedHeaders([]byte(body), "secret")))
	if retryRec.Code != http.StatusAccepted || q.count() != 1 {
		t.Fatalf("retry after release = %d, enqueued=%d; want 202 and 1", retryRec.Code, q.count())
	}

	afterCommit := httptest.NewRecorder()
	h.ServeHTTP(afterCommit, newIngestRequest(http.MethodPost, body, signedHeaders([]byte(body), "secret")))
	if afterCommit.Code != http.StatusOK || q.count() != 1 {
		t.Fatalf("duplicate after commit = %d, enqueued=%d; want 200 and 1", afterCommit.Code, q.count())
	}
}

func TestIngestStaleInFlightClaimExpiresForRetry(t *testing.T) {
	base := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	eachInboundStore(t, func(t *testing.T, s InboundStore) {
		now := base
		setInboundTestClock(s, func() time.Time { return now }, 10*time.Second)
		assertStaleClaimExpires(t, s, base, func(ts time.Time) { now = ts })
	})
}

func setInboundTestClock(s InboundStore, nowFn func() time.Time, ttl time.Duration) {
	switch st := s.(type) {
	case *MemoryInboundStore:
		st.nowFn = nowFn
		st.claimTTL = ttl
	case *SQLInboundStore:
		st.nowFn = nowFn
		st.claimTTL = ttl
	}
}

func assertStaleClaimExpires(t *testing.T, s InboundStore, base time.Time, setNow func(time.Time)) {
	t.Helper()
	claimer := s.(inboundDedupeClaimer)
	if err := claimer.ClaimEnvelope(context.Background(), InboundEnvelope{
		ID: "crashed-1", Source: "github", DedupeKey: "stale-evt-1",
		Payload: []byte(`{}`), Status: InboundStatusReceived,
		ReceivedAt: base, UpdatedAt: base,
	}); err != nil {
		t.Fatal(err)
	}
	q := &stubQueue{}
	h := newKeyedIngestHandler(t, s, q, "stale-evt-1")
	body := `{"stale":true}`

	beforeExpiry := httptest.NewRecorder()
	h.ServeHTTP(beforeExpiry, newIngestRequest(http.MethodPost, body, signedHeaders([]byte(body), "secret")))
	if beforeExpiry.Code != http.StatusServiceUnavailable {
		t.Fatalf("before claim expiry status = %d, want 503", beforeExpiry.Code)
	}

	setNow(base.Add(time.Minute))
	afterExpiry := httptest.NewRecorder()
	h.ServeHTTP(afterExpiry, newIngestRequest(http.MethodPost, body, signedHeaders([]byte(body), "secret")))
	if afterExpiry.Code != http.StatusAccepted || q.count() != 1 {
		t.Fatalf("after claim expiry status = %d, enqueued=%d; want 202 and 1", afterExpiry.Code, q.count())
	}

	if err := claimer.CommitDedupeKey(context.Background(), "crashed-1"); !errors.Is(err, errDedupeClaimLost) {
		t.Fatalf("late CommitDedupeKey = %v, want errDedupeClaimLost", err)
	}
	procClaimer := s.(envelopeProcessingClaimer)
	admitted, err := procClaimer.MarkEnvelopeProcessing(context.Background(), "crashed-1")
	if err != nil || admitted {
		t.Fatalf("MarkEnvelopeProcessing on expired claim = %v, %v; want false, nil", admitted, err)
	}
}

func newKeyedIngestHandler(t *testing.T, s InboundStore, q queue.Queue, key string) http.Handler {
	t.Helper()
	h, err := IngestHandler(IngestConfig{
		Source: "github", Verifier: TimestampedVerifier("secret", 5*time.Minute),
		Store: s, Queue: q, JobType: "webhook.inbound",
		DedupeKeyFunc: func(*http.Request, []byte) string { return key },
	})
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func TestSQLInboundStoreUpgradeReconcilesDuplicateDedupeKeys(t *testing.T) {
	db := sqltest.OpenMemory(t)
	seedLegacyDuplicateInboundTable(t, db)

	s, err := NewSQLInboundStore(db)
	if err != nil {
		t.Fatalf("NewSQLInboundStore failed upgrading DB with duplicate dedupe keys: %v", err)
	}
	ctx := context.Background()
	all, err := s.ListEnvelopes(ctx, "", 0)
	if err != nil || len(all) != 3 {
		t.Fatalf("historical envelopes = %d, err=%v; want all 3 preserved", len(all), err)
	}
	if seen, err := s.SeenDedupeKey(ctx, "github", "dup-1"); err != nil || !seen {
		t.Fatalf("SeenDedupeKey(dup-1) = %v, %v; want true", seen, err)
	}
	err = s.AddEnvelope(ctx, InboundEnvelope{
		ID: "env-new", Source: "github", DedupeKey: "dup-1",
		Payload: []byte(`{"n":4}`), Status: InboundStatusReceived,
		ReceivedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	})
	if !errors.Is(err, ErrDuplicateDedupeKey) {
		t.Fatalf("AddEnvelope(dup-1) after upgrade = %v, want ErrDuplicateDedupeKey", err)
	}
}

func seedLegacyDuplicateInboundTable(t *testing.T, db *sql.DB) {
	t.Helper()
	legacySchema := `CREATE TABLE webhook_inbound (
		id          TEXT PRIMARY KEY NOT NULL,
		source      TEXT NOT NULL,
		dedupe_key  TEXT NOT NULL DEFAULT '',
		headers     TEXT NOT NULL DEFAULT '{}',
		payload     BLOB NOT NULL,
		status      TEXT NOT NULL,
		attempts    INTEGER NOT NULL DEFAULT 0,
		last_error  TEXT NOT NULL DEFAULT '',
		received_at DATETIME NOT NULL,
		updated_at  DATETIME NOT NULL,
		owner       TEXT NOT NULL DEFAULT ''
	)`
	if _, err := db.Exec(legacySchema); err != nil {
		t.Fatal(err)
	}
	ts := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	rows := []struct{ id, key, payload string }{
		{"env-a", "dup-1", `{"n":1}`},
		{"env-b", "dup-1", `{"n":2}`},
		{"env-c", "uniq-1", `{"n":3}`},
	}
	for _, r := range rows {
		if _, err := db.Exec(`INSERT INTO webhook_inbound
			(id, source, dedupe_key, headers, payload, status, attempts, last_error, received_at, updated_at, owner)
			VALUES (?, 'github', ?, '{}', ?, 'processed', 1, '', ?, ?, '')`,
			r.id, r.key, []byte(r.payload), ts, ts); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSQLInboundStoreSchemaQualifiedIndexNames(t *testing.T) {
	pg := &SQLInboundStore{table: "tenant_a.webhook_inbound", dialect: "postgres"}
	if got := pg.dedupeUniqueIdxName(); got != "webhook_inbound_dedupe_uidx" {
		t.Fatalf("postgres dedupeUniqueIdxName = %q, want bare webhook_inbound_dedupe_uidx", got)
	}
	for _, stmt := range pg.inboundIndexStmts() {
		if strings.Contains(stmt, "EXISTS tenant_a.") {
			t.Errorf("postgres CREATE INDEX must not schema-qualify index name: %s", stmt)
		}
		if !strings.Contains(stmt, "ON tenant_a.webhook_inbound") {
			t.Errorf("postgres CREATE INDEX lost table schema: %s", stmt)
		}
	}
	sq := &SQLInboundStore{table: "tenant_a.webhook_inbound", dialect: "sqlite"}
	for _, stmt := range sq.inboundIndexStmts() {
		if !strings.Contains(stmt, "EXISTS tenant_a.webhook_inbound_") {
			t.Errorf("sqlite CREATE INDEX missing schema prefix: %s", stmt)
		}
	}
}

func TestReleaseDedupeKeyFencesLateWorkerAndRespectsActiveWorker(t *testing.T) {
	eachInboundStore(t, func(t *testing.T, s InboundStore) {
		assertReleaseFencesLateWorker(t, s)
		assertReleaseRespectsActiveWorker(t, s)
	})
}

func assertReleaseFencesLateWorker(t *testing.T, s InboundStore) {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC()
	claimer := s.(inboundDedupeClaimer)
	proc := s.(envelopeProcessingClaimer)

	if err := claimer.ClaimEnvelope(ctx, InboundEnvelope{
		ID: "timed-out-1", Source: "github", DedupeKey: "rel-evt-1",
		Payload: []byte(`{}`), Status: InboundStatusReceived, ReceivedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := claimer.ReleaseDedupeKey(ctx, "timed-out-1", "enqueue failed: context deadline exceeded", now); err != nil {
		t.Fatal(err)
	}
	if admitted, err := proc.MarkEnvelopeProcessing(ctx, "timed-out-1"); err != nil || admitted {
		t.Fatalf("MarkEnvelopeProcessing after ReleaseDedupeKey = %v, %v; want false, nil", admitted, err)
	}
	env, err := s.GetEnvelope(ctx, "timed-out-1")
	if err != nil || env == nil {
		t.Fatalf("GetEnvelope = %+v, %v", env, err)
	}
	if env.Status != InboundStatusFailed || env.DedupeKey != "" {
		t.Fatalf("released envelope = %+v; want failed with empty dedupe_key", env)
	}
}

func assertReleaseRespectsActiveWorker(t *testing.T, s InboundStore) {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC()
	claimer := s.(inboundDedupeClaimer)
	proc := s.(envelopeProcessingClaimer)

	if err := claimer.ClaimEnvelope(ctx, InboundEnvelope{
		ID: "already-running-1", Source: "github", DedupeKey: "rel-evt-2",
		Payload: []byte(`{}`), Status: InboundStatusReceived, ReceivedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if admitted, err := proc.MarkEnvelopeProcessing(ctx, "already-running-1"); err != nil || !admitted {
		t.Fatalf("MarkEnvelopeProcessing = %v, %v; want true, nil", admitted, err)
	}
	if err := claimer.ReleaseDedupeKey(ctx, "already-running-1", "enqueue failed: context deadline exceeded", now); err != nil {
		t.Fatal(err)
	}
	if seen, err := s.SeenDedupeKey(ctx, "github", "rel-evt-2"); err != nil || !seen {
		t.Fatalf("SeenDedupeKey after worker-first release = %v, %v; want true", seen, err)
	}
	env, err := s.GetEnvelope(ctx, "already-running-1")
	if err != nil || env == nil || env.Status != InboundStatusProcessing {
		t.Fatalf("active worker envelope = %+v, %v; want status processing", env, err)
	}
}

func ingestHandlerForMethodTest(t *testing.T) http.Handler {
	t.Helper()
	return mustIngestHandler(t, IngestConfig{
		Source: "github", Verifier: HMACSHA256Verifier("X-Hub-Signature-256", "sha256=", "secret"), Store: NewMemoryInboundStore(),
	})
}

func TestIngestRefusesNonPostWithAllow(t *testing.T) {
	h := ingestHandlerForMethodTest(t)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/hook", nil))
	if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != http.MethodPost {
		t.Fatalf("status=%d Allow=%q", rec.Code, rec.Header().Get("Allow"))
	}
}

func TestIngestBodyReadFailureNamesTheUnreadableBody(t *testing.T) {
	h := ingestHandlerForMethodTest(t)
	req := httptest.NewRequest(http.MethodPost, "/hook", iotest.ErrReader(errors.New("connection reset")))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest || strings.TrimSpace(rec.Body.String()) != "failed to read request body" {
		t.Fatalf("status=%d body=%q", rec.Code, rec.Body.String())
	}
}

type staleMemoryStore struct {
	*MemoryInboundStore
	stale InboundEnvelope
}

func (s staleMemoryStore) GetEnvelope(context.Context, string) (*InboundEnvelope, error) {
	e := s.stale
	return &e, nil
}

type staleSQLStore struct {
	*SQLInboundStore
	stale InboundEnvelope
}

func (s staleSQLStore) GetEnvelope(context.Context, string) (*InboundEnvelope, error) {
	e := s.stale
	return &e, nil
}

type plainInboundStore struct{ InboundStore }

func runRedelivered(t *testing.T, s InboundStore) int {
	t.Helper()
	runs := 0
	h := ProcessInbound(s, func(context.Context, InboundEnvelope) error { runs++; return nil }, WithProcessInboundLogger(func(string, ...any) {}))
	payload, _ := json.Marshal(inboundJobPayload{EnvelopeID: "e1", Source: "github"})
	mustOK(t, h(context.Background(), queue.Job{ID: "j1", Payload: payload}))
	return runs
}

func TestProcessedEnvelopeSkipsHandler(t *testing.T) {
	now := time.Now().UTC()
	env := InboundEnvelope{ID: "e1", Source: "github", Payload: []byte(`{}`), Status: InboundStatusProcessed, Attempts: 1, ReceivedAt: now, UpdatedAt: now}
	stale := env
	stale.Status, stale.Attempts = InboundStatusReceived, 0
	for name, open := range map[string]func(*testing.T) InboundStore{
		"memory":                  func(*testing.T) InboundStore { return NewMemoryInboundStore() },
		"sql":                     func(t *testing.T) InboundStore { _, s := openInboundSQLStore(t); return s },
		"store without the claim": func(*testing.T) InboundStore { return plainInboundStore{NewMemoryInboundStore()} },
		"memory stale load":       func(*testing.T) InboundStore { return staleMemoryStore{NewMemoryInboundStore(), stale} },
		"sql stale load":          func(t *testing.T) InboundStore { _, s := openInboundSQLStore(t); return staleSQLStore{s, stale} },
	} {
		t.Run(name, func(t *testing.T) {
			s := open(t)
			mustOK(t, s.AddEnvelope(context.Background(), env))
			if runs := runRedelivered(t, s); runs != 0 {
				t.Fatalf("handler ran %d times for processed envelope", runs)
			}
		})
	}
}

func TestDeletedEnvelopeSkipsHandler(t *testing.T) {
	now := time.Now().UTC()
	stale := InboundEnvelope{ID: "e1", Source: "github", Payload: []byte(`{}`), Status: InboundStatusReceived, ReceivedAt: now, UpdatedAt: now}
	for name, open := range map[string]func(*testing.T) InboundStore{
		"memory": func(*testing.T) InboundStore { return staleMemoryStore{NewMemoryInboundStore(), stale} },
		"sql":    func(t *testing.T) InboundStore { _, s := openInboundSQLStore(t); return staleSQLStore{s, stale} },
	} {
		t.Run(name, func(t *testing.T) {
			if runs := runRedelivered(t, open(t)); runs != 0 {
				t.Fatalf("handler ran %d times for deleted envelope", runs)
			}
		})
	}
}

func TestFailedEnvelopeRetryIsRecorded(t *testing.T) {
	eachInboundStore(t, func(t *testing.T, s InboundStore) {
		ctx, now := context.Background(), time.Now().UTC()
		mustOK(t, s.AddEnvelope(ctx, InboundEnvelope{ID: "e1", Source: "github", Payload: []byte(`{}`), Status: InboundStatusReceived, ReceivedAt: now, UpdatedAt: now}))
		payload, _ := json.Marshal(inboundJobPayload{EnvelopeID: "e1", Source: "github"})
		job := queue.Job{ID: "j1", Payload: payload}
		var seen []string
		run := 0
		h := ProcessInbound(s, func(ctx context.Context, _ InboundEnvelope) error {
			run++
			cur, err := s.GetEnvelope(ctx, "e1")
			if err != nil || cur == nil {
				t.Fatalf("load inside handler: %v, %v", cur, err)
			}
			seen = append(seen, cur.Status)
			return errors.New("boom " + string(rune('0'+run)))
		})
		for range 2 {
			if h(ctx, job) == nil {
				t.Fatal("handler error not returned to queue")
			}
		}
		got, err := s.GetEnvelope(ctx, "e1")
		if err != nil || got == nil || seen[1] != InboundStatusProcessing || got.Attempts != 2 || got.LastError != "boom 2" {
			t.Fatalf("seen=%v got=%+v err=%v", seen, got, err)
		}
	})
}

func TestStaleEnvelopeSettleAfterReap(t *testing.T) {
	eachInboundStore(t, func(t *testing.T, s InboundStore) {
		ctx, now := context.Background(), time.Now().UTC()
		mustOK(t, s.AddEnvelope(ctx, InboundEnvelope{ID: "e1", Source: "github", Payload: []byte(`{}`), Status: InboundStatusReceived, ReceivedAt: now, UpdatedAt: now}))
		stale, err := s.GetEnvelope(ctx, "e1")
		if err != nil || stale == nil {
			t.Fatalf("load: %v, %v", stale, err)
		}
		done := *stale
		done.Status = InboundStatusProcessed
		mustOK(t, s.UpdateEnvelope(ctx, done))
		reaper := s.(interface {
			ReapTerminalBefore(context.Context, time.Time) (int64, error)
		})
		if n, err := reaper.ReapTerminalBefore(ctx, now.Add(time.Hour)); err != nil || n != 1 {
			t.Fatalf("reap = %d, %v", n, err)
		}
		stale.Status, stale.LastError = InboundStatusFailed, "late runner failure"
		mustOK(t, s.UpdateEnvelope(ctx, *stale))
		if all, err := s.ListEnvelopes(ctx, "", 0); err != nil || len(all) != 0 {
			t.Fatalf("stale settle recreated reaped envelope: %+v, %v", all, err)
		}
	})
}

func TestInboundOutcomeSurvivesCancel(t *testing.T) {
	for name, tc := range map[string]struct {
		outcome error
		want    string
	}{"processed": {nil, InboundStatusProcessed}, "failed": {errors.New("boom"), InboundStatusFailed}} {
		t.Run(name, func(t *testing.T) {
			_, s := openInboundSQLStore(t)
			now := time.Now().UTC()
			mustOK(t, s.AddEnvelope(context.Background(), InboundEnvelope{ID: "e1", Source: "github", Payload: []byte(`{}`), Status: InboundStatusReceived, ReceivedAt: now, UpdatedAt: now}))
			payload, _ := json.Marshal(inboundJobPayload{EnvelopeID: "e1", Source: "github"})
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			h := ProcessInbound(s, func(context.Context, InboundEnvelope) error { cancel(); return tc.outcome }, WithProcessInboundLogger(func(string, ...any) {}))
			_ = h(ctx, queue.Job{ID: "j1", Payload: payload})
			if got, err := s.GetEnvelope(context.Background(), "e1"); err != nil || got == nil || got.Status != tc.want {
				t.Fatalf("after cancel = %+v, %v; want %q", got, err, tc.want)
			}
		})
	}
}

func ingestThenHangUp(t *testing.T, s InboundStore, q *hangUpQueue) {
	t.Helper()
	h := mustIngestHandler(t, IngestConfig{
		Source: "github", Verifier: TimestampedVerifier("secret", 5*time.Minute), Store: s, Queue: q, JobType: "webhook.inbound",
		DedupeKeyFunc: func(*http.Request, []byte) string { return "evt-1" },
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	q.hangUp = cancel
	body := `{"n":1}`
	h.ServeHTTP(httptest.NewRecorder(), newIngestRequest(http.MethodPost, body, signedHeaders([]byte(body), "secret")).WithContext(ctx))
}

func TestIngestKeepsDedupeKeyWhenSenderHangsUp(t *testing.T) {
	eachInboundStore(t, func(t *testing.T, s InboundStore) {
		q := &hangUpQueue{}
		ingestThenHangUp(t, s, q)
		ingestThenHangUp(t, s, q)
		if len(q.jobs) != 1 {
			t.Fatalf("%d jobs queued for one event sent twice, want 1", len(q.jobs))
		}
	})
}

func TestIngestMarksRefusedEnqueueWhenSenderHangsUp(t *testing.T) {
	eachInboundStore(t, func(t *testing.T, s InboundStore) {
		ingestThenHangUp(t, s, &hangUpQueue{stubQueue: stubQueue{err: errors.New("queue down")}})
		if all, err := s.ListEnvelopes(context.Background(), "", 0); err != nil || len(all) != 1 || all[0].Status != InboundStatusFailed {
			t.Fatalf("envelopes = %+v, %v; want 1 failed", all, err)
		}
	})
}

func checkInboundStaleSettleFenced(t *testing.T, store InboundStore) {
	t.Helper()
	ctx, now := context.Background(), time.Now().UTC()
	env := InboundEnvelope{ID: "env-stale-settle", Source: "github", DedupeKey: "del-stale", Payload: []byte(`{}`), Status: InboundStatusReceived, ReceivedAt: now, UpdatedAt: now}
	mustOK(t, store.AddEnvelope(ctx, env))
	for range 2 {
		_, err := store.(envelopeProcessingClaimer).MarkEnvelopeProcessing(ctx, env.ID)
		mustOK(t, err)
	}
	stale, err := store.GetEnvelope(ctx, env.ID)
	if err != nil || stale == nil {
		t.Fatalf("reload stale: %v %v", stale, err)
	}
	done := *stale
	done.Status, done.UpdatedAt = InboundStatusProcessed, time.Now().UTC()
	mustOK(t, store.UpdateEnvelope(ctx, done))
	late := *stale
	late.Status, late.LastError, late.UpdatedAt = InboundStatusFailed, "late runner failure", time.Now().UTC()
	mustOK(t, store.UpdateEnvelope(ctx, late))
	if got, err := store.GetEnvelope(ctx, env.ID); err != nil || got == nil || got.Status != InboundStatusProcessed || got.Attempts != 2 {
		t.Errorf("stale settle regressed processed envelope: %+v, %v", got, err)
	}

	ctl := env
	ctl.ID, ctl.DedupeKey = "env-stale-settle-ctl", "del-stale-ctl"
	mustOK(t, store.AddEnvelope(ctx, ctl))
	_, err = store.(envelopeProcessingClaimer).MarkEnvelopeProcessing(ctx, ctl.ID)
	mustOK(t, err)
	ctlNow, _ := store.GetEnvelope(ctx, ctl.ID)
	ctlFail := *ctlNow
	ctlFail.Status, ctlFail.LastError, ctlFail.UpdatedAt = InboundStatusFailed, "handler error", time.Now().UTC()
	mustOK(t, store.UpdateEnvelope(ctx, ctlFail))
	if ctlGot, _ := store.GetEnvelope(ctx, ctl.ID); ctlGot == nil || ctlGot.Status != InboundStatusFailed || ctlGot.Attempts != 1 || ctlGot.LastError != "handler error" {
		t.Errorf("control envelope = %+v", ctlGot)
	}
}

func TestInboundRedStaleSettleFenced(t *testing.T) {
	_, sqlStore := openInboundSQLStore(t)
	for name, store := range map[string]InboundStore{"sqlstore": sqlStore, "memorystore": NewMemoryInboundStore()} {
		t.Run(name, func(t *testing.T) { checkInboundStaleSettleFenced(t, store) })
	}
}

func TestProcessingClaimSkipsAProcessedEnvelopeOnEveryStore(t *testing.T) {
	_, sqlStore := openInboundSQLStore(t)
	for name, store := range map[string]interface {
		InboundStore
		envelopeProcessingClaimer
	}{"sqlstore": sqlStore, "memorystore": NewMemoryInboundStore()} {
		ctx, now := context.Background(), time.Now().UTC()
		mustOK(t, store.AddEnvelope(ctx, InboundEnvelope{ID: "e1", Source: "s", Payload: []byte(`{}`), Status: InboundStatusProcessed, Attempts: 1, ReceivedAt: now, UpdatedAt: now}))
		if admitted, err := store.MarkEnvelopeProcessing(ctx, "e1"); err != nil || admitted {
			t.Errorf("%s: processed envelope admitted (%v, %v)", name, admitted, err)
		}
		if got, _ := store.GetEnvelope(ctx, "e1"); got == nil || got.Status != InboundStatusProcessed || got.Attempts != 1 {
			t.Errorf("%s: processed envelope changed: %+v", name, got)
		}
	}
}

func TestIngestUnstorableDedupeKeyAndOwnerRefused(t *testing.T) {
	const secret = "s3cr3t"
	body := []byte(`{"event":"push"}`)
	sign := SignWithTimestamp(secret, time.Now().Unix(), "", "", body)
	for _, tc := range []struct {
		name, key, owner string
		code, wantEnvs   int
	}{
		{"key NUL", "d\x00k", "owner", http.StatusBadRequest, 0},
		{"key invalid UTF-8", "d\xffk", "owner", http.StatusBadRequest, 0},
		{"owner NUL", "key", "o\x00p", http.StatusBadRequest, 0},
		{"owner invalid UTF-8", "key", "o\xffp", http.StatusBadRequest, 0},
		{"storable callbacks", "abc-123", "u-1", http.StatusAccepted, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := NewMemoryInboundStore()
			h := mustIngestHandler(t, IngestConfig{
				Source: "github", Verifier: TimestampedVerifier(secret, 5*time.Minute), Store: store,
				DedupeKeyFunc: func(*http.Request, []byte) string { return tc.key },
				Owner:         func(*http.Request, []byte) string { return tc.owner },
			})
			if rr := postIngest(h, string(body), map[string]string{SignatureHeader: sign}); rr.Code != tc.code {
				t.Fatalf("status = %d, want %d", rr.Code, tc.code)
			}
			if envs, err := store.ListEnvelopes(context.Background(), "", 10); err != nil || len(envs) != tc.wantEnvs {
				t.Fatalf("persisted %d envelopes, err %v; want %d", len(envs), err, tc.wantEnvs)
			}
		})
	}
}

var errUnstorable = errors.New("provider answered \x00\xff")

func assertFailedWithStorableError(t *testing.T, s InboundStore) {
	t.Helper()
	all, err := s.ListEnvelopes(context.Background(), "", 0)
	if err != nil || len(all) != 1 || all[0].Status != InboundStatusFailed || all[0].LastError == "" || !textsafe.Storable(all[0].LastError) {
		t.Fatalf("envelopes = %+v, %v; want 1 failed with storable error", all, err)
	}
}

func TestInboundFailureWithUnstorableErrorIsRecorded(t *testing.T) {
	eachInboundStore(t, func(t *testing.T, s InboundStore) {
		now := time.Now().UTC()
		mustOK(t, s.AddEnvelope(context.Background(), InboundEnvelope{ID: "e1", Source: "github", Payload: []byte(`{}`), Status: InboundStatusReceived, ReceivedAt: now, UpdatedAt: now}))
		payload, _ := json.Marshal(inboundJobPayload{EnvelopeID: "e1", Source: "github"})
		h := ProcessInbound(s, func(context.Context, InboundEnvelope) error { return errUnstorable })
		if err := h(context.Background(), queue.Job{ID: "j1", Payload: payload}); !errors.Is(err, errUnstorable) {
			t.Fatalf("handler = %v, want %v", err, errUnstorable)
		}
		assertFailedWithStorableError(t, s)
	})
}

func TestIngestRefusalWithUnstorableErrorIsRecorded(t *testing.T) {
	eachInboundStore(t, func(t *testing.T, s InboundStore) {
		ingestThenHangUp(t, s, &hangUpQueue{stubQueue: stubQueue{err: errUnstorable}})
		assertFailedWithStorableError(t, s)
	})
}

func TestIngestReadRefusalMatchesBodylimit(t *testing.T) {
	const limit = 64
	h := mustIngestHandler(t, IngestConfig{
		Source: "github", Verifier: HMACSHA256Verifier("X-Hub-Signature-256", "sha256=", "secret"),
		Store: NewMemoryInboundStore(), MaxBodyBytes: limit,
	})
	other := errors.New("connection reset")
	for _, tc := range []struct {
		name string
		body io.Reader
		err  error
	}{
		{"over cap", strings.NewReader(strings.Repeat("a", limit+1)), &http.MaxBytesError{Limit: limit}},
		{"unreadable", iotest.ErrReader(other), other},
	} {
		req := httptest.NewRequest(http.MethodPost, "/hook", tc.body)
		rec, want := httptest.NewRecorder(), httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		status, phrase := bodylimit.ReadRefusal(tc.err)
		i18n.HTTPError(want, req, status, phrase)
		if rec.Code != want.Code || rec.Body.String() != want.Body.String() {
			t.Errorf("%s: got %d %q, want %d %q", tc.name, rec.Code, rec.Body, want.Code, want.Body)
		}
	}
}

func TestClaimConsumesAttemptCrashLoop(t *testing.T) {
	_, sqlStore := openSQLStore(t)
	for name, store := range map[string]LeasedStore{"sqlstore": sqlStore, "memorystore": NewMemoryStore()} {
		t.Run(name, func(t *testing.T) {
			ctx, now, lease := context.Background(), time.Now().UTC(), 30*time.Second
			addPendingAt(t, store, "d-crashloop", now)
			for i := range 3 {
				due, err := store.ClaimDueDeliveries(ctx, now.Add(time.Duration(i)*(lease+time.Second)), 10, lease)
				if err != nil || len(due) != 1 || due[0].ID != "d-crashloop" {
					t.Fatalf("claim %d: %v (%d)", i+1, err, len(due))
				}
			}
			got, err := listDelivery(store, "d-crashloop")
			mustOK(t, err)
			if got.Attempts != 3 {
				t.Fatalf("stored attempts = %d, want 3", got.Attempts)
			}
		})
	}
}

func TestSettleAttemptsCountEveryPost(t *testing.T) {
	var posts atomic.Int32
	firstArrived, releaseFirst := make(chan struct{}), make(chan struct{})
	var once, releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseFirst) }) }
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if posts.Add(1) == 1 {
			once.Do(func() { close(firstArrived) })
			<-releaseFirst
		}
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	defer release()

	store := NewMemoryStore()
	mgr := New(store, Options{MaxAttempts: 6, Backoff: []time.Duration{time.Hour}, AllowPrivateNetworks: true})
	ctx := context.Background()
	_, err := mgr.Subscribe(ctx, Subscriber{ID: "sub1", URL: srv.URL, Secret: "s", Events: []string{"*"}})
	mustOK(t, err)
	_, err = mgr.Publish(ctx, "evt", []byte(`{}`))
	mustOK(t, err)

	now := time.Now().UTC()
	due1 := claimOne(t, store, now)
	w1Done := make(chan struct{})
	go func() { defer close(w1Done); mgr.attempt(ctx, due1) }()
	select {
	case <-firstArrived:
	case <-time.After(5 * time.Second):
		t.Fatal("W1 POST never arrived")
	}
	due2 := claimOne(t, store, now.Add(time.Minute+time.Second))
	mgr.attempt(ctx, due2)
	release()
	select {
	case <-w1Done:
	case <-time.After(5 * time.Second):
		t.Fatal("W1 never finished")
	}
	got, err := listDelivery(store, due1.ID)
	mustOK(t, err)
	if posts.Load() != 2 || got.Attempts != 2 {
		t.Fatalf("posts=%d attempts=%d, want 2/2", posts.Load(), got.Attempts)
	}
}

func TestInboundAttemptsCountEveryPass(t *testing.T) {
	_, sqlStore := openInboundSQLStore(t)
	for name, store := range map[string]InboundStore{"sqlstore": sqlStore, "memorystore": NewMemoryInboundStore()} {
		t.Run(name, func(t *testing.T) {
			ctx, now := context.Background(), time.Now().UTC()
			env := InboundEnvelope{ID: "env-attempts", Source: "github", DedupeKey: "del-1", Payload: []byte(`{}`), Status: InboundStatusReceived, ReceivedAt: now, UpdatedAt: now}
			mustOK(t, store.AddEnvelope(ctx, env))
			for range 2 {
				_, err := store.(envelopeProcessingClaimer).MarkEnvelopeProcessing(ctx, env.ID)
				mustOK(t, err)
			}
			stale, err := store.GetEnvelope(ctx, env.ID)
			if err != nil || stale == nil {
				t.Fatalf("reload: %v %v", stale, err)
			}
			stale.Status, stale.Attempts, stale.LastError = InboundStatusFailed, 0, "late runner failure"
			mustOK(t, store.UpdateEnvelope(ctx, *stale))
			got, err := store.GetEnvelope(ctx, env.ID)
			if err != nil || got == nil || got.Attempts != 2 || got.Status != InboundStatusFailed || got.LastError != "late runner failure" {
				t.Fatalf("read back = %+v, %v", got, err)
			}
		})
	}
}

func TestStopDuringAuthorizeRefundsTheDelivery(t *testing.T) {
	entered := make(chan struct{}, 1)
	m := New(NewMemoryStore(), Options{Scoped: true, PollInterval: 5 * time.Millisecond, Logger: func(string, ...any) {}})
	ctx := context.Background()
	sub, err := m.SubscribeIn(ctx, Scope{Owner: "a"}, Subscriber{URL: "https://example.com/h", Secret: "x"})
	mustOK(t, err)
	_, err = m.PublishScoped(ctx, Scope{Owner: "a"}, "order.paid", []byte(`{}`))
	mustOK(t, err)
	m.opts.AuthorizeScoped = func(ctx context.Context, _ Subscriber, _ string) bool {
		entered <- struct{}{}
		<-ctx.Done()
		return false
	}
	m.Start()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("worker never asked AuthorizeScoped")
	}
	stopCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	mustOK(t, m.Stop(stopCtx))
	ds, _ := m.store.ListDeliveries(ctx, sub.ID, 0)
	if len(ds) != 1 || ds[0].Status != StatusPending || ds[0].Attempts != 0 {
		t.Errorf("after Stop during hook = %+v, want pending with attempt refunded", ds)
	}
}

func TestAuthorizeThatOutlivesTheLeaseReleasesTheClaim(t *testing.T) {
	var hits atomic.Int32
	srv := okServer(t, &hits)
	start := time.Now()
	var now atomic.Int64
	now.Store(start.UnixNano())
	m := New(NewMemoryStore(), Options{Scoped: true, AllowPrivateNetworks: true, LeasePeriod: time.Minute, Logger: func(string, ...any) {}})
	m.nowFn = func() time.Time { return time.Unix(0, now.Load()) }
	loopbackScoped(m)
	ctx := context.Background()
	sub := storeScoped(t, m, Scope{Owner: "a"}, Subscriber{URL: srv.URL, Secret: "x"})
	_, err := m.PublishScoped(ctx, Scope{Owner: "a"}, "order.paid", []byte(`{}`))
	mustOK(t, err)
	m.opts.AuthorizeScoped = func(context.Context, Subscriber, string) bool {
		now.Store(start.Add(59 * time.Second).UnixNano())
		return true
	}
	m.tick(ctx)
	ds, _ := m.store.ListDeliveries(ctx, sub.ID, 0)
	if hits.Load() != 0 || len(ds) != 1 || ds[0].Status != StatusPending || ds[0].Attempts != 0 {
		t.Errorf("hits=%d deliveries=%+v, want 0 hits and pending/0", hits.Load(), ds)
	}
}

func TestBudgetExhaustedDeliveryCountsTowardTheRun(t *testing.T) {
	m := New(NewMemoryStore(), Options{MaxAttempts: 1, AutoPauseAfter: 5, Logger: func(string, ...any) {}})
	ctx := context.Background()
	sub, err := m.Subscribe(ctx, Subscriber{URL: "https://example.com/h", Secret: "x"})
	mustOK(t, err)
	d := Delivery{ID: "spent", SubscriberID: sub.ID, Event: "order.paid", Payload: []byte(`{}`), Status: StatusPending, Attempts: 2, CreatedAt: time.Now(), UpdatedAt: time.Now()}
	mustOK(t, m.store.AddDelivery(ctx, d))
	m.attempt(ctx, d)
	if got, _ := m.store.GetSubscriber(ctx, sub.ID); got.ConsecutiveFailures != 1 {
		t.Errorf("run after budget-exhausted = %d, want 1", got.ConsecutiveFailures)
	}
	d.ID, d.Event = "spent-test", TestEvent
	_ = m.store.AddDelivery(ctx, d)
	m.attempt(ctx, d)
	if got, _ := m.store.GetSubscriber(ctx, sub.ID); got.ConsecutiveFailures != 1 {
		t.Errorf("run after budget-exhausted test = %d, want 1", got.ConsecutiveFailures)
	}
}

func TestAuthorizeDeadlineFitsTheLease(t *testing.T) {
	var left atomic.Int64
	m := New(NewMemoryStore(), Options{Scoped: true, LeasePeriod: 3 * time.Second, HTTPClient: &http.Client{Timeout: 2 * time.Second}, Logger: func(string, ...any) {}})
	ctx := context.Background()
	_, err := m.SubscribeIn(ctx, Scope{Owner: "a"}, Subscriber{URL: "https://example.com/h", Secret: "x"})
	mustOK(t, err)
	_, err = m.PublishScoped(ctx, Scope{Owner: "a"}, "order.paid", []byte(`{}`))
	mustOK(t, err)
	m.opts.AuthorizeScoped = func(ctx context.Context, _ Subscriber, _ string) bool {
		if dl, ok := ctx.Deadline(); ok {
			left.Store(int64(time.Until(dl)))
		}
		return false
	}
	m.tick(ctx)
	if got := time.Duration(left.Load()); got <= 0 || got > time.Second+100*time.Millisecond {
		t.Errorf("hook deadline = %s, want <= 1s", got)
	}
}

func TestNewSizesTheLeaseForAuthorize(t *testing.T) {
	hook := func(context.Context, Subscriber, string) bool { return true }
	for _, c := range []struct {
		name           string
		store          Store
		hook           func(context.Context, Subscriber, string) bool
		lease, timeout time.Duration
		want           time.Duration
		logged         bool
	}{
		{"short-lease", NewMemoryStore(), hook, 2 * time.Second, time.Second, 8 * time.Second, true},
		{"lease-at-the-client-timeout", NewMemoryStore(), hook, time.Second, time.Second, 8 * time.Second, true},
		{"no-client-timeout", NewMemoryStore(), hook, 8 * time.Second, 0, 14 * time.Second, true},
		{"long-client-timeout", NewMemoryStore(), hook, 12 * time.Second, 10 * time.Second, 18 * time.Second, true},
		{"no-slack", NewMemoryStore(), hook, 15 * time.Second, 10 * time.Second, 18 * time.Second, true},
		{"just-fits", NewMemoryStore(), hook, 18 * time.Second, 10 * time.Second, 18 * time.Second, false},
		{"slack-a-fifth", NewMemoryStore(), hook, 70 * time.Second, 60 * time.Second, 78 * time.Second, true},
		{"fits", NewMemoryStore(), hook, 30 * time.Second, 10 * time.Second, 30 * time.Second, false},
		{"no-hook", NewMemoryStore(), nil, 2 * time.Second, time.Second, 2 * time.Second, false},
		{"unleased-store", unleasedStore{}, hook, 2 * time.Second, time.Second, 2 * time.Second, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			var logs safeLogBuf
			m := New(c.store, Options{AuthorizeScoped: c.hook, LeasePeriod: c.lease, HTTPClient: &http.Client{Timeout: c.timeout}, Logger: logs.logf})
			if m.opts.LeasePeriod != c.want {
				t.Errorf("LeasePeriod = %s, want %s", m.opts.LeasePeriod, c.want)
			}
			if raised := strings.Contains(logs.String(), "AuthorizeScoped"); raised != c.logged {
				t.Errorf("logged = %v, want %v (%q)", raised, c.logged, logs.String())
			}
		})
	}
}

func TestSlowAuthorizeOnAShortLeaseStillSends(t *testing.T) {
	var hits, asked atomic.Int32
	srv := okServer(t, &hits)
	m := New(NewMemoryStore(), Options{
		Scoped: true, AllowPrivateNetworks: true, LeasePeriod: 2 * time.Second,
		HTTPClient: &http.Client{Timeout: time.Second}, Logger: func(string, ...any) {},
		AuthorizeScoped: func(context.Context, Subscriber, string) bool {
			if asked.Add(1) > 1 {
				time.Sleep(1500 * time.Millisecond)
			}
			return true
		},
	})
	loopbackScoped(m)
	ctx := context.Background()
	sub := storeScoped(t, m, Scope{Owner: "a"}, Subscriber{URL: srv.URL, Secret: "x"})
	_, err := m.PublishScoped(ctx, Scope{Owner: "a"}, "order.paid", []byte(`{}`))
	mustOK(t, err)
	for range 3 {
		m.tick(ctx)
		if hits.Load() > 0 {
			break
		}
	}
	ds, _ := m.store.ListDeliveries(ctx, sub.ID, 0)
	if hits.Load() != 1 || len(ds) != 1 || ds[0].Status != StatusSuccess {
		t.Fatalf("hits=%d deliveries=%+v, want 1 success", hits.Load(), ds)
	}
}

func runAuthorizeTimeoutCase(t *testing.T, atNew bool, wantHit int32) {
	t.Helper()
	const timeout, hookTook = 10 * time.Second, 4900 * time.Millisecond
	start := time.Now()
	var now, leftAtSend atomic.Int64
	var hits, asked atomic.Int32
	now.Store(start.UnixNano())
	var m *Manager
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		hits.Add(1)
		leftAtSend.Store(int64(start.Add(m.opts.LeasePeriod).Sub(m.nowFn())))
	}))
	t.Cleanup(srv.Close)
	hook := func(context.Context, Subscriber, string) bool {
		if asked.Add(1) > 1 {
			now.Add(int64(hookTook))
		}
		return true
	}
	opts := Options{Scoped: true, AllowPrivateNetworks: true, LeasePeriod: 12 * time.Second, HTTPClient: &http.Client{Timeout: timeout}, Logger: func(string, ...any) {}}
	if atNew {
		opts.AuthorizeScoped = hook
	}
	m = New(NewMemoryStore(), opts)
	m.opts.AuthorizeScoped = hook
	m.nowFn = func() time.Time { return time.Unix(0, now.Load()) }
	loopbackScoped(m)
	ctx := context.Background()
	sub := storeScoped(t, m, Scope{Owner: "a"}, Subscriber{URL: srv.URL, Secret: "x"})
	_, err := m.PublishScoped(ctx, Scope{Owner: "a"}, "order.paid", []byte(`{}`))
	mustOK(t, err)
	m.tick(ctx)
	if hits.Load() != wantHit {
		t.Fatalf("hits = %d, want %d", hits.Load(), wantHit)
	}
	if wantHit == 0 {
		if ds, _ := m.store.ListDeliveries(ctx, sub.ID, 0); len(ds) != 1 || ds[0].Status != StatusPending || ds[0].Attempts != 0 {
			t.Errorf("delivery = %+v, want pending/0", ds)
		}
		return
	}
	if left := time.Duration(leftAtSend.Load()); left < timeout {
		t.Errorf("send started with %s left, want >= %s", left, timeout)
	}
}

func TestAuthorizeLeavesTheSendItsFullTimeout(t *testing.T) {
	t.Run("hook-after-new", func(t *testing.T) { runAuthorizeTimeoutCase(t, false, 0) })
	t.Run("hook-at-new", func(t *testing.T) { runAuthorizeTimeoutCase(t, true, 1) })
}

func TestAuthorizeOutOfItsOwnDeadlineIsRefused(t *testing.T) {
	var asked atomic.Int32
	m := New(NewMemoryStore(), Options{
		Scoped: true, Logger: func(string, ...any) {}, HTTPClient: &http.Client{Timeout: time.Second},
		AuthorizeScoped: func(ctx context.Context, _ Subscriber, _ string) bool {
			if asked.Add(1) > 1 {
				<-ctx.Done()
			}
			return true
		},
	})
	m.authorizeTimeout = 50 * time.Millisecond
	ctx := context.Background()
	sub, err := m.SubscribeIn(ctx, Scope{Owner: "a"}, Subscriber{URL: "https://example.com/h", Secret: "x"})
	mustOK(t, err)
	_, err = m.PublishScoped(ctx, Scope{Owner: "a"}, "order.paid", []byte(`{}`))
	mustOK(t, err)
	m.tick(ctx)
	ds, _ := m.store.ListDeliveries(ctx, sub.ID, 0)
	if len(ds) != 1 || ds[0].Status != StatusDead || ds[0].LastError != "subscriber no longer authorized" {
		t.Errorf("delivery = %+v, want dead as refused", ds)
	}
}

type slowLookupStore struct {
	*MemoryStore
	lookup func()
}

func (s slowLookupStore) GetSubscriber(ctx context.Context, id string) (*Subscriber, error) {
	s.lookup()
	return s.MemoryStore.GetSubscriber(ctx, id)
}

func TestAuthorizeNearItsDeadlineEventuallySends(t *testing.T) {
	const deadline, timeout, hookTook = time.Second, 200 * time.Millisecond, 900 * time.Millisecond
	lease := leaseForAuthorize(timeout, deadline)
	var offset atomic.Int64
	var lookups, hits atomic.Int32
	store := slowLookupStore{MemoryStore: NewMemoryStore(), lookup: func() {
		if lookups.Add(1) == 1 {
			offset.Add(int64(lease - timeout - 100*time.Millisecond))
			return
		}
		offset.Add(int64(deadline))
	}}
	srv := okServer(t, &hits)
	m := New(store, Options{Scoped: true, AllowPrivateNetworks: true, LeasePeriod: lease, HTTPClient: &http.Client{Timeout: timeout}, Logger: func(string, ...any) {}})
	m.authorizeTimeout = deadline
	start := time.Now()
	m.nowFn = func() time.Time { return start.Add(time.Duration(offset.Load())) }
	loopbackScoped(m)
	ctx := context.Background()
	sub := storeScoped(t, m, Scope{Owner: "a"}, Subscriber{URL: srv.URL, Secret: "x"})
	_, err := m.PublishScoped(ctx, Scope{Owner: "a"}, "order.paid", []byte(`{}`))
	mustOK(t, err)
	m.opts.AuthorizeScoped = func(context.Context, Subscriber, string) bool { time.Sleep(hookTook); return true }
	m.tick(ctx)
	if ds, _ := m.store.ListDeliveries(ctx, sub.ID, 0); hits.Load() != 0 || len(ds) != 1 || ds[0].Status != StatusPending || ds[0].Attempts != 0 {
		t.Fatalf("after short claim: hits=%d delivery=%+v", hits.Load(), ds)
	}
	for range 3 {
		m.tick(ctx)
		if hits.Load() > 0 {
			break
		}
	}
	if hits.Load() != 1 {
		t.Fatalf("hits = %d, want 1", hits.Load())
	}
}

func TestAuthorizeAnswerAfterTheDeadlineIsRefused(t *testing.T) {
	late := make(chan struct{}, 1)
	m := New(NewMemoryStore(), Options{
		Scoped: true, Logger: func(string, ...any) {},
		AuthorizeScoped: func(ctx context.Context, _ Subscriber, _ string) bool {
			<-ctx.Done()
			late <- struct{}{}
			return true
		},
	})
	m.beforeAuthorizeWait = func() { <-late; time.Sleep(5 * time.Millisecond) }
	sub := Subscriber{ID: "s", Owner: "a"}
	for i := range 64 {
		if ok, answered := m.askAuthorize(context.Background(), sub, "order.paid", time.Millisecond); ok || answered {
			t.Fatalf("run %d: (%v, %v), want refusal", i, ok, answered)
		}
	}
}

func TestTickStartBarFollowsClientTimeout(t *testing.T) {
	for _, tc := range []struct {
		name    string
		timeout time.Duration
		want    int
	}{
		{"10s timeout, 30s lease", 10 * time.Second, 3},
		{"25s timeout, 30s lease", 25 * time.Second, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, clock := context.Background(), time.Now().UTC().Truncate(time.Second)
			rt := &slowReceiverRT{clock: &clock, step: 8 * time.Second, byID: map[string]int{}}
			mgr := New(NewMemoryStore(), Options{
				LeasePeriod: 30 * time.Second, PollInterval: time.Hour, AllowPrivateNetworks: true,
				HTTPClient: &http.Client{Timeout: tc.timeout, Transport: rt},
			})
			mgr.nowFn = rt.now
			_, err := mgr.Subscribe(ctx, Subscriber{ID: "sub1", URL: "https://receiver.example/hook", Secret: "s", Events: []string{"*"}})
			mustOK(t, err)
			for range 5 {
				_, err = mgr.Publish(ctx, "evt", []byte(`{}`))
				mustOK(t, err)
			}
			mgr.tick(ctx)
			if rt.n != tc.want {
				t.Fatalf("first tick POSTed %d, want %d", rt.n, tc.want)
			}
		})
	}
}

func TestStaleReleaseKeepsNewClaim(t *testing.T) {
	eachLeasedStore(t, func(t *testing.T, s LeasedStore) {
		ctx, now := context.Background(), time.Now().UTC().Truncate(time.Second)
		addPendingAt(t, s, "d1", now)
		a := claimOne(t, s, now)
		b := claimOne(t, s, now.Add(2*time.Minute))
		mustOK(t, s.(claimReleaser).releaseClaim(ctx, a, now.Add(2*time.Minute)))
		got, err := listDelivery(s, "d1")
		mustOK(t, err)
		if got.Attempts != 2 || !got.NextAttemptAt.Equal(b.NextAttemptAt) {
			t.Fatalf("after stale release: attempts=%d next=%v, want 2/%v", got.Attempts, got.NextAttemptAt, b.NextAttemptAt)
		}
	})
}

func assertAllSucceededOnce(t *testing.T, store Store, byID map[string]int, wantN int) {
	t.Helper()
	all, err := store.ListDeliveries(context.Background(), "", 10)
	if err != nil || len(all) != wantN {
		t.Fatalf("list: %v (n=%d)", err, len(all))
	}
	for _, d := range all {
		if byID[d.ID] != 1 || d.Status != StatusSuccess || d.Attempts != 1 {
			t.Errorf("delivery %s: POSTs=%d status=%q attempts=%d", d.ID, byID[d.ID], d.Status, d.Attempts)
		}
	}
}

func TestTickReleasesClaimsItCannotRun(t *testing.T) {
	eachLeasedStore(t, func(t *testing.T, store LeasedStore) {
		ctx, clock := context.Background(), time.Now().UTC().Truncate(time.Second)
		rt := &slowReceiverRT{clock: &clock, step: 8 * time.Second, byID: map[string]int{}}
		opts := Options{MaxAttempts: 5, LeasePeriod: 30 * time.Second, PollInterval: time.Hour, AllowPrivateNetworks: true, HTTPClient: &http.Client{Timeout: 10 * time.Second, Transport: rt}}
		first, second := New(store, opts), New(store, opts)
		first.nowFn, second.nowFn = rt.now, rt.now
		rt.hookAt, rt.hook = 4, func() { second.tick(ctx) }
		_, err := first.Subscribe(ctx, Subscriber{ID: "sub1", URL: "https://receiver.example/hook", Secret: "s", Events: []string{"*"}})
		mustOK(t, err)
		for range 5 {
			_, err = first.Publish(ctx, "evt", []byte(`{}`))
			mustOK(t, err)
		}
		for range 4 {
			first.tick(ctx)
			rt.mu.Lock()
			clock = clock.Add(time.Second)
			rt.mu.Unlock()
		}
		assertAllSucceededOnce(t, store, rt.byID, 5)
	})
}

type cancelOnPostRT struct {
	cancel context.CancelFunc
	byID   map[string]int
}

func (rt *cancelOnPostRT) RoundTrip(req *http.Request) (*http.Response, error) {
	rt.byID[req.Header.Get(DeliveryIDHeader)]++
	rt.cancel()
	return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Request: req}, nil
}

func TestShutdownTickRefundsUnstarted(t *testing.T) {
	eachLeasedStore(t, func(t *testing.T, store LeasedStore) {
		ctx := context.Background()
		tickCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		rt := &cancelOnPostRT{cancel: cancel, byID: map[string]int{}}
		mgr := New(store, Options{MaxAttempts: 1, LeasePeriod: time.Minute, PollInterval: time.Hour, AllowPrivateNetworks: true, HTTPClient: &http.Client{Timeout: 10 * time.Second, Transport: rt}})
		_, err := mgr.Subscribe(ctx, Subscriber{ID: "sub1", URL: "https://receiver.example/hook", Secret: "s", Events: []string{"*"}})
		mustOK(t, err)
		for range 4 {
			_, err = mgr.Publish(ctx, "evt", []byte(`{}`))
			mustOK(t, err)
		}
		mgr.tick(tickCtx)
		if len(rt.byID) != 1 {
			t.Fatalf("cancelled tick POSTed %d, want 1", len(rt.byID))
		}
		mgr.tick(ctx)
		assertAllSucceededOnce(t, store, rt.byID, 4)
	})
}

func TestClaimSettlesRetrySQLiteBusy(t *testing.T) {
	for _, arm := range []string{"success", "retry", "dead", "release"} {
		t.Run(arm, func(t *testing.T) {
			ctx, db := context.Background(), openBusySQLite(t)
			store := openPlaintext(t, db)
			now := time.Now().UTC()
			mustOK(t, store.AddSubscriber(ctx, Subscriber{ID: "sub", URL: "https://example.com/hook", Secret: "secret", Active: true, Created: now}))
			mustOK(t, store.AddDelivery(ctx, Delivery{ID: "delivery", SubscriberID: "sub", Event: "t", Payload: []byte("{}"), Status: StatusPending, CreatedAt: now, UpdatedAt: now}))
			claim := claimOne(t, store, now)
			unlocked := holdBusyLock(t, ctx, db)
			var err error
			if arm == "release" {
				err = store.releaseClaim(ctx, claim, now)
			} else {
				claim.Status = map[string]DeliveryStatus{"success": StatusSuccess, "retry": StatusPending, "dead": StatusDead}[arm]
				claim.NextAttemptAt = now.Add(time.Second)
				err = store.UpdateDelivery(ctx, claim)
			}
			mustOK(t, <-unlocked)
			mustOK(t, err)
			rows, err := store.ListDeliveries(ctx, "sub", 10)
			if err != nil || len(rows) != 1 || rows[0].NextAttemptAt.Equal(claim.claimedUntil) {
				t.Fatalf("deliveries=%+v err=%v", rows, err)
			}
		})
	}
}

func TestExpiredClaimPastBudgetIsDead(t *testing.T) {
	eachLeasedStore(t, func(t *testing.T, store LeasedStore) {
		var posts atomic.Int32
		srv := okServer(t, &posts)
		const lease = 30 * time.Second
		mgr := New(store, Options{MaxAttempts: 1, LeasePeriod: lease, AllowPrivateNetworks: true})
		clock := time.Now().UTC().Truncate(time.Second)
		mgr.nowFn = func() time.Time { return clock }
		ctx := context.Background()
		_, err := mgr.Subscribe(ctx, Subscriber{ID: "sub1", URL: srv.URL, Secret: "s", Events: []string{"*"}})
		mustOK(t, err)
		_, err = mgr.Publish(ctx, "evt", []byte(`{}`))
		mustOK(t, err)
		claimed, err := store.ClaimDueDeliveries(ctx, clock, 10, lease)
		if err != nil || len(claimed) != 1 {
			t.Fatalf("crashed claim: %v (%d)", err, len(claimed))
		}
		clock = clock.Add(lease + time.Second)
		mgr.tick(ctx)
		if mgr.deliveriesTotal.Load() != 1 || mgr.failuresTotal.Load() != 1 || posts.Load() != 0 {
			t.Fatalf("metrics=%d/%d posts=%d", mgr.deliveriesTotal.Load(), mgr.failuresTotal.Load(), posts.Load())
		}
		got, err := listDelivery(store, claimed[0].ID)
		mustOK(t, err)
		if got.Status != StatusDead {
			t.Fatalf("status=%q attempts=%d, want dead", got.Status, got.Attempts)
		}
	})
}

func TestClaimSqliteLogsFailedRollback(t *testing.T) {
	db, mock, err := sqlmock.New()
	mustOK(t, err)
	defer db.Close()
	s := &SQLStore{db: db, subTable: "webhook_subscribers", delTable: "webhook_deliveries", dialect: "sqlite", codec: NoopSecretCodec{}}
	var logs strings.Builder
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn})))
	t.Cleanup(func() { slog.SetDefault(previous) })

	mock.ExpectExec("BEGIN IMMEDIATE").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery("SELECT .* FROM webhook_deliveries").WillReturnError(errors.New("claim read failed"))
	mock.ExpectExec("ROLLBACK").WillReturnError(errors.New("rollback failed"))

	if _, err := s.ClaimDueDeliveries(context.Background(), time.Now(), 1, time.Second); err == nil {
		t.Fatal("failed claim read was not returned")
	}
	mustOK(t, mock.ExpectationsWereMet())
	if !strings.Contains(logs.String(), "rolling back an abandoned claim") {
		t.Fatalf("failed rollback was swallowed: %q", logs.String())
	}
}

func TestClaimLeaseNegativeRejected(t *testing.T) {
	now, ctx := time.Now().UTC(), context.Background()
	_, sqls := openSQLStore(t)
	for name, s := range map[string]LeasedStore{"memory": NewMemoryStore(), "sql": sqls} {
		addPendingAt(t, s, "d-negdur", now.Add(-time.Minute))
		if _, err := s.ClaimDueDeliveries(ctx, now, 1, -time.Second); err == nil || !strings.Contains(err.Error(), "leasePeriod") {
			t.Fatalf("%s: err = %v, want leasePeriod error", name, err)
		}
	}
}

func TestClaimLeaseZeroKeepsDefault(t *testing.T) {
	now, ctx := time.Now().UTC(), context.Background()
	want := now.Add(30 * time.Second)
	_, sqls := openSQLStore(t)
	for name, s := range map[string]LeasedStore{"memory": NewMemoryStore(), "sql": sqls} {
		addPendingAt(t, s, "d-negdur", now.Add(-time.Minute))
		got, err := s.ClaimDueDeliveries(ctx, now, 1, 0)
		if err != nil || len(got) != 1 || !got[0].NextAttemptAt.Equal(want) {
			t.Fatalf("%s: got=%+v err=%v want %v", name, got, err, want)
		}
	}
}

func assertDeliveryStatus(t *testing.T, s Store, subID string, want DeliveryStatus, wantErr string) {
	t.Helper()
	list, err := s.ListDeliveries(context.Background(), subID, 10)
	if err != nil || len(list) != 1 || list[0].Status != want || (wantErr != "*" && list[0].LastError != wantErr) {
		t.Errorf("sub %s = %+v, %v; want status=%s err=%q", subID, list, err, want, wantErr)
	}
}

func TestDeadNeverOverwritesSuccess(t *testing.T) {
	eachLeasedStore(t, func(t *testing.T, s LeasedStore) {
		ctx, now := context.Background(), time.Now().Truncate(time.Second)
		d := pendingDelivery("d1", now)
		mustOK(t, s.AddDelivery(ctx, d))
		d.Status, d.NextAttemptAt = StatusSuccess, time.Time{}
		mustOK(t, s.UpdateDelivery(ctx, d))
		d.Status, d.LastError = StatusDead, "attempt budget exhausted"
		mustOK(t, s.UpdateDelivery(ctx, d))
		assertDeliveryStatus(t, s, "s", StatusSuccess, "")

		d.SubscriberID, d.ID, d.Status = "s2", "d2", StatusPending
		mustOK(t, s.AddDelivery(ctx, d))
		d.Status = StatusDead
		mustOK(t, s.UpdateDelivery(ctx, d))
		d.Status, d.LastError = StatusSuccess, ""
		mustOK(t, s.UpdateDelivery(ctx, d))
		assertDeliveryStatus(t, s, "s2", StatusSuccess, "*")

		d.SubscriberID, d.ID, d.Status = "s3", "d3", StatusPending
		mustOK(t, s.AddDelivery(ctx, d))
		d.Status, d.LastError = StatusDead, "attempt budget exhausted"
		mustOK(t, s.UpdateDelivery(ctx, d))
		for _, late := range []DeliveryStatus{StatusPending, StatusFailed} {
			d.Status, d.LastError = late, "stale retry"
			mustOK(t, s.UpdateDelivery(ctx, d))
			assertDeliveryStatus(t, s, "s3", StatusDead, "*")
		}
	})
}

func TestFallbackTickReachesMaxAttempts(t *testing.T) {
	eachLeasedStore(t, func(t *testing.T, inner LeasedStore) {
		var posts atomic.Int32
		srv := statusServer(t, http.StatusInternalServerError, &posts)
		const maxAttempts = 3
		mgr := New(storeOnly{inner}, Options{MaxAttempts: maxAttempts, Backoff: []time.Duration{0}, PollInterval: time.Hour, AllowPrivateNetworks: true})
		clock := time.Now().UTC().Truncate(time.Second)
		mgr.nowFn = func() time.Time { return clock }
		ctx := context.Background()
		_, err := mgr.Subscribe(ctx, Subscriber{ID: "sub1", URL: srv.URL, Secret: "s", Events: []string{"*"}})
		mustOK(t, err)
		if ids, err := mgr.Publish(ctx, "evt", []byte(`{}`)); err != nil || ids != 1 {
			t.Fatalf("publish: %v (%d)", err, ids)
		}
		for range 2 * maxAttempts {
			clock = clock.Add(time.Second)
			mgr.tick(ctx)
		}
		all, err := inner.ListDeliveries(ctx, "", 10)
		if err != nil || len(all) != 1 || posts.Load() != maxAttempts || all[0].Status != StatusDead || all[0].Attempts != maxAttempts {
			t.Fatalf("posts=%d deliveries=%+v err=%v", posts.Load(), all, err)
		}
	})
}

func TestSQLStore_ClaimDueDeliveriesIsExclusive(t *testing.T) {
	_, store := openSQLStore(t)
	ctx, now := context.Background(), time.Now()
	addPendingAt(t, store, "d1", now.Add(-time.Second))
	a, err := store.ClaimDueDeliveries(ctx, now, 10, 30*time.Second)
	mustOK(t, err)
	b, err := store.ClaimDueDeliveries(ctx, now, 10, 30*time.Second)
	mustOK(t, err)
	if len(a)+len(b) != 1 {
		t.Fatalf("exclusive claim broken: A=%d B=%d", len(a), len(b))
	}
}

func TestSQLStore_LeasedRowBecomesClaimableAgainAfterLeaseExpires(t *testing.T) {
	_, store := openSQLStore(t)
	ctx, now := context.Background(), time.Now()
	addPendingAt(t, store, "d2", now.Add(-time.Second))
	if got, err := store.ClaimDueDeliveries(ctx, now, 10, 100*time.Millisecond); err != nil || len(got) != 1 {
		t.Fatalf("first claim: %v %d", err, len(got))
	}
	if got2, _ := store.ClaimDueDeliveries(ctx, now, 10, 100*time.Millisecond); len(got2) != 0 {
		t.Fatalf("second claim inside lease got %d", len(got2))
	}
	if got3, err := store.ClaimDueDeliveries(ctx, now.Add(500*time.Millisecond), 10, 30*time.Second); err != nil || len(got3) != 1 {
		t.Fatalf("post-expiry claim: %v %d", err, len(got3))
	}
}

func TestMemoryStore_ClaimDueDeliveriesIsExclusive(t *testing.T) {
	store, ctx, now := NewMemoryStore(), context.Background(), time.Now()
	addPendingAt(t, store, "d", now.Add(-time.Second))
	a, _ := store.ClaimDueDeliveries(ctx, now, 10, 30*time.Second)
	b, _ := store.ClaimDueDeliveries(ctx, now, 10, 30*time.Second)
	if len(a)+len(b) != 1 {
		t.Fatalf("exclusive claim broken: A=%d B=%d", len(a), len(b))
	}
}

func TestLeaseOutlivesClientTimeout(t *testing.T) {
	eachLeasedStore(t, func(t *testing.T, store LeasedStore) {
		ctx, clock := context.Background(), time.Now().UTC().Truncate(time.Second)
		rt := &slowReceiverRT{clock: &clock, step: 20 * time.Second, byID: map[string]int{}}
		var logs safeLogBuf
		opts := Options{
			LeasePeriod: 10 * time.Second, PollInterval: time.Hour, AllowPrivateNetworks: true,
			HTTPClient: &http.Client{Timeout: 30 * time.Second, Transport: rt}, Logger: logs.logf,
		}
		first, second := New(store, opts), New(store, opts)
		first.nowFn, second.nowFn = rt.now, rt.now
		rt.hookAt, rt.hook = 1, func() { second.tick(ctx) }
		_, err := first.Subscribe(ctx, Subscriber{ID: "sub1", URL: "https://receiver.example/hook", Secret: "s", Events: []string{"*"}})
		mustOK(t, err)
		_, err = first.Publish(ctx, "evt", []byte(`{}`))
		mustOK(t, err)
		first.tick(ctx)
		if rt.n != 1 || first.opts.LeasePeriod != time.Minute || !strings.Contains(logs.String(), "LeasePeriod") {
			t.Errorf("n=%d lease=%s logs=%q", rt.n, first.opts.LeasePeriod, logs.String())
		}
	})
}

func TestLeaseLongerThanClientTimeoutKept(t *testing.T) {
	for _, tc := range []struct {
		name           string
		lease, timeout time.Duration
	}{
		{"lease past the timeout", 15 * time.Second, 10 * time.Second},
		{"no client timeout", 5 * time.Second, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logged bool
			m := New(NewMemoryStore(), Options{
				LeasePeriod: tc.lease, AllowPrivateNetworks: true, HTTPClient: &http.Client{Timeout: tc.timeout},
				Logger: func(string, ...any) { logged = true },
			})
			if m.opts.LeasePeriod != tc.lease || logged {
				t.Errorf("LeasePeriod = %s (logged %v), want %s untouched", m.opts.LeasePeriod, logged, tc.lease)
			}
		})
	}
	for _, lease := range []time.Duration{5 * time.Second, 10 * time.Second} {
		if m := New(NewMemoryStore(), Options{LeasePeriod: lease, Logger: func(string, ...any) {}}); m.opts.LeasePeriod != 20*time.Second {
			t.Errorf("lease %s under default 10s client timeout = %s, want 20s", lease, m.opts.LeasePeriod)
		}
	}
}

func TestNewRaisesShortLeaseOnlyForLeasedStore(t *testing.T) {
	client := &http.Client{Timeout: 10 * time.Second}
	var leasedLogs, plainLogs safeLogBuf
	m := New(NewMemoryStore(), Options{LeasePeriod: 5 * time.Second, HTTPClient: client, Logger: leasedLogs.logf})
	if m.opts.LeasePeriod <= client.Timeout || !strings.Contains(leasedLogs.String(), "raised") {
		t.Fatalf("LeasedStore: lease=%s logs=%q", m.opts.LeasePeriod, leasedLogs.String())
	}
	m2 := New(unleasedStore{}, Options{LeasePeriod: 5 * time.Second, HTTPClient: client, Logger: plainLogs.logf})
	if m2.opts.LeasePeriod != 5*time.Second || plainLogs.String() != "" {
		t.Fatalf("plain store: lease=%s logs=%q", m2.opts.LeasePeriod, plainLogs.String())
	}
}

func TestUnknownLeaseIsNotTooShort(t *testing.T) {
	m := New(NewMemoryStore(), Options{LeasePeriod: time.Minute})
	if m.leaseTooShort(Delivery{}) {
		t.Fatal("claim with no lease refused as too short")
	}
	if !m.leaseTooShort(Delivery{claimedUntil: time.Now().Add(time.Second)}) {
		t.Fatal("lease 1s from expiry was started")
	}
}

type deadlineStore struct {
	*MemoryStore
	mu    sync.Mutex
	calls map[string]bool
}

func (s *deadlineStore) note(name string, ctx context.Context) {
	_, ok := ctx.Deadline()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls[name] = ok
}
func (s *deadlineStore) UpdateDelivery(ctx context.Context, d Delivery) error {
	s.note("update", ctx)
	return s.MemoryStore.UpdateDelivery(ctx, d)
}
func (s *deadlineStore) releaseClaim(ctx context.Context, d Delivery, now time.Time) error {
	s.note("release", ctx)
	return s.MemoryStore.releaseClaim(ctx, d, now)
}

func TestSettleWritesAreBounded(t *testing.T) {
	store := &deadlineStore{MemoryStore: NewMemoryStore(), calls: map[string]bool{}}
	m := New(store, Options{})
	m.saveDelivery(Delivery{ID: "d1", Status: StatusSuccess})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	m.releaseClaims(ctx, store, []Delivery{{ID: "d2"}})
	for _, name := range []string{"update", "release"} {
		if bounded, ran := store.calls[name]; !ran || !bounded {
			t.Errorf("%s: ran=%v bounded=%v", name, ran, bounded)
		}
	}
}

func TestStaleRetryKeepsLiveLease(t *testing.T) {
	eachLeasedStore(t, func(t *testing.T, s LeasedStore) {
		ctx, now := context.Background(), time.Now().UTC().Truncate(time.Second)
		addPendingAt(t, s, "d1", now)
		a := claimOne(t, s, now)
		b := claimOne(t, s, now.Add(2*time.Minute))
		a.Status, a.LastError, a.NextAttemptAt, a.UpdatedAt = StatusPending, "http 500", now.Add(2*time.Minute+10*time.Second), now.Add(2*time.Minute)
		mustOK(t, s.UpdateDelivery(ctx, a))
		got, err := s.ClaimDueDeliveries(ctx, now.Add(2*time.Minute+20*time.Second), 10, time.Minute)
		if err != nil || len(got) != 0 {
			t.Fatalf("third worker claimed inside B's lease: %+v, %v", got, err)
		}
		b.Status, b.LastError, b.NextAttemptAt = StatusPending, "http 502", now.Add(4*time.Minute)
		mustOK(t, s.UpdateDelivery(ctx, b))
		list, err := s.ListDeliveries(ctx, "s", 10)
		if err != nil || len(list) != 1 || list[0].LastError != "http 502" || !list[0].NextAttemptAt.Equal(now.Add(4*time.Minute)) {
			t.Fatalf("live claimant retry = %+v, %v", list, err)
		}
	})
}

func TestStaleDeadSettleKeepsReplay(t *testing.T) {
	eachLeasedStore(t, func(t *testing.T, s LeasedStore) {
		ctx, now := context.Background(), time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
		addPendingAt(t, s, "d1", now)
		a := claimOne(t, s, now)
		b := claimOne(t, s, now.Add(2*time.Minute))
		b.Status, b.LastError = StatusDead, "attempt budget exhausted"
		mustOK(t, s.UpdateDelivery(ctx, b))
		assertDeliveryStatus(t, s, "s", StatusDead, "*")
		mustOK(t, s.(ReplayableStore).ResetDelivery(ctx, "d1"))
		a.Status, a.LastError = StatusDead, "http 500"
		mustOK(t, s.UpdateDelivery(ctx, a))
		if list, err := s.ListDeliveries(ctx, "s", 10); err != nil || len(list) != 1 || list[0].Status != StatusPending || list[0].LastError != "" || list[0].Attempts != 0 {
			t.Fatalf("replayed delivery = %+v, %v", list, err)
		}
	})
}

func TestStaleSuccessLandsOverDeadLetter(t *testing.T) {
	eachLeasedStore(t, func(t *testing.T, s LeasedStore) {
		ctx, now := context.Background(), time.Now().UTC().Truncate(time.Second)
		addPendingAt(t, s, "d1", now)
		a := claimOne(t, s, now)
		b := claimOne(t, s, now.Add(2*time.Minute))
		b.Status, b.LastError = StatusDead, "attempt budget exhausted"
		mustOK(t, s.UpdateDelivery(ctx, b))
		a.Status, a.LastError, a.NextAttemptAt = StatusSuccess, "", time.Time{}
		mustOK(t, s.UpdateDelivery(ctx, a))
		assertDeliveryStatus(t, s, "s", StatusSuccess, "*")
	})
}

func TestStaleSettleRecreatesNoReapedRow(t *testing.T) {
	eachLeasedStore(t, func(t *testing.T, s LeasedStore) {
		ctx, now := context.Background(), time.Now().UTC().Truncate(time.Second)
		addPendingAt(t, s, "d1", now)
		a := claimOne(t, s, now)
		done := a
		done.Status, done.NextAttemptAt = StatusSuccess, time.Time{}
		mustOK(t, s.UpdateDelivery(ctx, done))
		if n, err := s.(RetentionSweeper).ReapTerminalBefore(ctx, now.Add(time.Hour)); err != nil || n != 1 {
			t.Fatalf("reap = %d, %v", n, err)
		}
		for _, st := range []DeliveryStatus{StatusPending, StatusDead} {
			stale := a
			stale.Status, stale.LastError, stale.NextAttemptAt = st, "http 500", now.Add(time.Minute)
			mustOK(t, s.UpdateDelivery(ctx, stale))
			if list, err := s.ListDeliveries(ctx, "", 10); err != nil || len(list) != 0 {
				t.Fatalf("stale %s recreated reaped row: %+v, %v", st, list, err)
			}
		}
	})
}

func TestResetAndReapTouchOnlyTheirRowsOnEveryStore(t *testing.T) {
	eachLeasedStore(t, func(t *testing.T, s LeasedStore) {
		ctx, old := context.Background(), time.Now().UTC().Add(-time.Hour)
		for id, st := range map[string]DeliveryStatus{"live": StatusPending, "sent": StatusSuccess, "dead": StatusDead} {
			mustOK(t, s.AddDelivery(ctx, Delivery{
				ID: id, SubscriberID: "s", Event: "e", Payload: []byte(`{}`), Status: st, Attempts: 2,
				NextAttemptAt: old.Add(24 * time.Hour), CreatedAt: old, UpdatedAt: old,
			}))
		}
		mustOK(t, s.(ReplayableStore).ResetDelivery(ctx, "live"))
		if got, _ := listDelivery(s, "live"); got.ID == "" || got.Attempts != 2 {
			t.Errorf("ResetDelivery changed pending row: %+v", got)
		}
		_, err := s.(RetentionSweeper).ReapTerminalBefore(ctx, time.Now())
		mustOK(t, err)
		if dead, _ := listDelivery(s, "dead"); dead.ID == "" {
			t.Error("retention reaped dead delivery")
		}
		if sent, _ := listDelivery(s, "sent"); sent.ID != "" {
			t.Error("retention kept old success delivery")
		}
	})
}

func TestClaimConsumesOneAttemptOnEveryStore(t *testing.T) {
	eachLeasedStore(t, func(t *testing.T, s LeasedStore) {
		ctx, now := context.Background(), time.Now().UTC()
		addPendingAt(t, s, "d1", now.Add(-time.Second))
		claimed, err := s.ClaimDueDeliveries(ctx, now, 10, time.Minute)
		if err != nil || len(claimed) != 1 || claimed[0].Attempts != 1 {
			t.Fatalf("claim = %+v, %v", claimed, err)
		}
		if ds, _ := s.ListDeliveries(ctx, "s", 10); len(ds) != 1 || ds[0].Attempts != 1 {
			t.Errorf("stored row did not record attempt: %+v", ds)
		}
	})
}

func TestStopMidPOSTRefundsTheAttempt(t *testing.T) {
	started, release := make(chan struct{}, 1), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case started <- struct{}{}:
		default:
		}
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer srv.Close()
	defer close(release)

	store := NewMemoryStore()
	mgr := New(store, Options{MaxAttempts: 1, Backoff: []time.Duration{0}, PollInterval: 5 * time.Millisecond, HTTPClient: &http.Client{Timeout: 30 * time.Second}, AllowPrivateNetworks: true})
	ctx := context.Background()
	sub, err := mgr.Subscribe(ctx, Subscriber{URL: srv.URL, Secret: "x"})
	mustOK(t, err)
	_, err = mgr.Publish(ctx, "x", []byte("{}"))
	mustOK(t, err)
	mgr.Start()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("delivery never sent")
	}
	mustOK(t, mgr.Stop(ctx))
	ds, err := store.ListDeliveries(ctx, sub.ID, 10)
	if err != nil || len(ds) != 1 || ds[0].Status != StatusPending || ds[0].Attempts != 0 || mgr.FailuresTotal() != 0 {
		t.Fatalf("after stop: deliveries=%+v err=%v failures=%d", ds, err, mgr.FailuresTotal())
	}
}

func runClaimWorker(ctx context.Context, s *SQLStore, now time.Time, start <-chan struct{}) (ids, errs []string) {
	<-start
	for empty := 0; empty < 2; {
		if ctx.Err() != nil {
			return ids, append(errs, ctx.Err().Error())
		}
		batch, err := s.ClaimDueDeliveries(ctx, now, 5, time.Minute)
		switch {
		case err != nil:
			errs = append(errs, err.Error())
			time.Sleep(2 * time.Millisecond)
		case len(batch) == 0:
			empty++
		default:
			empty = 0
			ids = append(ids, deliveryIDs(batch)...)
		}
	}
	return ids, errs
}

func TestSQLiteClaimConcurrentNoBusy(t *testing.T) {
	dsn := "file:" + filepath.ToSlash(filepath.Join(t.TempDir(), "webhook.db")) + "?_busy_timeout=5000&_journal_mode=WAL&_txlock=deferred"
	db, err := sql.Open("sqlite3", dsn)
	mustOK(t, err)
	db.SetMaxOpenConns(8)
	t.Cleanup(func() { _ = db.Close() })
	s := openPlaintext(t, db)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	now := time.Now().UTC().Truncate(time.Second)
	const rows, workers = 200, 4
	for i := range rows {
		addPendingAt(t, s, fmt.Sprintf("d%03d", i), now)
	}
	start := make(chan struct{})
	var wg sync.WaitGroup
	claims, errs := make([][]string, workers), make([][]string, workers)
	for w := range workers {
		wg.Add(1)
		go func() { defer wg.Done(); claims[w], errs[w] = runClaimWorker(ctx, s, now, start) }()
	}
	close(start)
	wg.Wait()

	var failures []string
	seen := map[string]int{}
	for w := range workers {
		failures = append(failures, errs[w]...)
		for _, id := range claims[w] {
			seen[id]++
		}
	}
	if len(failures) > 0 {
		t.Errorf("%d claim errors from concurrent workers: %q", len(failures), failures[:min(len(failures), 5)])
	}
	if len(seen) != rows {
		t.Errorf("claimed %d distinct deliveries, want %d", len(seen), rows)
	}
	for id, n := range seen {
		if n != 1 {
			t.Errorf("delivery %s claimed %d times, want 1", id, n)
		}
	}
}

type plainFlakyStore struct {
	Store
	fails atomic.Int32
}

func (s *plainFlakyStore) GetSubscriber(ctx context.Context, id string) (*Subscriber, error) {
	if s.fails.Add(1) == 1 {
		return nil, errors.New("transient lookup failure")
	}
	return s.Store.GetSubscriber(ctx, id)
}

type leasedFlakyStore struct {
	*MemoryStore
	fails atomic.Int32
}

func (s *leasedFlakyStore) GetSubscriber(ctx context.Context, id string) (*Subscriber, error) {
	if s.fails.Add(1) == 1 {
		return nil, errors.New("transient lookup failure")
	}
	return s.MemoryStore.GetSubscriber(ctx, id)
}

type cancelRT struct{ fails atomic.Int32 }

func (c *cancelRT) RoundTrip(r *http.Request) (*http.Response, error) {
	if c.fails.Add(1) == 1 {
		return nil, context.Canceled
	}
	return http.DefaultTransport.RoundTrip(r)
}

func TestTransientLookupKeepsDeliveryRetryable(t *testing.T) {
	for _, tc := range []struct {
		name   string
		store  Store
		client *http.Client
	}{
		{"plain tick path", &plainFlakyStore{Store: storeOnly{NewMemoryStore()}}, nil},
		{"leased claim path", &leasedFlakyStore{MemoryStore: NewMemoryStore()}, nil},
		{"cancel during HTTP attempt", NewMemoryStore(), &http.Client{Transport: &cancelRT{}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var hits atomic.Int32
			srv := okServer(t, &hits)
			mgr := New(tc.store, Options{MaxAttempts: 5, Backoff: []time.Duration{0}, PollInterval: time.Hour, AllowPrivateNetworks: true, HTTPClient: tc.client})
			ctx := context.Background()
			_, err := mgr.Subscribe(ctx, Subscriber{URL: srv.URL, Secret: "testsecret", Events: []string{"**"}})
			mustOK(t, err)
			_, err = mgr.Publish(ctx, "order.created", []byte(`{"id":1}`))
			mustOK(t, err)
			mgr.tick(ctx)
			due, err := tc.store.ListDeliveries(ctx, "", 10)
			if err != nil || len(due) != 1 || due[0].Status == StatusDead {
				t.Fatalf("first tick = %+v, %v; must stay retryable", due, err)
			}
			mgr.tick(ctx)
			after, err := tc.store.ListDeliveries(ctx, "", 10)
			if err != nil || len(after) != 1 || hits.Load() != 1 || after[0].Status != StatusSuccess {
				t.Fatalf("recovery tick = hits:%d deliveries:%+v err:%v", hits.Load(), after, err)
			}
		})
	}
}

func TestStaleSettleCannotResurrectDelivered(t *testing.T) {
	ctx, lease := context.Background(), 50*time.Millisecond
	_, sqls := openSQLStore(t)
	for name, store := range map[string]LeasedStore{"SQLStore": sqls, "MemoryStore": NewMemoryStore()} {
		t.Run(name, func(t *testing.T) {
			now := time.Now().UTC()
			addPendingAt(t, store, "d1", now.Add(-time.Second))
			a, err := store.ClaimDueDeliveries(ctx, now, 1, lease)
			if err != nil || len(a) != 1 {
				t.Fatalf("claim A: %v (%d)", err, len(a))
			}
			b, err := store.ClaimDueDeliveries(ctx, now.Add(2*lease), 1, lease)
			if err != nil || len(b) != 1 || b[0].ID != a[0].ID {
				t.Fatalf("claim B: %v (%d)", err, len(b))
			}
			delivered := b[0]
			delivered.Attempts++
			delivered.Status, delivered.NextAttemptAt = StatusSuccess, time.Time{}
			mustOK(t, store.UpdateDelivery(ctx, delivered))
			stale := a[0]
			stale.Attempts++
			stale.Status, stale.LastError, stale.NextAttemptAt = StatusPending, "stale worker failure", time.Now().Add(time.Minute)
			mustOK(t, store.UpdateDelivery(ctx, stale))
			assertDeliveryStatus(t, store, "s", StatusSuccess, "*")
		})
	}
}

func TestDeliveryLookupErrorPrivacy(t *testing.T) {
	store := &leasedFlakyStore{MemoryStore: NewMemoryStore()}
	mgr := New(store, Options{AllowPrivateNetworks: true})
	ctx := t.Context()
	sub, err := mgr.Subscribe(ctx, Subscriber{URL: "https://receiver.example", Secret: "fixture"})
	mustOK(t, err)
	_, err = mgr.Publish(ctx, "orders.created", []byte("{}"))
	mustOK(t, err)
	mgr.tick(ctx)
	assertDeliveryStatus(t, store, sub.ID, StatusPending, "subscriber lookup failed")
}

func TestInvalidStoredRequestClearsPreviousResponse(t *testing.T) {
	ctx, store := t.Context(), NewMemoryStore()
	mgr := New(store, Options{MaxAttempts: 3})
	mustOK(t, store.AddSubscriber(ctx, Subscriber{ID: "sub", Active: true, URL: "https://receiver.example/%zz"}))
	mustOK(t, store.AddDelivery(ctx, Delivery{
		ID: "delivery", SubscriberID: "sub", Status: StatusPending, Attempts: 1,
		ResponseStatus: http.StatusBadGateway, ResponseBody: "previous response",
	}))
	mgr.tick(ctx)
	got, err := store.GetDelivery(ctx, "delivery")
	if err != nil || got == nil || got.LastError != "invalid webhook request" || got.ResponseStatus != 0 || got.ResponseBody != "" {
		t.Fatalf("unexpected request failure: %+v, %v", got, err)
	}
	if got.Status != StatusPending || got.Attempts != 2 || got.NextAttemptAt.IsZero() {
		t.Errorf("expected scheduled retry: %+v", got)
	}
}

// A retry that takes the key over while the first delivery is still being
// queued leaves that delivery's job unable to run, so the first sender must
// get a retryable answer, not 202.
func TestIngestClaimLostDuringEnqueueIsRetryable(t *testing.T) {
	eachInboundStore(t, func(t *testing.T, s InboundStore) {
		now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
		setInboundTestClock(s, func() time.Time { return now }, 10*time.Second)
		claimer := s.(inboundDedupeClaimer)
		q := &hookQueue{onEnqueue: func(queue.Job) {
			now = now.Add(time.Minute)
			if err := claimer.ClaimEnvelope(context.Background(), InboundEnvelope{
				ID: "retry", Source: "github", DedupeKey: "evt", Payload: []byte(`{}`),
				Status: InboundStatusReceived, ReceivedAt: now, UpdatedAt: now,
			}); err != nil {
				t.Errorf("retry could not take the expired claim: %v", err)
			}
		}}
		assertIngestRetryable(t, newKeyedIngestHandler(t, s, q, "evt"))
	})
}

type failingCommitStore struct{ *MemoryInboundStore }

func (failingCommitStore) CommitDedupeKey(context.Context, string) error {
	return errors.New("database unavailable")
}

// An uncommitted claim can still be fenced by a later retry.
func TestIngestFailedCommitIsRetryable(t *testing.T) {
	s := failingCommitStore{NewMemoryInboundStore()}
	assertIngestRetryable(t, newKeyedIngestHandler(t, s, &stubQueue{}, "evt"))
}

func assertIngestRetryable(t *testing.T, h http.Handler) {
	t.Helper()
	body := `{"n":1}`
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, newIngestRequest(http.MethodPost, body, signedHeaders([]byte(body), "secret")))
	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("status = %d, Retry-After = %q; want 503 with a Retry-After", rec.Code, rec.Header().Get("Retry-After"))
	}
}

// beforeExecConnector opens dsn on drv and calls before ahead of every direct
// Exec, so a test can run another replica's writes between two statements.
type beforeExecConnector struct {
	drv    driver.Driver
	dsn    string
	before func(query string)
}

func (c beforeExecConnector) Driver() driver.Driver { return c.drv }

func (c beforeExecConnector) Connect(context.Context) (driver.Conn, error) {
	conn, err := c.drv.Open(c.dsn)
	if err != nil {
		return nil, err
	}
	return beforeExecConn{Conn: conn, before: c.before}, nil
}

type beforeExecConn struct {
	driver.Conn
	before func(query string)
}

func (c beforeExecConn) ExecContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	c.before(q)
	return c.Conn.(driver.ExecerContext).ExecContext(ctx, q, args)
}

// A duplicate that read a processed holder must commit that row only: if the
// key moves to a new in-flight claim before the commit lands, the new claim
// stays uncommitted, or its duplicates are acked before its enqueue succeeds.
func TestDuplicateCommitNeverSettlesANewerClaim(t *testing.T) {
	ctx := context.Background()
	dsn := "file:" + filepath.ToSlash(filepath.Join(t.TempDir(), "fence.db")) + "?_busy_timeout=5000"
	db, err := sql.Open("sqlite3", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	peer, err := NewSQLInboundStore(db)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	claim := func(id string) error {
		return peer.ClaimEnvelope(ctx, InboundEnvelope{ID: id, Source: "github", DedupeKey: "evt",
			Payload: []byte(`{}`), Status: InboundStatusReceived, ReceivedAt: now, UpdatedAt: now})
	}
	if err := claim("old"); err != nil {
		t.Fatal(err)
	}
	// A replica from before dedupe_claimed_until settles without clearing it.
	if _, err := db.ExecContext(ctx, `UPDATE webhook_inbound SET status = 'processed' WHERE id = 'old'`); err != nil {
		t.Fatal(err)
	}

	moved := false
	raced := sql.OpenDB(beforeExecConnector{drv: db.Driver(), dsn: dsn, before: func(q string) {
		if moved || !strings.Contains(q, "SET dedupe_claimed_until = 0") {
			return
		}
		moved = true
		if _, err := db.ExecContext(ctx, `DELETE FROM webhook_inbound WHERE id = 'old'`); err != nil {
			t.Errorf("reap old holder: %v", err)
		}
		if err := claim("new"); err != nil {
			t.Errorf("claim moved key: %v", err)
		}
	}})
	defer raced.Close()
	store := &SQLInboundStore{db: raced, table: peer.table, dialect: peer.dialect}

	if _, err := store.classifyDedupeConflict(ctx, "github", "evt", now.UnixNano()); !errors.Is(err, ErrDuplicateDedupeKey) {
		t.Fatalf("classifyDedupeConflict = %v, want ErrDuplicateDedupeKey", err)
	}
	if !moved {
		t.Fatal("the key never moved between the read and the commit")
	}
	if seen, err := peer.SeenDedupeKey(ctx, "github", "evt"); err != nil || seen {
		t.Fatalf("SeenDedupeKey = %v, %v; the newer in-flight claim was committed before its enqueue", seen, err)
	}
}

func TestQueuelessIngestNeverAcksAnInFlightClaim(t *testing.T) {
	eachInboundStore(t, func(t *testing.T, s InboundStore) {
		// A queued endpoint on the same store and source holds the key.
		claimForRegister(t, s, "queued")
		assertQueuelessIngest(t, s, http.StatusServiceUnavailable)

		if err := s.(inboundDedupeClaimer).ReleaseDedupeKey(context.Background(), "queued", "enqueue failed", time.Now()); err != nil {
			t.Fatal(err)
		}
		assertQueuelessIngest(t, s, http.StatusAccepted)
		assertQueuelessIngest(t, s, http.StatusOK)
	})
}

func TestQueuelessIngestTakesOverAnExpiredClaim(t *testing.T) {
	eachInboundStore(t, func(t *testing.T, s InboundStore) {
		now := time.Now().UTC()
		setInboundTestClock(s, func() time.Time { return now }, 10*time.Second)
		claimForRegister(t, s, "queued")
		now = now.Add(11 * time.Second)
		assertQueuelessIngest(t, s, http.StatusAccepted)
		assertQueuelessIngest(t, s, http.StatusOK)
	})
}

func assertQueuelessIngest(t *testing.T, s InboundStore, want int) {
	t.Helper()
	h, err := IngestHandler(IngestConfig{
		Source:        "github",
		Verifier:      func(*http.Request, []byte) error { return nil },
		Store:         s,
		DedupeKeyFunc: func(*http.Request, []byte) string { return "evt-queued" },
	})
	if err != nil {
		t.Fatal(err)
	}
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, newIngestRequest(http.MethodPost, `{}`, nil))
	if rr.Code != want {
		t.Fatalf("status = %d, want %d", rr.Code, want)
	}
	if want == http.StatusServiceUnavailable && rr.Header().Get("Retry-After") == "" {
		t.Error("503 without Retry-After")
	}
}

func TestRegisterDedupeKeyLeavesAFencedEnvelopeFenced(t *testing.T) {
	eachInboundStore(t, func(t *testing.T, s InboundStore) {
		claimForRegister(t, s, "held")
		claimForRegister(t, s, "released")
		if err := s.(inboundDedupeClaimer).ReleaseDedupeKey(context.Background(), "released", "enqueue failed", time.Now()); err != nil {
			t.Fatal(err)
		}
		assertRegisterAdmits(t, s, "held", true)
		assertRegisterAdmits(t, s, "released", false)
	})
}

func claimForRegister(t *testing.T, s InboundStore, id string) {
	t.Helper()
	now := time.Now().UTC()
	if err := s.(inboundDedupeClaimer).ClaimEnvelope(context.Background(), InboundEnvelope{
		ID: id, Source: "github", DedupeKey: "evt-" + id,
		Payload: []byte(`{}`), Status: InboundStatusReceived, ReceivedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
}

func assertRegisterAdmits(t *testing.T, s InboundStore, id string, want bool) {
	t.Helper()
	ctx := context.Background()
	if err := s.(dedupeKeyRegistrar).RegisterDedupeKey(ctx, id, "evt-"+id); err != nil {
		t.Fatal(err)
	}
	if seen, err := s.SeenDedupeKey(ctx, "github", "evt-"+id); err != nil || seen != want {
		t.Errorf("%s: SeenDedupeKey = %v, %v; want %v", id, seen, err, want)
	}
	if admitted, err := s.(envelopeProcessingClaimer).MarkEnvelopeProcessing(ctx, id); err != nil || admitted != want {
		t.Errorf("%s: MarkEnvelopeProcessing = %v, %v; want %v", id, admitted, err, want)
	}
}
