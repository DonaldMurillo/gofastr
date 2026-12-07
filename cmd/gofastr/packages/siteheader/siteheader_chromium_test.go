//go:build chromium

package siteheader_test

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/testkit/axetest"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/ui/theme"
	"github.com/DonaldMurillo/gofastr/framework/uihost"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/packages/siteheader"
	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
)

// front is the first action every measurement tab runs: axetest tabs
// are background targets (visibilityState hidden), and a hidden tab's
// animation clock never ticks, so the menu's transitions would sit at
// their starting values forever and the settle poll below starve.
var front = chromedp.Func(func(ctx context.Context, t *chromedp.Target) error {
	_, err := cdp.Call(ctx, t, page.BringToFront, cdp.Empty{})
	return err
})

// geometry is what the page JS reports, in CSS pixels.
type geometry struct {
	ViewW, ViewH, ScrollW   float64
	Header, Nav, Toggle     []float64 // [x, y, w, h]; w == 0 when not displayed
	Panel, PanelCTA, BarCTA []float64
	Brand, Column           []float64
}

// The header's layout promises, drawn in Chrome: links in the bar on
// wide screens and a menu on phones, a phone menu that covers the page
// under the bar with the call to action inside, no sideways scroll,
// and a bar that stays pinned while the page scrolls under it.
func TestHeaderLayoutPromises(t *testing.T) {
	l := newHeaderLab(t)
	defer l.srv.Close()

	t.Run("wide", l.wide)
	// The bar's content sits on the page measure main's ContainerPage
	// uses: the brand starts on main's text edge and the call to action
	// ends on its far edge. A dropped max-inline-size or padding (an
	// invalid calc()) spreads the bar to the viewport edges.
	t.Run("on-the-page-column", l.onThePageColumn)
	t.Run("phone", l.phone)
	t.Run("phone-menu-open", l.phoneMenuOpen)
	t.Run("menu-animates-open", l.menuAnimatesOpen)
	t.Run("menu-animates-closed", l.menuAnimatesClosed)
	t.Run("menu-still-under-reduced-motion", l.menuStillUnderReducedMotion)
	t.Run("pinned", l.pinned)
}

// headerLab is the served header page and the browser that measures it.
type headerLab struct {
	srv     *httptest.Server
	browser context.Context
}

// headerPage is a long page under a sticky header.
func headerPage() render.HTML {
	paras := make([]render.HTML, 60)
	for i := range paras {
		paras[i] = html.Paragraph(html.TextConfig{}, render.Text(fmt.Sprintf("Paragraph %d of a long page.", i)))
	}
	return ui.Stack(ui.StackConfig{Screen: true, StickyHeader: true, Gap: ui.GapNone},
		siteheader.Render(siteheader.Config{
			Name: "Example",
			Mark: render.Raw(testMark),
			Links: []siteheader.Link{
				{Label: "Overview", Href: "/"},
				{Label: "Pricing", Href: "/pricing"},
				{Label: "Help", Href: "/help", Section: true},
			},
			CTA:     siteheader.Link{Label: "Get started", Href: "/pricing"},
			Actions: ui.ThemeToggle(ui.ThemeToggleConfig{Variant: ui.ThemeToggleIcon}),
		}),
		html.Main(html.MainConfig{}, ui.Container(ui.ContainerConfig{Width: ui.ContainerPage}, render.Join(paras...))),
	)
}

// newHeaderLab serves the header page and opens the measuring browser.
func newHeaderLab(t *testing.T) *headerLab {
	site := app.NewApp("Header")
	// The stagger token the sheet reads: the same Extend an app does.
	site.WithTheme(theme.Default().Extend(siteheader.Tokens))
	site.RegisterScreen(app.NewScreen("/", app.NewStaticComponent(headerPage())), nil)
	host := uihost.New(site)
	fw := framework.NewApp()
	fw.Use(host.RouteMatchMiddleware())
	fw.Mount(host)
	if err := fw.InitPlugins(); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(fw.Router())
	return &headerLab{srv: srv, browser: axetest.NewBrowser(t)}
}

