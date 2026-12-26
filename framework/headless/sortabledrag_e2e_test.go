package headless

// Browser coverage for headless-sortabledrag: a real mouse or touch
// pointer from the browser's input domain presses a row's grip, moves
// and releases. The row stays put while the pointer moves and a class
// marks where it would land; the release moves it once and commits
// through headless-sortablelist; a release off every list, Escape and
// a cancelled pointer move nothing and commit nothing; a touch on the
// row outside the grip starts no drag.

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/chromedp"
)

const sortableDragLoaded = `!!(window.__gofastr && window.__gofastr.loadedModules && window.__gofastr.loadedModules['headless-sortabledrag'])`

// sortableLayout gives the unstyled lists what the kit sheet gives
// them: an empty list keeps a row's height, so a pointer can land on
// it, and the grip alone takes touch-action none.
const sortableLayout = `<style>[data-hui-sortable]{min-height:44px;margin:0 0 16px;padding:0}[data-hui-sortable-grip]{display:inline-block;padding:8px;touch-action:none}[data-hui-sortable-item]{padding:4px 0}</style>`

// gripOf is the JS point at the centre of srcKey's grip.
func gripOf(srcKey string) string {
	return fmt.Sprintf(`(function(){var r=document.querySelector('[data-hui-sort-key=%q] [data-hui-sortable-grip]').getBoundingClientRect();return {x:r.left+r.width/2,y:r.top+r.height/2};})()`, srcKey)
}

// lowerHalfOf is the JS point in the lower half of destKey's row.
func lowerHalfOf(destKey string) string {
	return fmt.Sprintf(`(function(){var r=document.querySelector('[data-hui-sort-key=%q]').getBoundingClientRect();return {x:r.left+r.width/2,y:r.bottom-3};})()`, destKey)
}

// upperHalfOf is the JS point in the upper half of destKey's row.
func upperHalfOf(destKey string) string {
	return fmt.Sprintf(`(function(){var r=document.querySelector('[data-hui-sort-key=%q]').getBoundingClientRect();return {x:r.left+r.width/2,y:r.top+3};})()`, destKey)
}

// middleOfColumn is the JS point at the centre of the container's list.
func middleOfColumn(container string) string {
	return fmt.Sprintf(`(function(){var r=document.querySelector('[data-hui-sortable-container=%q]').getBoundingClientRect();return {x:r.left+r.width/2,y:r.top+r.height/2};})()`, container)
}

type point struct{ X, Y float64 }

// pointerPress presses a real pointer ("mouse" or "touch") at from and
// moves it to to in steps, leaving it held.
func pointerPress(kind, from, to string) chromedp.Action[chromedp.Void] {
	return chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
		if err := chromedp.Do(ctx, chromedp.Poll[chromedp.Void](sortableDragLoaded, chromedp.WithPollingTimeout(5*time.Second))); err != nil {
			return fmt.Errorf("headless-sortabledrag never loaded: %w", err)
		}
		var a, b point
		if err := chromedp.Do(ctx, chromedptest.EvalInto(from, &a)); err != nil {
			return err
		}
		if err := chromedp.Do(ctx, chromedptest.EvalInto(to, &b)); err != nil {
			return err
		}
		if err := pointerAt(ctx, kind, "down", a); err != nil {
			return err
		}
		const steps = 6
		for i := 1; i <= steps; i++ {
			p := point{a.X + (b.X-a.X)*float64(i)/steps, a.Y + (b.Y-a.Y)*float64(i)/steps}
			if err := pointerAt(ctx, kind, "move", p); err != nil {
				return err
			}
		}
		return nil
	})
}

// pointerRelease lifts the held pointer at the JS point at.
func pointerRelease(kind, at string) chromedp.Action[chromedp.Void] {
	return chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
		var p point
		if err := chromedp.Do(ctx, chromedptest.EvalInto(at, &p)); err != nil {
			return err
		}
		return pointerAt(ctx, kind, "up", p)
	})
}

