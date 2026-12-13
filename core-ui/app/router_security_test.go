package app

import (
	"context"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/store"
	"github.com/DonaldMurillo/gofastr/core/render"
)

// TestResolveRejectsEmptyParamSegs pins that a dynamic route never binds
// an EMPTY path segment as a param value. matchDynamic splits the trimmed
// path and binds whatever text sits in a param position, so the bare root
// "/" resolves against a "/:slug" registration with slug="" (Trim leaves
// one empty segment) and an interior double slash ("/files//edit") binds
// an empty mid-param; the screen then runs Load with an empty key its
// author never declared reachable. The catch-all branch already requires
// at least one remainder segment ("/docs" must not match "/docs/{p...}");
// the fixed-length branch must hold the same line. Property: a param
// segment binds a non-empty path segment or the route does not match.
// Surfaces: bare root vs single-param route, interior empty segment vs
// multi-segment route, all-empty path.
func TestResolveRejectsEmptyParamSegs(t *testing.T) {
	r := NewRouter()
	r.Screen(NewScreen("/:slug", &stubComponent{html: render.Raw("S")}), nil)
	r.Screen(NewScreen("/files/:name/edit", &stubComponent{html: render.Raw("F")}), nil)

	cases := []struct {
		name, path string
	}{
		{"root binds single-param route", "/"},
		{"interior empty segment", "/files//edit"},
		{"all empty segments", "//"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, params, ok := r.Resolve(tc.path)
			if !ok {
				return // route refused the path: property holds
			}
			for _, v := range params {
				if v == "" {
					t.Errorf("SECURITY: [route-empty-param] Resolve(%q) matched with an empty param value (%v) — the route serves a path shape its author never declared reachable", tc.path, params)
					return
				}
			}
		})
	}
}

func hasUnsafeRouteChars(s string) bool {
	if strings.ContainsAny(s, "\\\r\n\x00") {
		return true
	}
	for seg := range strings.SplitSeq(s, "/") {
		if seg == "." || seg == ".." {
			return true
		}
	}
	return false
}

// Route params, Match.Path(), route.path signal seed, and PatternPath must
// never retain CR, LF, NUL, backslash, "." or ".." segments.
func TestRouteParamsAndPathsDropUnsafe(t *testing.T) {
	r := NewRouter()
	r.Screen(NewScreen("/docs/:slug", &catchScreen{}), nil)
	r.Screen(NewScreen("/files/:rest*", &catchScreen{}), nil)
	assertRouteMatchSanitized(t, r)
	assertRouteSeedSanitized(t)
	assertPatternPathSanitized(t)
}

func assertRouteMatchSanitized(t *testing.T, r *Router) {
	t.Helper()
	if m, ok := r.MatchFor(RoutePath("/docs/v1.2")); !ok || m.Param("slug") != "v1.2" || m.Path() != "/docs/v1.2" {
		t.Fatalf("happy param match = %+v ok=%v", m, ok)
	}
	for _, tc := range []struct {
		name, rawPath, param string
	}{
		{"backslash-host", "/docs/%5Cevil.example", "slug"},
		{"backslash-dotdot", "/docs/..%5Cadmin", "slug"},
		{"single-dot", "/docs/.", "slug"},
		{"catchall-dot", "/files/a%2F.%2Fb", "rest"},
		{"crlf-path", "/docs/x%0d%0aSet-Cookie:a=1", "slug"},
		{"nul-path", "/docs/x%00y", "slug"},
	} {
		t.Run("match/"+tc.name, func(t *testing.T) {
			m, ok := r.MatchFor(RoutePath(tc.rawPath))
			if !ok {
				return
			}
			if v := m.Param(tc.param); hasUnsafeRouteChars(v) {
				t.Errorf("SECURITY: MatchFor(%q).Param(%q) = %q retains unsafe byte/segment", tc.rawPath, tc.param, v)
			}
			if p := m.Path(); hasUnsafeRouteChars(p) {
				t.Errorf("SECURITY: MatchFor(%q).Path() = %q retains unsafe byte/segment", tc.rawPath, p)
			}
		})
	}
}

func assertRouteSeedSanitized(t *testing.T) {
	t.Helper()
	for _, raw := range []string{"/docs/x%0d%0aEvil:1", "/docs/%5Cevil.example", "/docs/.."} {
		ctx := store.WithValues(context.Background())
		seedRouteValues(ctx, RoutePath(raw), "/docs/:slug", "Doc", map[string]string{"slug": "x"}, nil)
		seed := store.SeedFor(ctx, `<span data-cui-signal="route.path"></span>`)
		if got, _ := seed["route.path"].(string); hasUnsafeRouteChars(got) {
			t.Errorf("SECURITY: route.path seed for %q = %q retains unsafe byte/segment", raw, got)
		}
	}
}

func assertPatternPathSanitized(t *testing.T) {
	t.Helper()
	if got := PatternPath("/items/:id", map[string]string{"id": "v1.2"}); got != "/items/v1.2" {
		t.Fatalf("happy PatternPath = %q, want /items/v1.2", got)
	}
	for _, tc := range []struct {
		name, pattern string
		params        map[string]string
	}{
		{"dotdot", "/docs/:slug/edit", map[string]string{"slug": ".."}},
		{"single-dot", "/docs/:slug", map[string]string{"slug": "."}},
		{"backslash-dotdot", "/docs/:slug", map[string]string{"slug": "..\\admin"}},
		{"crlf-nul", "/docs/:slug", map[string]string{"slug": "a\r\nX-Evil: 1\x00"}},
		{"catchall-escape", "/files/:rest*", map[string]string{"rest": "a/../../secret"}},
		{"leading-empty-no-proto-rel", "/:a/:b", map[string]string{"a": "..", "b": "evil.example"}},
	} {
		t.Run("pattern/"+tc.name, func(t *testing.T) {
			got := PatternPath(tc.pattern, tc.params)
			if hasUnsafeRouteChars(got) || strings.HasPrefix(got, "//") {
				t.Errorf("SECURITY: PatternPath(%q, %v) = %q is unsafe", tc.pattern, tc.params, got)
			}
		})
	}
}
