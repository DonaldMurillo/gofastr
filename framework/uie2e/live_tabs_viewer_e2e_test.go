package uie2e

import (
	"context"
	"database/sql"
	"fmt"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	uiapp "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/live"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

// mineScreen shows whose page it is and how often it was read.
type mineScreen struct{ region *live.Region }

func (s mineScreen) Render() render.HTML { return s.RenderCtx(context.Background()) }

func (s mineScreen) RenderCtx(ctx context.Context) render.HTML {
	return s.region.Render(ctx, live.Params{}) + `<a id="next" href="/two">Next</a>`
}

// One person signs in over another without a page load. A tab that then
// moves on inside the app is fed as the new one, though another tab still
// holds the stream of the one before.
func TestLiveE2E_ASignInInsideTheAppLeavesTheSharedStream(t *testing.T) {
	t.Run("fetched on the click", func(t *testing.T) { signInOver(t, `document.getElementById('next').click()`) })
	t.Run("fetched ahead", func(t *testing.T) {
		signInOver(t, `document.getElementById('next').dispatchEvent(new PointerEvent('pointerover', { bubbles: true }));
			setTimeout(() => document.getElementById('next').click(), 700)`)
	})
}

// tabsApp is two pages that each show whose they are, on one channel a
// person joins as themselves.
type tabsApp struct {
	*liveBoard
	db    *sql.DB
	ids   map[string]string
	mine  *live.Channel
	count atomic.Int64
}

func userID(ctx context.Context) string {
	u, _ := handler.GetUser(ctx)
	if u, ok := u.(auth.User); ok {
		return u.GetID()
	}
	return ""
}

func setupTabsApp(t *testing.T) *tabsApp {
	t.Helper()
	n := liveFixtureSeq.Add(1)
	fx := &tabsApp{liveBoard: &liveBoard{t: t}, ids: map[string]string{}}
	fx.db = fx.authDB()
	a := framework.NewApp(framework.WithDB(fx.db), framework.WithSecret(strings.Repeat("s", 32)))
	a.RegisterBattery(fx.mgr)
	a.Entity("users", auth.UserEntityConfig())
	a.Entity("sessions", auth.SessionEntityConfig())
	a.Use(auth.SessionMiddleware(fx.mgr))
	fx.mine = a.Live().Channel(fmt.Sprintf("mine%d", n), func(ctx context.Context, _ live.Params) (live.Audience, error) {
		if userID(ctx) == "" {
			return live.Deny, nil
		}
		return live.Audience(userID(ctx)), nil
	})
	region := a.Live().Region(fmt.Sprintf("mine%d", n), func(ctx context.Context, _ live.Params) (render.HTML, error) {
		return render.HTML(fmt.Sprintf(`<p id="who">%s</p><p id="count">%d</p>`, userID(ctx), fx.count.Load())), nil
	}, fx.mine)
	ui := uiapp.NewApp("tabs")
	ui.RegisterScreen(uiapp.NewScreen("/one", mineScreen{region}).WithTitle("One"), nil)
	two := uiapp.NewScreen("/two", mineScreen{region}).WithTitle("Two")
	two.Preload = uiapp.PreloadHover
	ui.RegisterScreen(two, nil)
	a.Mount(uihost.New(ui))
	if err := a.InitPlugins(); err != nil {
		t.Fatal(err)
	}
	fx.srv = httptest.NewServer(a.Router())
	t.Cleanup(fx.srv.Close)
	return fx
}

// become signs ctx's browser in as email and loads nothing.
func (fx *tabsApp) become(ctx context.Context, email string) {
	fx.t.Helper()
	u, err := auth.NewEntityUserStore(fx.db, "users").CreateUserNoPassword(context.Background(), email, nil)
	if err != nil {
		fx.t.Fatal(err)
	}
	fx.ids[email] = u.GetID()
	sess, _, err := fx.mgr.MintSession(context.Background(), u.GetID(), time.Hour)
	if err != nil {
		fx.t.Fatal(err)
	}
	chromedptest.MustDo(fx.t, ctx, chromedptest.Send(network.SetCookie, network.SetCookieParams{Name: "ui_session", Value: sess.Token, URL: fx.srv.URL, Path: "/"}))
}

func (fx *tabsApp) shows(ctx context.Context, email string) {
	fx.t.Helper()
	fx.until(ctx, fmt.Sprintf(`document.getElementById('who')?.textContent === '%s' && window.__gofastr.sseStatus?.connected`, fx.ids[email]))
}

func (fx *tabsApp) notify(email string) {
	fx.t.Helper()
	fx.count.Add(1)
	if err := fx.mine.NotifyTo(context.Background(), live.Params{}, live.Audience(fx.ids[email])); err != nil {
		fx.t.Fatal(err)
	}
}

func signInOver(t *testing.T, move string) {
	const alice, bob = "alice@example.test", "bob@example.test"
	fx := setupTabsApp(t)
	first := chromedptest.Context(t, chromedptest.Timeout(120*time.Second))
	second, cancel := chromedp.NewContext(first)
	t.Cleanup(cancel)
	fx.become(first, alice)
	for _, tab := range []context.Context{first, second} {
		chromedptest.MustDo(t, tab, chromedp.Navigate(fx.srv.URL+"/one"))
		fx.shows(tab, alice)
	}
	fx.notify(alice)
	fx.until(first, `document.getElementById('count').textContent === '1'`)
	fx.until(second, `document.getElementById('count').textContent === '1'`)

	fx.become(first, bob)
	chromedptest.MustDo(t, second, chromedp.Evaluate[chromedp.Void](`window.__stay = 1; `+move))
	fx.shows(second, bob)
	time.Sleep(time.Second)
	fx.notify(bob)
	fx.until(second, `document.getElementById('count').textContent === '2' && window.__stay === 1`)
	fx.notify(alice)
	time.Sleep(time.Second)
	if got := fx.eval(second, `document.getElementById('count').textContent`); got != "2" {
		t.Fatalf("SECURITY: bob's tab read again on a change for alice: count %s, want 2", got)
	}
}
