package headless

// Browser coverage for headless-combobox and the shortcut half of
// headless-navigation: the input owns focus through every interaction,
// ArrowDown/ArrowUp move aria-activedescendant with wrap, Home/End
// jump, Enter commits the active option, Escape closes and a second
// Escape clears, Tab closes and lets focus move; the static list
// filters client-side and announces through the count sentence; a
// chord focuses or clicks its target with the composing guard. Same
// harness as behavior_e2e_test.go.

import (
	"encoding/json"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

const comboboxLoaded = `!!(window.__gofastr && window.__gofastr.loadedModules && window.__gofastr.loadedModules['headless-combobox'])`

// The keyboard contract: active descendant movement, Enter commits,
// Escape twice.
func TestE2E_ComboboxKeyboardContract(t *testing.T) {
	t.Parallel()
	box := Combobox(ComboboxProps{ID: "kb", Name: "q", Label: "Search", Options: []ComboboxOption{
		{Label: "Alpha"},
		{Label: "Beta"},
		{Label: "Gamma"},
	}}, nil)
	b := startBehaviorServer(t, string(box))
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, comboboxLoaded) {
		t.Fatal("the input marker never loaded headless-combobox")
	}
	var active string
	readActive := func() {
		t.Helper()
		chromedptest.MustDo(t, ctx, chromedptest.EvalInto(
			`document.getElementById('kb').getAttribute('aria-activedescendant')`, &active))
	}
	key := func(k string) {
		t.Helper()
		chromedptest.MustDo(t, ctx,
			chromedp.Evaluate[chromedp.Void](`document.getElementById('kb').dispatchEvent(new KeyboardEvent('keydown',{key:'`+k+`',bubbles:true,cancelable:true}))`),
		)
	}
	// Focusing the input auto-opens the populated listbox and
	// highlights the first option; ArrowDown then moves to the second.
	chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.CSS(`#kb`)))
	if !pollTrue(ctx, `document.getElementById('kb').getAttribute('aria-expanded') === 'true'`) {
		t.Fatal("focus did not auto-open the populated listbox")
	}
	readActive()
	if active != "" {
		t.Fatalf("the auto-open pre-highlighted %q — the highlight is the reader's first move, not the focus", active)
	}
	key("ArrowDown")
	readActive()
	if active != "kb-listbox-opt-0" {
		t.Fatalf("ArrowDown highlighted %q, want the first option", active)
	}
	key("ArrowDown")
	readActive()
	if active != "kb-listbox-opt-1" {
		t.Fatalf("the second ArrowDown highlighted %q, want the second option", active)
	}
	// Wrap: ArrowUp from the second moves to the first; from the
	// first, to the last.
	key("ArrowUp")
	readActive()
	if active != "kb-listbox-opt-0" {
		t.Fatalf("ArrowUp moved to %q, want the first", active)
	}
	key("ArrowUp")
	readActive()
	if active != "kb-listbox-opt-2" {
		t.Fatalf("ArrowUp from the first highlighted %q, want the last (wrap)", active)
	}
	// Home jumps to the first, End to the last.
	key("Home")
	readActive()
	if active != "kb-listbox-opt-0" {
		t.Fatalf("Home highlighted %q, want the first", active)
	}
	key("End")
	readActive()
	if active != "kb-listbox-opt-2" {
		t.Fatalf("End highlighted %q, want the last", active)
	}
	// Enter commits: the input takes the option's value, the listbox
	// closes, and focus never left the input.
	key("Enter")
	var value, expanded, focused string
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`JSON.stringify([
		document.getElementById('kb').value,
		document.getElementById('kb').getAttribute('aria-expanded'),
		document.activeElement.id])`, &focused))
	if err := jsonUnmarshalStrings(focused, &value, &expanded, &active); err != nil {
		t.Fatal(err)
	}
	if value != "Gamma" || expanded != "false" || active != "kb" {
		t.Fatalf("Enter committed value=%q expanded=%q focus=%q, want Gamma/false/kb", value, expanded, active)
	}
	// Escape closes an open listbox; a second Escape clears the query.
	key("ArrowDown")
	if !pollTrue(ctx, `document.getElementById('kb').getAttribute('aria-expanded') === 'true'`) {
		t.Fatal("ArrowDown did not reopen the listbox")
	}
	key("Escape")
	if !pollTrue(ctx, `document.getElementById('kb').getAttribute('aria-expanded') === 'false' &&
		document.getElementById('kb').value === 'Gamma'`) {
		t.Fatal("the first Escape did not close the listbox and keep the query")
	}
	key("Escape")
	if !pollTrue(ctx, `document.getElementById('kb').value === ''`) {
		t.Fatal("the second Escape did not clear the query")
	}
}

