//go:build chromium

package sitesearch

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/cdproto/target"
	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/runtime"
	_ "github.com/DonaldMurillo/gofastr/framework/headless"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

func serveScriptsAndFiles(mux *http.ServeMux, scripts map[string]string, files map[string][]byte) {
	for path, src := range scripts {
		mux.HandleFunc(path, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/javascript")
			_, _ = fmt.Fprint(w, src)
		})
	}
	if files != nil {
		mux.HandleFunc(Root+"{file}", func(w http.ResponseWriter, r *http.Request) {
			body, ok := files[r.PathValue("file")]
			if !ok {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(body)
		})
	}
}

func newClientServer(t *testing.T, html string, extraJS map[string]string, queryFn func(http.ResponseWriter, *http.Request), files map[string][]byte) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprint(w, html)
	})
	scripts := map[string]string{"/client.js": clientJS}
	for k, v := range extraJS {
		scripts[k] = v
	}
	serveScriptsAndFiles(mux, scripts, files)
	if queryFn != nil {
		mux.HandleFunc(Root+"query", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			queryFn(w, r)
		})
	}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func parityCorpus() []Page {
	long := strings.Repeat("Filler words keep this section long enough to cut. ", 12)
	return []Page{
		{URL: "/docs/forms", Title: "Forms", Group: "Docs", Sections: []Section{
			{Text: "Build a form from FormField parts. " + long},
			{ID: "validation", Heading: "Validation", Text: long + "Errors render beside each field; validation runs on the server. " + long},
			{ID: "server-errors", Heading: "Server errors", Text: "The server returns a field map of errors."},
		}},
		{URL: "/docs/palette", Title: "Command palette", Group: "Docs", Sections: []Section{
			{Text: "ui.CommandPalette opens on ⌘K. Palette palette palette palette."},
			{ID: "search", Heading: "Search", Text: "Full-text search over every rendered page."},
		}},
		{URL: "/components/table", Title: "DataTable", Group: "Components", Sections: []Section{
			{Text: "A sortable table with pagination. Café crème and naïve résumé rows."},
			{ID: "columns", Heading: "Columns", Text: "Columns declare a renderer; the server sorts."},
		}},
		{URL: "/blog/日本", Title: "日本語 support", Sections: []Section{{Text: "Unicode words like 日本語 and Straße index as letters."}}},
		{URL: "/blog/greek", Title: "ΟΣ ΚΟΣΜΟΣ", Sections: []Section{{Text: "İSTANBUL and İzmir, in capitals."}}},
		{URL: "/examples/tracker", Title: "Tracker", Group: "Examples", Sections: []Section{{Text: "An issue tracker with forms, a palette and server-rendered tables."}}},
		{URL: "/components/authcard", Title: "AuthCard", Group: "Components", Sections: []Section{{Text: "A sign-in card. Auth for auth pages."}}},
		{URL: "/docs/auth", Title: "Authentication", Group: "Docs", Sections: []Section{{Text: "Install github.com/DonaldMurillo/gofastr-plugins/formbuilder first. " + long + "Then a form signs the session in."}}},
		{URL: "/components/toc", Title: "TableOfContents", Group: "Components", Sections: []Section{{Text: "A table of contents for long pages."}}},
		{URL: "/components/themepicker", Title: "ThemePicker", Sections: []Section{{Text: "Pick a theme; the theme sticks."}}},
		{URL: "/docs/theming", Title: "Theming", Sections: []Section{{Text: "Tokens drive caching and colors."}}},
		{URL: "/blog/datatables", Title: "Datatables", Sections: []Section{{Text: "Notes on datatable layouts."}}},
		{URL: "/docs/formatter", Title: "Formatter", Sections: []Section{{Text: "Formatters reshape values. " + long + "A form uses one to format dates."}}},
		{URL: "/docs/form-format", Title: "Form format options", Sections: []Section{{Text: "How a form picks its format."}}},
		{URL: "/docs/go", Title: "Go", Sections: []Section{{Text: "Written in Go, the gofastr way; go install it."}}},
	}
}

var parityQueries = []string{
	"forms", "form", "fo", "valid", "server", "server errors", "palette", "commandpalette", "command pal",
	"table", "tab", "café", "cafe", "résumé", "日本語", "straße", "errors field", "zzz", "forms zzz", "f", "",
	"Pagination", "the", "renders", "palette search", "columns sort", "ΟΣ", "οσ", "κοσμοσ", "ΚΟΣΜΟΣ",
	"İSTANBUL", "istanbul", "izmir", "auth", "authentication", "data table", "tables", "formbuilder",
	"sign forms", "theme", "theming", "cache", "themes", "free", "datatable", "form format", "format form",
	"formatter", "form formatters", "go", "gof", "go install",
}

