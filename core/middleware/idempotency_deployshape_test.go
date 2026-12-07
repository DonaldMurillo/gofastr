package middleware

import (
	"testing"

	"github.com/DonaldMurillo/gofastr/core/deploy"
	"github.com/DonaldMurillo/gofastr/core/deploy/deploytest"
)

func TestMemoryIdempotencyStoreDeployShape(t *testing.T) {
	c := NewMemoryIdempotencyStore(0).(*memoryIdempotencyStore)
	deploytest.Run(t, c, []deploytest.Case{
		{Shape: deploy.Shape{Replicas: 1, Disk: deploy.Ephemeral}, Want: nil},
		{Shape: deploy.Shape{Replicas: 2}, Want: []string{deploytest.Refuse}},
		{Shape: deploy.Shape{Replicas: 1, ScaleToZero: true}, Want: []string{deploytest.Warn}},
		{Shape: deploy.Shape{Replicas: 2, ScaleToZero: true}, Want: []string{deploytest.Refuse, deploytest.Warn}},
	})
}
