package uihost

import (
	"bytes"
	"compress/gzip"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"html"
	"io"
	"maps"
	"math"
	randv2 "math/rand/v2"
	"net/http"
	"net/http/httptest"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
	"unsafe"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/runtime/minify"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core-ui/widget"
	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	_ "github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/internal/renderdiag"
)

var (
	inlineBundleRe = regexp.MustCompile(`(?s)<style data-cui-bundle="([^"]*)">(.*?)</style>`)
	inlineAppRe    = regexp.MustCompile(`(?s)<style id="cui-app-css">(.*?)</style>`)
	inlineSchemeRe = regexp.MustCompile(`(?s)<head>` + regexp.QuoteMeta(colorSchemeMeta) + `<script>(.*?)</script>`)
	subsetBundleRe = regexp.MustCompile(`(?s)<style data-cui-bundle="([^"]*)" data-cui-bundle-href="([^"]*)">(.*?)</style>`)
	benchClassRe   = regexp.MustCompile(`\.(fui-[a-z0-9_-]+)`)
)

func cspHash(body string) string {
	sum := sha256.Sum256([]byte(body))
	return "'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
}

func cspTestDirective(csp, name string) string {
	for _, d := range strings.Split(csp, ";") {
		if f := strings.Fields(d); len(f) > 0 && f[0] == name {
			return " " + strings.Join(f[1:], " ") + " "
		}
	}
	return ""
}

func mustMatch(t *testing.T, re *regexp.Regexp, s, label string) []string {
	t.Helper()
	m := re.FindStringSubmatch(s)
	mustCond(t, m != nil, "missing "+label)
	return m
}

func servePage(t *testing.T, ds *UIHost, path string) *httptest.ResponseRecorder {
	t.Helper()
	w := get(ds, path)
	wantStatus(t, w, http.StatusOK)
	return w
}

func kitRules(t *testing.T, served string) string {
	t.Helper()
	_, rules, _ := strings.Cut(strings.TrimSpace(served), "@layer gofastr-kit")
	rules = strings.TrimSpace(strings.TrimSuffix(strings.TrimLeft(rules, " {"), "}"))
	mustCond(t, rules != "", "no kit rules in "+served)
	return rules
}

func unusedClasses(n int) []string {
	out := make([]string, n)
	for i := range n {
		sum := sha256.Sum256([]byte(strconv.Itoa(i)))
		out[i] = "fui-unused-" + hex.EncodeToString(sum[:8])
	}
	return out
}

func heavySubsetStyle(t *testing.T, used ...string) *registry.Style {
	t.Helper()
	name := uniqueName("fp-sub")
	return registry.RegisterStyle(name, func(th style.Theme) string {
		sh := style.NewComponentSheet(name, th)
		for _, c := range used {
			sh = sh.Rule("."+c).Set("color", "rgb(1, 2, 3)").End()
		}
		for i := range 2500 {
			sum := sha256.Sum256([]byte(strconv.Itoa(i)))
			h := hex.EncodeToString(sum[:8])
			sh = sh.Rule(".fui-unused-"+h).Set("color", "#"+h[:6]).End()
		}
		return sh.MustBuild()
	})
}

type classPage struct {
	style   *registry.Style
	classes []string
	also    []*registry.Style
}

func (p *classPage) Render() render.HTML {
	var b strings.Builder
	for _, c := range p.classes {
		b.WriteString(`<p class="` + c + `">x</p>`)
	}
	out := p.style.Render(htmlComp(`<section>` + b.String() + `</section>`))
	for _, s := range p.also {
		out += s.Render(&innerSpan{body: "also"})
	}
	return out
}

func newClassPageHost(s *registry.Style, classes ...string) *UIHost {
	a := app.NewApp("Test App")
	a.SetDefaultLayout(chromeTestLayout("main", &testHeaderComp{}, nil, &testFooterComp{}))
	a.RegisterScreen(app.NewScreen("/", &classPage{style: s, classes: classes}).WithTitle("Home"), nil)
	return New(a)
}

func checkPaintCounts(t *testing.T, ds *UIHost, full, sub int) {
	t.Helper()
	c := ds.firstPaint.blocks()
	c.mu.Lock()
	defer c.mu.Unlock()
	mustCond(t, len(c.full.entries) == full && len(c.subsets.entries) == sub,
		fmt.Sprintf("cached %d/%d, want %d/%d", len(c.full.entries), len(c.subsets.entries), full, sub))
}

func onlyCachedBundle(t *testing.T, index *paintIndex) (subsetKey, bundleBlock) {
	t.Helper()
	mustCond(t, len(index.entries) == 1, fmt.Sprintf("cached %d entries, want 1", len(index.entries)))
	for k, v := range index.entries {
		return k, v.block
	}
	panic("unreachable")
}

func checkRegisteredName(t *testing.T, name string) {
	t.Helper()
	entry, ok := registry.Lookup(name)
	wantCond(t, ok && unsafe.StringData(name) == unsafe.StringData(entry.Name), name+" does not use registry storage")
}

func paintTestKey(n int) subsetKey {
	return subsetKey{bundleKey: bundleKey{names: strconv.Itoa(n), version: "v"}}
}

func paintBlk(k subsetKey, body string) bundleBlock {
	return bundleBlock{key: k.bundleKey, inlineBlock: inlineBlock{body: body}}
}

func admitBlock(c *paintStore, k subsetKey, b bundleBlock) {
	for range 2 {
		c.get(k, func() bundleBlock { return b })
	}
}

func advanceSync(d time.Duration) {
	time.Sleep(d)
	synctest.Wait()
}

// --- Core first-paint inlining & CSP ---

func TestFirstPaintInlinesHeadCSS(t *testing.T) {
	registry.IsolateForTest(t)
	a, b := registerTestStyle(t, "fp-a"), registerTestStyle(t, "fp-b")
	ds := newTestUIHostForMany(a, b)
	body := servePage(t, ds, "/").Body.String()
	wantAbsent(t, body, "/__gofastr/comp-bundle.css", `rel="stylesheet" href="/__gofastr/app.css`, `src="/__gofastr/color-scheme.js`)
	m := mustMatch(t, inlineBundleRe, body, "inline component bundle")
	th := ds.activeTheme()
	for _, s := range []*registry.Style{a, b} {
		wantContains(t, ","+m[1]+",", ","+s.Name()+",")
		e, _ := registry.Lookup(s.Name())
		wantContains(t, m[2], kitRules(t, e.ServedCSSForHash(th, style.ThemeHash(th))))
	}
	appMatch := mustMatch(t, inlineAppRe, body, "inline app.css")
	wantApp, _ := ds.appCSSCached()
	wantEqual(t, appMatch[1], wantApp, "inline app.css")
	wantCond(t, strings.Index(body, m[0]) <= strings.Index(body, appMatch[0]), "app.css precedes component sheets")
	mustMatch(t, inlineSchemeRe, body, "color-scheme bootstrap first in head")
}

func TestFirstPaintCSPAllowsInlined(t *testing.T) {
	registry.IsolateForTest(t)
	w := servePage(t, newTestUIHostForMany(registerTestStyle(t, "fp-csp-a"), registerTestStyle(t, "fp-csp-b")), "/")
	body, csp := w.Body.String(), w.Header().Get("Content-Security-Policy")
	wantAbsent(t, csp, "unsafe-inline")
	styleSrc, scriptSrc := cspTestDirective(csp, "style-src"), cspTestDirective(csp, "script-src")
	wantContains(t, styleSrc, " 'self' ")
	wantContains(t, scriptSrc, " 'self' ")
	for _, re := range []*regexp.Regexp{inlineBundleRe, inlineAppRe} {
		m := mustMatch(t, re, body, "inline sheet")
		wantContains(t, styleSrc, " "+cspHash(m[len(m)-1])+" ")
	}
	wantContains(t, scriptSrc, " "+cspHash(mustMatch(t, inlineSchemeRe, body, "inline bootstrap")[1])+" ")
}

