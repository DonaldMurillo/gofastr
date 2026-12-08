package headless

import (
	"context"
	"net/http"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/chromedp"
)

func TestComboboxEnterNeverSubmits(t *testing.T) {
	box := Combobox(ComboboxProps{ID: "search", Name: "q", Label: "Search",
		Island: &Island{Endpoint: "/results", Signal: "results"}, NoScriptAction: "/search",
	}, nil)
	server := startBehaviorServer(t, string(box), func(mux *http.ServeMux) {
		mux.HandleFunc("/results", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(ComboboxRows("search-listbox", []ComboboxOption{{Label: "Docs", Href: "/docs"}}, nil)))
		})
	})
	ctx := behaviorPage(t, server)
	if !pollTrue(ctx, comboboxLoaded) {
		t.Fatal("combobox module did not load")
	}
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](`window.__submits = 0; document.querySelector('form').addEventListener('submit', event => { event.preventDefault(); window.__submits++; });`),
		chromedp.Click(chromedp.ID(`search`)),
		chromedp.SendKeys(chromedp.ID(`search`), "docs"),
	); err != nil {
		t.Fatal(err)
	}
	if !pollTrue(ctx, `!!document.querySelector('#search-listbox [role="option"]')`) {
		t.Fatal("island results did not arrive")
	}
	for _, state := range []string{"open", "closed", "empty"} {
		t.Run(state, func(t *testing.T) {
			var submits int
			if err := chromedp.Do(ctx,
				chromedp.Evaluate[chromedp.Void](`(() => { const input = document.getElementById('search'); input.removeAttribute('aria-activedescendant'); input.setAttribute('aria-expanded', '`+state+`' === 'closed' ? 'false' : 'true'); if ('`+state+`' === 'empty') document.getElementById('search-listbox').replaceChildren(); })()`),
				chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
					return chromedp.Do(ctx, chromedptest.Send(input.DispatchKeyEvent, input.DispatchKeyEventParams{Type: input.DispatchKeyEventTypeKeyDown, Key: "Enter", Code: "Enter", WindowsVirtualKeyCode: 13, Text: "\r"}))
				}),
				chromedptest.EvalInto(`window.__submits`, &submits),
			); err != nil {
				t.Fatal(err)
			}
			if submits != 0 {
				t.Fatalf("Enter submitted the no-script form %d times", submits)
			}
		})
	}
}
