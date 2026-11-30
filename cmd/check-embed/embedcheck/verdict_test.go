package embedcheck

import (
	"go/token"
	"strings"
	"testing"
)

// TestVerdict runs one table of findings, notes and the allow flag through
// Verdict: every note prints, a finding always fails, and a blocking note
// fails unless allowUnverified.
func TestVerdict(t *testing.T) {
	advisory := Unresolved{Surface: "s", Reason: "advisory"}
	blocking := Unresolved{Surface: "s", Reason: "blocking", Blocking: true}
	finding := Finding{Surface: "s", Component: "C", Action: "a"}
	for _, tc := range []struct {
		name     string
		findings []Finding
		notes    []Unresolved
		allow    bool
		pass     bool
	}{
		{"clean", nil, nil, false, true},
		{"advisory note", nil, []Unresolved{advisory}, false, true},
		{"blocking note", nil, []Unresolved{advisory, blocking}, false, false},
		{"blocking note allowed", nil, []Unresolved{blocking}, true, true},
		{"finding", []Finding{finding}, nil, false, false},
		{"finding allowed", []Finding{finding}, []Unresolved{blocking}, true, false},
	} {
		var out strings.Builder
		if got := Verdict(&out, tc.findings, tc.notes, token.NewFileSet(), tc.allow); got != tc.pass {
			t.Errorf("%s: pass=%v, want %v\n%s", tc.name, got, tc.pass, out.String())
		}
		if n := strings.Count(out.String(), "check-embed: -: embed surface"); n != len(tc.notes) {
			t.Errorf("%s: printed %d notes, want %d\n%s", tc.name, n, len(tc.notes), out.String())
		}
	}
}
