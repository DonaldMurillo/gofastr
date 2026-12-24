package static

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	coreapp "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/app/decide"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
)

// TestSSGParamNoTraversal asserts that StaticPaths param values containing
// path separators or ".." can never produce a build-output file outside
// OutDir. The expansion must reject the value rather than substitute it raw.
func TestSSGParamNoTraversal(t *testing.T) {
	ctx := context.Background()
	pattern := "/products/:slug"

	cases := []struct {
		name string
		slug string
	}{
		{"happy", "alpha"},                     // legitimate slug must still expand
		{"dotdot", "../../../etc/cron.d/evil"}, // classic traversal
		{"embedded_slash", "a/b/c"},            // single separator escapes the leaf dir
		{"absolute", "/etc/passwd"},            // absolute-looking value
		{"trailing_dotdot", "x/.."},            // collapses back up a level
	}

	out := t.TempDir()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			urls, err := expandRouteWith(ctx, pattern, map[string]string{"slug": tc.slug})
			if tc.name == "happy" {
				if err != nil {
					t.Fatalf("legitimate slug rejected: %v", err)
				}
				if len(urls) != 1 || urls[0] != "/products/alpha" {
					t.Fatalf("happy path: got %v", urls)
				}
				return
			}
			// Attack shapes: either the expansion errors out, or whatever URL
			// it produces must map to a file CONTAINED within OutDir.
			if err != nil {
				return // rejected, the desired fail-closed outcome
			}
			for _, u := range urls {
				dst := filepath.Join(out, pathToFile(u))
				rel, rerr := filepath.Rel(out, dst)
				if rerr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
					t.Fatalf("slug %q escapes OutDir: dst=%q rel=%q", tc.slug, dst, rel)
				}
			}
		})
	}
}

// expandRouteWith drives expandRoute with a fixed StaticPaths map by invoking
// the param-substitution path directly through a test provider.
func expandRouteWith(ctx context.Context, pattern string, params map[string]string) ([]string, error) {
	return expandParams(ctx, pattern, []map[string]string{params})
}

// TestStaticExportShipsCSP pins that a static export carries the same
// Content-Security-Policy a served page gets.
//
// The whole browser-gadget set the audit found, the data-behavior
// script sink, the runtime's fetch URLs, signal-driven attributes, is
// mitigated in production by `default-src 'self'`, which
// core/middleware.SecurityHeaders sets as a RESPONSE HEADER. A static
// export is a directory of files: on S3, Netlify or GitHub Pages nobody
// sets that header, so every one of those gadgets loses its sole
// mitigation on exactly the deployment target that has no server to
// re-add it.
//
// Two carriers, because the hosts differ: an in-document
// <meta http-equiv> works everywhere, and a `_headers` file is what
// Netlify/Cloudflare Pages read to set the real header.
func TestStaticExportShipsCSP(t *testing.T) {
	if staticExportCSP == "" {
		t.Fatal("staticExportCSP is empty — a static export would ship no policy at all")
	}
	for _, want := range []string{"default-src 'self'", "object-src 'none'", "frame-ancestors 'none'"} {
		if !strings.Contains(staticExportCSP, want) {
			t.Errorf("SECURITY: [xss] the static-export CSP omits %q: %q", want, staticExportCSP)
		}
	}

	page := applyStaticCSP("<!doctype html>\n<html>\n<head>\n<title>x</title>\n</head>\n<body>hi</body>\n</html>", staticExportCSP)
	if !strings.Contains(page, `http-equiv="Content-Security-Policy"`) {
		t.Fatalf("SECURITY: [xss] exported pages carry no in-document CSP:\n%s", page)
	}
	// The meta has to precede anything that can trigger a fetch.
	metaIdx := strings.Index(page, "Content-Security-Policy")
	for _, tag := range []string{"<script", "<link", "<img", "<body"} {
		if i := strings.Index(page, tag); i >= 0 && i < metaIdx {
			t.Errorf("SECURITY: [xss] %s precedes the CSP meta — the policy installs too late", tag)
		}
	}

	// Netlify / Cloudflare Pages read _headers; writing it turns the
	// meta into a real header on those hosts. Go through Build: the
	// helper alone passing proves nothing if Build stops calling it.
	a := coreapp.NewApp("CSPExport")
	a.Register("/", &homeScreen{}, nil)
	dir := t.TempDir()
	if _, err := (&Builder{Host: uihost.New(a), OutDir: dir}).Build(context.Background()); err != nil {
		t.Fatalf("Build: %v", err)
	}
	buf, err := os.ReadFile(filepath.Join(dir, "_headers"))
	if err != nil {
		t.Fatalf("read _headers: %v", err)
	}
	if !strings.Contains(string(buf), "Content-Security-Policy") || !strings.Contains(string(buf), "/*") {
		t.Errorf("_headers does not apply a CSP to every path:\n%s", buf)
	}
	for _, want := range []string{"X-Content-Type-Options: nosniff", "Referrer-Policy: strict-origin-when-cross-origin"} {
		if !strings.Contains(string(buf), want) {
			t.Errorf("_headers omits %q:\n%s", want, buf)
		}
	}
}