// The static list filters client-side, skips hidden rows in the
// rotation, and announces through the count sentence.
func TestE2E_ComboboxStaticFilterAndAnnouncement(t *testing.T) {
	t.Parallel()
	box := Combobox(ComboboxProps{ID: "st", Name: "q", Label: "Search", Options: []ComboboxOption{
		{Label: "Deployment"},
		{Label: "Docs"},
		{Label: "Domain"},
	}}, nil)
	b := startBehaviorServer(t, string(box))
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, comboboxLoaded) {
		t.Fatal("the module never loaded")
	}
	chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.CSS(`#st`)))
	if !pollTrue(ctx, `document.getElementById('st').getAttribute('aria-expanded') === 'true'`) {
		t.Fatal("focus did not auto-open the populated listbox")
	}
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`(() => {
			const i = document.getElementById('st');
			i.value = 'do';
			i.dispatchEvent(new Event('input', {bubbles: true}));
		})()`),
		chromedp.Sleep(100*1e6),
	)
	if !pollTrue(ctx, `document.getElementById('st-listbox-opt-0').hidden === true &&
		document.getElementById('st-listbox-opt-1').hidden === false &&
		document.getElementById('st-listbox-opt-2').hidden === false`) {
		t.Fatal("the static filter did not hide the non-matching row (Deployment must hide; Docs and Domain stay)")
	}
	// The rotation skips the hidden row: End highlights the last
	// VISIBLE option (Domain), never the hidden Deployment.
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`document.activeElement.dispatchEvent(new KeyboardEvent('keydown',{key:'End',bubbles:true,cancelable:true}))`),
	)
	if !pollTrue(ctx, `document.getElementById('st').getAttribute('aria-activedescendant') === 'st-listbox-opt-2'`) {
		t.Fatal("End highlighted a filtered-out row")
	}
	// Clearing the query shows all and announces the count through the
	// server's sentence.
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`const i=document.getElementById('st'); i.value=''; i.dispatchEvent(new Event('input',{bubbles:true}))`),
	)
	if !pollTrue(ctx, `document.querySelector('[data-hui-combobox-status]').textContent === '3 results'`) {
		t.Fatal("the count sentence never arrived in the status region")
	}
}

// A shortcut chord focuses its target: the wrapper carries the chord
// and the selector, the module resolves the first connected match.
func TestE2E_ShortcutChordFocusesTarget(t *testing.T) {
	t.Parallel()
	box := Combobox(ComboboxProps{ID: "sc", Name: "q", Label: "Search", Options: []ComboboxOption{
		{Label: "Docs"},
	}}, nil)
	page := `<div data-hui-shortcut-focus="/" data-hui-shortcut-target="#sc">` + string(box) + `</div>`
	b := startBehaviorServer(t, page)
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, `!!(window.__gofastr && window.__gofastr.loadedModules && window.__gofastr.loadedModules['headless-navigation'])`) {
		t.Fatal("the chord marker never loaded headless-navigation")
	}
	// Focus something else, press the chord: the input receives focus.
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](`document.body.focus ? document.body.focus() : true`),
		chromedp.Evaluate[chromedp.Void](`document.dispatchEvent(new KeyboardEvent('keydown',{key:'/',bubbles:true,cancelable:true}))`),
	); err != nil {
		t.Fatal(err)
	}
	if !pollTrue(ctx, `document.activeElement === document.getElementById('sc')`) {
		t.Fatal("the chord did not focus its target")
	}
}

