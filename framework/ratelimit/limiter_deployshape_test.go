package ratelimit

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/deploy"
)

func TestLimiterDeployShape(t *testing.T) {
	cases := []struct {
		scope string
		shape deploy.Shape
		says  []string // one entry per finding, each a warning
	}{
		{"login", deploy.Shape{Replicas: 1, Disk: deploy.Ephemeral}, nil},
		{"login", deploy.Shape{Replicas: 2}, []string{"The login rate limiter counts attempts in memory, so each of the 2 replicas"}},
		{"login", deploy.Shape{Replicas: 1, ScaleToZero: true}, []string{"The login rate limiter counts attempts in memory and forgets them"}},
		{"", deploy.Shape{Replicas: 3, ScaleToZero: true}, []string{"A rate limiter counts", "A rate limiter counts"}},
	}
	for _, tc := range cases {
		got := NewLimiter(Config{Scope: tc.scope}).CheckDeployShape(tc.shape)
		if len(got) != len(tc.says) {
			t.Fatalf("%q on %v: got %+v, want %d findings", tc.scope, tc.shape, got, len(tc.says))
		}
		for i, f := range got {
			if f.Refuse || f.Fix == "" || !strings.HasPrefix(f.Problem, tc.says[i]) {
				t.Errorf("%q on %v: finding %d = %+v, want a warning starting %q", tc.scope, tc.shape, i, f, tc.says[i])
			}
		}
	}
}

type sharedStore struct{ Store }

func TestLimiterWithAStoreFitsAnyShape(t *testing.T) {
	shape := deploy.Shape{Replicas: 3, ScaleToZero: true}
	for name, cfg := range map[string]Config{"store": {Store: sharedStore{}}, "dev mode": {DevMode: true}} {
		l := NewLimiter(cfg)
		if !l.Shared() {
			t.Fatalf("%s: Shared() = false", name)
		}
		if got := l.CheckDeployShape(shape); len(got) != 0 {
			t.Fatalf("%s: %+v", name, got)
		}
	}
	if NewLimiter(Config{}).Shared() {
		t.Fatal("a limiter counting in memory reports Shared")
	}
}
