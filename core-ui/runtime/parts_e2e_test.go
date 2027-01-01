package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
)

// TestEarlyPartWaitsForSheet: a deferred part lands only once the component sheets it renders have loaded, so a part.
func TestEarlyPartWaitsForSheet(t *testing.T) {
	chromedptest.Parallel(t)
	sheets := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(700 * time.Millisecond)
		writeCSS(w, `#ppart{display:block;width:7px}`)
	}))
	t.Cleanup(sheets.Close)
	s := newPartsSite(t, 10000)
	s.setPartResp("/a|aside", func(w http.ResponseWriter, _ *http.Request) {
		writeHTML(w, `<template data-cui-fill="l:site#aside"><div data-cui-comp="slow-part" id="ppart">PART</div></template>`)
	})
	pageGate := s.gatePage(t, "/a")

	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	chromedptest.MustDof(t, ctx, "navigate", chromedp.Navigate(s.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`goA`)), chromedp.Evaluate[chromedp.Void](`window.__gofastr_catalog = {"slow-part": {stylePath: "`+sheets.URL+`/slow-part.css", version: "1"}};
			new MutationObserver(() => { const p = document.getElementById('ppart');
				if (p && window.__partW === undefined) window.__partW = p.getBoundingClientRect().width; })
			.observe(document.body, { childList: true, subtree: true }); true`))
	jsClick(t, ctx, `#goA`)
	deadline := time.Now().Add(10 * time.Second)
	for s.totalParts() < 2 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	time.Sleep(150 * time.Millisecond) // the parts sit in the buffer
	pageGate()
	var width float64
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.WaitVisible(chromedp.ID(`ppart`)), chromedptest.EvalInto(`window.__partW`, &width))
	if width != 7 {
		t.Fatalf("the early part entered the DOM %vpx wide, want 7: it painted before its component sheet loaded", width)
	}
}

// The parallel-parts e2e rig (spike/layout-parts): a hand-rolled site whose shell carries two DEFERRED outlets, with.

type partsSite struct {
	srv *httptest.Server

	mu       sync.Mutex
	pageReqs map[string]int
	partReqs map[string]int
	docLoads map[string]int

	pageGate map[string]chan struct{}    // gates one page answer, by path
	partGate map[string]chan struct{}    // gates one part ("<path>|<addr>")
	partResp map[string]http.HandlerFunc // overrides one part's answer
	pageResp map[string]http.HandlerFunc // overrides one page answer
}

func (s *partsSite) bump(kind, key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch kind {
	case "page":
		s.pageReqs[key]++
	case "part":
		s.partReqs[key]++
	default:
		s.docLoads[key]++
	}
}

func (s *partsSite) count(kind, key string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch kind {
	case "page":
		return s.pageReqs[key]
	case "part":
		return s.partReqs[key]
	default:
		return s.docLoads[key]
	}
}

func (s *partsSite) totalParts() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, v := range s.partReqs {
		n += v
	}
	return n
}

func writePartsEnvelope(w http.ResponseWriter, primary string, fills ...string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("X-Gofastr-Partial", "true")
	w.Header().Set("X-Gofastr-Title", "Page")
	w.Header().Set("X-Gofastr-Swap", "l:site")
	w.Header().Set("X-Gofastr-Envelope", "2")
	var b strings.Builder
	fmt.Fprintf(&b, `<template data-cui-fill="l:site">%s</template>`, primary)
	for _, f := range fills {
		fmt.Fprintf(&b, `<template data-cui-fill="l:site#%s">SERVER-%s-SKELETON</template>`, f, f)
	}
	fmt.Fprint(w, b.String())
}

func (s *partsSite) servePart(w http.ResponseWriter, r *http.Request, path, addr string) {
	addr = strings.TrimPrefix(addr, "l:site#")
	s.bump("part", path+"|"+addr)
	s.mu.Lock()
	g := s.partGate[path+"|"+addr]
	resp := s.partResp[path+"|"+addr]
	s.mu.Unlock()
	if g != nil {
		<-g
	}
	if resp != nil {
		resp(w, r)
		return
	}
	body := "PART-" + strings.ToUpper(strings.TrimPrefix(path, "/")) + "-" + strings.ToUpper(addr)
	writeHTML(w, fmt.Sprintf(`<template data-cui-fill="l:site#%s">%s</template>`, addr, body))
}

func (s *partsSite) pageHandler(shell func(string) string, path, primary string, fills ...string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if addr := r.Header.Get("X-Gofastr-Part"); addr != "" {
			s.servePart(w, r, path, addr)
			return
		}
		if r.Header.Get("X-Gofastr-Navigate") == "1" {
			s.bump("page", path)
			s.mu.Lock()
			g := s.pageGate[path]
			resp := s.pageResp[path]
			s.mu.Unlock()
			if g != nil {
				<-g
			}
			if resp != nil {
				resp(w, r)
				return
			}
			writePartsEnvelope(w, primary, fills...)
			return
		}
		s.bump("doc", path)
		writeHTML(w, shell(`<span id="doc-`+strings.TrimPrefix(path, "/")+`">DOC</span>`))
	}
}

// newPartsSite builds the rig.
func newPartsSite(t *testing.T, afterMs int, withVT ...bool) *partsSite {
	t.Helper()
	s := &partsSite{
		pageReqs: map[string]int{},
		partReqs: map[string]int{},
		docLoads: map[string]int{},
		pageGate: map[string]chan struct{}{},
		partGate: map[string]chan struct{}{},
		partResp: map[string]http.HandlerFunc{},
		pageResp: map[string]http.HandlerFunc{},
	}
	routes := `<script type="application/json" id="gofastr-routes">[` +
		`{"path":"/"},` +
		`{"path":"/a","layouts":["l:site"],"deferred":["l:site#aside","l:site#rail"],"preload":"hover"},` +
		`{"path":"/b","layouts":["l:site"],"deferred":["l:site#aside"]},` +
		`{"path":"/c","layouts":["l:site"]}` +
		`]</script>`
	vtAttr := ""
	if len(withVT) > 0 && withVT[0] {
		vtAttr = ` data-cui-vt-kinds="fade"`
	}
	shell := func(inner string) string {
		return `<!doctype html><html` + vtAttr + `><head><title>parts</title>` + routes +
			`</head><body><div data-cui-layout="site" data-cui-layout-key="l:site">` +
			`<nav><a id="goA" href="/a">A</a> <a id="goB" href="/b">B</a> <a id="goC" href="/c">C</a></nav>` +
			`<div data-cui-outlet="l:site#aside" id="aside">OLD-ASIDE<button id="in-aside">b</button></div>` +
			`<main role="main" tabindex="-1" data-cui-layout-slot="l:site" id="main">` + inner + `</main>` +
			`<div data-cui-outlet="l:site#rail" id="rail">OLD-RAIL</div>` +
			`</div>` +
			`<template data-cui-loading="l:site#aside" data-cui-after="` + fmt.Sprint(afterMs) + `" data-cui-min="0"><span>CLIENT-SKELETON</span></template>` +
			`<template data-cui-loading="l:site#rail" data-cui-after="` + fmt.Sprint(afterMs) + `" data-cui-min="0"><span>CLIENT-RAIL-SKELETON</span></template>` +
			`<script src="/__gofastr/runtime.js"></script></body></html>`
	}
	home := shell(`HOME`)
	mux := http.NewServeMux()
	mountRuntimeJS(t, mux)
	mux.HandleFunc("/a", s.pageHandler(shell, "/a", `A-PRIMARY`, "aside", "rail"))
	mux.HandleFunc("/c", s.pageHandler(shell, "/c", `C-PRIMARY`))
	mux.HandleFunc("/b", s.pageHandler(shell, "/b", `B-PRIMARY`, "aside"))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("X-Gofastr-Navigate") == "1" {
			s.bump("page", "/")
			w.Header().Set("X-Gofastr-Partial", "true")
			w.Header().Set("X-Gofastr-Title", "Home")
			w.Header().Set("X-Gofastr-Swap", "l:site")
			writeHTML(w, `<template data-cui-fill="l:site">HOME-PARTIAL</template>`)
			return
		}
		s.bump("doc", "/")
		writeHTML(w, home)
	})
	s.srv = httptest.NewServer(mux)
	t.Cleanup(s.srv.Close)
	return s
}

// gate installs a release gate for one key and returns its release func.
func (s *partsSite) gate(t *testing.T, gates map[string]chan struct{}, key string) func() {
	t.Helper()
	s.mu.Lock()
	g := make(chan struct{})
	gates[key] = g
	s.mu.Unlock()
	var once sync.Once
	release := func() { once.Do(func() { close(g) }) }
	t.Cleanup(release)
	return release
}

func (s *partsSite) gatePart(t *testing.T, key string) func() {
	return s.gate(t, s.partGate, key)
}

func (s *partsSite) setPartResp(key string, fn http.HandlerFunc) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.partResp[key] = fn
}

func (s *partsSite) setPageResp(key string, fn http.HandlerFunc) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pageResp[key] = fn
}

func (s *partsSite) gatePage(t *testing.T, path string) func() {
	return s.gate(t, s.pageGate, path)
}

func readText(t *testing.T, ctx context.Context, sel string) string {
	t.Helper()
	var out string
	expr := `(() => { const el = document.querySelector('` + sel + `'); ` +
		`return el ? el.textContent.trim() : '!missing'; })()`
	if err := chromedp.Do(ctx, chromedptest.EvalInto(expr, &out)); err != nil {
		t.Fatalf("read %s: %v", sel, err)
	}
	return out
}

func waitContains(t *testing.T, ctx context.Context, sel, want string) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(readText(t, ctx, sel), want) {
			return
		}
		time.Sleep(30 * time.Millisecond)
	}
	t.Fatalf("timed out waiting %s ~ %q (last %q)", sel, want, readText(t, ctx, sel))
}

func jsClick(t *testing.T, ctx context.Context, sel string) {
	t.Helper()
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](
		`document.querySelector('`+sel+`').click()`)); err != nil {
		t.Fatalf("click %s: %v", sel, err)
	}
}

// netLog collects the CDP network events for part-shaped requests
// (those carrying X-Gofastr-Part).
type netLog struct {
	mu       sync.Mutex
	requests map[string]*netReq // CDP request ID → record
}

type netReq struct {
	url      string
	partAddr string
	priority string
	finished bool
	failed   string
}

func newNetLog(ctx context.Context, t *testing.T) *netLog {
	t.Helper()
	nl := &netLog{requests: map[string]*netReq{}}
	chromedp.Listen(ctx, func(ev interface{}) {
		switch e := ev.(type) {
		case *network.EventRequestWillBeSent:
			part, _ := e.Request.Headers["X-Gofastr-Part"].(string)
			if part == "" {
				return
			}
			// The fetch priority hint rides Chrome's scheduler priority, not a request header: fetch(priority:'low') maps to a.
			nl.mu.Lock()
			nl.requests[string(e.RequestID)] = &netReq{url: e.Request.URL, partAddr: strings.TrimPrefix(part, "l:site#"), priority: string(e.Request.InitialPriority)}
			nl.mu.Unlock()
		case *network.EventLoadingFinished:
			nl.mu.Lock()
			if r := nl.requests[string(e.RequestID)]; r != nil {
				r.finished = true
			}
			nl.mu.Unlock()
		case *network.EventLoadingFailed:
			nl.mu.Lock()
			if r := nl.requests[string(e.RequestID)]; r != nil {
				r.failed = e.ErrorText
			}
			nl.mu.Unlock()
		}
	})
	return nl
}

