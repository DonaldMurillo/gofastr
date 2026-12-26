package headless

// Browser coverage for a sortable list with InteractiveItems: the grip
// button is the only control that moves a row, by real keys and by
// pointer, and the links and buttons inside a row keep their own tab
// stops and keys.

import (
	"fmt"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
)

// interactiveCard is a row body holding a link and a button, the shape
// that a listbox row cannot hold.
func interactiveCard(key, label string) SortableItem {
	return SortableItem{Key: key, Label: label, Content: render.HTML(fmt.Sprintf(
		`<div><a href="#%[1]s" id="link-%[1]s">%[2]s</a> <button type="button" id="btn-%[1]s">Assign</button></div>`, key, label))}
}

func interactivePage(items ...SortableItem) string {
	return string(SortableList(SortableListProps{
		Label: "Priorities", RPCPath: "/commit", Items: items, InteractiveItems: true,
	}, nil))
}

const activeID = `document.activeElement && (document.activeElement.id || document.activeElement.getAttribute('aria-label') || document.activeElement.tagName)`

// The grip button takes Space, the arrows and Space again with real key
// presses: the row moves, each step announces, the drop commits, and
// focus stays on the moved row's grip.
func TestE2E_SortableInteractiveGripReordersByKeyboard(t *testing.T) {
	t.Parallel()
	b, commits := sortableServer(t, interactivePage(
		interactiveCard("a", "Alpha"), interactiveCard("b", "Beta"), interactiveCard("c", "Gamma"),
	), false)
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, sortableLoaded) {
		t.Fatal("the sortable marker never loaded headless-sortablelist")
	}
	var grabbed, order, focused string
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`document.querySelector('[data-hui-sort-key="a"] > button[data-hui-sortable-grip]').focus()`),
		chromedp.KeyEvent(" "),
		chromedp.Sleep(120*time.Millisecond),
		chromedptest.EvalInto(`document.getElementById('hui-sortable-live').textContent`, &grabbed),
		chromedp.KeyEvent(kb.ArrowDown),
		chromedp.KeyEvent(kb.ArrowDown),
		chromedp.KeyEvent(" "),
		chromedptest.EvalInto(sortOrder, &order),
		chromedptest.EvalInto(activeID, &focused),
	)
	if want := "Grabbed Drag Alpha. Arrow keys to move, Space to drop."; grabbed != want {
		t.Fatalf("the grab announced %q, want %q", grabbed, want)
	}
	if order != "b,c,a" {
		t.Fatalf("after the keyboard reorder the order is %q, want b,c,a", order)
	}
	if focused != "Drag Alpha" {
		t.Fatalf("focus left the moved row's grip: active is %q", focused)
	}
	waitForCommit(ctx, commits)
	if got := commits.get(); len(got) != 1 || got[0] != "b,c,a" {
		t.Fatalf("the drop committed %q, want exactly [b,c,a]", got)
	}
	if !waitLive(ctx, "Order saved.") {
		t.Fatal("the drop never announced the save")
	}
}

// Tab walks grip, link, button, next grip: the row is no tab stop and
// its children keep theirs. Space and the arrows on a child button are
// the button's own: the button is pressed, nothing is grabbed, nothing
// moves and nothing commits.
func TestE2E_SortableInteractiveChildrenKeepTheirKeys(t *testing.T) {
	t.Parallel()
	b, commits := sortableServer(t, interactivePage(
		interactiveCard("a", "Alpha"), interactiveCard("b", "Beta"),
	), false)
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, sortableLoaded) {
		t.Fatal("the sortable marker never loaded headless-sortablelist")
	}
	var stops []string
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`window.__pressed = 0; document.getElementById('btn-a').addEventListener('click', function () { window.__pressed++; })`),
		chromedp.Evaluate[chromedp.Void](`document.querySelector('[data-hui-sort-key="a"] > button[data-hui-sortable-grip]').focus()`),
	)
	for range 4 {
		var id string
		chromedptest.MustDo(t, ctx, chromedptest.EvalInto(activeID, &id), chromedp.KeyEvent(kb.Tab))
		stops = append(stops, id)
	}
	if got := fmt.Sprint(stops); got != "[Drag Alpha link-a btn-a Drag Beta]" {
		t.Fatalf("the tab order is %s, want [Drag Alpha link-a btn-a Drag Beta]", got)
	}
	var pressed, grabbed int
	var order string
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`document.getElementById('btn-a').focus()`),
		chromedp.KeyEvent(" "),
		chromedp.KeyEvent(kb.ArrowDown),
		chromedp.KeyEvent(" "),
		chromedp.Sleep(200*time.Millisecond),
		chromedptest.EvalInto(`window.__pressed`, &pressed),
		chromedptest.EvalInto(`document.querySelectorAll('.is-grabbed').length`, &grabbed),
		chromedptest.EvalInto(sortOrder, &order),
	)
	if pressed != 2 {
		t.Fatalf("Space on the card's button pressed it %d times, want 2", pressed)
	}
	if grabbed != 0 || order != "a,b" {
		t.Fatalf("keys on the card's button moved the row: grabbed %d, order %q", grabbed, order)
	}
	if got := commits.get(); len(got) != 0 {
		t.Fatalf("keys on the card's button committed %q", got)
	}
}

