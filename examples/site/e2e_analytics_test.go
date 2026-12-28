package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/cdproto/cdp"
	cdplog "github.com/chromedp/cdproto/log"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

const wantDefaultCSP = "default-src 'self'; img-src 'self' data:; object-src 'none'; worker-src 'self'; " +
	"form-action 'self'; frame-ancestors 'none'; base-uri 'none'; require-trusted-types-for 'script'; trusted-types gofastr"

const fakeVendorSDKJS = `(function () {
  'use strict';
  var cfg = window.__fakeVendorCfg || {};
  var eventsURL = cfg.eventsURL || '/__gofastr/t/e/';
  var calls = [];
  window.__fakeVendor = {
    capture: function (name, props) {
      calls.push({ op: 'capture', name: name, props: props || {} });
      fetch(eventsURL, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ event: name, props: props || {}, url: location.href, ts: Date.now() }),
      }).catch(function () {});
    },
    identify: function (id) { calls.push({ op: 'identify', id: id }); },
    reset: function () { calls.push({ op: 'reset' }); },
    _calls: calls,
  };
})();
`

type fakeVendorReq struct {
	Method, URI, Body string
	Header            http.Header
}

type fakeVendor struct {
	mu   sync.Mutex
	reqs []fakeVendorReq
	srv  *httptest.Server
}

