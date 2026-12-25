package ui_test

import (
	"strconv"
	"testing"
	"time"

	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

func TestSearchClearTracksFormReset(t *testing.T) {
	t.Parallel()
	for _, initial := range []string{"server search", ""} {
		t.Run(initial, func(t *testing.T) {
			input := ui.SearchInput(ui.SearchInputConfig{Name: "q", ID: "query", ExtraAttrs: map[string]string{"value": initial}})
			ctx := moduleTestCtx(t, `<form id="search-form">`+string(input)+`</form>`)
			if !pollJS(ctx, moduleLoaded("searchinput")) {
				t.Fatal("searchinput did not load")
			}
			if err := chromedp.Do(ctx,
				chromedp.Evaluate[chromedp.Void](`(() => { const input = document.getElementById('query'); input.value = input.defaultValue ? '' : 'new search'; input.dispatchEvent(new Event('input', {bubbles:true})); document.getElementById('search-form').reset(); })()`),
				chromedp.Poll[chromedp.Void](`document.querySelector('.fui-search__clear').hidden === (document.getElementById('query').value === '')`, chromedp.WithPollingTimeout(time.Second)),
			); err != nil {
				t.Fatalf("reset left clear-button visibility stale: %v", err)
			}
		})
	}
}

func TestSearchClearWithNamedFormControl(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, control, clear, legacy string }{
		{name: "click", control: "requestSubmit", clear: `document.querySelector('.fui-search__clear').click()`},
		{name: "Escape with legacy submit", control: "submit",
			clear: `input.dispatchEvent(new KeyboardEvent('keydown', {key: 'Escape', bubbles: true, cancelable: true}))`,
			legacy: `HTMLFormElement.prototype.requestSubmit = undefined;
				HTMLFormElement.prototype.submit = function () { record(this); };`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := ui.SearchInput(ui.SearchInputConfig{
				Name: tc.control, ID: "query", Action: "/search", ExtraAttrs: map[string]string{"value": "books"},
			})
			ctx := moduleTestCtx(t, string(input))
			if !pollJS(ctx, moduleLoaded("searchinput")) {
				t.Fatal("searchinput did not load")
			}
			var got string
			if err := chromedp.Do(ctx, chromedptest.EvalInto(`(() => {
				const input = document.getElementById('query');
				history.replaceState(null, '', '?' + input.name + '=books');
				let submitted = 'missing';
				const record = form => { submitted = JSON.stringify(Array.from(new FormData(form))); };
				input.form.addEventListener('submit', event => { event.preventDefault(); record(event.target); });
				`+tc.legacy+`
				`+tc.clear+`;
				return submitted;
			})()`, &got)); err != nil {
				t.Fatal(err)
			}
			want := `[["` + tc.control + `",""]]`
			if got != want {
				t.Fatalf("clear submitted %s, want %s", got, want)
			}
		})
	}
}

// The browser honours autofocus once per document, so a field a client
// navigation brings takes focus from the page, and from nothing in use.
func TestSearchAutofocusAfterArrival(t *testing.T) {
	t.Parallel()
	field := func(id, value string) string {
		return string(ui.SearchInput(ui.SearchInputConfig{Name: "q", ID: id, Value: value, Autofocus: true}))
	}
	ctx := moduleTestCtx(t, `<button id="busy">Busy</button><div id="cell" tabindex="-1"></div>`+string(ui.SearchInput(ui.SearchInputConfig{Name: "q", ID: "first"})))
	if !pollJS(ctx, moduleLoaded("searchinput")) {
		t.Fatal("searchinput did not load")
	}
	for _, tc := range []struct{ name, from, value, want string }{
		{"from the page", "cell", "", "query"},
		{"not from a control", "busy", "", "busy"},
		{"not with words in it", "cell", "pooling", "cell"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got string
			if err := chromedp.Do(ctx, chromedptest.EvalInto(`(async () => {
				const cell = document.getElementById('cell');
				document.getElementById('`+tc.from+`').focus();
				cell.innerHTML = `+strconv.Quote(field("query", tc.value))+`;
				window.__gofastr._moduleScanners.searchinput(cell);
				await new Promise((done) => requestAnimationFrame(() => requestAnimationFrame(done)));
				return document.activeElement.id;
			})()`, &got, chromedp.EvalAwaitPromise)); err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Errorf("focus is on %q, want %q", got, tc.want)
			}
		})
	}
}
