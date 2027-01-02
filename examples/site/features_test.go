package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/cdproto/cdp"
	cdplog "github.com/chromedp/cdproto/log"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"

	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/docs"
	"github.com/DonaldMurillo/gofastr/framework/gallery"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/DonaldMurillo/gofastr/internal/clientip"
)

// ── Home & tour ──────────────────────────────────────────────────────────

func TestHomeMarkupUsesOnlyKitClasses(t *testing.T) {
	out := string((&HomeScreen{}).Render()) + string(tourDemo((&TourScreen{}).Render())) + string(tourDemo((&TourScreen{showLayout: true}).Render()))
	for _, m := range regexp.MustCompile(`class="([^"]*)"`).FindAllStringSubmatch(out, -1) {
		for _, c := range strings.Fields(m[1]) {
			if !strings.HasPrefix(c, "fui-") && !strings.HasPrefix(c, "is-") && !strings.HasPrefix(c, "tk-") {
				t.Errorf("home markup carries non-kit class %q", c)
			}
		}
	}
	mustNotContain(t, "home markup", out, `style="`)
}

func TestHomeKeepsCopyAndLinks(t *testing.T) {
	out := body(t, "/")
	if got := strings.Count(between(out, "<body", "</body>"), "fui-code-block--scroll"); got != 3 {
		t.Errorf("want 3 scrolling example bodies, got %d", got)
	}
	mustContain(t, "/", out,
		">Full-stack web apps in Go</h1>", "one developer working with coding agents", "No separate frontend build",
		"Get started", `href="/get-started"`, "Why GoFastr?", `href="/philosophy"`,
		"A tour of GoFastr", fmt.Sprintf("Browse %d components", len(gallery.Catalog)),
		"Progressive hydration", "runtime tree shaking", "Shared layouts", "delta navigation", measuredRuntimeGz(),
		"A shared layout keeps surrounding controls mounted while navigation swaps only the screen inside tree.Primary().",
		"NewLayout", "layout.go", "watch the counter keep its value",
		"Working with agents", "gofastr dev", "gofastr verify", "Core Web Vitals", "gofastr.settings.yml", `href="/docs/contracts"`, `href="/philosophy/llm.md"`,
		`href="/tour/counter/#tour-navigation"`, "Try the shared layout demo →", "Read layouts guide →", `src="/flight.svg"`,
		"core", "framework", "full-stack", "go install github.com/DonaldMurillo/gofastr/cmd/gofastr@")
	mustNotContain(t, "/", out, "Meridian", "meridian.local", "Built with GoFastr.", "Numbers you can check.", `href="/docs/states"`, "fui-counter")
}

func TestHomeLinksToGuides(t *testing.T) {
	app := newTestApp(t)
	home := appBody(t, app, "/")
	for _, l := range []struct{ path, label string }{
		{"/components/", fmt.Sprintf("Browse %d components →", len(gallery.Catalog))},
		{"/docs/browser-runtime", "runtime tree shaking"}, {"/docs/layouts", "Read layouts guide →"},
		{"/tour/counter/#tour-navigation", "Try the shared layout demo →"},
		{"/docs/building-with-agents", "Working with coding agents →"}, {"/get-started", "Build your first app →"},
	} {
		if !regexp.MustCompile(`<a\b[^>]*href="` + regexp.QuoteMeta(l.path) + `"[^>]*>` + regexp.QuoteMeta(l.label) + `</a>`).MatchString(home) {
			t.Errorf("home missing %q link to %s", l.label, l.path)
		}
		appBody(t, app, strings.TrimSuffix(l.path, "#tour-navigation"))
	}
}

func TestHomeLLMMDCarriesHomepage(t *testing.T) {
	mustContain(t, "/llm.md", body(t, "/llm.md"),
		homeTitle, "one developer working with coding agents", "go install github.com/DonaldMurillo/gofastr/cmd/gofastr@",
		"/philosophy", "/get-started", "/components/", "Progressive hydration", "Shared layouts", "/tour/counter/", "Working with agents")
}

func TestTourPagesShareTheCounter(t *testing.T) {
	app := newTestApp(t)
	for path, sample := range map[string]string{tourCounterPath: "SignalName", tourLayoutPath: "NewLayout"} {
		mustContain(t, path, appBody(t, app, path), "fui-counter", sample, `href="/"`, `href="/tour/counter/#tour-navigation"`, `href="/tour/layout/#tour-navigation"`, `href="/docs/layouts"`)
	}
}

func deltaNav(site *router.Router, from, to string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, to, nil)
	req.Host = "localhost:8083"
	req.Header.Set("X-Gofastr-Navigate", "1")
	req.Header.Set("X-Gofastr-From", from)
	req.Header.Set("X-Gofastr-Fills", "2")
	rec := httptest.NewRecorder()
	site.ServeHTTP(rec, req)
	return rec
}

func TestHomeTourDelta(t *testing.T) {
	site := newTestApp(t).Router()
	for _, s := range []struct{ from, to, sample string }{{"/tour/counter/", "/tour/layout/", "NewLayout"}, {"/tour/layout/", "/tour/counter/", "SignalName"}} {
		rec := deltaNav(site, s.from, s.to)
		if rec.Code != http.StatusOK || rec.Header().Get("X-Gofastr-Partial") != "true" || rec.Header().Get("X-Gofastr-Swap") != "g:/tour/:tour" {
			t.Fatalf("%s → %s: %d swap=%q", s.from, s.to, rec.Code, rec.Header().Get("X-Gofastr-Swap"))
		}
		mustContain(t, s.to, rec.Body.String(), s.sample)
		mustNotContain(t, s.to, rec.Body.String(), "fui-counter", "Back to home")
	}
}

func TestHomeDeltaNavigationBetweenDocs(t *testing.T) {
	rec := deltaNav(newTestApp(t).Router(), "/docs/overview", "/components/datepicker")
	if rec.Code != http.StatusOK || rec.Header().Get("X-Gofastr-Partial") != "true" || !strings.Contains(rec.Body.String(), "data-hui-datepicker") {
		t.Fatal("expected partial navigation containing date picker")
	}
	if slot := rec.Header().Get("X-Gofastr-Swap"); slot != "g:/:docs" {
		t.Errorf("swap slot = %q, want g:/:docs", slot)
	}
}

func TestE2EHomeReadingOrder(t *testing.T) {
	skipShort(t)
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)
	for _, width := range []int64{1440, 390, 320} {
		mustDo(t, ctx, chromedp.EmulateViewport(width, 900), chromedp.Navigate(base+"/"), pageReady(), clickCSS(`#tour-dev summary`))
		layout := evalInto[struct{ Artwork, TitleFirst, ActionsFirst, ImportsFit bool }](t, ctx, `(() => {
			const b = s => document.querySelector(s).getBoundingClientRect(), img = document.querySelector('[aria-label="Hero"] img');
			const art = img.getBoundingClientRect(), title = b('h1'), act = b('[aria-label="Hero"] a[href="/get-started"]'), tour = b('#tour-html'), tabs = b('.fui-code-tabs__nav');
			const imports = [...document.querySelectorAll('.fui-code-tabs__panel pre .fui-code-block__line')].filter(l => l.textContent.includes('github.com/'));
			return {
				Artwork: img.naturalWidth > 0 && art.bottom <= title.top && (innerWidth > 390 || (art.left === 0 && art.right === innerWidth)),
				TitleFirst: title.bottom <= act.top && document.querySelectorAll('main h1').length === 1,
				ActionsFirst: act.bottom <= tour.top && tabs.top >= tour.bottom && tabs.width > 0,
				ImportsFit: imports.length > 0 && imports.every(l => l.scrollWidth <= l.clientWidth)
			};
		})()`)
		if !layout.Artwork || !layout.TitleFirst || !layout.ActionsFirst || (width == 1440 && !layout.ImportsFit) {
			t.Errorf("%dpx homepage: %+v", width, layout)
		}
	}
}

func TestE2EHomeTourPreservesCounter(t *testing.T) {
	skipShort(t)
	const kept = `window.tourCounter === document.querySelector('#tour-navigation .fui-counter') && window.tourCounter.querySelector('.fui-counter__value').textContent === '1'`
	ctx, _ := e2eVisitSize(t, 390, 844, "/tour/counter/",
		clickCSS(`#tour-navigation .fui-counter__inc`), waitFor(`document.querySelector('.fui-counter__value').textContent === '1'`),
		evalVoid(`window.tourCounter = document.querySelector('#tour-navigation .fui-counter')`),
		clickCSS(`a[href="/tour/layout/#tour-navigation"]`),
		waitFor(`location.pathname === '/tour/layout/' && document.querySelector('#tour-navigation pre')?.textContent.includes('NewLayout')`))
	forward := evalBool(t, ctx, kept)
	mustDo(t, ctx, evalVoid(`history.back()`), waitFor(`location.pathname === '/tour/counter/' && document.querySelector('#tour-navigation pre')?.textContent.includes('SignalName')`))
	if back := evalBool(t, ctx, kept); !forward || !back {
		t.Errorf("counter preserved: forward=%v back=%v", forward, back)
	}
}