func (nl *netLog) snapshot() map[string]*netReq {
	nl.mu.Lock()
	defer nl.mu.Unlock()
	out := make(map[string]*netReq, len(nl.requests))
	for k, v := range nl.requests {
		out[k] = v
	}
	return out
}

// TestPartsAreSeparateRequestsWithBodies: one CDP network request per deferred outlet, each finishing with.
func TestPartsAreSeparateRequestsWithBodies(t *testing.T) {
	chromedptest.Parallel(t)
	s := newPartsSite(t, 10000)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	nl := newNetLog(ctx, t)

	chromedptest.MustDof(t, ctx, "navigate",
		chromedp.Navigate(s.srv.URL+"/"),
		chromedptest.Send(network.Enable, network.EnableParams{}),
		chromedp.WaitVisible(chromedp.ID(`goA`)),
	)
	jsClick(t, ctx, `#goA`)
	waitContains(t, ctx, `#aside`, "PART-A-ASIDE")
	waitContains(t, ctx, `#rail`, "PART-A-RAIL")

	reqs := nl.snapshot()
	if len(reqs) != 2 {
		t.Fatalf("CDP saw %d part requests, want exactly 2 (one per deferred outlet)", len(reqs))
	}
	var bodies []string
	for id, r := range reqs {
		if body, ok := checkPartRequest(t, ctx, id, r); ok {
			bodies = append(bodies, r.partAddr+":"+body)
		}
	}
	if len(bodies) != 2 {
		t.Fatalf("read %d/2 part bodies through CDP", len(bodies))
	}
}

// checkPartRequest checks the part request id the CDP log saw finished cleanly below High priority, and returns its.
func checkPartRequest(t *testing.T, ctx context.Context, id string, r *netReq) (string, bool) {
	t.Helper()
	if !r.finished {
		t.Errorf("part %s did not reach loadingFinished (failed=%q)", r.partAddr, r.failed)
	}
	if r.failed != "" {
		t.Errorf("part %s loadingFailed: %s (a text() read must finish cleanly)", r.partAddr, r.failed)
		return "", false
	}
	if strings.Contains(r.priority, "High") {
		t.Errorf("part %s resource priority = %q; the parts must not contend with the page's High", r.partAddr, r.priority)
	}
	var body string
	if err := chromedp.Do(ctx, chromedp.Func(func(c context.Context, _ *chromedp.Target) error {
		raw, err := chromedp.Call(c, network.GetResponseBody, network.GetResponseBodyParams{RequestID: network.RequestID(id)})
		if err != nil {
			return err
		}
		body = string(raw.Body)
		return nil
	})); err != nil {
		t.Errorf("part %s: Network.getResponseBody: %v (the DevTools body must survive)", r.partAddr, err)
		return "", false
	}
	if !strings.Contains(body, `data-cui-fill="l:site#`+r.partAddr+`"`) {
		t.Errorf("part %s body = %q, want its fill template", r.partAddr, body)
	}
	return body, true
}

// TestPartLandsBeforePageHeldUntilCommit: a fast part landing while the slow page is still in flight waits in the.
func TestPartLandsBeforePageHeldUntilCommit(t *testing.T) {
	chromedptest.Parallel(t)
	s := newPartsSite(t, 10000)
	pageGate := s.gatePage(t, "/a")

	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	chromedptest.MustDof(t, ctx, "navigate", chromedp.Navigate(s.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`goA`)))
	jsClick(t, ctx, `#goA`)
	// The parts answer instantly; the page is gated. Wait until both
	// parts have been served, then assert the DOM never moved.
	deadline := time.Now().Add(10 * time.Second)
	for s.totalParts() < 2 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if s.totalParts() != 2 {
		t.Fatalf("parts served = %d, want 2", s.totalParts())
	}
	time.Sleep(150 * time.Millisecond) // let any eager (buggy) apply show
	if got := readText(t, ctx, `#aside`); strings.Contains(got, "PART-A") || strings.Contains(got, "SKELETON") {
		t.Errorf("aside before the commit = %q, want the untouched OLD content (a part that lands early must wait in the buffer)", got)
	}
	if got := readText(t, ctx, `#rail`); strings.Contains(got, "PART-A") || strings.Contains(got, "SKELETON") {
		t.Errorf("rail before the commit = %q, want the untouched OLD content", got)
	}
	pageGate()
	waitContains(t, ctx, `#main`, "A-PRIMARY")
	waitContains(t, ctx, `#aside`, "PART-A-ASIDE")
	waitContains(t, ctx, `#rail`, "PART-A-RAIL")
}

// TestSupersededNavAbortsParts: a newer navigation aborts the older one's part requests — CDP reports.
func TestSupersededNavAbortsParts(t *testing.T) {
	chromedptest.Parallel(t)
	s := newPartsSite(t, 10000)
	relAside := s.gatePart(t, "/a|aside")
	relRail := s.gatePart(t, "/a|rail")
	pageA := s.gatePage(t, "/a")

	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	nl := newNetLog(ctx, t)
	chromedptest.MustDof(t, ctx, "navigate", chromedp.Navigate(s.srv.URL+"/"), chromedptest.Send(network.Enable, network.EnableParams{}), chromedp.WaitVisible(chromedp.ID(`goA`)))
	jsClick(t, ctx, `#goA`)
	time.Sleep(200 * time.Millisecond) // both /a parts + page in flight, gated
	jsClick(t, ctx, `#goB`)
	waitContains(t, ctx, `#main`, "B-PRIMARY")

	canceledOf := func() int {
		n := 0
		for _, r := range nl.snapshot() {
			if strings.Contains(r.url, "/a") && strings.Contains(r.failed, "ERR_ABORTED") {
				n++
			}
		}
		return n
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && canceledOf() < 2 {
		time.Sleep(50 * time.Millisecond)
	}
	if n := canceledOf(); n < 2 {
		t.Errorf("superseded /a parts canceled = %d, want 2 (CDP loadingFailed net::ERR_ABORTED)", n)
	}
	// Release the gates so the server handlers return; the client is
	// long gone.
	relAside()
	relRail()
	pageA()
	if got := readText(t, ctx, `#aside`); strings.Contains(got, "PART-A") {
		t.Errorf("aside after supersede = %q; the aborted part leaked", got)
	}
}

// TestPageRedirectDropsParts: a fast part beside a slow page answer that REDIRECTS — the buffered part must never.
func TestPageRedirectDropsParts(t *testing.T) {
	chromedptest.Parallel(t)
	s := newPartsSite(t, 10000)
	s.setPageResp("/a", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Gofastr-Location", "/b")
		w.WriteHeader(http.StatusOK)
	})

	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	chromedptest.MustDof(t, ctx, "navigate", chromedp.Navigate(s.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`goA`)))
	jsClick(t, ctx, `#goA`)
	waitContains(t, ctx, `#main`, "B-PRIMARY")
	waitContains(t, ctx, `#aside`, "PART-B-ASIDE")
	time.Sleep(400 * time.Millisecond) // let the /a part land if it wrongly could
	if got := readText(t, ctx, `#aside`); strings.Contains(got, "PART-A") {
		t.Errorf("aside after a redirecting page = %q; the discarded /a part leaked into the destination", got)
	}
	if n := s.count("part", "/a|aside"); n == 0 {
		t.Error("the /a part was never requested; the click must launch it beside the page")
	}
}

// TestPartFailureContained: a part answering 200 with the region's
// fallback applies it to ITS region only; the page stands, no toast.
func TestPartFailureContained(t *testing.T) {
	chromedptest.Parallel(t)
	s := newPartsSite(t, 10000)
	s.setPartResp("/a|aside", func(w http.ResponseWriter, _ *http.Request) {
		writeHTML(w, `<template data-cui-fill="l:site#aside">CONTAINED-FALLBACK</template>`)
	})
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	chromedptest.MustDof(t, ctx, "navigate", chromedp.Navigate(s.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`goA`)))
	jsClick(t, ctx, `#goA`)
	waitContains(t, ctx, `#aside`, "CONTAINED-FALLBACK")
	waitContains(t, ctx, `#main`, "A-PRIMARY")
	waitContains(t, ctx, `#rail`, "PART-A-RAIL")
	var toast bool
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(
		`!!document.querySelector('.cui-nav-toast.is-visible')`, &toast))
	if toast {
		t.Error("a contained part failure must not show the failure toast")
	}
}

// TestPartLoadingRestoredOnAbort: each part owns its region's loading content; when the navigation is superseded.
func TestPartLoadingRestoredOnAbort(t *testing.T) {
	chromedptest.Parallel(t)
	s := newPartsSite(t, 0) // After 0: the loading parks immediately
	relAside := s.gatePart(t, "/a|aside")
	relRail := s.gatePart(t, "/a|rail")
	s.gatePage(t, "/a") // the /a page never lands; /b flows free

	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	chromedptest.MustDof(t, ctx, "navigate", chromedp.Navigate(s.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`goA`)))
	var btnBefore string
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`(() => {
		window.__btn = document.getElementById('in-aside');
		return window.__btn.isConnected ? 'live' : 'dead';
	})()`, &btnBefore))
	jsClick(t, ctx, `#goA`)
	waitContains(t, ctx, `#aside`, "CLIENT-SKELETON")
	// Supersede: navigate to /c (no deferred outlets of its own, so nothing else will touch the aside) before /a's page or parts land.
	jsClick(t, ctx, `#goC`)
	waitContains(t, ctx, `#main`, "C-PRIMARY")
	// The aborted /a parts' regions restore the parked nodes.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(readText(t, ctx, `#aside`), "OLD-ASIDE") {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if got := readText(t, ctx, `#aside`); !strings.Contains(got, "OLD-ASIDE") {
		t.Errorf("aside after abort = %q, want the parked OLD-ASIDE nodes back (the /c page has no aside fill; only the restore wrote it)", got)
	}
	var btnAfter string
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`window.__btn && window.__btn.isConnected ? 'live' : 'dead'`, &btnAfter))
	if btnBefore == "live" && btnAfter != "live" {
		t.Errorf("the parked aside button did not come back as the SAME node (%s → %s)", btnBefore, btnAfter)
	}
	relAside()
	relRail()
}

