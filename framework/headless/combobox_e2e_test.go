package headless

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/cdproto/target"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

const comboboxLoaded = `!!(window.__gofastr && window.__gofastr.loadedModules && window.__gofastr.loadedModules['headless-combobox'])`

// --- Combobox Keyboard, Filter, Shortcuts, IME, Empty, Island, Pick ---

func TestE2E_ComboboxKeyboardContract(t *testing.T) {
	box := Combobox(ComboboxProps{ID: "kb", Name: "q", Label: "Search", Options: []ComboboxOption{{Label: "Alpha"}, {Label: "Beta"}, {Label: "Gamma"}}}, nil)
	ctx := openBehavior(t, string(box), ComboboxBehaviorName)
	active := func() string {
		return evalString(t, ctx, `document.getElementById('kb').getAttribute('aria-activedescendant') || ''`)
	}
	mustClick(t, ctx, `#kb`)
	mustPoll(t, ctx, `document.getElementById('kb').getAttribute('aria-expanded') === 'true'`, "focus did not open listbox")
	if got := active(); got != "" {
		t.Fatalf("auto-open pre-highlighted %q", got)
	}
	for _, step := range []struct{ key, want string }{
		{"ArrowDown", "kb-listbox-opt-0"}, {"ArrowDown", "kb-listbox-opt-1"},
		{"ArrowUp", "kb-listbox-opt-0"}, {"ArrowUp", "kb-listbox-opt-2"},
		{"Home", "kb-listbox-opt-0"}, {"End", "kb-listbox-opt-2"},
	} {
		dispatchKey(t, ctx, `#kb`, step.key)
		if got := active(); got != step.want {
			t.Fatalf("%s highlighted %q, want %q", step.key, got, step.want)
		}
	}
	dispatchKey(t, ctx, `#kb`, "Enter")
	st := evalInto[[]string](t, ctx, `[document.getElementById('kb').value, document.getElementById('kb').getAttribute('aria-expanded'), document.activeElement.id]`)
	if st[0] != "Gamma" || st[1] != "false" || st[2] != "kb" {
		t.Fatalf("Enter state = %v, want [Gamma false kb]", st)
	}
	dispatchKey(t, ctx, `#kb`, "ArrowDown")
	mustPoll(t, ctx, `document.getElementById('kb').getAttribute('aria-expanded') === 'true'`, "ArrowDown did not reopen")
	dispatchKey(t, ctx, `#kb`, "Escape")
	mustPoll(t, ctx, `document.getElementById('kb').getAttribute('aria-expanded') === 'false' && document.getElementById('kb').value === 'Gamma'`, "first Escape failed")
	dispatchKey(t, ctx, `#kb`, "Escape")
	mustPoll(t, ctx, `document.getElementById('kb').value === ''`, "second Escape did not clear")
}

func TestE2E_ComboboxStaticFilterAndAnnouncement(t *testing.T) {
	box := Combobox(ComboboxProps{ID: "st", Name: "q", Label: "Search", Options: []ComboboxOption{{Label: "Deployment"}, {Label: "Docs"}, {Label: "Domain"}}}, nil)
	ctx := openBehavior(t, string(box), ComboboxBehaviorName)
	mustClick(t, ctx, `#st`)
	mustPoll(t, ctx, `document.getElementById('st').getAttribute('aria-expanded') === 'true'`, "focus did not open listbox")
	mustEval(t, ctx, `(() => { const i = document.getElementById('st'); i.value = 'do'; i.dispatchEvent(new Event('input', {bubbles: true})); })()`)
	mustPoll(t, ctx, `document.getElementById('st-listbox-opt-0').hidden && !document.getElementById('st-listbox-opt-1').hidden && !document.getElementById('st-listbox-opt-2').hidden`, "filter did not hide Deployment")
	dispatchKey(t, ctx, "", "End")
	mustPoll(t, ctx, `document.getElementById('st').getAttribute('aria-activedescendant') === 'st-listbox-opt-2'`, "End highlighted hidden row")
	mustEval(t, ctx, `(() => { const i = document.getElementById('st'); i.value = ''; i.dispatchEvent(new Event('input', {bubbles: true})); })()`)
	mustPoll(t, ctx, `document.querySelector('[data-hui-combobox-status]').textContent === '3 results'`, "count sentence missing")
}

func TestE2E_ShortcutChordFocusesTarget(t *testing.T) {
	box := Combobox(ComboboxProps{ID: "sc", Name: "q", Label: "Search", Options: []ComboboxOption{{Label: "Docs"}}}, nil)
	ctx := openBehavior(t, `<div data-hui-shortcut-focus="/" data-hui-shortcut-target="#sc">`+string(box)+`</div>`, NavigationBehaviorName)
	mustEval(t, ctx, `document.body.focus && document.body.focus(); document.dispatchEvent(new KeyboardEvent('keydown', {key:'/', bubbles:true, cancelable:true}))`)
	mustPoll(t, ctx, `document.activeElement === document.getElementById('sc')`, "chord did not focus target")
}

