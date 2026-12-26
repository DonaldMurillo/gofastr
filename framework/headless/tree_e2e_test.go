package headless

// Browser coverage for headless-tree: the WAI-ARIA treeview keyboard
// contract against the real rendered primitive and the real
// registered module — roving tabindex, arrows, Home/End, type-ahead,
// expand/collapse (both driving the same toggle button a click
// drives), and the lazy branch's first expand firing the kernel's rpc
// wiring and swapping the response into the signal-bound group. Same
// harness as behavior_e2e_test.go.

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

func treeE2EPage(t *testing.T, tree render.HTML) string {
	t.Helper()
	return string(tree)
}

const treeLoaded = `!!(window.__gofastr && window.__gofastr.loadedModules && window.__gofastr.loadedModules['headless-tree'])`

func treeKey(key string) chromedp.Action[chromedp.Void] {
	return chromedp.Evaluate[chromedp.Void]("document.activeElement.dispatchEvent(new KeyboardEvent('keydown',{key:'" + key + "',bubbles:true,cancelable:true}))")
}

// TestE2E_TreeKeyboardContract walks the whole model: ArrowDown moves
// row to row and descends into an expanded branch, ArrowUp climbs back
// out, ArrowRight expands a collapsed branch through the toggle
// button, ArrowLeft collapses it again, Home and End jump, and
// type-ahead moves to the next row whose label starts with the typed
// prefix.
func TestE2E_TreeKeyboardContract(t *testing.T) {
	t.Parallel()
	tree := Tree(TreeProps{ID: "kt", Label: "Keyboard tree", Nodes: []TreeNode{
		{ID: "alpha", Label: "alpha", Expanded: true, Children: []TreeNode{
			{ID: "alpha-one", Label: "beta leaf"},
			{ID: "alpha-two", Label: "gamma leaf"},
		}},
		{ID: "delta", Label: "delta", Children: []TreeNode{
			{ID: "delta-one", Label: "epsilon leaf"},
		}},
	}}, nil)
	b := startBehaviorServer(t, treeE2EPage(t, tree))
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, treeLoaded) {
		t.Fatal("the tree marker never loaded headless-tree")
	}

	focusID := func(dst *string) chromedp.Action[chromedp.Void] {
		return chromedptest.EvalInto(`document.activeElement && document.activeElement.id || ''`, dst)
	}
	step := func(key string, want string) {
		t.Helper()
		if err := chromedp.Do(ctx, treeKey(key)); err != nil {
			t.Fatal(err)
		}
		var got string
		if err := chromedp.Do(ctx, focusID(&got)); err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Fatalf("after %s focus is %q, want %q", key, got, want)
		}
	}

	// Land on the first row (the roving tabindex entry point).
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](`document.getElementById('alpha').focus()`)); err != nil {
		t.Fatal(err)
	}
	// alpha is expanded: ArrowDown descends into its first child.
	step("ArrowDown", "alpha-one")
	step("ArrowDown", "alpha-two")
	// Past the branch: the next VISIBLE row is the sibling delta.
	step("ArrowDown", "delta")
	// delta is collapsed: ArrowDown skips its subtree.
	step("ArrowDown", "delta")
	// Climb back.
	step("ArrowUp", "alpha-two")

	// ArrowRight on the collapsed delta expands it through the toggle
	// button and keeps focus on the row.
	step("ArrowDown", "delta")
	step("ArrowRight", "delta")
	var expanded string
	if err := chromedp.Do(ctx,
		chromedptest.EvalInto(`document.getElementById('delta').getAttribute('aria-expanded')`, &expanded),
	); err != nil {
		t.Fatal(err)
	}
	if expanded != "true" {
		t.Fatalf("ArrowRight should expand the collapsed branch, aria-expanded=%q", expanded)
	}
	// Now visible: ArrowDown enters the subtree.
	step("ArrowDown", "delta-one")

	// Home and End.
	step("Home", "alpha")
	step("End", "delta-one")

	// ArrowLeft on the deepest row climbs to its parent.
	step("ArrowLeft", "delta")
	// ArrowLeft on an expanded branch collapses it first.
	step("ArrowLeft", "delta")
	if err := chromedp.Do(ctx,
		chromedptest.EvalInto(`document.getElementById('delta').getAttribute('aria-expanded')`, &expanded),
	); err != nil {
		t.Fatal(err)
	}
	if expanded != "false" {
		t.Fatalf("ArrowLeft should collapse the expanded branch, aria-expanded=%q", expanded)
	}

	// Type-ahead from alpha: typing "d" jumps to the next visible row
	// whose label starts with d (delta; alpha's subtree has none).
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](`document.getElementById('alpha').focus()`)); err != nil {
		t.Fatal(err)
	}
	step("d", "delta")
	// "b" matches "beta leaf" only after delta's group is open again,
	// and only once the type-ahead buffer has expired — "d" then "b"
	// inside the window means the prefix "db", which matches nothing.
	step("ArrowRight", "delta")
	if err := chromedp.Do(ctx, chromedp.Sleep(900*time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	step("b", "alpha-one")
}

// TestE2E_TreeToggleClickAndRovingTabindex proves the pointer path:
// clicking a toggle flips aria-expanded and the group's visibility,
// and clicking a row moves the roving tabindex onto it.
func TestE2E_TreeToggleClickAndRovingTabindex(t *testing.T) {
	t.Parallel()
	tree := Tree(TreeProps{ID: "ct", Label: "Click tree", Nodes: []TreeNode{
		{ID: "one", Label: "one", Children: []TreeNode{
			{ID: "one-a", Label: "one-a"},
		}},
		{ID: "two", Label: "two"},
	}}, nil)
	b := startBehaviorServer(t, treeE2EPage(t, tree))
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, treeLoaded) {
		t.Fatal("the tree marker never loaded headless-tree")
	}

	var expanded, hidden, tabTwo string
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](`document.querySelector('#one [data-hui-tree-toggle]').click()`),
		chromedptest.EvalInto(`document.getElementById('one').getAttribute('aria-expanded')`, &expanded),
		chromedptest.EvalInto(`document.querySelector('#one > [role="group"]').getAttribute('hidden') !== null ? 'hidden' : 'shown'`, &hidden),
		// Focus returns to the treeitem, not the aria-hidden toggle.
		chromedptest.EvalInto(`document.activeElement.id`, &tabTwo),
	); err != nil {
		t.Fatal(err)
	}
	if expanded != "true" || hidden != "shown" {
		t.Fatalf("toggle click: aria-expanded=%q group=%q, want true/shown", expanded, hidden)
	}
	if tabTwo != "one" {
		t.Fatalf("after toggle click focus is %q, want the treeitem 'one' (the toggle is aria-hidden)", tabTwo)
	}

	// A row click moves the roving tabindex.
	var tabi string
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](`document.getElementById('two').querySelector('span').dispatchEvent(new MouseEvent('click',{bubbles:true}))`),
		chromedptest.EvalInto(`document.getElementById('two').getAttribute('tabindex')`, &tabi),
	); err != nil {
		t.Fatal(err)
	}
	if tabi != "0" {
		t.Fatalf("a row click should move the roving tabindex onto the row, got %q", tabi)
	}

	// Clicking a non-linked branch label toggles expand/collapse too.
	var collapsed string
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](`document.querySelector('#one > div > span').dispatchEvent(new MouseEvent('click',{bubbles:true}))`),
		chromedptest.EvalInto(`document.getElementById('one').getAttribute('aria-expanded')`, &collapsed),
	); err != nil {
		t.Fatal(err)
	}
	if collapsed != "false" {
		t.Fatalf("clicking a branch label should toggle aria-expanded to false, got %q", collapsed)
	}

	// Clicking the group/gutter outside the branch's own row must NOT collapse it,
	// and restoring a collapsed branch via the module scanner must keep tabindex="0"
	// on a visible row.
	var afterGutter, restoredTab0 string
	if err := chromedp.Do(ctx,
		chromedp.Click(chromedp.CSS(`#one > div > button[data-hui-tree-toggle]`)),
		chromedp.Evaluate[chromedp.Void](`document.querySelector('#one > [role="group"]').click()`),
		chromedptest.EvalInto(`document.getElementById('one').getAttribute('aria-expanded')`, &afterGutter),
		// Focus child (tabindex="0"), collapse branch via toggle, then re-render expanded
		// markup with child holding tabindex="0" and run scanner to verify restoration
		// moves tabindex="0" back onto a visible row.
		chromedp.Click(chromedp.CSS(`#one-a > div > span`)),
		chromedp.Click(chromedp.CSS(`#one > div > button[data-hui-tree-toggle]`)),
		chromedp.Evaluate[chromedp.Void](`(() => {
			const br = document.getElementById('one');
			const child = document.getElementById('one-a');
			br.setAttribute('aria-expanded', 'true');
			br.querySelector(':scope > [role="group"]').removeAttribute('hidden');
			br.setAttribute('tabindex', '-1');
			child.setAttribute('tabindex', '0');
			window.__gofastr._moduleScanners['headless-tree'](document.getElementById('ct'));
		})()`),
		chromedptest.EvalInto(`document.querySelector('#ct [role="treeitem"][tabindex="0"]')?.id || ''`, &restoredTab0),
	); err != nil {
		t.Fatal(err)
	}
	if afterGutter != "true" {
		t.Fatalf("clicking the child group gutter collapsed the parent branch: aria-expanded=%q", afterGutter)
	}
	if restoredTab0 != "one" {
		t.Fatalf("restoring collapsed branch left tabindex=0 on %q (hidden), want visible row \"one\"", restoredTab0)
	}
}

