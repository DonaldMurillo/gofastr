// Package deploytest checks a deploy.Checker against a table of shapes.
package deploytest

import (
	"slices"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/deploy"
)

// Refuse and Warn name a finding's verdict in Case.Want.
const (
	Refuse = "refuse"
	Warn   = "warn"
)

// Case is one shape and the verdict of each finding c gives for it, in
// order; an empty Want means the shape fits.
type Case struct {
	Shape deploy.Shape
	Want  []string
}

// Run asks c about each case's shape and fails t unless the findings have
// exactly the verdicts Want lists, each with a problem and a fix.
func Run(t testing.TB, c deploy.Checker, cases []Case) {
	t.Helper()
	for _, tc := range cases {
		got := c.CheckDeployShape(tc.Shape)
		var verdicts []string
		for _, f := range got {
			v := Warn
			if f.Refuse {
				v = Refuse
			}
			verdicts = append(verdicts, v)
			if f.Problem == "" || f.Fix == "" {
				t.Errorf("%v: finding without a problem or fix: %+v", tc.Shape, f)
			}
		}
		if !slices.Equal(verdicts, tc.Want) {
			t.Errorf("%v: got %v (%+v), want %v", tc.Shape, verdicts, got, tc.Want)
		}
	}
}

// Grid returns the four cases a store kept in memory is judged on: 1
// replica on an ephemeral disk, which fits, then 2 replicas, 1 replica that
// scales to zero, and 2 that scale to zero, with the verdicts given for each.
func Grid(replicas, scaleToZero, both []string) []Case {
	return []Case{
		{Shape: deploy.Shape{Replicas: 1, Disk: deploy.Ephemeral}},
		{Shape: deploy.Shape{Replicas: 2}, Want: replicas},
		{Shape: deploy.Shape{Replicas: 1, ScaleToZero: true}, Want: scaleToZero},
		{Shape: deploy.Shape{Replicas: 2, ScaleToZero: true}, Want: both},
	}
}
