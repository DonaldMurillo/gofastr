package embed

import (
	"testing"

	"github.com/DonaldMurillo/gofastr/core/deploy"
	"github.com/DonaldMurillo/gofastr/core/deploy/deploytest"
)

func TestMemoryBurnStoreDeployShape(t *testing.T) {
	c := NewMemoryBurnStore()
	deploytest.Run(t, c, []deploytest.Case{
		{Shape: deploy.Shape{Replicas: 1, ScaleToZero: true, Disk: deploy.Ephemeral}, Want: nil},
		{Shape: deploy.Shape{Replicas: 2}, Want: []string{deploytest.Refuse}},
	})
}

func TestHostAsksItsBurnStore(t *testing.T) {
	if got := testHost(t).CheckDeployShape(deploy.Shape{Replicas: 2}); len(got) != 1 || !got[0].Refuse {
		t.Fatalf("a host on the memory burn store, 2 replicas: %+v", got)
	}
}