func TestFirstPaintOverBudgetLinks(t *testing.T) {
	registry.IsolateForTest(t)
	name := uniqueName("fp-heavy")
	heavy := registry.RegisterStyle(name, func(th style.Theme) string {
		sh, buf := style.NewComponentSheet(name, th), make([]byte, 8)
		for range 3000 {
			_, _ = rand.Read(buf)
			sh = sh.Rule(".r"+hex.EncodeToString(buf)).Set("color", "#"+hex.EncodeToString(buf[:3])).End()
		}
		return sh.MustBuild()
	})
	ds := newTestUIHostForMany(heavy, registerTestStyle(t, "fp-light"))
	servePage(t, ds, "/")
	w := servePage(t, ds, "/")
	_, blk := onlyCachedBundle(t, &ds.firstPaint.blocks().full)
	wantCond(t, blk.body == "" && blk.hash == "" && blk.prunePlan == nil && blk.fullURL == "", "link-only bundle retained CSS/plan")
	body := w.Body.String()
	mustCond(t, !inlineBundleRe.MatchString(body) && !inlineAppRe.MatchString(body), "over-budget head was inlined")
	wantContains(t, body, "/__gofastr/comp-bundle.css?names=")
	wantAbsent(t, w.Header().Get("Content-Security-Policy"), "sha256-")
}

func TestFirstPaintOptOutLinks(t *testing.T) {
	registry.IsolateForTest(t)
	ds := newTestUIHostForMany(registerTestStyle(t, "fp-off-a"), registerTestStyle(t, "fp-off-b"))
	WithNoInlineFirstPaint()(ds)
	w := servePage(t, ds, "/")
	body := w.Body.String()
	mustCond(t, !inlineBundleRe.MatchString(body) && !inlineAppRe.MatchString(body) && !inlineSchemeRe.MatchString(body), "opt-out page inlined head")
	wantContains(t, body, "/__gofastr/comp-bundle.css?names=", "/__gofastr/app.css?v=", "/__gofastr/color-scheme.js?v=")
	wantAbsent(t, w.Header().Get("Content-Security-Policy"), "sha256-")
}

func TestFirstPaintRefusedPolicyLinks(t *testing.T) {
	registry.IsolateForTest(t)
	ds := newTestUIHostForMany(registerTestStyle(t, "fp-none-a"), registerTestStyle(t, "fp-none-b"))
	h := router.New()
	h.Use(middleware.SecurityHeaders(middleware.SecurityHeadersConfig{ContentSecurityPolicy: "default-src 'self'; style-src 'none'"}))
	ds.Mount(h)
	w := get(h, "/")
	mustCond(t, !inlineBundleRe.MatchString(w.Body.String()), "inlined under style-src 'none'")
	wantHeader(t, w, "Content-Security-Policy", "default-src 'self'; style-src 'none'")
}

func TestCSPAllowInline(t *testing.T) {
	const S, J = "'sha256-S'", "'sha256-J'"
	for _, c := range []struct {
		name, in, want string
		ok             bool
	}{
		{"no policy", "", "", true},
		{"default only", "default-src 'self'; img-src 'self' data:", "default-src 'self'; img-src 'self' data:; style-src 'self' " + S + "; script-src 'self' " + J, true},
		{"own directives", "default-src 'self'; style-src 'self' https://cdn; script-src 'self'", "default-src 'self'; style-src 'self' https://cdn " + S + "; script-src 'self' " + J, true},
		{"elem directive wins", "default-src 'self'; style-src-elem 'self'; style-src 'self'; script-src-elem 'self'", "default-src 'self'; style-src-elem 'self' " + S + "; style-src 'self'; script-src-elem 'self' " + J, true},
		{"media-src left alone", "default-src 'self'; media-src 'self' https://m.example/t/", "default-src 'self'; media-src 'self' https://m.example/t/; style-src 'self' " + S + "; script-src 'self' " + J, true},
		{"unsafe-inline kept", "default-src 'self'; style-src 'self' 'unsafe-inline'", "default-src 'self'; style-src 'self' 'unsafe-inline'; script-src 'self' " + J, true},
		{"nonce disables unsafe-inline", "default-src 'self'; style-src 'self' 'unsafe-inline' 'nonce-n'", "default-src 'self'; style-src 'self' 'unsafe-inline' 'nonce-n' " + S + "; script-src 'self' " + J, true},
		{"unrestricted", "img-src 'self'", "img-src 'self'", true},
		{"case folded", "DEFAULT-SRC 'self'", "DEFAULT-SRC 'self'; style-src 'self' " + S + "; script-src 'self' " + J, true},
		{"style none", "default-src 'self'; style-src 'none'", "", false},
		{"default none", "default-src 'none'", "", false},
		{"two policies", "default-src 'self', style-src 'self'", "default-src 'self'; style-src 'self' " + S + "; script-src 'self' " + J + ", style-src 'self' " + S, true},
	} {
		got, ok := cspAllowInline(c.in, []string{S}, []string{J})
		wantCond(t, ok == c.ok && (!ok || got == c.want), fmt.Sprintf("%s: got %q %v, want %q %v", c.name, got, ok, c.want, c.ok))
	}
}

func TestInlineBlockRefusesCloser(t *testing.T) {
	for _, body := range []string{`a{content:"</style>"}`, `a{content:"</STYLE "}`, `x="</script>"`, `<!--`} {
		_, ok := newInlineBlock(body)
		wantEqual(t, ok, false, body)
	}
	_, ok := newInlineBlock(`a{color:red}`)
	wantEqual(t, ok, true, "plain sheet")
}

func TestFirstPaintReportOnlyGetsHashes(t *testing.T) {
	registry.IsolateForTest(t)
	ds := newTestUIHostForMany(registerTestStyle(t, "fp-ro-a"), registerTestStyle(t, "fp-ro-b"))
	w := get(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy-Report-Only", "default-src 'self'")
		ds.ServeHTTP(w, r)
	}), "/")
	wantHeaderContains(t, w, "Content-Security-Policy-Report-Only", cspHash(mustMatch(t, inlineBundleRe, w.Body.String(), "inline bundle")[2]))
}

func TestInlineBlockMatchesTheParsedText(t *testing.T) {
	b, ok := newInlineBlock(".a{content:\"x\\\r\ny\"}\r.b{}")
	mustCond(t, ok, "CR LF body refused")
	const want = ".a{content:\"x\\\ny\"}\n.b{}"
	wantEqual(t, b.body, want, "LF body")
	wantEqual(t, b.hash, cspHash(want), "LF hash")
	_, ok = newInlineBlock(".a{content:\"\x00\"}")
	wantEqual(t, ok, false, "NUL body")
}

func TestFirstPaintRelativeURLLinks(t *testing.T) {
	registry.IsolateForTest(t)
	name := uniqueName("fp-relurl")
	rel := registry.RegisterStyle(name, func(style.Theme) string { return "." + name + "{background:url(img/a.png)}" })
	body := servePage(t, newTestUIHostForMany(rel), "/").Body.String()
	mustCond(t, !inlineBundleRe.MatchString(body), "sheet with relative url() was inlined")
	wantCond(t, strings.Contains(body, "/__gofastr/comp/"+name+".css") || strings.Contains(body, "/__gofastr/comp-bundle.css?names="), "sheet lost link")
}

func TestCSSHasRelativeRef(t *testing.T) {
	for css, want := range map[string]bool{
		`@font-face{src:url('/fonts/a.woff2')}`: false, `.a{background:url(data:image/png;base64,AA)}`: false,
		`.a{fill:url(#g)}`: false, `.a{background:url(https://x.test/y.png)}`: false, `.a{background:url(//cdn.test/y.png)}`: false,
		`@import url("/x.css");`: false, `@import "/x.css";`: false, `.a{color:red}`: false,
		`.a{background:url(../img/a.png)}`: true, `.a{background:url("img/a.png")}`: true, `.a{background:URL( 'a.png' )}`: true,
		`.a{background:url()}`: true, `@import "x.css";`: true, `@import url(x.css);`: true, `.a{background:image-set("/a.png" 1x)}`: true,
	} {
		wantEqual(t, cssHasRelativeRef(css), want, css)
	}
}