func checkHomeRuntimeDemoAtWidth(t *testing.T, base string, width int64) {
	t.Helper()
	const reqs = `performance.getEntriesByType('resource').filter(e => e.name.includes('/runtime/headless-controls.js')).length`
	const top = `document.querySelector('[data-cui-open="home-slider"]').offsetTop`
	const heights = `(() => { const p = document.querySelector('dialog:modal .cui-panel'); return [p.openHeight, p.offsetHeight]; })()`
	ctx := siteBrowserCtx(t)
	mustDo(t, ctx, chromedp.EmulateViewport(width, 844), chromedp.Navigate(base+"/"), pageReady(),
		waitFor(`document.querySelector('[data-site-runtime-demo]')?.textContent === 'Not loaded'`))
	cold, before := evalInt(t, ctx, reqs), evalInt(t, ctx, top)
	mustDo(t, ctx,
		evalVoid(`document.addEventListener('fui:widget-open', ({detail: {root}}) => { const p = root.querySelector('.cui-panel'); if (p) p.openHeight = p.offsetHeight; })`),
		clickCSS(`[data-cui-open="home-slider"]`), waitFor(`document.querySelector('[data-site-runtime-demo]').textContent === 'Loaded'`),
		sendID("home-volume", kb.ArrowRight), waitFor(`document.querySelector('[data-hui-slider-output]')?.textContent === '41'`),
		waitFor(`!!document.querySelector('link[data-cui-style="ui-slider"]')?.sheet && !!document.querySelector('link[data-cui-style="home-slider"]')?.sheet`))
	slider, first := evalInto[[2]int](t, ctx, heights), evalInt(t, ctx, reqs)
	mustDo(t, ctx, chromedp.KeyEvent(kb.Escape), waitFor(`!document.querySelector('[data-cui-widget="home-slider"]')`))
	after := evalInt(t, ctx, top)
	mustDo(t, ctx,
		clickCSS(`[data-cui-open="home-stepper"]`), clickCSS(`[data-hui-number-input-increment]`),
		waitFor(`document.getElementById('home-quantity')?.value === '2' && document.querySelector('[data-site-runtime-demo]').textContent === 'Reused'`),
		waitFor(`!!document.querySelector('link[data-cui-style="ui-number-input"]')?.sheet && !!document.querySelector('link[data-cui-style="home-stepper"]')?.sheet`))
	stepper, second := evalInto[[2]int](t, ctx, heights), evalInt(t, ctx, reqs)
	if cold != 0 || first != 1 || second != 1 {
		t.Errorf("module requests: %d %d %d, want 0 1 1", cold, first, second)
	}
	if before != after {
		t.Errorf("trigger shifted %d -> %d", before, after)
	}
	for name, sz := range map[string][2]int{"slider": slider, "stepper": stepper} {
		if sz[0] == 0 || sz[0] != sz[1] {
			t.Errorf("%s panel opened at %dpx, settled at %dpx", name, sz[0], sz[1])
		}
	}
}

func TestE2EHomeRuntimeDemo(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base := siteE2EServer(t)
	for _, width := range []int64{320, 390} {
		t.Run(fmt.Sprint(width), func(t *testing.T) {
			checkHomeRuntimeDemoAtWidth(t, base, width)
		})
	}
}

// ── Plugins registry ─────────────────────────────────────────────────────

func TestPluginRegistryVendoredCopy(t *testing.T) {
	reg, err := parsePluginRegistry(pluginRegistryJSON)
	if err != nil || len(reg.Plugins) < 2 {
		t.Fatalf("vendored registry: err=%v plugins=%d", err, len(reg.Plugins))
	}
}

func findPluginRow(t *testing.T, rows []map[string]any, iso string) map[string]any {
	t.Helper()
	for _, r := range rows {
		if r["isolation"] == iso {
			return r
		}
	}
	t.Fatalf("no %s row", iso)
	return nil
}

func mutatePluginRegistryJSON(t *testing.T, edit func(map[string]any, []map[string]any)) []byte {
	t.Helper()
	var raw map[string]any
	if err := json.Unmarshal(pluginRegistryJSON, &raw); err != nil {
		t.Fatal(err)
	}
	rowsAny := raw["plugins"].([]any)
	rows := make([]map[string]any, len(rowsAny))
	for i, r := range rowsAny {
		rows[i] = r.(map[string]any)
	}
	edit(raw, rows)
	out, err := json.Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestPluginRegistryGuardsEachFail(t *testing.T) {
	for name, edit := range map[string]func(map[string]any, []map[string]any){
		"no release stamp":             func(raw map[string]any, _ []map[string]any) { delete(raw, "release") },
		"release stamp without commit": func(raw map[string]any, _ []map[string]any) { delete(raw["release"].(map[string]any), "commit") },
		"unknown top-level key":        func(raw map[string]any, _ []map[string]any) { raw["newKey"] = true },
		"unknown row key":              func(_ map[string]any, rows []map[string]any) { rows[0]["newKey"] = true },
		"registry version 2":           func(raw map[string]any, _ []map[string]any) { raw["registryVersion"] = "2" },
		"no plugins":                   func(raw map[string]any, _ []map[string]any) { raw["plugins"] = []any{} },
		"duplicate name":               func(_ map[string]any, rows []map[string]any) { rows[1]["name"] = rows[0]["name"] },
		"empty version":                func(_ map[string]any, rows []map[string]any) { rows[0]["version"] = "" },
		"unknown isolation":            func(_ map[string]any, rows []map[string]any) { rows[0]["isolation"] = "same-origin-frame" },
		"sandboxed row marked trusted": func(_ map[string]any, rows []map[string]any) {
			findPluginRow(t, rows, "sandbox-iframe-opaque")["trusted"] = true
		},
		"sandboxed row allows same-origin": func(_ map[string]any, rows []map[string]any) {
			r := findPluginRow(t, rows, "sandbox-iframe-opaque")
			sb, _ := r["sandbox"].([]any)
			r["sandbox"] = append(sb, "allow-same-origin")
		},
		"trusted row without trusted:true": func(_ map[string]any, rows []map[string]any) {
			delete(findPluginRow(t, rows, "trusted-host-page"), "trusted")
		},
		"trusted row with sandbox tokens": func(_ map[string]any, rows []map[string]any) {
			findPluginRow(t, rows, "trusted-host-page")["sandbox"] = []any{"allow-scripts"}
		},
		"row in a different module":       func(_ map[string]any, rows []map[string]any) { rows[1]["modulePath"] = "github.com/someone/else/x" },
		"release stamp without tag":       func(raw map[string]any, _ []map[string]any) { raw["release"].(map[string]any)["tag"] = "" },
		"release stamp without published": func(raw map[string]any, _ []map[string]any) { delete(raw["release"].(map[string]any), "published") },
		"release source over http": func(raw map[string]any, _ []map[string]any) {
			raw["release"].(map[string]any)["source"] = "http://github.com/x/y"
		},
		"empty name":            func(_ map[string]any, rows []map[string]any) { rows[0]["name"] = "" },
		"empty modulePath":      func(_ map[string]any, rows []map[string]any) { rows[0]["modulePath"] = "" },
		"empty description":     func(_ map[string]any, rows []map[string]any) { rows[0]["description"] = "" },
		"empty frameworkCompat": func(_ map[string]any, rows []map[string]any) { rows[0]["frameworkCompat"] = "" },
		"empty routePrefix":     func(_ map[string]any, rows []map[string]any) { rows[0]["routePrefix"] = "" },
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := parsePluginRegistry(mutatePluginRegistryJSON(t, edit)); err == nil {
				t.Errorf("parsed invalid copy: %s", name)
			}
		})
	}
	t.Run("trailing data", func(t *testing.T) {
		if _, err := parsePluginRegistry(append(append([]byte{}, pluginRegistryJSON...), []byte(" {}")...)); err == nil {
			t.Error("parsed trailing JSON")
		}
	})
}

func TestPluginsIndexListsEveryPlugin(t *testing.T) {
	reg, err := pluginReg()
	if err != nil {
		t.Fatal(err)
	}
	page := body(t, "/plugins")
	mustContain(t, "/plugins", page, reg.Release.Tag, `href="/docs/plugin-platform"`)
	for _, p := range reg.Plugins {
		mustContain(t, "/plugins", page, `href="/plugins/`+p.Name+`"`)
	}
}

func TestPluginPagesShowMountSnippet(t *testing.T) {
	reg, err := pluginReg()
	if err != nil {
		t.Fatal(err)
	}
	if paths := (&PluginScreen{}).StaticPaths(t.Context()); len(paths) != len(reg.Plugins) {
		t.Errorf("StaticPaths = %d, want %d", len(paths), len(reg.Plugins))
	}
	app := newTestApp(t)
	for _, p := range reg.Plugins {
		page := appBody(t, app, "/plugins/"+p.Name)
		mustContain(t, p.Name, page, p.ModulePath, "RegisterPlugin(", "go get "+pluginRootModule(p.ModulePath)+"@"+reg.Release.Tag, "pkg.go.dev/"+p.ModulePath)
		if p.Docs != "" {
			mustContain(t, p.Name, page, "/blob/"+reg.Release.Tag+"/"+p.Docs)
		}
	}
	if rec := appServe(app, http.MethodGet, "/plugins/not-a-plugin"); rec.Code != http.StatusNotFound {
		t.Errorf("/plugins/not-a-plugin: %d, want 404", rec.Code)
	}
}