// TestPartResetReloadsOnce: parts answering the 409 reset make the runtime reload the URL as a whole document — at.
func TestPartResetReloadsOnce(t *testing.T) {
	chromedptest.Parallel(t)
	s := newPartsSite(t, 10000)
	reset := func(w http.ResponseWriter) {
		w.Header().Set("X-Gofastr-Part-Reset", "1")
		w.WriteHeader(http.StatusConflict)
	}
	s.setPartResp("/a|aside", func(w http.ResponseWriter, _ *http.Request) { reset(w) })
	s.setPartResp("/a|rail", func(w http.ResponseWriter, _ *http.Request) { reset(w) })

	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	chromedptest.MustDof(t, ctx, "navigate", chromedp.Navigate(s.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`goA`)))
	jsClick(t, ctx, `#goA`)
	// The reload lands the /a DOCUMENT; the reset stops there: no loop.
	chromedptest.MustDof(t, ctx, "wait for the /a document", chromedp.WaitVisible(chromedp.ID(`doc-a`)))
	time.Sleep(700 * time.Millisecond) // wait out any would-be second reload
	if n := s.count("doc", "/a"); n != 1 {
		t.Errorf("document loads of /a after reset = %d, want exactly 1 (reload once per navigation)", n)
	}
	if got := readText(t, ctx, `#aside`); strings.Contains(got, "PART-A") {
		t.Errorf("aside after reset = %q; the 409 body must never apply", got)
	}
	var path string
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`location.pathname`, &path))
	if path != "/a" {
		t.Errorf("URL after reset = %s, want /a", path)
	}
}

// TestPartLandingDoesNotSkipPageTransition: the page's commit runs through one view transition; a part landing.
func TestPartLandingDoesNotSkipPageTransition(t *testing.T) {
	chromedptest.Parallel(t)
	s := newPartsSite(t, 10000, true)
	// Gate the parts so they land AFTER the page's commit — the apply
	// path that could wrongly start a second view transition.
	relAside := s.gatePart(t, "/a|aside")
	relRail := s.gatePart(t, "/a|rail")
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	chromedptest.MustDof(t, ctx, "navigate", chromedp.Navigate(s.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`goA`)), chromedp.Evaluate[chromedp.Void](`(() => {
			window.__vtEvents = 0;
			document.addEventListener('gofastr:transition', () => { window.__vtEvents++; });
			return true;
		})()`))
	jsClick(t, ctx, `#goA`)
	waitContains(t, ctx, `#main`, "A-PRIMARY")
	relAside()
	relRail()
	waitContains(t, ctx, `#aside`, "PART-A-ASIDE")
	waitContains(t, ctx, `#rail`, "PART-A-RAIL")
	time.Sleep(300 * time.Millisecond)
	var events int
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`window.__vtEvents`, &events))
	if events != 1 {
		t.Errorf("gofastr:transition events = %d, want exactly 1 (a part never starts a view transition)", events)
	}
}

// TestBackToEntryWithUnlandedParts: Back to an entry whose parts never landed replays what the entry holds and.
func TestBackToEntryWithUnlandedParts(t *testing.T) {
	chromedptest.Parallel(t)
	s := newPartsSite(t, 10000)
	relAside := s.gatePart(t, "/a|aside")
	relRail := s.gatePart(t, "/a|rail")

	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	chromedptest.MustDof(t, ctx, "navigate", chromedp.Navigate(s.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`goA`)))
	jsClick(t, ctx, `#goA`)
	waitContains(t, ctx, `#main`, "A-PRIMARY")
	// The deferred regions hold the server's loading content while
	// their parts stay in flight.
	if got := readText(t, ctx, `#aside`); !strings.Contains(got, "SERVER-aside-SKELETON") {
		t.Errorf("aside with unlanded part = %q, want the loading content meanwhile", got)
	}
	// Supersede (aborts /a's parts), then go Back: the entry replays
	// and re-requests its missing parts.
	jsClick(t, ctx, `#goB`)
	waitContains(t, ctx, `#main`, "B-PRIMARY")
	relAside()
	relRail()
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`history.back()`))
	waitContains(t, ctx, `#main`, "A-PRIMARY")
	waitContains(t, ctx, `#aside`, "PART-A-ASIDE")
	waitContains(t, ctx, `#rail`, "PART-A-RAIL")
	if n := s.count("part", "/a|aside"); n != 2 {
		t.Errorf("aside part requests = %d, want 2 (the unlanded part is re-requested on Back)", n)
	}
}

// TestFailedPartNotCached: a failed part is not stored on the entry;
// returning to the page re-requests it.
func TestFailedPartNotCached(t *testing.T) {
	chromedptest.Parallel(t)
	s := newPartsSite(t, 10000)
	// Two failures: the request and its one retry. The region ends in
	// the error state; the third request (Back) answers.
	var failMu sync.Mutex
	failures := 0
	s.setPartResp("/a|aside", func(w http.ResponseWriter, _ *http.Request) {
		failMu.Lock()
		fail := failures < 2
		if fail {
			failures++
		}
		failMu.Unlock()
		if fail {
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprint(w, "boom")
			return
		}
		writeHTML(w, `<template data-cui-fill="l:site#aside">PART-A-ASIDE</template>`)
	})

	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	chromedptest.MustDof(t, ctx, "navigate", chromedp.Navigate(s.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`goA`)))
	jsClick(t, ctx, `#goA`)
	waitContains(t, ctx, `#main`, "A-PRIMARY")
	// The failed part's region shows the error state; the page and the
	// other part stand.
	waitContains(t, ctx, `#aside`, "This section could not load.")
	waitContains(t, ctx, `#rail`, "PART-A-RAIL")

	jsClick(t, ctx, `#goB`)
	waitContains(t, ctx, `#main`, "B-PRIMARY")
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`history.back()`))
	waitContains(t, ctx, `#main`, "A-PRIMARY")
	waitContains(t, ctx, `#aside`, "PART-A-ASIDE")
	if n := s.count("part", "/a|aside"); n != 3 {
		t.Errorf("aside part requests = %d, want 3 (a failed part is not cached)", n)
	}
}

// TestPrefetchedEntryRequestsParts: hover prefetch fetches the PAGE ONLY (deferred, so its regions carry loading.
func TestPrefetchedEntryRequestsParts(t *testing.T) {
	chromedptest.Parallel(t)
	s := newPartsSite(t, 10000)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	chromedptest.MustDof(t, ctx, "navigate", chromedp.Navigate(s.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`goA`)))
	// A real pointerover on the link triggers the hover prefetch.
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`(() => {
		const a = document.querySelector('#goA');
		a.dispatchEvent(new PointerEvent('pointerover', {bubbles: true}));
		return true;
	})()`))
	// The prefetch fetches the page only: exactly one request to /a
	// with the Defer header and NO part requests.
	deadline := time.Now().Add(10 * time.Second)
	for s.count("page", "/a") < 1 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	time.Sleep(250 * time.Millisecond)
	if n := s.count("page", "/a"); n != 1 {
		t.Fatalf("prefetch page requests = %d, want exactly 1", n)
	}
	if n := s.totalParts(); n != 0 {
		t.Fatalf("prefetch made %d PART requests; hover prefetch fetches the page only", n)
	}
	// The click applies the prefetched entry and requests the parts.
	jsClick(t, ctx, `#goA`)
	waitContains(t, ctx, `#main`, "A-PRIMARY")
	waitContains(t, ctx, `#aside`, "PART-A-ASIDE")
	waitContains(t, ctx, `#rail`, "PART-A-RAIL")
	if n := s.count("page", "/a"); n != 1 {
		t.Errorf("page requests after the click = %d, want 1 (the prefetched entry served it)", n)
	}
}

// TestCacheClearedOnSessionChange: X-Gofastr-Session arriving on a navigation answer is an identity change — the.
func TestCacheClearedOnSessionChange(t *testing.T) {
	chromedptest.Parallel(t)
	s := newPartsSite(t, 10000)
	// The /b page answer carries a fresh session id (the rollover).
	s.setPageResp("/b", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Gofastr-Session", "fresh-session-id")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("X-Gofastr-Partial", "true")
		w.Header().Set("X-Gofastr-Title", "Page")
		w.Header().Set("X-Gofastr-Swap", "l:site")
		w.Header().Set("X-Gofastr-Envelope", "2")
		fmt.Fprint(w, `<template data-cui-fill="l:site">B-PRIMARY</template>`+
			`<template data-cui-fill="l:site#aside">SERVER-aside-SKELETON</template>`)
	})

	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	chromedptest.MustDof(t, ctx, "navigate", chromedp.Navigate(s.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`goA`)))
	jsClick(t, ctx, `#goA`)
	waitContains(t, ctx, `#aside`, "PART-A-ASIDE")
	if n := s.count("page", "/a"); n != 1 {
		t.Fatalf("page requests for /a = %d, want 1", n)
	}
	// The /b navigation carries the session change: the cache drops.
	jsClick(t, ctx, `#goB`)
	waitContains(t, ctx, `#main`, "B-PRIMARY")
	// Back to /a must REFETCH (a replayed entry would be one identity's
	// page under another).
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`history.back()`))
	waitContains(t, ctx, `#main`, "A-PRIMARY")
	if n := s.count("page", "/a"); n != 2 {
		t.Errorf("page requests for /a after Back = %d, want 2 (the session change cleared the cache; the entry must not replay)", n)
	}
}

// TestPartResetWaitsForThePage: a 409 part reset reloads only a page that committed OK.
func TestPartResetWaitsForThePage(t *testing.T) {
	chromedptest.Parallel(t)
	t.Run("error page keeps its page", func(t *testing.T) {
		s := runPartReset(t, false)
		if n := s.count("doc", "/a"); n != 0 {
			t.Errorf("document loads of /a after an error page = %d, want 0 (its parts die with it)", n)
		}
	})
	t.Run("ok page reloads once", func(t *testing.T) {
		s := runPartReset(t, true)
		if n := s.count("doc", "/a"); n != 1 {
			t.Errorf("document loads of /a after an OK page = %d, want 1", n)
		}
	})
}

// partErrorPage answers a navigation with a 500 error page.
func partErrorPage(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("X-Gofastr-Partial", "true")
	w.Header().Set("X-Gofastr-Title", "Error")
	w.Header().Set("X-Gofastr-Swap", "l:site")
	w.Header().Set("X-Gofastr-Envelope", "2")
	w.WriteHeader(http.StatusInternalServerError)
	fmt.Fprint(w, `<template data-cui-fill="l:site">ERROR-PAGE</template>`)
}

// partResetAnswer answers a part request with a reset.
func partResetAnswer(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("X-Gofastr-Part-Reset", "1")
	w.WriteHeader(http.StatusConflict)
}

// runPartReset navigates to /a, whose parts both answer a reset while
// the page is held, then releases the page, an error page unless ok.
func runPartReset(t *testing.T, ok bool) *partsSite {
	s := newPartsSite(t, 10000)
	if !ok {
		s.setPageResp("/a", partErrorPage)
	}
	release := s.gatePage(t, "/a")
	s.setPartResp("/a|aside", partResetAnswer)
	s.setPartResp("/a|rail", partResetAnswer)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	chromedptest.MustDof(t, ctx, "navigate",
		chromedp.Navigate(s.srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`goA`)),
	)
	jsClick(t, ctx, `#goA`)
	// Both resets land while the page is held.
	deadline := time.Now().Add(10 * time.Second)
	for s.count("part", "/a|aside") == 0 || s.count("part", "/a|rail") == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the parts were never requested")
		}
		time.Sleep(20 * time.Millisecond)
	}
	time.Sleep(300 * time.Millisecond)
	if n := s.count("doc", "/a"); n != 0 {
		t.Fatalf("document loads of /a before the page answered = %d, want 0 (a reset waits for the page)", n)
	}
	release()
	if !ok {
		waitContains(t, ctx, `#main`, "ERROR-PAGE")
	}
	time.Sleep(700 * time.Millisecond)
	return s
}