// TestE2E_TreeLazyLoadFiresTheRpc proves the lazy contract end to end:
// expanding a lazy branch through the keyboard (ArrowRight, which
// drives the toggle button) fires the kernel's rpc wiring on the
// toggle, and the response HTML lands inside the signal-bound group.
func TestE2E_TreeLazyLoadFiresTheRpc(t *testing.T) {
	t.Parallel()
	tree := Tree(TreeProps{ID: "lz", Label: "Lazy tree", LazySignalPrefix: "lz-tree", Nodes: []TreeNode{
		{ID: "vendor", Label: "vendor", LazyPath: "/tree/vendor"},
	}}, nil)
	var hits int
	extra := func(mux *http.ServeMux) {
		mux.HandleFunc("/tree/vendor", func(w http.ResponseWriter, r *http.Request) {
			hits++
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprint(w, `<li id="vendor-a" role="treeitem" aria-level="2" aria-posinset="1" aria-setsize="1" tabindex="-1"><div><span>vendor-a.go</span></div></li>`)
		})
	}
	b := startBehaviorServer(t, treeE2EPage(t, tree), extra)
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, treeLoaded) {
		t.Fatal("the tree marker never loaded headless-tree")
	}

	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](`document.getElementById('vendor').focus()`),
		treeKey("ArrowRight"),
	); err != nil {
		t.Fatal(err)
	}
	if !pollTrue(ctx, `document.querySelectorAll('#vendor > [role="group"] > [role="treeitem"]').length === 1`) {
		t.Fatal("the lazy branch's group never received the RPC response")
	}
	if hits == 0 {
		t.Fatal("the lazy expand never fired the toggle's rpc endpoint")
	}
	// The loaded child participates in the keyboard model.
	var id string
	if err := chromedp.Do(ctx,
		treeKey("ArrowDown"),
		chromedptest.EvalInto(`document.activeElement.id`, &id),
	); err != nil {
		t.Fatal(err)
	}
	if id != "vendor-a" {
		t.Fatalf("ArrowDown after lazy load focused %q, want vendor-a", id)
	}
}

// The tree module moves focus and state without injecting English
// loading or expansion announcements into server-rendered labels.
func TestE2E_TreeSaysNothingInEnglishInTheDOM(t *testing.T) {
	t.Parallel()
	tree := Tree(TreeProps{ID: "quiet", Label: strings.Repeat(" ", 0) + "Quiet", Nodes: []TreeNode{
		{ID: "a", Label: "a"},
	}}, nil)
	b := startBehaviorServer(t, treeE2EPage(t, tree))
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, treeLoaded) {
		t.Fatal("the tree marker never loaded headless-tree")
	}
	var body string
	if err := chromedp.Do(ctx, chromedptest.EvalInto(`document.body.innerText`, &body)); err != nil {
		t.Fatal(err)
	}
	// The module moves focus and state only; any sentence it said
	// itself would be English on a translated page.
	for _, word := range []string{"Loading", "Expanded", "Collapsed"} {
		if strings.Contains(body, word) {
			t.Errorf("the page says %q — the module wrote a sentence of its own", word)
		}
	}
}
