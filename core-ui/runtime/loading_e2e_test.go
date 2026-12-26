package runtime

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

func TestLoadingArrivesWithNavigation(t *testing.T) {
	t.Parallel()
	page := htmlDoc(
		`<title>Late loading layout</title><script type="application/json" id="gofastr-routes">[{"path":"/","layouts":["l:x"]},{"path":"/warm","layouts":["l:x"]},{"path":"/introduced","layouts":["l:x","l:y"]},{"path":"/slow","layouts":["l:x","l:y"]}]</script>`,
		`<nav><a id="warm" href="/warm">Warm</a><a id="introduce" href="/introduced">Introduce</a><a id="slow" href="/slow">Slow</a></nav>
<div data-cui-layout="x" data-cui-layout-key="l:x"><div role="main" data-cui-layout-slot="l:x">Boot</div><aside data-cui-outlet="l:x#aside">Aside</aside></div>`,
	)
	send := func(w http.ResponseWriter, key, body string) {
		w.Header().Set("X-Gofastr-Swap", key)
		w.Header().Set("X-Gofastr-Envelope", "2")
		writeHTML(w, fmt.Sprintf(`<template data-cui-fill="%s">%s</template><template data-cui-fill="l:x#aside">Aside</template>`, key, body))
	}
	gate := make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(gate) }) }
	t.Cleanup(release)
	base := newRuntimeSite(t,
		htmlRoute("/", page),
		route("/warm", func(w http.ResponseWriter, _ *http.Request) { send(w, "l:x", `<p id="warmed">Warm</p>`) }),
		route("/introduced", func(w http.ResponseWriter, _ *http.Request) {
			send(w, "l:x", `<div data-cui-layout="y" data-cui-layout-key="l:y"><div data-cui-layout-slot="l:y"><p id="introduced">Introduced</p></div><template data-cui-loading="l:y" data-cui-after="10" data-cui-min="0"><span id="late-loading">Loading</span></template></div>`)
		}),
		route("/slow", func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-gate:
				send(w, "l:y", `<p id="finished">Finished</p>`)
			case <-r.Context().Done():
			}
		}),
	)
	tab := openTab(t, base, chromedptest.Timeout(45*time.Second))
	tab.click("#warm")
	tab.waitVisible("#warmed")
	tab.waitJS(`window.__gofastr?.loadedModules?.envelope && !window.__gofastr.loadedModules.loading`)
	tab.click("#introduce")
	tab.waitVisible("#introduced")
	tab.click("#slow")
	tab.waitJS(`document.getElementById('late-loading') !== null`, chromedp.WithPollingTimeout(3*time.Second))
	release()
	tab.waitVisible("#finished")
	tab.waitJS(`!document.getElementById('late-loading') && !document.querySelector('[data-cui-loadstate]')`)
}

func TestLoadingMinSpansSheetWait(t *testing.T) {
	t.Parallel()
	const plant = `const take = G._takePrefetched;
		G._takePrefetched = (p) => p === '/d'
			? { html: '<template data-cui-fill="l:x">MAIN-PF</template><template data-cui-fill="l:x#aside">ASIDE-PF</template>', envelope: true, layer: 'l:x', title: 'PF', at: Date.now() }
			: take && take(p);`
	for _, arm := range []struct{ name, link, main, setup string }{
		{"fetched", "#goX3", "MAIN-X3", ""},
		{"cached", "#goX", "BOOT-X", ""},
		{"prefetched", "#goD", "MAIN-PF", plant},
	} {
		t.Run(arm.name, func(t *testing.T) {
			r := newGapRig(t, `<template data-cui-loading="l:x" data-cui-after="150" data-cui-min="1000"><span id="skeleton">SKELETON</span></template>`, "", "")
			tab := openTab(t, "", chromedptest.Timeout(60*time.Second))
			warmModule(t, tab.ctx, r)
			tab.eval(`(() => { const G = window.__gofastr; ` + arm.setup + `
				G._cssReady = () => new Promise((r) => setTimeout(r, 700));
				window.__sk = 0; window.__main = 0;
				new MutationObserver(() => {
					if (!window.__sk && document.getElementById('skeleton')) window.__sk = performance.now();
					if (!window.__main && !document.getElementById('skeleton') && document.getElementById('main').textContent.includes('` + arm.main + `')) window.__main = performance.now();
				}).observe(document.body, { childList: true, subtree: true, characterData: true });
			})()`)
			tab.click(arm.link)
			tab.waitJS(`window.__main > 0`, chromedp.WithPollingTimeout(10*time.Second))
			shownFor := tab.evalFloat(`window.__sk ? window.__main - window.__sk : -1`)
			if shownFor < 0 {
				t.Fatal("skeleton never showed during sheet wait")
			}
			if shownFor < 950 {
				t.Fatalf("skeleton gave way after %.0fms, want 1000ms Min", shownFor)
			}
		})
	}
}