func TestE2E_ShortcutChordClicksTargetAndSkipsComposing(t *testing.T) {
	page := `<span data-hui-shortcut-hint="#go" data-hui-shortcut-click="?" data-hui-shortcut-target="#go">?</span><button type="button" id="go" onclick="window.__went=true">Go</button>`
	ctx := openBehavior(t, page, NavigationBehaviorName)
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`document.dispatchEvent(new KeyboardEvent('keydown', {key:'?', bubbles:true, cancelable:true, isComposing:true}))`), chromedp.Sleep(100*time.Millisecond))
	if evalBool(t, ctx, `window.__went === true`) {
		t.Fatal("composing keydown fired chord")
	}
	mustEval(t, ctx, `document.dispatchEvent(new KeyboardEvent('keydown', {key:'?', bubbles:true, cancelable:true}))`)
	mustPoll(t, ctx, `window.__went === true`, "chord did not click target")
}

func TestE2E_ComboboxKeyboardSkipsFilteredOutRows(t *testing.T) {
	box := Combobox(ComboboxProps{ID: "pick", Name: "pick", Label: "Pick a word", Options: []ComboboxOption{
		{Label: "Alpha", Value: "alpha"}, {Label: "Bravo", Value: "bravo"}, {Label: "Charlie", Value: "charlie"}, {Label: "Delta", Value: "delta"},
	}}, nil)
	ctx := openBehavior(t, string(box), ComboboxBehaviorName)
	mustEval(t, ctx, `const el = document.getElementById('pick'); el.focus(); el.value = 'cha'; el.dispatchEvent(new Event('input', {bubbles: true}));`)
	mustPoll(t, ctx, `!document.getElementById('pick-listbox-opt-2').hidden && document.getElementById('pick-listbox-opt-0').hidden`, "filter did not reduce to Charlie")
	if got := evalString(t, ctx, `document.getElementById('pick').getAttribute('aria-activedescendant')`); got != "pick-listbox-opt-2" {
		t.Fatalf("after filter active = %q", got)
	}
	dispatchKey(t, ctx, "", "ArrowDown")
	dispatchKey(t, ctx, "", "ArrowDown")
	if evalString(t, ctx, `document.getElementById('pick').getAttribute('aria-activedescendant')`) != "pick-listbox-opt-2" || evalBool(t, ctx, `document.getElementById('pick-listbox-opt-2').hidden`) {
		t.Fatal("ArrowDown x2 walked onto hidden row")
	}
	dispatchKey(t, ctx, "", "Enter")
	if evalString(t, ctx, `document.getElementById('pick').value`) != "charlie" || evalString(t, ctx, `document.getElementById('pick').getAttribute('aria-expanded')`) != "false" {
		t.Fatal("Enter did not pick Charlie and collapse")
	}
}

func TestE2E_ComboboxSkipsComposingKeys(t *testing.T) {
	box := Combobox(ComboboxProps{ID: "ime", Name: "city", Label: "City", Options: []ComboboxOption{{Label: "Tokyo"}, {Label: "Kyoto"}}}, nil)
	ctx := openBehavior(t, string(box), ComboboxBehaviorName)
	mustClick(t, ctx, `#ime`)
	mustPoll(t, ctx, `document.getElementById('ime').getAttribute('aria-expanded') === 'true'`, "focus did not open listbox")
	dispatchKey(t, ctx, `#ime`, "ArrowDown")
	mustPoll(t, ctx, `document.getElementById('ime').getAttribute('aria-activedescendant') === 'ime-listbox-opt-0'`, "ArrowDown did not highlight opt-0")
	if echo := evalString(t, ctx, `(() => { var seen = null, i = document.getElementById('ime'), f = e => { seen = e.isComposing; }; i.addEventListener('keydown', f); i.dispatchEvent(new KeyboardEvent('keydown', {key:'Shift', bubbles:true, isComposing:true})); i.removeEventListener('keydown', f); return String(seen); })()`); echo != "true" {
		t.Skipf("browser drops isComposing (%q)", echo)
	}
	got := evalInto[struct {
		Value, Active string
		Prevented     bool
	}](t, ctx, `(() => { var i = document.getElementById('ime'); i.dispatchEvent(new CompositionEvent('compositionstart', {bubbles:true})); i.value = 'きょうと'; var down = new KeyboardEvent('keydown', {key:'ArrowDown', bubbles:true, cancelable:true, isComposing:true}); i.dispatchEvent(down); var enter = new KeyboardEvent('keydown', {key:'Enter', bubbles:true, cancelable:true, isComposing:true}); i.dispatchEvent(enter); return {Value: i.value, Active: i.getAttribute('aria-activedescendant'), Prevented: down.defaultPrevented || enter.defaultPrevented}; })()`)
	if got.Value != "きょうと" || got.Active != "ime-listbox-opt-0" || got.Prevented {
		t.Fatalf("composing keys drove combobox: %+v", got)
	}
	dispatchKey(t, ctx, `#ime`, "Enter")
	mustPoll(t, ctx, `document.getElementById('ime').value === 'Tokyo'`, "plain Enter did not pick active option")
}

