//go:build chromium

package ui

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/framework/ui/theme"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

// A checkbox whose label is longer than its line keeps the label beside
// the box, wrapping inside the text: the row used to wrap, so on a phone
// the whole label dropped under the box.
func TestLongChoiceLabelStaysBesideItsBox(t *testing.T) {
	t.Parallel()
	th := theme.Default(theme.Overrides{})
	css := th.CSSCustomProperties() + toggleStyle.Entry().CSSFor(th)
	page := CheckboxGroup(CheckboxGroupConfig{Name: "events", Legend: "Events", Options: []CheckboxGroupOption{
		{Value: "long", Label: strings.Repeat("A label far longer than the narrow column it sits in. ", 3)},
	}})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<!doctype html><html><meta charset=utf-8><style>%s</style><main id=m>%s</main>`, css, string(page))
	}))
	defer srv.Close()

	allocCtx, cancelAlloc := chromedp.NewExecAllocator(context.Background(),
		append(chromedp.DefaultExecAllocatorOptions[:], chromedp.WSURLReadTimeout(90*time.Second), chromedp.StartTimeout(90*time.Second), chromedp.NoSandbox, chromedp.WindowSize(320, 600))...)
	defer cancelAlloc()
	ctx, cancel := chromedp.NewContext(allocCtx)
	defer cancel()
	ctx, cancelTimeout := context.WithTimeout(ctx, 60*time.Second)
	defer cancelTimeout()

	var box, text map[string]float64
	rect := `(s => { const r = document.querySelector(s).getBoundingClientRect(); return {top: r.top, bottom: r.bottom, left: r.left, right: r.right}; })`
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL),
		chromedptest.EvalInto(rect+`('.fui-choice__input')`, &box),
		chromedptest.EvalInto(rect+`('.fui-choice__text')`, &text),
	); err != nil {
		t.Fatal(err)
	}
	if text["top"] >= box["bottom"] {
		t.Errorf("the label starts at y=%v, below its box (bottom y=%v): it wrapped under the box", text["top"], box["bottom"])
	}
	if text["left"] < box["right"] {
		t.Errorf("the label starts at x=%v, left of its box's right edge x=%v", text["left"], box["right"])
	}
}
