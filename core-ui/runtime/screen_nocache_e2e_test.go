package runtime

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

func TestNoCacheRouteAlwaysRefetches(t *testing.T) {
	chromedptest.Parallel(t)
	js, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	var hits7d, hits24h, hitsCached atomic.Int32
	const routesJSON = `<script type="application/json" id="gofastr-routes">[{"path":"/overview","noCache":true},{"path":"/static"}]</script>`

	mux := http.NewServeMux()
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = w.Write([]byte(js))
	})
	mux.HandleFunc("/overview", func(w http.ResponseWriter, r *http.Request) {
		win := r.URL.Query().Get("window")
		var n int32
		if win == "7d" {
			n = hits7d.Add(1)
		} else {
			win = "24h"
			n = hits24h.Add(1)
		}
		body := fmt.Sprintf(`<h1 id="v">%s-%d</h1><a id="to7d" href="/overview?window=7d">7d</a><a id="to24h" href="/overview?window=24h">24h</a><a id="tostatic" href="/static">static</a>`, win, n)
		if r.Header.Get("X-Gofastr-Navigate") == "1" {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("X-Gofastr-Partial", "true")
			_, _ = w.Write([]byte(body))
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprintf(w, `<!doctype html><html><head><title>ov</title>%s</head><body><main role="main" tabindex="-1">%s</main><script src="/__gofastr/runtime.js"></script></body></html>`, routesJSON, body)
	})
	mux.HandleFunc("/static", func(w http.ResponseWriter, r *http.Request) {
		n := hitsCached.Add(1)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("X-Gofastr-Partial", "true")
		_, _ = fmt.Fprintf(w, `<h1 id="v">static-%d</h1><a id="to7d" href="/overview?window=7d">7d</a>`, n)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	ctx := chromedptest.Context(t, chromedptest.Timeout(45*time.Second), chromedptest.Reusable())
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/overview?window=24h"),
		chromedp.Poll[chromedp.Void](`window.__gofastr && typeof window.__gofastr.navigate === 'function'`, chromedp.WithPollingTimeout(8*time.Second), chromedp.WithPollingInterval(50*time.Millisecond)),
		waitText("#v", "24h-1"),
		chromedp.Click(chromedp.ID("to7d")),
		waitText("#v", "7d-1"),
		chromedp.Click(chromedp.ID("to24h")),
		waitText("#v", "24h-2"),
		chromedp.Click(chromedp.ID("to7d")),
		waitText("#v", "7d-2"),
		// Control: normal route without noCache still uses screenCache.
		chromedp.Click(chromedp.ID("tostatic")),
		waitText("#v", "static-1"),
		chromedp.Click(chromedp.ID("to7d")),
		waitText("#v", "7d-3"),
		chromedp.Click(chromedp.ID("tostatic")),
		waitText("#v", "static-1"),
	); err != nil {
		t.Fatalf("noCache navigation: %v", err)
	}
}

func TestPollSwapEvictsScreenCache(t *testing.T) {
	chromedptest.Parallel(t)
	runPollSwapEvictionTest(t, "", "", `<script type="application/json" id="gofastr-routes">[{"path":"/live"},{"path":"/other"}]</script>`)
}

func TestPollSwapEvictsLocalizedScreenCache(t *testing.T) {
	chromedptest.Parallel(t)
	runPollSwapEvictionTest(t, "/es", ` lang="es"`, `<script type="application/json" id="gofastr-routes">[{"path":"/live"},{"path":"/other"}]</script><script type="application/json" id="gofastr-locales">{"default":"en","prefixes":["es"],"base":""}</script>`)
}

func runPollSwapEvictionTest(t *testing.T, prefix, htmlLang, routesJSON string) {
	t.Helper()
	js, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	pollMod, ok := Module("poll")
	if !ok {
		t.Fatal("missing poll module")
	}
	var pageHits, pollHits atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = w.Write([]byte(js))
	})
	mux.HandleFunc("/__gofastr/runtime/poll.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = w.Write([]byte(pollMod))
	})
	mux.HandleFunc(prefix+"/poll", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Gofastr-Poll") != "1" {
			http.Error(w, "missing X-Gofastr-Poll", http.StatusBadRequest)
			return
		}
		n := pollHits.Add(1)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprintf(w, `<span id="pv">polled-%d</span>`, n)
	})
	mux.HandleFunc(prefix+"/live", func(w http.ResponseWriter, r *http.Request) {
		n := pageHits.Add(1)
		body := fmt.Sprintf(`<h1 id="v">live-%d</h1><div data-cui-poll="100ms" data-cui-poll-src="/poll"><span id="pv">init</span></div><a id="other" href="%s/other">other</a>`, n, prefix)
		if r.Header.Get("X-Gofastr-Navigate") == "1" {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("X-Gofastr-Partial", "true")
			_, _ = w.Write([]byte(body))
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprintf(w, `<!doctype html><html%s><head><title>live</title>%s</head><body><main role="main" tabindex="-1">%s</main><script src="/__gofastr/runtime.js"></script></body></html>`, htmlLang, routesJSON, body)
	})
	mux.HandleFunc(prefix+"/other", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("X-Gofastr-Partial", "true")
		_, _ = fmt.Fprintf(w, `<h1 id="v">other</h1><a id="back" href="%s/live">live</a>`, prefix)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	ctx := chromedptest.Context(t, chromedptest.Timeout(45*time.Second), chromedptest.Reusable())
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+prefix+"/live"),
		waitText("#v", "live-1"),
		waitText("#pv", "polled-1"),
		chromedp.Click(chromedp.ID("other")),
		waitText("#v", "other"),
		// Returning to /live must re-fetch (live-2), not replay stale pre-poll live-1.
		chromedp.Click(chromedp.ID("back")),
		waitText("#v", "live-2"),
	); err != nil {
		t.Fatalf("poll swap cache eviction (%q): %v", prefix, err)
	}
}