func TestPluginSummaryCutsAtFirstSentence(t *testing.T) {
	for in, want := range map[string]string{
		"One sentence.": "One sentence.", "First sentence. Second sentence that goes on.": "First sentence.",
		strings.Repeat("word ", 50) + "end":             strings.TrimSpace(strings.Repeat("word ", 36)) + "…",
		"A v0.1.0 thing (see docs/x.md) with no period": "A v0.1.0 thing (see docs/x.md) with no period",
	} {
		if got := pluginSummary(in); got != want {
			t.Errorf("pluginSummary(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestTrustedPluginPageOmitsFrameRows(t *testing.T) {
	reg, err := pluginReg()
	if err != nil {
		t.Fatal(err)
	}
	app := newTestApp(t)
	for _, p := range reg.Plugins {
		page, framed := appBody(t, app, "/plugins/"+p.Name), p.Isolation != "trusted-host-page"
		for _, label := range []string{"CSP additions", "Sandbox tokens"} {
			if strings.Contains(page, label) != framed {
				t.Errorf("/plugins/%s: %q shown=%v want %v", p.Name, label, !framed, framed)
			}
		}
	}
}

// ── llms.txt tiers & export ──────────────────────────────────────────────

func corpusTopics(t *testing.T) []docs.Topic {
	t.Helper()
	topics, err := docs.List()
	if err != nil {
		t.Fatal(err)
	}
	out := slices.DeleteFunc(topics, func(tp docs.Topic) bool { return tp.Name == "README" })
	if len(out) == 0 {
		t.Fatal("embedded docs corpus is empty")
	}
	return out
}

func TestLLMsTxtIndexesEveryDoc(t *testing.T) {
	index := body(t, "/llms.txt")
	for _, tp := range corpusTopics(t) {
		mustContain(t, "/llms.txt", index, "(/docs/"+tp.Name+".md)")
	}
	mustContain(t, "/llms.txt", index, "(/llms-full.txt)")
}

func TestAgentDiscoveryDocuments(t *testing.T) {
	app := newTestApp(t)
	if _, err := app.Prepare(t.Context()); err != nil {
		t.Fatal(err)
	}
	get := func(path string) string {
		t.Helper()
		return appBody(t, app, path)
	}
	for _, path := range []string{"/.well-known/mcp.json", "/.well-known/mcp/server-card.json", "/.well-known/mcp/catalog.json"} {
		doc := get(path)
		mustContain(t, path, doc, `"https://gofastr.dev/mcp`)
		mustNotContain(t, path, doc, "http://")
	}

	var index struct{ Skills []framework.AgentSkillEntry }
	if err := json.Unmarshal([]byte(get("/.well-known/agent-skills/index.json")), &index); err != nil {
		t.Fatal(err)
	}
	if len(index.Skills) != 1 {
		t.Fatalf("got %d skills, want 1", len(index.Skills))
	}
	skill := index.Skills[0]
	artifact := get(strings.TrimPrefix(skill.URL, publicURL()))
	if got := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(artifact))); got != skill.Digest {
		t.Errorf("digest = %s, artifact hashes to %s", skill.Digest, got)
	}
	mustContain(t, "SKILL.md", artifact, "name: "+skill.Name+"\n", skill.Description)
	if skill.Name == "" || skill.Description == "" {
		t.Errorf("skill is missing its name or description: %+v", skill)
	}

	mustContain(t, "/llms.txt", get("/llms.txt"), "## When to use\n", "## CLI\n", installCommand(), publicURL()+"/mcp ")

	home := get("/")
	mustContain(t, "home JSON-LD", home, `<script type="application/ld+json">`, `"@type":"SoftwareApplication"`, `"@type":"WebSite"`, `"codeRepository":"https://github.com/DonaldMurillo/gofastr"`)
	mustContain(t, "home ARD/RSL head links", home,
		`<link rel="ai-catalog" type="application/ai-catalog+json" href="/.well-known/ai-catalog.json">`,
		`<link rel="ard" type="application/ai-catalog+json" href="/.well-known/ard.json">`,
		`<link rel="license" type="application/rsl+xml" href="/license.xml">`)
	mustNotContain(t, "docs JSON-LD", get("/get-started"), `"@type":"SoftwareApplication"`)

	homeRec := appServe(app, http.MethodGet, "/")
	mustContain(t, "home Link header", homeRec.Header().Get("Link"),
		`<`+publicURL()+`/.well-known/ai-catalog.json>; rel="ai-catalog"; type="application/ai-catalog+json"`,
		`<`+publicURL()+`/.well-known/ard.json>; rel="ard"; type="application/ai-catalog+json"`,
		`<`+publicURL()+`/license.xml>; rel="license"; type="application/rsl+xml"`)
	mustContain(t, "robots.txt Agentmap & License", get("/robots.txt"),
		"Agentmap: "+publicURL()+"/.well-known/ai-catalog.json",
		"License: "+publicURL()+"/license.xml")

	catRec := appServe(app, http.MethodGet, "/.well-known/ai-catalog.json")
	ardRec := appServe(app, http.MethodGet, "/.well-known/ard.json")
	if catRec.Code != http.StatusOK || ardRec.Code != http.StatusOK {
		t.Fatalf("ARD status codes: ai-catalog=%d ard=%d", catRec.Code, ardRec.Code)
	}
	if catRec.Body.String() != ardRec.Body.String() {
		t.Error("ai-catalog.json and ard.json bodies differ")
	}
	if ct := catRec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/ai-catalog+json") {
		t.Errorf("ARD Content-Type = %q", ct)
	}
	if cors := catRec.Header().Get("Access-Control-Allow-Origin"); cors != "*" {
		t.Errorf("ARD CORS = %q, want *", cors)
	}
	var manifest struct {
		SpecVersion string `json:"specVersion"`
		Host        struct {
			DisplayName string `json:"displayName"`
		} `json:"host"`
		Entries []struct {
			Identifier            string   `json:"identifier"`
			Type                  string   `json:"type"`
			URL                   string   `json:"url"`
			Digest                string   `json:"digest"`
			RepresentativeQueries []string `json:"representativeQueries"`
		} `json:"entries"`
	}
	if err := json.Unmarshal(catRec.Body.Bytes(), &manifest); err != nil {
		t.Fatalf("decode ARD manifest: %v", err)
	}
	if manifest.SpecVersion != "1.0" || manifest.Host.DisplayName != "GoFastr" || len(manifest.Entries) != 5 {
		t.Fatalf("unexpected ARD manifest header/count: %+v", manifest)
	}
	pluginDigest := ""
	for _, e := range manifest.Entries {
		if !strings.HasPrefix(e.Identifier, "urn:air:gofastr.dev:") || e.Type == "" || e.URL == "" {
			t.Errorf("malformed ARD entry: %+v", e)
		}
		if n := len(e.RepresentativeQueries); n < 2 || n > 5 {
			t.Errorf("entry %s has %d representativeQueries, want 2..5", e.Identifier, n)
		}
		if e.Identifier == "urn:air:gofastr.dev:plugin/gofastr" {
			pluginDigest = e.Digest
		}
	}

	searchReq := httptest.NewRequest(http.MethodPost, "/ard/search", strings.NewReader(`{"query":{"text":"GoFastr documentation MCP"}}`))
	searchReq.Header.Set("Content-Type", "application/json")
	searchRec := httptest.NewRecorder()
	app.Router().ServeHTTP(searchRec, searchReq)
	if searchRec.Code != http.StatusOK {
		t.Fatalf("POST /ard/search: %d %s", searchRec.Code, searchRec.Body.String())
	}
	mustContain(t, "POST /ard/search", searchRec.Body.String(), `"urn:air:gofastr.dev:mcp/docs"`, `"score"`, `"source"`)

	exploreReq := httptest.NewRequest(http.MethodPost, "/ard/explore", strings.NewReader(`{"resultType":{"facets":[{"field":"type"}]}}`))
	exploreReq.Header.Set("Content-Type", "application/json")
	exploreRec := httptest.NewRecorder()
	app.Router().ServeHTTP(exploreRec, exploreReq)
	if exploreRec.Code != http.StatusOK {
		t.Fatalf("POST /ard/explore: %d %s", exploreRec.Code, exploreRec.Body.String())
	}
	mustContain(t, "POST /ard/explore", exploreRec.Body.String(), `"resultType"`, `"facets"`, `"application/mcp-server-card+json"`)

	agentsRec := appServe(app, http.MethodGet, "/ard/agents")
	if agentsRec.Code != http.StatusOK {
		t.Fatalf("GET /ard/agents: %d", agentsRec.Code)
	}
	mustContain(t, "GET /ard/agents", agentsRec.Body.String(), `"items"`, `"total": 5`)

	didRec := appServe(app, http.MethodGet, "/.well-known/did.json")
	if didRec.Code != http.StatusOK || !strings.HasPrefix(didRec.Header().Get("Content-Type"), "application/did+ld+json") {
		t.Fatalf("did.json: %d ct=%q", didRec.Code, didRec.Header().Get("Content-Type"))
	}
	mustContain(t, "did.json", didRec.Body.String(), `"did:web:gofastr.dev"`, `"AgenticResourceDiscovery"`)

	rslRec := appServe(app, http.MethodGet, "/license.xml")
	if rslRec.Code != http.StatusOK || !strings.HasPrefix(rslRec.Header().Get("Content-Type"), "application/rsl+xml") {
		t.Fatalf("license.xml: %d ct=%q", rslRec.Code, rslRec.Header().Get("Content-Type"))
	}
	mustContain(t, "license.xml", rslRec.Body.String(), `xmlns="https://rslstandard.org/rsl"`, `search ai-input`, `ai-train`)

	mustContain(t, "plugin.json", get("/plugin.json"), `"https://agent-plugins.org/schemas/1.1.0/plugin.schema.json"`, `"name": "gofastr"`)
	mustContain(t, "mcp.json", get("/mcp.json"), `"https://agent-plugins.org/schemas/1.1.0/mcp.schema.json"`, `"streamable-http"`, publicURL()+"/mcp")
	zipRec := appServe(app, http.MethodGet, agentPluginPath)
	if zipRec.Code != http.StatusOK || zipRec.Header().Get("Content-Type") != framework.ARDTypeAgentPluginsZip || zipRec.Body.Len() < 100 {
		t.Fatalf("agent plugin zip: %d ct=%q len=%d", zipRec.Code, zipRec.Header().Get("Content-Type"), zipRec.Body.Len())
	}
	wantDigest := fmt.Sprintf("sha256:%x", sha256.Sum256(zipRec.Body.Bytes()))
	if pluginDigest != wantDigest {
		t.Fatalf("ARD plugin/gofastr digest = %q, want %q", pluginDigest, wantDigest)
	}

	mustContain(t, "auth.md", get("/auth.md"), "public and read-only", publicURL()+"/mcp")
	mustContain(t, "api-catalog", get("/.well-known/api-catalog"), `"linkset"`, publicURL()+"/ard", publicURL()+"/ask")

	askRec := appServe(app, http.MethodGet, "/ask?query=entity")
	if askRec.Code != http.StatusOK {
		t.Fatalf("GET /ask: %d %s", askRec.Code, askRec.Body.String())
	}
	mustContain(t, "GET /ask", askRec.Body.String(), `"query_id"`, `"results"`, `"https://schema.org"`)

	mustContain(t, "home WebMCP script", home, `/__gofastr/webmcp.js`)
	webmcpDoc := get("/__gofastr/webmcp/tools.json")
	mustContain(t, "WebMCP tools", webmcpDoc, `"search_docs"`, `"list_agent_resources"`, `"/ask"`, `"/ard/agents"`)

	origOrigin := siteOrigin
	defer func() { siteOrigin = origOrigin }()
	siteOrigin = "https://example.com:8443"
	if got := ardConfig().Host.Identifier; got != "did:web:example.com%3A8443" {
		t.Errorf("ardConfig().Host.Identifier with port = %q, want did:web:example.com%%3A8443", got)
	}
	siteOrigin = "https://gofastr.dev:443"
	if got := ardConfig().Host.Identifier; got != "did:web:gofastr.dev" {
		t.Errorf("ardConfig().Host.Identifier with default 443 = %q, want did:web:gofastr.dev", got)
	}
}