func pointerAt(ctx context.Context, kind, phase string, p point) error {
	if kind == "touch" {
		typ := map[string]input.DispatchTouchEventType{"down": input.DispatchTouchEventTypeTouchStart, "move": input.DispatchTouchEventTypeTouchMove, "up": input.DispatchTouchEventTypeTouchEnd}[phase]
		pts := []*input.TouchPoint{{X: p.X, Y: p.Y}}
		if phase == "up" {
			pts = []*input.TouchPoint{}
		}
		return chromedp.Do(ctx, chromedptest.Send(input.DispatchTouchEvent, input.DispatchTouchEventParams{Type: typ, TouchPoints: pts}))
	}
	typ := map[string]input.DispatchMouseEventType{"down": input.DispatchMouseEventTypeMousePressed, "move": input.DispatchMouseEventTypeMouseMoved, "up": input.DispatchMouseEventTypeMouseReleased}[phase]
	ev := input.DispatchMouseEventParams{Type: typ, X: p.X, Y: p.Y, Button: input.MouseButtonLeft, Buttons: 1}
	if phase == "up" {
		ev.Buttons = 0
	}
	if phase != "move" {
		ev.ClickCount = 1
	}
	return chromedp.Do(ctx, chromedptest.Send(input.DispatchMouseEvent, ev))
}

// pointerDrag drags srcKey's grip to the JS point to and releases it there.
func pointerDrag(kind, srcKey, to string) chromedp.Action[chromedp.Void] {
	return chromedp.Steps(pointerPress(kind, gripOf(srcKey), to), pointerRelease(kind, to))
}

// waitForCommit gives a drop up to a second to reach the server.
func waitForCommit(ctx context.Context, commits commitLog) {
	for range 10 {
		if len(commits.get()) > 0 {
			break
		}
		chromedp.Do(ctx, chromedp.Sleep(100*time.Millisecond))
	}
}

// A mouse and a touch drag each leave the row in place while the
// pointer moves, mark the landing place on the row under it, and on
// release move the row once and commit the new order.
func TestE2E_SortablePointerDragMovesOnRelease(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"mouse", "touch"} {
		t.Run(kind, func(t *testing.T) {
			sortablePointerDragMovesOnRelease(t, kind)
		})
	}
}

func sortablePointerDragMovesOnRelease(t *testing.T, kind string) {
	b, commits := sortableServer(t, sortableLayout+sortablePage(
		SortableItem{Key: "a", Label: "Alpha", Preview: render.Tag("strong", map[string]string{"id": "title"}, render.Text("Alpha <draft>"))},
		SortableItem{Key: "b", Label: "Beta"},
		SortableItem{Key: "c", Label: "Gamma"},
	), false)
	ctx := behaviorPage(t, b)
	var mid, marks, dragging string
	var preview bool
	chromedptest.MustDo(t, ctx,
		pointerPress(kind, gripOf("a"), lowerHalfOf("b")),
		chromedptest.EvalInto(`(() => {
			const ghost = document.querySelector('.is-drag-preview');
			return !!ghost && ghost.inert && ghost.getAttribute('aria-hidden') === 'true' &&
				ghost.querySelector('strong')?.textContent === 'Alpha <draft>' &&
				!ghost.matches('[data-hui-sortable-item]') && !ghost.querySelector('[id], [data-hui-sort-key]');
		})()`, &preview),
		chromedptest.EvalInto(sortOrder, &mid),
		chromedptest.EvalInto(`Array.from(document.querySelectorAll('.is-drop-before,.is-drop-after,.is-drop-target')).map(function(e){return (e.getAttribute('data-hui-sort-key')||'list')+':'+e.className;}).join(' ')`, &marks),
		chromedptest.EvalInto(`document.querySelector('[data-hui-sort-key="a"]').className`, &dragging),
	)
	if mid != "a,b,c" {
		t.Fatalf("the row moved while the pointer did: %q, want a,b,c until release", mid)
	}
	if !preview {
		t.Fatal("drag should show an inert preview without duplicating a sortable row")
	}
	if marks != "b:is-drop-after" {
		t.Fatalf("the landing mark reads %q, want b:is-drop-after", marks)
	}
	if dragging != "is-dragging" {
		t.Fatalf("the dragged row's class reads %q, want is-dragging", dragging)
	}
	var after, left string
	chromedptest.MustDo(t, ctx,
		pointerRelease(kind, lowerHalfOf("b")),
		chromedptest.EvalInto(sortOrder, &after),
		chromedptest.EvalInto(`document.querySelectorAll('.is-drop-before,.is-drop-after,.is-drop-target,.is-dragging,.is-drag-preview').length + ''`, &left),
	)
	if after != "b,a,c" {
		t.Fatalf("the release left the order %q, want b,a,c", after)
	}
	if left != "0" {
		t.Fatalf("%s drag classes survived the release", left)
	}
	if !waitLive(ctx, "Order saved.") {
		t.Fatal("the drop never announced the save")
	}
	if len(commits.get()) != 1 || (commits.get())[0] != "b,a,c" {
		t.Fatalf("the drop committed %q, want exactly [b,a,c]", commits.get())
	}
}