// --- First-paint cache & compression ---

func TestFirstPaintNamesBelongToRegistry(t *testing.T) {
	registry.IsolateForTest(t)
	a, b := heavySubsetStyle(t, "fui-used"), registerTestStyle(t, "second")
	marker := func(n string) string { return `<div class="fui-used" data-cui-comp="` + n + `"></div>` }
	page := marker(a.Name())
	for _, tc := range []struct {
		label, page, confirm string
		count                int
	}{
		{"one", page, "", 1}, {"template", page + "<template>" + marker(b.Name()) + "</template>", "", 1},
		{"confirm", "", page, 1}, {"multiple", page, marker(b.Name()), 2},
	} {
		t.Run(tc.label, func(t *testing.T) {
			names, _ := pageSheetNamesWithTemplate(tc.page, tc.confirm)
			mustCond(t, len(names) == tc.count, fmt.Sprintf("names = %v", names))
			for _, name := range names {
				checkRegisteredName(t, name)
			}
		})
	}
	ds := newClassPageHost(a, "fui-used")
	names, _ := registry.ScanSplit(page)
	names = append(names, "missing-style", "unsafe,name")
	ds.planFirstPaint(names, page)
	checkPaintCounts(t, ds, 0, 0)
	plan, ok := ds.planFirstPaint(names, page)
	mustCond(t, ok && plan.comp != nil && plan.comp.href != "", "expected subset")
	cache := ds.firstPaint.blocks()
	for label, index := range map[string]*paintIndex{"full": &cache.full, "subset": &cache.subsets} {
		t.Run(label, func(t *testing.T) {
			key, blk := onlyCachedBundle(t, index)
			checkRegisteredName(t, key.names)
			checkRegisteredName(t, blk.key.names)
			for _, n := range blk.names {
				checkRegisteredName(t, n)
			}
		})
	}
}

func TestFirstPaintFilteredNamesShareEntry(t *testing.T) {
	registry.IsolateForTest(t)
	s := registerTestStyle(t, "filtered")
	for _, mode := range []FirstPaintCacheMode{FirstPaintCacheFixed, FirstPaintCacheAdaptive, FirstPaintCacheCompact} {
		ds := newTestUIHostFor(s)
		WithFirstPaintCache(FirstPaintCacheConfig{Mode: mode})(ds)
		first := ds.bundleBlockFor([]string{s.Name(), "unknown"})
		second := ds.bundleBlockFor([]string{s.Name()})
		third := ds.bundleBlockFor([]string{"another", s.Name()})
		checkPaintCounts(t, ds, 1, 0)
		wantCond(t, first.ok && second.key == first.key && unsafe.StringData(second.body) == unsafe.StringData(third.body), fmt.Sprintf("mode %d rebuilt style", mode))
	}
}

func serveCompressedPage(t *testing.T, ds *UIHost) (*httptest.ResponseRecorder, []byte) {
	t.Helper()
	r := router.New()
	r.Use(middleware.SecurityHeaders(middleware.SecurityHeadersConfig{}))
	r.Use(middleware.Compress())
	ds.Mount(r)
	h := renderdiag.ProductionStatus(t, r)
	get(h, "/", "Accept-Encoding", "gzip")
	w := get(h, "/", "Accept-Encoding", "gzip")
	wantStatus(t, w, http.StatusOK)
	wantHeader(t, w, "Content-Encoding", "gzip")
	raw := bytes.NewReader(w.Body.Bytes())
	zr, err := gzip.NewReader(raw)
	mustNilErr(t, err)
	defer zr.Close()
	zr.Multistream(false)
	doc, err := io.ReadAll(zr)
	mustNilErr(t, err)
	mustCond(t, raw.Len() == 0, "trailing data after gzip member")
	checkCompressedStyle(t, w, doc, ds.firstPaint.app)
	return w, doc
}

func checkCompressedStyle(t *testing.T, w *httptest.ResponseRecorder, doc []byte, block inlineBlock) {
	t.Helper()
	wantCond(t, len(block.tagFlate) > 0 && bytes.Contains(w.Body.Bytes(), block.tagFlate), "missing precompressed block")
	wantCond(t, block.tagHTML != "" && bytes.Contains(doc, []byte(block.tagHTML)) && strings.Contains(w.Header().Get("Content-Security-Policy"), cspHash(block.body)), "style or CSP hash missing")
	offset := strings.IndexByte(block.tagHTML, '>') + 1
	wantCond(t, block.body != "" && offset > 0 && unsafe.StringData(block.body) == unsafe.StringData(block.tagHTML[offset:]), "style body not backed by tag")
}

func TestFirstPaintCompressedCache(t *testing.T) {
	t.Run("whole", func(t *testing.T) {
		registry.IsolateForTest(t)
		ds := newTestUIHostFor(registerTestStyle(t, "whole"))
		w, doc := serveCompressedPage(t, ds)
		_, full := onlyCachedBundle(t, &ds.firstPaint.blocks().full)
		checkCompressedStyle(t, w, doc, full.inlineBlock)
		wantCond(t, full.prunePlan == nil, "fitting bundle kept pruning plan")
	})
	t.Run("subset", func(t *testing.T) {
		registry.IsolateForTest(t)
		ds := newClassPageHost(heavySubsetStyle(t, "fui-used"), "fui-used")
		w, doc := serveCompressedPage(t, ds)
		_, full := onlyCachedBundle(t, &ds.firstPaint.blocks().full)
		wantCond(t, full.tagHTML == "" && len(full.tagFlate) == 0 && full.tagCRC == 0 && full.prunePlan != nil, "oversized bundle kept full tag")
		_, subset := onlyCachedBundle(t, &ds.firstPaint.blocks().subsets)
		checkCompressedStyle(t, w, doc, subset.inlineBlock)
	})
}

func TestFirstPaintConcurrentAdmission(t *testing.T) {
	cache := paintStore{cfg: FirstPaintCacheConfig{Mode: FirstPaintCacheFixed}}
	for i := range maxCachedBundles - 1 {
		cache.put(subsetKey{bundleKey: bundleKey{names: strconv.Itoa(i)}}, bundleBlock{})
	}
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range 32 {
		key := subsetKey{bundleKey: bundleKey{names: strconv.Itoa(maxCachedBundles + i)}}
		wg.Go(func() { <-start; cache.put(key, bundleBlock{}) })
	}
	close(start)
	wg.Wait()
	wantEqual(t, len(cache.full.entries), maxCachedBundles, "admitted bundles")
}

func TestFirstPaintFullCacheSkipsAllocation(t *testing.T) {
	cache := paintStore{cfg: FirstPaintCacheConfig{Mode: FirstPaintCacheFixed}}
	for i := range maxCachedBundles {
		cache.put(subsetKey{bundleKey: bundleKey{names: strconv.Itoa(i)}}, bundleBlock{})
	}
	key := subsetKey{bundleKey: bundleKey{names: "single"}}
	wantEqual(t, testing.AllocsPerRun(100, func() { cache.put(key, bundleBlock{}) }), 0.0, "full cache miss allocs")
}

func TestFirstPaintConcurrentSubsets(t *testing.T) {
	registry.IsolateForTest(t)
	s := heavySubsetStyle(t, "fui-one", "fui-two")
	ds := newClassPageHost(s, "fui-one")
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			class := []string{"fui-one", "fui-two"}[i%2]
			page := `<div data-cui-comp="` + s.Name() + `" class="` + class + `"></div>`
			<-start
			names, _ := pageSheetNames(page)
			p, ok := ds.planFirstPaint(names, page)
			wantCond(t, ok && p.comp != nil && p.comp.href != "" && strings.Contains(p.comp.body, "."+class) && strings.Contains(p.comp.tagHTML, p.comp.body), "missing subset for "+class)
		})
	}
	close(start)
	wg.Wait()
	checkPaintCounts(t, ds, 1, 2)
}

