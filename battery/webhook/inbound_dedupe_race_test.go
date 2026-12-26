package webhook

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/queue"
)

// hookQueue hands each enqueued job to onEnqueue before Enqueue returns,
// so a test can run the worker inside the ingest handler's window between
// the enqueue and the dedupe-key registration.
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

// ingestOnce posts one signed delivery carrying dedupe key "evt-1".
func ingestOnce(t *testing.T, s InboundStore, q queue.Queue) {
	t.Helper()
	h, err := IngestHandler(IngestConfig{
		Source: "github", Verifier: TimestampedVerifier("secret", 5*time.Minute),
		Store: s, Queue: q, JobType: "webhook.inbound",
		DedupeKeyFunc: func(*http.Request, []byte) string { return "evt-1" },
	})
	if err != nil {
		t.Fatal(err)
	}
	body := `{"n":1}`
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, newIngestRequest(http.MethodPost, body, signedHeaders([]byte(body), "secret")))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("ingest = %d %s", rec.Code, rec.Body)
	}
}

func assertKeyAndProcessed(t *testing.T, s InboundStore) {
	t.Helper()
	ctx := context.Background()
	if seen, err := s.SeenDedupeKey(ctx, "github", "evt-1"); err != nil || !seen {
		t.Fatalf("SeenDedupeKey = %v, %v; want true: the sender's redelivery would run the event twice", seen, err)
	}
	all, err := s.ListEnvelopes(ctx, "", 0)
	if err != nil || len(all) != 1 || all[0].Status != InboundStatusProcessed {
		t.Fatalf("envelopes = %+v, %v; want one processed", all, err)
	}
}

// A worker loads the envelope before the handler registers the key, then
// settles. The settle carries the worker's keyless snapshot and must not
// erase the key registered under it.
func TestDedupeKeySurvivesWorkerSettle(t *testing.T) {
	eachInboundStore(t, func(t *testing.T, s InboundStore) {
		entered, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
		worker := ProcessInbound(s, func(context.Context, InboundEnvelope) error {
			close(entered)
			<-release
			return nil
		})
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

// The worker finishes before the handler registers the key. Registration
// must still land on the processed row.
func TestDedupeKeyRegistersAfterProcessed(t *testing.T) {
	eachInboundStore(t, func(t *testing.T, s InboundStore) {
		worker := ProcessInbound(s, func(context.Context, InboundEnvelope) error { return nil })
		q := &hookQueue{onEnqueue: func(job queue.Job) {
			if err := worker(context.Background(), job); err != nil {
				t.Errorf("worker: %v", err)
			}
		}}
		ingestOnce(t, s, q)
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
	h, err := IngestHandler(IngestConfig{
		Source: "github", Verifier: TimestampedVerifier("secret", 5*time.Minute),
		Store: s, Queue: q, JobType: "webhook.inbound",
		DedupeKeyFunc: func(*http.Request, []byte) string { return "race-evt-1" },
	})
	if err != nil {
		t.Fatal(err)
	}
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
	// Once committed, a subsequent retry gets 200 OK without enqueueing again.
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
		h, err := IngestHandler(IngestConfig{
			Source: "github", Verifier: TimestampedVerifier("secret", 5*time.Minute),
			Store: s, Queue: q, JobType: "webhook.inbound",
			DedupeKeyFunc: func(*http.Request, []byte) string { return "retry-evt-1" },
		})
		if err != nil {
			t.Fatal(err)
		}
		body := `{"retry":true}`
		rec1 := httptest.NewRecorder()
		h.ServeHTTP(rec1, newIngestRequest(http.MethodPost, body, signedHeaders([]byte(body), "secret")))
		if rec1.Code != http.StatusInternalServerError {
			t.Fatalf("first status = %d, want 500", rec1.Code)
		}
		q.err = nil
		rec2 := httptest.NewRecorder()
		h.ServeHTTP(rec2, newIngestRequest(http.MethodPost, body, signedHeaders([]byte(body), "secret")))
		if rec2.Code != http.StatusAccepted {
			t.Fatalf("retry status = %d, want 202", rec2.Code)
		}
		if q.count() != 1 {
			t.Fatalf("enqueued = %d, want 1", q.count())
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
		t.Fatalf("in-flight duplicate status = %d, want 503 (must not ack 200 before enqueue commits)", dupRec.Code)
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

	// Late CommitDedupeKey cannot un-fence the expired envelope, and a late worker
	// must be refused by MarkEnvelopeProcessing so the event cannot run twice.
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
	db := scopeTestDB(t)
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
		assertReleaseDedupeKeyFencing(t, s)
	})
}

func assertReleaseDedupeKeyFencing(t *testing.T, s InboundStore) {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC()
	claimer := s.(inboundDedupeClaimer)
	proc := s.(envelopeProcessingClaimer)

	// 1. Releasing after an enqueue timeout fences out a late worker.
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
	if env, err := s.GetEnvelope(ctx, "timed-out-1"); err != nil || env == nil || env.Status != InboundStatusFailed || env.DedupeKey != "" {
		t.Fatalf("released envelope = %+v, %v; want failed with empty dedupe_key", env, err)
	}

	// 2. If a worker already started processing before ReleaseDedupeKey ran,
	// ReleaseDedupeKey must preserve the committed key and processing status.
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
	if env, err := s.GetEnvelope(ctx, "already-running-1"); err != nil || env == nil || env.Status != InboundStatusProcessing {
		t.Fatalf("active worker envelope = %+v, %v; want status processing", env, err)
	}
}