// buildCSP builds a one-page export carrying policy and returns its
// index.html and _headers.
func buildCSP(t *testing.T, policy string) (page, headers string, err error) {
	t.Helper()
	a := coreapp.NewApp("CSPConfigured")
	a.Register("/", &homeScreen{}, nil)
	dir := t.TempDir()
	if _, err := (&Builder{Host: uihost.New(a), OutDir: dir, ContentSecurityPolicy: policy}).Build(context.Background()); err != nil {
		return "", "", err
	}
	return readOut(t, dir, "index.html"), readOut(t, dir, "_headers"), nil
}

// TestExportUsesConfiguredCSP: an app that relaxes a directive on the
// live server (a font host) gets the same policy on the static host,
// in the meta and in _headers. The meta leaves out the directives a
// <meta> policy ignores (CSP3 §3.1), which only log a console warning
// there; _headers keeps them.
func TestExportUsesConfiguredCSP(t *testing.T) {
	policy := "default-src 'self'; font-src 'self' https://fonts.gstatic.com; frame-ancestors 'none'; report-uri /csp"
	page, headers, err := buildCSP(t, policy)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if !strings.Contains(page, `content="default-src 'self'; font-src 'self' https://fonts.gstatic.com"`) {
		t.Errorf("the page meta does not carry the configured policy:\n%s", page)
	}
	if strings.Contains(page, staticExportCSP) {
		t.Errorf("the page still carries the built-in policy")
	}
	for _, ignored := range []string{"frame-ancestors", "report-uri"} {
		if strings.Contains(page, ignored) {
			t.Errorf("the meta carries %s, which a <meta> policy ignores", ignored)
		}
	}
	if !strings.Contains(headers, "Content-Security-Policy: "+policy+"\n") {
		t.Errorf("_headers does not carry the configured policy:\n%s", headers)
	}
}

// TestExportCSPOneMetaPerPolicy: a header value can list several
// policies, each enforced; one <meta> parses a single policy, so a list
// written into one would fold the second policy's sources into the
// first's last directive and widen it.
func TestExportCSPOneMetaPerPolicy(t *testing.T) {
	page, _, err := buildCSP(t, "default-src 'self', script-src 'self' https://cdn.example")
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	for _, want := range []string{`content="default-src 'self'"`, `content="script-src 'self' https://cdn.example"`} {
		if !strings.Contains(page, want) {
			t.Errorf("page lacks the meta %s:\n%s", want, page)
		}
	}
}

// TestExportCSPRefusesUnsafeShapes: a nonce in a file every visitor
// gets is a published key, not a nonce; a line break would write a
// header of the policy's choosing into _headers; a quote or angle
// bracket is no CSP token and would end the meta's attribute.
func TestExportCSPRefusesUnsafeShapes(t *testing.T) {
	for _, policy := range []string{
		"default-src 'self'; script-src 'self' 'nonce-abc123'",
		"default-src 'self'; script-src 'NONCE-abc123'",
		"default-src 'self'\n/*\n  Access-Control-Allow-Origin: *",
		"default-src 'self'\r\nX-Evil: 1",
		`default-src 'self'; img-src "><script src=/x.js></script>`,
	} {
		if _, _, err := buildCSP(t, policy); err == nil {
			t.Errorf("Build accepted the policy %q", policy)
		}
	}
}

// A symlink planted inside OutDir cannot redirect a write: the export
// writes through an os.Root on OutDir, so OutDir/about -> elsewhere
// fails the build instead of landing index.html outside it
// (2026-10-27 I4).
func TestExportRefusesSymlinkInOutDir(t *testing.T) {
	a := coreapp.NewApp("SSGTest")
	a.Register("/", &homeScreen{}, nil)
	a.Register("/about", &homeScreen{}, nil)
	out, elsewhere := t.TempDir(), t.TempDir()
	if err := os.Symlink(elsewhere, filepath.Join(out, "about")); err != nil {
		t.Skipf("symlink: %v", err)
	}
	_, err := (&Builder{Host: uihost.New(a), OutDir: out}).Build(context.Background())
	ents, rerr := os.ReadDir(elsewhere)
	if rerr != nil {
		t.Fatal(rerr)
	}
	if len(ents) != 0 {
		t.Fatalf("the export wrote %d entries through the symlink (build err: %v)", len(ents), err)
	}
	if err == nil {
		t.Fatal("Build succeeded with a symlink inside OutDir")
	}
}

