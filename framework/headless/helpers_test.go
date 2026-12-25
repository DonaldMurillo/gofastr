package headless

import (
	"fmt"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/render"
)

func has(t *testing.T, got render.HTML, want, why string) {
	t.Helper()
	if !strings.Contains(string(got), want) {
		t.Errorf("%s\n  missing: %s\n  in: %s", why, want, got)
	}
}

// hasNoContract fails when got carries any framework runtime attribute
// (excluding data-cui-internal, which is the owned-style boundary).
func hasNoContract(t *testing.T, got render.HTML, why string) {
	t.Helper()
	hasNot(t, render.HTML(strings.ReplaceAll(string(got), ` data-cui-internal=""`, "")), "data-cui", why)
}

func hasNot(t *testing.T, got render.HTML, unwanted, why string) {
	t.Helper()
	if strings.Contains(string(got), unwanted) {
		t.Errorf("%s\n  present: %s\n  in: %s", why, unwanted, got)
	}
}

func count(got render.HTML, sub string) int { return strings.Count(string(got), sub) }

func hasAll[S ~string](t *testing.T, h S, subs ...string) {
	t.Helper()
	s := string(h)
	for _, sub := range subs {
		if !strings.Contains(s, sub) {
			t.Errorf("missing %q in:\n%s", sub, s)
		}
	}
}

func hasNone[S ~string](t *testing.T, h S, subs ...string) {
	t.Helper()
	s := string(h)
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			t.Errorf("unexpected %q in:\n%s", sub, s)
		}
	}
}

// mustRefuse asserts that fn panics.
func mustRefuse(t *testing.T, why string, fn func()) {
	t.Helper()
	defer func() {
		if recover() == nil {
			t.Errorf("%s rendered anyway", why)
		}
	}()
	fn()
}

// mustPanic asserts that fn panics and, when sub is non-empty, that the panic
// message contains sub.
func mustPanic(t *testing.T, sub string, fn func()) {
	t.Helper()
	defer func() {
		r := recover()
		if r == nil {
			t.Fatalf("expected panic containing %q, got none", sub)
		}
		if sub != "" && !strings.Contains(fmt.Sprint(r), sub) {
			t.Errorf("panic %q does not contain %q", r, sub)
		}
	}()
	fn()
}

// refuse asserts that fn panics with a "headless: " string naming prop.
func refuse(t *testing.T, prop string, fn func()) {
	t.Helper()
	defer func() {
		r := recover()
		if r == nil {
			t.Fatalf("rendering without %s did not panic", prop)
		}
		msg, ok := r.(string)
		if !ok {
			t.Fatalf("panic is a %T, not string: %v", r, r)
		}
		if !strings.Contains(msg, prop) {
			t.Errorf("panic does not name %s: %s", prop, msg)
		}
		if !strings.HasPrefix(msg, "headless: ") {
			t.Errorf("panic not in package voice: %s", msg)
		}
	}()
	fn()
}