func TestE2E_ComboboxEscapeStaysInListbox(t *testing.T) {
	box := Combobox(ComboboxProps{ID: "esc", Name: "q", Label: "Search", Options: []ComboboxOption{{Label: "Alpha"}, {Label: "Beta"}}}, nil)
	ctx := openBehavior(t, string(Disclosure(DisclosureProps{ID: "wrap", Summary: "Filters", Content: box, Open: true}, nil)), ComboboxBehaviorName, DisclosureBehaviorName)
	mustClick(t, ctx, `#esc`)
	mustPoll(t, ctx, `document.getElementById('esc').getAttribute('aria-expanded') === 'true'`, "focus did not open listbox")
	dispatchKey(t, ctx, `#esc`, "Escape")
	if st := evalInto[struct {
		Expanded string
		Open     bool
	}](t, ctx, `({expanded: document.getElementById('esc').getAttribute('aria-expanded'), open: document.getElementById('wrap').open})`); st.Expanded != "false" || !st.Open {
		t.Fatalf("first Escape state = %+v, want false/true", st)
	}
	dispatchKey(t, ctx, `#esc`, "Escape")
	if evalBool(t, ctx, `document.getElementById('wrap').open`) {
		t.Fatal("second Escape did not reach disclosure")
	}
}

func TestE2E_ComboboxEmptyMessageOnNoMatches(t *testing.T) {
	box := Combobox(ComboboxProps{ID: "emp", Name: "q", Label: "Search", EmptyText: "No matching items", Options: []ComboboxOption{{Label: "Select"}, {Label: "Switch"}}}, nil)
	ctx := openBehavior(t, string(box), ComboboxBehaviorName)
	mustClick(t, ctx, `#emp`)
	mustEval(t, ctx, `(() => { const i = document.getElementById('emp'); i.value = 'zzz'; i.dispatchEvent(new Event('input', {bubbles: true})); })()`)
	mustPoll(t, ctx, `(() => { const i = document.getElementById('emp'), lb = document.getElementById('emp-listbox'), empty = document.querySelector('[data-hui-combobox-empty]'), st = document.querySelector('[data-hui-combobox-status]'); return lb.hidden && empty && !empty.hidden && empty.textContent === 'No matching items' && i.getAttribute('aria-expanded') === 'false' && st && st.textContent === 'No matching items'; })()`, "zero-match empty message wrong")
	mustClick(t, ctx, `[data-hui-combobox-empty]`)
	mustPoll(t, ctx, `document.getElementById('emp').value === 'zzz' && !document.querySelector('[data-hui-combobox-empty]').hidden && document.activeElement === document.getElementById('emp')`, "clicking empty message broke state")
	dispatchKey(t, ctx, `#emp`, "Escape")
	mustPoll(t, ctx, `document.querySelector('[data-hui-combobox-empty]').hidden && document.getElementById('emp').getAttribute('aria-expanded') === 'false' && document.getElementById('emp').value === 'zzz'`, "Escape did not hide empty panel")
	mustEval(t, ctx, `(() => { const i = document.getElementById('emp'); i.value = ''; i.dispatchEvent(new Event('input', {bubbles: true})); })()`)
	mustPoll(t, ctx, `document.querySelector('[data-hui-combobox-empty]').hidden && !document.getElementById('emp-listbox').hidden`, "clearing query did not reopen listbox")
}

func TestE2E_ComboboxIslandInitialOptionsThenRPC(t *testing.T) {
	box := Combobox(ComboboxProps{ID: "hub", Name: "q", Label: "Jump", Island: &Island{Endpoint: "/hub/search", Signal: "hub-res"},
		NoScriptAction: "/search", DebounceMS: 10, Inline: true, Options: []ComboboxOption{{Label: "Recent invoice"}, {Label: "Settings"}}}, nil)
	var hits atomic.Int32
	_, ctx := openBehaviorMux(t, string(box), func(mux *http.ServeMux) {
		mux.HandleFunc("/hub/search", func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(ComboboxRows("hub-listbox", []ComboboxOption{{Label: "Invoice #42"}}, nil)))
		})
	}, ComboboxBehaviorName)
	mustClick(t, ctx, `#hub`)
	mustPoll(t, ctx, `document.getElementById('hub').getAttribute('aria-expanded') === 'true' && !document.getElementById('hub-listbox').hidden`, "focus did not reveal SSR options")
	if hits.Load() != 0 {
		t.Fatalf("hits before typing = %d", hits.Load())
	}
	dispatchKey(t, ctx, `#hub`, "ArrowDown")
	mustPoll(t, ctx, `document.getElementById('hub').getAttribute('aria-activedescendant') === 'hub-listbox-opt-0'`, "ArrowDown failed")
	mustSendKeys(t, ctx, `#hub`, "42")
	mustPoll(t, ctx, `document.querySelector('#hub-listbox [data-value="Invoice #42"]') !== null && document.querySelector('#hub-listbox [data-value="Settings"]') === null`, "RPC results did not swap in")
	mustPoll(t, ctx, `document.getElementById('hub').getAttribute('aria-activedescendant') === ''`, "stale active descendant remained")
	dispatchKey(t, ctx, `#hub`, "Enter")
	if got := evalString(t, ctx, `document.getElementById('hub').value`); got != "42" || hits.Load() == 0 {
		t.Fatalf("after Enter value=%q hits=%d", got, hits.Load())
	}
}