// Escape on a grabbed grip puts the row back and keeps focus on the grip.
func TestE2E_SortableInteractiveEscapeKeepsTheGripFocused(t *testing.T) {
	t.Parallel()
	b, commits := sortableServer(t, interactivePage(
		interactiveCard("a", "Alpha"), interactiveCard("b", "Beta"),
	), false)
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, sortableLoaded) {
		t.Fatal("the sortable marker never loaded headless-sortablelist")
	}
	var order, focused string
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`document.querySelector('[data-hui-sort-key="a"] > button[data-hui-sortable-grip]').focus()`),
		chromedp.KeyEvent(" "),
		chromedp.KeyEvent(kb.ArrowDown),
		chromedp.KeyEvent(kb.Escape),
		chromedptest.EvalInto(sortOrder, &order),
		chromedptest.EvalInto(activeID, &focused),
	)
	if order != "a,b" || focused != "Drag Alpha" {
		t.Fatalf("Escape left order %q with focus on %q, want a,b on Drag Alpha", order, focused)
	}
	if !waitLive(ctx, "Cancelled.") {
		t.Fatal("Escape never announced the cancel")
	}
	if got := commits.get(); len(got) != 0 {
		t.Fatalf("a cancelled grab committed %q", got)
	}
}

// A pointer drag starts on the grip button and commits like a keyboard
// drop; a press on the card's own button starts no drag.
func TestE2E_SortableInteractivePointerDragFromGrip(t *testing.T) {
	t.Parallel()
	b, commits := sortableServer(t, sortableLayout+interactivePage(
		interactiveCard("a", "Alpha"), interactiveCard("b", "Beta"), interactiveCard("c", "Gamma"),
	), false)
	ctx := behaviorPage(t, b)
	const btnOfA = `(function(){var r=document.getElementById('btn-a').getBoundingClientRect();return {x:r.left+r.width/2,y:r.top+r.height/2};})()`
	var still string
	chromedptest.MustDo(t, ctx,
		pointerPress("mouse", btnOfA, lowerHalfOf("b")),
		pointerRelease("mouse", lowerHalfOf("b")),
		chromedp.Sleep(150*time.Millisecond),
		chromedptest.EvalInto(sortOrder, &still),
	)
	if still != "a,b,c" || len(commits.get()) != 0 {
		t.Fatalf("a press on the card's button dragged the row: order %q, commits %q", still, commits.get())
	}
	var after string
	chromedptest.MustDo(t, ctx,
		pointerDrag("mouse", "a", lowerHalfOf("b")),
		chromedptest.EvalInto(sortOrder, &after),
	)
	if after != "b,a,c" {
		t.Fatalf("the grip drag left the order %q, want b,a,c", after)
	}
	waitForCommit(ctx, commits)
	if got := commits.get(); len(got) != 1 || got[0] != "b,a,c" {
		t.Fatalf("the grip drag committed %q, want exactly [b,a,c]", got)
	}
}

// A versioned 409 still runs the conflict path in an interactive list:
// the conflict endpoint's rows, rendered as interactive rows, replace
// the destination's, and their grip buttons move rows again.
func TestE2E_SortableInteractive409RefreshesTheRows(t *testing.T) {
	t.Parallel()
	column := func(label, container, key string) string {
		return string(SortableList(SortableListProps{
			Label: label, Group: "g1", Container: container, InteractiveItems: true,
			RPCPath: "/rpc", Version: "v1", ConflictRPC: "/conflict",
			Items: []SortableItem{interactiveCard(key, label+" card")},
		}, nil))
	}
	extra := func(mux *http.ServeMux) {
		mux.HandleFunc("/rpc", func(w http.ResponseWriter, r *http.Request) {
			io.ReadAll(r.Body)
			w.WriteHeader(http.StatusConflict)
		})
		mux.HandleFunc("/conflict", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprint(w, string(SortableItems(SortableListProps{
				Label: "Column B", InteractiveItems: true,
				Items: []SortableItem{interactiveCard("k2", "Column B card")},
			}, nil)))
		})
	}
	b := startBehaviorServer(t, column("Column A", "a", "k1")+column("Column B", "b", "k2"), extra)
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, sortableLoaded) {
		t.Fatal("the sortable marker never loaded headless-sortablelist")
	}
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`document.querySelector('[data-hui-sort-key="k1"] > button[data-hui-sortable-grip]').focus()`),
		chromedp.KeyEvent(" "),
		chromedp.KeyEvent(kb.ArrowRight),
		chromedp.KeyEvent(" "),
	)
	if !waitLive(ctx, "List refreshed") {
		var live string
		readLive(ctx, &live)
		t.Fatalf("the 409 never fired the conflict path (live region says %q)", live)
	}
	if !pollTrue(ctx, `(function(){
		var b = document.querySelectorAll('[data-hui-sortable-container="b"] > [data-hui-sortable-item]');
		var a = document.querySelectorAll('[data-hui-sortable-container="a"] > [data-hui-sortable-item]');
		return b.length === 1 && b[0].getAttribute('data-hui-sort-key') === 'k2' &&
			!!b[0].querySelector(':scope > button[data-hui-sortable-grip]') && !b[0].hasAttribute('tabindex') &&
			a.length === 1 && a[0].getAttribute('data-hui-sort-key') === 'k1';
	})()`) {
		t.Fatal("the conflict refresh should leave column B holding the server's interactive k2 row and k1 back in column A")
	}
}

