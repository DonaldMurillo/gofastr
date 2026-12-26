package runtime

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// The mirror of TestStaleChromeSkipsNextPage: a widget opened WHILE a
// navigation is already in flight belongs to the page that navigation
// lands on, so the navigation committing under the open must not drop
// it. The reader clicked /b, then clicked a shell trigger (the bell in
// a header both pages share) before /b painted; the commit fires
// gofastr:navigate, which swaps the chrome cache, and the open used to
// read that swap as "the reader left" and bail without a word. The
// flake it caused: TestTrackerBellPopoverE2E, whose bell click lands
// between the issue link's pushState and the envelope commit on a
// loaded CI runner. Each wait the open makes (the chrome fetch, the
// deep-link module load) is held across the commit in turn. The
// widgetlinks case also pins the catalog re-fetch the commit triggers:
// its _syncDeepLinks reads a URL the open has not written its key to
// yet, and closing the widget there is not the URL saying "closed".
// A modal opened mid-navigation whose chrome lands BEFORE the commit
// stays too: the commit closes the modals of the page being left, and
// this one was asked for on the page it lands on (whether it survived
// used to depend on which of the two answers came first).
func TestOpenDuringNavigationSurvivesCommit(t *testing.T) {
	chromedptest.Parallel(t)
	t.Run("chrome held", func(t *testing.T) { midNavOpenCase(t, "/chrome/late", false) })
	t.Run("widgetlinks held", func(t *testing.T) { midNavOpenCase(t, "/__gofastr/runtime/widgetlinks.js", false) })
	t.Run("modal lands before commit", func(t *testing.T) { midNavOpenCase(t, "", true) })
}

// midNavOpenCase starts a navigation to /b and holds its answer, opens
// the widget with the request at held hanging (none when held is ""),
// lets /b commit, then lets held finish. modal gives the widget a
// backdrop.
func midNavOpenCase(t *testing.T, held string, modal bool) {
	g := newMidNavGates(t)
	srv := midNavServer(t, held, modal, g)

	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var mounted bool
	var search, who string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/a"),
		chromedp.WaitVisible(chromedp.ID(`screen-a`)),
		chromedp.Poll[chromedp.Void](`!!(window.__gofastr._widgetCatalog && window.__gofastr._widgetCatalog.late)`, chromedp.WithPollingTimeout(10*time.Second)),
		// A script click, not chromedp.Click: no hover, so no prefetch
		// answers /b around the held navigation request.
		chromedp.Evaluate[chromedp.Void](`document.getElementById('to-b').click(); true`),
		// The navigation is in flight: the URL moved, the DOM did not.
		chromedp.Poll[chromedp.Void](`location.pathname === '/b' && !!document.getElementById('screen-a')`, chromedp.WithPollingTimeout(10*time.Second)),
		// Not awaited: the request at held hangs until freeOpen.
		chromedp.Evaluate[chromedp.Void](`window.__gofastr.openWidget('late', {pushUrl: true, params: {who: 'fresh'}}); true`),
		midNavAwaitOpenHeld(held, modal, g.reached),
		// The commit's catalog re-fetch ends with gofastr:widgets-synced
		// for /b, right after its deep-link sync: the one pass that could
		// close the widget. synced resolves then, with whether the widget
		// was still open.
		chromedp.Evaluate[chromedp.Void](`window.__synced = new Promise((done) => {
			addEventListener('gofastr:widgets-synced', function on(e) {
				if (e.detail.path !== '/b') return;
				removeEventListener('gofastr:widgets-synced', on);
				done(!!window.__gofastr._widgets.late);
			});
		}); true`),
		chromedp.Func(func(context.Context, *chromedp.Target) error { g.freeNav(); return nil }),
		chromedp.WaitVisible(chromedp.ID(`screen-b`)),
		midNavSyncKeepsWidget(held),
		chromedp.Func(func(context.Context, *chromedp.Target) error { g.freeOpen(); return nil }),
		chromedp.Poll[chromedp.Void](`!!window.__gofastr._widgets.late && String(window.__gofastr.getSignal('who') ?? '') === 'fresh'`,
			chromedp.WithPollingTimeout(5*time.Second)),
		// Read the outcome only once the commit's catalog re-fetch has
		// synced deep links: the one sync that could close the widget.
		chromedp.Func(func(c context.Context, _ *chromedp.Target) error {
			var kept bool
			return awaitSynced(c, &kept)
		}),
		// And for the open's own deep-link write, the last step it takes.
		midNavAwaitDeepLink(),
	); err != nil {
		_ = chromedp.Do(ctx,
			chromedptest.EvalInto(`!!document.querySelector('[data-cui-widget="late"]') && !!window.__gofastr._widgets.late`, &mounted),
			chromedptest.EvalInto(`location.search`, &search),
			chromedptest.EvalInto(`String(window.__gofastr.getSignal('who') ?? '')`, &who))
		t.Fatalf("an open issued during the navigation to /b was dropped when /b committed "+
			"(mounted=%v search=%q who=%q): %v", mounted, search, who, err)
	}
	chromedptest.MustDo(t, ctx,
		chromedptest.EvalInto(`!!document.querySelector('[data-cui-widget="late"]') && !!window.__gofastr._widgets.late`, &mounted),
		chromedptest.EvalInto(`location.pathname + location.search`, &search),
	)
	if !mounted {
		t.Errorf("the widget opened during the navigation to /b is not open on /b after it committed")
	}
	if search != "/b?panel=late&who=fresh" {
		t.Errorf("URL = %q, want the open's deep link on the page it opened on (/b?panel=late&who=fresh)", search)
	}
}