func TestE2E_ComboboxIslandEmptyHTMLThenRPC(t *testing.T) {
	box := Combobox(ComboboxProps{ID: "emp", Name: "q", Label: "Search", Island: &Island{Endpoint: "/emp/search", Signal: "emp-res"},
		NoScriptAction: "/search", DebounceMS: 10, Inline: true, EmptyHTML: render.HTML(`<li role="option" aria-disabled="true" id="emp-empty">Type to search…</li>`)}, nil)
	var hits atomic.Int32
	_, ctx := openBehaviorMux(t, string(box), func(mux *http.ServeMux) {
		mux.HandleFunc("/emp/search", func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(ComboboxRows("emp-listbox", []ComboboxOption{{Label: "Billing"}}, nil)))
		})
	}, ComboboxBehaviorName)
	mustClick(t, ctx, `#emp`)
	mustPoll(t, ctx, `!document.getElementById('emp-listbox').hidden && document.getElementById('emp-empty') !== null`, "EmptyHTML not shown")
	if evalString(t, ctx, `document.querySelector('[data-hui-combobox-status]').textContent`) != "" || hits.Load() != 0 {
		t.Fatal("EmptyHTML announced or fetched prematurely")
	}
	mustSendKeys(t, ctx, `#emp`, "bi")
	mustPoll(t, ctx, `document.querySelector('#emp-listbox [data-value="Billing"]') !== null && document.getElementById('emp-empty') === null`, "RPC did not replace EmptyHTML")
}

func TestE2E_ComboboxRepeatedEmptyIslandResults(t *testing.T) {
	box := Combobox(ComboboxProps{ID: "lookup", Name: "q", Label: "Search", EmptyText: "Nothing here",
		Island: &Island{Endpoint: "/lookup", Signal: "lookup-result"}, NoScriptAction: "/search", DebounceMS: 10}, nil)
	var hits atomic.Int32
	_, ctx := openBehaviorMux(t, string(box), func(mux *http.ServeMux) {
		mux.HandleFunc("/lookup", func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(ComboboxRows("lookup-listbox", nil, nil)))
		})
	}, ComboboxBehaviorName)
	for n, key := range []string{"x", "y"} {
		mustSendKeys(t, ctx, `#lookup`, key)
		mustPollf(t, ctx, `document.querySelector('[data-hui-combobox-status]').textContent==='Nothing here' && !document.querySelector('[data-hui-combobox-empty]').hidden && document.getElementById('lookup-listbox').hidden && document.getElementById('lookup').getAttribute('aria-expanded')==='false'`, "empty response %d failed", n+1)
		if hits.Load() != int32(n+1) {
			t.Fatalf("hits = %d, want %d", hits.Load(), n+1)
		}
	}
}

func TestE2E_ComboboxDismissedIslandResults(t *testing.T) {
	box := Combobox(ComboboxProps{ID: "lookup", Name: "q", Label: "Search", Options: []ComboboxOption{{Label: "Recent"}},
		Island: &Island{Endpoint: "/lookup", Signal: "lookup-result"}, NoScriptAction: "/search", DebounceMS: 10}, nil)
	release := make(chan struct{})
	_, ctx := openBehaviorMux(t, string(box), func(mux *http.ServeMux) {
		mux.HandleFunc("/lookup", func(w http.ResponseWriter, r *http.Request) {
			if !awaitRelease(r, release) {
				return
			}
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(ComboboxRows("lookup-listbox", []ComboboxOption{{Label: "Late"}}, nil)))
		})
	}, ComboboxBehaviorName)
	chromedptest.MustDo(t, ctx, chromedp.SendKeys(chromedp.ID("lookup"), "a"), chromedp.KeyEvent(kb.Escape))
	close(release)
	mustPoll(t, ctx, `document.querySelector('#lookup-listbox [data-value="Late"]') !== null`, "late rows never arrived")
	if got := evalString(t, ctx, `[document.activeElement.value,document.activeElement.getAttribute('aria-expanded'),document.getElementById('lookup-listbox').hidden].join(',')`); got != "a,false,true" {
		t.Errorf("late response after Escape: %q", got)
	}
	mustSendKeys(t, ctx, `#lookup`, "b")
	mustPoll(t, ctx, `document.activeElement.getAttribute('aria-expanded') === 'true'`, "new query did not reopen")
}

func TestComboboxUpStartsAtLast(t *testing.T) {
	for _, n := range []int{1, 2, 4} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			opts := make([]ComboboxOption, n)
			for i := range opts {
				opts[i].Label = fmt.Sprintf("Choice %d", i)
			}
			ctx := openBehavior(t, string(Combobox(ComboboxProps{ID: "up", Name: "q", Label: "Search", Options: opts}, nil)), ComboboxBehaviorName)
			mustClick(t, ctx, `#up`)
			dispatchKey(t, ctx, `#up`, "ArrowUp")
			if got, want := evalString(t, ctx, `document.getElementById('up').getAttribute('aria-activedescendant')`), fmt.Sprintf("up-listbox-opt-%d", n-1); got != want {
				t.Fatalf("ArrowUp selected %q, want %q", got, want)
			}
		})
	}
}