// A deferred part's seed adds to the page's seed; it never replaces it.
func TestPartSeedKeepsPageSeed(t *testing.T) {
	chromedptest.Parallel(t)
	s := newPartsSite(t, 10000)
	envelope := func(seed, primary string, fills ...string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("X-Gofastr-Partial", "true")
			w.Header().Set("X-Gofastr-Swap", "l:site")
			w.Header().Set("X-Gofastr-Envelope", "2")
			fmt.Fprintf(w, `<script type="application/json" id="gofastr-signals-partial">%s</script>`, seed)
			fmt.Fprintf(w, `<template data-cui-fill="l:site">%s</template>`, primary)
			for _, f := range fills {
				fmt.Fprintf(w, `<template data-cui-fill="l:site#%s">SERVER-%s-SKELETON</template>`, f, f)
			}
		}
	}
	s.setPageResp("/a", envelope(`{"p":{"quantity":10}}`, `A-PRIMARY`, "aside", "rail"))
	s.setPageResp("/b", envelope(`{"p":{"quantity":20}}`, `B-PRIMARY`, "aside"))
	s.setPartResp("/a|aside", func(w http.ResponseWriter, _ *http.Request) {
		writeHTML(w, `<script type="application/json" id="gofastr-signals-partial">{"p":{"badge":3}}</script>`+
			`<template data-cui-fill="l:site#aside">PART-A-ASIDE</template>`)
	})

	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	chromedptest.MustDof(t, ctx, "navigate", chromedp.Navigate(s.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`goA`)))
	jsClick(t, ctx, `#goA`)
	waitContains(t, ctx, `#main`, "A-PRIMARY")
	waitContains(t, ctx, `#aside`, "PART-A-ASIDE")
	var badge, back string
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`String(__gofastr.getSignal('badge'))`, &badge), chromedp.Evaluate[chromedp.Void](`__gofastr.invalidate('/a'); true`))
	if badge != "3" {
		t.Fatalf("badge after the part landed = %s, want 3", badge)
	}
	jsClick(t, ctx, `#goB`)
	waitContains(t, ctx, `#main`, "B-PRIMARY")
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`history.back()`))
	waitContains(t, ctx, `#main`, "A-PRIMARY")
	chromedptest.MustDo(t, ctx, chromedp.Sleep(200*time.Millisecond), chromedptest.EvalInto(`String(__gofastr.getSignal('quantity'))`, &back))
	if back != "10" {
		t.Errorf("Back to /a: quantity = %s, want its page seed's 10", back)
	}
}

// A deferred part whose request fails (a proxy 502, a dropped connection) is retried once; a second failure puts its.
func TestPartFailureRetriesThenErrors(t *testing.T) {
	chromedptest.Parallel(t)
	const msg = "This section could not load."
	for _, tc := range []partFailureCase{
		{"retry lands", 1, false, "PART-A-ASIDE", ""},
		{"after commit", 2, false, msg, "error"},
		{"before commit", 2, true, msg, "error"},
	} {
		t.Run(tc.name, func(t *testing.T) { partFailureRetries(t, tc) })
	}
}

type partFailureCase struct {
	name      string
	failures  int
	preCommit bool // the failures land before the page commits
	want      string
	wantState string
}

// asideFailsFirst answers the aside part 502 for its first failures
// requests, then with its fill.
func asideFailsFirst(failures int) http.HandlerFunc {
	var mu sync.Mutex
	failed := 0
	return func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		fail := failed < failures
		if fail {
			failed++
		}
		mu.Unlock()
		if fail {
			http.Error(w, "bad gateway", http.StatusBadGateway)
			return
		}
		writeHTML(w, `<template data-cui-fill="l:site#aside">PART-A-ASIDE</template>`)
	}
}

// partFailureRetries checks the aside part retries once after a failure and then shows tc.want, with the load state.
func partFailureRetries(t *testing.T, tc partFailureCase) {
	s := newPartsSite(t, 10000)
	s.setPartResp("/a|aside", asideFailsFirst(tc.failures))
	var release func()
	if tc.preCommit {
		release = s.gatePage(t, "/a")
	} else {
		release = s.gatePart(t, "/a|aside")
	}
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	chromedptest.MustDof(t, ctx, "navigate",
		chromedp.Navigate(s.srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`goA`)),
	)
	jsClick(t, ctx, `#goA`)
	if tc.preCommit {
		deadline := time.Now().Add(10 * time.Second)
		for s.count("part", "/a|aside") < tc.failures && time.Now().Before(deadline) {
			time.Sleep(30 * time.Millisecond)
		}
		time.Sleep(200 * time.Millisecond)
		release()
		waitContains(t, ctx, `#main`, "A-PRIMARY")
	} else {
		waitContains(t, ctx, `#main`, "A-PRIMARY")
		release()
	}
	waitContains(t, ctx, `#aside`, tc.want)
	waitContains(t, ctx, `#rail`, "PART-A-RAIL")
	var state string
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`document.getElementById('aside').getAttribute('data-cui-loadstate') || ''`, &state))
	if state != tc.wantState {
		t.Errorf("aside data-cui-loadstate = %q, want %q", state, tc.wantState)
	}
	if got := readText(t, ctx, `#aside`); strings.Contains(got, "SKELETON") {
		t.Errorf("aside still holds its loading content: %q", got)
	}
	if n := s.count("part", "/a|aside"); n != 2 {
		t.Errorf("aside part requests = %d, want 2 (the request and one retry)", n)
	}
	if tc.wantState == "" {
		return
	}
	// The next navigation that refills the region drops the state.
	jsClick(t, ctx, `#goB`)
	waitContains(t, ctx, `#aside`, "PART-B-ASIDE")
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`document.getElementById('aside').getAttribute('data-cui-loadstate') || ''`, &state))
	if state != "" {
		t.Errorf("aside data-cui-loadstate = %q after a refill, want none", state)
	}
}

func TestPartsHandlesEnvelopeLoadFailure(t *testing.T) {
	chromedptest.Parallel(t)
	kernel, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/runtime.js" {
			w.Header().Set("Content-Type", "application/javascript")
			fmt.Fprint(w, kernel)
			return
		}
		if strings.HasPrefix(req.URL.Path, "/__gofastr/runtime/") {
			name := strings.TrimSuffix(strings.TrimPrefix(req.URL.Path, "/__gofastr/runtime/"), ".js")
			if name == "envelope" {
				attempts.Add(1)
				http.NotFound(w, req)
				return
			}
			if source, ok := Module(name); ok {
				w.Header().Set("Content-Type", "application/javascript")
				fmt.Fprint(w, source)
				return
			}
			http.NotFound(w, req)
			return
		}
		writeHTML(w, `<!doctype html><head><script>
window.__errors=[];
addEventListener('unhandledrejection',event=>__errors.push(String(event.reason)));
addEventListener('error',event=>{
  if(event.target instanceof HTMLScriptElement && event.target.src.includes('/runtime/envelope.js')) {
    window.__failedEnvelope=true;
    setTimeout(()=>setTimeout(()=>window.__failureSettled=true,0),0);
  }
},true);
</script><script type="application/json" id="gofastr-routes">[{"path":"/","deferred":["l:site#aside"]}]</script></head><body><main>Ready</main><aside data-cui-outlet="l:site#aside">Inline content</aside><script src="/runtime.js"></script></body>`)
	}))
	defer server.Close()
	ctx := chromedptest.Context(t, chromedptest.Reusable())
	var failures []string
	chromedptest.MustDo(t, ctx, chromedp.Navigate(server.URL), chromedp.Poll[chromedp.Void](`!!window.__gofastr?.loadedModules?.parts`), chromedp.Poll[chromedp.Void](`!!window.__failedEnvelope && !!window.__failureSettled`), chromedptest.EvalInto(`window.__errors`, &failures))
	if attempts.Load() == 0 {
		t.Fatal("envelope module was never requested")
	}
	if len(failures) != 0 {
		t.Fatalf("unhandled module rejection: %v", failures)
	}
}

func TestPartsReplayKeepsInlineRegions(t *testing.T) {
	chromedptest.Parallel(t)
	site := newPartsSite(t, 0)
	ctx := chromedptest.Context(t, chromedptest.Reusable())
	var regions []struct {
		ID      string
		Text    string
		Loading bool
	}
	chromedptest.MustDo(t, ctx, chromedp.Navigate(site.srv.URL+"/a"), chromedp.Poll[chromedp.Void](`!!window.__gofastr?.loadedModules?.envelope`), chromedp.Click(chromedp.ID(`goC`)), chromedp.Poll[chromedp.Void](`document.getElementById('main').textContent.includes('C-PRIMARY')`), chromedp.Evaluate[chromedp.Void](`history.back(); true`), chromedp.WaitVisible(chromedp.ID(`doc-a`)), chromedp.Poll[chromedp.Void](`!document.documentElement.hasAttribute('aria-busy')`), chromedptest.EvalInto(`['aside','rail'].map(id => {
			const region = document.getElementById(id);
			return {ID:id, Text:region.textContent, Loading:region.hasAttribute('data-cui-loadstate')};
		})`, &regions))
	if site.totalParts() != 0 {
		t.Fatal("inline replay fetched deferred parts")
	}
	for _, region := range regions {
		want := map[string]string{"aside": "OLD-ASIDEb", "rail": "OLD-RAIL"}[region.ID]
		if region.Text != want {
			t.Errorf("%s replayed text %q, want %q", region.ID, region.Text, want)
		}
		if region.Loading {
			t.Errorf("%s inline replay acquired loading state", region.ID)
		}
	}
}

// sessionReset answers the session-flavoured 409.
func sessionReset(w http.ResponseWriter) {
	w.Header().Set("X-Gofastr-Part-Reset", "session")
	w.WriteHeader(http.StatusConflict)
}

