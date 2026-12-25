package siteheader_test

import (
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"

	brandassets "github.com/DonaldMurillo/gofastr/assets/brand"
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/examples/site/siteheader"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/ui/icons"
	"github.com/DonaldMurillo/gofastr/framework/ui/theme"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

func TestHeaderTextAndIconSources(t *testing.T) {
	got := string(siteheader.Render(siteheader.Config{Version: "dev"}))
	for _, label := range []string{"Find docs, components, examples…", "⌘"} {
		if !strings.Contains(got, label) {
			t.Errorf("header lost UTF-8 text %q", label)
		}
	}
	if !strings.Contains(got, brandassets.SVG()) || strings.Contains(got, "λ") {
		t.Error("header must use the approved logo, not the retired lambda mark")
	}
	for _, name := range []string{icons.Search, icons.Github} {
		body, ok := icons.Lookup(name)
		if !ok || !strings.Contains(got, body) {
			t.Errorf("header does not render the vendored %s drawing", name)
		}
	}
	for _, attr := range []string{`href="/search"`, `data-cui-open="site-command-palette"`, `data-hui-shortcut-click=`, `data-hui-theme-toggle=`, `aria-label="GitHub"`} {
		if count := strings.Count(got, attr); count != 1 {
			t.Errorf("want one %s in the bar, got %d", attr, count)
		}
	}
}

func TestBrandAcrossThemesAndViewports(t *testing.T) {
	server := headerSite(t)
	for _, width := range []int{390, 1280} {
		t.Run(fmt.Sprintf("width-%d", width), func(t *testing.T) {
			checkBrandAtWidth(t, server.URL, width)
		})
	}
}

func checkBrandAtWidth(t *testing.T, url string, width int) {
	t.Helper()
	ctx := chromedptest.Context(t, chromedptest.WindowSize(width, 800), chromedptest.Timeout(60*time.Second))
	if err := chromedp.Do(ctx, chromedp.Navigate(url), chromedp.WaitVisible(chromedp.CSS("header .brand-mark svg"))); err != nil {
		t.Fatal(err)
	}
	colors := map[string]string{}
	for _, scheme := range []string{"light", "dark"} {
		var res struct {
			Visible, Named, Outlined, Inherits, Contrasts, NoOverflow bool
			Color                                                     string
		}
		script := fmt.Sprintf(`(async () => {
			document.documentElement.setAttribute('data-color-scheme', %q);
			await new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r)));
			const logo = document.querySelector('header .brand-mark svg'), link = logo.closest('a'), bounds = logo.getBoundingClientRect(), header = logo.closest('header').getBoundingClientRect(), color = getComputedStyle(logo).color;
			const c = document.createElement('canvas').getContext('2d');
			const lum = css => { c.fillStyle = css; c.fillRect(0, 0, 1, 1); const l = [...c.getImageData(0, 0, 1, 1).data].slice(0, 3).map(v => { const ch = v / 255; return ch <= .04045 ? ch / 12.92 : ((ch + .055) / 1.055) ** 2.4; }); return .2126*l[0] + .7152*l[1] + .0722*l[2]; };
			const ink = lum(color), paper = lum(getComputedStyle(logo.closest('header')).backgroundColor);
			return {visible: bounds.width >= 70 && bounds.height >= 45 && bounds.top >= header.top && bounds.bottom <= header.bottom, named: link.getAttribute('href') === '/' && link.getAttribute('aria-label').startsWith('gofastr, dev'), outlined: !!logo.querySelector('#fastr path') && !!logo.querySelector('#symbol path') && !logo.querySelector('text, image'), inherits: [...logo.querySelectorAll('path')].every(p => getComputedStyle(p).fill === color), contrasts: (Math.max(ink, paper) + .05) / (Math.min(ink, paper) + .05) >= 4.5, noOverflow: document.documentElement.scrollWidth <= innerWidth, color};
		})()`, scheme)
		if err := chromedp.Do(ctx, chromedptest.EvalInto(script, &res, chromedp.EvalAwaitPromise)); err != nil {
			t.Fatal(err)
		}
		if !res.Visible || !res.Named || !res.Outlined || !res.Inherits || !res.Contrasts || !res.NoOverflow {
			t.Errorf("%s brand failed: %+v", scheme, res)
		}
		colors[scheme] = res.Color
	}
	if colors["light"] == colors["dark"] {
		t.Error("brand did not adapt to the theme")
	}
}

func TestHeaderControlsStayReachable(t *testing.T) {
	server := headerSite(t)
	for _, vp := range [][2]int{{320, 568}, {390, 800}, {740, 360}, {1280, 800}} {
		w, h := vp[0], vp[1]
		t.Run(fmt.Sprintf("%dx%d", w, h), func(t *testing.T) {
			ctx := chromedptest.Context(t, chromedptest.WindowSize(w, h), chromedptest.Timeout(60*time.Second))
			var blocked []string
			if err := chromedp.Do(ctx,
				chromedp.EmulateViewport(int64(w), int64(h)), chromedp.Navigate(server.URL), chromedp.WaitVisible(chromedp.CSS("header .brand-mark svg")),
				chromedptest.EvalInto(`(() => {
					window.scrollTo(0, document.body.scrollHeight);
					const bar = document.querySelector('header'), docs = innerWidth < 900 ? '[data-cui-open="docs-section-menu"]' : 'a[href="/docs/"]';
					return ['a[href="/"]', docs, 'a[href="/search"]', 'a[aria-label="GitHub"]', 'button[data-hui-theme-toggle]'].filter(sel => {
						const c = bar.querySelector(sel); if (!c) return true;
						const r = c.getBoundingClientRect();
						return r.width < 44 || r.height < 44 || r.left < 0 || r.right > innerWidth || !c.contains(document.elementFromPoint(r.left + r.width/2, r.top + r.height/2));
					});
				})()`, &blocked),
			); err != nil {
				t.Fatal(err)
			}
			if len(blocked) > 0 {
				t.Errorf("unreachable or undersized header controls: %v", blocked)
			}
		})
	}
}

func headerSite(t *testing.T) *httptest.Server {
	t.Helper()
	paras := make([]render.HTML, 40)
	for i := range paras {
		paras[i] = html.Paragraph(html.TextConfig{}, render.Text(fmt.Sprintf("Paragraph %d of a long page.", i)))
	}
	page := render.Join(
		html.Div(html.DivConfig{ID: "above"}, render.Text("above the bar"), html.Div(html.DivConfig{}, render.Join(paras[:8]...))),
		ui.Stack(ui.StackConfig{Screen: true, StickyHeader: true, Gap: ui.GapNone},
			siteheader.Render(siteheader.Config{Version: "dev", DocsLink: html.Div(html.DivConfig{}, siteheader.HomeDocs()), DocsDrawer: "docs-section-menu"}),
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