func TestComboboxEnterNeverSubmits(t *testing.T) {
	box := Combobox(ComboboxProps{ID: "search", Name: "q", Label: "Search", Island: &Island{Endpoint: "/results", Signal: "results"}, NoScriptAction: "/search"}, nil)
	_, ctx := openBehaviorMux(t, string(box), func(mux *http.ServeMux) {
		mux.HandleFunc("/results", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(ComboboxRows("search-listbox", []ComboboxOption{{Label: "Docs", Href: "/docs"}}, nil)))
		})
	}, ComboboxBehaviorName)
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`window.__submits = 0; document.querySelector('form').addEventListener('submit', e => { e.preventDefault(); window.__submits++; });`),
		chromedp.Click(chromedp.ID(`search`)), chromedp.SendKeys(chromedp.ID(`search`), "docs"),
	)
	mustPoll(t, ctx, `!!document.querySelector('#search-listbox [role="option"]')`, "island results never arrived")
	for _, state := range []string{"open", "closed", "empty"} {
		t.Run(state, func(t *testing.T) {
			chromedptest.MustDo(t, ctx,
				chromedp.Evaluate[chromedp.Void](`(() => { const input = document.getElementById('search'); input.removeAttribute('aria-activedescendant'); input.setAttribute('aria-expanded', '`+state+`' === 'closed' ? 'false' : 'true'); if ('`+state+`' === 'empty') document.getElementById('search-listbox').replaceChildren(); })()`),
				chromedptest.PressEnter(),
			)
			if n := evalInt(t, ctx, `window.__submits`); n != 0 {
				t.Fatalf("Enter submitted no-script form %d times", n)
			}
		})
	}
}

func TestComboboxClearStaysClosed(t *testing.T) {
	ctx := openBehavior(t, string(Combobox(ComboboxProps{ID: "clear", Name: "q", Label: "Search", Options: []ComboboxOption{{Label: "Juniper"}, {Label: "Maple"}}}, nil)), ComboboxBehaviorName)
	for _, q := range []string{"jun", "map"} {
		chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.ID(`clear`)), chromedp.SendKeys(chromedp.ID(`clear`), q),
			chromedp.Evaluate[chromedp.Void](`(() => { const i = document.getElementById('clear'); window.clears = 0; i.addEventListener('input', () => window.clears++, {once: true}); for (const _ of [1, 2]) i.dispatchEvent(new KeyboardEvent('keydown', {key: 'Escape', bubbles: true, cancelable: true})); })()`))
		if !evalBool(t, ctx, `document.getElementById('clear').value === '' && document.getElementById('clear').getAttribute('aria-expanded') === 'false' && !document.getElementById('clear').getAttribute('aria-activedescendant') && document.getElementById('clear-listbox').hidden && window.clears === 1`) {
			t.Fatalf("second Escape for %q reopened list", q)
		}
	}
}

func TestComboboxRetainedDismissedStaysClosedOnRescan(t *testing.T) {
	ctx := openBehavior(t, string(Combobox(ComboboxProps{ID: "retained", Name: "q", Label: "Search", Options: []ComboboxOption{{Label: "Juniper"}, {Label: "Maple"}}}, nil)), ComboboxBehaviorName)
	chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.ID(`retained`)), chromedp.SendKeys(chromedp.ID(`retained`), "jun"),
		chromedp.Evaluate[chromedp.Void](`(() => { const i = document.getElementById('retained'); i.dispatchEvent(new KeyboardEvent('keydown', {key: 'Escape', bubbles: true, cancelable: true})); window.replayed = 0; i.addEventListener('input', () => window.replayed++); window.__gofastr._moduleScanners['headless-combobox'](document); })()`))
	if !evalBool(t, ctx, `document.getElementById('retained').value === 'jun' && document.getElementById('retained').getAttribute('aria-expanded') === 'false' && document.getElementById('retained-listbox').hidden && window.replayed === 0`) {
		t.Fatal("rescan reopened dismissed combobox")
	}
	chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.ID(`retained`)), chromedp.SendKeys(chromedp.ID(`retained`), "zzz"),
		chromedp.Evaluate[chromedp.Void](`window.__gofastr._moduleScanners['headless-combobox'](document)`))
	if !evalBool(t, ctx, `document.getElementById('retained').getAttribute('aria-expanded') === 'false' && document.getElementById('retained-listbox').hidden && document.querySelector('[data-hui-combobox-empty]')?.hidden === false`) {
		t.Fatal("rescan broke zero-match empty state")
	}
}

func TestE2E_ComboboxEnterDuringCompositionDoesNotPick(t *testing.T) {
	for _, c := range []struct{ name, init string }{
		{"isComposing", `{key: 'Enter', isComposing: true, bubbles: true, cancelable: true}`},
		{"keyCode 229", `{key: 'Enter', keyCode: 229, bubbles: true, cancelable: true}`},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx := openBehavior(t, string(Combobox(ComboboxProps{ID: "ime", Name: "q", Label: "Search", Options: []ComboboxOption{{Label: "Tokyo"}, {Label: "Kyoto"}}}, nil)), ComboboxBehaviorName)
			mustClick(t, ctx, `#ime`)
			if got := evalString(t, ctx, `(() => { const i = document.getElementById('ime'); i.value = 'to'; i.dispatchEvent(new Event('input', {bubbles: true})); i.dispatchEvent(new KeyboardEvent('keydown', {key: 'ArrowDown', bubbles: true, cancelable: true})); const picked = !!i.getAttribute('aria-activedescendant'); i.dispatchEvent(new KeyboardEvent('keydown', `+c.init+`)); return picked + '|' + i.value; })()`); got != "true|to" {
				t.Fatalf("got %q, want true|to", got)
			}
		})
	}
}

