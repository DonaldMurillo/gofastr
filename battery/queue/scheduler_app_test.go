package queue_test

import (
	"context"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/queue"
	"github.com/DonaldMurillo/gofastr/framework"
)

// AddQueue(queue.NewScheduler(q)) lets the app become ready, fires the
// schedule, and shuts down.
func TestAppRunsASchedulerGivenToAddQueue(t *testing.T) {
	ran := make(chan struct{}, 16)
	q := queue.NewMemoryQueue(1)
	q.RegisterHandler("tick", func(context.Context, queue.Job) error {
		select {
		case ran <- struct{}{}:
		default:
		}
		return nil
	})
	s := queue.NewScheduler(q)
	if err := s.Every(20*time.Millisecond).Job("tick", nil).Register(); err != nil {
		t.Fatal(err)
	}

	app := framework.NewApp(framework.WithoutDefaultMiddleware())
	q.Start()
	defer q.Close()
	app.AddQueue(s)
	ready := make(chan struct{})
	app.OnReady(func(string) { close(ready) })
	served := make(chan error, 1)
	go func() { served <- app.Start("127.0.0.1:0") }()

	for what, ch := range map[string]<-chan struct{}{"become ready": ready, "run the scheduled job": ran} {
		select {
		case <-ch:
		case err := <-served:
			t.Fatalf("app stopped before it could %s: %v", what, err)
		case <-time.After(10 * time.Second):
			t.Fatalf("app did not %s within 10s", what)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := app.Shutdown(ctx); err != nil {
		t.Fatalf("shutdown: %v", err)
	}
}