// TestPartSessionResetRetriesOnce: one retry after the page commit, no reload, the part applied; a server that.
func TestPartSessionResetRetriesOnce(t *testing.T) {
	chromedptest.Parallel(t)
	s := newPartsSite(t, 10000)
	// Gate the page answer so the part's session reset lands BEFORE
	// the commit — the wait-for-commit path.
	releasePage := s.gatePage(t, "/a")
	n := 0
	s.setPartResp("/a|aside", func(w http.ResponseWriter, _ *http.Request) {
		n++
		if n == 1 {
			sessionReset(w)
			return
		}
		writeHTML(w, `<template data-cui-fill="l:site#aside">PART-A-ASIDE-RETRY</template>`)
	})

	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	chromedptest.MustDof(t, ctx, "navigate", chromedp.Navigate(s.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`goA`)), chromedp.Evaluate[chromedp.Void](`window.__marker = 42`))
	jsClick(t, ctx, `#goA`)
	// The part resets while the page is in flight; the page then
	// commits and the retry goes out with the fresh session.
	releasePage()
	waitContains(t, ctx, `#main`, "A-PRIMARY")
	waitContains(t, ctx, `#aside`, "PART-A-ASIDE-RETRY")
	time.Sleep(500 * time.Millisecond) // wait out any would-be reload

	if got := s.count("part", "/a|aside"); got != 2 {
		t.Errorf("aside part requests = %d, want exactly 2 (the reset + the one retry)", got)
	}
	if got := s.count("doc", "/a"); got != 0 {
		t.Errorf("document loads of /a = %d, want 0 (a session reset must not reload)", got)
	}
	var marker int
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`window.__marker || 0`, &marker))
	if marker != 42 {
		t.Error("the window marker is gone — the document reloaded")
	}

	// --- the retry also resets: exactly one reload ----------------------
	s2 := newPartsSite(t, 10000)
	s2.setPartResp("/a|aside", func(w http.ResponseWriter, _ *http.Request) { sessionReset(w) })
	s2.setPartResp("/a|rail", func(w http.ResponseWriter, _ *http.Request) { sessionReset(w) })

	ctx2 := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	chromedptest.MustDof(t, ctx2, "navigate (retry-resets rig)", chromedp.Navigate(s2.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`goA`)))
	jsClick(t, ctx2, `#goA`)
	// The reload lands the /a DOCUMENT; the second reset stops there.
	waitContains(t, ctx2, `#doc-a`, "DOC")
	time.Sleep(700 * time.Millisecond) // wait out any would-be second reload
	if got := s2.count("doc", "/a"); got != 1 {
		t.Errorf("document loads of /a after a resetting retry = %d, want exactly 1", got)
	}
	if got := s2.count("part", "/a|aside"); got != 2 {
		t.Errorf("aside part requests = %d, want exactly 2 (the reset + the one retry; no loop)", got)
	}
	var path string
	chromedptest.MustDo(t, ctx2, chromedptest.EvalInto(`location.pathname`, &path))
	if path != "/a" {
		t.Errorf("URL after the resetting retry = %s, want /a", path)
	}
}

// TestPartSessionResetRespectsSupersede: a newer navigation during the retry wait kills the retry — the superseded.
func TestPartSessionResetRespectsSupersede(t *testing.T) {
	chromedptest.Parallel(t)
	s := newPartsSite(t, 10000)
	// /a's page answer stays gated while the part resets (session) and
	// the retry waits for a commit that a newer click must cancel.
	releaseA := s.gatePage(t, "/a")
	s.setPartResp("/a|aside", func(w http.ResponseWriter, _ *http.Request) { sessionReset(w) })

	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	chromedptest.MustDof(t, ctx, "navigate", chromedp.Navigate(s.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`goA`)), chromedp.Evaluate[chromedp.Void](`window.__marker = 42`))
	jsClick(t, ctx, `#goA`)
	// The part has answered the session reset by now (its own request
	// is not gated); the page is still in flight.
	waitFor(t, func() bool { return s.count("part", "/a|aside") >= 1 })
	// The newer navigation supersedes A.
	jsClick(t, ctx, `#goB`)
	waitContains(t, ctx, `#main`, "B-PRIMARY")
	// Releasing A's page answer now must change nothing: its epoch is
	// stale, no commit runs, the pending retry never launches.
	releaseA()
	time.Sleep(600 * time.Millisecond)

	if got := s.count("part", "/a|aside"); got != 1 {
		t.Errorf("aside part requests = %d, want exactly 1 (the superseded navigation's retry must not fire)", got)
	}

	// B's own aside part is the region's content now; A's retried fill
	// must never appear in it.
	if got := readText(t, ctx, `#aside`); got != "PART-B-ASIDE" {
		t.Errorf("aside after supersede = %q, want PART-B-ASIDE (the newer navigation's own part; the superseded retry never fired)", got)
	}
	var marker int
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`window.__marker || 0`, &marker))
	if marker != 42 {
		t.Error("the document reloaded (marker gone)")
	}
	var path string
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`location.pathname`, &path))
	if path != "/b" {
		t.Errorf("URL = %s, want /b (the newer navigation owns the URL)", path)
	}
}

// waitFor polls cond until true (bounded), for server-side counters.
func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(30 * time.Millisecond)
	}
	t.Fatal("condition never became true")
}

// startPollServer wires a chromedp-facing test server with the runtime bundle at /__gofastr/runtime.js, every.
func startPollServer(t *testing.T, pageHTML string, extra map[string]http.HandlerFunc) string {
	t.Helper()

	mux := http.NewServeMux()
	mountRuntimeJS(t, mux)
	for path, h := range extra {
		mux.HandleFunc(path, h)
	}
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		// Fallthrough only when no extra handler matched "/".
		if extra != nil {
			if _, ok := extra["/"]; ok {
				http.NotFound(w, r)
				return
			}
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, pageHTML)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL
}

// pollManifest serves the widget manifest for a polling widget: always mounted bottom-right with no backdrop or.
func pollManifest(name string, pollMs int64) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		enc := json.NewEncoder(w)
		enc.SetEscapeHTML(false)
		_ = enc.Encode([]map[string]any{{
			"hidden": false,
			"cfg": map[string]any{
				"name":          name,
				"position":      "bottom-right",
				"backdrop":      false,
				"closeOnEscape": false,
				"closeOnClick":  false,
				"stylePath":     "/core-ui/widget/" + name + "/style.css",
				"chromePath":    "/core-ui/widget/" + name + "/chrome",
				"statePath":     "/core-ui/widget/" + name + "/state",
				"pollMs":        pollMs,
			},
		}})
	}
}

// spaPartial answers a runtime navigation (X-Gofastr-Navigate) with the partial-document headers — swap, when.
func spaPartial(fetches *atomic.Int32, title, swap, partial, full string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Gofastr-Navigate") == "1" {
			if fetches != nil {
				fetches.Add(1)
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("X-Gofastr-Partial", "true")
			w.Header().Set("X-Gofastr-Title", title)
			if swap != "" {
				w.Header().Set("X-Gofastr-Swap", swap)
			}
			fmt.Fprint(w, partial)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, full)
	}
}

// TestPoll_SwapsRegion proves the load-bearing behavior: a data-cui-poll element fetches data-cui-poll-src on the.
func TestPoll_SwapsRegion(t *testing.T) {
	chromedptest.Parallel(t)
	var mu sync.Mutex
	hits := 0
	page := `<!doctype html><html><head></head><body>
<div id="region" data-cui-poll="5s" data-cui-poll-src="/fresh">stale</div>
<script src="/__gofastr/runtime.js"></script></body></html>`
	base := startPollServer(t, page, map[string]http.HandlerFunc{
		"/fresh": func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			hits++
			n := hits
			mu.Unlock()
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprintf(w, `<span id="hit-%d">fresh-%d</span>`, n, n)
		},
	})

	ctx := chromedptest.Context(t, chromedptest.Reusable())
	var content string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(base+"/"), chromedp.Poll[chromedp.Void](`/fresh-/.test(document.getElementById('region').textContent)`,
		chromedp.WithPollingInterval(200*time.Millisecond)), chromedptest.Into(&content, chromedp.Text(chromedp.CSS(`#region`))))
	mu.Lock()
	got := hits
	mu.Unlock()
	if got < 1 {
		t.Errorf("poll src not fetched; hits=%d", got)
	}
	if !strings.Contains(content, "fresh-") {
		t.Errorf("region innerHTML not swapped; got %q", content)
	}
}

// TestPoll_ClampsIntervalToFiveSeconds locks the clamp + parser via the module's exposed _pollClampedMs test hook.
func TestPoll_ClampsIntervalToFiveSeconds(t *testing.T) {
	chromedptest.Parallel(t)
	page := `<!doctype html><html><head></head><body>
<script src="/__gofastr/runtime.js"></script></body></html>`
	base := startPollServer(t, page, nil)
	ctx := chromedptest.Context(t, chromedptest.Reusable())

	var underFloor, atFloor, aboveFloor, raised float64
	var bad string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(base+"/"), chromedp.Poll[chromedp.Void](`window.__gofastr && window.__gofastr.loadModule`,
		chromedp.WithPollingInterval(100*time.Millisecond)), chromedp.Evaluate[chromedp.Void](`window.__gofastr.loadModule('poll')`), chromedp.Poll[chromedp.Void](`window.__gofastr._pollClampedMs`,
		chromedp.WithPollingInterval(100*time.Millisecond)), chromedptest.EvalInto(`window.__gofastr._pollClampedMs("1s")`, &underFloor), chromedptest.EvalInto(`window.__gofastr._pollClampedMs("5s")`, &atFloor), chromedptest.EvalInto(`window.__gofastr._pollClampedMs("30s")`, &aboveFloor), chromedptest.EvalInto(`window.__gofastr._pollClampedMs("500ms")`, &raised), chromedptest.EvalInto(`String(window.__gofastr._pollClampedMs("garbage"))`, &bad))
	if underFloor != 5000 {
		t.Errorf(`clamp("1s") = %v, want 5000`, underFloor)
	}
	if atFloor != 5000 {
		t.Errorf(`clamp("5s") = %v, want 5000 (at floor)`, atFloor)
	}
	if aboveFloor != 30000 {
		t.Errorf(`clamp("30s") = %v, want 30000 (above floor, unchanged)`, aboveFloor)
	}
	if raised != 5000 {
		t.Errorf(`clamp("500ms") = %v, want 5000 (raised to floor)`, raised)
	}
	if bad != "NaN" {
		t.Errorf(`clamp("garbage") = %q, want "NaN"`, bad)
	}
	for _, tt := range []struct {
		raw  string
		want string
	}{
		{".5m", "30000"},
		{"1.m", "60000"},
		{"0.5m", "30000"},
		{"1h30m", "5400000"},
		{"1.h.5m", "3630000"},
		{"1ns1us1µs1ms1s1m1h", "3661001.002001"},
		{".5s", "5000"},
		{"+5s", "5000"},
		{"+.5s", "5000"},
		{"+1m30s", "90000"},
		{"5\u00b5s", "5000"},
		{"5\u03bcs", "5000"},
		{"50000000\u03bcs", "50000"},
		{"-5s", "NaN"},
		{"++5s", "NaN"},
		{"5s+1s", "NaN"},
		{"+", "NaN"},
		{"+-5s", "NaN"},
		{"", "NaN"},
		{"0s", "NaN"},
		{"-1m", "NaN"},
		{".m", "NaN"},
		{"1..5m", "NaN"},
		{"1m.5", "NaN"},
		{"1m .5s", "NaN"},
		{".5mx", "NaN"},
	} {
		t.Run(tt.raw, func(t *testing.T) {
			raw, _ := json.Marshal(tt.raw)
			var got string
			chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`String(window.__gofastr._pollClampedMs(`+string(raw)+`))`, &got))
			if got != tt.want {
				t.Errorf("clamp(%q) = %s, want %s", tt.raw, got, tt.want)
			}
		})
	}
}

