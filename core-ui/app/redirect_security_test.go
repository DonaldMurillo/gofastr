package app

import (
	"strings"
	"testing"
)

// A browser deletes tab, CR and LF from a Location before it parses it,
// so a substituted redirect target of "/\t/evil.example" is the
// protocol-relative "//evil.example". ResolveRedirect fails closed on a
// control byte in the substituted value, the way it already does for a
// "//host" or backslash-bearing one.
func TestResolveRedirectRefusesControlBytes(t *testing.T) {
	a := NewApp("t")
	a.RedirectPattern("/old/{rest...}", "/{rest...}")
	for _, p := range []string{
		"/old/\t/evil.example",
		"/old/\n/evil.example",
		"/old/\r/evil.example",
		"/old/a\x01b",
		"/old/a\x7fb",
	} {
		if target, ok := a.ResolveRedirect(p); ok {
			t.Errorf("SECURITY: [app] ResolveRedirect(%q) = %q; a control byte in the substituted target must fail closed", p, target)
		}
	}
	if got, ok := a.ResolveRedirect("/old/docs/intro"); !ok || got != "/docs/intro" {
		t.Errorf("ResolveRedirect(/old/docs/intro) = %q, %v; want /docs/intro, true", got, ok)
	}
}

func TestRedirectTargetControlBytePanics(t *testing.T) {
	a := NewApp("t")
	for _, bad := range []string{"/\t/evil.com", "/a\nb", "/a\x00b"} {
		msg := panicMsg(t, func() { a.Redirect("/old", bad) })
		if !strings.Contains(msg, "control byte") {
			t.Errorf("control-byte guard for %q did not fire: %s", bad, msg)
		}
	}
}

func TestResolveRedirectRefusesDecodedUnsafeTarget(t *testing.T) {
	a := NewApp("t")
	a.RedirectPattern("/out/{rest...}", "/{rest...}")
	a.Redirect("/via-pattern", "/out/%2F%2Fevil.com")
	a.Redirect("/exact", "/%2F%2Fevil.com")
	a.Redirect("/exact-backslash", "/a%5Cb")
	a.Redirect("/to-exact", "/exact")
	for _, tc := range []struct {
		path, want string
		ok         bool
	}{
		{"/out/%2F%2Fevil.com", "", false},
		{"/via-pattern", "/out/%2F%2Fevil.com", true},
		{"/exact", "", false},
		{"/exact-backslash", "", false},
		{"/to-exact", "/exact", true},
		{"/out/docs/intro", "/docs/intro", true},
	} {
		if got, ok := a.ResolveRedirect(tc.path); got != tc.want || ok != tc.ok {
			t.Errorf("SECURITY: [app] ResolveRedirect(%q) = %q, %v; want %q, %v: a target whose decoded path "+
				"handler.IsSafeRelativePath refuses must fail closed", tc.path, got, ok, tc.want, tc.ok)
		}
	}
}