// A chord declared on a wrapper clicks the element its selector names
// (ShortcutHint's BindTarget contract), and a composing keydown is
// ignored — an IME confirmation is not a hotkey.
func TestE2E_ShortcutChordClicksTargetAndSkipsComposing(t *testing.T) {
	t.Parallel()
	page := `<span data-hui-shortcut-hint="#go" data-hui-shortcut-click="?" data-hui-shortcut-target="#go">?</span>` +
		`<button type="button" id="go" onclick="window.__went=true">Go</button>`
	b := startBehaviorServer(t, page)
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, `!!(window.__gofastr && window.__gofastr.loadedModules && window.__gofastr.loadedModules['headless-navigation'])`) {
		t.Fatal("the module never loaded")
	}
	// A composing keydown must not fire the chord.
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](`document.dispatchEvent(new KeyboardEvent('keydown',{key:'?',bubbles:true,cancelable:true,isComposing:true}))`),
		chromedp.Sleep(100*1e6),
	); err != nil {
		t.Fatal(err)
	}
	var went bool
	if err := chromedp.Do(ctx, chromedptest.EvalInto(`window.__went === true`, &went)); err != nil {
		t.Fatal(err)
	}
	if went {
		t.Fatal("a composing keydown fired the chord — an IME confirmation is not a hotkey")
	}
	// The real chord clicks the selector's match.
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](`document.dispatchEvent(new KeyboardEvent('keydown',{key:'?',bubbles:true,cancelable:true}))`),
	); err != nil {
		t.Fatal(err)
	}
	if !pollTrue(ctx, `window.__went === true`) {
		t.Fatal("the chord did not click its target")
	}
}

// jsonUnmarshalStrings decodes a JSON array of strings into vars.
func jsonUnmarshalStrings(src string, out ...*string) error {
	var arr []string
	if err := json.Unmarshal([]byte(src), &arr); err != nil {
		return err
	}
	for i, v := range arr {
		if i < len(out) {
			*out[i] = v
		}
	}
	return nil
}

var _ = render.Text