// TestPoll_TeardownOnRemoval proves timers don't leak: after the polled element leaves the DOM, the source endpoint.
func TestPoll_TeardownOnRemoval(t *testing.T) {
	chromedptest.Parallel(t)
	var mu sync.Mutex
	hits := 0
	page := `<!doctype html><html><head></head><body>
<div id="host"><div id="region" data-cui-poll="5s" data-cui-poll-src="/fresh">stale</div></div>
<script src="/__gofastr/runtime.js"></script></body></html>`
	base := startPollServer(t, page, map[string]http.HandlerFunc{
		"/fresh": func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			hits++
			n := hits
			mu.Unlock()
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprintf(w, `<span id="hit">fresh-%d</span>`, n)
		},
	})

	ctx := chromedptest.Context(t, chromedptest.Reusable())
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(base+"/"), chromedp.Poll[chromedp.Void](`/fresh-/.test(document.getElementById('region').textContent)`,
		chromedp.WithPollingInterval(200*time.Millisecond)), chromedp.Evaluate[chromedp.Void](`document.getElementById('host').innerHTML = ''`), chromedp.Sleep(6*time.Second))
	mu.Lock()
	finalHits := hits
	mu.Unlock()
	// Allow exactly 1 hit (the initial tick before removal). Any more
	// means the timer survived the element leaving the DOM.
	if finalHits > 1 {
		t.Errorf("poll src hit after element removal: hits=%d (want ≤1) — timer leaked", finalHits)
	}
}

// TestWidgetPoll_OverwritesSignalsAndStopsOnDismiss drives the widget polling path end-to-end: a widget catalog.
func TestWidgetPoll_OverwritesSignalsAndStopsOnDismiss(t *testing.T) {
	chromedptest.Parallel(t)
	var mu sync.Mutex
	stateHits := 0
	// 1s pollMs, the widget poll path doesn't apply the 5s clamp (only data-cui-poll does), so the test observes.
	const pollMs = 1000

	page := `<!doctype html><html><head></head><body>
<div class="cui-widget cui-pos-bottom-right" data-cui-widget="poller" role="status"><span data-cui-signal="count">0</span></div>
<script src="/__gofastr/runtime.js"></script>
</body></html>`
	widgetsJS, _ := Module("widgets")
	base := startPollServer(t, page, map[string]http.HandlerFunc{
		"/__gofastr/widgets": pollManifest("poller", pollMs),
		"/core-ui/widget/poller/state": func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			stateHits++
			n := stateHits
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"count":%d}`, n)
		},
		"/core-ui/widget/poller/chrome": func(w http.ResponseWriter, r *http.Request) {
			writeHTML(w, `<div class="cui-widget cui-pos-bottom-right" data-cui-widget="poller" role="status"><span data-cui-signal="count">0</span></div>`)
		},
		"/core-ui/widget/poller/style.css": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/css")
		},
		// Override the default /__gofastr/runtime/widgets.js handler so the page gets the REAL widgets module bytes.
		"/__gofastr/runtime/widgets.js": func(w http.ResponseWriter, r *http.Request) {
			writeJS(w, widgetsJS)
		},
	})

	ctx := chromedptest.Context(t, chromedptest.Reusable())

	// Phase 1: let the widget mount + poll for 3 seconds (3 poll ticks at 1s cadence, plus the mount-hydration fetch).
	var snapshot string
	chromedptest.MustDof(t, ctx, "chromedp phase 1", chromedp.Navigate(base+"/"), chromedp.Poll[chromedp.Void](`window.__gofastr?._widgets?.["poller"]`,
		chromedp.WithPollingInterval(100*time.Millisecond)), chromedp.Sleep(3*time.Second), chromedptest.EvalInto(`JSON.stringify({
			val: document.querySelector('[data-cui-signal="count"]')?.textContent,
			sig: window.__gofastr?._signals?.["count"]?.value,
			hasPollStop: typeof window.__gofastr?._widgets?.["poller"]?.pollStop === 'function',
		})`, &snapshot))
	mu.Lock()
	hitsBeforeDismiss := stateHits
	mu.Unlock()

	// Phase 2: dismiss + wait for leaked ticks.
	var postDismiss string
	chromedptest.MustDof(t, ctx, "chromedp phase 2", chromedp.Evaluate[chromedp.Void](`window.__gofastr.closeWidget('poller')`), chromedp.Sleep(2500*time.Millisecond), chromedptest.EvalInto(`JSON.stringify({
			widgetGone: window.__gofastr?._widgets?.["poller"] === undefined,
		})`, &postDismiss))
	mu.Lock()
	hitsAfterDismiss := stateHits
	mu.Unlock()

	// Assert: polling overwrote the signal (count advanced past 0).
	t.Logf("snapshot=%s hitsBefore=%d hitsAfter=%d postDismiss=%s", snapshot, hitsBeforeDismiss, hitsAfterDismiss, postDismiss)

	var state struct {
		Val         string `json:"val"`
		Sig         int    `json:"sig"`
		HasPollStop bool   `json:"hasPollStop"`
	}
	if err := json.Unmarshal([]byte(snapshot), &state); err != nil {
		t.Fatalf("unmarshal snapshot: %v", err)
	}
	if !state.HasPollStop {
		t.Errorf("pollStop not set on widget entry — polling block did not arm")
	}
	if state.Sig < 2 {
		t.Errorf("count signal = %d after 3s, want ≥2 (poll did not overwrite beyond hydration)", state.Sig)
	}
	// After dismiss + 2.5s (enough for ≥2 ticks at 1s cadence if the
	// timer leaked), hits should not have grown significantly.
	delta := hitsAfterDismiss - hitsBeforeDismiss
	if delta > 2 {
		t.Errorf("state endpoint hit %d times after dismiss (want ≤2) — pollStop did not clear timer", delta)
	}
}

// TestWidgetPollNow_RefreshesAfterRPC pins the mutation→authoritative- refresh contract added in #112: after a.
func TestWidgetPollNow_RefreshesAfterRPC(t *testing.T) {
	chromedptest.Parallel(t)
	var mu sync.Mutex
	stateHits := 0

	page := `<!doctype html><html><head></head><body>
<script src="/__gofastr/runtime.js"></script>
</body></html>`
	base := startPollServer(t, page, map[string]http.HandlerFunc{
		"/__gofastr/widgets": pollManifest("bumper", 60000),
		"/core-ui/widget/bumper/state": func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			stateHits++
			n := stateHits
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"count":%d}`, n)
		},
		"/core-ui/widget/bumper/chrome": func(w http.ResponseWriter, r *http.Request) {
			writeHTML(w, `<div class="cui-widget cui-pos-bottom-right" data-cui-widget="bumper" role="status"><span data-cui-signal="count">0</span><button data-cui-rpc="/rpc/bump">Bump</button></div>`)
		},
		"/core-ui/widget/bumper/style.css": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/css")
		},
		"/rpc/bump": func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, `{"ok":true}`)
		},
	})

	ctx := chromedptest.Context(t, chromedptest.Reusable())
	chromedptest.MustDof(t, ctx, "mount", chromedp.Navigate(base+"/"), chromedp.Poll[chromedp.Void](`typeof window.__gofastr?._widgets?.["bumper"]?.pollNow === 'function'`,
		chromedp.WithPollingInterval(100*time.Millisecond)))
	mu.Lock()
	hitsBefore := stateHits // mount hydration
	mu.Unlock()

	var sig int
	chromedptest.MustDof(t, ctx, "rpc click", chromedp.Click(chromedp.CSS(`[data-cui-rpc="/rpc/bump"]`)), chromedp.Sleep(1200*time.Millisecond), chromedptest.EvalInto(`Number(window.__gofastr?._signals?.["count"]?.value ?? 0)`, &sig))
	mu.Lock()
	hitsAfter := stateHits
	mu.Unlock()

	if hitsAfter <= hitsBefore {
		t.Errorf("no /state re-fetch after RPC (hits %d → %d) — pollNow path broken", hitsBefore, hitsAfter)
	}
	if sig < hitsAfter {
		t.Errorf("count signal = %d, want %d — pollNow response not applied to signals", sig, hitsAfter)
	}
}

// TestWidgetPollLargeIntervalNoOverflow pins the round-2 fix for the `| 0` 32-bit overflow: a legitimate long.
func TestWidgetPollLargeIntervalNoOverflow(t *testing.T) {
	chromedptest.Parallel(t)
	var mu sync.Mutex
	stateHits := 0
	const bigMs = 30 * 24 * 60 * 60 * 1000 // 30 days; > math.MaxInt32

	page := `<!doctype html><html><head></head><body><script src="/__gofastr/runtime.js"></script></body></html>`
	base := startPollServer(t, page, map[string]http.HandlerFunc{
		"/__gofastr/widgets": pollManifest("slow", bigMs),
		"/core-ui/widget/slow/state": func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			stateHits++
			mu.Unlock()
			writeJSON(w, `{"count":1}`)
		},
		"/core-ui/widget/slow/chrome": func(w http.ResponseWriter, r *http.Request) {
			writeHTML(w, `<div class="cui-widget cui-pos-bottom-right" data-cui-widget="slow" role="status"><span data-cui-signal="count">0</span></div>`)
		},
		"/core-ui/widget/slow/style.css": func(w http.ResponseWriter, r *http.Request) { w.Header().Set("Content-Type", "text/css") },
	})

	ctx := chromedptest.Context(t, chromedptest.Reusable())
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(base+"/"), chromedp.Poll[chromedp.Void](`typeof window.__gofastr?._widgets?.["slow"]?.pollStop === 'function'`,
		chromedp.WithPollingInterval(100*time.Millisecond)), chromedp.Sleep(2500*time.Millisecond))
	mu.Lock()
	hits := stateHits
	mu.Unlock()
	// Mount hydration fetches /state once; the scheduled poll is a month
	// out. If `| 0` overflowed to a 100ms cadence, we'd see dozens.
	if hits > 2 {
		t.Errorf("/state hit %d times in 2.5s for a 30-day interval — large pollMs collapsed to the 100ms floor (overflow)", hits)
	}
}

// TestPoll_StopsOnTerminalHeader pins issue #192 on the page-level path: a poll-src handler ends the poll by setting.
func TestPoll_StopsOnTerminalHeader(t *testing.T) {
	chromedptest.Parallel(t)
	var mu sync.Mutex
	hits := 0
	page := `<!doctype html><html><head></head><body>
<div id="region" data-cui-poll="5s" data-cui-poll-src="/fresh">stale</div>
<script src="/__gofastr/runtime.js"></script></body></html>`
	base := startPollServer(t, page, map[string]http.HandlerFunc{
		"/fresh": func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			hits++
			n := hits
			mu.Unlock()
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			// The 2nd tick is terminal: emit the stop header AND the final body.
			if n >= 2 {
				w.Header().Set("X-Gofastr-Poll-Stop", "1")
				fmt.Fprintf(w, `<span id="done">completed-%d</span>`, n)
				return
			}
			fmt.Fprintf(w, `<span id="hit">fresh-%d</span>`, n)
		},
	})

	ctx := chromedptest.Context(t, chromedptest.Reusable())
	var finalText string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(base+"/"), chromedp.Poll[chromedp.Void](`/completed-/.test(document.getElementById('region').textContent)`,
		chromedp.WithPollingInterval(200*time.Millisecond)), chromedp.Sleep(6*time.Second), chromedptest.EvalInto(`document.getElementById('region').textContent`, &finalText))
	mu.Lock()
	finalHits := hits
	mu.Unlock()

	if !strings.Contains(finalText, "completed") {
		t.Errorf("terminal body not applied: region=%q", finalText)
	}
	// Exactly 2 hits: tick 1 (non-terminal) + tick 2 (terminal). A 3rd
	// means the timer survived the stop header.
	if finalHits != 2 {
		t.Errorf("/fresh hits = %d, want 2 — poll did not stop on terminal header", finalHits)
	}
}