func newFakeVendor(t *testing.T) *fakeVendor {
	t.Helper()
	f := &fakeVendor{}
	mux := http.NewServeMux()
	mux.HandleFunc("/js/", func(w http.ResponseWriter, r *http.Request) {
		f.record(r, "")
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
		w.Header().Set("Cache-Control", "public, max-age=3600")
		fmt.Fprint(w, fakeVendorSDKJS)
	})
	mux.HandleFunc("/e/", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(io.LimitReader(r.Body, 64<<10))
		f.record(r, string(b))
		http.SetCookie(w, &http.Cookie{Name: "vendor_sid", Value: "leak-attempt"})
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"status":1}`)
	})
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeVendor) record(r *http.Request, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reqs = append(f.reqs, fakeVendorReq{Method: r.Method, URI: r.URL.RequestURI(), Header: r.Header.Clone(), Body: body})
}

func (f *fakeVendor) requests() []fakeVendorReq {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]fakeVendorReq(nil), f.reqs...)
}

func (f *fakeVendor) sdkFetches() int {
	n := 0
	for _, q := range f.requests() {
		if q.Method == http.MethodGet && q.URI == "/js/sdk.js" {
			n++
		}
	}
	return n
}

func (f *fakeVendor) pageviews() []string {
	var paths []string
	for _, q := range f.requests() {
		if q.Method != http.MethodPost || !strings.HasPrefix(q.URI, "/e/") {
			continue
		}
		var ev struct {
			Event string `json:"event"`
			Props struct {
				Path string `json:"path"`
			} `json:"props"`
		}
		if json.Unmarshal([]byte(q.Body), &ev) == nil && ev.Event == "$pageview" {
			paths = append(paths, ev.Props.Path)
		}
	}
	return paths
}

func analyticsE2EServer(t *testing.T) (*fakeVendor, string) {
	t.Helper()
	skipShort(t)
	up := newFakeVendor(t)
	t.Setenv("SITE_ANALYTICS_FAKE", "1")
	t.Setenv("SITE_ANALYTICS_FAKE_UPSTREAM", up.srv.URL)
	return up, siteE2EServer(t)
}

func waitForAnalytics(t *testing.T, desc string, d time.Duration, cond func() bool) {
	t.Helper()
	for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", desc)
}

type netRecorded struct {
	URL, Method string
	Header      http.Header
}

type netRecorder struct {
	origin       string
	mu           sync.Mutex
	reqs, resps  []netRecorded
	byID         map[network.RequestID]int
	pendingExtra map[network.RequestID]http.Header
}

func (n *netRecorder) listen(ctx context.Context) {
	chromedp.Listen(ctx, func(ev any) {
		n.mu.Lock()
		defer n.mu.Unlock()
		switch e := ev.(type) {
		case *network.EventRequestWillBeSent:
			n.onRequest(e)
		case *network.EventRequestWillBeSentExtraInfo:
			n.onExtraInfo(e)
		case *network.EventResponseReceived:
			n.resps = append(n.resps, netRecorded{URL: e.Response.URL, Header: headerFromCDP(e.Response.Headers)})
		}
	})
}

func (n *netRecorder) onRequest(e *network.EventRequestWillBeSent) {
	if n.byID == nil {
		n.byID = map[network.RequestID]int{}
	}
	n.byID[e.RequestID] = len(n.reqs)
	rec := netRecorded{URL: e.Request.URL, Method: e.Request.Method, Header: headerFromCDP(e.Request.Headers)}
	for k, v := range n.pendingExtra[e.RequestID] {
		rec.Header[k] = v
	}
	delete(n.pendingExtra, e.RequestID)
	n.reqs = append(n.reqs, rec)
}

func (n *netRecorder) onExtraInfo(e *network.EventRequestWillBeSentExtraInfo) {
	hdr := headerFromCDP(e.Headers)
	if i, ok := n.byID[e.RequestID]; ok {
		for k, v := range hdr {
			n.reqs[i].Header[k] = v
		}
		return
	}
	if n.pendingExtra == nil {
		n.pendingExtra = map[network.RequestID]http.Header{}
	}
	n.pendingExtra[e.RequestID] = hdr
}

func headerFromCDP(h network.Headers) http.Header {
	out := http.Header{}
	for k, v := range h {
		out.Set(k, fmt.Sprint(v))
	}
	return out
}

func (n *netRecorder) requestsMatching(prefix string) []netRecorded {
	n.mu.Lock()
	defer n.mu.Unlock()
	var out []netRecorded
	for _, r := range n.reqs {
		if strings.HasPrefix(r.URL, prefix) {
			cp := r
			cp.Header = r.Header.Clone()
			out = append(out, cp)
		}
	}
	return out
}

func (n *netRecorder) responseMatching(prefix string) *netRecorded {
	n.mu.Lock()
	defer n.mu.Unlock()
	for i := range n.resps {
		if strings.HasPrefix(n.resps[i].URL, prefix) {
			cp := n.resps[i]
			cp.Header = cp.Header.Clone()
			return &cp
		}
	}
	return nil
}

func (n *netRecorder) offOrigin() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	var out []string
	for _, r := range n.reqs {
		if strings.HasPrefix(r.URL, "http") && !strings.HasPrefix(r.URL, n.origin) {
			out = append(out, r.URL)
		}
	}
	return out
}

func assertDefaultCSP(t *testing.T, url string) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer resp.Body.Close()
	got := resp.Header.Get("Content-Security-Policy")
	var rest []string
	for _, d := range strings.Split(got, "; ") {
		if !inlineHashDirective(d) {
			rest = append(rest, d)
		}
	}
	if strings.Join(rest, "; ") != wantDefaultCSP {
		t.Errorf("Content-Security-Policy = %q, want the framework default %q", got, wantDefaultCSP)
	}
}

func inlineHashDirective(d string) bool {
	f := strings.Fields(d)
	if len(f) < 3 || (f[0] != "style-src" && f[0] != "script-src") || f[1] != "'self'" {
		return false
	}
	for _, src := range f[2:] {
		if !strings.HasPrefix(src, "'sha256-") || !strings.HasSuffix(src, "'") {
			return false
		}
	}
	return true
}

func analyticsOpen(t *testing.T, extra ...chromedp.Action[chromedp.Void]) (*fakeVendor, string, context.Context, *consoleErrSink, *netRecorder) {
	t.Helper()
	up, base := analyticsE2EServer(t)
	ctx := siteBrowserCtx(t)
	sink, net := &consoleErrSink{}, &netRecorder{origin: base}
	sink.listen(ctx)
	net.listen(ctx)
	steps := []chromedp.Action[chromedp.Void]{
		chromedptest.Send(runtime.Enable, cdp.Empty{}),
		chromedptest.Send(cdplog.Enable, cdp.Empty{}),
	}
	steps = append(steps, extra...)
	steps = append(steps, chromedp.Navigate(base+"/"), chromedp.WaitReady(chromedp.CSS("body")))
	mustDo(t, ctx, steps...)
	return up, base, ctx, sink, net
}

func assertNoAnalyticsErrs(t *testing.T, label string, sink *consoleErrSink) {
	t.Helper()
	if errs := sink.errors(); len(errs) > 0 {
		t.Errorf("%s produced %d console/CSP error(s):\n  %s", label, len(errs), strings.Join(errs, "\n  "))
	}
}

func TestE2E_Analytics_InitialLoad(t *testing.T) {
	up, base, _, sink, net := analyticsOpen(t)
	assertDefaultCSP(t, base+"/")
	waitForAnalytics(t, "initial $pageview", 10*time.Second, func() bool { return len(up.pageviews()) >= 1 })
	if got := up.pageviews(); len(got) != 1 || got[0] != "/" {
		t.Errorf("initial pageviews = %v, want exactly one for \"/\"", got)
	}
	if n := up.sdkFetches(); n < 1 {
		t.Errorf("vendor never saw the SDK fetch through the relay (got %d GET /js/sdk.js)", n)
	}
	if n := len(net.requestsMatching(base + "/__gofastr/t/js/sdk.js")); n != 1 {
		t.Errorf("browser made %d requests to the relayed SDK URL, want 1", n)
	}
	if off := net.offOrigin(); len(off) > 0 {
		t.Errorf("page contacted off-origin URLs (relay contract broken): %v", off)
	}
	assertNoAnalyticsErrs(t, "initial load", sink)
}

func TestE2E_Analytics_SPANav(t *testing.T) {
	up, _, ctx, sink, _ := analyticsOpen(t)
	waitForAnalytics(t, "initial $pageview", 10*time.Second, func() bool { return len(up.pageviews()) >= 1 })
	baseline := len(up.pageviews())
	mustDo(t, ctx,
		evalVoid(`document.querySelector('[data-cui-scope="docsite-footer"] a[href="/philosophy"]').click()`),
		chromedp.WaitVisible(chromedp.CSS(`[data-cui-comp="ui-markdown"]`)),
	)
	if pathname := evalStr(t, ctx, `location.pathname`); pathname != "/philosophy" {
		t.Fatalf("after nav, pathname = %q, want /philosophy", pathname)
	}
	waitForAnalytics(t, "$pageview for /philosophy", 10*time.Second, func() bool { return len(up.pageviews()) >= baseline+1 })
	mustDo(t, ctx, chromedp.Sleep(800*time.Millisecond))
	got := up.pageviews()
	if len(got) != baseline+1 {
		t.Errorf("pageviews after nav = %v, want exactly one more than baseline %d", got, baseline)
	}
	if len(got) > 0 && got[len(got)-1] != "/philosophy" {
		t.Errorf("nav pageview path = %q, want /philosophy", got[len(got)-1])
	}
	if n := up.sdkFetches(); n != 1 {
		t.Errorf("SDK fetched %d time(s) across initial load + SPA nav, want 1", n)
	}
	assertNoAnalyticsErrs(t, "SPA nav", sink)
}

func TestE2E_Analytics_CancelledNav(t *testing.T) {
	up, _, ctx, sink, _ := analyticsOpen(t)
	mustDo(t, ctx, evalVoid(`window.__bnCancelled = false;
		document.addEventListener('gofastr:beforenavigate', function (e) {
			var a = e.target && e.target.closest ? e.target.closest('a') : null;
			if (a && a.getAttribute('href') === '/philosophy') { e.preventDefault(); window.__bnCancelled = true; }
		});`))
	waitForAnalytics(t, "initial $pageview", 10*time.Second, func() bool { return len(up.pageviews()) >= 1 })
	before := len(up.pageviews())
	mustDo(t, ctx,
		evalVoid(`document.querySelector('[data-cui-scope="docsite-footer"] a[href="/philosophy"]').click()`),
		chromedp.Sleep(1200*time.Millisecond),
	)
	if evalStr(t, ctx, `String(window.__bnCancelled)`) != "true" {
		t.Fatal("gofastr:beforenavigate never fired for the click — the cancellation probe is vacuous")
	}
	if p := evalStr(t, ctx, `location.pathname`); p != "/" {
		t.Errorf("cancelled navigation must leave the URL alone, at %q", p)
	}
	if got := up.pageviews(); len(got) != before {
		t.Errorf("cancelled navigation fired pageviews %v, want none (baseline %d)", got, before)
	}
	assertNoAnalyticsErrs(t, "cancelled nav", sink)
}

func TestE2E_Analytics_CredentialStripping(t *testing.T) {
	up, base := analyticsE2EServer(t)
	ctx := siteBrowserCtx(t)
	sink, net := &consoleErrSink{}, &netRecorder{origin: base}
	sink.listen(ctx)
	net.listen(ctx)
	mustDo(t, ctx,
		chromedptest.Send(runtime.Enable, cdp.Empty{}),
		chromedptest.Send(cdplog.Enable, cdp.Empty{}),
		chromedptest.Send(network.SetCookie, network.SetCookieParams{Name: "e2e_cred", Value: "secret-token", URL: base, Path: "/"}),
		chromedp.Navigate(base+"/"), chromedp.WaitReady(chromedp.CSS("body")),
	)
	waitForAnalytics(t, "initial $pageview", 10*time.Second, func() bool { return len(up.pageviews()) >= 1 })
	waitForAnalytics(t, "beacon with app-origin cookie recorded", 10*time.Second, func() bool {
		for _, b := range net.requestsMatching(base + "/__gofastr/t/e/") {
			if strings.Contains(b.Header.Get("Cookie"), "e2e_cred") {
				return true
			}
		}
		return false
	})
	for _, q := range up.requests() {
		if c := q.Header.Get("Cookie"); c != "" {
			t.Errorf("vendor saw Cookie %q on %s %s (relay must strip inbound credentials)", c, q.Method, q.URI)
		}
		if a := q.Header.Get("Authorization"); a != "" {
			t.Errorf("vendor saw Authorization %q on %s %s", a, q.Method, q.URI)
		}
	}
	if resp := net.responseMatching(base + "/__gofastr/t/e/"); resp != nil && resp.Header.Get("Set-Cookie") != "" {
		t.Errorf("relayed beacon response carried Set-Cookie %q to the browser", resp.Header.Get("Set-Cookie"))
	}
	if docCookie := evalStr(t, ctx, `document.cookie`); strings.Contains(docCookie, "vendor_sid") {
		t.Errorf("vendor cookie leaked into document.cookie: %q", docCookie)
	}
	assertNoAnalyticsErrs(t, "credential test", sink)
}

func TestE2E_Analytics_IdentityEndpoint(t *testing.T) {
	_, base := analyticsE2EServer(t)
	resp, err := http.Get(base + "/__site/analytics/whoami")
	if err != nil {
		t.Fatalf("GET whoami: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET whoami: status %d, want 200", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", ct)
	}
	if cc := resp.Header.Get("Cache-Control"); cc != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", cc)
	}
	var got struct {
		ID any `json:"id"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatalf("decode whoami body: %v", err)
	}
	if got.ID != nil {
		t.Errorf("whoami id = %v, want null", got.ID)
	}
}

func TestE2E_Analytics_InertByDefault(t *testing.T) {
	base := siteE2EServer(t)
	resp, err := http.Get(base + "/")
	if err != nil {
		t.Fatalf("GET /: %v", err)
	}
	pageBytes, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if strings.Contains(string(pageBytes), "/__site/analytics/") {
		t.Error("default build emitted the analytics bootstrap; the env gate leaked")
	}
	for _, p := range []string{"/__site/analytics/bootstrap.js", "/__site/analytics/whoami", "/__gofastr/t/js/sdk.js", "/__gofastr/t/e/batch"} {
		r, err := http.Get(base + p)
		if err != nil {
			t.Fatalf("GET %s: %v", p, err)
		}
		r.Body.Close()
		if r.StatusCode != http.StatusNotFound {
			t.Errorf("default build must not serve %s, got %d", p, r.StatusCode)
		}
	}
}