// --- Cache eviction, budgets & TTL policy ---

func TestFirstPaintCacheModes(t *testing.T) {
	registry.IsolateForTest(t)
	s := heavySubsetStyle(t, "fui-used")
	for _, tc := range []struct {
		name          string
		cfg           FirstPaintCacheConfig
		first, second int
	}{
		{"zero", FirstPaintCacheConfig{}, 0, 1}, {"fixed", FirstPaintCacheConfig{Mode: FirstPaintCacheFixed}, 1, 1},
		{"adaptive", FirstPaintCacheConfig{Mode: FirstPaintCacheAdaptive}, 0, 1}, {"compact", FirstPaintCacheConfig{Mode: FirstPaintCacheCompact}, 0, 1},
		{"off", FirstPaintCacheConfig{Mode: FirstPaintCacheOff}, 0, 0}, {"too small", FirstPaintCacheConfig{MaxBytes: 1}, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ds := newClassPageHost(s, "fui-used")
			WithFirstPaintCache(tc.cfg)(ds)
			for _, want := range []int{tc.first, tc.second} {
				mustCond(t, subsetBundleRe.MatchString(servePage(t, ds, "/").Body.String()), "cache policy changed inlining")
				checkPaintCounts(t, ds, want, want)
			}
		})
	}
}

func TestFirstPaintIdleExpiry(t *testing.T) {
	registry.IsolateForTest(t)
	s := heavySubsetStyle(t, "fui-used")
	ds := newClassPageHost(s, "fui-used")
	WithFirstPaintCache(FirstPaintCacheConfig{IdleTTL: time.Minute})(ds)
	synctest.Test(t, func(t *testing.T) {
		ds.planFirstPaint([]string{s.Name()}, `<i class="fui-used"></i>`)
		checkPaintCounts(t, ds, 0, 0)
		for range 2 {
			ds.planFirstPaint([]string{s.Name()}, `<i class="fui-used"></i>`)
			advanceSync(40 * time.Second)
			checkPaintCounts(t, ds, 1, 1)
		}
		advanceSync(21 * time.Second)
		checkPaintCounts(t, ds, 0, 0)
	})
}

func TestFirstPaintInvalidPolicy(t *testing.T) {
	for _, cfg := range []FirstPaintCacheConfig{{Mode: 255}, {MaxBytes: -1}, {IdleTTL: -1}} {
		mustPanic(t, func() { WithFirstPaintCache(cfg) })
	}
}

func TestFirstPaintAdaptiveWindow(t *testing.T) {
	c := paintStore{cfg: FirstPaintCacheConfig{Mode: FirstPaintCacheAdaptive}}
	load := func(i int) {
		k := paintTestKey(i)
		c.get(k, func() bundleBlock { return bundleBlock{key: k.bundleKey, ok: true} })
	}
	load(1)
	load(1)
	hot := c.full.entries[paintTestKey(1)]
	load(2)
	for range 2 * paintWindow {
		load(1)
	}
	load(2)
	mustCond(t, len(c.full.entries) == 1 && hot != nil && c.full.entries[paintTestKey(1)] == hot, "stale history or evicted hot entry")
	load(2)
	for range paintWindow / 2 {
		load(1)
	}
	mustCond(t, c.full.entries[paintTestKey(2)] != nil, "first sweep removed recent entry")
	for i := range 2 * paintWindow {
		load(i + 3)
	}
	mustCond(t, len(c.full.entries) == 0 && len(c.full.history.counts) <= paintWindow, "one-time scans filled cache")
}

func TestFirstPaintCacheLimits(t *testing.T) {
	for _, tc := range []struct {
		mode  FirstPaintCacheMode
		limit int
	}{{FirstPaintCacheFixed, 256}, {FirstPaintCacheAdaptive, 256}, {FirstPaintCacheCompact, 64}} {
		c := paintStore{cfg: FirstPaintCacheConfig{Mode: tc.mode}}
		for i := range tc.limit + 1 {
			k := paintTestKey(i)
			sub := k
			sub.present = "01"
			admitBlock(&c, k, bundleBlock{key: k.bundleKey})
			admitBlock(&c, sub, bundleBlock{key: k.bundleKey})
		}
		latest := paintTestKey(tc.limit)
		for _, idx := range []*paintIndex{&c.full, &c.subsets} {
			wantEqual(t, len(idx.entries), tc.limit, "retained entries")
			wantEqual(t, idx.entries[latest] != nil, tc.mode != FirstPaintCacheFixed, "replacement policy")
			latest.present = "01"
		}
	}
}

func TestFirstPaintSharedByteBudget(t *testing.T) {
	k := paintTestKey(1)
	sub := k
	sub.present = "01"
	blk := bundleBlock{key: k.bundleKey, inlineBlock: inlineBlock{body: "css", tagFlate: make([]byte, 10, 512)}}
	limit := paintBytes(sub, blk)
	mustCond(t, limit >= 512, "missing deflate buffer capacity")
	c := paintStore{cfg: FirstPaintCacheConfig{Mode: FirstPaintCacheAdaptive, MaxBytes: limit}}
	admitBlock(&c, k, blk)
	admitBlock(&c, sub, blk)
	mustCond(t, c.bytes == limit && len(c.full.entries) == 0 && len(c.subsets.entries) == 1, "budget not shared across full and subset")
	big := blk
	big.body = strings.Repeat("x", int(limit)+1)
	c.get(k, func() bundleBlock { return big })
	mustCond(t, c.bytes == limit && c.subsets.entries[sub] != nil, "oversized entry displaced smaller one")
}

func recurringPaints(c *paintStore, n int, body string) (held int64, entries int) {
	for i := range 2 * n {
		full := paintTestKey(i / 2)
		sub := full
		sub.present = "01"
		blk := paintBlk(full, body)
		c.get(full, func() bundleBlock { return blk })
		c.get(sub, func() bundleBlock { return blk })
	}
	return heldPaints(c)
}

func heldPaints(c *paintStore) (held int64, entries int) {
	for _, idx := range []*paintIndex{&c.full, &c.subsets} {
		entries += len(idx.entries)
		for key, e := range idx.entries {
			held += paintBytes(key, e.block)
		}
	}
	return held, entries
}

func TestFirstPaintDefaultByteBudget(t *testing.T) {
	const pages, limit = 64, int64(16 << 20)
	body := strings.Repeat("x", 512<<10)
	for name, opt := range map[string]Option{
		"unset": func(*UIHost) {}, "adaptive": WithFirstPaintCache(FirstPaintCacheConfig{}),
		"fixed": WithFirstPaintCache(FirstPaintCacheConfig{Mode: FirstPaintCacheFixed}), "compact": WithFirstPaintCache(FirstPaintCacheConfig{Mode: FirstPaintCacheCompact}),
	} {
		t.Run(name, func(t *testing.T) {
			ds := &UIHost{}
			opt(ds)
			c := ds.firstPaint.blocks()
			held, _ := recurringPaints(c, pages, body)
			mustCond(t, held <= limit && held >= limit-int64(2*len(body)), fmt.Sprintf("held %d, want just under %d", held, limit))
			wantEqual(t, c.bytes, held, "counted bytes")
		})
	}
	for name, budget := range map[string]int64{"raised": 8 * limit, "entry limits only": math.MaxInt64} {
		t.Run(name, func(t *testing.T) {
			ds := &UIHost{}
			WithFirstPaintCache(FirstPaintCacheConfig{MaxBytes: budget})(ds)
			_, entries := recurringPaints(ds.firstPaint.blocks(), pages, body)
			wantEqual(t, entries, 2*pages, "retained entries")
		})
	}
}