// TestWidgetPoll_StopsOnTerminalHeader pins issue #192 on the widget path: a Builder.Poll widget whose /state.
func TestWidgetPoll_StopsOnTerminalHeader(t *testing.T) {
	chromedptest.Parallel(t)
	var mu sync.Mutex
	stateHits := 0
	// 1s pollMs, the widget poll path doesn't apply the 5s clamp, so
	// the test observes multiple ticks within the chromedp timeout.
	const pollMs = 1000
	const terminalAt = 3

	page := `<!doctype html><html><head></head><body>
<div class="cui-widget cui-pos-bottom-right" data-cui-widget="jobpoll" role="status"><span data-cui-signal="status">0</span></div>
<script src="/__gofastr/runtime.js"></script>
</body></html>`
	widgetsJS, _ := Module("widgets")
	base := startPollServer(t, page, map[string]http.HandlerFunc{
		"/__gofastr/widgets": pollManifest("jobpoll", pollMs),
		"/core-ui/widget/jobpoll/state": func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			stateHits++
			n := stateHits
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			// Once terminal, the server signals stop on this response.
			if n >= terminalAt {
				w.Header().Set("X-Gofastr-Poll-Stop", "1")
				fmt.Fprint(w, `{"status":"completed"}`)
				return
			}
			fmt.Fprintf(w, `{"status":"running-%d"}`, n)
		},
		"/core-ui/widget/jobpoll/chrome": func(w http.ResponseWriter, r *http.Request) {
			writeHTML(w, `<div class="cui-widget cui-pos-bottom-right" data-cui-widget="jobpoll" role="status"><span data-cui-signal="status">0</span></div>`)
		},
		"/core-ui/widget/jobpoll/style.css": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/css")
		},
		"/__gofastr/runtime/widgets.js": func(w http.ResponseWriter, r *http.Request) {
			writeJS(w, widgetsJS)
		},
	})

	ctx := chromedptest.Context(t, chromedptest.Reusable())

	// Phase 1: wait for the terminal signal to land, proves ≥2 poll
	// ticks fired after mount hydration and the terminal body applied.
	var snapshot string
	chromedptest.MustDof(t, ctx, "chromedp phase 1", chromedp.Navigate(base+"/"), chromedp.Poll[chromedp.Void](`window.__gofastr?._widgets?.["jobpoll"]`,
		chromedp.WithPollingInterval(100*time.Millisecond)), chromedp.Poll[chromedp.Void](`document.querySelector('[data-cui-signal="status"]')?.textContent === 'completed'`,
		chromedp.WithPollingInterval(100*time.Millisecond)), chromedptest.EvalInto(`JSON.stringify({
			val: document.querySelector('[data-cui-signal="status"]')?.textContent,
			hasPollStop: typeof window.__gofastr?._widgets?.["jobpoll"]?.pollStop === 'function',
		})`, &snapshot))
	mu.Lock()
	hitsAtTerminal := stateHits
	mu.Unlock()

	// Phase 2: sleep well past 3 cadences, a leaked timer would have
	// fired /state several more times in this window.
	chromedptest.MustDof(t, ctx, "chromedp phase 2", chromedp.Sleep(3500*time.Millisecond))
	mu.Lock()
	hitsAfter := stateHits
	mu.Unlock()

	t.Logf("snapshot=%s hitsAtTerminal=%d hitsAfter=%d", snapshot, hitsAtTerminal, hitsAfter)

	var state struct {
		Val         string `json:"val"`
		HasPollStop bool   `json:"hasPollStop"`
	}
	if err := json.Unmarshal([]byte(snapshot), &state); err != nil {
		t.Fatalf("unmarshal snapshot: %v", err)
	}
	if state.Val != "completed" {
		t.Errorf("status signal = %q, want \"completed\" (terminal body not applied)", state.Val)
	}
	if !state.HasPollStop {
		t.Errorf("pollStop missing on widget entry — poll loop did not arm")
	}
	// After the terminal tick, /state must not be hit again. The stop
	// is authoritative; growth means the timer survived the header.
	if hitsAfter > hitsAtTerminal {
		t.Errorf("/state hits grew %d → %d after terminal — poll did not stop on header", hitsAtTerminal, hitsAfter)
	}
}

// waitHits blocks until the poll source has been fetched at least n
// times.
func waitHits(t *testing.T, hits *atomic.Int64, n int64) {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for hits.Load() < n {
		if time.Now().After(deadline) {
			t.Fatalf("poll source fetched %d times, want %d", hits.Load(), n)
		}
		time.Sleep(100 * time.Millisecond)
	}
	// The fetch is counted before the browser has applied its body.
	time.Sleep(500 * time.Millisecond)
}

// TestPoll_LeavesAnUnchangedRegionAlone: a response identical to the last one applied must not replace the region's nodes.
func TestPoll_LeavesAnUnchangedRegionAlone(t *testing.T) {
	chromedptest.Parallel(t)
	var hits atomic.Int64
	page := `<!doctype html><html><head></head><body>
<div id="region" data-cui-poll="5s" data-cui-poll-src="/fresh">stale</div>
<script src="/__gofastr/runtime.js"></script></body></html>`
	base := startPollServer(t, page, map[string]http.HandlerFunc{
		"/fresh": func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			writeHTML(w, `<button id="b">same</button>`)
		},
	})

	ctx := chromedptest.Context(t, chromedptest.Reusable())
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(base+"/"), chromedp.Poll[chromedp.Void](`!!document.getElementById('b')`,
		chromedp.WithPollingInterval(200*time.Millisecond)), chromedp.Evaluate[chromedp.Void](`document.getElementById('b').__mark = 'kept'; true`))
	waitHits(t, &hits, 3)
	var mark string
	chromedptest.MustDof(t, ctx, "chromedp", chromedptest.EvalInto(`document.getElementById('b').__mark || ''`, &mark))
	if mark != "kept" {
		t.Errorf("an identical response replaced the region's nodes (mark=%q)", mark)
	}
}

// TestPoll_WaitsWhileFocusIsInside: a region with keyboard focus inside it is not replaced under the person using it.
func TestPoll_WaitsWhileFocusIsInside(t *testing.T) {
	chromedptest.Parallel(t)
	var hits atomic.Int64
	var terminal atomic.Bool
	page := `<!doctype html><html><head></head><body>
<button id="outside">outside</button>
<div id="region" data-cui-poll="5s" data-cui-poll-src="/fresh">stale</div>
<script src="/__gofastr/runtime.js"></script></body></html>`
	base := startPollServer(t, page, map[string]http.HandlerFunc{
		"/fresh": func(w http.ResponseWriter, r *http.Request) {
			n := hits.Add(1)
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			if terminal.Load() {
				w.Header().Set("X-Gofastr-Poll-Stop", "1")
				fmt.Fprint(w, `<button id="b">done</button>`)
				return
			}
			fmt.Fprintf(w, `<button id="b">v%d</button>`, n)
		},
	})

	ctx := chromedptest.Context(t, chromedptest.Reusable())
	var first string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(base+"/"), chromedp.Poll[chromedp.Void](`!!document.getElementById('b')`,
		chromedp.WithPollingInterval(200*time.Millisecond)), chromedp.KeyEvent("\t"), chromedp.KeyEvent("\t"), chromedptest.EvalInto(`document.getElementById('b').textContent`, &first))
	if on := tabStop(t, ctx); on != "b" {
		t.Fatalf("Tab did not reach the button in the region (focus on %q)", on)
	}
	var ticksBefore, ticksAfter int
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`window.__gofastr.pollStatus.ticks`, &ticksBefore))
	seen := hits.Load()
	waitHits(t, &hits, seen+2)
	var held, active string
	chromedptest.MustDof(t, ctx, "chromedp", chromedptest.EvalInto(`window.__gofastr.pollStatus.ticks`, &ticksAfter), chromedptest.EvalInto(`document.getElementById('b').textContent`, &held), chromedptest.EvalInto(`document.activeElement ? document.activeElement.id : ''`, &active))
	if ticksAfter < ticksBefore+2 {
		t.Errorf("pollStatus.ticks went from %d to %d over two held ticks", ticksBefore, ticksAfter)
	}
	if held != first || active != "b" {
		t.Errorf("region replaced under focus: text %q (was %q), focus on %q", held, first, active)
	}

	// Focus leaves: the next tick applies what was held back.
	var after string
	chromedptest.MustDof(t, ctx, "chromedp after blur", chromedp.Evaluate[chromedp.Void](`document.getElementById('outside').focus(); true`), chromedp.Poll[chromedp.Void](fmt.Sprintf(`document.getElementById('b').textContent !== %q`, first),
		chromedp.WithPollingInterval(200*time.Millisecond)), chromedptest.EvalInto(`document.getElementById('b').textContent`, &after), chromedp.KeyEvent("\t"))
	if on := tabStop(t, ctx); on != "b" {
		t.Fatalf("Tab did not return to the button (focus on %q)", on)
	}
	if after == first {
		t.Errorf("region never caught up after focus left")
	}

	// Focus is inside again; the terminal body still lands.
	terminal.Store(true)
	chromedptest.MustDof(t, ctx, "terminal body did not apply while focus was inside", chromedp.Poll[chromedp.Void](`document.getElementById('b').textContent === 'done'`,
		chromedp.WithPollingInterval(200*time.Millisecond),
		chromedp.WithPollingTimeout(30*time.Second)))
}

// tabStop names the focused element and requires it to be keyboard
// focus, the kind the poll holds for.
func tabStop(t *testing.T, ctx context.Context) string {
	t.Helper()
	var id string
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`(function(){var a=document.activeElement; return a && a.matches(':focus-visible') ? a.id : 'not keyboard focus: '+(a ? a.id : '');})()`, &id))
	return id
}

// A mouse click leaves focus on the button it clicked.
func TestPoll_AMouseClickDoesNotFreezeTheRegion(t *testing.T) {
	chromedptest.Parallel(t)
	var hits atomic.Int64
	page := `<!doctype html><html><head></head><body>
<div id="region" data-cui-poll="5s" data-cui-poll-src="/fresh">stale</div>
<script src="/__gofastr/runtime.js"></script></body></html>`
	base := startPollServer(t, page, map[string]http.HandlerFunc{
		"/fresh": func(w http.ResponseWriter, r *http.Request) {
			n := hits.Add(1)
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprintf(w, `<button id="b">v%d</button> <a href="/x">row %d</a>`, n, n)
		},
	})
	ctx := chromedptest.Context(t, chromedptest.Reusable())
	var first string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(base+"/"), chromedp.Poll[chromedp.Void](`!!document.getElementById('b')`, chromedp.WithPollingInterval(200*time.Millisecond)), chromedp.Click(chromedp.CSS(`#b`)), chromedptest.EvalInto(`document.getElementById('b').textContent`, &first))
	seen := hits.Load()
	waitHits(t, &hits, seen+2)
	var now, active string
	var ticks int
	chromedptest.MustDof(t, ctx, "chromedp", chromedptest.EvalInto(`document.getElementById('b').textContent`, &now), chromedptest.EvalInto(`document.activeElement ? document.activeElement.id : ''`, &active), chromedptest.EvalInto(`window.__gofastr.pollStatus.ticks`, &ticks))
	if now == first {
		t.Errorf("a click on a button froze the region at %q", now)
	}
	if active != "b" {
		t.Errorf("focus went to %q after the swap, want back on the button with the same id", active)
	}
	if ticks < 3 {
		t.Errorf("pollStatus.ticks = %d after three fetches", ticks)
	}
}

