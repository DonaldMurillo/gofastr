package webhook

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"
)

// retryWaits publishes one event to an endpoint that always answers 500 and
// runs the delivery until it is dead, answering the wait before each retry
// and the number of requests the endpoint got.
func retryWaits(t *testing.T, opts Options) (waits []time.Duration, posts int) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		posts++
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	opts.AllowPrivateNetworks = true
	store := NewMemoryStore()
	mgr := New(store, opts)
	clock := time.Now().UTC()
	mgr.nowFn = func() time.Time { return clock }
	ctx := context.Background()
	if _, err := mgr.Subscribe(ctx, Subscriber{ID: "s", URL: srv.URL, Secret: "s", Events: []string{"*"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Publish(ctx, "evt", []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	clock = clock.Add(time.Second)
	for {
		due, err := store.ClaimDueDeliveries(ctx, clock, 10, 30*time.Second)
		if err != nil || len(due) != 1 {
			t.Fatalf("after %d requests: %d due, %v", posts, len(due), err)
		}
		mgr.attempt(ctx, due[0])
		rows, err := store.ListDeliveries(ctx, "s", 10)
		if err != nil || len(rows) != 1 {
			t.Fatalf("deliveries = %v, %v", rows, err)
		}
		if rows[0].Status == StatusDead {
			return waits, posts
		}
		waits = append(waits, rows[0].NextAttemptAt.Sub(clock))
		clock = rows[0].NextAttemptAt
	}
}

// The numbers are webhooks.md's, written out: with the defaults a delivery
// is tried six times, waiting through the first five steps of the schedule.
// The sixth step, 3h, needs a larger MaxAttempts.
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
