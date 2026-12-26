package headless

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"

	"github.com/chromedp/chromedp"
)

const carryPage = `<form id="save" action="/save" method="POST" data-cui-spa data-hui-leave-guard><input id="save-name" name="name"><button id="go" type="submit">Save</button></form>
<details><summary>More</summary><form id="other" action="/other" method="POST" data-cui-spa data-hui-leave-guard data-hui-carry>
<input type="hidden" name="was" value="new" data-hui-carry><input type="hidden" name="return" value="new" data-hui-carry="new"><input type="hidden" name="id" value="7">
<textarea id="words" name="words"></textarea><select id="pick" name="pick"><option>a</option><option>b</option></select><input type="checkbox" id="box" name="box" value="1">%FILE%</form></details>`

// carryServer answers a save with the page it came from, or with another.
func carryServer(t *testing.T, page, back string) *behaviorServer {
	return startBehaviorServer(t, page, func(mux *http.ServeMux) {
		mux.HandleFunc("/save", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, back, http.StatusSeeOther) })
	})
}

func replaceFile(page, input string) string { return strings.Replace(page, "%FILE%", input, 1) }

const carryType = `for (const [id, v] of [['words', 'half written'], ['pick', 'b'], ['box', true], ['save-name', 'x']]) { const e = document.getElementById(id); typeof v === 'boolean' ? e.checked = v : e.value = v; e.dispatchEvent(new Event('input', {bubbles: true})); }
document.querySelector('[name=was]').value = 'old'; document.querySelector('[name=return]').value = 'old';`

// A save that comes back to its page keeps what another form on it holds, and does not ask.
func TestLeaveGuardCarriesTheOtherForm(t *testing.T) {
	t.Parallel()
	b := carryServer(t, replaceFile(carryPage, ""), "/?notice=saved")
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, `!!window.__gofastr._carry`) {
		t.Fatal("the leave guard never loaded")
	}
	var got, left string
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](carryType), chromedp.Click(chromedp.ID(`go`)))
	// The first polls can meet the page as it leaves.
	back := false
	for end := time.Now().Add(6 * time.Second); !back && time.Now().Before(end); {
		back = pollTrue(ctx, `location.search === '?notice=saved' && !!document.getElementById('other')?.hasAttribute('data-hui-dirty')`)
	}
	if !back {
		t.Fatal("the save did not bring the page back with the other form's edit in it")
	}
	chromedptest.MustDo(t, ctx,
		chromedptest.EvalInto(`[words.value, pick.value, box.checked, document.querySelector('[name=was]').value, document.querySelector('[name=return]').value, document.querySelector('details').open, document.getElementById('save-name').value, document.getElementById('save').hasAttribute('data-hui-dirty')].join('|')`, &got),
		chromedptest.EvalInto(`sessionStorage.getItem('gofastr:carry') || ''`, &left))
	if want := "half written|b|true|old|new|true||false"; got != want {
		t.Errorf("after the redraw the page holds %q, want %q", got, want)
	}
	if left != "" {
		t.Errorf("the words stayed in the tab's storage: %s", left)
	}
}

// Words are put aside only for the same page, and only when all of them can come back.
func TestLeaveGuardCarriesNothingElsewhere(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ back, extra, script string }{
		"another page": {back: "/away"},
		"a file":       {back: "/", script: `document.getElementById('file').dispatchEvent(new Event('change', {bubbles: true}));`},
	} {
		t.Run(name, func(t *testing.T) {
			b := carryServer(t, replaceFile(carryPage, `<input type="file" id="file" name="file">`), c.back)
			ctx := behaviorPage(t, b)
			if !pollTrue(ctx, `!!window.__gofastr._carry`) {
				t.Fatal("the leave guard never loaded")
			}
			var kept string
			var dirty bool
			chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](carryType+c.script+`window.__gofastr._carry({url: new URL(`+"`"+c.back+"`"+`, location.href).href, text: async () => '<form data-hui-leave-guard>'});`, chromedp.EvalAwaitPromise),
				chromedptest.EvalInto(`sessionStorage.getItem('gofastr:carry') || ''`, &kept),
				chromedptest.EvalInto(`document.getElementById('other').hasAttribute('data-hui-dirty')`, &dirty))
			if kept != "" || !dirty {
				t.Errorf("carried %q, still dirty %v; want nothing carried and the edit still guarded", kept, dirty)
			}
		})
	}
}