func TestE2E_SortablePreviewResizesAtEdge(t *testing.T) {
	t.Parallel()
	server, _ := sortableServer(t, sortableLayout+sortablePage(
		SortableItem{Key: "a", Label: "Alpha", Preview: render.Tag("strong", nil, render.Text("A"))},
		SortableItem{Key: "b", Label: "Beta"},
	), false)
	ctx := behaviorPage(t, server)
	const edge = `({x: innerWidth - 10, y: innerHeight / 2})`
	chromedptest.MustDo(t, ctx,
		pointerPress("mouse", gripOf("a"), edge),
		waitFor(`document.querySelector('.is-drag-preview').getBoundingClientRect().right >= innerWidth - 9`),
	)
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`document.querySelector('.is-drag-preview strong').textContent = 'Expanded ticket details'`),
		waitFor(`Math.abs(document.querySelector('.is-drag-preview').getBoundingClientRect().right - innerWidth + 8) < 1`),
		pointerRelease("mouse", edge),
	)
}

func TestE2E_SortableReducedMotion(t *testing.T) {
	t.Parallel()
	server, _ := sortableServer(t, sortableLayout+sortablePage(
		SortableItem{Key: "a", Label: "Alpha", Content: render.Text("Expanded details")},
		SortableItem{Key: "b", Label: "Beta"},
	), false)
	ctx := behaviorPage(t, server)
	var preview, order string
	var animated bool
	chromedptest.MustDo(t, ctx,
		emulateReducedMotion(),
		pointerPress("mouse", gripOf("a"), lowerHalfOf("b")),
		chromedptest.EvalInto(`document.querySelector('.is-drag-preview').textContent`, &preview),
		pointerRelease("mouse", lowerHalfOf("b")),
		chromedptest.EvalInto(`document.getAnimations().some(motion => motion.id === 'headless-sortabledrag')`, &animated),
		chromedptest.EvalInto(sortOrder, &order),
	)
	if preview != "Alpha" || animated || order != "b,a" {
		t.Fatalf("reduced motion: preview = %q, animated = %t, order = %q", preview, animated, order)
	}
}

const sortableScrollBottom = `(() => {
	const box = document.getElementById('drag-scroll');
	return {x: 100, y: (box ? box.getBoundingClientRect().bottom : innerHeight) - 4};
})()`

const sortableScrollTop = `({x: 100, y: document.getElementById('drag-scroll').getBoundingClientRect().top + 4})`

func sortableScrollPage(t *testing.T, container bool) (context.Context, commitLog, []string) {
	t.Helper()
	const layout = `<style>
		body{margin:0}
		body:has(#drag-scroll){min-height:150vh}
		#drag-scroll{height:240px;overflow-y:auto;margin-top:64px}
		[data-hui-sortable]{margin:0}
		[data-hui-sortable-item]{height:40px;padding:0}
	</style>`
	var items []SortableItem
	var keys []string
	for n := range 28 {
		key := fmt.Sprintf("r%d", n)
		items = append(items, SortableItem{Key: key, Label: fmt.Sprintf("Row %d", n+1)})
		keys = append(keys, key)
	}
	body := sortablePage(items...)
	if container {
		body = `<div id="drag-scroll">` + body + `</div>`
	}
	b, commits := sortableServer(t, sortableLayout+layout+body, false)
	ctx := behaviorPage(t, b)
	chromedptest.MustDo(t, ctx, chromedp.EmulateViewport(800, 500))
	return ctx, commits, keys
}

type sortableEdgeDragCase struct {
	name, edge        string
	container, upward bool
}

func TestE2E_SortablePointerDragScrollsAtEdge(t *testing.T) {
	t.Parallel()
	for _, c := range []sortableEdgeDragCase{
		{"viewport bottom", sortableScrollBottom, false, false},
		{"container bottom", sortableScrollBottom, true, false},
		{"container top", sortableScrollTop, true, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			checkSortableEdgeDrop(t, c)
		})
	}
}