func TestDocMarkdownRoutesServeRawDocs(t *testing.T) {
	app := newTestApp(t)
	for _, tp := range corpusTopics(t) {
		rec := appServe(app, http.MethodGet, "/docs/"+tp.Name+".md")
		if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/markdown") {
			t.Errorf("/docs/%s.md: %d ct=%q", tp.Name, rec.Code, rec.Header().Get("Content-Type"))
			continue
		}
		want, err := docs.Get(tp.Name)
		if err != nil {
			t.Fatal(err)
		}
		if rec.Body.String() != string(repoRelativeLinksToGitHub(want)) || strings.Contains(rec.Body.String(), "](../") {
			t.Errorf("/docs/%s.md markdown mismatch or leaked ../", tp.Name)
		}
	}
}

func assertFullTierLinks(t *testing.T, full string) {
	t.Helper()
	if n := strings.Count(full, "](../"); n != 0 {
		t.Errorf("llms-full.txt keeps %d ](../ links", n)
	}
	for _, m := range siblingDocLink.FindAllStringSubmatch(full, -1) {
		t.Errorf("llms-full.txt keeps bare sibling link %q", m[0])
	}
	mustNotContain(t, "llms-full.txt", full, "](/")
	mustContain(t, "llms-full.txt", full, "](docs/", "]("+repoBlobURL, "](headless/")
}

func TestLLMsFullTxtCarriesTheCorpus(t *testing.T) {
	full := body(t, "/llms-full.txt")
	for _, tp := range corpusTopics(t) {
		mustContain(t, "/llms-full.txt", full, "<!-- /docs/"+tp.Name+".md -->")
	}
	assertFullTierLinks(t, full)
}

func TestDocMarkdownUnknownTopic404(t *testing.T) {
	if rec := serve(t, http.MethodGet, "/docs/no-such-doc.md"); rec.Code != http.StatusNotFound {
		t.Errorf("got %d, want 404", rec.Code)
	}
}

func TestStaticExportWritesAgentFilesAndDetailPages(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := newTestApp(t).ExportStatic(context.Background(), dir, "/gofastr"); err != nil {
		t.Fatalf("ExportStatic: %v", err)
	}
	read := func(rel string) string {
		b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatalf("missing %s: %v", rel, err)
		}
		return string(b)
	}
	index := read("llms.txt")
	mustContain(t, "llms.txt", index, "(docs/get-started.md)", "(llms-full.txt)")
	mustNotContain(t, "llms.txt", index, "](/")
	full := read("llms-full.txt")
	if full != llmsFullText() {
		t.Error("exported llms-full.txt differs from served corpus")
	}
	assertFullTierLinks(t, full)
	cardRaw := read(".well-known/agent-card.json")
	var card map[string]any
	if err := json.Unmarshal([]byte(cardRaw), &card); err != nil {
		t.Errorf("agent-card.json: %v", err)
	}
	mustContain(t, "agent-card.json", cardRaw, `"GoFastr"`, `"https://gofastr.dev/gofastr/mcp"`)
	aiCatRaw := read(".well-known/ai-catalog.json")
	ardRaw := read(".well-known/ard.json")
	if aiCatRaw != ardRaw {
		t.Error("exported .well-known/ai-catalog.json and .well-known/ard.json differ")
	}
	mustContain(t, "ard.json", ardRaw, `"specVersion": "1.0"`, `"urn:air:gofastr.dev:mcp/docs"`, `"urn:air:gofastr.dev:plugin/gofastr"`, `"https://gofastr.dev/gofastr/.well-known/agent-plugins/gofastr.zip"`, `"urn:air:gofastr.dev:registry/gofastr"`, `"sha256:`)
	mustContain(t, "did.json", read(".well-known/did.json"), `"did:web:gofastr.dev"`, `"https://gofastr.dev/gofastr/mcp"`, `"https://gofastr.dev/gofastr/.well-known/ai-catalog.json"`)
	mustContain(t, "mcp server-card", read(".well-known/mcp/server-card.json"), `"https://gofastr.dev/gofastr/mcp"`)
	mustContain(t, "mcp manifest", read(".well-known/mcp.json"), `"https://gofastr.dev/gofastr/mcp"`)
	mustContain(t, "agent-skills index", read(".well-known/agent-skills/index.json"), `"gofastr-host"`, `"https://gofastr.dev/gofastr/.well-known/agent-skills/gofastr-host/SKILL.md"`)
	mustContain(t, "host SKILL.md", read(strings.TrimPrefix(hostSkillPath, "/")), "name: gofastr-host")
	mustContain(t, "license.xml", read("license.xml"), `xmlns="https://rslstandard.org/rsl"`, `url="/gofastr/"`, `https://gofastr.dev/gofastr/license`)
	mustContain(t, "plugin.json", read("plugin.json"), `"name": "gofastr"`, `"https://gofastr.dev/gofastr/"`)
	mustContain(t, "mcp.json", read("mcp.json"), `"streamable-http"`, `"https://gofastr.dev/gofastr/mcp"`)
	if len(read(strings.TrimPrefix(agentPluginPath, "/"))) < 100 {
		t.Error("exported agent plugin zip is unexpectedly small")
	}
	mustContain(t, "auth.md", read("auth.md"), "public and read-only")
	mustContain(t, "api-catalog", read(".well-known/api-catalog"), `"linkset"`)
	siblings := 0
	for _, tp := range corpusTopics(t) {
		want, err := docs.Get(tp.Name)
		if err != nil {
			t.Fatal(err)
		}
		got := read("docs/" + tp.Name + ".md")
		if n, site := strings.Count(got, "](../"), strings.Count(string(repoRelativeLinksToGitHub(want)), "](/"); n != site {
			t.Errorf("docs/%s.md has %d ../ links, want %d", tp.Name, n, site)
		}
		mustNotContain(t, "docs/"+tp.Name+".md", got, "](/")
		if string(exportedDocMarkdown(want)) != got {
			t.Errorf("exported docs/%s.md drifted", tp.Name)
		}
		siblings += len(siblingDocLink.FindAllString(got, -1))
	}
	if siblings == 0 {
		t.Error("no exported doc keeps a relative sibling .md link")
	}
	mustContain(t, "ui-headless.md", read("docs/ui-headless.md"), "](../headless/")
	mustContain(t, "ui-new-components.md", read("docs/ui-new-components.md"), "](https://github.com/DonaldMurillo/gofastr/blob/main/")
	if got := len((&CatalogItemScreen{}).StaticPaths(context.Background())); got != len(catalogItems) {
		t.Errorf("catalog StaticPaths = %d, want %d", got, len(catalogItems))
	}
	for _, it := range catalogItems {
		mustContain(t, it.ID, read("examples/catalog/"+it.ID+"/index.html"), it.Name)
	}
}

func TestRewriteOutsideFencesSkipsCodeBlocks(t *testing.T) {
	in := "See [Start](/get-started) and [Arch](../../../core-ui/ARCHITECTURE.md).\n\n```markdown\n[Example](/get-started) and [Repo](../../../core-ui/ARCHITECTURE.md)\n```\n\n~~~\n[Tilde](/#anchor)\n~~~\n\n    ```indented-not-a-fence\n\n```bad`info\nAfter [Home](/) and [Proto](//example.com/x).\n"
	mustContain(t, "exportedDocMarkdown", string(exportedDocMarkdown([]byte(in))),
		"[Start](../get-started)", "[Arch]("+repoBlobURL+"core-ui/ARCHITECTURE.md)", "[Example](/get-started)",
		"[Repo](../../../core-ui/ARCHITECTURE.md)", "[Tilde](/#anchor)", "[Home](../)", "[Proto](//example.com/x)")
	if got := string(rewriteRootRelativeLinks([]byte("[Home](/) [Start](/get-started) [Proto](//example.com/x)"), "", "./")); got != "[Home](./) [Start](get-started) [Proto](//example.com/x)" {
		t.Errorf("rewriteRootRelativeLinks root = %q", got)
	}
}

// ── Demo state & session store ───────────────────────────────────────────

func TestIsValidDemoID(t *testing.T) {
	for _, s := range []string{"0123456789abcdef0123456789abcdef", strings.Repeat("a", 32), strings.Repeat("0", 32)} {
		if !isValidDemoID(s) {
			t.Errorf("isValidDemoID(%q) = false", s)
		}
	}
	for _, s := range []string{"", "tooshort", strings.Repeat("a", 31), strings.Repeat("a", 33), strings.Repeat("A", 32), strings.Repeat("g", 32), strings.Repeat("x", 1<<20), "0123456789abcdef0123456789abcde "} {
		if isValidDemoID(s) {
			t.Errorf("isValidDemoID(len=%d) = true", len(s))
		}
	}
}

func TestReadDemoCookieRejectsOversized(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/__site/interactive/counter", nil)
	req.AddCookie(&http.Cookie{Name: demoCookieName, Value: strings.Repeat("a", 100000)})
	if got := readDemoCookie(req); got != "" {
		t.Fatalf("accepted oversized cookie len=%d", len(got))
	}
}