func TestEnvelopeNoCacheRouteAlwaysRefetches(t *testing.T) {
	chromedptest.Parallel(t)
	js, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	envMod, ok := Module("envelope")
	if !ok {
		t.Fatal("missing envelope module")
	}
	var hits7d, hits24h atomic.Int32
	const routesJSON = `<script type="application/json" id="gofastr-routes">[{"path":"/overview","noCache":true,"layouts":["l:shell"]}]</script>`

	mux := http.NewServeMux()
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = w.Write([]byte(js))
	})
	mux.HandleFunc("/__gofastr/runtime/envelope.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = w.Write([]byte(envMod))
	})
	mux.HandleFunc("/overview", func(w http.ResponseWriter, r *http.Request) {
		win := r.URL.Query().Get("window")
		var n int32
		if win == "7d" {
			n = hits7d.Add(1)
		} else {
			win = "24h"
			n = hits24h.Add(1)
		}
		body := fmt.Sprintf(`<h1 id="v">%s-%d</h1><a id="to7d" href="/overview?window=7d">7d</a><a id="to24h" href="/overview?window=24h">24h</a>`, win, n)
		if r.Header.Get("X-Gofastr-Navigate") == "1" {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("X-Gofastr-Partial", "true")
			w.Header().Set("X-Gofastr-Swap", "l:shell")
			if r.Header.Get("X-Gofastr-Fills") != "" {
				w.Header().Set("X-Gofastr-Envelope", "2")
				_, _ = fmt.Fprintf(w, `<template data-cui-fill="l:shell">%s</template><template data-cui-fill="l:shell#tabs">tabs</template>`, body)
				return
			}
			_, _ = w.Write([]byte(body))
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprintf(w, `<!doctype html><html><head><title>ov</title>%s</head><body><main role="main" tabindex="-1" data-cui-layout-key="l:shell"><div data-cui-area="l:shell#tabs">tabs</div><div data-cui-layout-slot="l:shell">%s</div></main><script src="/__gofastr/runtime.js"></script></body></html>`, routesJSON, body)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	ctx := chromedptest.Context(t, chromedptest.Timeout(45*time.Second), chromedptest.Reusable())
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/overview?window=24h"),
		chromedp.Poll[chromedp.Void](`window.__gofastr && typeof window.__gofastr.navigate === 'function'`, chromedp.WithPollingTimeout(8*time.Second), chromedp.WithPollingInterval(50*time.Millisecond)),
		waitText("#v", "24h-1"),
		chromedp.Click(chromedp.ID("to7d")),
		waitText("#v", "7d-1"),
		chromedp.Poll[chromedp.Void](`!!window.__gofastr._navHooks?.envelope`, chromedp.WithPollingTimeout(8*time.Second), chromedp.WithPollingInterval(50*time.Millisecond)),
		chromedp.Click(chromedp.ID("to24h")),
		waitText("#v", "24h-2"),
		chromedp.Click(chromedp.ID("to7d")),
		waitText("#v", "7d-2"),
	); err != nil {
		t.Fatalf("envelope noCache navigation: %v", err)
	}
}

func TestPreloadSkipsNoCacheRoute(t *testing.T) {
	chromedptest.Parallel(t)
	js, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	preloadMod, ok := Module("preload")
	if !ok {
		t.Fatal("missing preload module")
	}
	var livePrefetches, cachedPrefetches atomic.Int32
	const routesJSON = `<script type="application/json" id="gofastr-routes">[{"path":"/"},{"path":"/live","preload":"hover","noCache":true},{"path":"/cached","preload":"hover"}]</script>`

	mux := http.NewServeMux()
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = w.Write([]byte(js))
	})
	mux.HandleFunc("/__gofastr/runtime/preload.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = w.Write([]byte(preloadMod))
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprintf(w, `<!doctype html><html><head><title>home</title>%s</head><body><main role="main" tabindex="-1"><a id="a-live" href="/live">live</a><a id="a-cached" href="/cached">cached</a></main><script src="/__gofastr/runtime.js"></script></body></html>`, routesJSON)
	})
	mux.HandleFunc("/live", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Gofastr-Prefetch") == "1" {
			livePrefetches.Add(1)
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("X-Gofastr-Partial", "true")
		_, _ = w.Write([]byte(`<h1 id="v">live</h1>`))
	})
	mux.HandleFunc("/cached", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Gofastr-Prefetch") == "1" {
			cachedPrefetches.Add(1)
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("X-Gofastr-Partial", "true")
		_, _ = w.Write([]byte(`<h1 id="v">cached</h1>`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	ctx := chromedptest.Context(t, chromedptest.Timeout(45*time.Second), chromedptest.Reusable())
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/"),
		chromedp.Poll[chromedp.Void](`!!window.__gofastr?.loadedModules?.preload`, chromedp.WithPollingTimeout(8*time.Second), chromedp.WithPollingInterval(50*time.Millisecond)),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('a-live').dispatchEvent(new PointerEvent('pointerover', {bubbles:true}));`),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('a-cached').dispatchEvent(new PointerEvent('pointerover', {bubbles:true}));`),
		chromedp.Poll[chromedp.Void](`window.__gofastr._hasPreload ? window.__gofastr._hasPreload('/cached') : true`, chromedp.WithPollingTimeout(5*time.Second), chromedp.WithPollingInterval(50*time.Millisecond)),
	); err != nil {
		t.Fatalf("preload noCache test: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for cachedPrefetches.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(25 * time.Millisecond)
	}
	if cachedPrefetches.Load() == 0 {
		t.Fatal("control route /cached was not prefetched on hover")
	}
	if n := livePrefetches.Load(); n != 0 {
		t.Fatalf("noCache route /live was prefetched %d times, want 0", n)
	}
}

func TestLayoutOwnedPollEvictsActiveRoute(t *testing.T) {
	chromedptest.Parallel(t)
	js, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	pollMod, ok := Module("poll")
	if !ok {
		t.Fatal("missing poll module")
	}
	var hitsB, pollHits atomic.Int32
	const routesJSON = `<script type="application/json" id="gofastr-routes">[{"path":"/a","layouts":["l:shell"]},{"path":"/b","layouts":["l:shell"]},{"path":"/c","layouts":["l:shell"]}]</script>`

	mux := http.NewServeMux()
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = w.Write([]byte(js))
	})
	mux.HandleFunc("/__gofastr/runtime/poll.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = w.Write([]byte(pollMod))
	})
	mux.HandleFunc("/poll", func(w http.ResponseWriter, r *http.Request) {
		n := pollHits.Add(1)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprintf(w, `<span id="pv">tick-%d</span>`, n)
	})
	mux.HandleFunc("/a", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprintf(w, `<!doctype html><html><head><title>a</title>%s</head><body><div data-cui-layout-key="l:shell"><aside data-cui-poll="5s" data-cui-poll-src="/poll"><span id="pv">init</span></aside><main role="main" tabindex="-1" data-cui-layout-slot="l:shell"><h1 id="v">a-1</h1><a id="tob" href="/b">b</a></main></div><script src="/__gofastr/runtime.js"></script></body></html>`, routesJSON)
	})
	mux.HandleFunc("/b", func(w http.ResponseWriter, r *http.Request) {
		n := hitsB.Add(1)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("X-Gofastr-Partial", "true")
		w.Header().Set("X-Gofastr-Swap", "l:shell")
		_, _ = fmt.Fprintf(w, `<h1 id="v">b-%d</h1><a id="toc" href="/c">c</a>`, n)
	})
	mux.HandleFunc("/c", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("X-Gofastr-Partial", "true")
		w.Header().Set("X-Gofastr-Swap", "l:shell")
		_, _ = w.Write([]byte(`<h1 id="v">c-1</h1><a id="tob" href="/b">b</a>`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	ctx := chromedptest.Context(t, chromedptest.Timeout(45*time.Second), chromedptest.Reusable())
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/a"),
		waitText("#v", "a-1"),
		chromedp.Poll[chromedp.Void](`!!document.querySelector('[data-cui-poll]')?.__fuiPollWired`, chromedp.WithPollingTimeout(8*time.Second), chromedp.WithPollingInterval(50*time.Millisecond)),
		// Navigate into /b while the layout-owned poll region survives from /a.
		chromedp.Click(chromedp.ID("tob")),
		waitText("#v", "b-1"),
		// Wait for the layout-owned poll to swap while /b is the live route.
		waitText("#pv", "tick-1"),
		// Leave /b and come back; /b must have been evicted and re-fetched as b-2.
		chromedp.Click(chromedp.ID("toc")),
		waitText("#v", "c-1"),
		chromedp.Click(chromedp.ID("tob")),
		waitText("#v", "b-2"),
	); err != nil {
		t.Fatalf("layout-owned poll cache eviction: %v", err)
	}
}

func registerPollListMux(t *testing.T, mux *http.ServeMux, routesJSON, extraLinks string) {
	t.Helper()
	js, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	var listHits, pollHits atomic.Int32
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = w.Write([]byte(js))
	})
	handleRuntimeModules(t, mux)
	mux.HandleFunc("/poll", func(w http.ResponseWriter, r *http.Request) {
		n := pollHits.Add(1)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprintf(w, `<span id="pv">tick-%d</span>`, n)
	})
	mux.HandleFunc("/list", func(w http.ResponseWriter, r *http.Request) {
		n := listHits.Add(1)
		body := fmt.Sprintf(`<h1 id="v">list-%d</h1><div data-cui-poll="5s" data-cui-poll-src="/poll"><span id="pv">init</span></div>%s`, n, extraLinks)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if r.Header.Get("X-Gofastr-Navigate") == "1" {
			w.Header().Set("X-Gofastr-Partial", "true")
			_, _ = w.Write([]byte(body))
			return
		}
		_, _ = fmt.Fprintf(w, `<!doctype html><html><head><title>list</title>%s</head><body><main role="main" tabindex="-1">%s</main><script src="/__gofastr/runtime.js"></script></body></html>`, routesJSON, body)
	})
}