func checkSortableEdgeDrop(t *testing.T, c sortableEdgeDragCase) {
	t.Helper()
	ctx, commits, keys := sortableScrollPage(t, c.container)
	first, last := keys[0], keys[len(keys)-1]
	from, to, marker := first, last, "is-drop-after"
	want := append(keys[1:], first)
	if c.upward {
		chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`{
			const box = document.getElementById('drag-scroll');
			box.scrollTop = box.scrollHeight;
		}`))
		from, to, marker = last, first, "is-drop-before"
		want = append([]string{last}, keys[:len(keys)-1]...)
	}
	chromedptest.MustDo(t, ctx, pointerPress("mouse", gripOf(from), c.edge))
	condition := fmt.Sprintf(`!!document.querySelector('[data-hui-sort-key=%q].%s')`, to, marker)
	chromedptest.MustDof(t, ctx, "the landing marker must follow the scroll under a held pointer",
		chromedp.Poll[chromedp.Void](condition, chromedp.WithPollingTimeout(4*time.Second)))
	if c.container && evalString(t, ctx, `String(window.scrollY)`) != "0" {
		t.Fatal("edge scrolling moved the viewport instead of just the container")
	}
	if got := commits.get(); len(got) != 0 {
		t.Fatalf("scrolling committed %q with the pointer still held", got)
	}
	chromedptest.MustDo(t, ctx, pointerRelease("mouse", c.edge))
	if !waitLive(ctx, "Order saved.") {
		t.Fatal("the drop never announced the save")
	}
	order := strings.Join(want, ",")
	if shown, saved := evalString(t, ctx, sortOrder), commits.get(); shown != order || len(saved) != 1 || saved[0] != order {
		t.Fatalf("after drop, shown order is %q and saved orders are %q, want %q shown and saved once", shown, saved, order)
	}
}

func TestE2E_SortablePointerDragStopsEdgeScroll(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		end  chromedp.Action[chromedp.Void]
	}{
		{"release", pointerRelease("mouse", sortableScrollBottom)},
		{"escape", sortKey("Escape")},
		{"lost capture", chromedp.Evaluate[chromedp.Void](`document.querySelector('[data-hui-sortable-grip]').releasePointerCapture(1)`)},
		{"re-render", chromedp.Evaluate[chromedp.Void](`{
			const list = document.querySelector('[data-hui-sortable]');
			list.replaceChildren(...Array.from(list.children, row => {
				const fresh = row.cloneNode(true);
				fresh.className = '';
				return fresh;
			}));
		}`)},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx, commits, _ := sortableScrollPage(t, true)
			const box = `document.getElementById('drag-scroll')`
			const offset = `String(` + box + `.scrollTop)`
			chromedptest.MustDo(t, ctx, pointerPress("mouse", gripOf("r0"), sortableScrollBottom),
				chromedp.Poll[chromedp.Void](box+`.scrollTop > 40`, chromedp.WithPollingTimeout(4*time.Second)), c.end,
				chromedp.Poll[chromedp.Void](`!document.querySelector('.is-dragging')`, chromedp.WithPollingTimeout(time.Second)))
			before := evalString(t, ctx, offset)
			if limit := evalString(t, ctx, `String(`+box+`.scrollHeight - `+box+`.clientHeight)`); before == limit {
				t.Fatal("the scroller ran out of room before the end of the drag")
			}
			chromedptest.MustDo(t, ctx, chromedp.Sleep(150*time.Millisecond))
			if after := evalString(t, ctx, offset); after != before {
				t.Fatalf("the scroller moved from %s to %s after %s", before, after, c.name)
			}
			if got := commits.get(); c.name != "release" && len(got) != 0 {
				t.Fatalf("%s committed %q", c.name, got)
			}
		})
	}
}

// The upper half of a row lands the dragged row before it.
func TestE2E_SortablePointerDragUpperHalfLandsBefore(t *testing.T) {
	t.Parallel()
	b, commits := sortableServer(t, sortableLayout+sortablePage(
		SortableItem{Key: "a", Label: "Alpha"},
		SortableItem{Key: "b", Label: "Beta"},
		SortableItem{Key: "c", Label: "Gamma"},
	), false)
	ctx := behaviorPage(t, b)
	if err := chromedp.Do(ctx, pointerDrag("mouse", "c", upperHalfOf("b"))); err != nil {
		t.Fatal(err)
	}
	if got := evalString(t, ctx, sortOrder); got != "a,c,b" {
		t.Fatalf("a drop on b's upper half left %q, want a,c,b", got)
	}
	waitForCommit(ctx, commits)
	if len(commits.get()) != 1 || (commits.get())[0] != "a,c,b" {
		t.Fatalf("the drop committed %q, want exactly [a,c,b]", commits.get())
	}
}