func TestSortableMoveDedupsCards(t *testing.T) {
	app := setupServer()
	moveReq := httptest.NewRequest(http.MethodPost, "/__site/sortable/move", strings.NewReader("container=todo&order=k1,k1,k1,k1,k1,k2&version=v1"))
	moveReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	moveRec := httptest.NewRecorder()
	app.Router().ServeHTTP(moveRec, moveReq)
	if moveRec.Code != http.StatusNoContent || moveRec.Result().Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("move: %d cc=%q", moveRec.Code, moveRec.Result().Header.Get("Cache-Control"))
	}
	var cookie *http.Cookie
	for _, c := range moveRec.Result().Cookies() {
		if c.Name == demoCookieName {
			cookie = c
		}
	}
	if cookie == nil {
		t.Fatal("missing site-demo cookie")
	}
	confReq := httptest.NewRequest(http.MethodGet, "/__site/sortable/conflict?container=todo", nil)
	confReq.AddCookie(cookie)
	confRec := httptest.NewRecorder()
	app.Router().ServeHTTP(confRec, confReq)
	if confRec.Code != http.StatusOK || confRec.Result().Header.Get("Cache-Control") != "no-store" || strings.Count(confRec.Body.String(), "data-hui-sort-key=") != 2 {
		t.Fatalf("conflict: %d cc=%q keys=%d", confRec.Code, confRec.Result().Header.Get("Cache-Control"), strings.Count(confRec.Body.String(), "data-hui-sort-key="))
	}
}

func TestComponentShowcaseRenderNonEmpty(t *testing.T) {
	for _, slug := range []string{"button", "sortablelist", "optimisticcreate", "optimisticdelete"} {
		i := slices.IndexFunc(componentCatalog, func(e componentEntry) bool { return e.Slug == slug })
		if i < 0 {
			t.Fatalf("catalog entry %q not found", slug)
		}
		if strings.TrimSpace(string((&ComponentShowcaseScreen{Entry: componentCatalog[i]}).Render())) == "" {
			t.Errorf("Render() for %q is empty", slug)
		}
	}
}

func TestDemoCookieSecureOnlyBehindListedProxy(t *testing.T) {
	for _, tc := range []struct {
		name    string
		trusted []string
		want    bool
	}{{"listed proxy", []string{"10.0.0.1"}, true}, {"no proxies", nil, false}, {"unlisted peer", []string{"10.0.0.2"}, false}} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/", nil)
			r.RemoteAddr = "10.0.0.1:443"
			r.Header.Set("X-Forwarded-Proto", "https")
			r = r.WithContext(clientip.WithTrusted(r.Context(), clientip.ParseProxies(tc.trusted)))
			rec := httptest.NewRecorder()
			setDemoCookie(rec, r, strings.Repeat("a", 32))
			if cs := rec.Result().Cookies(); len(cs) != 1 || cs[0].Secure != tc.want {
				t.Fatalf("cookies %v, want Secure=%v", cs, tc.want)
			}
		})
	}
}

func bareStore(max int, ttl time.Duration, now *time.Time) *demoSessionStore {
	s := newDemoSessionStoreBare(max, ttl)
	s.clock = func() time.Time { return *now }
	return s
}

func TestDemoStoreGetOrCreateSeedsOnce(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	s := bareStore(0, 0, &now)
	a, b := s.getOrCreate("k"), s.getOrCreate("k")
	if a != b || s.length() != 1 || len(a.kanban) == 0 || a.createNext != 4 {
		t.Fatalf("seed mismatch: same=%v len=%d kanban=%d next=%d", a == b, s.length(), len(a.kanban), a.createNext)
	}
}

func TestDemoStoreGetMissing(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	if _, ok := bareStore(0, 0, &now).get("nope"); ok {
		t.Fatal("get on absent key returned ok=true")
	}
}

func TestDemoStoreMaxEntriesEvictsLRU(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	s := bareStore(2, 0, &now)
	s.getOrCreate("a")
	s.getOrCreate("b")
	_, okA := s.get("a")
	s.getOrCreate("c")
	_, hasB := s.get("b")
	_, hasA := s.get("a")
	_, hasC := s.get("c")
	if !okA || s.length() != 2 || hasB || !hasA || !hasC {
		t.Fatalf("LRU eviction failed: len=%d a=%v b=%v c=%v", s.length(), hasA, hasB, hasC)
	}
}

func TestDemoStoreTTLExpiry(t *testing.T) {
	base := time.Unix(1_700_000_000, 0)
	now := base
	s := bareStore(0, time.Minute, &now)
	s.getOrCreate("a")
	now = base.Add(30 * time.Second)
	s.sweepExpired()
	if _, ok := s.get("a"); !ok {
		t.Fatal("expired early")
	}
	now = base.Add(30*time.Second + 2*time.Minute)
	s.sweepExpired()
	if _, ok := s.get("a"); ok || s.length() != 0 {
		t.Fatalf("survived TTL: len=%d", s.length())
	}
}

func TestDemoStoreTTLTouchKeepsAlive(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	s := bareStore(0, time.Minute, &now)
	s.getOrCreate("a")
	for i := range 10 {
		now = now.Add(30 * time.Second)
		if _, ok := s.get("a"); !ok {
			t.Fatalf("expired at step %d", i)
		}
		s.sweepExpired()
	}
}

func TestDemoStoreClear(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	s := bareStore(0, 0, &now)
	s.getOrCreate("a")
	s.getOrCreate("b")
	s.clear()
	if _, ok := s.get("a"); ok || s.length() != 0 {
		t.Fatalf("after clear: len=%d a=%v", s.length(), ok)
	}
}

func TestDemoStoreConcurrentSingleSession(t *testing.T) {
	s := newDemoSessionStore(100, 0)
	var mu sync.Mutex
	seen := map[*demoState]bool{}
	var wg sync.WaitGroup
	for range 50 {
		wg.Go(func() {
			for range 200 {
				p := s.getOrCreate("shared")
				mu.Lock()
				seen[p] = true
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if len(seen) != 1 {
		t.Fatalf("produced %d sessions, want 1", len(seen))
	}
}

// ── Form caps, demo validation & wizard ──────────────────────────────────

func postBody(app *framework.App, target, ct, payload string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, target, strings.NewReader(payload))
	req.Header.Set("Content-Type", ct)
	rec := httptest.NewRecorder()
	app.Router().ServeHTTP(rec, req)
	return rec
}

func checkDemoValidation(t *testing.T, target, bad, wantField, okBody string, okCode int, overBody string) {
	t.Helper()
	app := newTestApp(t)
	if rec := postBody(app, target, "application/json", bad); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), wantField) {
		t.Errorf("%s invalid = %d (%s), want 400 naming %q", target, rec.Code, rec.Body.String(), wantField)
	}
	if rec := postBody(app, target, "application/json", okBody); rec.Code != okCode {
		t.Errorf("%s valid = %d (%s), want %d", target, rec.Code, rec.Body.String(), okCode)
	}
	if rec := postBody(app, target, "application/json", overBody); rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("%s oversized = %d, want 413", target, rec.Code)
	}
}

func TestDemoFormBodiesCapped(t *testing.T) {
	app := newTestApp(t)
	big := strings.Repeat("x", 4<<20)
	if c := postBody(app, "/forms/wizard", "application/x-www-form-urlencoded", "wizard_action=next&_step=2&wd_name="+big).Code; c != http.StatusRequestEntityTooLarge {
		t.Errorf("4 MiB form = %d, want 413", c)
	}
	if c := postBody(app, "/forms/wizard", "application/json", `{"wd-name":"`+big+`"}`).Code; c != http.StatusRequestEntityTooLarge {
		t.Errorf("4 MiB JSON = %d, want 413", c)
	}
	if c := postBody(app, "/forms/wizard", "application/x-www-form-urlencoded", "wizard_action=next&_step=0&wd_name=abc").Code; c != http.StatusOK {
		t.Errorf("small form = %d, want 200", c)
	}
}

func TestDemoSubmitDecodesStrictly(t *testing.T) {
	app := newTestApp(t)
	for raw, want := range map[string]int{`{"message":"hello"}`: http.StatusOK, `{"message":"a","message":"b"}`: http.StatusBadRequest, `{"message":"a","Message":"b"}`: http.StatusBadRequest} {
		if c := postBody(app, "/__site/interactive/submit", "application/json", raw).Code; c != want {
			t.Errorf("%s = %d, want %d", raw, c, want)
		}
	}
}

func TestTextareaSummaryDemoValidation(t *testing.T) {
	checkDemoValidation(t, "/__site/textarea/summary", `{"incident_summary":"Too brief."}`, "incident_summary",
		`{"incident_summary":"Primary replica stalled for 4m and failed over cleanly."}`, http.StatusNoContent,
		`{"incident_summary":"`+strings.Repeat("x", 5<<10)+`"}`)
}

func TestSubdomainDemoValidation(t *testing.T) {
	app := newTestApp(t)
	for sub, want := range map[any]int{
		"acme-2": http.StatusOK, "123": http.StatusOK, 123: http.StatusBadRequest,
		"acme qe.#$%@": http.StatusBadRequest, "a.b": http.StatusBadRequest, "acme-": http.StatusBadRequest,
		"acme\n": http.StatusBadRequest, strings.Repeat("a", 64): http.StatusBadRequest,
	} {
		raw, _ := json.Marshal(map[string]any{"subdomain": sub})
		if rec := postBody(app, "/__site/inputgroup/subdomain", "application/json", string(raw)); rec.Code != want {
			t.Errorf("subdomain %#v = %d, want %d", sub, rec.Code, want)
		}
	}
}

func TestTextFieldDemoValidation(t *testing.T) {
	app := newTestApp(t)
	for _, tc := range []struct {
		slug, domain, field string
		want                int
	}{
		{"acme-ops", "app.example.com", "", http.StatusNoContent},
		{"12!@# ASDF^*()", "app.example.com", "workspace_slug", http.StatusBadRequest},
		{"acme-ops", "bad domain still bad", "custom_domain", http.StatusBadRequest},
		{"acme--ops", "app.example.com", "workspace_slug", http.StatusBadRequest},
		{"acme-ops", "app-.example.com", "custom_domain", http.StatusBadRequest},
	} {
		raw, _ := json.Marshal(map[string]string{"workspace_slug": tc.slug, "custom_domain": tc.domain})
		rec := postBody(app, "/__site/textfield/workspace", "application/json", string(raw))
		if rec.Code != tc.want || !strings.Contains(rec.Body.String(), tc.field) {
			t.Errorf("%q/%q = %d (%s), want %d naming %q", tc.slug, tc.domain, rec.Code, rec.Body.String(), tc.want, tc.field)
		}
	}
}

