package headless

// A persistent disclosure's arrival state has one rule, applied by the
// runtime's boot pass and again when headless-disclosure hydrates: open
// while it holds the current page's data-cui-activelink link, else as the
// session stored it. The two passes once read different selectors, so a
// group holding a hand-marked aria-current link painted open at boot and
// shut when the module loaded.

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/core-ui/runtime"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

func TestE2E_PersistedDisclosureBootMatchesHydration(t *testing.T) {
	t.Parallel()
	owned := Disclosure(DisclosureProps{ID: "owned", Summary: render.Text("Owned"), Open: true, PersistKey: "parity:owned",
		Content: render.Raw(`<a href="/" data-cui-activelink aria-current="page">Here</a>`)}, nil)
	hand := Disclosure(DisclosureProps{ID: "hand", Summary: render.Text("Hand"), Open: true, PersistKey: "parity:hand",
		Content: render.Raw(`<a href="/elsewhere" aria-current="page">Hand-marked</a>`)}, nil)
	// Every change to either group's open state, and whether
	// headless-disclosure had loaded when it happened.
	watch := `<script>window.__opens = []; new MutationObserver((ms) => { for (const m of ms) {` +
		`const was = m.oldValue !== null, now = m.target.hasAttribute('open');` +
		`if (was !== now) window.__opens.push({id: m.target.id, now, mod: !!(window.__gofastr && window.__gofastr.loadedModules && window.__gofastr.loadedModules['headless-disclosure'])});` +
		`} }).observe(document.querySelector('main'), {subtree: true, attributes: true, attributeFilter: ['open'], attributeOldValue: true});</script>`
	b := startBehaviorServer(t, string(owned)+string(hand)+watch)
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, disclosureLoaded) {
		t.Fatal("module never loaded")
	}
	// The session stored both groups closed; reload so the boot pass and
	// the module both read it.
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](`sessionStorage.setItem('gofastr.disclosure.' + encodeURIComponent('parity:owned'), '0');`+
			`sessionStorage.setItem('gofastr.disclosure.' + encodeURIComponent('parity:hand'), '0')`),
		chromedp.Reload(),
		chromedp.WaitVisible(chromedp.ID(`ready`)),
	); err != nil {
		t.Fatal(err)
	}
	if !pollTrue(ctx, disclosureLoaded) {
		t.Fatal("module never loaded after the reload")
	}
	time.Sleep(300 * time.Millisecond)
	var got struct {
		Owned bool             `json:"owned"`
		Hand  bool             `json:"hand"`
		Opens []map[string]any `json:"opens"`
	}
	if err := chromedp.Do(ctx, chromedptest.EvalInto(`({owned: document.getElementById('owned').open, hand: document.getElementById('hand').open, opens: window.__opens})`, &got)); err != nil {
		t.Fatal(err)
	}
	if !got.Owned {
		t.Error("the group holding the current data-cui-activelink link is closed; want it open over the stored state")
	}
	if got.Hand {
		t.Error("the group holding only a hand-marked aria-current link is open; want the stored closed state")
	}
	for _, o := range got.Opens {
		if o["mod"] == true {
			t.Errorf("hydration changed group %v to open=%v after the boot pass settled it: the two passes disagree (changes: %v)", o["id"], o["now"], got.Opens)
		}
	}
}