// Words for a form the redrawn page no longer has are shown, not dropped.
func TestLeaveGuardShowsWordsWhoseFormIsGone(t *testing.T) {
	t.Parallel()
	b := carryServer(t, replaceFile(carryPage, ""), "/")
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, `!!window.__gofastr._carry`) {
		t.Fatal("the leave guard never loaded")
	}
	// The form leaves the page the save comes back to before the guard looks for it.
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](carryType+carryNow+`.then(() => {
const kept = JSON.parse(sessionStorage.getItem('gofastr:carry')); kept.forms.find((f) => f.said.startsWith('half written')).at[0] = '/no-such-form'; sessionStorage.setItem('gofastr:carry', JSON.stringify(kept)); location.reload(); })`))
	if !pollTrue(ctx, `/What you wrote was not sent\.[\s\S]*half written/.test(document.body.innerText)`) {
		t.Error("the words of a form that is gone are nowhere on the page")
	}
}

const carryNow = `window.__gofastr._carry({url: location.href, text: async () => '<form data-hui-leave-guard>'})`

// itemServer serves /item as page writes it for the query and the number of saves so far; a save goes back to back.
func itemServer(t *testing.T, back string, page func(q url.Values, saves int32) string) *behaviorServer {
	var saves atomic.Int32
	return startBehaviorServer(t, "@@ITEM@@", func(mux *http.ServeMux) {
		mux.HandleFunc("/save", func(w http.ResponseWriter, r *http.Request) {
			saves.Add(1)
			http.Redirect(w, r, back, http.StatusSeeOther)
		})
		mux.HandleFunc("/item", func(w http.ResponseWriter, r *http.Request) {
			shell := httptest.NewRecorder()
			mux.ServeHTTP(shell, httptest.NewRequest(http.MethodGet, "/", nil))
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = io.WriteString(w, strings.Replace(shell.Body.String(), "@@ITEM@@", page(r.URL.Query(), saves.Load()), 1))
		})
	})
}

func noteForm(id, attrs, fields string) string {
	return `<form id="note` + id + `" action="/note" method="POST" data-cui-spa data-hui-leave-guard ` + attrs + `>` + fields + `<button type="submit">Note</button></form>`
}

const (
	saveForm  = `<form action="/save" method="POST" data-cui-spa><button id="go" type="submit">Save</button></form>`
	noteWords = `<textarea class="words" name="words"></textarea>`
)

func postsTo(id string) string { return `<button formaction="/note/` + id + `">Post</button>` }

func noteRow(id string) string {
	return noteForm(id, "", `<input type="hidden" name="id" value="`+id+`">`+noteWords)
}

