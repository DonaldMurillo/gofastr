package main

import (
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/DonaldMurillo/gofastr/internal/wasmhost"
	"github.com/DonaldMurillo/gofastr/internal/wasmhost/wasmtest"
	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/serviceworker"
	"github.com/chromedp/chromedp"
)

// TestRunsInABrowserWithNoServer signs in, watches a change in one tab reach
// another, and finds it kept after the static host is gone and the browser has
// stopped the app.
//
//gofastr:test-reads internal/wasmhost/
//gofastr:test-reads framework/internal/jshost/
//gofastr:test-reads sqlite/internal/wasmdriver/
//gofastr:test-reads internal/jspromise/
func TestRunsInABrowserWithNoServer(t *testing.T) {
	files, err := wasmhost.Browser(wasmtest.Build(t, "."), nil)
	if err != nil {
		t.Fatal(err)
	}
	host := httptest.NewServer(wasmtest.StaticHost(files))
	defer host.Close()

	ctx := chromedptest.Context(t, chromedptest.WindowSize(desktop[0], desktop[1]), chromedptest.Timeout(240*time.Second))
	one := &tab{t: t, b: &booted{base: host.URL}, ctx: ctx, net: listen(ctx), name: "one"}
	chromedptest.MustDo(t, ctx, chromedptest.Send(network.Enable, network.EnableParams{}))
	button := `[...document.querySelectorAll('button')].find(b => b.textContent.includes('Continue as Ana Alvarez'))`
	chromedptest.MustDo(t, ctx, chromedp.Navigate(host.URL+"/sign-in"))
	if err := chromedptest.Poll(ctx, `!!window.__gofastr && !!`+button, 60*time.Second); err != nil {
		t.Fatalf("the first visit did not reach the app: %v; the page says %s", err, evalT[string](one, `document.body.innerText`))
	}
	one.do(`setTimeout(() => ` + button + `.click())`)
	one.until(`location.pathname === '/' && document.readyState === 'complete' && !!document.querySelector('main')`)
	if cookies := evalT[string](one, `document.cookie`); strings.Contains(cookies, "session") {
		t.Errorf("a script reads the session cookie: %s", cookies)
	}

	link := func(text string) string {
		return `[...document.querySelectorAll('main a')].find(a => a.textContent.includes('` + text + `'))`
	}
	project := evalT[string](one, link("API Gateway")+`.getAttribute('href')`)
	one.visit(project)
	issue := evalT[string](one, link("Rate limit the public endpoints")+`.getAttribute('href')`)
	id := issue[strings.LastIndex(issue, "/")+1:]

	other, cancel := chromedp.NewContext(ctx)
	defer cancel()
	two := &tab{t: t, b: one.b, ctx: other, net: listen(other), name: "two"}
	chromedptest.MustDo(t, other, chromedptest.Send(network.Enable, network.EnableParams{}))
	two.visit(issue)
	two.liveReady()
	if got := evalT[string](two, field(id, "status")); !strings.HasPrefix(got, "In progress") {
		t.Fatalf("the issue starts as %q", got)
	}
	one.visit(issue)
	one.liveReady()
	one.do(pick(id, "status", "done"))
	one.until(field(id, "status") + `.startsWith('Done')`)
	two.until(field(id, "status") + `.startsWith('Done')`)

	host.Close()
	chromedptest.MustDo(t, ctx,
		chromedptest.Send(serviceworker.Enable, cdp.Empty{}),
		chromedptest.Send(serviceworker.StopAllWorkers, cdp.Empty{}))
	one.visit(issue)
	if got := evalT[string](one, field(id, "status")); !strings.HasPrefix(got, "Done") {
		t.Errorf("after a restart the issue is %q, want Done", got)
	}
}

// TestRunsInADurableObject signs in, changes an issue, and finds both kept in
// a new object over the same storage.
//
//gofastr:test-reads internal/wasmhost/
//gofastr:test-reads framework/internal/jshost/
//gofastr:test-reads sqlite/internal/wasmdriver/
//gofastr:test-reads internal/jspromise/
func TestRunsInADurableObject(t *testing.T) {
	wasmtest.Node(t)
	script, err := os.ReadFile("testdata/worker.test.mjs")
	if err != nil {
		t.Fatal(err)
	}
	wasmtest.Worker(t, wasmtest.Build(t, "."), string(script))
}
