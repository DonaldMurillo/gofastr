package siteheader_test

import (
	"fmt"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/examples/site/siteheader"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/ui/theme"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

func TestHeaderControlsStayReachable(t *testing.T) {
	server := headerSite(t)
	for _, viewport := range [][2]int{{320, 568}, {390, 800}, {740, 360}, {1280, 800}} {
		width, height := viewport[0], viewport[1]
		t.Run(fmt.Sprintf("%dx%d", width, height), func(t *testing.T) {
			ctx := chromedptest.Context(t, chromedptest.WindowSize(width, height), chromedptest.Timeout(60*time.Second))
			var blocked []string
			if err := chromedp.Do(ctx,
				chromedp.EmulateViewport(int64(width), int64(height)),
				chromedp.Navigate(server.URL),
				chromedp.WaitVisible(chromedp.CSS("header .brand-mark svg")),
				chromedptest.EvalInto(`(() => {
					window.scrollTo(0, document.body.scrollHeight);
					const bar = document.querySelector('header');
					const docs = innerWidth < 900 ? '[data-cui-open="docs-section-menu"]' : 'a[href="/philosophy"]';
					const targets = ['a[href="/"]', docs, 'a[href="/search"]', 'a[aria-label="GitHub"]', 'button[data-hui-theme-toggle]'];
					return targets.filter(selector => {
						const control = bar.querySelector(selector);
						if (!control) return true;
						const rect = control.getBoundingClientRect();
						return rect.width < 44 || rect.height < 44 || rect.left < 0 || rect.right > innerWidth ||
							!control.contains(document.elementFromPoint(rect.left + rect.width / 2, rect.top + rect.height / 2));
					});
				})()`, &blocked),
			); err != nil {
				t.Fatal(err)
			}
			if len(blocked) > 0 {
				t.Errorf("unreachable or undersized header controls after scrolling: %v", blocked)
			}
		})
	}
}

// headerSite serves the docs-site header over a long page, with a block
// standing in for the static export's banner above the bar.
func headerSite(t *testing.T) *httptest.Server {
	t.Helper()
	paras := make([]render.HTML, 40)
	for i := range paras {
		paras[i] = html.Paragraph(html.TextConfig{}, render.Text(fmt.Sprintf("Paragraph %d of a long page.", i)))
	}
	page := render.Join(
		// Stands in for the static export's banner above the page.
		html.Div(html.DivConfig{ID: "above"}, render.Text("above the bar"), html.Div(html.DivConfig{}, render.Join(paras[:8]...))),
		ui.Stack(ui.StackConfig{Screen: true, StickyHeader: true, Gap: ui.GapNone},
			siteheader.Render(siteheader.Config{
				Version:    "dev",
				DocsLink:   html.Div(html.DivConfig{}, siteheader.HomeDocs()),
				DocsDrawer: "docs-section-menu",
			}),
			html.Main(html.MainConfig{}, render.Join(paras...)),
		),
	)
	site := app.NewApp("Header").WithTheme(theme.Default().Extend(siteheader.Tokens))
	site.RegisterScreen(app.NewScreen("/", app.NewStaticComponent(page)), nil)
	host := uihost.New(site)
	fw := framework.NewApp()
	fw.Use(host.RouteMatchMiddleware())
	fw.Mount(host)
	if err := fw.InitPlugins(); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(fw.Router())
	t.Cleanup(srv.Close)
	return srv
}
