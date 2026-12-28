//go:build chromium

package ui

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/framework/ui/theme"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

// The alignment, checklist, caption and opening-heading rules lose to the
// element rules above them if their specificity drops, which only a browser
// shows.
func TestMarkdownProseRulesWin(t *testing.T) {
	page := Markdown(MarkdownConfig{Source: "| a | b | c |\n|---|:-:|--:|\n| 1 | 2 | 3 |\n"}) +
		MarkdownHTML(MarkdownConfig{Continues: true}, `<h2>After a card</h2><ul class="fui-markdown__checks"><li><label><input type="checkbox" disabled> bake</label></li></ul><figure><img alt=""><figcaption>A loaf</figcaption></figure>`)
	css := markdownStyle.Entry().CSSFor(theme.Default())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, "<!doctype html><meta charset=utf-8><style>%s</style>%s", css, page)
	}))
	defer srv.Close()

	allocCtx, cancelAlloc := chromedp.NewExecAllocator(context.Background(), append(chromedp.DefaultExecAllocatorOptions[:],
		chromedp.WSURLReadTimeout(90*time.Second), chromedp.StartTimeout(90*time.Second), chromedp.NoSandbox)...)
	defer cancelAlloc()
	ctx, cancel := chromedp.NewContext(allocCtx)
	defer cancel()
	ctx, cancelTimeout := context.WithTimeout(ctx, 60*time.Second)
	defer cancelTimeout()

	var got map[string]string
	if err := chromedp.Do(ctx, chromedp.Navigate(srv.URL), chromedptest.EvalInto(`(() => {
		const s = (q, p) => getComputedStyle(document.querySelector(q))[p];
		return {
			middle: s('td:nth-child(2)', 'textAlign'), last: s('td:nth-child(3)', 'textAlign'),
			bullets: s('.fui-markdown__checks', 'listStyleType'), figure: s('figure', 'marginInlineStart'),
			heading: String(parseFloat(s('h2', 'marginBlockStart')) > 0),
		};
	})()`, &got)); err != nil {
		t.Fatal(err)
	}
	for k, want := range map[string]string{"middle": "center", "last": "right", "bullets": "none", "figure": "0px", "heading": "true"} {
		if got[k] != want {
			t.Errorf("%s = %q, want %q", k, got[k], want)
		}
	}
}