func TestFirstPaintLargeEntryMakesRoom(t *testing.T) {
	const limit = 1 << 20
	c := &paintStore{cfg: FirstPaintCacheConfig{MaxBytes: limit}}
	small := strings.Repeat("x", 100<<10)
	for i := range 8 {
		admitBlock(c, paintTestKey(i), paintBlk(paintTestKey(i), small))
	}
	_, entries := heldPaints(c)
	wantEqual(t, entries, 8, "small entries")
	large := paintTestKey(8)
	admitBlock(c, large, paintBlk(large, strings.Repeat("x", 900<<10)))
	held, entries := heldPaints(c)
	mustCond(t, held <= limit && held == c.bytes && c.full.entries[large] != nil && entries == 2,
		fmt.Sprintf("held=%d counted=%d entries=%d", held, c.bytes, entries))
}

func TestFirstPaintEvictsLeastRecentlyUsed(t *testing.T) {
	body := strings.Repeat("x", 1<<10)
	size := paintBytes(paintTestKey(0), paintBlk(paintTestKey(0), body))
	for _, tc := range []struct {
		name string
		cfg  FirstPaintCacheConfig
		fill int
	}{{"byte budget", FirstPaintCacheConfig{MaxBytes: 4*size + size/2}, 4}, {"entry limit", FirstPaintCacheConfig{Mode: FirstPaintCacheCompact}, 64}} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c := &paintStore{cfg: tc.cfg}
				use := func(i int) { time.Sleep(time.Second); admitBlock(c, paintTestKey(i), paintBlk(paintTestKey(i), body)) }
				for i := range tc.fill {
					use(i)
				}
				use(0)
				use(tc.fill)
				_, entries := heldPaints(c)
				mustCond(t, entries == tc.fill && c.full.entries[paintTestKey(1)] == nil, "did not evict LRU")
				mustCond(t, c.full.entries[paintTestKey(0)] != nil && c.full.entries[paintTestKey(tc.fill)] != nil, "evicted recent entry")
			})
		})
	}
}

func TestFirstPaintRepeatedPutCountsOnce(t *testing.T) {
	c := &paintStore{cfg: FirstPaintCacheConfig{Mode: FirstPaintCacheFixed}}
	key := paintTestKey(1)
	blk := paintBlk(key, "css")
	c.put(key, blk)
	first := c.full.entries[key]
	c.put(key, blk)
	mustCond(t, c.full.entries[key] == first && c.bytes == paintBytes(key, blk), "second put replaced or double-counted")
}

func TestFirstPaintBytesCountEveryField(t *testing.T) {
	const n = 100
	text, key, word := strings.Repeat("x", n), paintTestKey(1), int64(unsafe.Sizeof(""))
	empty := paintBytes(key, bundleBlock{})
	for name, tc := range map[string]struct {
		block bundleBlock
		want  int64
	}{
		"body": {bundleBlock{inlineBlock: inlineBlock{body: text}}, n}, "tag": {bundleBlock{inlineBlock: inlineBlock{tagHTML: text}}, n},
		"deflate": {bundleBlock{inlineBlock: inlineBlock{tagFlate: make([]byte, 1, n)}}, n}, "hash": {bundleBlock{inlineBlock: inlineBlock{hash: text}}, n},
		"version": {bundleBlock{key: bundleKey{version: text}}, n}, "href": {bundleBlock{href: text}, n},
		"full URL": {bundleBlock{fullURL: text}, n}, "behavior mask": {bundleBlock{behaviorMask: make([]byte, 1, n)}, n},
		"names": {bundleBlock{names: make([]string, 1, n)}, n * word}, "droppable": {bundleBlock{droppable: make([]string, 1, n)}, n * word},
		"index": {bundleBlock{droppableIdx: map[string]int{"a": 0}}, word},
	} {
		wantCond(t, paintBytes(key, tc.block)-empty >= tc.want, name+" undercounted")
	}
}

func TestFirstPaintFixedByteBudget(t *testing.T) {
	key, other := paintTestKey(1), paintTestKey(2)
	first := paintBlk(key, "first")
	c := paintStore{cfg: FirstPaintCacheConfig{Mode: FirstPaintCacheFixed, MaxBytes: paintBytes(key, first)}}
	c.get(key, func() bundleBlock { return first })
	builds := 0
	for range 2 {
		c.get(other, func() bundleBlock { builds++; return bundleBlock{key: other.bundleKey} })
	}
	mustCond(t, builds == 2 && len(c.full.entries) == 1 && c.full.entries[key] != nil && c.bytes == c.cfg.MaxBytes, "fixed budget violation")
}

func TestFirstPaintPruningBudget(t *testing.T) {
	key := paintTestKey(1)
	blk := bundleBlock{key: key.bundleKey}
	limit := paintBytes(key, blk)
	blk.prunePlan = compileCSSPrunePlan("@media screen{.fui-used{color:red}}")
	mustCond(t, blk.prunePlan != nil && paintBytes(key, blk) > limit, "pruning rules omitted from budget")
	c := paintStore{cfg: FirstPaintCacheConfig{MaxBytes: limit}}
	admitBlock(&c, key, blk)
	mustCond(t, len(c.full.entries) == 0 && c.bytes == 0, "retained pruning plan beyond budget")
}

func TestFirstPaintPublishedDuringMiss(t *testing.T) {
	key, c := paintTestKey(1), paintStore{cfg: FirstPaintCacheConfig{Mode: FirstPaintCacheFixed}}
	mustCond(t, c.lookup(key, true) == nil, "expected cold miss")
	builds := 0
	build := func() bundleBlock { builds++; return bundleBlock{ok: true} }
	c.get(key, build)
	mustCond(t, c.load(key, build).ok && builds == 1, "delayed miss rebuilt published result")
	wantEqual(t, testing.AllocsPerRun(50, func() { c.get(key, build) }), 0.0, "cache hit allocs")
}

func TestFirstPaintFixedIdleRefresh(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, key, builds := paintStore{cfg: FirstPaintCacheConfig{Mode: FirstPaintCacheFixed, IdleTTL: time.Minute}}, paintTestKey(1), 0
		for range 3 {
			c.get(key, func() bundleBlock { builds++; return bundleBlock{} })
			advanceSync(40 * time.Second)
		}
		mustCond(t, builds == 1 && c.full.history == nil, "fixed hits should renew without history")
		advanceSync(21 * time.Second)
		mustCond(t, len(c.full.entries) == 0 && c.timer == nil, "idle entry or timer survived expiry")
	})
}

func TestFirstPaintExpiredBeforeSweep(t *testing.T) {
	key := paintTestKey(1)
	c := paintStore{cfg: FirstPaintCacheConfig{IdleTTL: time.Minute}, bytes: 17}
	c.full.entries = map[subsetKey]*paintEntry{key: {used: time.Now().Add(-2 * time.Minute), size: 17}}
	mustCond(t, c.lookup(key, true) == nil && c.bytes == 0 && len(c.full.entries) == 0, "lookup renewed stale block")
}

func TestFirstPaintCoalescesMisses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var builds atomic.Int32
		c, key, release := paintStore{cfg: FirstPaintCacheConfig{Mode: FirstPaintCacheOff}}, paintTestKey(1), make(chan struct{})
		var wg sync.WaitGroup
		for range 16 {
			wg.Go(func() {
				wantCond(t, c.get(key, func() bundleBlock { builds.Add(1); <-release; return bundleBlock{ok: true} }).ok, "lost shared build")
			})
		}
		synctest.Wait()
		close(release)
		wg.Wait()
		mustCond(t, builds.Load() == 1 && len(c.full.entries) == 0 && c.full.history == nil, "coalesce/uncached mismatch")
		c.get(key, func() bundleBlock { builds.Add(1); return bundleBlock{} })
		wantEqual(t, builds.Load(), int32(2), "builds after uncached request")
	})
}

// --- CSS pruning & subsetting ---