func TestLoadingExitSurvivesSupersede(t *testing.T) {
	t.Parallel()
	rig := newGapRig(t, `<template data-cui-loading="l:x" data-cui-after="0"><span>Loading</span></template>`, "", "")
	tab := openTab(t, "", chromedptest.Timeout(45*time.Second))
	warmModule(t, tab.ctx, rig)
	rig.hold("/x3")
	t.Cleanup(func() { rig.release("/x3") })
	tab.eval(`window.__gofastr.loadModule('loading')`)
	tab.waitJS(`!!window.__gofastr._navHooks.loading`)
	tab.eval(`(() => {
		const loading = window.__gofastr._navHooks.loading, schedule = loading.schedule;
		window.__finished = 0;
		loading.schedule = options => {
			const st = schedule(options), finish = st.finish;
			st.finish = () => { window.__finished++; return finish(); };
			return st;
		};
		window.__gofastr.navigate('/x3');
	})()`)
	tab.waitJS(`document.querySelector('[data-cui-loadstate="shown"]') !== null`)
	rig.release("/x3")
	tab.waitJS(`document.querySelector('[data-cui-loadstate="exit"]') !== null`)
	tab.eval(`window.__gofastr.navigate('/x')`)
	tab.waitJS(`location.pathname === '/x' && window.__finished >= 2`, chromedp.WithPollingTimeout(3*time.Second))
}

func TestBarePrimaryLoading(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"swap", "supersede", "no-loading"} {
		t.Run(scenario, func(t *testing.T) { barePrimaryLoading(t, scenario) })
	}
}

func barePrimaryLoading(t *testing.T, scenario string) {
	loading := `<template data-cui-loading="l:x" data-cui-after="10" data-cui-min="300"><p id="primary-loading">Loading primary</p></template>`
	if scenario == "no-loading" {
		loading = ""
	}
	gate, started, finished := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(gate) }) }
	t.Cleanup(release)
	tab := openTab(t, barePrimaryServer(t, loading, gate, started, finished), chromedptest.Timeout(30*time.Second))
	tab.waitJS(`!!window.__gofastr?.navigate`)
	tab.eval(`window.__originalPrimary = document.getElementById('original')`)
	if tab.evalBool(`!!window.__gofastr.loadedModules.envelope || !!window.__gofastr.loadedModules.loading`) {
		t.Fatal("bare-primary layout fetched navigation modules before navigation")
	}
	tab.click("#slow")
	awaitSignal(t, tab.ctx, started, "navigation never reached its held request")
	if scenario != "no-loading" {
		barePrimaryShowsLoading(t, tab, scenario)
	}
	winner := "slow-result"
	if scenario == "supersede" {
		winner = "fast-result"
		tab.click("#fast")
	} else {
		release()
	}
	tab.waitVisible("#" + winner)
	tab.waitJS(`!document.getElementById('primary-loading') && !document.querySelector('[data-cui-loadstate],[aria-busy="true"]') && !window.__originalPrimary.isConnected`)
	release()
	awaitSignal(t, tab.ctx, finished, "held response did not finish")
	tab.waitJS(`!document.documentElement.hasAttribute('aria-busy')`)
	time.Sleep(100 * time.Millisecond)
	tab.waitVisible("#" + winner)
	if scenario == "no-loading" && tab.evalBool(`performance.getEntriesByType('resource').some(e => /\/runtime\/(loading|envelope)\.js(?:\?|$)/.test(e.name)) || !!document.querySelector('script[src*="/runtime/loading.js"],script[src*="/runtime/envelope.js"]')`) {
		t.Fatal("layout without Loading fetched a loading or envelope module")
	}
}

func awaitSignal(t *testing.T, ctx context.Context, ch <-chan struct{}, msg string) {
	t.Helper()
	select {
	case <-ch:
	case <-ctx.Done():
		t.Fatal(msg)
	}
}

