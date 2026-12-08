package rtc

import (
	"testing"

	"github.com/DonaldMurillo/gofastr/core/deploy"
	"github.com/DonaldMurillo/gofastr/core/fanout"
)

func TestSignalerNeedsAFanoutOnReplicas(t *testing.T) {
	s := New(Config{})
	t.Cleanup(s.Close)
	if got := s.CheckDeployShape(deploy.Shape{Replicas: 1, ScaleToZero: true}); len(got) != 0 {
		t.Fatalf("one replica: %+v", got)
	}
	if got := s.CheckDeployShape(deploy.Shape{Replicas: 2}); len(got) != 1 || !got[0].Refuse {
		t.Fatalf("2 replicas, no fanout: %+v", got)
	}
	f := fanout.NewInProcess()
	stop, err := s.SetFanout(f)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	if got := s.CheckDeployShape(deploy.Shape{Replicas: 2}); len(got) != 0 {
		t.Fatalf("2 replicas with a fanout: %+v", got)
	}
}
