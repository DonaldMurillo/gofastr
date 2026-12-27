package webhook

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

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