// Keyboard navigation only walks options the static filter left
// visible (#302): with one option on screen, ArrowDown twice wraps
// back to it, never lands on a hidden row, and Enter picks the visible
// option — not one the user filtered away. Moved from the retired
// core-ui combobox module's filter-nav e2e, rendered here from the real
// primitive.
func TestE2E_ComboboxKeyboardSkipsFilteredOutRows(t *testing.T) {
	t.Parallel()
	box := Combobox(ComboboxProps{ID: "pick", Name: "pick", Label: "Pick a word", Options: []ComboboxOption{
		{Label: "Alpha", Value: "alpha"},
		{Label: "Bravo", Value: "bravo"},
		{Label: "Charlie", Value: "charlie"},
		{Label: "Delta", Value: "delta"},
	}}, nil)
	b := startBehaviorServer(t, string(box))
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, comboboxLoaded) {
		t.Fatal("the module never loaded")
	}
	var afterFilterActive, afterDownActive, afterDownHidden, afterEnterValue, afterEnterExpanded string
	if err := chromedp.Do(ctx,
		// Type "cha": Alpha/Bravo/Delta hide, only Charlie matches.
		chromedp.Evaluate[chromedp.Void](`(() => {
			const el = document.getElementById('pick');
			el.focus();
			el.value = 'cha';
			el.dispatchEvent(new Event('input', { bubbles: true }));
		})()`),
	); err != nil {
		t.Fatal(err)
	}
	if !pollTrue(ctx, `!document.getElementById('pick-listbox-opt-2').hidden &&
		document.getElementById('pick-listbox-opt-0').hidden`) {
		t.Fatal("the filter did not reduce the list to Charlie")
	}
	press := func(k string) {
		t.Helper()
		if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](
			`document.activeElement.dispatchEvent(new KeyboardEvent('keydown',{key:'`+k+`',bubbles:true,cancelable:true}))`)); err != nil {
			t.Fatal(err)
		}
	}
	read := func(expr string, dst *string) {
		t.Helper()
		if err := chromedp.Do(ctx, chromedptest.EvalInto(expr, dst)); err != nil {
			t.Fatal(err)
		}
	}
	read(`document.getElementById('pick').getAttribute('aria-activedescendant')`, &afterFilterActive)
	// ArrowDown twice with one visible option: both presses wrap back
	// to Charlie.
	press("ArrowDown")
	press("ArrowDown")
	read(`document.getElementById('pick').getAttribute('aria-activedescendant')`, &afterDownActive)
	read(`String(document.getElementById('pick-listbox-opt-2').hidden)`, &afterDownHidden)
	// Enter picks Charlie.
	press("Enter")
	read(`document.getElementById('pick').value`, &afterEnterValue)
	read(`document.getElementById('pick').getAttribute('aria-expanded')`, &afterEnterExpanded)
	if afterFilterActive != "pick-listbox-opt-2" {
		t.Fatalf("filter: aria-activedescendant = %q, want Charlie", afterFilterActive)
	}
	if afterDownActive != "pick-listbox-opt-2" {
		t.Fatalf("ArrowDown x2: aria-activedescendant = %q, want Charlie (keyboard nav walked a hidden filtered-out row)", afterDownActive)
	}
	if afterDownHidden != "false" {
		t.Fatalf("ArrowDown x2: highlighted option hidden = %s, want false", afterDownHidden)
	}
	if afterEnterValue != "charlie" {
		t.Fatalf("Enter: input value = %q, want charlie (Enter selected a filtered-away option)", afterEnterValue)
	}
	if afterEnterExpanded != "false" {
		t.Fatalf("Enter: aria-expanded = %q, want false", afterEnterExpanded)
	}
}

