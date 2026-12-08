package webhook

import (
	"testing"

	"github.com/DonaldMurillo/gofastr/core/deploy"
)

func TestManagerAsksItsStoresAboutTheDeployShape(t *testing.T) {
	cases := []struct {
		shape    deploy.Shape
		refusals int
	}{
		{deploy.Shape{Replicas: 1, Disk: deploy.Ephemeral}, 0},
		{deploy.Shape{Replicas: 2}, 2},
		{deploy.Shape{ScaleToZero: true}, 2},
	}
	m := New(NewMemoryStore(), Options{InboundStore: NewMemoryInboundStore()})
	for _, tc := range cases {
		got := m.CheckDeployShape(tc.shape)
		refusals := 0
		for _, f := range got {
			if f.Refuse && f.Problem != "" && f.Fix != "" {
				refusals++
			}
		}
		if refusals != tc.refusals || len(got) != tc.refusals {
			t.Errorf("%v: %+v, want %d refusals", tc.shape, got, tc.refusals)
		}
	}
	if got := New(nil, Options{}).CheckDeployShape(deploy.Shape{Replicas: 2}); len(got) != 0 {
		t.Errorf("a manager with no stores: %+v", got)
	}
}