const headerMeasure = `(()=>{const r=s=>{const e=document.querySelector(s);if(!e)return null;const b=e.getBoundingClientRect();return [b.x,b.y,b.width,b.height]};
const h='[data-cui-scope="siteheader"]';
return JSON.stringify({ViewW:innerWidth,ViewH:innerHeight,ScrollW:document.documentElement.scrollWidth,
Header:r(h),Nav:r(h+' nav[aria-label="Primary"]'),Toggle:r(h+' summary'),
Panel:r(h+' details[open] > summary + *'),PanelCTA:r(h+' details[open] nav + div a'),
BarCTA:r(h+' .bar-cta a'),Brand:r(h+' .brand'),Column:r('main p')})})()`

// at opens a fresh tab (tearing the previous page's SSE socket
// down) and measures the page at the given width.
func (l *headerLab) at(t *testing.T, width int64, act ...chromedp.Action[chromedp.Void]) geometry {
	t.Helper()
	ctx, cancel := axetest.NewTab(t, l.browser)
	defer cancel()
	actions := []chromedp.Action[chromedp.Void]{
		front,
		chromedp.EmulateViewport(width, 800),
		chromedp.Navigate(l.srv.URL + "/"),
		chromedp.Poll[chromedp.Void](`!!window.__gofastr`),
	}
	actions = append(actions, act...)
	if err := chromedp.Do(ctx, actions...); err != nil {
		t.Fatalf("chromedp at %d: %v", width, err)
	}
	raw, err := chromedp.Run(ctx, chromedp.Evaluate[string](headerMeasure))
	if err != nil {
		t.Fatalf("chromedp at %d: %v", width, err)
	}
	var g geometry
	if err := json.Unmarshal([]byte(raw), &g); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	return g
}

func shown(b []float64) bool { return b != nil && b[2] > 0 && b[3] > 0 }

func near(a, b float64) bool { return math.Abs(a-b) <= 1 }

func (l *headerLab) wide(t *testing.T) {
	g := l.at(t, 1280)
	if !shown(g.Nav) || !shown(g.BarCTA) {
		t.Errorf("links and the call to action belong in the bar at 1280: nav %v, cta %v", g.Nav, g.BarCTA)
	}
	if shown(g.Toggle) {
		t.Errorf("the phone menu's toggle shows at 1280: %v", g.Toggle)
	}
}

func (l *headerLab) onThePageColumn(t *testing.T) {
	g := l.at(t, 1440)
	if !near(g.Brand[0], g.Column[0]) || !near(g.BarCTA[0]+g.BarCTA[2], g.Column[0]+g.Column[2]) {
		t.Errorf("the bar's content should span main's column %v: brand %v, cta %v", g.Column, g.Brand, g.BarCTA)
	}
	g = l.at(t, 390)
	if !near(g.Brand[0], g.Column[0]) {
		t.Errorf("at 390 the brand should start on main's text edge %v: %v", g.Column[0], g.Brand)
	}
}

func (l *headerLab) phone(t *testing.T) {
	g := l.at(t, 390)
	if shown(g.Nav) || shown(g.BarCTA) {
		t.Errorf("links and the bar's call to action should fold into the menu at 390: nav %v, cta %v", g.Nav, g.BarCTA)
	}
	if !shown(g.Toggle) {
		t.Errorf("the menu toggle is missing at 390")
	}
	if g.ScrollW > g.ViewW+1 {
		t.Errorf("the page scrolls sideways at 390: scrollWidth %v", g.ScrollW)
	}
}

func (l *headerLab) phoneMenuOpen(t *testing.T) {
	g := l.at(t, 390, chromedp.Click(`[data-cui-scope="siteheader"] summary`, chromedp.NodeVisible),
		chromedp.Poll[chromedp.Void](`!!document.querySelector('[data-cui-scope="siteheader"] details[open]')`),
		// The panel slides in; measure where it settles.
		chromedp.Poll[chromedp.Void](`document.getAnimations().every(a => a.playState === 'finished')`))
	if !shown(g.Panel) {
		t.Fatalf("the open menu draws no panel")
	}
	top := g.Header[1] + g.Header[3]
	if !near(g.Panel[1], top) || !near(g.Panel[0], 0) || !near(g.Panel[2], g.ViewW) || !near(g.Panel[1]+g.Panel[3], g.ViewH) {
		t.Errorf("the panel should cover the viewport under the bar (top %v, viewport %vx%v): %v", top, g.ViewW, g.ViewH, g.Panel)
	}
	if !shown(g.PanelCTA) {
		t.Errorf("the call to action is missing from the open menu")
	}
}