// The Enter that confirms an IME candidate (CJK input) belongs to the
// candidate window: it must not pick the highlighted option, and the
// arrows mid-composition must not move the highlight. A plain Enter
// after the composition still picks.
func TestE2E_ComboboxSkipsComposingKeys(t *testing.T) {
	t.Parallel()
	box := Combobox(ComboboxProps{ID: "ime", Name: "city", Label: "City", Options: []ComboboxOption{
		{Label: "Tokyo"},
		{Label: "Kyoto"},
	}}, nil)
	b := startBehaviorServer(t, string(box))
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, comboboxLoaded) {
		t.Fatal("the input marker never loaded headless-combobox")
	}
	if err := chromedp.Do(ctx, chromedp.Click(chromedp.CSS(`#ime`))); err != nil {
		t.Fatal(err)
	}
	// Focus opens the list with no highlight; a plain ArrowDown puts it
	// on the first option, the state the composing keys must not move.
	if !pollTrue(ctx, `document.getElementById('ime').getAttribute('aria-expanded') === 'true'`) {
		t.Fatal("focus did not open the listbox")
	}
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](
		`document.getElementById('ime').dispatchEvent(new KeyboardEvent('keydown',{key:'ArrowDown',bubbles:true,cancelable:true}))`)); err != nil {
		t.Fatal(err)
	}
	if !pollTrue(ctx, `document.getElementById('ime').getAttribute('aria-activedescendant') === 'ime-listbox-opt-0'`) {
		t.Fatal("ArrowDown did not highlight the first option")
	}
	var composingEcho string
	if err := chromedp.Do(ctx, chromedptest.EvalInto(`(function(){
		var seen = null, i = document.getElementById('ime');
		var f = function(e){ seen = e.isComposing; };
		i.addEventListener('keydown', f);
		i.dispatchEvent(new KeyboardEvent('keydown', {key:'Shift', bubbles:true, isComposing:true}));
		i.removeEventListener('keydown', f);
		return String(seen);
	})()`, &composingEcho)); err != nil {
		t.Fatal(err)
	}
	if composingEcho != "true" {
		t.Skipf("this browser drops isComposing from the init dict (%q), so the fixture cannot prove the guard", composingEcho)
	}
	var got struct {
		Value, Active string
		Prevented     bool
	}
	if err := chromedp.Do(ctx, chromedptest.EvalInto(`(function(){
		var i = document.getElementById('ime');
		i.dispatchEvent(new CompositionEvent('compositionstart', {bubbles:true}));
		i.value = 'きょうと';
		var down = new KeyboardEvent('keydown', {key:'ArrowDown', bubbles:true, cancelable:true, isComposing:true});
		i.dispatchEvent(down);
		var enter = new KeyboardEvent('keydown', {key:'Enter', bubbles:true, cancelable:true, isComposing:true});
		i.dispatchEvent(enter);
		return {Value: i.value, Active: i.getAttribute('aria-activedescendant'), Prevented: down.defaultPrevented || enter.defaultPrevented};
	})()`, &got)); err != nil {
		t.Fatal(err)
	}
	if got.Value != "きょうと" || got.Active != "ime-listbox-opt-0" || got.Prevented {
		t.Fatalf("keys mid-composition drove the combobox: value %q, active %q, prevented %v", got.Value, got.Active, got.Prevented)
	}
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](
		`document.getElementById('ime').dispatchEvent(new KeyboardEvent('keydown',{key:'Enter',bubbles:true,cancelable:true}))`)); err != nil {
		t.Fatal(err)
	}
	if !pollTrue(ctx, `document.getElementById('ime').value === 'Tokyo'`) {
		t.Fatal("a plain Enter after the composition did not pick the active option")
	}
}

// Escape on an open listbox closes the listbox and nothing else: the
// disclosure, modal or intercept overlay around the combobox stays
// open, because those close on a document-level Escape that would
// otherwise see the same key. A second Escape (listbox closed) still
// reaches them.
func TestE2E_ComboboxEscapeStaysInListbox(t *testing.T) {
	t.Parallel()
	box := Combobox(ComboboxProps{ID: "esc", Name: "q", Label: "Search", Options: []ComboboxOption{
		{Label: "Alpha"},
		{Label: "Beta"},
	}}, nil)
	page := string(Disclosure(DisclosureProps{ID: "wrap", Summary: "Filters", Content: box, Open: true}, nil))
	b := startBehaviorServer(t, page)
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, comboboxLoaded) || !pollTrue(ctx, controlsLoadedExpr(DisclosureBehaviorName)) {
		t.Fatal("the combobox or disclosure module never loaded")
	}
	if err := chromedp.Do(ctx, chromedp.Click(chromedp.CSS(`#esc`))); err != nil {
		t.Fatal(err)
	}
	if !pollTrue(ctx, `document.getElementById('esc').getAttribute('aria-expanded') === 'true'`) {
		t.Fatal("focus did not open the listbox")
	}
	escape := chromedp.Evaluate[chromedp.Void](`document.getElementById('esc').dispatchEvent(new KeyboardEvent('keydown',{key:'Escape',bubbles:true,cancelable:true}))`)
	var st struct {
		Expanded string `json:"expanded"`
		Open     bool   `json:"open"`
	}
	read := chromedptest.EvalInto(`({expanded: document.getElementById('esc').getAttribute('aria-expanded'), open: document.getElementById('wrap').open})`, &st)
	if err := chromedp.Do(ctx, escape, read); err != nil {
		t.Fatal(err)
	}
	if st.Expanded != "false" {
		t.Fatalf("Escape left the listbox expanded=%q", st.Expanded)
	}
	if !st.Open {
		t.Fatal("Escape on the open listbox also closed the disclosure around it")
	}
	if err := chromedp.Do(ctx, escape, read); err != nil {
		t.Fatal(err)
	}
	if st.Open {
		t.Fatal("a second Escape, listbox closed, did not reach the disclosure")
	}
}

