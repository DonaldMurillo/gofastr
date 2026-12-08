package queue

import (
	"testing"

	"github.com/DonaldMurillo/gofastr/core/deploy/deploytest"
)

func TestMemoryQueueDeployShape(t *testing.T) {
	c := NewMemoryQueue(1)
	deploytest.Run(t, c, deploytest.Grid(
		[]string{deploytest.Warn},
		[]string{deploytest.Refuse},
		[]string{deploytest.Refuse, deploytest.Warn},
	))
}
