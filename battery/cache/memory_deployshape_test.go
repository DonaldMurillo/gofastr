package cache

import (
	"testing"

	"github.com/DonaldMurillo/gofastr/core/deploy"
	"github.com/DonaldMurillo/gofastr/core/deploy/deploytest"
)

func TestMemoryCacheDeployShape(t *testing.T) {
	mc := NewMemoryCache()
	t.Cleanup(mc.Close)
	c := NewBattery(mc)
	deploytest.Run(t, c, []deploytest.Case{
		{Shape: deploy.Shape{Replicas: 1, ScaleToZero: true, Disk: deploy.Ephemeral}, Want: nil},
		{Shape: deploy.Shape{Replicas: 2}, Want: []string{deploytest.Warn}},
	})
}
