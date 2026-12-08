package middleware

import (
	"testing"

	"github.com/DonaldMurillo/gofastr/core/deploy/deploytest"
)

func TestMemoryIdempotencyStoreDeployShape(t *testing.T) {
	c := NewMemoryIdempotencyStore(0).(*memoryIdempotencyStore)
	deploytest.Run(t, c, deploytest.Grid(
		[]string{deploytest.Refuse},
		[]string{deploytest.Warn},
		[]string{deploytest.Refuse, deploytest.Warn},
	))
}