// embedDisclosureServer serves a page holding a plain and a persistent
// disclosure under the embed composition, collecting page errors in
// window.__errs.
func embedDisclosureServer(t *testing.T) *httptest.Server {
	t.Helper()
	js, err := runtime.EmbedJS()
	if err != nil {
		t.Fatal(err)
	}
	block := runtime.BehaviorsJSON()
	if block == nil {
		t.Fatal("runtime.BehaviorsJSON returned nil: the headless behaviours are not registered in this binary")
	}
	plain := Disclosure(DisclosureProps{ID: "plain", Summary: render.Text("Plain"), Content: render.Text("plain body")}, nil)
	kept := Disclosure(DisclosureProps{ID: "kept", Summary: render.Text("Kept"), PersistKey: "embed:kept", Content: render.Text("kept body")}, nil)
	mux := http.NewServeMux()
	mux.HandleFunc("/__gofastr/embed-runtime.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		w.Write([]byte(js))
	})
	mux.HandleFunc("/__gofastr/runtime/", func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/__gofastr/runtime/"), ".js")
		if src, ok := runtime.Module(name); ok {
			w.Header().Set("Content-Type", "application/javascript")
			w.Write([]byte(src))
			return
		}
		http.NotFound(w, r)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<!doctype html><html><head><title>embed</title>`+
			`<script>window.__errs = []; addEventListener('error', (e) => window.__errs.push(String(e.message)));`+
			`addEventListener('unhandledrejection', (e) => window.__errs.push(String(e.reason)));</script>`+
			`<script type="application/json" id="gofastr-behaviors">%s</script></head><body>`+
			`<main role="main"><span id="ready">ready</span>%s%s</main>`+
			`<script src="/__gofastr/embed-runtime.js"></script></body></html>`, block, plain, kept)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// The embed frame's runtime composes no nav fragment, and the shared
// restore rule once lived there, so headless-disclosure threw on its
// first scan inside an embed frame (NS._restoreDisclosure is not a
// function) and wired nothing. Under runtime.EmbedJS a plain disclosure
// mirrors aria-expanded and a persistent one comes back as the session
// stored it, with no page error.
func TestE2E_DisclosureRunsInTheEmbedFrame(t *testing.T) {
	t.Parallel()
	srv := embedDisclosureServer(t)
	ctx := behaviorBrowserCtx(t)
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`ready`)),
	); err != nil {
		t.Fatal(err)
	}
	if !pollTrue(ctx, disclosureLoaded) {
		t.Fatal("headless-disclosure never loaded under the embed runtime")
	}
	var errs []string
	var expanded string
	if err := chromedp.Do(ctx,
		chromedp.Click(chromedp.CSS(`#plain > summary`)),
		chromedp.Click(chromedp.CSS(`#kept > summary`)),
		chromedp.Sleep(200*time.Millisecond),
		chromedptest.EvalInto(`window.__errs`, &errs),
		chromedptest.EvalInto(`document.querySelector('#plain > summary').getAttribute('aria-expanded') || ''`, &expanded),
	); err != nil {
		t.Fatal(err)
	}
	if len(errs) > 0 {
		t.Fatalf("page errors under the embed runtime: %v", errs)
	}
	if expanded != "true" {
		t.Errorf("the plain disclosure's summary reads aria-expanded=%q after opening, want true", expanded)
	}
	// The session now holds the persistent group open: a reload of the
	// frame brings it back open through the module's restore.
	if err := chromedp.Do(ctx,
		chromedp.Reload(),
		chromedp.WaitVisible(chromedp.ID(`ready`)),
	); err != nil {
		t.Fatal(err)
	}
	if !pollTrue(ctx, disclosureLoaded) {
		t.Fatal("headless-disclosure never loaded after the reload")
	}
	var got struct {
		Kept     bool     `json:"kept"`
		Plain    bool     `json:"plain"`
		Expanded string   `json:"expanded"`
		Errs     []string `json:"errs"`
	}
	if !pollTrue(ctx, `document.getElementById('kept').open`) {
		t.Error("the persistent disclosure the session stored open came back closed in the embed frame")
	}
	if err := chromedp.Do(ctx, chromedptest.EvalInto(`({kept: document.getElementById('kept').open, plain: document.getElementById('plain').open,`+
		`expanded: document.querySelector('#kept > summary').getAttribute('aria-expanded') || '', errs: window.__errs})`, &got)); err != nil {
		t.Fatal(err)
	}
	if len(got.Errs) > 0 {
		t.Fatalf("page errors after the reload: %v", got.Errs)
	}
	if got.Plain {
		t.Error("the plain disclosure came back open; only a persistent one restores")
	}
	if got.Expanded != "true" {
		t.Errorf("the restored disclosure's summary reads aria-expanded=%q, want true", got.Expanded)
	}
}
