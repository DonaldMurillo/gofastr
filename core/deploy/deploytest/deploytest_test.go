package deploytest

import (
	"slices"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/deploy"
)

type recorder struct {
	testing.TB
	errors int
}

func (r *recorder) Helper()               {}
func (r *recorder) Errorf(string, ...any) { r.errors++ }

type fixed []deploy.Finding

func (f fixed) CheckDeployShape(deploy.Shape) []deploy.Finding { return f }

func TestRunWantsEveryVerdictInOrder(t *testing.T) {
	refuse := deploy.Finding{Refuse: true, Problem: "p", Fix: "f"}
	warn := deploy.Finding{Problem: "p", Fix: "f"}
	shape := deploy.Shape{Replicas: 2}
	cases := []struct {
		name   string
		c      fixed
		want   []string
		errors int
	}{
		{"exact", fixed{refuse, warn}, []string{Refuse, Warn}, 0},
		{"fits", nil, nil, 0},
		{"an extra finding", fixed{refuse, warn}, []string{Refuse}, 1},
		{"a missing finding", fixed{refuse}, []string{Refuse, Warn}, 1},
		{"the wrong order", fixed{warn, refuse}, []string{Refuse, Warn}, 1},
		{"no fix", fixed{{Refuse: true, Problem: "p"}}, []string{Refuse}, 1},
		{"no problem", fixed{{Fix: "f"}}, []string{Warn}, 1},
	}
	for _, tc := range cases {
		r := &recorder{TB: t}
		Run(r, tc.c, []Case{{Shape: shape, Want: tc.want}})
		if r.errors != tc.errors {
			t.Errorf("%s: %d errors, want %d", tc.name, r.errors, tc.errors)
		}
	}
}

func TestGridCoversTheFourShapes(t *testing.T) {
	r, w := []string{Refuse}, []string{Warn}
	got := Grid(r, w, []string{Refuse, Warn})
	want := []Case{
		{Shape: deploy.Shape{Replicas: 1, Disk: deploy.Ephemeral}},
		{Shape: deploy.Shape{Replicas: 2}, Want: r},
		{Shape: deploy.Shape{Replicas: 1, ScaleToZero: true}, Want: w},
		{Shape: deploy.Shape{Replicas: 2, ScaleToZero: true}, Want: []string{Refuse, Warn}},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d cases, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i].Shape != want[i].Shape || !slices.Equal(got[i].Want, want[i].Want) {
			t.Errorf("case %d: got %+v, want %+v", i, got[i], want[i])
		}
	}
}