// A drag that ends without a landing place moves nothing and commits
// nothing: a release off every list, Escape while held, and a pointer
// whose capture is lost (the browser's pointercancel).
func TestE2E_SortablePointerDragCancels(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		end  chromedp.Action[chromedp.Void]
	}{
		{"released off the list", pointerRelease("mouse", `({x: 5, y: window.innerHeight - 5})`)},
		{"escape", chromedp.Steps(
			chromedp.Evaluate[chromedp.Void](`document.dispatchEvent(new KeyboardEvent('keydown',{key:'Escape',bubbles:true,cancelable:true}))`),
			pointerRelease("mouse", lowerHalfOf("b")),
		)},
		{"capture lost", chromedp.Steps(
			chromedp.Evaluate[chromedp.Void](`(function(){var g=document.querySelector('[data-hui-sort-key="a"] [data-hui-sortable-grip]');g.dispatchEvent(new PointerEvent('lostpointercapture',{bubbles:true}));})()`),
			pointerRelease("mouse", lowerHalfOf("b")),
		)},
	} {
		t.Run(c.name, func(t *testing.T) {
			b, commits := sortableServer(t, sortableLayout+sortablePage(
				SortableItem{Key: "a", Label: "Alpha"},
				SortableItem{Key: "b", Label: "Beta"},
			), false)
			ctx := behaviorPage(t, b)
			var order, left string
			if err := chromedp.Do(ctx,
				pointerPress("mouse", gripOf("a"), lowerHalfOf("b")),
				c.end,
				chromedp.Sleep(300*time.Millisecond),
				chromedptest.EvalInto(sortOrder, &order),
				chromedptest.EvalInto(`document.querySelectorAll('.is-drop-before,.is-drop-after,.is-drop-target,.is-dragging,.is-drag-preview').length + ''`, &left),
			); err != nil {
				t.Fatal(err)
			}
			if order != "a,b" {
				t.Fatalf("a cancelled drag left the order %q, want a,b", order)
			}
			if left != "0" {
				t.Fatalf("%s drag classes survived the cancel", left)
			}
			if len(commits.get()) != 0 {
				t.Fatalf("a cancelled drag POSTed %q", commits.get())
			}
		})
	}
}

// A touch that starts on the row outside the grip is not a drag: the
// page keeps the gesture (it scrolls), and nothing moves or commits.
func TestE2E_SortableTouchOutsideTheGripIsNoDrag(t *testing.T) {
	t.Parallel()
	b, commits := sortableServer(t, sortableLayout+sortablePage(
		SortableItem{Key: "a", Label: "Alpha"},
		SortableItem{Key: "b", Label: "Beta"},
	), false)
	ctx := behaviorPage(t, b)
	// The finger runs straight down: a sideways swipe is the browser's
	// history gesture, which would leave the page.
	label := `(function(){var r=document.querySelector('[data-hui-sort-key="a"] span:not([data-hui-sortable-grip])').getBoundingClientRect();return {x:r.left+r.width/2,y:r.top+r.height/2};})()`
	below := `(function(){var l=document.querySelector('[data-hui-sort-key="a"] span:not([data-hui-sortable-grip])').getBoundingClientRect(),r=document.querySelector('[data-hui-sort-key="b"]').getBoundingClientRect();return {x:l.left+l.width/2,y:r.bottom-3};})()`
	var order, dragging string
	if err := chromedp.Do(ctx,
		pointerPress("touch", label, below),
		chromedptest.EvalInto(`document.querySelectorAll('.is-dragging').length + ''`, &dragging),
		pointerRelease("touch", below),
		chromedp.Sleep(300*time.Millisecond),
		chromedptest.EvalInto(sortOrder, &order),
	); err != nil {
		t.Fatal(err)
	}
	if dragging != "0" {
		t.Fatal("a touch on the row's label started a drag")
	}
	if order != "a,b" || len(commits.get()) != 0 {
		t.Fatalf("a touch outside the grip moved the list to %q and POSTed %q", order, commits.get())
	}
}