// Words come back only to a form about the record they were written for; any other keeps its own, and they are shown.
func TestLeaveGuardNeverCarriesToAnotherRecord(t *testing.T) {
	t.Parallel()
	token := func(saves int32) string {
		return fmt.Sprintf(`<input type="hidden" name="_csrf" value="t%d"><input type="hidden" name="visit" value="v%d" data-hui-carry="new">`, saves, saves)
	}
	rows := func(before, after string) func(url.Values, int32) string {
		return func(_ url.Values, saves int32) string {
			if saves > 0 {
				return after
			}
			return before
		}
	}
	for name, c := range map[string]carryCase{
		"an earlier row is gone": {back: "/item?id=1", in: "note2", lands: "note2", page: rows(noteRow("1")+noteRow("2")+noteRow("3"),
			noteRow("2")+noteRow("3"))},
		"its own row is gone": {back: "/item?id=1", in: "note2", page: rows(noteRow("1")+noteRow("2")+noteRow("3"),
			noteRow("1")+noteRow("3"))},
		"rows nothing tells apart, one gone": {back: "/item?id=1", in: "noteb", page: rows(noteForm("a", "", noteWords)+noteForm("b", "", noteWords)+noteForm("c", "", noteWords),
			noteForm("b", "", noteWords)+noteForm("c", "", noteWords))},
		"the next record by query": {back: "/item?id=2", in: "note", page: func(url.Values, int32) string { return noteForm("", "", noteWords) }},
		"the query is gone":        {back: "/item", in: "note", page: func(url.Values, int32) string { return noteForm("", "", noteWords) }},
		"the next record by hidden input": {back: "/item?id=1", in: "note", page: func(_ url.Values, saves int32) string {
			return noteForm("", "data-hui-carry", fmt.Sprintf(`<input type="hidden" name="record" value="%d">`, saves)+noteWords)
		}},
		"the next record by button": {back: "/item?id=1", in: "note", page: func(_ url.Values, saves int32) string {
			return noteForm("", "", noteWords+fmt.Sprintf(`<button name="record" value="%d">Close</button>`, saves))
		}},
		"other fields": {back: "/item?id=1", in: "note", page: rows(noteForm("", "", noteWords),
			noteForm("", "", `<textarea class="words" name="reason"></textarea>`))},
		"the same query": {back: "/item?id=1", in: "note", lands: "note", page: func(_ url.Values, saves int32) string {
			return noteForm("", "", token(saves)+noteWords)
		}},
		"a record joins the query": {from: "?", back: "/item?id=2", in: "note", page: func(url.Values, int32) string { return noteForm("", "", noteWords) }},
		"rows sorted again, told apart by where a button posts": {back: "/item?id=1", in: "notea", lands: "noteb", page: rows(noteForm("a", "", noteWords+postsTo("1"))+noteForm("b", "", noteWords+postsTo("2")),
			noteForm("a", "", noteWords+postsTo("2"))+noteForm("b", "", noteWords+postsTo("1")))},
		"a form that says the query is not about it": {back: "/item?notice=saved", in: "note", lands: "note", page: func(_ url.Values, saves int32) string {
			return noteForm("", "data-hui-carry", token(saves)+noteWords)
		}},
	} {
		t.Run(name, func(t *testing.T) { c.run(t) })
	}
}

// carryCase saves one form while another holds words, and says where they are after it.
type carryCase struct {
	back, in string
	from     string // the query the words were written under, "?id=1" when empty
	page     func(q url.Values, saves int32) string
	lands    string // the form that has the words after the save; "" shows them instead
}

func (c carryCase) run(t *testing.T) {
	t.Helper()
	b := itemServer(t, c.back, func(q url.Values, saves int32) string {
		return saveForm + fmt.Sprintf(`<i id="saves">%d</i>`, saves) + c.page(q, saves)
	})
	ctx := behaviorPage(t, b)
	chromedptest.MustDo(t, ctx, chromedp.Navigate(b.srv.URL+"/item"+cmp.Or(c.from, "?id=1")))
	if !pollTrue(ctx, `!!window.__gofastr?._carry`) {
		t.Fatal("the leave guard never loaded")
	}
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`{ const w = document.querySelector('#`+c.in+` .words'); w.value = 'half written'; w.dispatchEvent(new Event('input', {bubbles: true})); }`), chromedp.Click(chromedp.ID(`go`)))
	if !pollTrue(ctx, `document.getElementById('saves')?.textContent === '1' && !!window.__gofastr?._carry`) {
		t.Fatal("the save did not bring the page back")
	}
	shown, want := `/What you wrote was not sent\.[\s\S]*half written/.test(document.body.innerText)`, ""
	if c.lands != "" {
		shown, want = "!"+shown, c.lands+":half written"
	}
	if !pollTrue(ctx, shown) {
		t.Errorf("want this to be true: %s", shown)
	}
	var got, left string
	chromedptest.MustDo(t, ctx,
		chromedptest.EvalInto(`[...document.querySelectorAll('.words')].filter((w) => w.value).map((w) => w.form.getAttribute('id') + ':' + w.value).join()`, &got),
		chromedptest.EvalInto(`sessionStorage.getItem('gofastr:carry') || ''`, &left))
	if got != want || left != "" {
		t.Errorf("the words are in %q, want %q; left in the tab: %q", got, want, left)
	}
}