// midNavGates holds the navigation to /b and the open's request until
// the test frees each; reached closes when the open's request arrives,
// so the test releases /b only once the open is parked on it (no fixed
// sleep).
type midNavGates struct {
	nav, open, reached             chan struct{}
	freeNav, freeOpen, markReached func()
}

func newMidNavGates(t *testing.T) *midNavGates {
	t.Helper()
	gate := func() (chan struct{}, func()) {
		ch := make(chan struct{})
		var once sync.Once
		free := func() { once.Do(func() { close(ch) }) }
		t.Cleanup(free)
		return ch, free
	}
	g := &midNavGates{}
	g.nav, g.freeNav = gate()
	g.open, g.freeOpen = gate()
	g.reached, g.markReached = gate()
	return g
}

// hold waits for ch to close, reporting false when the request ends
// first; holding the open marks it reached.
func (g *midNavGates) hold(r *http.Request, ch chan struct{}) bool {
	if ch == g.open {
		g.markReached()
	}
	select {
	case <-ch:
		return true
	case <-r.Context().Done():
		return false
	}
}

// page serves path showing screen, holding a navigation to /b.
func (g *midNavGates) page(path, screen, routes string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body := `<h1 id="` + screen + `">` + screen + `</h1><a id="to-b" href="/b">B</a>`
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if r.Header.Get("X-Gofastr-Navigate") == "1" {
			if path == "/b" && !g.hold(r, g.nav) {
				return
			}
			w.Header().Set("X-Gofastr-Partial", "true")
			fmt.Fprint(w, body)
			return
		}
		fmt.Fprint(w, `<!doctype html><html><head><title>t</title>`+routes+`</head><body>`+
			`<main role="main" tabindex="-1">`+body+`</main>`+
			`<script src="/__gofastr/runtime.js"></script></body></html>`)
	}
}