// A row held over itself marks no landing place, and released there
// moves and commits nothing.
func TestE2E_SortablePointerDropOnItselfIsNoMove(t *testing.T) {
	t.Parallel()
	b, commits := sortableServer(t, sortableLayout+sortablePage(
		SortableItem{Key: "a", Label: "Alpha"},
		SortableItem{Key: "b", Label: "Beta"},
	), false)
	ctx := behaviorPage(t, b)
	var marks string
	if err := chromedp.Do(ctx,
		pointerPress("mouse", gripOf("a"), lowerHalfOf("a")),
		chromedptest.EvalInto(`document.querySelectorAll('.is-drop-before,.is-drop-after,.is-drop-target').length + ''`, &marks),
		pointerRelease("mouse", lowerHalfOf("a")),
		chromedp.Sleep(300*time.Millisecond),
	); err != nil {
		t.Fatal(err)
	}
	if marks != "0" {
		t.Fatalf("a row held over itself drew %s landing marks", marks)
	}
	if got := evalString(t, ctx, sortOrder); got != "a,b" || len(commits.get()) != 0 {
		t.Fatalf("a drop on the row itself left %q and POSTed %q", got, commits.get())
	}
}

// sortableGapLayout spaces the rows 10px apart, so a pointer can rest
// in the gap between two rows rather than on either.
const sortableGapLayout = sortableLayout + `<style>[data-hui-sortable-item]{margin:0 0 10px}</style>`

// gapBelow is the JS point in the 10px gap under key's row.
func gapBelow(key string) string {
	return fmt.Sprintf(`(function(){var r=document.querySelector('[data-hui-sort-key=%q]').getBoundingClientRect();return {x:r.left+r.width/2,y:r.bottom+5};})()`, key)
}

// gapDropCase is a release point in a gap, the order it should leave,
// and whether the drop commits.
type gapDropCase struct {
	name, to, want string
	commit         bool
}

// The gap between rows lands by position: the gap right under the
// dragged row is its own place (no move), and the gap under another row
// lands before the next one.
func TestE2E_SortablePointerDragInAGapLandsByPosition(t *testing.T) {
	t.Parallel()
	for _, c := range []gapDropCase{
		{"the gap under the dragged row", gapBelow("a"), "a,b,c,d", false},
		{"the gap between b and c", gapBelow("b"), "b,a,c,d", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			sortableDropInAGap(t, c)
		})
	}
}

func sortableDropInAGap(t *testing.T, c gapDropCase) {
	b, commits := sortableServer(t, sortableGapLayout+sortablePage(
		SortableItem{Key: "a", Label: "Alpha"},
		SortableItem{Key: "b", Label: "Beta"},
		SortableItem{Key: "c", Label: "Gamma"},
		SortableItem{Key: "d", Label: "Delta"},
	), false)
	ctx := behaviorPage(t, b)
	chromedptest.MustDo(t, ctx, pointerDrag("mouse", "a", c.to), chromedp.Sleep(300*time.Millisecond))
	if got := evalString(t, ctx, sortOrder); got != c.want {
		t.Fatalf("a release in %s left %q, want %q", c.name, got, c.want)
	}
	if c.commit {
		waitForCommit(ctx, commits)
	}
	if c.commit && (len(commits.get()) != 1 || (commits.get())[0] != c.want) {
		t.Fatalf("the drop committed %q, want exactly [%s]", commits.get(), c.want)
	}
	if !c.commit && len(commits.get()) != 0 {
		t.Fatalf("a release in %s POSTed %q", c.name, commits.get())
	}
}