func countShards(files map[string][]byte) int {
	n := 0
	for f := range files {
		if strings.HasPrefix(f, "t-") {
			n++
		}
	}
	return n
}

func normalize(rs []Result) []Result {
	if len(rs) == 0 {
		return nil
	}
	for i := range rs {
		if len(rs[i].Sections) == 0 {
			rs[i].Sections = nil
		}
		if len(rs[i].Excerpt) == 0 {
			rs[i].Excerpt = nil
		}
		for j := range rs[i].Sections {
			if len(rs[i].Sections[j].Excerpt) == 0 {
				rs[i].Sections[j].Excerpt = nil
			}
		}
	}
	return rs
}

func jsString(s string) string { b, _ := json.Marshal(s); return string(b) }

func checkParityQuery(t *testing.T, ctx context.Context, idx *Index, q string) bool {
	t.Helper()
	want := normalize(idx.Search(q, 8))
	var raw string
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`window.__gofastr._sitesearch.staticSearch(`+jsString(q)+`, 8).then(r => JSON.stringify(r))`, &raw, chromedp.EvalAwaitPromise))
	var got []Result
	noErr(t, json.Unmarshal([]byte(raw), &got))
	if !reflect.DeepEqual(normalize(got), want) {
		g, _ := json.MarshalIndent(got, "", " ")
		w, _ := json.MarshalIndent(want, "", " ")
		t.Errorf("query %q: browser\n%s\nGo\n%s", q, g, w)
	}
	return len(want) > 0
}

func checkParity(t *testing.T, idx *Index, files map[string][]byte) {
	srv := newClientServer(t, `<!doctype html><html data-cui-static><meta charset=utf-8><script src="/client.js"></script><script src="/static.js"></script>`,
		map[string]string{"/static.js": staticJS}, nil, files)
	ctx := chromedptest.Context(t)
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL+"/"), pollExpr(`!!window.__gofastr?._sitesearch?.staticSearch`, 0))
	nonEmpty := 0
	for _, q := range parityQueries {
		if checkParityQuery(t, ctx, idx, q) {
			nonEmpty++
		}
	}
	expect(t, nonEmpty >= len(parityQueries)-7, "only %d of %d queries returned results", nonEmpty, len(parityQueries))
}

func TestStaticSearchMatchesGo(t *testing.T) {
	idx := Build(parityCorpus())
	t.Run("shipped", func(t *testing.T) {
		files := must(idx.Files())(t)
		assert(t, countShards(files) >= 5, "%d shards, want >= 5", countShards(files))
		checkParity(t, idx, files)
	})
	t.Run("split", func(t *testing.T) {
		files, shipped := must(idx.files(1))(t), must(idx.Files())(t)
		assert(t, countShards(files) > countShards(shipped), "split %d <= shipped %d", countShards(files), countShards(shipped))
		checkParity(t, idx, files)
	})
}

func TestClientShowsLoadingAndEmptyRows(t *testing.T) {
	srv := newClientServer(t, `<!doctype html><html><meta charset=utf-8>
<div data-hui-combobox><input data-hui-combobox-input id="q" aria-controls="lb" aria-expanded="false">
<ul id="lb" role="listbox" hidden data-search data-search-loading="Loading…" data-search-empty="No matches"></ul></div>
<script src="/client.js"></script>`, nil, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("q") == "slow" {
			time.Sleep(time.Second)
			_, _ = fmt.Fprint(w, `{"results":[{"url":"/a","title":"Slow page"}]}`)
			return
		}
		_, _ = fmt.Fprint(w, `{"results":[]}`)
	}, nil)
	ctx, rows := chromedptest.Context(t), `[...document.querySelectorAll('#lb [data-search-result]')].map(li => li.textContent).join('|')`
	chromedptest.MustDo(t, ctx,
		chromedp.Navigate(srv.URL+"/"), pollExpr(`!!window.__gofastr?._sitesearch`, 0),
		chromedp.SendKeys(chromedp.ID(`q`), "slow"),
		pollExpr(rows+` === 'Loading…'`, 5*time.Second), pollExpr(rows+`.startsWith('Slow page')`, 5*time.Second),
		chromedp.Evaluate[chromedp.Void](`document.getElementById("q").value = ""`),
		chromedp.SendKeys(chromedp.ID(`q`), "zzqx"), pollExpr(rows+` === 'No matches'`, 5*time.Second),
	)
}

