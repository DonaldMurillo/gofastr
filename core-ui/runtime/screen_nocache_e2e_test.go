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

	ctx := chromedptest.Context(t, chromedptest.Timeout(45*time.Second))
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
	js, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	pollMod, ok := Module("poll")
	if !ok {
		t.Fatal("missing poll module")
	}
	var pageHits, pollHits atomic.Int32
	const routesJSON = `<script type="application/json" id="gofastr-routes">[{"path":"/live"},{"path":"/other"}]</script>`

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
		if r.Header.Get("X-Gofastr-Poll") != "1" {
			http.Error(w, "missing X-Gofastr-Poll", http.StatusBadRequest)
			return
		}
		n := pollHits.Add(1)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprintf(w, `<span id="pv">polled-%d</span>`, n)
	})
	mux.HandleFunc("/live", func(w http.ResponseWriter, r *http.Request) {
		n := pageHits.Add(1)
		body := fmt.Sprintf(`<h1 id="v">live-%d</h1><div data-cui-poll="100ms" data-cui-poll-src="/poll"><span id="pv">init</span></div><a id="other" href="/other">other</a>`, n)
		if r.Header.Get("X-Gofastr-Navigate") == "1" {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("X-Gofastr-Partial", "true")
			_, _ = w.Write([]byte(body))
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprintf(w, `<!doctype html><html><head><title>live</title>%s</head><body><main role="main" tabindex="-1">%s</main><script src="/__gofastr/runtime.js"></script></body></html>`, routesJSON, body)
	})
	mux.HandleFunc("/other", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("X-Gofastr-Partial", "true")
		_, _ = w.Write([]byte(`<h1 id="v">other</h1><a id="back" href="/live">live</a>`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	ctx := chromedptest.Context(t, chromedptest.Timeout(45*time.Second))
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/live"),
		waitText("#v", "live-1"),
		waitText("#pv", "polled-1"),
		chromedp.Click(chromedp.ID("other")),
		waitText("#v", "other"),
		// Returning to /live must re-fetch (live-2), not replay stale pre-poll live-1.
		chromedp.Click(chromedp.ID("back")),
		waitText("#v", "live-2"),
	); err != nil {
		t.Fatalf("poll swap cache eviction: %v", err)
	}
}

func TestEnvelopeNoCacheRouteAlwaysRefetches(t *testing.T) {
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

	ctx := chromedptest.Context(t, chromedptest.Timeout(45*time.Second))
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

func TestPollSwapEvictsLocalizedScreenCache(t *testing.T) {
	js, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	pollMod, ok := Module("poll")
	if !ok {
		t.Fatal("missing poll module")
	}
	var pageHits, pollHits atomic.Int32
	const routesJSON = `<script type="application/json" id="gofastr-routes">[{"path":"/live"},{"path":"/other"}]</script><script type="application/json" id="gofastr-locales">{"default":"en","prefixes":["es"],"base":""}</script>`

	mux := http.NewServeMux()
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = w.Write([]byte(js))
	})
	mux.HandleFunc("/__gofastr/runtime/poll.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = w.Write([]byte(pollMod))
	})
	mux.HandleFunc("/es/poll", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Gofastr-Poll") != "1" {
			http.Error(w, "missing X-Gofastr-Poll", http.StatusBadRequest)
			return
		}
		n := pollHits.Add(1)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprintf(w, `<span id="pv">polled-%d</span>`, n)
	})
	mux.HandleFunc("/es/live", func(w http.ResponseWriter, r *http.Request) {
		n := pageHits.Add(1)
		body := fmt.Sprintf(`<h1 id="v">live-%d</h1><div data-cui-poll="100ms" data-cui-poll-src="/poll"><span id="pv">init</span></div><a id="other" href="/es/other">other</a>`, n)
		if r.Header.Get("X-Gofastr-Navigate") == "1" {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("X-Gofastr-Partial", "true")
			_, _ = w.Write([]byte(body))
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprintf(w, `<!doctype html><html lang="es"><head><title>live</title>%s</head><body><main role="main" tabindex="-1">%s</main><script src="/__gofastr/runtime.js"></script></body></html>`, routesJSON, body)
	})
	mux.HandleFunc("/es/other", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("X-Gofastr-Partial", "true")
		_, _ = w.Write([]byte(`<h1 id="v">other</h1><a id="back" href="/es/live">live</a>`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	ctx := chromedptest.Context(t, chromedptest.Timeout(45*time.Second))
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/es/live"),
		waitText("#v", "live-1"),
		waitText("#pv", "polled-1"),
		chromedp.Click(chromedp.ID("other")),
		waitText("#v", "other"),
		chromedp.Click(chromedp.ID("back")),
		waitText("#v", "live-2"),
	); err != nil {
		t.Fatalf("localized poll swap cache eviction: %v", err)
	}
}