// A region something else redrew is written again even when the server answers what it answered before: "the same.
func TestPoll_ResyncsARegionSomethingElseChanged(t *testing.T) {
	chromedptest.Parallel(t)
	var hits atomic.Int64
	page := `<!doctype html><html><head></head><body>
<div id="region" data-cui-poll="5s" data-cui-poll-src="/fresh">stale</div>
<script src="/__gofastr/runtime.js"></script></body></html>`
	base := startPollServer(t, page, map[string]http.HandlerFunc{
		"/fresh": func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			writeHTML(w, `<span id="s">Paused: no</span>`)
		},
	})
	ctx := chromedptest.Context(t, chromedptest.Reusable())
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(base+"/"), chromedp.Poll[chromedp.Void](`!!document.getElementById('s')`, chromedp.WithPollingInterval(200*time.Millisecond)))
	// One unchanged tick first, so the redraw lands on a settled region.
	waitHits(t, &hits, hits.Load()+1)
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`document.getElementById('region').innerHTML = '<span id="s">Paused: yes</span>'; true`))
	waitHits(t, &hits, hits.Load()+2)
	var text string
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`document.getElementById('s').textContent`, &text))
	if text != "Paused: no" {
		t.Errorf("the region still shows %q after two polls answering \"Paused: no\"", text)
	}
}

// A hold has an end: a caret left in a field does not stop the region
// for good. After MAX_HELD ticks it is brought up to date.
func TestPoll_AHoldEnds(t *testing.T) {
	chromedptest.Parallel(t)
	var hits atomic.Int64
	page := `<!doctype html><html><head></head><body>
<div id="region" data-cui-poll="5s" data-cui-poll-src="/fresh">stale</div>
<script src="/__gofastr/runtime.js"></script></body></html>`
	base := startPollServer(t, page, map[string]http.HandlerFunc{
		"/fresh": func(w http.ResponseWriter, r *http.Request) {
			n := hits.Add(1)
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprintf(w, `<input id="f" value=""><span id="v">v%d</span>`, n)
		},
	})
	ctx := chromedptest.Context(t, chromedptest.Reusable())
	var first string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(base+"/"), chromedp.Poll[chromedp.Void](`!!document.getElementById('f')`, chromedp.WithPollingInterval(200*time.Millisecond)), chromedptest.EvalInto(`document.getElementById('f').focus(); document.getElementById('v').textContent`, &first))
	seen := hits.Load()
	waitHits(t, &hits, seen+3)
	var held string
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`document.getElementById('v').textContent`, &held))
	if held != first {
		t.Fatalf("a field with the caret in it was replaced after three ticks (%q, was %q)", held, first)
	}
	// Six held ticks, then the seventh applies.
	waitHits(t, &hits, seen+7)
	var after, active string
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`document.getElementById('v').textContent`, &after), chromedptest.EvalInto(`document.activeElement ? document.activeElement.id : ''`, &active))
	if after == first {
		t.Errorf("the region is still held at %q after seven ticks", after)
	}
	if active != "f" {
		t.Errorf("focus went to %q when the hold ended, want back in the field", active)
	}
}

// TestPoll_PausesOffScreen: a region far below the viewport is not fetched while it stays there, and a tick that.
func TestPoll_PausesOffScreen(t *testing.T) {
	chromedptest.Parallel(t)
	var hits atomic.Int64
	page := `<!doctype html><html><head></head><body>
<div style="height:20000px">spacer</div>
<div id="region" data-cui-poll="5s" data-cui-poll-src="/fresh">stale</div>
<script src="/__gofastr/runtime.js"></script></body></html>`
	base := startPollServer(t, page, map[string]http.HandlerFunc{
		"/fresh": func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			writeHTML(w, `fresh`)
		},
	})

	ctx := chromedptest.Context(t, chromedptest.Reusable())
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(base+"/"), chromedp.Poll[chromedp.Void](`!!(window.__gofastr && window.__gofastr.loadedModules && window.__gofastr.loadedModules.poll)`,
		chromedp.WithPollingInterval(100*time.Millisecond)))
	// Two full cadences: an on-screen region would have been fetched.
	time.Sleep(11 * time.Second)
	if n := hits.Load(); n != 0 {
		t.Fatalf("an off-screen region was fetched %d times", n)
	}
	start := time.Now()
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Evaluate[chromedp.Void](`document.getElementById('region').scrollIntoView(); true`))
	waitHits(t, &hits, 1)
	if took := time.Since(start); took > 3*time.Second {
		t.Errorf("the overdue tick waited %v after the region came into view", took)
	}
}

// A poll region that leaves the page and comes back polls again.
func TestPollRegionReinsertedPollsAgain(t *testing.T) {
	chromedptest.Parallel(t)
	var hits atomic.Int32
	base := startPollServer(t, `<!doctype html><html><head></head><body>
<div id="host"><div id="region" data-cui-poll="5s" data-cui-poll-src="/fresh">stale</div></div>
<span id="ready">ready</span>
<script src="/__gofastr/runtime.js"></script></body></html>`, map[string]http.HandlerFunc{
		"/fresh": func(w http.ResponseWriter, _ *http.Request) {
			n := hits.Add(1)
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprintf(w, "fresh %d", n)
		},
	})
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/"),
		chromedp.WaitVisible(chromedp.ID(`ready`)),
		chromedp.Poll[chromedp.Void](`!!(window.__gofastr.loadedModules || {}).poll`, chromedp.WithPollingTimeout(10*time.Second)),
		// Detach, then let an unrelated insertion run the scanner's
		// reclaim pass, which tears the detached region down.
		chromedp.Evaluate[chromedp.Void](`window.__region = document.getElementById('region'); window.__region.remove(); true`),
		chromedp.Sleep(50*time.Millisecond),
		chromedp.Evaluate[chromedp.Void](`document.body.appendChild(document.createElement('div')); true`),
		chromedp.Sleep(50*time.Millisecond),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('host').appendChild(window.__region); true`),
		chromedp.Poll[chromedp.Void](`document.getElementById('region').textContent.indexOf('fresh') === 0`, chromedp.WithPollingTimeout(9*time.Second)),
	); err != nil {
		t.Fatalf("the re-inserted region never polled again (%d fetches): %v", hits.Load(), err)
	}
}

// A region the server stopped (#192, X-Gofastr-Poll-Stop) stays stopped through a later rescan: only a region that.
func TestPollStoppedRegionStaysStoppedOnRescan(t *testing.T) {
	chromedptest.Parallel(t)
	var hits atomic.Int32
	base := startPollServer(t, `<!doctype html><html><head></head><body>
<div id="region" data-cui-poll="5s" data-cui-poll-src="/fresh">stale</div>
<span id="ready">ready</span>
<script src="/__gofastr/runtime.js"></script></body></html>`, map[string]http.HandlerFunc{
		"/fresh": func(w http.ResponseWriter, _ *http.Request) {
			n := hits.Add(1)
			w.Header().Set("X-Gofastr-Poll-Stop", "1")
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprintf(w, "done %d", n)
		},
	})
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(base+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)), chromedp.Poll[chromedp.Void](`document.getElementById('region').textContent === 'done 1'`, chromedp.WithPollingTimeout(9*time.Second)), chromedp.Evaluate[chromedp.Void](`window.__gofastr._moduleScanners.poll(document); true`), chromedp.Sleep(6500*time.Millisecond))
	if n := hits.Load(); n != 1 {
		t.Fatalf("a stopped region fetched %d times after a rescan, want 1", n)
	}
}

// A widget poll skips a key whose value did not change, so an unchanged count does not re-render or flash its badge.
func TestPollSkipsUnchangedObject(t *testing.T) {
	chromedptest.Parallel(t)
	js, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	var changed atomic.Bool
	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, _ *http.Request) {
		writeJS(w, js)
	})
	mux.HandleFunc("/state", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if changed.Load() {
			fmt.Fprint(w, `{"order":{"id":7,"lines":[1,2,3]},"count":2}`)
			return
		}
		fmt.Fprint(w, `{"order":{"id":7,"lines":[1,2]},"count":2}`)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		writeHTML(w, `<!doctype html><html><head>
  <script type="application/json" id="gofastr-signals">{"order":{"id":7,"lines":[1,2]},"count":2}</script>
</head><body>
  <main role="main" tabindex="-1">
    <span id="order" data-cui-signal="order" data-cui-flash-on-update>{"id":7,"lines":[1,2]}</span>
    <span id="count" data-cui-signal="count" data-cui-flash-on-update>2</span>
  </main>
  <span id="ready">ready</span>
  <script src="/__gofastr/runtime.js"></script>
  <script>
    window.__writes = { order: 0, count: 0 };
    for (const key of ['order', 'count']) {
      new MutationObserver((records) => { window.__writes[key] += records.length; })
        .observe(document.getElementById(key), { childList: true, characterData: true, subtree: true, attributes: true });
    }
    __gofastr.loadModule('poll').then(() => {
      window.__writes = { order: 0, count: 0 };
      __gofastr._widgetPoll({ name: 'orders', statePath: '/state', pollMs: 100 }, {});
      window.__ready = true;
    });
  </script>
</body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var unchanged, after string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)), chromedp.Poll[chromedp.Void](`window.__ready === true && (__gofastr.pollStatus || {}).ticks >= 4`, chromedp.WithPollingTimeout(10*time.Second)), chromedptest.EvalInto(`JSON.stringify(window.__writes)`, &unchanged))
	if unchanged != `{"order":0,"count":0}` {
		t.Fatalf("bound nodes written on unchanged polls = %s, want none", unchanged)
	}
	changed.Store(true)
	chromedptest.MustDof(t, ctx, "a changed object did not render", chromedp.Poll[chromedp.Void](`document.getElementById('order').textContent.includes('[1,2,3]')`, chromedp.WithPollingTimeout(10*time.Second)), chromedptest.EvalInto(`(() => { const ticks = __gofastr.pollStatus.ticks; return new Promise((done) => { const wait = () => (__gofastr.pollStatus.ticks >= ticks + 3 ? done(JSON.stringify(window.__writes)) : setTimeout(wait, 50)); wait(); }); })()`, &after, chromedp.EvalAwaitPromise))
	var writes struct{ Order, Count int }
	if err := json.Unmarshal([]byte(after), &writes); err != nil {
		t.Fatal(err)
	}
	if writes.Order == 0 || writes.Count != 0 {
		t.Fatalf("writes after one change = %s, want order written and count untouched", after)
	}
}