// A board the page re-renders mid-drag (a poll, an island swap, a
// conflict refresh) ends the drag: the release moves nothing, commits
// nothing and leaves no second copy of the dragged row, in a single
// list or across a linked board.
func TestE2E_SortablePointerDragEndsWhenTheListIsReRendered(t *testing.T) {
	t.Parallel()
	board := string(SortableList(SortableListProps{
		Label: "To do", Group: "board", Container: "todo", RPCPath: "/commit",
		Items: []SortableItem{{Key: "a", Label: "Alpha"}, {Key: "b", Label: "Beta"}},
	}, nil)) + string(SortableList(SortableListProps{
		Label: "Doing", Group: "board", Container: "doing", RPCPath: "/commit",
		Items: []SortableItem{{Key: "c", Label: "Gamma"}},
	}, nil))
	for _, c := range []struct{ name, body, to, want string }{
		{"one list", sortablePage(SortableItem{Key: "a", Label: "Alpha"}, SortableItem{Key: "b", Label: "Beta"},
			SortableItem{Key: "c", Label: "Gamma"}), lowerHalfOf("b"), "a,b,c"},
		{"a linked board", board, lowerHalfOf("c"), "a,b,c"},
	} {
		t.Run(c.name, func(t *testing.T) {
			b, commits := sortableServer(t, sortableLayout+`<div id="board">`+c.body+`</div>`, false)
			ctx := behaviorPage(t, b)
			var keys string
			chromedptest.MustDo(t, ctx,
				pointerPress("mouse", gripOf("a"), c.to),
				// The server's fresh rows: the same markup without the drag's classes.
				chromedp.Evaluate[chromedp.Void](`(function(){var l=document.getElementById('board');l.innerHTML=l.innerHTML;
					var c=['is-dragging','is-drop-before','is-drop-after','is-drop-target'];l.querySelectorAll('.'+c.join(',.')).forEach(function(e){e.classList.remove.apply(e.classList,c);});})()`),
				pointerRelease("mouse", c.to),
				chromedp.Sleep(300*time.Millisecond),
				chromedptest.EvalInto(`Array.from(document.querySelectorAll('[data-hui-sort-key]')).map(function(r){return r.getAttribute('data-hui-sort-key')}).join(',')`, &keys),
			)
			if keys != c.want {
				t.Fatalf("a drag over a re-rendered list left the rows %q, want %s", keys, c.want)
			}
			if len(commits.get()) != 0 {
				t.Fatalf("a drag over a re-rendered list POSTed %q", commits.get())
			}
			// The drag is over: a fresh one on the new rows works.
			var left string
			chromedptest.MustDo(t, ctx,
				chromedptest.EvalInto(`document.querySelectorAll('.is-dragging,.is-drop-before,.is-drop-after,.is-drop-target').length + ''`, &left),
				pointerDrag("mouse", "b", lowerHalfOf("c")),
				chromedp.Sleep(300*time.Millisecond),
			)
			if left != "0" {
				t.Fatalf("%s drag classes survived the re-render", left)
			}
			waitForCommit(ctx, commits)
			if len(commits.get()) != 1 {
				t.Fatalf("a drag after the re-render committed %q; the first drag never ended", commits.get())
			}
		})
	}
}

// Space on a focused row while a pointer drag is held starts no
// keyboard grab: one would outlive the drop, and its Escape would put
// the list back to the order from before the committed move.
func TestE2E_SortableKeyboardGrabWaitsOutAPointerDrag(t *testing.T) {
	t.Parallel()
	b, commits := sortableServer(t, sortableLayout+sortablePage(
		SortableItem{Key: "a", Label: "Alpha"},
		SortableItem{Key: "b", Label: "Beta"},
		SortableItem{Key: "c", Label: "Gamma"},
	), false)
	ctx := behaviorPage(t, b)
	key := func(k string) chromedp.Action[chromedp.Void] {
		return chromedp.Evaluate[chromedp.Void](`(function(){var r=document.querySelector('[data-hui-sort-key="a"]');r.focus();
			r.dispatchEvent(new KeyboardEvent('keydown',{key:'` + k + `',bubbles:true,cancelable:true}));})()`)
	}
	if err := chromedp.Do(ctx,
		pointerPress("mouse", gripOf("b"), lowerHalfOf("c")),
		key(" "),
		pointerRelease("mouse", lowerHalfOf("c")),
		chromedp.Sleep(300*time.Millisecond),
		key("Escape"),
		chromedp.Sleep(300*time.Millisecond),
	); err != nil {
		t.Fatal(err)
	}
	waitForCommit(ctx, commits)
	got := commits.get()
	if order := evalString(t, ctx, sortOrder); len(got) != 1 || got[0] != "a,c,b" || order != "a,c,b" {
		t.Fatalf("after the drop and an Escape the list reads %q and the server holds %q, want both a,c,b", order, got)
	}
}

