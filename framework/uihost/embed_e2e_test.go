package uihost

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/render"
	fembed "github.com/DonaldMurillo/gofastr/framework/embed"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

// tallEmbedComp renders content taller than the loader's initial 150px frame,
// so a height change in the parent is unambiguous evidence that the content
// arrived, hydrated and laid out, not only that a request returned 200.
type tallEmbedComp struct{}

func (c *tallEmbedComp) Render() render.HTML { return c.RenderCtx(context.Background()) }

func (c *tallEmbedComp) RenderCtx(ctx context.Context) render.HTML {
	viewer := "anonymous"
	if u, ok := handlerUser(ctx); ok {
		viewer = u
	}
	var b strings.Builder
	b.WriteString(`<p id="viewer">viewer:` + viewer + `</p>`)
	// A poll island. poll is a DEMAND-LOADED module that builds its own fetch
	// headers: the class of request that carried no identity at all until the
	// frame started attaching the grant to every same-origin fetch. Polls fire
	// on a timer, so this needs no click and works across the origin boundary
	// where chromedp cannot reach into the frame.
	b.WriteString(`<div data-cui-poll="5s" data-cui-poll-src="/polled">waiting</div>`)
	for i := range 40 {
		fmt.Fprintf(&b, "<p>row %d</p>", i)
	}
	return render.HTML(b.String())
}

func handlerUser(ctx context.Context) (string, bool) {
	if u, ok := handler.GetUser(ctx); ok {
		if s, ok := u.(string); ok {
			return s, true
		}
	}
	return "", false
}

// TestEmbedEndToEndInABrowser drives the whole feature the way a customer does:
// a page on ANOTHER origin loads the loader script, the loader frames the app,
// the frame completes the postMessage handshake, exchanges its nonce, fetches
// the surface as the granted subject, injects it, and reports its height back.
//
// It is a two-origin test on purpose. Everything interesting about this feature,
// the cookie that is not sent, frame-ancestors, the postMessage targetOrigin,
// CORP on the loader, is invisible when both pages share an origin.
func TestEmbedEndToEndInABrowser(t *testing.T) {
	if testing.Short() {
		t.Skip("browser test")
	}

	var hits embedHits

	// The customer's site has to know the app's URL, and the app's allowlist
	// has to know the customer's origin. Start the customer server first with
	// a handler that reads both out of variables filled in once the app is up.
	var appURL, nonce string
	customer := httptest.NewServer(embedCustomerPage(&appURL, &nonce))
	t.Cleanup(customer.Close)

	eh, ds := embedReportsHost(t, customer.URL)

	// Count what the browser actually asks for, so a green test cannot mean
	// "the page rendered something that happened to be tall".
	appSrv := httptest.NewServer(hits.count(ds))
	t.Cleanup(appSrv.Close)
	appURL = appSrv.URL

	var err error
	if nonce, err = eh.MintNonce(context.Background(), "reports", "user-7", customer.URL, nil); err != nil {
		t.Fatalf("MintNonce: %v", err)
	}

	ctx := chromedptest.Context(t)
	embedFrameLoads(t, ctx, customer.URL, &hits)
	embedPollsCarryTheGrant(t, ctx, &hits)
}

// embedHits counts the requests the frame makes, and how many of them
// carried a grant.
type embedHits struct {
	exchange, content, grantedContent atomic.Int32
	poll, grantedPoll                 atomic.Int32
}

// count serves ds, counting the exchange, content and poll requests on
// the way; it answers the poll itself.
func (h *embedHits) count(ds http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		granted := r.Header.Get(embedGrantHeader) != ""
		switch {
		case r.URL.Path == "/__gofastr/embed-exchange":
			h.exchange.Add(1)
		case strings.HasSuffix(r.URL.Path, "/content"):
			h.content.Add(1)
			if granted {
				h.grantedContent.Add(1)
			}
		case r.URL.Path == "/polled":
			h.poll.Add(1)
			if granted {
				h.grantedPoll.Add(1)
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte("<span>polled</span>"))
			return
		}
		ds.ServeHTTP(w, r)
	})
}