func TestPruneCSS(t *testing.T) {
	has := func(t string) bool { return t == "fui-a" }
	for _, tc := range []struct{ in, want string }{
		{`.fui-a{x}.fui-b{y}`, `.fui-a{x}`}, {`.fui-ab{y}`, ``}, {`.fui-b,.other{y}`, `.fui-b,.other{y}`},
		{`.fui-b,.fui-c{y}`, ``}, {`.fui-a .fui-b{y}`, ``}, {`.fui-a:not(.fui-b){y}`, `.fui-a:not(.fui-b){y}`},
		{`:is(.fui-b,.fui-c){y}`, `:is(.fui-b,.fui-c){y}`}, {`[class*="fui-b"]{y}`, `[class*="fui-b"]{y}`},
		{`.fui-b\:x{y}`, `.fui-b\:x{y}`}, {`.a\.fui-b{y}`, `.a\.fui-b{y}`}, {`.other{y}`, `.other{y}`},
		{`@media (min-width:1px){.fui-b{y}}`, ``}, {`@media (min-width:1px){.fui-a{x}.fui-b{y}}`, `@media (min-width:1px){.fui-a{x}}`},
		{`@supports (display:grid){@media print{.fui-b{y}}.fui-a{x}}`, `@supports (display:grid){.fui-a{x}}`},
		{`@keyframes k{from{opacity:0}}`, `@keyframes k{from{opacity:0}}`}, {`@layer a, b;.fui-b{y}`, `@layer a, b;`},
		{`/* .fui-b { */.fui-a{x}`, `.fui-a{x}`}, {`.fui-a{content:"}"}.fui-b{y}`, `.fui-a{content:"}"}`},
		{`.fui-a{&.fui-b{y}}`, `.fui-a{&.fui-b{y}}`}, {".fui-b\n{y}\n.fui-a\n{x}", ".fui-a\n{x}"},
		{`.fui-a{background:url(/}.fui-b{);color:red}`, `.fui-a{background:url(/}.fui-b{);color:red}`},
		{`.fui-a{background:url(/*x);color:red}.fui-b{y}`, `.fui-a{background:url(/*x);color:red}`},
		{`@layer a{.fui-b{y}}@layer b{.fui-a{x}}`, `@layer a{}@layer b{.fui-a{x}}`},
	} {
		got, ok := pruneCSS(tc.in, has)
		wantCond(t, ok && got == tc.want, fmt.Sprintf("pruneCSS(%q) = %q, %v; want %q", tc.in, got, ok, tc.want))
	}
	for _, bad := range []string{`.fui-a{x`, `.fui-a{x}}`, `{x}`} {
		_, ok := pruneCSS(bad, has)
		wantEqual(t, ok, false, bad)
	}
}

func TestDroppableClassesReadsEverySelector(t *testing.T) {
	wantEqual(t, strings.Join(droppableClasses(`.fui-a,.fui-b{x}.fui-c .fui-d,.fui-e{y}.other,.fui-f{z}`), " "), "fui-a fui-b fui-c fui-d fui-e", "droppableClasses")
}

func TestCSSPrunePlanMatchesPruneCSSWithoutReparsing(t *testing.T) {
	plan := compileCSSPrunePlan(`@layer base{}@layer ui{.fui-a{color:red}.fui-a.fui-b,.fui-c{color:blue}.plain,.fui-d{color:green}@media (min-width:40rem){.fui-b{display:flex}.fui-e{display:none}}}`)
	mustCond(t, plan != nil, "compileCSSPrunePlan returned nil")
	idx, _ := buildDroppableIndex(plan.droppable, nil)
	for _, tc := range []struct {
		active []string
		want   string
	}{
		{nil, `@layer base{}@layer ui{.plain,.fui-d{color:green}}`},
		{[]string{"fui-a"}, `@layer base{}@layer ui{.fui-a{color:red}.plain,.fui-d{color:green}}`},
		{[]string{"fui-a", "fui-b"}, `@layer base{}@layer ui{.fui-a{color:red}.fui-a.fui-b,.fui-c{color:blue}.plain,.fui-d{color:green}@media (min-width:40rem){.fui-b{display:flex}}}`},
		{[]string{"fui-c"}, `@layer base{}@layer ui{.fui-a.fui-b,.fui-c{color:blue}.plain,.fui-d{color:green}}`},
		{[]string{"fui-b", "fui-e"}, `@layer base{}@layer ui{.plain,.fui-d{color:green}@media (min-width:40rem){.fui-b{display:flex}.fui-e{display:none}}}`},
	} {
		present := bytes.Repeat([]byte{'0'}, len(plan.droppable))
		for _, c := range tc.active {
			if pos, ok := idx[c]; ok {
				present[pos] = '1'
			}
		}
		wantEqual(t, plan.prune(present), tc.want, fmt.Sprintf("active=%v", tc.active))
	}
}

func TestClassTokens(t *testing.T) {
	got := classTokens(`<p class="fui-a fui-a--x"><template><i class="fui-t"></i></template><b data-k="{fui-j}">`, nil)
	for _, w := range []string{"fui-a", "fui-a--x", "fui-t", "fui-j"} {
		_, ok := got[w]
		wantCond(t, ok, "missed "+w)
	}
	wantEqual(t, len(got), 4, "classTokens count")
}

func TestFirstPaintSubsetInlinesWhatThePageUses(t *testing.T) {
	registry.IsolateForTest(t)
	s := heavySubsetStyle(t, "fui-sub-used", "fui-sub-other")
	ds := newClassPageHost(s, "fui-sub-used")
	w := servePage(t, ds, "/")
	body := w.Body.String()
	m := mustMatch(t, subsetBundleRe, body, "subset bundle")
	wantEqual(t, m[1], s.Name(), "data-cui-bundle")
	wantContains(t, m[3], ".fui-sub-used")
	wantAbsent(t, m[3], "fui-unused-", ".fui-sub-other")
	wantHeaderContains(t, w, "Content-Security-Policy", cspHash(m[3]))
	wantCond(t, inlineAppRe.MatchString(body), "app.css not inlined beside subset")
	href := html.UnescapeString(m[2])
	wantContains(t, linkedPageBody(t, newClassPageHost(s, "fui-sub-used"), "/"), `href="`+href+`"`)
	wantContains(t, getOK(t, ds, href), ".fui-sub-other", "fui-unused-")
}

func TestFirstPaintSubsetOverBudgetLinks(t *testing.T) {
	registry.IsolateForTest(t)
	s := heavySubsetStyle(t)
	ds := newClassPageHost(s, unusedClasses(2000)...)
	servePage(t, ds, "/")
	body := servePage(t, ds, "/").Body.String()
	_, blk := onlyCachedBundle(t, &ds.firstPaint.blocks().subsets)
	wantCond(t, !blk.ok && blk.tagHTML == "" && len(blk.tagFlate) == 0 && blk.body == "", "expected empty negative subset cache")
	mustCond(t, !subsetBundleRe.MatchString(body) && !inlineAppRe.MatchString(body), "over-budget subset inlined")
	wantContains(t, body, `rel="stylesheet" href="/__gofastr/comp/`+s.Name()+`.css?v=`)
}

func TestFirstPaintInvalidSubset(t *testing.T) {
	out := (&UIHost{}).buildSubsetBlock(bundleBlock{prunePlan: &cssPrunePlan{roots: []cssRuleNode{{alwaysKeep: true, raw: "</style>"}}}, fullURL: "/full.css"}, nil)
	mustCond(t, !out.ok && out.tagHTML == "" && out.href == "", "unsafe subset must leave empty entry")
}

