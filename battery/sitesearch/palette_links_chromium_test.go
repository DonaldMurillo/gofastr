//go:build chromium

package sitesearch

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/runtime"
	_ "github.com/DonaldMurillo/gofastr/framework/headless"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/cdproto/target"
	"github.com/chromedp/chromedp"
)

func TestPaletteMiddleClickOpensTab(t *testing.T) {
	module, ok := runtime.Module("headless-combobox")
	if !ok {
		t.Fatal("combobox module is not registered")
	}
	server := httptest.NewServer(paletteMux(module))
	t.Cleanup(server.Close)
	ctx := chromedptest.Context(t)
	chromedptest.MustDo(t, ctx, chromedp.Navigate(server.URL), chromedp.Poll[chromedp.Void](`!!window.__gofastr._sitesearch`),
		chromedp.SendKeys(`#q`, "birch"), chromedp.Poll[chromedp.Void](`document.querySelectorAll('#lb [role="option"]').length === 3`))
	for index, path := range []string{"/birch", "/birch#leaves", "/search?q=birch"} {
		middleClickOpens(t, ctx, index, server.URL, path)
	}
	var intact bool
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`window.picks.length === 0 && document.getElementById('q').value === 'birch' && [...document.querySelectorAll('#lb [role="option"]')].every(row => row.matches('a[href][tabindex="-1"]') && row.parentElement.matches('li[role="none"]'))`, &intact))
	if !intact {
		t.Error("result links changed the picker or lost native option semantics")
	}
	chromedptest.MustDo(t, ctx, chromedp.Click(`#lb [role="option"] span`), chromedp.Poll[chromedp.Void](`window.picks.length === 1 && window.picks[0] === '/birch'`))
}

// paletteMux serves a combobox page with the search client, and a
// query endpoint that answers one page with one section.
func paletteMux(module string) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<!doctype html><html lang="en"><div data-hui-combobox>
<input id="q" data-hui-combobox-input role="combobox" aria-controls="lb" aria-expanded="false">
<ul id="lb" role="listbox" data-search data-search-all="/search" data-search-all-label="All {{q}}" data-hui-combobox-listbox hidden></ul>
</div><script>window.picks = []; window.__gofastr = {formatNumber: String, navigate: dest => window.picks.push(dest)};</script>
<script src="/combobox.js"></script><script src="/client.js"></script>`)
	})
	mux.HandleFunc("/combobox.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript")
		fmt.Fprint(w, module)
	})
	mux.HandleFunc("/client.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript")
		fmt.Fprint(w, clientJS)
	})
	mux.HandleFunc(Root+"query", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"results":[{"url":"/birch","title":"Birch","sections":[{"heading":"Leaves","id":"leaves"}]}]}`)
	})
	return mux
}

// middleClickOpens middle-clicks the index-th option and checks that a
// tab opens at the server's path, then closes it.
func middleClickOpens(t *testing.T, ctx context.Context, index int, serverURL, path string) {
	t.Helper()
	var point []float64
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(fmt.Sprintf(`(() => { const row = document.querySelectorAll('#lb [role="option"]')[%d]; const rect = row.firstElementChild.getBoundingClientRect(); return [rect.x + rect.width / 2, rect.y + rect.height / 2]; })()`, index), &point))
	waitCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	opened := make(chan target.ID, 1)
	chromedp.ListenBrowser(waitCtx, func(event any) {
		if changed, ok := event.(*target.EventTargetInfoChanged); ok && changed.TargetInfo.URL == serverURL+path {
			select {
			case opened <- changed.TargetInfo.TargetID:
			default:
			}
		}
	})
	chromedptest.MustDo(t, ctx, chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
		return middleClick(ctx, point)
	}))
	select {
	case targetID := <-opened:
		if targetID == "" {
			t.Errorf("middle-click did not open %s", path)
		} else if _, err := chromedp.CallBrowser(ctx, target.CloseTarget, target.CloseTargetParams{TargetID: targetID}); err != nil {
			t.Error(err)
		}
	case <-waitCtx.Done():
		t.Errorf("middle-click did not open %s", path)
	}
}

// middleClick presses and releases the middle button at point.
func middleClick(ctx context.Context, point []float64) error {
	for _, eventType := range []input.DispatchMouseEventType{input.DispatchMouseEventTypeMousePressed, input.DispatchMouseEventTypeMouseReleased} {
		if err := chromedp.Do(ctx, chromedptest.Send(input.DispatchMouseEvent, input.DispatchMouseEventParams{Type: eventType, X: point[0], Y: point[1], Button: input.MouseButtonMiddle, ClickCount: 1})); err != nil {
			return err
		}
	}
	return nil
}
