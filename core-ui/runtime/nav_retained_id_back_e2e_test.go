package runtime_test

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

type explicitIDBackScreen struct {
	component.ContextOnly
	id   string
	text string
}

func (s explicitIDBackScreen) RenderCtx(context.Context) render.HTML {
	return render.Raw(`<div id="` + s.id + `">` + s.text + `</div>`)
}

// TestRetainedIDBackNavClearsReplacedShellCache verifies that after A → B
// forces shell replacement to avoid a retained derived-ID collision, Back to A
// never replays A's stale cached entry into B's shell and produces zero
// duplicate IDs in both the plain (frag/nav.js) and envelope (src/envelope.js)
// navigators.
func TestRetainedIDBackNavClearsReplacedShellCache(t *testing.T) {
	if testing.Short() {
		t.Skip("chromedp e2e skipped in -short")
	}
	t.Run("plain", func(t *testing.T) { runRetainedIDBackNavCase(t, false) })
	t.Run("envelope", func(t *testing.T) { runRetainedIDBackNavCase(t, true) })
}

func newRetainedIDBackServer(t *testing.T, withArea bool) *httptest.Server {
	t.Helper()
	a := app.NewApp("BackIDApp")
	spec := app.LayoutSpec{}
	if withArea {
		spec.Areas = []app.AreaSpec{{Name: "bar"}}
	}
	a.SetDefaultLayout(app.NewLayout("shell", spec, func(ctx context.Context, l *app.LayoutTree) render.HTML {
		hdr := render.Raw(`<header id="` + render.UniqueID(ctx, "nav") + `"><a id="goA" href="/a">A</a><a id="goB" href="/b">B</a></header>`)
		var area render.HTML
		if withArea {
			area = l.RouteArea("bar", func(_ context.Context, m app.Match) render.HTML {
				return render.Raw(`<span>` + m.Path() + `</span>`)
			})
		}
		return hdr + area + l.Primary()
	}))
	a.RegisterScreen(app.NewScreen("/a", explicitIDBackScreen{id: "nav", text: "A"}), nil)
	a.RegisterScreen(app.NewScreen("/b", explicitIDBackScreen{id: "nav-2", text: "B"}), nil)
	srv := httptest.NewServer(uihost.New(a))
	t.Cleanup(srv.Close)
	return srv
}

func runRetainedIDBackNavCase(t *testing.T, withArea bool) {
	srv := newRetainedIDBackServer(t, withArea)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
	var navCount, nav2Count int
	var headerID, divText string
	var soft bool
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/a"),
		chromedp.WaitVisible(chromedp.ID(`goB`)),
		chromedp.Evaluate[chromedp.Void](`window.__softMark = 1; true`),
		chromedp.Click(chromedp.ID(`goB`)),
		chromedp.WaitVisible(`//div[@id="nav-2" and text()="B"]`),
		chromedp.Sleep(200*time.Millisecond),
		chromedp.Evaluate[chromedp.Void](`history.back(); true`),
		chromedp.WaitVisible(`//div[@id="nav" and text()="A"]`),
		chromedp.Sleep(300*time.Millisecond),
		chromedptest.EvalInto(`document.querySelectorAll('#nav').length`, &navCount),
		chromedptest.EvalInto(`document.querySelectorAll('#nav-2').length`, &nav2Count),
		chromedptest.EvalInto(`document.querySelector('header').id`, &headerID),
		chromedptest.EvalInto(`document.getElementById('nav').textContent`, &divText),
		chromedptest.EvalInto(`window.__softMark === 1`, &soft),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if !soft {
		t.Fatal("Back caused a hard document reload")
	}
	if navCount != 1 || nav2Count != 1 {
		t.Errorf("duplicate IDs after A -> B -> Back: #nav=%d #nav-2=%d (want 1 and 1)", navCount, nav2Count)
	}
	if headerID != "nav-2" || divText != "A" {
		t.Errorf("after Back: headerID=%q divText=%q, want nav-2 and A", headerID, divText)
	}
}