// midNavServer serves /a, /b and the late widget, holding the request
// at held for the open; modal gives the widget a backdrop.
func midNavServer(t *testing.T, held string, modal bool, g *midNavGates) *httptest.Server {
	t.Helper()
	js, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		fmt.Fprint(w, js)
	})
	mux.HandleFunc("/__gofastr/widgets", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		backdrop := ""
		if modal {
			backdrop = `"backdrop":true,"stylePath":"/style.css",`
		}
		fmt.Fprint(w, `[{"hidden":true,"cfg":{"name":"late",`+backdrop+`"chromePath":"/chrome/late","deepLinkKey":"panel","deepLinkValue":"late","deepLinkParams":["who"]}}]`)
	})
	mux.HandleFunc("/chrome/late", func(w http.ResponseWriter, r *http.Request) {
		if held == r.URL.Path && !g.hold(r, g.open) {
			return
		}
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<div class="cui-widget" data-cui-widget="late" role="dialog" aria-label="late">late</div>`)
	})
	mux.HandleFunc("/__gofastr/runtime/widgetlinks.js", func(w http.ResponseWriter, r *http.Request) {
		if held == r.URL.Path && !g.hold(r, g.open) {
			return
		}
		src, _ := Module("widgetlinks")
		w.Header().Set("Content-Type", "application/javascript")
		fmt.Fprint(w, src)
	})
	routes := `<script type="application/json" id="gofastr-routes">[{"path":"/a"},{"path":"/b"}]</script>`
	for path, screen := range map[string]string{"/a": "screen-a", "/b": "screen-b"} {
		mux.HandleFunc(path, g.page(path, screen, routes))
	}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// midNavAwaitOpenHeld waits, as a step of chromedp.Do, for the modal's
// chrome and deep link, or else for the open to reach the held request.
func midNavAwaitOpenHeld(held string, modal bool, reached <-chan struct{}) chromedp.Action[chromedp.Void] {
	return chromedp.Func(func(c context.Context, _ *chromedp.Target) error {
		if modal {
			// The modal's chrome and deep link land while /b is held.
			return chromedp.Do(c, chromedp.Poll[chromedp.Void](`!!window.__gofastr._widgets.late && location.search !== ''`,
				chromedp.WithPollingTimeout(5*time.Second)))
		}
		select {
		case <-reached:
			return nil
		case <-time.After(5 * time.Second):
			return fmt.Errorf("the open never reached the held request %s", held)
		}
	})
}

// midNavSyncKeepsWidget checks, as a step of chromedp.Do, when held is
// the widgetlinks module, that the post-commit deep-link sync kept the
// widget.
func midNavSyncKeepsWidget(held string) chromedp.Action[chromedp.Void] {
	return chromedp.Func(func(c context.Context, _ *chromedp.Target) error {
		if held != "/__gofastr/runtime/widgetlinks.js" {
			return nil
		}
		// The widget mounted while /b was held (only widgetlinks.js
		// is), so the commit's catalog re-fetch syncs deep links
		// against a URL with no ?panel yet. That sync must run, and
		// the widget must survive it, BEFORE the module is released:
		// otherwise this case never exercises the guard.
		var kept bool
		if err := awaitSynced(c, &kept); err != nil {
			return err
		}
		if !kept || !hasLate(c) {
			return fmt.Errorf("the post-commit deep-link sync closed the widget whose open was still writing its deep link")
		}
		return nil
	})
}

// midNavAwaitDeepLink waits, as a step of chromedp.Do, for the open's
// own deep-link write, the last step it takes.
func midNavAwaitDeepLink() chromedp.Action[chromedp.Void] {
	return chromedp.Func(func(c context.Context, _ *chromedp.Target) error {
		err := chromedp.Do(c, chromedp.Poll[chromedp.Void](`location.pathname + location.search === '/b?panel=late&who=fresh'`,
			chromedp.WithPollingTimeout(5*time.Second)))
		if err != nil {
			return fmt.Errorf("the open never wrote its deep link on /b: %w", err)
		}
		return nil
	})
}

// awaitSynced waits, at most 5 s, for the gofastr:widgets-synced the
// page's window.__synced promise is listening for.
func awaitSynced(c context.Context, kept *bool) error {
	c, cancel := context.WithTimeout(c, 5*time.Second)
	defer cancel()
	if err := chromedp.Do(c, chromedptest.EvalInto(`window.__synced`, kept, chromedp.EvalAwaitPromise)); err != nil {
		return fmt.Errorf("no gofastr:widgets-synced for /b after the commit: %w", err)
	}
	return nil
}

// hasLate reports whether the widget is open now.
func hasLate(c context.Context) bool {
	var open bool
	return chromedp.Do(c, chromedptest.EvalInto(`!!window.__gofastr._widgets.late`, &open)) == nil && open
}
