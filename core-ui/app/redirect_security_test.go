package app

import (
	"context"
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

func TestRedirectDecodedUnsafeTargetPanics(t *testing.T) {
	badTargets := []string{
		"/%2F%2Fevil.com",
		"/%2Fevil.com",
		"/%2f%2fevil.com",
		"/a%5Cb",
		"/%5Cevil.com",
		"/a%00b",
		"/a%0db",
		"/a%0ab",
		"/a%09b",
		"/%ZZ",
		"/a/../b",
		"/./b",
		"/a/%2E%2E/b",
	}
	for _, bad := range badTargets {
		a := NewApp("t")
		msg := panicMsg(t, func() { a.Redirect("/x", bad) })
		if !strings.Contains(msg, "safe relative same-app path") {
			t.Errorf("Redirect(%q) panic = %q; want safe relative same-app path guard", bad, msg)
		}
		b := NewApp("t")
		msg = panicMsg(t, func() { b.RedirectPattern("/old/{id}", bad+"/{id}") })
		if !strings.Contains(msg, "safe relative same-app path") {
			t.Errorf("RedirectPattern(%q) panic = %q; want safe relative same-app path guard", bad+"/{id}", msg)
		}
	}
	// Valid percent-encoded and parameterized targets still register without panicking.
	okApp := NewApp("t")
	for i, good := range []string{
		"/new",
		"/caf%C3%A9",
		"/docs/a%2Fb",
		"/out/%2F%2Fevil.com",
		"/search?q=a+b&next=https%3A%2F%2Fexample.com#top",
	} {
		okApp.Redirect("/ok-"+string(rune('a'+i)), good)
	}
	okApp.RedirectPattern("/p1/{id}", "/new/{id}")
	okApp.RedirectPattern("/p2/{path...}", "/docs/{path...}")
	okApp.RedirectPattern("/p3/{id}", "/studio/{id}/?view=grid#sec")
}

func TestResolveRedirectRefusesDecodedUnsafeTarget(t *testing.T) {
	a := NewApp("t")
	a.RedirectPattern("/out/{rest...}", "/{rest...}")
	a.Redirect("/via-pattern", "/out/%2F%2Fevil.com")
	for _, tc := range []struct {
		path, want string
		ok         bool
	}{
		{"/out/%2F%2Fevil.com", "", false},
		{"/out/a%5Cb", "", false},
		{"/out/a%09b", "", false},
		{"/via-pattern", "/out/%2F%2Fevil.com", true},
		{"/out/docs/intro", "/docs/intro", true},
	} {
		if got, ok := a.ResolveRedirect(tc.path); got != tc.want || ok != tc.ok {
			t.Errorf("SECURITY: [app] ResolveRedirect(%q) = %q, %v; want %q, %v: a target whose decoded path "+
				"handler.IsSafeRelativePath refuses must fail closed", tc.path, got, ok, tc.want, tc.ok)
		}
	}
}

// Overlay origin from X-Gofastr-From reaches return-to links and post-save
// redirects; accept only safe relative paths (same gate as ResolveRedirect).
func TestOverlayOriginRefusesUnsafePaths(t *testing.T) {
	a := ixCreateApp(t)
	ctx := context.Background()
	res, err := a.RenderOverlayResult(ctx, "/new-product", "/products/9?tab=related", ScreenDrawer)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(res.HTML), "CREATE FROM [/products/9] Q[tab=related]") {
		t.Fatalf("happy path lost overlay origin: %s", res.HTML)
	}
	for _, tc := range []struct {
		name, origin string
	}{
		{"tab-split-protocol-relative", "/\t/evil.example?a=1"},
		{"encoded-double-slash", "/%2F/evil.example?a=1"},
		{"encoded-backslash", "/%5Cevil.example?a=1"},
		{"crlf-control-byte", "/products\r\nX-Injected: 1"},
		{"dot-dot-traversal", "/products/../../admin?a=1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, err := a.RenderOverlayResult(ctx, "/new-product", tc.origin, ScreenDrawer)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(res.HTML), "CREATE FROM [] Q[]") {
				t.Errorf("SECURITY: unsafe overlay origin %q leaked into context: %s", tc.origin, res.HTML)
			}
		})
	}
}
