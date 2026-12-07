package admin

import (
	"context"
	"testing"

	"github.com/DonaldMurillo/gofastr/battery/queue"
	"github.com/DonaldMurillo/gofastr/core/deploy"
)

func TestBatteryAsksItsQueuesOnce(t *testing.T) {
	q := queue.NewMemoryQueue(1)
	t.Cleanup(func() { _ = q.Close() })
	jobs, err := NewBulkJobs(q, func(ctx context.Context, _, _ string) (context.Context, error) { return ctx, nil })
	if err != nil {
		t.Fatal(err)
	}
	stopped := deploy.Shape{Replicas: 1, ScaleToZero: true}
	if got := New(Config{Queue: q, BulkJobs: jobs}).CheckDeployShape(stopped); len(got) != 1 || !got[0].Refuse {
		t.Fatalf("one memory queue behind both pages: %+v", got)
	}
	other := queue.NewMemoryQueue(1)
	t.Cleanup(func() { _ = other.Close() })
	if got := New(Config{Queue: other, BulkJobs: jobs}).CheckDeployShape(stopped); len(got) != 2 {
		t.Fatalf("two memory queues: %+v", got)
	}
	if got := New(Config{}).CheckDeployShape(stopped); len(got) != 0 {
		t.Fatalf("no queue: %+v", got)
	}
}
