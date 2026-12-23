package uie2e

import (
	"context"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	uiapp "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

// whoseScreen says whose page it is.
type whoseScreen struct{ at string }

func (s whoseScreen) Render() render.HTML { return s.RenderCtx(context.Background()) }

func (s whoseScreen) RenderCtx(ctx context.Context) render.HTML {
	return render.HTML(`<p id="at">` + s.at + `</p><p id="who">` + userID(ctx) + `</p>`)
}

// setupShellsApp is two pages in one shell and one in another. An outlet
// hands navigation to the envelope module.
func setupShellsApp(t *testing.T, outlet bool) *tabsApp {
	t.Helper()
	fx := &tabsApp{liveBoard: &liveBoard{t: t}, ids: map[string]string{}}
	fx.db = fx.authDB()
	a := framework.NewApp(framework.WithDB(fx.db), framework.WithSecret(strings.Repeat("s", 32)))
	a.RegisterBattery(fx.mgr)
	a.Entity("users", auth.UserEntityConfig())
	a.Entity("sessions", auth.SessionEntityConfig())
	a.Use(auth.SessionMiddleware(fx.mgr))
	spec := uiapp.LayoutSpec{}
	aside := uiapp.NewOutlet("aside")
	if outlet {
		spec.Outlets = []*uiapp.Outlet{aside}
	}
	work := uiapp.NewLayout("work", spec, func(_ context.Context, l *uiapp.LayoutTree) render.HTML {
		if outlet {
			return render.Join(l.Primary(), l.Place(aside))
		}
		return l.Primary()
	})
	door := uiapp.NewLayout("door", uiapp.LayoutSpec{}, func(_ context.Context, l *uiapp.LayoutTree) render.HTML { return l.Primary() })
	ui := uiapp.NewApp("shells")
	ui.RegisterScreen(uiapp.NewScreen("/a1", whoseScreen{"/a1"}).WithTitle("A1"), work)
	ui.RegisterScreen(uiapp.NewScreen("/a2", whoseScreen{"/a2"}).WithTitle("A2"), work)
	ui.RegisterScreen(uiapp.NewScreen("/door", whoseScreen{"/door"}).WithTitle("Door"), door)
	a.Mount(uihost.New(ui))
	if err := a.InitPlugins(); err != nil {
		t.Fatal(err)
	}
	fx.srv = httptest.NewServer(a.Router())
	t.Cleanup(fx.srv.Close)
	return fx
}

// One person signs in over another without a page load and moves through a
// page in another shell: no page cached for the one before is shown.
func TestViewerE2E_AShellChangeDropsThePagesOfTheViewerBefore(t *testing.T) {
	for name, outlet := range map[string]bool{"router": false, "envelope": true} {
		t.Run(name, func(t *testing.T) {
			const alice, bob = "alice@example.test", "bob@example.test"
			fx := setupShellsApp(t, outlet)
			ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
			visit := func(path, email string) {
				t.Helper()
				chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`window.__gofastr.navigate('`+path+`')`))
				fx.until(ctx, `document.getElementById('at')?.textContent === '`+path+`'`)
				if got := fx.eval(ctx, `document.getElementById('who').textContent`); got != fx.ids[email] {
					t.Fatalf("SECURITY: %s shows the page of %s, want %s's (%s)", path, got, email, fx.ids[email])
				}
			}
			fx.become(ctx, alice)
			chromedptest.MustDo(t, ctx, chromedp.Navigate(fx.srv.URL+"/a1"))
			fx.until(ctx, `!!window.__gofastr?.navigate`)
			visit("/a2", alice)
			visit("/a1", alice)
			if got := fx.eval(ctx, `String(!!window.__gofastr.loadedModules?.envelope)`); got != fmt.Sprint(outlet) {
				t.Fatalf("envelope module loaded: %s, want %v", got, outlet)
			}
			fx.become(ctx, bob)
			visit("/door", bob)
			visit("/a1", bob)
			visit("/a2", bob)
		})
	}
}