func TestFirstPaintSubsetLinksAppWhenCombinedHeadExceedsBudget(t *testing.T) {
	registry.IsolateForTest(t)
	s := heavySubsetStyle(t)
	ds := newClassPageHost(s, unusedClasses(1050)...)
	w := servePage(t, ds, "/")
	body := w.Body.String()
	m, scheme := mustMatch(t, subsetBundleRe, body, "subset"), mustMatch(t, inlineSchemeRe, body, "scheme")
	mustCond(t, gzipLen(m[3])+gzipLen(scheme[1]) <= firstPaintBudget, "subset+scheme exceeds budget")
	appBlk, _ := ds.appCSSBlock()
	mustCond(t, gzipLen(scheme[1], m[3], appBlk.body) > firstPaintBudget, "fixture must cross combined budget")
	mustCond(t, !inlineAppRe.MatchString(body), "app.css must stay linked")
	wantContains(t, body, `id="cui-app-css"`, `href="/__gofastr/app.css?v=`)
	policy := w.Header().Get("Content-Security-Policy")
	wantAbsent(t, policy, appBlk.hash)
	wantContains(t, policy, cspHash(m[3]), cspHash(scheme[1]))
}

func TestFirstPaintFittingBundleShipsWhole(t *testing.T) {
	registry.IsolateForTest(t)
	name := uniqueName("fp-whole")
	s := registry.RegisterStyle(name, func(th style.Theme) string {
		return style.NewComponentSheet(name, th).Rule(".fui-whole-a").Set("color", "red").End().Rule(".fui-whole-b").Set("color", "blue").End().MustBuild()
	})
	body := servePage(t, newClassPageHost(s, "fui-whole-a"), "/").Body.String()
	m := mustMatch(t, inlineBundleRe, body, "whole inline bundle")
	mustCond(t, !subsetBundleRe.MatchString(body), "fitting bundle produced subset")
	wantContains(t, m[2], ".fui-whole-b")
}

func TestFirstPaintSubsetKeepsLateClasses(t *testing.T) {
	registry.IsolateForTest(t)
	registry.RegisterBehavior("fp-sub-beh", `el.classList.add('fui-sub-beh')`, registry.Markers("[data-fp-sub-beh]"))
	s := heavySubsetStyle(t, "fui-sub-used", "fui-sub-widget", "fui-sub-beh")
	p, ok := newClassPageHost(s, "fui-sub-used").planFirstPaint([]string{s.Name()}, `<p class="fui-sub-used" data-cui-comp="`+s.Name()+`"></p>`, `<div class="fui-sub-widget"></div>`)
	mustCond(t, ok && p.comp != nil && p.comp.href != "", "no subset planned")
	wantContains(t, p.comp.body, ".fui-sub-used", ".fui-sub-widget", ".fui-sub-beh")
}

func TestFirstPaintSubsetSeesWidgetChrome(t *testing.T) {
	registry.IsolateForTest(t)
	widget.MountBuilder(router.New(), widget.New("fp-sub-dialog").Mount(widget.Center).Hidden().DeepLink("modal", "fp-sub").Slot("body", htmlComp(`<p class="fui-sub-widget">w</p>`)))
	s := heavySubsetStyle(t, "fui-sub-used", "fui-sub-widget")
	body := servePage(t, newClassPageHost(s, "fui-sub-used"), "/?modal=fp-sub").Body.String()
	wantContains(t, body, `class="fui-sub-widget"`)
	wantContains(t, mustMatch(t, subsetBundleRe, body, "subset bundle")[3], ".fui-sub-widget")
}

// --- Sheet shortening & fallback stripping ---

func TestJoinKitLayers(t *testing.T) {
	const head = "@layer gofastr-reset,gofastr-kit,gofastr-app;@layer gofastr-kit{"
	for _, c := range []struct {
		name, want string
		sheets     []string
	}{
		{"a run of kit sheets", head + "a{b:c}d{e:f}}", []string{head + "a{b:c}}", head + "d{e:f}}"}},
		{"an owned sheet keeps its place", head + "a{b:c}}\nx{y:z}\n" + head + "d{e:f}}", []string{head + "a{b:c}}", "x{y:z}", head + "d{e:f}}"}},
		{"a sheet with a brace too many", head + "a{b:c}}\n" + head + "d{e:f}}}\n" + head + "g{h:i}}", []string{head + "a{b:c}}", head + "d{e:f}}}", head + "g{h:i}}"}},
		{"a sheet that ends in a selector", head + "a{b:c}x}\n" + head + "d{e:f}}", []string{head + "a{b:c}x}", head + "d{e:f}}"}},
		{"a brace in a string", head + `a{content:"}"}d{e:f}}`, []string{head + `a{content:"}"}}`, head + "d{e:f}}"}},
	} {
		wantEqual(t, joinKitLayers(c.sheets), c.want, c.name)
	}
}

func TestDropFallbacks(t *testing.T) {
	has := map[string]bool{"set": true, "too": true}
	for in, want := range map[string]string{
		"a{b:var(--set,4px)}": "a{b:var(--set)}", "a{b:var(--unset,4px)}": "a{b:var(--unset,4px)}",
		"a{b:var(--unset,var(--set,4px))}": "a{b:var(--unset,var(--set))}", "a{--b:var(--set,var(--b,var(--too,4px)))}": "a{--b:var(--set,var(--b,var(--too)))}",
		"a{b:var(--set,calc(1px + var(--too,2px)))c}": "a{b:var(--set,calc(1px + var(--too)))c}", `a{b:var(--set,")")c}`: "a{b:var(--set)c}",
		`a{content:"var(--set,4px)"}`: `a{content:"var(--set,4px)"}`, `.a\"b{c:"var(--set,4px)"}`: `.a\"b{c:"var(--set,4px)"}`,
		"a{b:var(--set,VAR(--b))}": "a{b:var(--set,VAR(--b))}", "a{b:var(--set,env())}": "a{b:var(--set,env())}",
		"a{b:var(--set,!)}": "a{b:var(--set,!)}", "a{b:var(--set,;)}": "a{b:var(--set,;)}",
		"a{b:url(var(--set,4px))}": "a{b:url(var(--set,4px))}", "a{b:my-var(--set,4px)}": "a{b:my-var(--set,4px)}",
		"a{b:var(--set-2,4px) var(--set)}": "a{b:var(--set-2,4px) var(--set)}", "a{b:var(--set,4px": "a{b:var(--set,4px",
	} {
		wantEqual(t, dropFallbacks(in, has), want, in)
	}
}

func TestShortenSheetsLeavesReadableCSS(t *testing.T) {
	sheets, tokens := []string{"a { b: var(--set, 4px); }", "c { d: e; }"}, map[string]bool{"set": true}
	wantEqual(t, shortenSheets(sheets, tokens, false), sheets[0]+"\n"+sheets[1], "unminified")
	wantAbsent(t, shortenSheets(sheets, tokens, true), "4px")
}

func TestMarkUnsure(t *testing.T) {
	for value, want := range map[string]bool{
		"4px": false, `"a;b",serif`: false, "cubic-bezier(0.4,0,1,1)": false, "rgb(0 0 0 / 50%)": false,
		"": true, " ": true, "initial": true, "INHERIT": true, "unset!important": true, "revert-layer": true,
		"var(--b)": true, "0 0 var(--b,1px)": true, `";" var(--b)`: true, "url(a;b) var(--b)": true,
		"red !x": true, "/**/initial": true, "1 /*;*/ var(--b)": true, `\} var(--b)`: true,
		"[a;b] var(--b)": true, "{a:b;c:d} var(--b)": true, "[a;b]": false,
		`\69nitial`: true, `\69 nitial`: true, "\\69\r\nnitial": true, `\000069nitial`: true, `v\61r(--b)`: true, `"\69nitial"`: false,
		"calc(1px + env(b))": true, "attr(b)": true, "if(b)": true, "--fn(1)": true,
	} {
		for _, css := range []string{"x{--a:" + value + "}", "x{--a : " + value + ";c:d}", "y{e:var(--a,f)}x{--a:1;--a:" + value + "}"} {
			got := map[string]bool{}
			markUnsure(css, got)
			wantEqual(t, got["a"], want, css)
		}
	}
}

