package main

import (
	"bytes"
	"strings"
	"testing"
)

//gofastr:test-reads primitives/ *.go *.md
func TestAboutAndNorthStarsCLI(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		code int
		want []string
	}{
		{
			name: "default-lists-north-stars",
			args: nil,
			code: 0,
			want: []string{"architecture:", "security:", "http:", "data:", "frontend:", "operations:", "platform:", "tooling:", "primitives about <work>"},
		},
		{
			name: "about-http-endpoint",
			args: []string{"about", "http", "endpoint"},
			code: 0,
			want: []string{"NORTH STARS (how we work)", "http:", "one-json-error-envelope", "ALREADY BUILT (reuse before building)", "router:", "middleware:"},
		},
		{
			name: "about-error-envelope",
			args: []string{"about", "json", "error", "envelope"},
			code: 0,
			want: []string{"NORTH STARS (how we work)", "http:", "one-json-error-envelope", "handler:"},
		},
		{
			name: "about-panics-and-tracing",
			args: []string{"about", "panic", "tracing", "spans"},
			code: 0,
			want: []string{"NORTH STARS (how we work)", "error-and-panic-text-only-in-operator-logs", "spans-record-types-and-codes-never-error-text"},
		},
		{
			name: "show-north-star",
			args: []string{"show", "architecture"},
			code: 0,
			want: []string{"northstar architecture:", "rules-live-in-primitives-not-prose", "covers guide:"},
		},
		{
			name: "for-prints-north-stars",
			args: []string{"for", "framework/crud/eager.go"},
			code: 0,
			want: []string{"North stars: data, http, security"},
		},
		{
			name: "lint-counts-north-stars",
			args: []string{"lint"},
			code: 0,
			want: []string{"8 north stars,", "clean"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run("../..", tc.args, strings.NewReader(""), &stdout, &stderr)
			out := stdout.String() + stderr.String()
			if code != tc.code {
				t.Fatalf("primitives %v: exit %d, want %d\n%s", tc.args, code, tc.code, out)
			}
			for _, w := range tc.want {
				if !strings.Contains(out, w) {
					t.Errorf("primitives %v: output lacks %q\n%s", tc.args, w, out)
				}
			}
		})
	}
}
