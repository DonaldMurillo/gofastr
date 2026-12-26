package ui_test

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/ui/theme"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// kitSheets is every component's sheet with the default theme, for a page's head.
func kitSheets() string {
	th := theme.Default()
	var css strings.Builder
	for _, e := range registry.All() {
		css.WriteString(e.CSSFor(th) + "\n")
	}
	return "<style>" + th.CSSCustomProperties() + "\n" + css.String() + "</style>"
}

func TestDiffScrollsAsOneRegion(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	head := kitSheets()
	long := strings.Repeat("wide ", 200)
	for _, mode := range []ui.DiffMode{ui.DiffUnified, ui.DiffSplit} {
		server := themeTestPageWithHead(t, head, string(ui.DiffViewer(ui.DiffViewerConfig{Mode: mode, Patch: "--- a\n+++ b\n@@ -1,2 +1,2 @@\n-old\n+" + long + "\n same"})))
		var got struct {
			Stops, Scrollers int
			Name             string
			Wide, Even, Page bool
		}
		if err := chromedp.Do(moduleTestCtxURL(t, server.URL), chromedptest.EvalInto(`(() => {
			const root = document.querySelector('.fui-diff-viewer'), all = [root, ...root.querySelectorAll('*')];
			const rows = [...root.querySelectorAll('.fui-diff-viewer__line,.fui-diff-viewer__row')].map(r => r.getBoundingClientRect().width);
			return {
				Stops: all.filter(e => e.tabIndex >= 0).length,
				Scrollers: all.filter(e => /auto|scroll/.test(getComputedStyle(e).overflowX)).length,
				Name: root.getAttribute('aria-label'),
				Wide: root.scrollWidth > root.clientWidth,
				Even: rows.length > 1 && rows.every(w => Math.abs(w - rows[0]) < 1 && w >= root.scrollWidth - 1),
				Page: document.documentElement.scrollWidth <= innerWidth,
			};
		})()`, &got)); err != nil {
			t.Fatal(err)
		}
		if got.Stops != 1 || got.Scrollers != 1 || got.Name != "Code changes" || !got.Wide || !got.Even || !got.Page {
			t.Errorf("mode %q: %+v, want one named Tab stop that scrolls rows of one width inside the page", mode, got)
		}
	}
}