func TestPollSwapEvictsUnderlyingPageWithOpenDrawer(t *testing.T) {
	chromedptest.Parallel(t)
	const routesJSON = `<script type="application/json" id="gofastr-routes">[{"path":"/list"},{"path":"/items/1","intercept":{"from":"/list","as":"drawer"}},{"path":"/other"}]</script>`
	mux := http.NewServeMux()
	registerPollListMux(t, mux, routesJSON, `<a id="open-drawer" href="/items/1">open</a><a id="to-other" href="/other">other</a>`)
	mux.HandleFunc("/items/1", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("X-Gofastr-Partial", "true")
		w.Header().Set("X-Gofastr-Overlay", "drawer")
		_, _ = w.Write([]byte(`<div id="drawer-body">item-1</div><a id="drawer-other" href="/other">other</a>`))
	})
	mux.HandleFunc("/other", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("X-Gofastr-Partial", "true")
		_, _ = w.Write([]byte(`<h1 id="v">other</h1><a id="back-list" href="/list">list</a>`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	ctx := chromedptest.Context(t, chromedptest.Timeout(45*time.Second), chromedptest.Reusable())
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/list"),
		waitText("#v", "list-1"),
		chromedp.Poll[chromedp.Void](`!!document.querySelector('[data-cui-poll]')?.__fuiPollWired && typeof window.__gofastr?.navigate === 'function'`, chromedp.WithPollingTimeout(12*time.Second), chromedp.WithPollingInterval(50*time.Millisecond)),
		// Open intercepted drawer so location.pathname becomes /items/1 while currentPath stays /list.
		chromedp.Click(chromedp.ID("open-drawer")),
		chromedp.Poll[chromedp.Void](`location.pathname === '/items/1' && document.querySelector('#drawer-body')?.textContent === 'item-1'`, chromedp.WithPollingTimeout(12*time.Second), chromedp.WithPollingInterval(50*time.Millisecond)),
		// Wait for the poll on /list to tick underneath the open drawer.
		chromedp.Poll[chromedp.Void](`document.querySelector('#pv')?.textContent === 'tick-1'`, chromedp.WithPollingTimeout(15*time.Second), chromedp.WithPollingInterval(50*time.Millisecond)),
		// Navigate away to /other and return to /list; /list must re-fetch as list-2.
		chromedp.Click(chromedp.ID("drawer-other")),
		waitText("#v", "other"),
		chromedp.Click(chromedp.ID("back-list")),
		waitText("#v", "list-2"),
	); err != nil {
		t.Fatalf("poll swap eviction with open drawer: %v", err)
	}
}

func TestHeatmapForeignObjectAnchorNavigatesClientSide(t *testing.T) {
	chromedptest.Parallel(t)
	js, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	const routesJSON = `<script type="application/json" id="gofastr-routes">[{"path":"/a"},{"path":"/b"}]</script>`
	mux := http.NewServeMux()
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = w.Write([]byte(js))
	})
	mux.HandleFunc("/a", func(w http.ResponseWriter, r *http.Request) {
		body := `<h1 id="v">a</h1><svg width="80" height="40"><rect width="80" height="40" fill="blue"/><foreignObject x="0" y="0" width="80" height="40"><a href="/b" id="hm-link" xmlns="http://www.w3.org/1999/xhtml" style="display:block;width:100%;height:100%" aria-label="cell"></a></foreignObject></svg>`
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if r.Header.Get("X-Gofastr-Navigate") == "1" {
			w.Header().Set("X-Gofastr-Partial", "true")
			_, _ = w.Write([]byte(body))
			return
		}
		_, _ = fmt.Fprintf(w, `<!doctype html><html><head><title>a</title>%s</head><body><main role="main" tabindex="-1">%s</main><script src="/__gofastr/runtime.js"></script></body></html>`, routesJSON, body)
	})
	mux.HandleFunc("/b", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("X-Gofastr-Partial", "true")
		_, _ = w.Write([]byte(`<h1 id="v">b</h1><svg width="80" height="40"><rect width="80" height="40" fill="green"/><foreignObject x="0" y="0" width="80" height="40"><a href="/a" id="hm-link-back" xmlns="http://www.w3.org/1999/xhtml" style="display:block;width:100%;height:100%" aria-label="back"></a></foreignObject></svg>`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	ctx := chromedptest.Context(t, chromedptest.Timeout(30*time.Second), chromedptest.Reusable())
	var stayed int
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/a"),
		chromedp.Poll[chromedp.Void](`window.__gofastr && typeof window.__gofastr.navigate === 'function'`, chromedp.WithPollingTimeout(8*time.Second), chromedp.WithPollingInterval(50*time.Millisecond)),
		chromedp.Evaluate[chromedp.Void](`window.__stay = 42;`),
		chromedp.Click(chromedp.ID("hm-link")),
		waitText("#v", "b"),
		chromedp.Focus(chromedp.ID("hm-link-back")),
		chromedptest.PressEnter(),
		waitText("#v", "a"),
		chromedptest.EvalInto(`window.__stay || 0`, &stayed),
	); err != nil {
		t.Fatalf("heatmap foreignObject anchor navigation: %v", err)
	}
	if stayed != 42 {
		t.Fatalf("heatmap foreignObject anchor triggered full page reload (window.__stay=%d, want 42)", stayed)
	}
}

func TestPollSwapEvictsNavBaseDuringInFlightNavigation(t *testing.T) {
	chromedptest.Parallel(t)
	slowStarted := make(chan struct{}, 1)
	releaseSlow := make(chan struct{})
	const routesJSON = `<script type="application/json" id="gofastr-routes">[{"path":"/list"},{"path":"/slow"}]</script>`

	mux := http.NewServeMux()
	registerPollListMux(t, mux, routesJSON, `<a id="to-slow" href="/slow">slow</a>`)
	mux.HandleFunc("/slow", func(w http.ResponseWriter, r *http.Request) {
		select {
		case slowStarted <- struct{}{}:
		default:
		}
		<-releaseSlow
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("X-Gofastr-Partial", "true")
		_, _ = w.Write([]byte(`<h1 id="v">slow</h1><a id="back-list" href="/list">list</a>`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(func() {
		select {
		case <-releaseSlow:
		default:
			close(releaseSlow)
		}
		srv.Close()
	})

	ctx := chromedptest.Context(t, chromedptest.Timeout(45*time.Second), chromedptest.Reusable())
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/list"),
		waitText("#v", "list-1"),
		chromedp.Poll[chromedp.Void](`!!document.querySelector('[data-cui-poll]')?.__fuiPollWired && typeof window.__gofastr?.navigate === 'function'`, chromedp.WithPollingTimeout(12*time.Second), chromedp.WithPollingInterval(50*time.Millisecond)),
		// Start navigation to /slow so currentPath moves to /slow while _navBase holds /list.
		chromedp.Click(chromedp.ID("to-slow")),
	); err != nil {
		t.Fatalf("start nav to /slow: %v", err)
	}
	select {
	case <-slowStarted:
	case <-ctx.Done():
		t.Fatalf("timed out waiting for /slow request: %v", ctx.Err())
	}
	// Wait for /list's poll to tick while /slow is still in flight; _navBase must evict /list.
	if err := chromedp.Do(ctx,
		chromedp.Poll[chromedp.Void](`document.querySelector('#pv')?.textContent === 'tick-1'`, chromedp.WithPollingTimeout(15*time.Second), chromedp.WithPollingInterval(50*time.Millisecond)),
	); err != nil {
		t.Fatalf("poll tick during in-flight nav: %v", err)
	}
	close(releaseSlow)
	if err := chromedp.Do(ctx,
		waitText("#v", "slow"),
		chromedp.Click(chromedp.ID("back-list")),
		waitText("#v", "list-2"),
	); err != nil {
		t.Fatalf("poll swap eviction via _navBase during in-flight nav: %v", err)
	}
}