// Typing a query that matches zero static options hides the empty
// listbox, shows the non-clickable empty message with the custom text,
// announces it through the status region, ignores clicks on the empty
// message, dismisses it on Escape, and restores options when cleared.
func TestE2E_ComboboxEmptyMessageOnNoMatches(t *testing.T) {
	t.Parallel()
	box := Combobox(ComboboxProps{
		ID:        "emp",
		Name:      "q",
		Label:     "Search",
		EmptyText: "No matching items",
		Options: []ComboboxOption{
			{Label: "Select"},
			{Label: "Switch"},
		},
	}, nil)
	b := startBehaviorServer(t, string(box))
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, comboboxLoaded) {
		t.Fatal("the module never loaded")
	}
	chromedptest.MustDo(t, ctx,
		chromedp.Click(chromedp.CSS(`#emp`)),
		chromedp.Evaluate[chromedp.Void](`(() => {
			const i = document.getElementById('emp');
			i.value = 'zzz';
			i.dispatchEvent(new Event('input', {bubbles: true}));
		})()`),
	)
	if !pollTrue(ctx, `(() => {
		const i = document.getElementById('emp');
		const lb = document.getElementById('emp-listbox');
		const empty = document.querySelector('[data-hui-combobox-empty]');
		const st = document.querySelector('[data-hui-combobox-status]');
		return lb.hidden === true && empty && empty.hidden === false &&
			empty.textContent === 'No matching items' &&
			i.getAttribute('aria-expanded') === 'false' &&
			st && st.textContent === 'No matching items';
	})()`) {
		t.Fatalf("zero-match query did not hide the listbox and reveal the custom empty message: %s", evalString(t, ctx, `document.querySelector('[data-hui-combobox]').outerHTML`))
	}
	// Clicking the empty message must neither pick anything nor dismiss it.
	chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.CSS(`[data-hui-combobox-empty]`)))
	if !pollTrue(ctx, `document.getElementById('emp').value === 'zzz' &&
		document.querySelector('[data-hui-combobox-empty]').hidden === false &&
		document.activeElement === document.getElementById('emp')`) {
		t.Fatal("clicking the empty message altered the input or dismissed the panel")
	}
	// Escape closes the empty message while keeping the typed query.
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](
		`document.getElementById('emp').dispatchEvent(new KeyboardEvent('keydown',{key:'Escape',bubbles:true,cancelable:true}))`))
	if !pollTrue(ctx, `document.querySelector('[data-hui-combobox-empty]').hidden === true &&
		document.getElementById('emp').getAttribute('aria-expanded') === 'false' &&
		document.getElementById('emp').value === 'zzz'`) {
		t.Fatal("Escape did not dismiss the empty panel while keeping the query")
	}
	// Clearing the query hides the empty panel and reopens the options.
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`(() => {
		const i = document.getElementById('emp');
		i.value = '';
		i.dispatchEvent(new Event('input', {bubbles: true}));
	})()`))
	if !pollTrue(ctx, `document.querySelector('[data-hui-combobox-empty]').hidden === true &&
		document.getElementById('emp-listbox').hidden === false`) {
		t.Fatal("clearing the query did not hide the empty panel and reopen the listbox")
	}
}