const gripPressed = `document.querySelector('[data-hui-sort-key="a"] > button[data-hui-sortable-grip]').getAttribute('aria-pressed')`

// The grip is a button, so Enter grabs and drops like Space, and the
// grip says with aria-pressed whether it holds its row: true from the
// grab, false again after the drop and after Escape.
func TestE2E_SortableInteractiveGripTakesEnterAndSaysPressed(t *testing.T) {
	t.Parallel()
	b, commits := sortableServer(t, interactivePage(
		interactiveCard("a", "Alpha"), interactiveCard("b", "Beta"), interactiveCard("c", "Gamma"),
	), false)
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, sortableLoaded) {
		t.Fatal("the sortable marker never loaded headless-sortablelist")
	}
	var rest, held, dropped, cancelled, order string
	chromedptest.MustDo(t, ctx,
		chromedptest.EvalInto(gripPressed, &rest),
		chromedp.Evaluate[chromedp.Void](`document.querySelector('[data-hui-sort-key="a"] > button[data-hui-sortable-grip]').focus()`),
		chromedptest.PressEnter(),
		chromedptest.EvalInto(gripPressed, &held),
		chromedp.KeyEvent(kb.ArrowDown),
		chromedptest.PressEnter(),
		chromedptest.EvalInto(gripPressed, &dropped),
		chromedptest.EvalInto(sortOrder, &order),
	)
	if rest != "false" || held != "true" || dropped != "false" {
		t.Fatalf("aria-pressed went %q, %q, %q over rest, grab, drop; want false, true, false", rest, held, dropped)
	}
	if order != "b,a,c" {
		t.Fatalf("Enter, ArrowDown, Enter left the order %q, want b,a,c", order)
	}
	waitForCommit(ctx, commits)
	if got := commits.get(); len(got) != 1 || got[0] != "b,a,c" {
		t.Fatalf("the Enter drop committed %q, want exactly [b,a,c]", got)
	}
	chromedptest.MustDo(t, ctx,
		chromedptest.PressEnter(),
		chromedp.KeyEvent(kb.Escape),
		chromedptest.EvalInto(gripPressed, &cancelled),
	)
	if cancelled != "false" {
		t.Fatalf("after Escape the grip says aria-pressed %q, want false", cancelled)
	}
}

// Enter is the grip button's key, not the listbox row's: on a default
// list's option it grabs nothing, and the row carries no aria-pressed.
func TestE2E_SortableListboxRowIgnoresEnter(t *testing.T) {
	t.Parallel()
	b, commits := sortableServer(t, sortablePage(
		SortableItem{Key: "a", Label: "Alpha"}, SortableItem{Key: "b", Label: "Beta"},
	), false)
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, sortableLoaded) {
		t.Fatal("the sortable marker never loaded headless-sortablelist")
	}
	var grabbed bool
	var order string
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`document.querySelector('[data-hui-sort-key="a"]').focus()`),
		chromedptest.PressEnter(),
		chromedp.KeyEvent(kb.ArrowDown),
		chromedptest.EvalInto(`!!document.querySelector('.is-grabbed, [aria-pressed]')`, &grabbed),
		chromedptest.EvalInto(sortOrder, &order),
	)
	if grabbed || order != "a,b" {
		t.Fatalf("Enter on a listbox row grabbed=%v and left order %q, want nothing grabbed and a,b", grabbed, order)
	}
	if got := commits.get(); len(got) != 0 {
		t.Fatalf("Enter on a listbox row committed %q", got)
	}
}