// Property: policy-blocked and policy-redirected screens write no llm.md into
// the public export, do not appear in Result.Assets, service-worker.js, the
// prune manifest, or llm-pages.md links, and have any prior llm.md pruned on
// rebuild; RenderAlt screens still export their withheld doc.
func TestExportSkipsGatedLLMMD(t *testing.T) {
	gate := false
	a := coreapp.NewApp("GatedLLMMD")
	a.Register("/", &homeScreen{}, nil)
	a.RegisterScreen(coreapp.NewScreen("/alt", &homeScreen{}).WithPolicy(coreapp.PolicyFunc(func(context.Context) coreapp.Decision {
		return coreapp.Decision{Kind: coreapp.DecisionRenderAlt, AltFactory: func() component.Component { return &altLoginComp{} }}
	})), nil)
	a.RegisterScreen(coreapp.NewScreen("/private-block", &homeScreen{}).WithPolicy(coreapp.PolicyFunc(func(context.Context) coreapp.Decision {
		return decide.Block(403)
	})), nil)
	a.RegisterScreen(coreapp.NewScreen("/private-redir", &homeScreen{}).WithPolicy(coreapp.PolicyFunc(func(context.Context) coreapp.Decision {
		return coreapp.Decision{Kind: coreapp.DecisionRedirect, URL: "/login"}
	})), nil)
	a.RegisterScreen(coreapp.NewScreen("/admin/{id:int}", &gatedStaticComp{}).WithPolicy(coreapp.PolicyFunc(func(context.Context) coreapp.Decision {
		return decide.Block(403)
	})), nil)
	a.RegisterScreen(coreapp.NewScreen("/was-public", &homeScreen{}).WithPolicy(coreapp.PolicyFunc(func(context.Context) coreapp.Decision {
		if gate {
			return decide.Block(403)
		}
		return coreapp.Decision{Kind: coreapp.DecisionAllow}
	})), nil)

	parent := t.TempDir()
	out := filepath.Join(parent, "site")
	b := &Builder{Host: uihost.New(a, uihost.WithPWA(uihost.PWAConfig{})), OutDir: out}
	if _, err := b.Build(context.Background()); err != nil {
		t.Fatalf("first Build: %v", err)
	}
	if _, err := os.Stat(filepath.Join(out, "was-public", "llm.md")); err != nil {
		t.Fatalf("setup: first build did not write was-public/llm.md: %v", err)
	}

	gate = true
	res, err := b.Build(context.Background())
	if err != nil {
		t.Fatalf("second Build: %v", err)
	}
	for _, want := range []string{"llm.md", "alt/llm.md"} {
		if _, err := os.Stat(filepath.Join(out, filepath.FromSlash(want))); err != nil {
			t.Errorf("happy path missing %s: %v", want, err)
		}
	}
	assertGatedLLMMDAbsent(t, parent, out, res.Assets, "private-block/llm.md", "private-redir/llm.md", "admin/7/llm.md", "was-public/llm.md")
}

func assertGatedLLMMDAbsent(t *testing.T, parent, out string, resAssets []string, docs ...string) {
	t.Helper()
	sw := readOut(t, out, "service-worker.js")
	idx := readOut(t, out, "llm-pages.md")
	manifest, err := os.ReadFile(filepath.Join(parent, ".site.gofastr-pages"))
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	assets := strings.Join(resAssets, "\n")
	for _, rel := range docs {
		if _, err := os.Stat(filepath.Join(out, filepath.FromSlash(rel))); !os.IsNotExist(err) {
			t.Errorf("SECURITY: [static] gated page wrote %s into public export", rel)
		}
		if strings.Contains(assets, "/"+rel) || strings.Contains(sw, "/"+rel) {
			t.Errorf("SECURITY: [static] Result.Assets or service-worker.js names gated doc /%s", rel)
		}
		if strings.Contains(string(manifest), rel) || strings.Contains(idx, "/"+rel) {
			t.Errorf("SECURITY: [static] manifest or llm-pages.md names gated doc %s", rel)
		}
	}
}