func TestComboboxIMEKeepsEscape(t *testing.T) {
	ctx := openBehavior(t, string(Combobox(ComboboxProps{ID: "ime", Name: "q", Label: "Search", Options: []ComboboxOption{{Label: "Cedar"}}}, nil)), ComboboxBehaviorName)
	for _, comp := range []string{`isComposing: true`, `isComposing: false, keyCode: 229`} {
		mustClick(t, ctx, `#ime`)
		if !evalBool(t, ctx, `(() => { const i = document.getElementById('ime'), e = new KeyboardEvent('keydown', {key: 'Escape', bubbles: true, cancelable: true, `+comp+`}); i.dispatchEvent(e); return !e.defaultPrevented && i.getAttribute('aria-expanded') === 'true' && !document.getElementById('ime-listbox').hidden; })()`) {
			t.Errorf("Escape consumed IME key (%s)", comp)
		}
	}
}

func TestComboboxIMEKeepsSurfaces(t *testing.T) {
	for _, surface := range []string{"disclosure", "drawer"} {
		for _, comp := range []string{`isComposing: true`, `isComposing: false, keyCode: 229`} {
			for _, expanded := range []bool{true, false} {
				t.Run(fmt.Sprintf("%s/%s/open=%t", surface, comp, expanded), func(t *testing.T) {
					comboboxIMEKeepsSurface(t, surface, comp, expanded)
				})
			}
		}
	}
}

func comboboxIMEKeepsSurface(t *testing.T, surface, comp string, expanded bool) {
	combo := Combobox(ComboboxProps{ID: "ime", Name: "q", Label: "Search", Options: []ComboboxOption{{Label: "Birch"}}}, nil)
	body := string(Disclosure(DisclosureProps{ID: "surface", Open: true, Summary: render.Text("Options"), Content: combo}, nil))
	if surface == "drawer" {
		body = `<script type="application/json" id="gofastr-routes">[{"path":"/"},{"path":"/editor","intercept":{"from":"/","as":"drawer"}}]</script><a id="open-drawer" href="/editor">Edit</a>`
	}
	b := startBehaviorServer(t, body, func(mux *http.ServeMux) {
		mux.HandleFunc("/editor", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("X-Gofastr-Overlay", "drawer")
			fmt.Fprint(w, render.Tag("section", map[string]string{"id": "surface"}, combo))
		})
	})
	ctx := behaviorPage(t, b)
	if surface == "drawer" {
		chromedptest.MustDo(t, ctx, chromedp.Click(`#open-drawer`), chromedp.WaitVisible(`#surface`))
	}
	mustPoll(t, ctx, modLoadedExpr(ComboboxBehaviorName), "combobox did not load")
	if surface == "disclosure" {
		mustPoll(t, ctx, modLoadedExpr(DisclosureBehaviorName), "disclosure did not load")
	}
	mustFocus(t, ctx, `#ime`)
	if !evalBool(t, ctx, fmt.Sprintf(`(() => { const i = document.getElementById('ime'), l = document.getElementById('ime-listbox'); i.value = 'しらかば'; i.setAttribute('aria-expanded', '%t'); l.hidden = !%t; const e = new KeyboardEvent('keydown', {key: 'Escape', bubbles: true, cancelable: true, %s}); i.dispatchEvent(e); const s = document.getElementById('surface'); return !e.defaultPrevented && i.isConnected && document.activeElement === i && i.value === 'しらかば' && i.getAttribute('aria-expanded') === '%t' && l.hidden === !%t && !!s && (s.tagName !== 'DETAILS' || s.open); })()`, expanded, expanded, comp, expanded, expanded)) {
		t.Fatal("IME Escape disturbed surface or combobox")
	}
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`document.getElementById('ime').value = ''; document.getElementById('ime').focus();`),
		chromedp.KeyEvent(kb.ArrowDown), chromedp.KeyEvent(kb.Escape),
		chromedp.Poll[chromedp.Void](`document.getElementById('ime').getAttribute('aria-expanded') === 'false' && !!document.getElementById('surface')`),
		chromedp.KeyEvent(kb.Escape),
		chromedp.Poll[chromedp.Void](`!document.getElementById('surface') || document.getElementById('surface').open === false`),
	)
}

func TestComboboxMiddleClickOpensTab(t *testing.T) {
	b, ctx := openBehaviorMux(t, string(Combobox(ComboboxProps{ID: "links", Name: "q", Label: "Search",
		Options: []ComboboxOption{{Label: "Birch", Href: "/birch?view=tree#leaves", Meta: "Tree"}}}, nil)), nil, ComboboxBehaviorName)
	mustClick(t, ctx, `#links`)
	mustEval(t, ctx, `window.picks = 0; window.__gofastr.navigate = () => window.picks++;`)
	pt := evalInto[struct{ X, Y float64 }](t, ctx, `(() => { const box = document.querySelector('#links-listbox [role="option"] span').getBoundingClientRect(); return {X: box.x + box.width / 2, Y: box.y + box.height / 2}; })()`)
	if dir := os.Getenv("GOFASTR_SCREENSHOT_DIR"); dir != "" {
		var img []byte
		chromedptest.MustDo(t, ctx, chromedptest.Into(&img, chromedp.FullScreenshot(90)))
		if err := os.WriteFile(filepath.Join(dir, "combobox-links.png"), img, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	waitCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	opened := watchOpenedTarget(waitCtx, b.srv.URL+"/birch?view=tree#leaves")
	chromedptest.MustDo(t, ctx,
		chromedptest.Send(input.DispatchMouseEvent, input.DispatchMouseEventParams{Type: input.DispatchMouseEventTypeMousePressed, X: pt.X, Y: pt.Y, Button: input.MouseButtonMiddle, ClickCount: 1}),
		chromedptest.Send(input.DispatchMouseEvent, input.DispatchMouseEventParams{Type: input.DispatchMouseEventTypeMouseReleased, X: pt.X, Y: pt.Y, Button: input.MouseButtonMiddle, ClickCount: 1}),
	)
	select {
	case tid := <-opened:
		if tid == "" {
			t.Fatal("middle-click did not open destination")
		}
		defer chromedp.Do(ctx, chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
			_, err := chromedp.CallBrowser(ctx, target.CloseTarget, target.CloseTargetParams{TargetID: tid})
			return err
		}))
	case <-waitCtx.Done():
		t.Fatal("middle-click did not open destination")
	}
	if !evalBool(t, ctx, `window.picks === 0 && document.getElementById('links').value === '' && document.activeElement.id === 'links' && document.querySelector('#links-listbox a[role="option"]').tabIndex === -1`) {
		t.Fatal("native navigation changed combobox state")
	}
	chromedptest.MustDo(t, ctx, chromedp.KeyEvent(kb.ArrowDown), chromedptest.PressEnter(), chromedp.Poll[chromedp.Void](`window.picks === 1 && document.getElementById('links').value === 'Birch'`))
}