func TestPlainTokensNeedCSSThatReadsOneWay(t *testing.T) {
	registry.IsolateForTest(t)
	th := style.DefaultTheme()
	for css, want := range map[string]bool{
		"x{y:z}": true, `.a\[b\]{c:url(d;e) "(" '\'' /*(*/}`: true, `x{y:"a\` + "\n" + `b"}`: true, "x{y:url( 'a b' )}": true,
		"x{y:rgb(0 0 0}": false, "x{y:Inter)}": false, "x}": false, "x{y:calc(]}": false, "x{y:([)]}": false, "x{": false,
		`x{y:"a}`: false, "x{y:'a\nb'}": false, `x{y:z\;a:b}`: false, `x{y:z\`: false, "x{}/*": false,
		"x{y:url(a b)}": false, "x{y:url(a(b)}": false, `x{y:url(a"b)}`: false, "x{y:url(a": false,
	} {
		wantEqual(t, plainTokens(th, css)["spacing-md"], want, css)
	}
	registry.RegisterStyle("fp-short-open", func(style.Theme) string { return ".o{a:calc(1px;b:c}" }, registry.WithUnlayeredCSS())
	wantEqual(t, len(plainTokens(th, "x{y:z}")), 0, "tokens with unclosed bracket")
}

func TestMarkUnsureReadsEscapedNames(t *testing.T) {
	for _, name := range []string{`--spacing\-md`, `\--spacing-md`, `--\73pacing-md`, `--\73 pacing-md`, "--spacing-md/**/"} {
		got := map[string]bool{}
		markUnsure(`.w-1\/2,.a\:b{c:"\\"}x{`+name+`:initial}`, got)
		wantEqual(t, got["spacing-md"], true, name)
	}
	for in, css := range map[string]string{
		"an @property rule": `@property --spacing-md{syntax:"*";inherits:false}`, "@keyframes": "@keyframes k{0%{a:b}to{--spacing-md:9px}}",
		"a quoted name": `@keyframes "{\"{" /*{*/ {to{--spacing-md:9px}}`, "a name in '": `@keyframes '{"{' {to{--spacing-md:9px}}`,
		"prefixed @KEYFRAMES": "@-webkit-KEYFRAMES k {to{--spacing-md/**/ :9px}}",
	} {
		got := map[string]bool{}
		markUnsure("x{--spacing-sm:1px}"+css+"y{--spacing-lg:1px;a:var(--spacing-xl)}", got)
		wantCond(t, maps.Equal(got, map[string]bool{"spacing-md": true}), in)
	}
}

func TestInlineSheetsKeepTheFallbacksTheyNeed(t *testing.T) {
	if !minify.Enabled() {
		t.Skip("inline block shortened only when CSS is minified")
	}
	registry.IsolateForTest(t)
	kit := registry.RegisterStyle("fp-short-kit", func(style.Theme) string {
		return `.k { a: var(--spacing-md, 1px); b: var(--spacing-xl, 2px); c: var(--color-info, red); d: var(--color-accent, blue); e: var(--spacing-lg, 3px); f: var(--ui-mine, 4px); g: var(--color-surface, tan); h: var(--spacing-sm, 5px); i: var(--spacing-xs, 6px); }`
	})
	owned := registry.RegisterStyle("fp-short-owned", func(style.Theme) string { return `.o { --spacing-lg: initial; }` }, registry.WithUnlayeredCSS())
	registry.RegisterStyle("fp-short-later", func(style.Theme) string { return `.l { --spacing-xs: initial; }` }, registry.WithUnlayeredCSS())
	ds := newTestUIHostForMany(kit, owned)
	th := style.DefaultTheme()
	th.Colors.Info, th.Colors.Accent.Value, th.DarkColors = style.Color{}, "var(--brand)", map[string]string{"surface": "var(--brand-dark)"}
	ds.App.Theme = &th
	ds.customCSS += "\n.x { --spacing-xl: initial; } .y { --spacing-sm: var(--mine); }"
	wantContains(t, mustMatch(t, inlineBundleRe, servePage(t, ds, "/").Body.String(), "inline bundle")[2],
		".k{a:var(--spacing-md);b:var(--spacing-xl,2px);c:var(--color-info,red);d:var(--color-accent,blue);e:var(--spacing-lg,3px);f:var(--ui-mine,4px);g:var(--color-surface,tan);h:var(--spacing-sm,5px);i:var(--spacing-xs,6px)}")
	wantContains(t, kit.Entry().ServedCSSFor(th), "a:var(--spacing-md,1px)")
}

// --- First-paint benchmarks ---

type paintPage struct {
	names  []string
	markup string
}

func kitPages(ds *UIHost, n int) []paintPage {
	th, h := ds.activeThemeHash()
	all := registry.All()
	slices.SortFunc(all, func(a, b *registry.Entry) int { return strings.Compare(a.Name, b.Name) })
	r, pages := randv2.New(randv2.NewPCG(1, 2)), make([]paintPage, n)
	for i := range pages {
		var markup strings.Builder
		picked := r.Perm(len(all))[:min(len(all), 12+r.IntN(29))]
		slices.Sort(picked)
		for _, at := range picked {
			pages[i].names = append(pages[i].names, all[at].Name)
			for _, m := range benchClassRe.FindAllStringSubmatch(all[at].ServedCSSForHash(th, h), -1) {
				if r.IntN(3) == 0 {
					fmt.Fprintf(&markup, `<i class="%s"></i>`, m[1])
				}
			}
		}
		pages[i].markup = markup.String()
	}
	return pages
}

func liveHeapMiB() float64 {
	runtime.GC()
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return float64(m.HeapAlloc) / (1 << 20)
}

func newPaintBenchHost(b *testing.B, cfg FirstPaintCacheConfig) *UIHost {
	b.Helper()
	ds := sweepPageExportHost()
	WithFirstPaintCache(cfg)(ds)
	if _, ok := ds.appCSSBlock(); !ok {
		b.Fatal("no app.css block")
	}
	ds.behaviorClassTokens()
	return ds
}

func BenchmarkFirstPaintCold(b *testing.B) {
	ds := newPaintBenchHost(b, FirstPaintCacheConfig{Mode: FirstPaintCacheOff})
	pages, i := kitPages(ds, 256), 0
	for b.Loop() {
		p := &pages[i%len(pages)]
		ds.planFirstPaint(p.names, p.markup)
		i++
	}
}

func BenchmarkFirstPaintWarm(b *testing.B) {
	for _, n := range []int{32, 256} {
		for _, tc := range []struct {
			name string
			cfg  FirstPaintCacheConfig
		}{{"default", FirstPaintCacheConfig{}}, {"max=4MiB", FirstPaintCacheConfig{MaxBytes: 4 << 20}}, {"max=none", FirstPaintCacheConfig{MaxBytes: math.MaxInt64}}} {
			b.Run(fmt.Sprintf("pages=%d/%s", n, tc.name), func(b *testing.B) { benchWarmPages(b, tc.cfg, n) })
		}
	}
}

func benchWarmPages(b *testing.B, cfg FirstPaintCacheConfig, n int) {
	ds := newPaintBenchHost(b, cfg)
	pages, z := kitPages(ds, n), randv2.NewZipf(randv2.New(randv2.NewPCG(3, 4)), 1.2, 4, uint64(n-1))
	draw := func() { p := &pages[z.Uint64()]; ds.planFirstPaint(p.names, p.markup) }
	for range 4 * n {
		draw()
	}
	for b.Loop() {
		draw()
	}
	store := ds.firstPaint.blocks()
	counted, held, entries := float64(store.bytes)/(1<<20), liveHeapMiB(), len(store.full.entries)+len(store.subsets.entries)
	store.full, store.subsets = paintIndex{}, paintIndex{}
	b.ReportMetric(held-liveHeapMiB(), "heap-MiB")
	b.ReportMetric(counted, "counted-MiB")
	b.ReportMetric(float64(entries), "entries")
	runtime.KeepAlive(pages)
}