func barePrimaryServer(t *testing.T, loading string, gate, started, finished chan struct{}) string {
	t.Helper()
	page := htmlDoc(
		`<title>Primary loading</title><script type="application/json" id="gofastr-routes">[{"path":"/","layouts":["l:x"]},{"path":"/slow","layouts":["l:x"]},{"path":"/fast","layouts":["l:x"]}]</script>`,
		`<div data-cui-layout="x" data-cui-layout-key="l:x"><nav><a id="slow" href="/slow">Slow</a><a id="fast" href="/fast">Fast</a></nav><main data-cui-layout-slot="l:x"><p id="original">Original primary</p></main>`+loading+`</div>`,
	)
	send := func(w http.ResponseWriter, body string) {
		w.Header().Set("X-Gofastr-Partial", "true")
		w.Header().Set("X-Gofastr-Swap", "l:x")
		writeHTML(w, body)
	}
	return newRuntimeSite(t,
		htmlRoute("/", page),
		route("/slow", func(w http.ResponseWriter, r *http.Request) {
			close(started)
			defer close(finished)
			select {
			case <-gate:
				send(w, `<p id="slow-result">Slow result</p>`)
			case <-r.Context().Done():
			}
		}),
		route("/fast", func(w http.ResponseWriter, _ *http.Request) { send(w, `<p id="fast-result">Fast result</p>`) }),
	)
}

func barePrimaryShowsLoading(t *testing.T, tab *e2eTab, scenario string) {
	t.Helper()
	tab.waitJS(`document.getElementById('primary-loading') !== null`, chromedp.WithPollingTimeout(3*time.Second))
	tab.waitVisible("#primary-loading")
	if dir := os.Getenv("GOFASTR_PRIMARY_VISUAL_DIR"); dir != "" {
		var shot []byte
		tab.do(chromedptest.Into(&shot, chromedp.FullScreenshot(90)))
		if err := os.WriteFile(filepath.Join(dir, "primary-"+scenario+".png"), shot, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func loadingProbe(ctx context.Context, delay time.Duration, id string) (string, error) {
	var skeleton string
	err := chromedp.Do(ctx,
		chromedp.Sleep(delay),
		chromedptest.EvalInto(fmt.Sprintf(`String(document.getElementById(%q) !== null)`, id), &skeleton),
	)
	return skeleton, err
}

func TestLoadingProbeRejectsReadFailure(t *testing.T) {
	ctx, cancel := chromedp.NewContext(context.Background())
	cancel()
	if value, err := loadingProbe(ctx, time.Millisecond, "missing"); err == nil {
		t.Fatalf("failed browser read returned %q without an error", value)
	}
}

func TestSupersededNavKeepsPark(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name        string
		winnerShows bool
	}{
		{"winner shown first", true},
		{"loser stands down first", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newGapRig(t, `<template data-cui-loading="l:x" data-cui-after="300" data-cui-min="0"><span id="skeleton">SKELETON</span></template>`, "", "/d")
			tab := openTab(t, "", chromedptest.Timeout(120*time.Second))
			warmModule(t, tab.ctx, r)
			tab.eval(`document.getElementById('main').firstChild.__orig = true`)
			r.hold("/x3")
			r.hold("/d")
			tab.click("#goX3")
			tab.waitJS(`document.getElementById('skeleton') !== null`)
			tab.click("#goD")
			if c.winnerShows {
				time.Sleep(600 * time.Millisecond)
			}
			r.release("/x3")
			time.Sleep(600 * time.Millisecond)
			r.release("/d")
			time.Sleep(600 * time.Millisecond)
			if tab.evalBool(`document.getElementById('skeleton') !== null`) {
				t.Error("failed winner left region on superseded skeleton")
			}
			if !tab.evalBool(`document.getElementById('main').firstChild?.__orig === true`) {
				t.Error("region original nodes did not come back after winner failed")
			}
		})
	}
}

func TestSweepRestoresUnfilledRegion(t *testing.T) {
	t.Parallel()
	r := newGapRig(t, `<template data-cui-loading="l:x#aside" data-cui-after="300" data-cui-min="0"><span id="sk-aside">ASIDE-SKELETON</span></template>`, "", "")
	r.mu.Lock()
	r.noAside = map[string]bool{"/d": true}
	r.mu.Unlock()
	tab := openTab(t, "", chromedptest.Timeout(120*time.Second))
	warmModule(t, tab.ctx, r)
	before := tab.evalStr(`document.getElementById('aside').firstChild.__orig = true; document.getElementById('aside').textContent`)
	r.hold("/x3")
	tab.click("#goX3")
	tab.waitJS(`document.getElementById('sk-aside') !== null`)
	tab.click("#goD")
	tab.waitJS(`document.getElementById('main').textContent.includes('MAIN-D')`)
	time.Sleep(500 * time.Millisecond)
	skeleton := tab.evalBool(`document.getElementById('sk-aside') !== null`)
	orig := tab.evalBool(`document.getElementById('aside').firstChild?.__orig === true`)
	aside := tab.evalStr(`document.getElementById('aside').textContent`)
	r.release("/x3")
	if skeleton {
		t.Errorf("aside stayed on superseded skeleton (%q)", aside)
	}
	if !orig {
		t.Errorf("aside original nodes did not come back (aside %q, was %q)", aside, before)
	}
}