func TestClientCountsWithoutRuntime(t *testing.T) {
	srv := newClientServer(t, `<!doctype html><html lang="en"><meta charset=utf-8>
<div data-hui-combobox><input data-hui-combobox-input id="q" aria-controls="lb" aria-expanded="false">
<ul id="lb" role="listbox" hidden data-search data-hui-combobox-count="{{n}} results"></ul>
<p data-hui-combobox-status></p></div><script src="/client.js"></script>`, nil, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, `{"results":[{"url":"/a","title":"Alpha"},{"url":"/b","title":"Beta"}]}`)
	}, nil)
	ctx, status := chromedptest.Context(t), `document.querySelector('[data-hui-combobox-status]').textContent`
	var got string
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL+"/"), pollExpr(`!!window.__gofastr?._sitesearch`, 0),
		chromedp.SendKeys(chromedp.ID(`q`), "al"), pollExpr(status+` !== ''`, 5*time.Second), chromedptest.EvalInto(status, &got))
	expect(t, got == "2 results", "status = %q", got)
}

func TestExportedPageLoadsRanker(t *testing.T) {
	files := must(Build(parityCorpus()).Files())(t)
	srv := newClientServer(t, `<!doctype html><html data-cui-static><meta charset=utf-8>
<div data-hui-combobox><input data-hui-combobox-input id="q" aria-controls="lb" aria-expanded="false">
<ul id="lb" role="listbox" hidden data-search></ul></div>
<script>window.__gofastr = {loadModule: function (n) { window.asked = n; return new Promise(function (ok) {
  const s = document.createElement('script'); s.src = '/' + n + '.js'; s.onload = ok; document.head.appendChild(s);
}); }};</script><script src="/client.js"></script>`, map[string]string{"/sitesearch-static.js": staticJS}, nil, files)
	ctx, rows := chromedptest.Context(t), `[...document.querySelectorAll('#lb [data-search-result] .fui-cmd-palette__option-label')].map(s => s.textContent).join('|')`
	var got, asked string
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL+"/"), pollExpr(`!!window.__gofastr?._sitesearch`, 0),
		chromedp.SendKeys(chromedp.ID(`q`), "server errors"), pollExpr(rows+` !== ''`, 5*time.Second),
		chromedptest.EvalInto(rows, &got), chromedptest.EvalInto(`window.asked`, &asked))
	expect(t, strings.HasPrefix(got, "Forms|Server errors"), "rows = %q", got)
	e, ok := registry.LookupBehavior(asked)
	expect(t, ok && e.Source == staticJS, "asked = %q", asked)
}

func TestClientAnswersEarlyQuery(t *testing.T) {
	srv := newClientServer(t, `<!doctype html><html><meta charset=utf-8>
<div data-hui-combobox><input data-hui-combobox-input id="q" aria-controls="lb" aria-expanded="false" value="forms">
<ul id="lb" role="listbox" hidden data-search></ul></div>
<script>document.getElementById('q').focus()</script><script src="/client.js"></script>`, nil, func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, `{"results":[{"url":"/docs/forms","title":"Found %s"}]}`, r.URL.Query().Get("q"))
	}, nil)
	ctx, rows := chromedptest.Context(t), `[...document.querySelectorAll('#lb [data-search-result]')].map(li => li.textContent).join('|')`
	var got string
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL+"/"), pollExpr(rows+` !== ''`, 5*time.Second), chromedptest.EvalInto(rows, &got))
	expect(t, got == "Found forms", "rows = %q", got)
}

