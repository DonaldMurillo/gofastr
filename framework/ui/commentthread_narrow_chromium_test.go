package ui_test

import (
	"strings"
	"testing"

	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/ui/theme"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

func TestCommentThreadNarrowIndentVisible(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	th := theme.Default()
	var css strings.Builder
	for _, e := range registry.All() {
		css.WriteString(e.CSSFor(th))
		css.WriteString("\n")
	}
	head := `<meta name="viewport" content="width=device-width, initial-scale=1">` +
		"<style>" + th.CSSCustomProperties() + "\n" + css.String() + "</style>"
	body := ui.CommentThread(ui.CommentThreadConfig{
		ID:    "ct",
		Label: "Discussion",
		Comments: []ui.Comment{{
			ID:     "c0",
			Byline: render.Text("mina"),
			Body:   html.Paragraph(html.TextConfig{}, render.Text("Root comment text.")),
			Replies: []ui.Comment{{
				ID:     "c1",
				Byline: render.Text("devon"),
				Body:   html.Paragraph(html.TextConfig{}, render.Text("First reply level.")),
				Replies: []ui.Comment{{
					ID:     "c2",
					Byline: render.Text("aiko"),
					Body:   html.Paragraph(html.TextConfig{}, render.Text("Second reply level with https://example.com/very/long/path/segment.")),
				}},
			}},
		}},
	})
	for _, width := range []int64{320, 360} {
		srv := themeTestPageWithHead(t, head, `<div style="padding: 16px; box-sizing: border-box; inline-size: 100%">`+string(body)+`</div>`)
		ctx := moduleTestCtxURL(t, srv.URL, chromedp.EmulateViewport(width, 800), prefersScheme("dark"))
		var got struct {
			ContainerType string  `json:"containerType"`
			Step1         float64 `json:"step1"`
			Step2         float64 `json:"step2"`
			BorderWidth   float64 `json:"borderWidth"`
			OverflowX     bool    `json:"overflowX"`
		}
		geom := `(() => {
			const root = document.getElementById('ct');
			const c0 = document.getElementById('c0').getBoundingClientRect().left;
			const c1 = document.getElementById('c1').getBoundingClientRect().left;
			const c2 = document.getElementById('c2').getBoundingClientRect().left;
			const replies = root.querySelector('.fui-comment-thread__replies');
			return {
				containerType: getComputedStyle(root).containerType,
				step1: c1 - c0,
				step2: c2 - c1,
				borderWidth: parseFloat(getComputedStyle(replies).borderInlineStartWidth) || 0,
				overflowX: document.documentElement.scrollWidth > document.documentElement.clientWidth + 1,
			};
		})()`
		if err := chromedp.Do(ctx, chromedptest.EvalInto(geom, &got)); err != nil {
			t.Fatalf("width %d: geometry: %v", width, err)
		}
		if got.ContainerType != "inline-size" {
			t.Fatalf("width %d: containerType = %q, want inline-size (sheet not applied)", width, got.ContainerType)
		}
		if got.Step1 < 10 || got.Step2 < 10 {
			t.Errorf("width %d: nested reply indent too narrow: step1=%.1f step2=%.1f (want >= 10px)", width, got.Step1, got.Step2)
		}
		if got.BorderWidth < 2 {
			t.Errorf("width %d: thread line width = %.1fpx, want >= 2px", width, got.BorderWidth)
		}
		if got.OverflowX {
			t.Errorf("width %d: nested thread overflows viewport horizontally", width)
		}
	}
}