// Where the words could not come back or be shown, the browser asks and nothing is put aside.
func TestLeaveGuardAsksWhenTheAnswerCannotTakeTheWords(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ fields, field, after string }{
		"no guarded form comes back": {noteWords, ".words", ""},
		"a typed password":           {`<input id="pw" type="password" name="pw">`, "#pw", noteRow("1")},
		"a password being shown":     {`<input id="pw" type="text" autocomplete="new-password" name="pw">`, "#pw", noteRow("1")},
		"the kit's password shown":   {`<input id="pw" type="text" data-hui-password name="pw">`, "#pw", noteRow("1")},
	} {
		t.Run(name, func(t *testing.T) {
			b := itemServer(t, "/item", func(_ url.Values, saves int32) string {
				if saves > 0 {
					return saveForm + `<i id="saved"></i>` + c.after
				}
				return saveForm + noteForm("", "", c.fields)
			})
			ctx := behaviorPage(t, b)
			chromedptest.MustDo(t, ctx, chromedp.Navigate(b.srv.URL+"/item"))
			if !pollTrue(ctx, `!!window.__gofastr?._carry`) {
				t.Fatal("the leave guard never loaded")
			}
			// The page's own listener comes after the guard's, so it sees whether the guard asked. A scripted
			// submit leaves the page without user activation, so the browser shows no dialog to wait on.
			chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`{ const w = document.querySelector('`+c.field+`'); w.value = 's3cret'; w.dispatchEvent(new Event('input', {bubbles: true}));
addEventListener('beforeunload', (e) => sessionStorage.setItem('seen', e.defaultPrevented + '|' + sessionStorage.getItem('gofastr:carry'))); document.getElementById('go').click(); }`))
			if !pollTrue(ctx, `sessionStorage.getItem('seen') !== null`) {
				t.Fatal("the page was never left")
			}
			var got string
			chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`sessionStorage.getItem('seen')`, &got))
			if got != "true|null" {
				t.Errorf("asked|put aside = %s, want true|null", got)
			}
		})
	}
}

// A password the reader did not type (the browser filled it in) stays out of the tab's storage, and the rest comes back.
func TestLeaveGuardPutsNoPasswordAside(t *testing.T) {
	t.Parallel()
	b := itemServer(t, "/item", func(url.Values, int32) string {
		return noteForm("", "", noteWords+`<input id="pw" type="password" name="pw"><input id="shown" type="text" autocomplete="current-password" name="shown"><input id="kit" type="text" data-hui-password name="kit">`)
	})
	ctx := behaviorPage(t, b)
	chromedptest.MustDo(t, ctx, chromedp.Navigate(b.srv.URL+"/item"))
	if !pollTrue(ctx, `!!window.__gofastr?._carry`) {
		t.Fatal("the leave guard never loaded")
	}
	var kept string
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`(() => { document.getElementById('pw').value = document.getElementById('shown').value = document.getElementById('kit').value = 's3cret';
const w = document.querySelector('.words'); w.value = 'half written'; w.dispatchEvent(new Event('input', {bubbles: true}));
return `+carryNow+`.then(() => sessionStorage.getItem('gofastr:carry')); })()`, &kept, chromedp.EvalAwaitPromise))
	if !strings.Contains(kept, "half written") || strings.Contains(kept, "s3cret") {
		t.Fatalf("put aside: %s", kept)
	}
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`location.reload()`))
	if !pollTrue(ctx, `document.querySelector('.words')?.value === 'half written' && document.getElementById('pw').value === ''`) {
		t.Error("the words did not come back beside the empty password")
	}
}