func TestClientKeepsRowsThatStay(t *testing.T) {
	srv := newClientServer(t, `<!doctype html><html><meta charset=utf-8>
<div data-hui-combobox><input data-hui-combobox-input id="q" aria-controls="lb" aria-expanded="false">
<ul id="lb" role="listbox" hidden data-search></ul></div><script src="/client.js"></script>`, nil, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("q")
		_, _ = fmt.Fprintf(w, `{"results":[{"url":"/docs/forms","title":"Forms %s"},{"url":"/%s","title":"Other %s"}]}`, q, q, q)
	}, nil)
	ctx, rows := chromedptest.Context(t), `[...document.querySelectorAll('#lb [data-search-result]')]`
	var kept []bool
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL+"/"), pollExpr(`!!window.__gofastr?._sitesearch`, 0),
		chromedp.SendKeys(chromedp.ID(`q`), "fo"), pollExpr(rows+`.length === 2`, 5*time.Second),
		chromedp.Evaluate[chromedp.Void](rows+`.forEach(li => li.mark = true)`),
		chromedp.SendKeys(chromedp.ID(`q`), "r"), pollExpr(rows+`[0].textContent === 'Forms for'`, 5*time.Second),
		chromedptest.EvalInto(rows+`.map(li => !!li.mark)`, &kept))
	expect(t, reflect.DeepEqual(kept, []bool{true, false}), "kept = %v", kept)
}

func TestClientEndsOnSearchPage(t *testing.T) {
	srv := newClientServer(t, `<!doctype html><html><meta charset=utf-8>
<div data-hui-combobox><input data-hui-combobox-input id="q" aria-controls="lb" aria-expanded="false">
<ul id="lb" role="listbox" hidden data-search data-search-empty="None" data-search-all="/search" data-search-all-label="All for “{{q}}” ({{q}})"></ul></div>
<script src="/client.js"></script>`, nil, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("q") == "zzz" {
			_, _ = fmt.Fprint(w, `{"results":[]}`)
			return
		}
		_, _ = fmt.Fprint(w, `{"results":[{"url":"/docs/forms","title":"Forms"}]}`)
	}, nil)
	ctx, last := chromedptest.Context(t), `[...document.querySelectorAll('#lb [data-search-result]')].pop()`
	var label, dest, empty string
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL+"/"), pollExpr(`!!window.__gofastr?._sitesearch`, 0),
		chromedp.SendKeys(chromedp.ID(`q`), "forms&more"), pollExpr(`document.querySelectorAll('#lb [data-search-result]').length === 2`, 5*time.Second),
		chromedptest.EvalInto(last+`.textContent`, &label), chromedptest.EvalInto(last+`.getAttribute('data-cui-push-state')`, &dest),
		chromedp.Evaluate[chromedp.Void](`const q = document.getElementById('q'); q.value = 'zzz'; q.dispatchEvent(new Event('input', {bubbles: true}))`),
		pollExpr(last+`.textContent === 'None'`, 5*time.Second),
		chromedptest.EvalInto(`[...document.querySelectorAll('#lb [data-search-result]')].map(li => li.textContent).join('|')`, &empty))
	expect(t, label == "All for “forms&more” (forms&more)" && dest == "/search?q=forms%26more" && empty == "None", "%q %q %q", label, dest, empty)
}

func comboboxModule(t *testing.T) string {
	t.Helper()
	module, ok := runtime.Module("headless-combobox")
	assert(t, ok, "combobox module not registered")
	return module
}

func middleClick(ctx context.Context, point []float64) error {
	for _, ev := range []input.DispatchMouseEventType{input.DispatchMouseEventTypeMousePressed, input.DispatchMouseEventTypeMouseReleased} {
		if err := chromedp.Do(ctx, chromedptest.Send(input.DispatchMouseEvent, input.DispatchMouseEventParams{Type: ev, X: point[0], Y: point[1], Button: input.MouseButtonMiddle, ClickCount: 1})); err != nil {
			return err
		}
	}
	return nil
}

func middleClickOpens(t *testing.T, ctx context.Context, index int, serverURL, path string) {
	t.Helper()
	var point []float64
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(fmt.Sprintf(`(() => { const r = document.querySelectorAll('#lb [role="option"]')[%d].firstElementChild.getBoundingClientRect(); return [r.x + r.width / 2, r.y + r.height / 2]; })()`, index), &point))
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
	chromedptest.MustDo(t, ctx, chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error { return middleClick(ctx, point) }))
	select {
	case id := <-opened:
		if id == "" {
			t.Errorf("middle-click did not open %s", path)
		} else if _, err := chromedp.CallBrowser(ctx, target.CloseTarget, target.CloseTargetParams{TargetID: id}); err != nil {
			t.Error(err)
		}
	case <-waitCtx.Done():
		t.Errorf("middle-click did not open %s", path)
	}
}

