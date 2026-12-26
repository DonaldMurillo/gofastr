package webhook

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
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
	accepted, deduped, other := fireConcurrentIngest(h, workers, `{"race":true}`)
	if accepted != 1 || deduped != workers-1 || other != 0 {
		t.Fatalf("statuses: accepted=%d deduped=%d other=%d; want 1, %d, 0", accepted, deduped, other, workers-1)
	}
	if q.count() != 1 {
		t.Fatalf("enqueued = %d, want 1", q.count())
	}
	all, err := s.ListEnvelopes(context.Background(), "", 0)
	if err != nil || len(all) != 1 {
		t.Fatalf("envelopes = %d, err=%v; want 1", len(all), err)
	}
}

func fireConcurrentIngest(h http.Handler, workers int, body string) (int32, int32, int32) {
	start := make(chan struct{})
	var accepted, deduped, other atomic.Int32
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
			default:
				other.Add(1)
			}
		}()
	}
	close(start)
	wg.Wait()
	return accepted.Load(), deduped.Load(), other.Load()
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
