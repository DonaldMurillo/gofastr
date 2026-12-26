package webhook

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/queue"
	"github.com/DonaldMurillo/gofastr/core/bodylimit"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
)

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