func watchOpenedTarget(ctx context.Context, u string) <-chan target.ID {
	opened := make(chan target.ID, 1)
	chromedp.ListenBrowser(ctx, func(ev any) {
		var info *target.Info
		switch e := ev.(type) {
		case *target.EventTargetCreated:
			info = e.TargetInfo
		case *target.EventTargetInfoChanged:
			info = e.TargetInfo
		}
		if info != nil && info.URL == u {
			select {
			case opened <- info.TargetID:
			default:
			}
		}
	})
	return opened
}

func TestComboboxKeepsModifiedLinks(t *testing.T) {
	ctx := openBehavior(t, string(Combobox(ComboboxProps{ID: "links", Name: "q", Label: "Search", Options: []ComboboxOption{{Label: "Cedar", Href: "/cedar"}}}, nil)), ComboboxBehaviorName)
	mustEval(t, ctx, `window.picks = 0; window.__gofastr.navigate = () => window.picks++;`)
	for _, mods := range []string{`metaKey: true`, `ctrlKey: true`, `shiftKey: true`, `altKey: true`, `button: 1`, `button: 2`} {
		if !evalBool(t, ctx, `(() => { const e = new MouseEvent('click', {bubbles: true, cancelable: true, `+mods+`}); let p; window.addEventListener('click', ev => { p = ev.defaultPrevented; ev.preventDefault(); }, {once: true}); document.querySelector('#links-listbox [role="option"] span').dispatchEvent(e); return !p && window.picks === 0 && document.getElementById('links').value === ''; })()`) {
			t.Errorf("combobox consumed modified link (%s)", mods)
		}
	}
	if !evalBool(t, ctx, `(() => { const e = new MouseEvent('click', {bubbles: true, cancelable: true}); document.querySelector('#links-listbox [role="option"]').dispatchEvent(e); return e.defaultPrevented && window.picks === 1 && document.getElementById('links').value === 'Cedar'; })()`) {
		t.Error("primary click did not pick option")
	}
}

func TestE2E_ComboboxPickInsideAForm(t *testing.T) {
	box := Combobox(ComboboxProps{ID: "pc", Name: "q", Label: "Customer", Island: &Island{Endpoint: "/opts", Signal: "pick-pc"},
		Pick: &ComboboxPick{Name: "customer_id", Value: "c1", Label: "Ada"}, Options: []ComboboxOption{{Value: "c1", Label: "Ada"}}}, nil)
	_, ctx := openBehaviorMux(t, `<form id="host">`+string(box)+`</form>`, func(mux *http.ServeMux) {
		mux.HandleFunc("/opts", func(w http.ResponseWriter, r *http.Request) {
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			opts := []ComboboxOption{{Value: "c1", Label: "Ada"}, {Value: "c2", Label: "Grace"}}
			if q := strings.ToLower(body["q"]); q != "" {
				var keep []ComboboxOption
				for _, o := range opts {
					if strings.Contains(strings.ToLower(o.Label), q) {
						keep = append(keep, o)
					}
				}
				opts = keep
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Write([]byte(ComboboxRows("pc-listbox", opts, nil)))
		})
	}, ComboboxBehaviorName)
	if got := evalString(t, ctx, `JSON.stringify(Object.fromEntries(new FormData(document.getElementById('host'))))`); got != `{"customer_id":"c1"}` {
		t.Fatalf("host form submits %s", got)
	}
	chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.CSS(`#pc`)), chromedp.SendKeys(chromedp.CSS(`#pc`), "gr"))
	mustPoll(t, ctx, `document.querySelector('#pc-listbox [data-value="c2"]') !== null && document.querySelector('#pc-listbox [data-value="c1"]') === null`, "search rows never swapped in")
	mustClick(t, ctx, `#pc-listbox [data-value="c2"]`)
	mustPoll(t, ctx, `document.querySelector('[data-hui-combobox-value]').value === 'c2' && document.getElementById('pc').value === 'Grace'`, "click did not pick Grace")
	chromedptest.MustDo(t, ctx, chromedp.SendKeys(chromedp.CSS(`#pc`), "zz"), chromedp.Evaluate[chromedp.Void](`document.getElementById('pc').blur()`))
	mustPoll(t, ctx, `document.getElementById('pc').value === 'Grace' && document.querySelector('[data-hui-combobox-value]').value === 'c2'`, "unpicked typing did not revert")
	mustEval(t, ctx, `const i = document.getElementById('pc'); i.focus(); i.value = ''; i.blur();`)
	mustPoll(t, ctx, `document.querySelector('[data-hui-combobox-value]').value === ''`, "emptied picker kept value")
}