// An inline island combobox with SSR initial Options shows them on
// focus without fetching the endpoint, then swaps in RPC rows on input.
func TestE2E_ComboboxIslandInitialOptionsThenRPC(t *testing.T) {
	t.Parallel()
	box := Combobox(ComboboxProps{
		ID:             "hub",
		Name:           "q",
		Label:          "Jump",
		Island:         &Island{Endpoint: "/hub/search", Signal: "hub-res"},
		NoScriptAction: "/search",
		DebounceMS:     10,
		Inline:         true,
		Options:        []ComboboxOption{{Label: "Recent invoice"}, {Label: "Settings"}},
	}, nil)
	var hits atomic.Int32
	b := startBehaviorServer(t, string(box), func(mux *http.ServeMux) {
		mux.HandleFunc("/hub/search", func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(ComboboxRows("hub-listbox", []ComboboxOption{{Label: "Invoice #42"}}, nil)))
		})
	})
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, comboboxLoaded) {
		t.Fatal("headless-combobox never loaded")
	}
	chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.CSS(`#hub`)))
	if !pollTrue(ctx, `document.getElementById('hub').getAttribute('aria-expanded') === 'true' && !document.getElementById('hub-listbox').hidden`) {
		t.Fatal("focus did not reveal the SSR initial options")
	}
	if n := hits.Load(); n != 0 {
		t.Fatalf("endpoint received %d requests before the first keystroke, want 0", n)
	}
	// Highlight the initial opt-0 row, then type to swap in a different
	// opt-0 row from the endpoint: the stale active ID must clear so
	// Enter does not commit an unhighlighted replacement.
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`document.getElementById('hub').dispatchEvent(new KeyboardEvent('keydown',{key:'ArrowDown',bubbles:true,cancelable:true}))`),
	)
	if !pollTrue(ctx, `document.getElementById('hub').getAttribute('aria-activedescendant') === 'hub-listbox-opt-0'`) {
		t.Fatal("ArrowDown did not highlight the initial SSR option")
	}
	chromedptest.MustDo(t, ctx, chromedp.SendKeys(chromedp.CSS(`#hub`), "42"))
	if !pollTrue(ctx, `document.querySelector('#hub-listbox [data-value="Invoice #42"]') !== null && document.querySelector('#hub-listbox [data-value="Settings"]') === null`) {
		t.Fatal("typing did not swap in the RPC results")
	}
	if !pollTrue(ctx, `document.getElementById('hub').getAttribute('aria-activedescendant') === ''`) {
		t.Fatal("island swap left stale aria-activedescendant pointing at an unhighlighted row")
	}
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`document.getElementById('hub').dispatchEvent(new KeyboardEvent('keydown',{key:'Enter',bubbles:true,cancelable:true}))`),
	)
	var afterEnter string
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`document.getElementById('hub').value`, &afterEnter))
	if afterEnter != "42" {
		t.Fatalf("Enter committed unhighlighted replacement row: input value = %q, want 42", afterEnter)
	}
	if hits.Load() == 0 {
		t.Fatal("endpoint was never called after typing")
	}
}

// An inline island combobox with EmptyHTML shows that fallback before
// the first keystroke and swaps in RPC rows once the reader types.
func TestE2E_ComboboxIslandEmptyHTMLThenRPC(t *testing.T) {
	t.Parallel()
	box := Combobox(ComboboxProps{
		ID:             "emp",
		Name:           "q",
		Label:          "Search",
		Island:         &Island{Endpoint: "/emp/search", Signal: "emp-res"},
		NoScriptAction: "/search",
		DebounceMS:     10,
		Inline:         true,
		EmptyHTML:      render.HTML(`<li role="option" aria-disabled="true" id="emp-empty">Type to search…</li>`),
	}, nil)
	var hits atomic.Int32
	b := startBehaviorServer(t, string(box), func(mux *http.ServeMux) {
		mux.HandleFunc("/emp/search", func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(ComboboxRows("emp-listbox", []ComboboxOption{{Label: "Billing"}}, nil)))
		})
	})
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, comboboxLoaded) {
		t.Fatal("headless-combobox never loaded")
	}
	chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.CSS(`#emp`)))
	if !pollTrue(ctx, `!document.getElementById('emp-listbox').hidden && document.getElementById('emp-empty') !== null`) {
		t.Fatal("focus did not reveal EmptyHTML before the first keystroke")
	}
	var statusText string
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`document.querySelector('[data-hui-combobox-status]').textContent`, &statusText))
	if statusText != "" {
		t.Fatalf("disabled EmptyHTML fallback was announced as %q, want empty status", statusText)
	}
	if n := hits.Load(); n != 0 {
		t.Fatalf("endpoint received %d requests before the first keystroke, want 0", n)
	}
	chromedptest.MustDo(t, ctx, chromedp.SendKeys(chromedp.CSS(`#emp`), "bi"))
	if !pollTrue(ctx, `document.querySelector('#emp-listbox [data-value="Billing"]') !== null && document.getElementById('emp-empty') === null`) {
		t.Fatal("typing did not replace EmptyHTML with RPC results")
	}
}