// Opening the menu moves, visibly, and closing runs it back. motion
// reports the transitions running on the panel (and inside it) just
// after a click: the longest delay+duration in ms, the properties,
// and whether the panel is still drawn.
type motion struct {
	Longest float64
	Props   []string
	Drawn   bool
}

const motionProbe = `(()=>{const p=document.querySelector('[data-cui-scope="siteheader"] details > summary + *');
const as=p.getAnimations({subtree:true});
return JSON.stringify({Longest:Math.max(0,...as.map(a=>{const t=a.effect.getComputedTiming();return t.delay+t.duration})),
Props:as.filter(a=>a.effect.target===p).map(a=>a.transitionProperty),Drawn:p.getBoundingClientRect().height>0})})()`

var (
	menuToggle  = chromedp.Click(`[data-cui-scope="siteheader"] summary`, chromedp.NodeVisible)
	menuSettled = chromedp.Poll[chromedp.Void](`document.getAnimations().every(a => a.playState === 'finished')`)
)

// run opens the phone menu in a fresh tab, closing it again when
// closing is set, and probes the motion the last click started.
func (l *headerLab) run(t *testing.T, reduce, closing bool) motion {
	t.Helper()
	pref := "no-preference"
	if reduce {
		pref = "reduce"
	}
	ctx, cancel := axetest.NewTab(t, l.browser)
	defer cancel()
	actions := []chromedp.Action[chromedp.Void]{
		front,
		chromedp.EmulateViewport(390, 800),
		chromedp.Func(func(ctx context.Context, t *chromedp.Target) error {
			_, err := cdp.Call(ctx, t, emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{Features: []*emulation.MediaFeature{{Name: "prefers-reduced-motion", Value: pref}}})
			return err
		}),
		chromedp.Navigate(l.srv.URL + "/"),
		chromedp.Poll[chromedp.Void](`!!window.__gofastr`),
		menuToggle,
	}
	if closing {
		actions = append(actions, menuSettled, menuToggle)
	}
	if err := chromedp.Do(ctx, actions...); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	raw, err := chromedp.Run(ctx, chromedp.Evaluate[string](motionProbe))
	if err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	var m motion
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	return m
}

func (l *headerLab) menuAnimatesOpen(t *testing.T) {
	m := l.run(t, false, false)
	// A 150ms nudge read as no motion at all.
	if m.Longest < 300 {
		t.Errorf("opening should run visible motion for at least 300ms, the longest runs %vms", m.Longest)
	}
	if !slices.Contains(m.Props, "clip-path") {
		t.Errorf("the panel should unroll (a clip-path transition), it runs %v", m.Props)
	}
}

func (l *headerLab) menuAnimatesClosed(t *testing.T) {
	m := l.run(t, false, true)
	if !m.Drawn || !slices.Contains(m.Props, "clip-path") {
		t.Errorf("closing should keep the panel drawn while it rolls back up: drawn %v, running %v", m.Drawn, m.Props)
	}
}

func (l *headerLab) menuStillUnderReducedMotion(t *testing.T) {
	if m := l.run(t, true, false); m.Longest != 0 {
		t.Errorf("reduced motion should open the menu with no transitions, one runs %vms", m.Longest)
	}
}

func (l *headerLab) pinned(t *testing.T) {
	g := l.at(t, 1280, chromedp.Evaluate[chromedp.Void](`window.scrollTo(0, 1200)`), chromedp.Poll[chromedp.Void](`scrollY >= 1200`))
	if !near(g.Header[1], 0) {
		t.Errorf("the bar should stay at the top after scrolling 1200px, it is at y=%v", g.Header[1])
	}
}