// --- MultiSelect ---

func multiSelectBody() string {
	return `<form id="f" method="post" action="/submit">` + string(MultiSelect(MultiSelectProps{
		ID: "ms", Name: "langs", Label: "Pick languages", Placeholder: "No languages selected",
		Options: []MultiSelectOption{{Value: "go", Label: "Go", Selected: true}, {Value: "cpp", Label: "C++"}, {Value: "csharp", Label: "C Sharp"}},
	}, nil)) + `</form>`
}

func TestE2E_MultiSelectChipsFollowCheckboxes(t *testing.T) {
	ctx := openBehavior(t, multiSelectBody(), MultiSelectBehaviorName, DisclosureBehaviorName)
	mustPoll(t, ctx, `document.querySelectorAll('#ms [data-hui-multiselect-chip]').length === 1`, "initial chip missing")
	readChips := `Array.from(document.querySelectorAll('#ms [data-hui-multiselect-chip-text]')).map(s => s.textContent)`
	if chips := evalInto[[]string](t, ctx, readChips); len(chips) != 1 || chips[0] != "Go" {
		t.Fatalf("initial chips = %v", chips)
	}
	mustEval(t, ctx, `document.getElementById('ms-opt-1').click()`)
	if chips := evalInto[[]string](t, ctx, readChips); len(chips) != 2 || chips[1] != "C++" {
		t.Fatalf("chips after C++ = %v", chips)
	}
	mustEval(t, ctx, `document.querySelector('#ms [data-hui-multiselect-remove]').click()`)
	mustPoll(t, ctx, `document.querySelectorAll('#ms [data-hui-multiselect-chip]').length === 1`, "chip remove failed")
	if evalBool(t, ctx, `document.getElementById('ms-opt-0').checked`) {
		t.Fatal("removed chip option still checked")
	}
}

func TestE2E_MultiSelectSubmitsAsAPlainForm(t *testing.T) {
	var mu sync.Mutex
	var forms []url.Values
	mux := http.NewServeMux()
	mux.HandleFunc("/submit", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, "bad", http.StatusBadRequest)
			return
		}
		mu.Lock()
		forms = append(forms, r.PostForm)
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `<!doctype html><html><body><main><span id="ready">ready</span>%s</main></body></html>`, multiSelectBody())
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	ctx := behaviorBrowserCtx(t)
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('ms-opt-1').checked = true; document.getElementById('f').submit()`))
	for range 20 {
		mu.Lock()
		n := len(forms)
		mu.Unlock()
		if n > 0 {
			break
		}
		mustEval(t, ctx, `1`)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(forms) != 1 || len(forms[0]["langs"]) != 2 || forms[0]["langs"][0] != "go" || forms[0]["langs"][1] != "cpp" {
		t.Fatalf("submitted forms = %v", forms)
	}
}

func TestE2E_MultiSelectChipRemovesItsOwnOption(t *testing.T) {
	field := func() string {
		return string(MultiSelect(MultiSelectProps{Name: "langs", Label: "Pick languages",
			Options: []MultiSelectOption{{Value: "go", Label: "Go", Selected: true}, {Value: "cpp", Label: "C++", Selected: true}}}, nil))
	}
	ctx := openBehavior(t, `<form id="f1">`+field()+`</form><form id="f2">`+field()+`</form>`, MultiSelectBehaviorName)
	mustPoll(t, ctx, `document.querySelectorAll('#f2 [data-hui-multiselect-remove]').length === 2`, "f2 chips missing")
	mustEval(t, ctx, `document.querySelectorAll('#f2 [data-hui-multiselect-remove]')[1].click()`)
	mustPoll(t, ctx, `[...document.querySelectorAll('input[type=checkbox]')].map(c => c.checked ? '1' : '0').join('') === '1110'`, "f2 chip unchecked wrong form")
}

func TestE2E_MultiSelectChipRemoveKeepsFocus(t *testing.T) {
	ctx := openBehavior(t, string(MultiSelect(MultiSelectProps{ID: "ms", Name: "langs", Label: "Pick languages",
		Options: []MultiSelectOption{{Value: "go", Label: "Go", Selected: true}, {Value: "rust", Label: "Rust", Selected: true}}}, nil)), MultiSelectBehaviorName)
	mustPoll(t, ctx, `document.querySelectorAll('#ms [data-hui-multiselect-remove]').length === 2`, "chips missing")
	press := `(() => { var b = document.querySelector('#ms [data-hui-multiselect-remove]'); b.focus(); b.click(); var a = document.activeElement; return a.getAttribute('data-hui-multiselect-remove') || a.tagName; })()`
	if first, second := evalString(t, ctx, press), evalString(t, ctx, press); first != "ms-opt-1" || second != "SUMMARY" {
		t.Errorf("chip remove focus = (%q, %q), want (ms-opt-1, SUMMARY)", first, second)
	}
}