func TestE2E_ComboboxRepeatedEmptyIslandResults(t *testing.T) {
	t.Parallel()
	box := Combobox(ComboboxProps{ID: "lookup", Name: "q", Label: "Search", EmptyText: "Nothing here",
		Island: &Island{Endpoint: "/lookup", Signal: "lookup-result"}, NoScriptAction: "/search", DebounceMS: 10}, nil)
	var hits atomic.Int32
	server := startBehaviorServer(t, string(box), func(mux *http.ServeMux) {
		mux.HandleFunc("/lookup", func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(ComboboxRows("lookup-listbox", nil, nil)))
		})
	})
	ctx := behaviorPage(t, server)
	if !pollTrue(ctx, comboboxLoaded) {
		t.Fatal("combobox not loaded")
	}
	for n, key := range []string{"x", "y"} {
		chromedptest.MustDo(t, ctx, chromedp.SendKeys(chromedp.ID("lookup"), key))
		if !pollTrue(ctx, `document.querySelector('[data-hui-combobox-status]').textContent==='Nothing here' &&
			!document.querySelector('[data-hui-combobox-empty]').hidden && document.getElementById('lookup-listbox').hidden &&
			document.getElementById('lookup').getAttribute('aria-expanded')==='false'`) || hits.Load() != int32(n+1) {
			t.Fatalf("empty response %d didn't replace loading with a collapsed, announced empty state (%d requests)", n+1, hits.Load())
		}
	}
}

func TestE2E_ComboboxDismissedIslandResults(t *testing.T) {
	t.Parallel()
	box := Combobox(ComboboxProps{ID: "lookup", Name: "q", Label: "Search", Options: []ComboboxOption{{Label: "Recent"}},
		Island: &Island{Endpoint: "/lookup", Signal: "lookup-result"}, NoScriptAction: "/search", DebounceMS: 10}, nil)
	release := make(chan struct{})
	server := startBehaviorServer(t, string(box), func(mux *http.ServeMux) {
		mux.HandleFunc("/lookup", func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(ComboboxRows("lookup-listbox", []ComboboxOption{{Label: "Late"}}, nil)))
		})
	})
	ctx := behaviorPage(t, server)
	if !pollTrue(ctx, comboboxLoaded) {
		t.Fatal("combobox not loaded")
	}
	chromedptest.MustDo(t, ctx, chromedp.SendKeys(chromedp.ID("lookup"), "a"), chromedp.KeyEvent(kb.Escape))
	close(release)
	if !pollTrue(ctx, `document.querySelector('#lookup-listbox [data-value="Late"]')!==null`) {
		t.Fatal("late rows didn't arrive")
	}
	if got := evalString(t, ctx, `[document.activeElement.value,document.activeElement.getAttribute('aria-expanded'),document.getElementById('lookup-listbox').hidden].join(',')`); got != "a,false,true" {
		t.Errorf("late response after Escape: %q", got)
	}
	chromedptest.MustDo(t, ctx, chromedp.SendKeys(chromedp.ID("lookup"), "b"))
	if !pollTrue(ctx, `document.activeElement.getAttribute('aria-expanded')==='true'`) {
		t.Fatal("new query did not reopen")
	}
}
