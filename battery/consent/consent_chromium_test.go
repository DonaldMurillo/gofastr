//go:build chromium

package consent

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

const (
	consentForm = `document.querySelector('form[action="/__gofastr/consent"]')`
	pageReady   = `document.readyState === 'complete' && !!window.__gofastr`
	watchPolicy = `window.__v=[];document.addEventListener('securitypolicyviolation',e=>window.__v.push(e.violatedDirective+' '+e.blockedURI),true);`
	acceptAll   = `button[name="choice"][value="accept"]`
	rejectAll   = `button[name="choice"][value="reject"]`
)

// browserState is what the visitor's page shows and has run.
type browserState struct {
	Path       string   `json:"path"`
	Banner     bool     `json:"banner"`
	Probe      int      `json:"probe"`
	Violations []string `json:"violations"`
}

const readState = `({path: location.pathname, banner: !!` + consentForm + `, probe: window.__probe || 0, violations: window.__v})`

// pollPage waits for js to be true. A choice replaces the document, which
// ends any evaluation in it, so a failed one is tried again.
func pollPage(js string) chromedp.Action[chromedp.Void] {
	return chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
		for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
			var ok bool
			if err := chromedp.Do(ctx, chromedptest.EvalInto(`!!(`+js+`)`, &ok)); err == nil && ok {
				return nil
			}
		}
		return errors.New("never true: " + js)
	})
}

// slowSite serves a consent site, counts the gated script's fetches and
// holds back one choice while slowNext is set.
type slowSite struct {
	*httptest.Server
	fetched  atomic.Int32
	slowNext atomic.Bool
}

func newSlowSite(t *testing.T) *slowSite {
	app, _ := consentSite(t, New(testConfig()))
	s, h := &slowSite{}, app.Router()
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == probePath {
			s.fetched.Add(1)
		}
		if r.Method == http.MethodPost && r.URL.Path == Path && s.slowNext.CompareAndSwap(true, false) {
			time.Sleep(700 * time.Millisecond)
		}
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(s.Close)
	return s
}

// Under the default CSP with Trusted Types, a gated script is not fetched
// before consent and runs once on every page after Accept all. The
// visitor comes back to the page they answered on.
func TestConsentInTheBrowser(t *testing.T) {
	site := newSlowSite(t)
	ctx := chromedptest.Context(t)
	var before, accepted, next browserState
	chromedptest.MustDof(t, ctx, "first load",
		chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
			_, err := chromedp.Call(ctx, page.AddScriptToEvaluateOnNewDocument, page.AddScriptToEvaluateOnNewDocumentParams{Source: watchPolicy})
			return err
		}),
		chromedp.Navigate(site.URL+"/"),
		pollPage(pageReady),
		chromedptest.EvalInto(readState, &before),
	)
	if !before.Banner || before.Probe != 0 || site.fetched.Load() != 0 {
		t.Fatalf("before a choice: %+v, script fetched %d times", before, site.fetched.Load())
	}
	chromedptest.MustDof(t, ctx, "accept all after a client navigation",
		chromedp.Click(chromedp.ID("to-pricing")),
		pollPage(`location.pathname === '/pricing' && document.querySelector('[name=return]')?.value === '/pricing'`),
		chromedp.Click(chromedp.CSS(acceptAll)),
		pollPage(pageReady+` && window.__probe === 1 && !`+consentForm),
		chromedptest.EvalInto(readState, &accepted),
		chromedp.Navigate(site.URL+"/"),
		pollPage(pageReady+` && window.__probe === 1`),
		chromedptest.EvalInto(readState, &next),
	)
	if accepted.Path != "/pricing" {
		t.Errorf("Accept all on /pricing came back to %s", accepted.Path)
	}
	for name, s := range map[string]browserState{"after Accept all": accepted, "on the next page": next} {
		if s.Banner || s.Probe != 1 || len(s.Violations) > 0 {
			t.Errorf("%s: %+v", name, s)
		}
	}
}

// A gated script never runs after Reject all, even one clicked while an
// Accept is still on its way.
func TestRejectBeatsAPendingAccept(t *testing.T) {
	site := newSlowSite(t)
	ctx := chromedptest.Context(t)
	var rejected browserState
	chromedptest.MustDof(t, ctx, "reject all while an accept is pending",
		chromedp.Navigate(site.URL+"/"),
		pollPage(pageReady+` && !!`+consentForm),
		chromedp.Func(func(context.Context, *chromedp.Target) error { site.slowNext.Store(true); return nil }),
		chromedp.Evaluate[chromedp.Void](`setTimeout(() => document.querySelector('`+acceptAll+`').click(), 0); setTimeout(() => document.querySelector('`+rejectAll+`').click(), 200)`),
		pollPage(``+pageReady+` && !`+consentForm),
		chromedp.Sleep(900*time.Millisecond),
		chromedp.Navigate(site.URL+"/"),
		pollPage(pageReady),
		chromedptest.EvalInto(readState, &rejected),
	)
	if site.slowNext.Load() {
		t.Fatal("the pending Accept never reached the server")
	}
	if rejected.Banner || rejected.Probe != 0 || site.fetched.Load() != 0 {
		t.Errorf("after Reject all: %+v, script fetched %d times", rejected, site.fetched.Load())
	}
}

// Enter on a ticked box saves it, in the banner's disclosure and on the
// settings page: it presses the form's first button.
func TestEnterSavesTheTickedBox(t *testing.T) {
	site := newSlowSite(t)
	const box = `document.querySelector('input[name="grant.analytics"]')`
	for path, open := range map[string]string{"/": `document.querySelector('details').open = true`, "/cookies": `0`} {
		ctx := chromedptest.Context(t)
		var after browserState
		chromedptest.MustDof(t, ctx, "press Enter on "+path,
			chromedp.Navigate(site.URL+path),
			pollPage(pageReady+` && !!`+box),
			chromedp.Evaluate[chromedp.Void](open+`; `+box+`.click(); `+box+`.focus()`),
			chromedp.KeyEvent(kb.Enter),
			pollPage(pageReady+` && window.__probe === 1`),
			chromedptest.EvalInto(readState, &after),
		)
		if after.Path != path || after.Probe != 1 {
			t.Errorf("after Enter on %s: %+v", path, after)
		}
	}
}
