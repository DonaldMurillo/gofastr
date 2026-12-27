package webhook

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/queue"
)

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