func TestPasswordCheckDemoValidation(t *testing.T) {
	checkDemoValidation(t, "/__site/password/check", `{"passphrase":"short"}`, "passphrase",
		`{"passphrase":"correct-horse-battery-staple"}`, http.StatusNoContent, `{"passphrase":"`+strings.Repeat("x", 5<<10)+`"}`)
}

func TestOneTimeCodeDemoVerify(t *testing.T) {
	app := newTestApp(t)
	if rec := postBody(app, "/__site/onetimecode/verify", "application/json", `{"code":"042819"}`); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "042819") {
		t.Errorf("valid code = %d (%s)", rec.Code, rec.Body.String())
	}
	checkDemoValidation(t, "/__site/onetimecode/verify", `{"code":"12ab56"}`, "code", `{"code":"042819"}`, http.StatusOK, `{"code":"`+strings.Repeat("0", 5<<10)+`"}`)
}

func TestNumberFieldSeatsDemoValidation(t *testing.T) {
	checkDemoValidation(t, "/__site/numberfield/seats", `{"max_seats":"75"}`, "max_seats",
		`{"max_seats":"25"}`, http.StatusNoContent, `{"max_seats":"`+strings.Repeat("9", 5<<10)+`"}`)
}

func TestCheckboxTermsDemoValidation(t *testing.T) {
	checkDemoValidation(t, "/__site/checkbox/terms", `{}`, "terms",
		`{"terms":"accepted"}`, http.StatusNoContent, `{"terms":"`+strings.Repeat("a", 5<<10)+`"}`)
}

func TestSwitchMFADemoValidation(t *testing.T) {
	checkDemoValidation(t, "/__site/switch/mfa", `{}`, "enforce_mfa",
		`{"enforce_mfa":"true"}`, http.StatusNoContent, `{"enforce_mfa":"`+strings.Repeat("t", 5<<10)+`"}`)
}

func TestSelectRegionDemoValidation(t *testing.T) {
	checkDemoValidation(t, "/__site/select/region", `{"guide-tz":"UTC","region":""}`, "region",
		`{"guide-tz":"UTC","region":"eu"}`, http.StatusNoContent, `{"region":"`+strings.Repeat("u", 5<<10)+`"}`)
}

func TestDatePickerSingleMonthDemo(t *testing.T) {
	mustContain(t, "single-month", body(t, "/__site/datepicker/single-month?single_month=2027-01"), "January 2027")
}

func TestFormProjectDemoValidation(t *testing.T) {
	app := newTestApp(t)
	if rec := postBody(app, "/__site/form/project", "application/json", `{"project_slug":"Bad Slug!","seat_limit":"0"}`); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "project_slug") || !strings.Contains(rec.Body.String(), "seat_limit") {
		t.Errorf("invalid project = %d (%s)", rec.Code, rec.Body.String())
	}
	checkDemoValidation(t, "/__site/form/project", `{"project_slug":"Bad Slug!","seat_limit":"0"}`, "project_slug",
		`{"project_slug":"meridian-web","seat_limit":"5"}`, http.StatusNoContent, `{"project_slug":"`+strings.Repeat("a", 5<<10)+`"}`)
}

func TestInputGroupGuideShowsItsPattern(t *testing.T) {
	if n := strings.Count(body(t, "/components/inputgroup"), "subdomainPattern"); n != 2 {
		t.Errorf("subdomainPattern count = %d, want 2", n)
	}
}

func TestWizardDemoValidatesBeforeAdvancing(t *testing.T) {
	app := newTestApp(t)
	post := func(raw string) string {
		rec := postBody(app, wizardDemoPath, "application/x-www-form-urlencoded", raw)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST %s = %d, want 200", raw, rec.Code)
		}
		return rec.Body.String()
	}
	b := post("wizard_action=next&_step=0")
	mustContain(t, "empty step1", b, "Personal info", "Your full name is required.", "Your email is required.", `data-hui-form-errors`, `id="wd-form-errors"`)
	mustNotContain(t, "empty step1", b, `id="wd-done"`)

	b = post("wizard_action=next&_step=0&wd-name=Ada+Lovelace&wd-email=not-an-email")
	mustContain(t, "bad email", b, "Personal info", "That email address does not look right.")
	mustNotContain(t, "bad email", b, `id="wd-done"`)

	b = post("wizard_action=next&_step=0&wd-name=Ada+Lovelace&wd-email=ada@example.com")
	mustContain(t, "valid step1", b, "Preferences")
	mustNotContain(t, "valid step1", b, "data-hui-form-errors")

	b = post("wizard_action=next&_step=2&wd-comments=ok")
	mustContain(t, "skip step1", b, "Personal info", "Your full name is required.", "Your email is required.")
	mustNotContain(t, "skip step1", b, `id="wd-done"`)

	b = post("wizard_action=next&_step=2&wd-name=Ada+Lovelace&wd-email=ada@example.com&wd-theme=dark&wd-comments=Looks+good")
	mustContain(t, "complete", b, `id="wd-done"`, "Ada Lovelace", "ada@example.com", "dark", "Looks good")
}

func TestWizardDemoNativePostRendersThroughTheHost(t *testing.T) {
	app := newTestApp(t)
	rec := postBody(app, wizardDemoPath, "application/x-www-form-urlencoded", "wizard_action=next&_step=0&wd-name=Ada+Lovelace&wd-email=ada@example.com")
	if rec.Code != http.StatusOK || rec.Header().Get("Location") != "" || !strings.Contains(rec.Header().Get("Cache-Control"), "no-store") {
		t.Fatalf("native POST: %d loc=%q cc=%q", rec.Code, rec.Header().Get("Location"), rec.Header().Get("Cache-Control"))
	}
	mustContain(t, "native POST", strings.ToLower(rec.Body.String()), "<!doctype html>", "<title>wizard demo", "/__gofastr/runtime", `data-cui-signal="`+wizardDemoSignal+`"`, "preferences")
	mustContain(t, "GET wizard", appBody(t, app, wizardDemoPath), "Personal info", `data-cui-signal="`+wizardDemoSignal+`"`)
}