// Property: the inline gofastr-routes JSON embedded in every exported HTML
// page and 404.html lists only exported routes and redirects, never gated
// (decide.NotFound / decide.Block) or ExcludeRoutes-excluded routes or their
// loading markup.
func TestExportRouteGraphHidesUnexported(t *testing.T) {
	a := coreapp.NewApp("RouteGraphLeak")
	a.SetDefaultLayout(coreapp.NewLayout("shell", coreapp.LayoutSpec{}, func(ctx context.Context, l *coreapp.LayoutTree) render.HTML {
		return l.Primary()
	}))
	a.Register("/", &homeScreen{}, nil)
	a.Register("/about", &homeScreen{}, nil)
	a.Redirect("/old", "/about")
	a.RegisterScreen(coreapp.NewScreen("/stealth", &homeScreen{}).
		WithPolicy(coreapp.PolicyFunc(func(context.Context) coreapp.Decision { return decide.NotFound() })).
		WithLoading(&coreapp.Loading{Show: coreapp.NewStaticComponent("<i>SECRET-STEALTH-LOADING</i>")}), nil)
	a.RegisterScreen(coreapp.NewScreen("/blocked", &homeScreen{}).
		WithPolicy(coreapp.PolicyFunc(func(context.Context) coreapp.Decision { return decide.Block(403) })).
		WithLoading(&coreapp.Loading{Show: coreapp.NewStaticComponent("<i>SECRET-BLOCK-LOADING</i>")}), nil)
	a.Register("/internal", &homeScreen{}, nil)

	out := t.TempDir()
	b := &Builder{
		Host:          uihost.New(a),
		OutDir:        out,
		BasePath:      "/app",
		ExcludeRoutes: []string{"/internal"},
	}
	if _, err := b.Build(context.Background()); err != nil {
		t.Fatalf("Build: %v", err)
	}
	for _, file := range []string{"index.html", "404.html"} {
		m := baseRouteGraph.FindStringSubmatch(readOut(t, out, file))
		if m == nil {
			t.Fatalf("%s missing gofastr-routes script", file)
		}
		for _, want := range []string{`"/app/"`, `"/app/about"`, `"/app/old"`} {
			if !strings.Contains(m[2], want) {
				t.Errorf("%s route graph dropped exported route %s: %s", file, want, m[2])
			}
		}
		for _, leak := range []string{"/stealth", "/blocked", "/internal", "SECRET-STEALTH-LOADING", "SECRET-BLOCK-LOADING"} {
			if strings.Contains(m[2], leak) {
				t.Errorf("SECURITY: [static] %s route graph leaks unexported route data %q: %s", file, leak, m[2])
			}
		}
	}
}

func assertExportDirectiveSources(t *testing.T, directive, fieldName, source string, configure func(*Builder)) {
	t.Helper()
	a := coreapp.NewApp("CSP" + fieldName)
	a.Register("/", &homeScreen{}, nil)
	dir := t.TempDir()
	b := &Builder{Host: uihost.New(a), OutDir: dir}
	configure(b)
	if _, err := b.Build(context.Background()); err != nil {
		t.Fatalf("Build: %v", err)
	}
	want := directive + " 'self' " + source
	if page := readOut(t, dir, "index.html"); !strings.Contains(page, want+"; require-trusted-types-for 'script'") {
		t.Errorf("the page meta does not carry %q:\n%s", want, page)
	}
	if headers := readOut(t, dir, "_headers"); !strings.Contains(headers, want) {
		t.Errorf("_headers does not carry %q:\n%s", want, headers)
	}
	if strings.Contains(staticExportCSP, directive) {
		t.Errorf("the built-in policy names %s with no %s: %q", directive, fieldName, staticExportCSP)
	}

	conflict := &Builder{Host: uihost.New(a), OutDir: t.TempDir(), ContentSecurityPolicy: "default-src 'self'"}
	configure(conflict)
	if _, err := conflict.Build(context.Background()); err == nil || !strings.Contains(err.Error(), fieldName) {
		t.Errorf("Build accepted %s beside ContentSecurityPolicy: %v", fieldName, err)
	}
}

// TestExportCarriesMediaSources: an app that lets audio load from a media
// host on the live server gets the same media-src in every exported page's
// meta and in _headers, and Build refuses MediaSources beside a policy it
// cannot change.
func TestExportCarriesMediaSources(t *testing.T) {
	const cdn = "https://media.example.com/tracks/"
	assertExportDirectiveSources(t, "media-src", "MediaSources", cdn, func(b *Builder) {
		b.MediaSources = []string{cdn}
	})
}

// TestExportCarriesConnectSources: ConnectSources appends connect-src to the
// exported page meta and _headers, and Build refuses ConnectSources beside an
// explicit ContentSecurityPolicy.
func TestExportCarriesConnectSources(t *testing.T) {
	const api = "https://api.example.com"
	assertExportDirectiveSources(t, "connect-src", "ConnectSources", api, func(b *Builder) {
		b.ConnectSources = []string{api}
	})
}
