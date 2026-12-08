package queue

import (
	"testing"

	"github.com/DonaldMurillo/gofastr/core/deploy"
	"github.com/DonaldMurillo/gofastr/core/deploy/deploytest"
)

func TestSchedulerDeployShape(t *testing.T) {
	c := NewScheduler()
	deploytest.Run(t, c, deploytest.Grid(
		[]string{deploytest.Refuse},
		[]string{deploytest.Warn},
		[]string{deploytest.Refuse, deploytest.Warn},
	))
}

// A Scheduler passes the question on to the queues it dispatches to: a
// MemoryQueue behind it on a host that scales to zero is refused too.
func TestSchedulerAsksItsQueues(t *testing.T) {
	q := NewMemoryQueue(1)
	t.Cleanup(func() { _ = q.Close() })
	deploytest.Run(t, NewScheduler(q), []deploytest.Case{
		{Shape: deploy.Shape{Replicas: 1, ScaleToZero: true}, Want: []string{deploytest.Warn, deploytest.Refuse}},
		{Shape: deploy.Shape{Replicas: 1, Disk: deploy.Persistent}, Want: nil},
	})
}