// A list nested in another list's row takes a drop on its own padding:
// the row closest() finds there is the outer one, which is not a row of
// the list under the pointer.
func TestE2E_SortableDropOnANestedListStaysInIt(t *testing.T) {
	t.Parallel()
	inner := string(SortableList(SortableListProps{
		Label: "Inner", RPCPath: "/commit",
		Items: []SortableItem{{Key: "i1", Label: "One"}, {Key: "i2", Label: "Two"}},
	}, nil))
	inner = `<div class="inner">` + inner + `</div>`
	outer := string(SortableList(SortableListProps{
		Label: "Outer", RPCPath: "/outer",
		Items: []SortableItem{{Key: "x", Label: "Holder"}, {Key: "y", Label: "Other"}},
	}, nil))
	outer = strings.Replace(outer, ">Holder<", ">Holder"+inner+"<", 1)
	style := `<style>.inner [data-hui-sortable]{padding-block-end:40px}</style>`
	b, commits := sortableServer(t, sortableLayout+style+outer, false)
	ctx := behaviorPage(t, b)
	padding := `(function(){var r=document.querySelector('.inner [data-hui-sortable]').getBoundingClientRect();return {x:r.left+r.width/2,y:r.bottom-10};})()`
	if err := chromedp.Do(ctx, pointerDrag("mouse", "i1", padding), chromedp.Sleep(300*time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	inOrder := evalString(t, ctx, `Array.from(document.querySelectorAll('.inner [data-hui-sort-key]')).map(function(r){return r.getAttribute('data-hui-sort-key')}).join(',')`)
	outOrder := evalString(t, ctx, `Array.from(document.querySelectorAll('[data-hui-sortable]')[0].children).filter(function(r){return r.hasAttribute('data-hui-sort-key')}).map(function(r){return r.getAttribute('data-hui-sort-key')}).join(',')`)
	if inOrder != "i2,i1" || outOrder != "x,y" {
		t.Fatalf("a drop on the nested list's padding left inner %q and outer %q, want i2,i1 and x,y", inOrder, outOrder)
	}
	waitForCommit(ctx, commits)
	if got := commits.get(); len(got) != 1 || got[0] != "i2,i1" {
		t.Fatalf("the nested drop committed %q, want exactly [i2,i1]", got)
	}
}

func TestSortableSkipsListsInsideMovingRow(t *testing.T) {
	t.Parallel()
	child := SortableList(SortableListProps{
		ID: "child", Group: "board", Label: "Child", RPCPath: "/commit",
		Items: []SortableItem{{Key: "inside", Label: "Inside"}},
	}, nil)
	parent := SortableList(SortableListProps{
		ID: "parent", Group: "board", Label: "Parent", RPCPath: "/commit",
		Items: []SortableItem{{Key: "moving", Label: "Moving", Content: child}},
	}, nil)
	peer := SortableList(SortableListProps{ID: "peer", Group: "board", Label: "Peer", RPCPath: "/commit"}, nil)
	for _, input := range []string{"pointer", "keyboard"} {
		t.Run(input, func(t *testing.T) {
			sortableSkipsListsInsideMovingRow(t, parent, peer, input)
		})
	}
}

func sortableSkipsListsInsideMovingRow(t *testing.T, parent, peer render.HTML, input string) {
	server, commits := sortableServer(t, sortableLayout+string(parent)+string(peer), false)
	ctx := behaviorPage(t, server)
	if !pollTrue(ctx, sortableLoaded) {
		t.Fatal("sortable module never loaded")
	}
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`window.sortError = ''; addEventListener('error', event => { window.sortError = event.error.name; });`))
	want := "parent"
	if input == "pointer" {
		var marked bool
		chromedptest.MustDo(t, ctx,
			pointerPress("mouse", gripOf("moving"), lowerHalfOf("inside")),
			chromedptest.EvalInto(`!!document.querySelector('#child .is-drop-before, #child .is-drop-after, #child.is-drop-target')`, &marked),
			pointerRelease("mouse", lowerHalfOf("inside")),
		)
		if marked {
			t.Error("pointer marked a descendant list as a valid drop")
		}
	} else {
		want = "peer"
		chromedptest.MustDo(t, ctx, kbCrossMove("moving"))
	}
	if got := evalString(t, ctx, `window.sortError`); got != "" {
		t.Errorf("move raised %s", got)
	}
	if got := evalString(t, ctx, `document.querySelector('[data-hui-sort-key="moving"]').parentElement.id`); got != want {
		t.Fatalf("row ended in %q, want %q", got, want)
	}
	if want == "peer" {
		if !waitLive(ctx, "Order saved.") || strings.Join(commits.get(), ",") != "moving" {
			t.Fatalf("keyboard move did not save to the eligible list, commits %v", commits.get())
		}
	}
}
