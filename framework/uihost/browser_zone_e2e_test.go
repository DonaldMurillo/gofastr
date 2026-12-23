package uihost

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/browserzone"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

// zonePage shows a noon in the browser's zone, or in New York until it is known.
type zonePage struct {
	component.ContextOnly
	drawn  *atomic.Int32
	always string
	link   string
}

func (p *zonePage) RenderCtx(ctx context.Context) render.HTML {
	p.drawn.Add(1)
	z := browserzone.From(ctx)
	if z == nil || p.always != "" {
		z, _ = time.LoadLocation("America/New_York")
	}
	at := time.Date(2026, 1, 5, 12, 0, 0, 0, time.UTC).In(z).Format("15:04")
	return render.Join(render.Tag("p", map[string]string{"id": "at"}, render.Text(at)),
		render.Tag("a", map[string]string{"id": "next", "href": p.link}, render.Text("Next")), browserzone.Detect(z))
}

// A first visit from Berlin ends on Berlin times, drawn again once; a page that keeps its own zone
// is not drawn in a loop.
func TestBrowserZoneRedrawsThePageOnce(t *testing.T) {
	for _, c := range []struct{ name, always, want string }{{"follows", "", "13:00"}, {"keeps its own", "yes", "07:00"}} {
		t.Run(c.name, func(t *testing.T) {
			drawn := &atomic.Int32{}
			site := app.NewApp("zone")
			site.RegisterScreen(app.NewScreen("/", &zonePage{drawn: drawn, always: c.always}).WithTitle("Zone"), nil)
			mux := http.NewServeMux()
			ds := New(site)
			mux.Handle("/", ds)
			srv := httptest.NewServer(mux)
			t.Cleanup(srv.Close)
			ctx := chromedptest.Context(t)
			before := drawn.Load()
			var at, focused string
			if err := chromedp.Do(ctx, chromedptest.Send(emulation.SetTimezoneOverride, emulation.SetTimezoneOverrideParams{TimezoneID: "Europe/Berlin"}), chromedp.Navigate(srv.URL+"/"),
				chromedp.Poll[chromedp.Void](`document.cookie.includes('gofastr_tz=Europe%2FBerlin') && document.getElementById('at')?.textContent === '`+c.want+`'`),
				chromedp.Sleep(500*time.Millisecond), chromedptest.EvalInto(`document.getElementById('at').textContent`, &at),
				chromedptest.EvalInto(`document.activeElement.tagName`, &focused)); err != nil {
				t.Fatal(err)
			}
			if at != c.want || drawn.Load()-before != 2 {
				t.Errorf("the page reads %q after %d draws, want %q after 2", at, drawn.Load()-before, c.want)
			}
			if focused != "BODY" {
				t.Errorf("the redraw moved focus to %s, which draws a ring round the page", focused)
			}
		})
	}
}

// A browser that changes zone before a client navigation ends on a page drawn in the new one.
func TestBrowserZoneRedrawsAPageItNavigatesTo(t *testing.T) {
	site := app.NewApp("zone")
	for _, path := range []string{"/", "/next"} {
		site.RegisterScreen(app.NewScreen(path, &zonePage{drawn: &atomic.Int32{}, link: "/next"}).WithTitle("Zone "+path), nil)
	}
	mux := http.NewServeMux()
	mux.Handle("/", New(site))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	zone := func(id string) chromedp.Action[chromedp.Void] {
		return chromedptest.Send(emulation.SetTimezoneOverride, emulation.SetTimezoneOverrideParams{TimezoneID: id})
	}
	reads := func(path, at string) chromedp.Action[chromedp.Void] {
		return chromedp.Poll[chromedp.Void](`location.pathname === '`+path+`' && document.getElementById('at')?.textContent === '`+at+`'`, chromedp.WithPollingTimeout(5*time.Second))
	}
	if err := chromedp.Do(chromedptest.Context(t), zone("Europe/Berlin"), chromedp.Navigate(srv.URL+"/"), reads("/", "13:00"),
		zone("America/New_York"), chromedp.Evaluate[chromedp.Void](`document.getElementById('next').click()`), reads("/next", "07:00")); err != nil {
		t.Fatal(err)
	}
}