// embedCustomerPage is the customer's page: it loads the app's loader
// script for the reports surface with the nonce, both read at request
// time.
func embedCustomerPage(appURL, nonce *string) http.Handler {
	customerMux := http.NewServeMux()
	customerMux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<!doctype html><html><head><title>customer</title></head><body>
<h1 id="host-page">Acme</h1>
<div id="reports"></div>
<script>
  window.__embedEvents = [];
  window.addEventListener('message', (e) => {
    if (e.data && e.data.proto === 'gofastr-embed/1') window.__embedEvents.push(e.data.type);
  });
</script>
<script src="%s/__gofastr/embed.js" data-surface="reports" data-token="%s" data-target="#reports"></script>
</body></html>`, *appURL, *nonce)
	})
	return customerMux
}

// embedReportsHost is the app with a reports surface embeddable from
// customerOrigin.
func embedReportsHost(t *testing.T, customerOrigin string) (*fembed.Host, *UIHost) {
	application := app.NewApp("Embed E2E")
	application.SetDefaultLayout(headerLayout("main", &testHeaderComp{}))
	reportsScreen := app.NewScreen("/reports", &tallEmbedComp{}).WithTitle("Reports")
	application.RegisterScreen(reportsScreen, app.EmbedLayout())

	eh, err := fembed.New(fembed.Config{
		Surfaces: []fembed.Surface{{
			Name:    "reports",
			Screen:  reportsScreen,
			Origins: []string{customerOrigin},
		}},
		BurnStore: fembed.NewMemoryBurnStore(),
		Resolve:   func(_ context.Context, subject string) (any, error) { return subject, nil },
	})
	if err != nil {
		t.Fatalf("embed.New: %v", err)
	}
	eh.SetKeys([]byte("nonce-key-nonce-key-nonce-key-32"), []byte("grant-key-grant-key-grant-key-32"))
	return eh, New(application, WithEmbed(eh))
}

// embedFrameLoads opens the customer's page and checks that one frame
// loaded the granted content and grew to fit it.
func embedFrameLoads(t *testing.T, ctx context.Context, customerURL string, hits *embedHits) {
	var frameCount int
	var height float64
	var events []string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(customerURL+"/"),
		chromedp.WaitVisible(chromedp.ID(`host-page`)),
		// The handshake is: frame says ready → parent hands the nonce → frame
		// exchanges it → frame fetches content → frame reports height.
		// Wait on the frame EXISTING and reporting any height at all. The
		// later assertions are what judge the value. An earlier version
		// polled for "height > 200" and then asserted "height > 200", so a
		// genuine failure aborted in Run and the assertion was unreachable.
		chromedp.Poll[chromedp.Void](`(() => {
			const f = document.querySelector('#reports iframe');
			return !!f && f.getBoundingClientRect().height > 0
				&& f.getAttribute('style').indexOf('height: 150px') < 0;
		})()`, chromedp.WithPollingTimeout(15*time.Second)),
		chromedptest.EvalInto(`document.querySelectorAll('#reports iframe').length`, &frameCount),
		chromedptest.EvalInto(`document.querySelector('#reports iframe').getBoundingClientRect().height`, &height),
		chromedptest.EvalInto(`window.__embedEvents`, &events),
	); err != nil {
		t.Fatalf("chromedp: %v (exchange=%d content=%d)", err,
			hits.exchange.Load(), hits.content.Load())
	}

	if frameCount != 1 {
		t.Errorf("the loader created %d frames, want exactly 1 — a second frame would exchange the same single-use nonce again", frameCount)
	}
	if height <= 200 {
		t.Errorf("frame height = %.0f, want > 200 — the content never arrived or never laid out", height)
	}
	if slices.Contains(events, "error") {
		t.Fatalf("the frame reported an error; events = %v", events)
	}
	if got := hits.exchange.Load(); got != 1 {
		t.Errorf("exchange hits = %d, want 1", got)
	}
	if got := hits.content.Load(); got != 1 {
		t.Errorf("content hits = %d, want 1", got)
	}
	if got := hits.grantedContent.Load(); got != 1 {
		t.Errorf("%d of the content requests carried a grant, want 1 — the frame fetched its content unauthenticated", got)
	}
}

// embedPollsCarryTheGrant waits out a poll cadence and checks that every
// poll from inside the frame carried the grant.
func embedPollsCarryTheGrant(t *testing.T, ctx context.Context, hits *embedHits) {
	// Give the poll a full cadence to fire. The module clamps to a 5s minimum
	// (a typo must not be able to DoS the server) and jitters the first tick,
	// so a shorter window observes nothing and proves nothing.
	//
	// Every request the frame makes has to carry
	// the grant, not only the ones rpc.js builds: a poll, a toggle, an
	// optimistic action and an infinite scroll each assemble their own headers,
	// and inside a frame there is no cookie to fall back on. An anonymous poll
	// silently replaces authenticated content with a logged-out render.
	if err := chromedp.Do(ctx, chromedp.Sleep(7*time.Second)); err != nil {
		t.Fatalf("chromedp (poll window): %v", err)
	}
	polls := hits.poll.Load()
	if polls == 0 {
		t.Fatal("the poll island never fired inside the frame — demand-loaded modules are not hydrating on injected content")
	}
	if granted := hits.grantedPoll.Load(); granted != polls {
		t.Errorf("%d of %d poll requests from inside the frame carried the grant — a module that builds its own headers is fetching anonymously", granted, polls)
	}
}

// TestEmbedRefusesToRenderUnframed is the other half: opening the embed URL
// directly is not a way to view the surface. There is no parent to hand over a
// nonce, so nothing renders, and the page says so rather than spinning.
func TestEmbedRefusesToRenderUnframed(t *testing.T) {
	if testing.Short() {
		t.Skip("browser test")
	}
	f := newEmbedFixture(t)
	srv := httptest.NewServer(f.host)
	t.Cleanup(srv.Close)

	ctx := chromedptest.Context(t)
	var state string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/__gofastr/embed/reports"),
		chromedp.Poll[chromedp.Void](`document.getElementById('gofastr-embed-root').getAttribute('data-cui-embed-state') === 'error'`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedptest.EvalInto(`document.getElementById('gofastr-embed-root').getAttribute('data-cui-embed-state')`, &state),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if state != "error" {
		t.Fatalf("embed state = %q, want error — an unframed embed URL has no way to obtain a credential", state)
	}
}
