package webhook

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/queue"
)

// A shutdown that lands as the business handler finishes must not drop
// the envelope's outcome: the write ran on the job's context, failed once
// it was cancelled, and left the envelope "processing" for work that had
// already happened (2026-10-27 bug bash, settlectx).
func TestInboundOutcomeSurvivesCancel(t *testing.T) {
	for name, tc := range map[string]struct {
		outcome error
		want    string
	}{
		"processed": {nil, InboundStatusProcessed},
		"failed":    {errors.New("boom"), InboundStatusFailed},
	} {
		t.Run(name, func(t *testing.T) {
			_, s := openInboundSQLStore(t)
			now := time.Now().UTC()
			if err := s.AddEnvelope(context.Background(), InboundEnvelope{ID: "e1", Source: "github", Payload: []byte(`{}`),
				Status: InboundStatusReceived, ReceivedAt: now, UpdatedAt: now}); err != nil {
				t.Fatal(err)
			}
			payload, _ := json.Marshal(inboundJobPayload{EnvelopeID: "e1", Source: "github"})
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			h := ProcessInbound(s, func(context.Context, InboundEnvelope) error {
				cancel() // shutdown arrives as the work finishes
				return tc.outcome
			}, WithProcessInboundLogger(func(string, ...any) {}))
			_ = h(ctx, queue.Job{ID: "j1", Payload: payload})

			got, err := s.GetEnvelope(context.Background(), "e1")
			if err != nil || got == nil {
				t.Fatalf("read back: %v, %v", got, err)
			}
			if got.Status != tc.want {
				t.Fatalf("status = %q after cancel, want %q: the outcome write was dropped", got.Status, tc.want)
			}
		})
	}
}

// hangUpQueue ends the sender's request as Enqueue returns, the way the
// server cancels a request whose client closed the connection.
type hangUpQueue struct {
	stubQueue
	hangUp context.CancelFunc
}

func (q *hangUpQueue) Enqueue(ctx context.Context, job queue.Job) error {
	defer q.hangUp()
	return q.stubQueue.Enqueue(ctx, job)
}

// ingestThenHangUp posts one signed delivery with dedupe key "evt-1" whose
// sender closes the connection as q's Enqueue returns.
func ingestThenHangUp(t *testing.T, s InboundStore, q *hangUpQueue) {
	t.Helper()
	h, err := IngestHandler(IngestConfig{
		Source: "github", Verifier: TimestampedVerifier("secret", 5*time.Minute),
		Store: s, Queue: q, JobType: "webhook.inbound",
		DedupeKeyFunc: func(*http.Request, []byte) string { return "evt-1" },
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	q.hangUp = cancel
	body := `{"n":1}`
	h.ServeHTTP(httptest.NewRecorder(),
		newIngestRequest(http.MethodPost, body, signedHeaders([]byte(body), "secret")).WithContext(ctx))
}

// A sender that times out and closes the connection as its event is queued
// resends it. The event's dedupe key is registered all the same, so the
// resend does not run the event twice.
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

// An envelope the queue refused reads failed, not received, when the sender
// has gone by the time the refusal is written.
func TestIngestMarksRefusedEnqueueWhenSenderHangsUp(t *testing.T) {
	eachInboundStore(t, func(t *testing.T, s InboundStore) {
		ingestThenHangUp(t, s, &hangUpQueue{stubQueue: stubQueue{err: errors.New("queue down")}})
		all, err := s.ListEnvelopes(context.Background(), "", 0)
		if err != nil || len(all) != 1 {
			t.Fatalf("envelopes = %+v, %v; want one", all, err)
		}
		if all[0].Status != InboundStatusFailed {
			t.Fatalf("status = %q after the sender hung up, want %q", all[0].Status, InboundStatusFailed)
		}
	})
}
