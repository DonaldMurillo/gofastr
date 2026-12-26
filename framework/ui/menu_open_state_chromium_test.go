package ui_test

import (
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/ui/theme"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

// An open Menu fills its trigger as an open Dropdown does, so a reader
// sees which trigger owns the panel; a closed one keeps the surface.
// The avatar trigger keeps its ring as its only chrome.
func TestMenuTriggerFillsWhileOpen(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	th := theme.Default()
	var css strings.Builder
	for _, e := range registry.All() {
		css.WriteString(e.ServedCSSFor(th))
		css.WriteString("\n")
	}
	head := "<style>" + th.CSSCustomProperties() + "\n" + css.String() + "</style>"
	items := []ui.MenuItem{{Label: "View", Href: "/v"}}
	body := `<div id="m">` + string(ui.Menu(ui.MenuConfig{ID: "m1", Label: "Actions", Items: items})) + `</div>` +
		`<div id="i">` + string(ui.Menu(ui.MenuConfig{ID: "m2", Label: "Row actions", IconOnly: true, Items: items})) + `</div>` +
		`<div id="a">` + string(ui.Menu(ui.MenuConfig{ID: "m3", Label: "Account", Avatar: &ui.AvatarConfig{Name: "Ada Lovelace"}, Items: items})) + `</div>` +
		`<div id="d">` + string(ui.Dropdown(ui.DropdownConfig{Label: "Filters", Content: render.Text("panel")})) + `</div>`
	srv := themeTestPageWithHead(t, head, body)
	ctx := moduleTestCtxURL(t, srv.URL, chromedp.EmulateViewport(1000, 600), prefersScheme("light"))
	const bg = `(sel) => getComputedStyle(document.querySelector(sel)).backgroundColor`
	var closed, open, iconOpen, avatarOpen, dropOpen string
	chromedptest.MustDo(t, ctx,
		chromedptest.EvalInto(`(`+bg+`)('#m summary')`, &closed),
		chromedp.Evaluate[chromedp.Void](`document.querySelectorAll('details').forEach(d => d.open = true)`),
		// The triggers ease their background over the fast duration.
		chromedp.Sleep(400*time.Millisecond),
		chromedptest.EvalInto(`(`+bg+`)('#m summary')`, &open),
		chromedptest.EvalInto(`(`+bg+`)('#i summary')`, &iconOpen),
		chromedptest.EvalInto(`(`+bg+`)('#a summary')`, &avatarOpen),
		chromedptest.EvalInto(`(`+bg+`)('#d summary')`, &dropOpen),
	)
	if open == closed {
		t.Errorf("an open menu's trigger keeps its closed background %s", open)
	}
	if open != dropOpen || iconOpen != dropOpen {
		t.Errorf("open menu triggers (%s, icon %s) differ from an open dropdown's %s", open, iconOpen, dropOpen)
	}
	if avatarOpen != "rgba(0, 0, 0, 0)" {
		t.Errorf("an open avatar menu took a fill %s; its ring is its only chrome", avatarOpen)
	}
}
