package runtime

import (
	"context"
	"fmt"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestEarlyPartWaitsForSheet: a deferred part lands only once the component sheets it renders have loaded, so a part.
func TestEarlyPartWaitsForSheet(t *testing.T) {
	t.Parallel()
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

	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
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
	t.Parallel()
	s := newPartsSite(t, 10000)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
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
	t.Parallel()
	s := newPartsSite(t, 10000)
	pageGate := s.gatePage(t, "/a")

	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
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
	t.Parallel()
	s := newPartsSite(t, 10000)
	relAside := s.gatePart(t, "/a|aside")
	relRail := s.gatePart(t, "/a|rail")
	pageA := s.gatePage(t, "/a")

	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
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
	t.Parallel()
	s := newPartsSite(t, 10000)
	s.setPageResp("/a", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Gofastr-Location", "/b")
		w.WriteHeader(http.StatusOK)
	})

	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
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
	t.Parallel()
	s := newPartsSite(t, 10000)
	s.setPartResp("/a|aside", func(w http.ResponseWriter, _ *http.Request) {
		writeHTML(w, `<template data-cui-fill="l:site#aside">CONTAINED-FALLBACK</template>`)
	})
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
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
	t.Parallel()
	s := newPartsSite(t, 0) // After 0: the loading parks immediately
	relAside := s.gatePart(t, "/a|aside")
	relRail := s.gatePart(t, "/a|rail")
	s.gatePage(t, "/a") // the /a page never lands; /b flows free

	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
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
	t.Parallel()
	s := newPartsSite(t, 10000)
	reset := func(w http.ResponseWriter) {
		w.Header().Set("X-Gofastr-Part-Reset", "1")
		w.WriteHeader(http.StatusConflict)
	}
	s.setPartResp("/a|aside", func(w http.ResponseWriter, _ *http.Request) { reset(w) })
	s.setPartResp("/a|rail", func(w http.ResponseWriter, _ *http.Request) { reset(w) })

	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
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
	t.Parallel()
	s := newPartsSite(t, 10000, true)
	// Gate the parts so they land AFTER the page's commit — the apply
	// path that could wrongly start a second view transition.
	relAside := s.gatePart(t, "/a|aside")
	relRail := s.gatePart(t, "/a|rail")
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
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
	t.Parallel()
	s := newPartsSite(t, 10000)
	relAside := s.gatePart(t, "/a|aside")
	relRail := s.gatePart(t, "/a|rail")

	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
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
	t.Parallel()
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

	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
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
	t.Parallel()
	s := newPartsSite(t, 10000)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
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
	t.Parallel()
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

	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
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
	t.Parallel()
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
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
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
	t.Parallel()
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

	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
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
	t.Parallel()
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
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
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
	t.Parallel()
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
	ctx := chromedptest.Context(t)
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
	t.Parallel()
	site := newPartsSite(t, 0)
	ctx := chromedptest.Context(t)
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
	t.Parallel()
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

	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second))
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

	ctx2 := chromedptest.Context(t, chromedptest.Timeout(90*time.Second))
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
	t.Parallel()
	s := newPartsSite(t, 10000)
	// /a's page answer stays gated while the part resets (session) and
	// the retry waits for a commit that a newer click must cancel.
	releaseA := s.gatePage(t, "/a")
	s.setPartResp("/a|aside", func(w http.ResponseWriter, _ *http.Request) { sessionReset(w) })

	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second))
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