func TestWizardDemoIslandAnswersTheRegion(t *testing.T) {
	app := newTestApp(t)
	rec := postBody(app, wizardDemoPath, "application/json", `{"wizard_action":"next","_step":"0","wd-name":"","wd-email":""}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Header().Get("Cache-Control"), "no-store") {
		t.Fatalf("island empty: %d cc=%q", rec.Code, rec.Header().Get("Cache-Control"))
	}
	mustNotContain(t, "island fragment", strings.ToLower(rec.Body.String()), "<!doctype", "<html")
	mustContain(t, "island empty", rec.Body.String(), "Your full name is required.", `id="wd-form-errors"`)

	rec = postBody(app, wizardDemoPath, "application/json", `{"wizard_action":"next","_step":"0","wd-name":"Ada","wd-email":"ada@example.com"}`)
	mustContain(t, "island step2", rec.Body.String(), "Preferences", `value="ada@example.com"`)

	rec = postBody(app, wizardDemoPath, "application/json", `{"wizard_action":"next","_step":"2","wd-name":"Ada","wd-email":"ada@example.com","wd-theme":"light","wd-comments":"ok"}`)
	mustContain(t, "island done", rec.Body.String(), `id="wd-done"`, "ada@example.com")
}

func TestWizardRefusesMalformedForm(t *testing.T) {
	app := newTestApp(t)
	for _, raw := range []string{"wd_name=%zz", "wizard_action=%G1", "wd_email=%Q2", "wd_name=a;b=c"} {
		if rec := postBody(app, wizardDemoPath, "application/x-www-form-urlencoded", raw); rec.Code != http.StatusBadRequest || rec.Body.String() != "invalid form\n" {
			t.Errorf("%s: %d %q", raw, rec.Code, rec.Body.String())
		}
	}
}

func TestWizardIslandRefusesMalformedJSON(t *testing.T) {
	app := newTestApp(t)
	for _, raw := range []string{`{"wd-name":`, `{"wd-name":"a","wd-name":"b"}`, `{"wd-name":"a","WD-NAME":"b"}`, `{"wd-name":"a","is_admin":"yes"}`, `{"wd-name":["a","b"]}`} {
		if rec := postBody(app, wizardDemoPath, "application/json", raw); rec.Code != http.StatusBadRequest || rec.Body.String() != "invalid JSON body\n" {
			t.Errorf("%s: %d %q", raw, rec.Code, rec.Body.String())
		}
	}
}

// ── Workflow demo ────────────────────────────────────────────────────────

func TestFlowsAreReadAsWritten(t *testing.T) {
	for _, text := range []string{startFlow, "~none", "order1--40-0-1~none", "order1-0-0_if2-8000--8000-2~1next2"} {
		if f, err := readFlow(text); err != nil || f.String() != text {
			t.Errorf("%q -> %q, %v", text, f, err)
		}
	}
	for _, text := range []string{
		"x~none", "order1~none", "order0-1-1~none", "order1-1-1_order1-2-2~none", "nothing1-1-1~none", "order1-1-1-2~none",
		"order1-8001-1~none", "order1-1-8001~none", "order1-1-1 ~none", "order1-1-1~1next1", "order1-1-1_mail2-1-1~1yes2",
		"order1-1-1_mail2-1-1~2next1", "order1-1-1~1next2", "order1-1-1_mail2-1-1~1next2_1next2", "mail1-1-1_mail2-1-1~1next2_2next1",
		"order1-1-1_mail2-1-1~x", strings.TrimSuffix(strings.Repeat("order1-1-1_", 25), "_") + "~none",
		"", "order1-1-1", "order1-1-1~", "~", "order1-1-1_mail2-1-1~1next2_none", "order1-01-1~none", "order1--0-1~none", "order1-1-1-0~none",
	} {
		if f, err := readFlow(text); err == nil {
			t.Errorf("%q read as %q", text, f)
		}
	}
}

func TestAWorkflowAddressIsReadOrRefused(t *testing.T) {
	const fl = "flow=order1-1-1~none"
	for q, want := range map[string]string{"": "?flow=" + startFlow, "utm_source=mail": "?flow=" + startFlow, fl: "?" + fl, "run=1&" + fl: "?" + fl + "&run=1"} {
		if v, err := readWorkflow(q); err != nil || v.query() != want {
			t.Errorf("%q -> %s, %v", q, v.query(), err)
		}
	}
	for _, q := range []string{"flow=", "flow=x", "flow=%zz", fl + ";", fl + "&" + fl, fl + "&run=", fl + "&run=2", fl + "&run=1&run=1"} {
		if v, err := readWorkflow(q); err == nil || v.Steps != nil {
			t.Errorf("%q -> %s, %v", q, v.query(), err)
		}
	}
}

func TestAnAddressWithoutItsWires(t *testing.T) {
	app := newTestApp(t)
	for query, want := range map[string]string{
		"flow=order1-1-1~": "?flow=order1-1-1~none", "run=1&flow=order1-1-1_mail2-9-9~": "?flow=order1-1-1_mail2-9-9~none&run=1",
		"run=2": "", "flow=~": "", "flow=order1-1-1": "", "flow=order1-1-1_ma": "", "flow=x~": "", "flow=order1-1-1~&flow=order1-1-1~": "",
		"flow=order1-1-1~&run=2": "", "flow=order1-1-1_mail2-9-9~1next": "", "flow=order1-1-1~1next1~": "", "flow=order1-1-1_order1-1-1~": "",
	} {
		rec := appServe(app, http.MethodGet, "/examples/workflow?"+query)
		link := between(html.UnescapeString(rec.Body.String()), `href="/examples/workflow?`, `"`)
		if link != "" {
			link = "?" + link
		}
		if rec.Code != http.StatusNotFound || link != want || strings.Contains(rec.Body.String(), "data-fui-board") {
			t.Errorf("%s: status %d link %q, want 404 %q", query, rec.Code, link, want)
		}
	}
	if v, ok := withoutWires("flow=" + startFlow); ok {
		t.Errorf("whole address offered as %s", v.query())
	}
}

func editFlow(t *testing.T, what, fl, query string) string {
	t.Helper()
	r := router.New()
	mountWorkflowDemo(r)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/__site/workflow/"+what+"?flow="+fl+query, nil))
	if w.Code != http.StatusOK {
		want := http.StatusUnprocessableEntity
		if strings.Contains(w.Body.String(), " must ") {
			want = http.StatusBadRequest
		}
		if w.Code != want {
			t.Errorf("%s: status %d, want %d: %s", what, w.Code, want, w.Body)
		}
		return w.Body.String()
	}
	to, err := url.Parse(w.Header().Get("X-Gofastr-Push-State"))
	if err != nil || to.Path != "/examples/workflow" || w.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("%s: push=%v cc=%q err=%v", what, to, w.Header().Get("Cache-Control"), err)
	}
	return strings.TrimPrefix(to.RawQuery, "flow=")
}

func TestWorkflowEdits(t *testing.T) {
	const fl = "order1-40-40_mail2-340-40_wait3-340-200~1next2"
	for name, tc := range map[string]struct{ what, query, want string }{
		"move":      {"move", "&node=2&x=-20&y=60.4", "order1-40-40_mail2--20-60_wait3-340-200~1next2"},
		"move gone": {"move", "&node=9&x=1&y=1", "That step is gone."}, "move off board": {"move", "&node=2&x=9000&y=1", "must put a node on the board"},
		"connect": {"connect", "&from=2&out=next&to=3&in=in", fl + "_2next3"}, "connect twice": {"connect", "&from=1&out=next&to=2&in=in", "Those two are connected already."},
		"connect round": {"connect", "&from=2&out=next&to=2&in=in", "An order would go round forever."}, "connect start": {"connect", "&from=2&out=next&to=1&in=in", "Nothing goes there."},
		"connect gone": {"connect", "&from=2&out=next&to=8&in=in", "That step is gone."}, "connect no port": {"connect", "&from=2&out=next&to=3&in=x", "Nothing goes there."},
		"connect half": {"connect", "&from=2", "must name two nodes"}, "add": {"add", "&kind=chat", "order1-40-40_mail2-340-40_wait3-340-200_chat4-640-40~1next2"},
		"add unknown": {"add", "&kind=x", "This is not a workflow."}, "remove": {"remove", "&step=2", "order1-40-40_wait3-340-200~none"},
		"remove gone": {"remove", "&step=9", "That step is gone."}, "cut -1": {"cut", "&wire=-1", "That wire is gone."},
		"cut": {"cut", "&wire=0", strings.TrimSuffix(fl, "1next2") + "none"}, "cut gone": {"cut", "&wire=1", "That wire is gone."},
		"choose":         {"choose", "&step=2&choice=Accounts", "order1-40-40_mail2-340-40-2_wait3-340-200~1next2"},
		"choose invalid": {"choose", "&step=2&choice=x", "That is not one of the choices."}, "choose none": {"choose", "&step=7&choice=x", "That step is gone."},
		"tidy": {"tidy", "", "order1-40-40_mail2-340-40_wait3-40-200~1next2"}, "run": {"run", "", fl + "&run=1"}, "stop": {"run", "&run=1", fl},
		"start again": {"start", "&run=1", "order4-40-200_if5-340-200-1_chat6-640-40_mail7-640-200-1_mail8-640-360~4next5_5yes6_5yes7_5no8"},
		"move alt":    {"move", "&node=02&x=1&y=1", "That step is gone."}, "remove alt": {"remove", "&step=%2B2", "That step is gone."},
		"cut alt": {"cut", "&wire=00", "That wire is gone."}, "choose alt": {"choose", "&step=02&choice=Accounts", "That step is gone."},
		"connect alt": {"connect", "&from=2&out=next&to=03&in=in", "That step is gone."}, "move two": {"move", "&node=2&node=3&x=1&y=1", "That says two things at once."},
		"move ctrl": {"move", "&node=2%00x&x=1&y=1", "That says two things at once."}, "connect ctrl": {"connect", "&from=2&out=next&to=3&in=in%7F", "That says two things at once."},
		"remove two": {"remove", "&step=2&step=2", "That says two things at once."}, "run bad": {"tidy", "&run=2", "This is not a workflow."},
	} {
		got := editFlow(t, tc.what, fl, tc.query)
		if got != tc.want && !(strings.HasPrefix(got, "{") && strings.Contains(got, tc.want)) {
			t.Errorf("%s: %s, want %s", name, got, tc.want)
		}
	}
	for _, bad := range []string{"x", "", "%zz", fl + "&flow=" + fl} {
		mustContain(t, bad, editFlow(t, "tidy", bad, ""), "This is not a workflow.")
	}
	r := router.New()
	mountWorkflowDemo(r)
	w := httptest.NewRecorder()
	if r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/__site/workflow/tidy", nil)); w.Code != http.StatusUnprocessableEntity {
		t.Errorf("empty tidy: %d", w.Code)
	}
	w = httptest.NewRecorder()
	both := httptest.NewRequest(http.MethodGet, "/__site/workflow/move?flow="+fl+"&node=2&x=1&y=1", strings.NewReader(`{"node":"3"}`))
	both.Header.Set("Content-Type", "application/json")
	if r.ServeHTTP(w, both); w.Code != http.StatusUnprocessableEntity {
		t.Errorf("body+query move: %d", w.Code)
	}
	if got := editFlow(t, "remove", fl+"_2next3", "&step=2"); got != "order1-40-40_wait3-340-200~none" {
		t.Errorf("remove middle: %s", got)
	}
	if got := editFlow(t, "add", "order1-100-50~none", "&kind=chat"); got != "order1-100-50_chat2-340-40~none" {
		t.Errorf("add next to moved: %s", got)
	}
	if got := editFlow(t, "start", editFlow(t, "start", startFlow, ""), ""); got != startFlow {
		t.Errorf("double start: %s", got)
	}
	full := startFlow
	for range maxSteps - 5 {
		full = editFlow(t, "add", full, "&kind=wait")
	}
	if got := editFlow(t, "start", full, ""); !strings.HasPrefix(got, "order25-40-200_if26-") {
		t.Errorf("start from full: %s", got)
	}
	if f, err := readFlow(full); err != nil || len(f.Steps) != maxSteps {
		t.Fatalf("full steps=%d err=%v", len(f.Steps), err)
	}
	mustContain(t, "maxSteps", editFlow(t, "add", full, "&kind=wait"), "A workflow here has 24 steps at most.")
}

func TestOrdersGoThroughTheFlow(t *testing.T) {
	for text, want := range map[string][]int{
		startFlow: {20, 8, 8, 12}, "order1-0-0_if2-0-0-2_mail3-0-0_mail4-0-0~2yes3_1next2_2no3_3next4": {4, 20, 16, 20},
		"mail1-0-0_mail2-0-0~1next2": {0}, "order1-0-0_mail2-0-0_mail3-0-0_mail4-0-0~1next2_1next3_2next4_3next4": {20, 20, 20, 20},
		"if1-0-0_order2-0-0_mail3-0-0~2next1_1no3_1yes3": {20, 6, 14}, "order1-0-0_order2-0-0_wait3-0-0_sheet4-0-0~1next3_2next3_3next4": {20, 20, 20},
		"order1-0-0_if2-0-0_mail3-0-0_mail4-0-0_wait5-0-0_mail6-0-0~1next2_2yes3_2no4_3next5_4next5_5next6": {20, 14, 6, 14, 6, 20},
		"wait1-0-0_wait2-0-0_order3-0-0_wait4-0-0~1next2_3next1_2next4_3next4":                              {20, 20, 20, 20},
		"order1-0-0_if2-0-0_if3-0-0-1_mail4-0-0_mail5-0-0~1next2_2yes3_3yes4_3no5":                          {20, 14, 8, 6},
		"order1-0-0_if2-0-0-1_if3-0-0_mail4-0-0_mail5-0-0~1next2_2yes3_3yes4_3no5":                          {20, 8, 8, 0},
		"order1-0-0_if2-0-0-1_if3-0-0-2_mail4-0-0_mail5-0-0~1next2_2no3_3yes4_3no5":                         {20, 12, 0, 12},
		"order1-0-0_mail2-0-0~none": nil,
	} {
		f, err := readFlow(text)
		if err != nil {
			t.Fatal(text, err)
		}
		if got := f.run(); !slices.Equal(got, want) {
			t.Errorf("%s: %v, want %v", text, got, want)
		}
	}
}

func knot(wires int) string {
	steps, joins := []string{"order1-0-0"}, []string{}
	for i := 2; i <= maxSteps; i++ {
		steps = append(steps, fmt.Sprintf("mail%d-0-0", i))
	}
	for far := 1; far < maxSteps; far++ {
		for i := 1; i+far <= maxSteps && len(joins) < wires; i++ {
			joins = append(joins, fmt.Sprintf("%dnext%d", i, i+far))
		}
	}
	slices.Reverse(joins)
	return strings.Join(steps, "_") + "~" + strings.Join(joins, "_")
}

func TestAKnottedFlow(t *testing.T) {
	f, err := readFlow(knot(maxWires))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := readFlow(knot(maxWires + 1)); err == nil || err.Error() != "a workflow here has 48 wires at most" {
		t.Errorf("one wire more: %v", err)
	}
	for i, n := range f.run() {
		if n != len(sampleOrders) {
			t.Errorf("%d orders on wire %d", n, i)
		}
	}
	steps, joins := []string{"order1-0-0"}, []string{"1next2"}
	for i := 2; i <= maxSteps; i++ {
		steps = append(steps, fmt.Sprintf("if%d-0-0", i))
		if i < maxSteps {
			joins = append(joins, fmt.Sprintf("%dyes%d_%[1]dno%[2]d", i, i+1))
		}
	}
	slices.Reverse(joins)
	double, took := strings.Join(steps, "_")+"~"+strings.Join(joins, "_"), time.Hour
	for range 3 {
		start := time.Now()
		if _, err := readFlow(double); err != nil {
			t.Fatal(err)
		}
		took = min(took, time.Since(start))
	}
	if took > 100*time.Millisecond {
		t.Errorf("double-wired flow read took %v", took)
	}
}

func TestStepsOfAKindAreNumbered(t *testing.T) {
	f, err := readFlow("mail1-0-0_wait3-0-0_mail2-0-0_mail5-0-0~none")
	if err != nil {
		t.Fatal(err)
	}
	for id, want := range map[int]string{1: "Send an email", 3: "Wait", 2: "Send an email 2", 5: "Send an email 3"} {
		if got := f.name(id); got != want {
			t.Errorf("step %d = %q, want %q", id, got, want)
		}
	}
}

func TestE2E_Workflow(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)
	sink := &consoleErrSink{}
	sink.listen(ctx)
	node := func(id string) string { return `[data-fui-board-node="` + id + `"]` }
	on := func(sel, do string) chromedp.Action[chromedp.Void] {
		return evalVoid("(() => { const el = document.querySelector('" + sel + "'); " + do + " })()")
	}
	focus := func(sel string) chromedp.Action[chromedp.Void] { return on(sel, "el.focus()") }
	click := func(sel string) chromedp.Action[chromedp.Void] { return on(sel, "el.click()") }
	flow := func(w string) chromedp.Action[chromedp.Void] {
		return waitFor(`new URLSearchParams(location.search).get('flow') === '` + w + `' && !document.querySelector('[aria-busy]')`)
	}
	toast := func(txt string) chromedp.Action[chromedp.Void] {
		return waitFor(`[...document.querySelectorAll('[role=status]')].some((el) => el.textContent.includes('` + txt + `'))`)
	}
	moved := strings.Replace(startFlow, "1-40-200", "1-60-200", 1)
	both := strings.Replace(moved, "2-340-200", "2-340-220", 1)
	mustDo(t, ctx,
		chromedptest.Send(runtime.Enable, cdp.Empty{}), chromedptest.Send(cdplog.Enable, cdp.Empty{}),
		chromedp.Navigate(base+"/examples/workflow"), pageReady(), waitFor(`!!document.querySelector('`+node("5")+`')?.style.left`),
		focus(node("1")+` [data-fui-board-grip]`), chromedp.KeyEvent(kb.ArrowRight), flow(moved), chromedp.NavigateBack(),
		waitFor(`location.search === '' && document.querySelector('`+node("1")+`')?.style.left === '40px'`),
		focus(node("1")+` [data-fui-board-grip]`), chromedp.KeyEvent(kb.ArrowRight), focus(node("2")+` [data-fui-board-grip]`), chromedp.KeyEvent(kb.ArrowDown), flow(both),
		focus(node("5")+" [data-fui-board-out]"), chromedp.KeyEvent(kb.Enter), focus(node("4")+" [data-fui-board-in]"), chromedp.KeyEvent(kb.Enter), flow(both+"_5next4"),
		click(`[data-cui-rpc^="/__site/workflow/cut"][data-cui-rpc$="wire=4"]`), flow(both),
		chromedp.NavigateBack(), flow(both+"_5next4"), waitFor(`document.querySelectorAll('[data-fui-board-middle]').length === 5`),
		click(`[data-cui-rpc^="/__site/workflow/run"]`),
		waitFor(`document.querySelector('[data-fui-board-middle="1"]').textContent.trim() === '8 orders' && location.search.endsWith('&run=1')`), toast("20 orders went through"),
		on("#step-2", "el.value = '$50'; el.dispatchEvent(new Event('input', { bubbles: true }))"),
		waitFor(`document.querySelector('[data-fui-board-middle="1"]').textContent.trim() === '14 orders'`),
		focus("#workflow-tidy"), chromedp.KeyEvent(kb.Enter), waitFor(`!location.search.includes('_1-60-200') && !document.querySelector('[aria-busy]') && document.activeElement.id === 'workflow-tidy'`),
		focus("#workflow-run"), chromedp.KeyEvent(kb.Enter), waitFor(`!location.search.includes('run=1') && !document.querySelector('[aria-busy]') && document.activeElement.textContent.trim() === 'Run 20 orders'`),
		focus("[data-hui-menu=workflow-add] > summary"), chromedp.KeyEvent(kb.Enter), waitFor(`document.activeElement.role === 'menuitem'`), chromedp.KeyEvent(kb.Enter), toast("Added New order"),
		waitFor(`!document.querySelector('[aria-busy]') && document.activeElement.matches('[data-hui-menu=workflow-add] > summary')`),
		click(`[data-cui-rpc^="/__site/workflow/add"][data-cui-rpc$="kind=mail"]`), toast("Added Send an email 3"),
		waitFor(`(() => { const v = document.querySelector('[data-fui-board] > div').getBoundingClientRect(), a = document.querySelector('`+node("6")+`').getBoundingClientRect(); return a.top >= v.top && a.bottom <= v.bottom && a.left >= v.left && a.right <= v.right; })()`),
	)
	if errs := sink.errors(); len(errs) > 0 {
		t.Errorf("console: %s", strings.Join(errs, "\n"))
	}
	fresh := editFlow(t, "start", startFlow, "")
	mustDo(t, ctx,
		chromedp.Navigate(base+"/examples/workflow?flow="+startFlow), pageReady(), waitFor(`!!document.querySelector('`+node("1")+`')?.style.left`),
		evalVoid(`const real = window.__gofastr.fetch; window.__gofastr.fetch = async (url, how) => { if (String(url).includes('/start')) await new Promise((r) => { window.go = r; }); return real(url, how); }`),
		focus("#workflow-start"), chromedp.KeyEvent(kb.Enter), waitFor(`!!window.go`),
		focus(node("1")+` [data-fui-board-grip]`), chromedp.KeyEvent(kb.ArrowRight), waitFor(`document.querySelector('`+node("1")+`').style.left === '60px'`),
		evalVoid(`window.go()`), waitFor(`[...document.querySelectorAll('[data-hui-toast-id]')].some((el) => el.textContent.includes('That step is gone.'))`), flow(fresh),
		waitFor(`document.querySelector('`+node("6")+`').style.left === '40px' && document.querySelectorAll('[data-fui-board-node]').length === 5`),
		chromedp.Navigate(base+"/examples/workflow?flow="+knot(1)), pageReady(),
		click(`[data-cui-rpc^="/__site/workflow/add"][data-cui-rpc$="kind=mail"]`), waitFor(`document.body.textContent.includes('A workflow here has 24 steps at most.')`),
	)
}

func TestABadWorkflowAddressIsRefused(t *testing.T) {
	app := newTestApp(t)
	for _, query := range []string{"flow=x", "flow=", "flow=%zz", "flow=" + startFlow + "&run=2", "flow=" + knot(maxWires+1)} {
		rec := appServe(app, http.MethodGet, "/examples/workflow?"+query)
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s: status %d", query, rec.Code)
		}
		mustContain(t, query, rec.Body.String(), "This address holds no workflow that works here")
		mustNotContain(t, query, rec.Body.String(), "data-fui-board", "/__site/workflow/")
	}
	if testing.Short() {
		return
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)
	mustDo(t, ctx,
		chromedp.Navigate(base+"/examples/workflow?flow=x"), pageReady(), waitFor(`document.title.startsWith('No workflow at this address')`),
		evalVoid(`document.querySelector('main .fui-empty-state a').click()`),
		waitFor(`location.search === '' && document.title.startsWith('Workflow editor') && document.querySelectorAll('[data-fui-board-node]').length === 5`),
		chromedp.Navigate(base+"/examples/workflow?flow=order1-40-40_mail2-340-40~"), pageReady(),
		waitFor(`document.querySelector('main .fui-empty-state a').textContent.trim() === 'Open 2 steps without wires'`),
		evalVoid(`document.querySelector('main .fui-empty-state a').click()`),
		waitFor(`location.search === '?flow=order1-40-40_mail2-340-40~none' && document.querySelectorAll('[data-fui-board-node]').length === 2`),
	)
}