func TestPaletteMiddleClickOpensTab(t *testing.T) {
	srv := newClientServer(t, `<!doctype html><html lang="en"><div data-hui-combobox>
<input id="q" data-hui-combobox-input role="combobox" aria-controls="lb" aria-expanded="false">
<ul id="lb" role="listbox" data-search data-search-all="/search" data-search-all-label="All {{q}}" data-hui-combobox-listbox hidden></ul>
</div><script>window.picks = []; window.__gofastr = {formatNumber: String, navigate: dest => window.picks.push(dest)};</script>
<script src="/combobox.js"></script><script src="/client.js"></script>`,
		map[string]string{"/combobox.js": comboboxModule(t)}, func(w http.ResponseWriter, _ *http.Request) {
			_, _ = fmt.Fprint(w, `{"results":[{"url":"/birch","title":"Birch","sections":[{"heading":"Leaves","id":"leaves"}]}]}`)
		}, nil)
	ctx := chromedptest.Context(t)
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL), pollExpr(`!!window.__gofastr._sitesearch`, 0),
		chromedp.SendKeys(`#q`, "birch"), pollExpr(`document.querySelectorAll('#lb [role="option"]').length === 3`, 0))
	for index, path := range []string{"/birch", "/birch#leaves", "/search?q=birch"} {
		middleClickOpens(t, ctx, index, srv.URL, path)
	}
	var intact bool
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`window.picks.length === 0 && document.getElementById('q').value === 'birch' && [...document.querySelectorAll('#lb [role="option"]')].every(row => row.matches('a[href][tabindex="-1"]') && row.parentElement.matches('li[role="none"]'))`, &intact))
	expect(t, intact, "result links changed picker or lost option semantics")
	chromedptest.MustDo(t, ctx, chromedp.Click(`#lb [role="option"] span`), pollExpr(`window.picks.length === 1 && window.picks[0] === '/birch'`, 0))
}

func TestPaletteShortQueryCloses(t *testing.T) {
	srv := newClientServer(t, `<!doctype html><html lang="en"><meta charset="utf-8">
<div data-hui-combobox><input data-hui-combobox-input id="q" role="combobox" aria-controls="lb" aria-expanded="false">
<ul id="lb" role="listbox" hidden data-search data-hui-combobox-listbox data-hui-combobox-static data-hui-combobox-count="{{n}} results"></ul>
<p data-hui-combobox-status data-hui-combobox-no-results="No matches"></p></div>
<script>window.__gofastr = {formatNumber: String};</script><script src="/combobox.js"></script><script src="/client.js"></script>`,
		map[string]string{"/combobox.js": comboboxModule(t)}, func(w http.ResponseWriter, _ *http.Request) {
			_, _ = fmt.Fprint(w, `{"results":[{"url":"/cedar","title":"Cedar"}]}`)
		}, nil)
	ctx := chromedptest.Context(t)
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL), pollExpr(`!!window.__gofastr._sitesearch`, 0))
	for _, short := range []string{"x", "!", "𐐀", ""} {
		var closed bool
		chromedptest.MustDo(t, ctx,
			chromedp.Evaluate[chromedp.Void](`document.getElementById('q').value = 'cedar'; document.getElementById('q').dispatchEvent(new Event('input', {bubbles: true}))`),
			pollExpr(`!!document.querySelector('#lb [data-search-result]')`, 5*time.Second),
			chromedp.Evaluate[chromedp.Void](`document.getElementById('q').value = `+jsString(short)+`; document.getElementById('q').dispatchEvent(new Event('input', {bubbles: true}))`),
			chromedptest.EvalInto(`document.getElementById('q').getAttribute('aria-expanded') === 'false' && !document.getElementById('q').getAttribute('aria-activedescendant') && document.getElementById('lb').hidden && !document.querySelector('#lb [data-search-result]') && document.querySelector('[data-hui-combobox-status]').textContent === ''`, &closed))
		expect(t, closed, "short query %q left open", short)
	}
	var commands bool
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`(() => { const c = document.createElement('li'); c.id = 'catalog'; c.setAttribute('role', 'option'); c.textContent = 'Catalog'; document.getElementById('lb').append(c); document.getElementById('q').value = 'c'; document.getElementById('q').dispatchEvent(new Event('input', {bubbles: true})); })()`),
		chromedptest.EvalInto(`document.getElementById('q').getAttribute('aria-expanded') === 'true' && !document.getElementById('catalog').hidden && document.querySelector('[data-hui-combobox-status]').textContent === '1 results'`, &commands))
	expect(t, commands, "short query hid matching command")
}