// What was put aside for one page is not typed into the same form on another.
func TestLeaveGuardCarriesToItsOwnPathOnly(t *testing.T) {
	t.Parallel()
	b := itemServer(t, "/item", func(url.Values, int32) string { return replaceFile(carryPage, "") })
	b2 := `sessionStorage.setItem('gofastr:carry', sessionStorage.getItem('gofastr:carry').replace('"path":"/item"', '"path":"/elsewhere"'))`
	for name, c := range map[string]struct {
		move string
		want bool
	}{"its own path": {"", true}, "another path": {b2, false}} {
		t.Run(name, func(t *testing.T) {
			ctx := behaviorPage(t, b)
			chromedptest.MustDo(t, ctx, chromedp.Navigate(b.srv.URL+"/item"))
			if !pollTrue(ctx, `!!window.__gofastr?._carry`) {
				t.Fatal("the leave guard never loaded")
			}
			chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](carryType+carryNow+`.then(() => { `+c.move+`; window.name = 'left'; location.reload(); })`))
			// bring takes what was put aside out of the tab, whatever it does with it.
			if !pollTrue(ctx, `window.name === 'left' && !!window.__gofastr?._carry && !sessionStorage.getItem('gofastr:carry')`) {
				t.Fatal("the page did not load again")
			}
			var got string
			chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`document.getElementById('words').value`, &got))
			if (got == "half written") != c.want {
				t.Errorf("the form holds %q, want the words %v", got, c.want)
			}
		})
	}
}

// noteAnd writes one edit in a note form, saves another form and waits for the page that comes back.
func noteAnd(t *testing.T, edit string, page func(saves int32) string) context.Context {
	t.Helper()
	b := itemServer(t, "/item", func(_ url.Values, saves int32) string {
		return saveForm + fmt.Sprintf(`<i id="saves">%d</i>`, saves) + page(saves)
	})
	ctx := behaviorPage(t, b)
	chromedptest.MustDo(t, ctx, chromedp.Navigate(b.srv.URL+"/item"))
	if !pollTrue(ctx, `!!window.__gofastr?._carry`) {
		t.Fatal("the leave guard never loaded")
	}
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`{ const c = document.getElementById('c'); `+edit+`; c.dispatchEvent(new Event('input', {bubbles: true})); }`), chromedp.Click(chromedp.ID(`go`)))
	if !pollTrue(ctx, `document.getElementById('saves')?.textContent === '1' && !!window.__gofastr?._carry`) {
		t.Fatal("the save did not bring the page back")
	}
	return ctx
}

// What the reader did not change shows what the save made of it, and is not sent as an edit.
func TestLeaveGuardBringsBackOnlyWhatChanged(t *testing.T) {
	t.Parallel()
	ctx := noteAnd(t, `c.value = 'half written'`, func(saves int32) string {
		if saves > 0 {
			return noteForm("", "", `<textarea id="c" name="words"></textarea><input name="status" value="closed"><select name="who"><option>Ann</option><option selected>Bo</option></select><input type="checkbox" name="done" value="1" checked>`)
		}
		return noteForm("", "", `<textarea id="c" name="words"></textarea><input name="status" value="open"><select name="who"><option selected>Ann</option><option>Bo</option></select><input type="checkbox" name="done" value="1">`)
	})
	var got string
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`new URLSearchParams(new FormData(document.getElementById('note'))).toString()`, &got))
	if want := "words=half+written&status=closed&who=Bo&done=1"; got != want {
		t.Errorf("the form would send %q, want %q", got, want)
	}
}

// A choice that cannot come back is said like words are.
func TestLeaveGuardSaysAChoiceWasNotSent(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ field, edit, says string }{
		"an option": {`<select id="c" name="pick"><option>Ann</option><option>Bo</option></select>`, `c.value = 'Bo'`, `Bo`},
		"a tick":    {`<label><input type="checkbox" id="c" name="pick" value="1">Send a copy</label>`, `c.checked = true`, `Send a copy`},
		"no tick":   {`<label><input type="checkbox" id="c" name="pick" value="1" checked>Send a copy</label>`, `c.checked = false`, ``},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := noteAnd(t, c.edit, func(saves int32) string {
				if saves > 0 {
					return noteRow("2")
				}
				return noteForm("", "", c.field)
			})
			if !pollTrue(ctx, `/What you wrote was not sent\.[\s\S]*`+c.says+`/.test(document.body.innerText)`) {
				t.Error("the page says nothing about the choice")
			}
		})
	}
}
