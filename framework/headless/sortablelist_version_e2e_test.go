package headless

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
)

// versionBoard is a move handler's store: the documented
// compare-and-bump recipe. A move whose version is not the board's
// answers 409 through handler.WriteError; a matching one applies the
// order, bumps the version and renews it on the 204. The conflict
// endpoint returns a column's rows with the version they were read at.
type versionBoard struct {
	mu      sync.Mutex
	cols    map[string][]string
	version int
	renew   bool
	posts   []string
}

func (board *versionBoard) token() string { return fmt.Sprintf("v%d", board.version) }

// bump is another writer's move, out of the browser's sight: column
// a's rows rotate and the version moves on.
func (board *versionBoard) bump() {
	board.mu.Lock()
	defer board.mu.Unlock()
	rows := board.cols["a"]
	board.cols["a"] = append(slices.Clone(rows[1:]), rows[0])
	board.version++
}

func (board *versionBoard) log() []string {
	board.mu.Lock()
	defer board.mu.Unlock()
	return slices.Clone(board.posts)
}

func (board *versionBoard) order(col string) string {
	board.mu.Lock()
	defer board.mu.Unlock()
	return strings.Join(board.cols[col], ",")
}

func (board *versionBoard) rows(col string) []SortableItem {
	items := make([]SortableItem, 0, len(board.cols[col]))
	for _, key := range board.cols[col] {
		items = append(items, SortableItem{Key: key, Label: strings.ToUpper(key)})
	}
	return items
}

func (board *versionBoard) list(col string, versioned, grouped bool) string {
	props := SortableListProps{Label: "Column " + col, Container: col, RPCPath: "/move", Items: board.rows(col)}
	if versioned {
		props.Version = board.token()
		props.ConflictRPC = "/conflict?container=" + col
	}
	if grouped {
		props.Group = "board"
	}
	return string(SortableList(props, nil))
}

func (board *versionBoard) routes(mux *http.ServeMux) {
	mux.HandleFunc("/move", func(resp http.ResponseWriter, req *http.Request) {
		if err := req.ParseForm(); err != nil {
			http.Error(resp, "bad request", http.StatusBadRequest)
			return
		}
		board.mu.Lock()
		defer board.mu.Unlock()
		sent := req.FormValue("version")
		if sent != "" && sent != board.token() {
			board.posts = append(board.posts, "409 "+sent)
			handler.WriteError(resp, req, handler.Errorf(http.StatusConflict, "%s", "The board changed."))
			return
		}
		dest := req.FormValue("container")
		if moved := req.FormValue("moved"); moved != "" {
			for col, keys := range board.cols {
				if col != dest {
					board.cols[col] = slices.DeleteFunc(keys, func(key string) bool { return key == moved })
				}
			}
		}
		board.cols[dest] = strings.Split(req.FormValue("order"), ",")
		board.version++
		board.posts = append(board.posts, "204 "+sent)
		if board.renew && sent != "" {
			RenewSortableVersion(resp, board.token())
		}
		resp.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/conflict", func(resp http.ResponseWriter, req *http.Request) {
		board.mu.Lock()
		defer board.mu.Unlock()
		col := req.URL.Query().Get("container")
		if board.renew {
			RenewSortableVersion(resp, board.token())
		}
		resp.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(resp, string(SortableItems(SortableListProps{Label: "Column " + col, Items: board.rows(col)}, nil)))
	})
}

// versionMove grabs the row, moves it one place down (or across to the
// next column) and drops it, then waits until the server has seen the
// commit and every list has settled it, the conflict refresh included.
func versionMove(t *testing.T, ctx context.Context, board *versionBoard, key, arrow string) {
	t.Helper()
	before := len(board.log())
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](fmt.Sprintf(`(function(){
		var item = document.querySelector('[data-hui-sort-key=%q]');
		item.focus();
		[' ', %q, ' '].forEach(function (key) {
			item.dispatchEvent(new KeyboardEvent('keydown', {key: key, bubbles: true, cancelable: true}));
		});
	})()`, key, arrow))); err != nil {
		t.Fatal(err)
	}
	for range 40 {
		if len(board.log()) > before {
			break
		}
		if err := chromedp.Do(ctx, chromedp.Sleep(50*time.Millisecond)); err != nil {
			t.Fatal(err)
		}
	}
	if len(board.log()) == before {
		t.Fatalf("moving %s never reached the server", key)
	}
	if !pollTrue(ctx, `Array.from(document.querySelectorAll('[data-hui-sortable]')).every(function (list) { return !list.__huiN; })`) {
		t.Fatalf("moving %s never settled in the page", key)
	}
}

// domOrder reads one column's rows and token as "k1,k2@token".
func domOrder(t *testing.T, ctx context.Context, col string) string {
	t.Helper()
	return evalString(t, ctx, fmt.Sprintf(`(function(){
		var list = document.querySelector('[data-hui-sortable-container=%q]');
		return Array.from(list.querySelectorAll('[data-hui-sort-key]')).map(function (row) { return row.getAttribute('data-hui-sort-key'); }).join(',') + '@' + (list.getAttribute('data-hui-sortable-version') || '');
	})()`, col))
}

// lateRefreshCase is a first move that conflicts, a next move made
// while the conflict refresh is held, the next move's status, whether
// it crosses into a second list, the order shown while it is pending
// ("" when the refresh is released first) and the order at the end.
type lateRefreshCase struct {
	name        string
	first, next chromedp.Action[chromedp.Void]
	nextStatus  int
	cross       bool
	pending     string
	want        string
}

func TestSortableIgnoresLateConflictRefresh(t *testing.T) {
	t.Parallel()
	for _, tc := range []lateRefreshCase{
		{"keyboard conflict", kbReorder("a"), dispatchDrag("a", "c"), http.StatusNoContent, false, "", "b,c,a@v2"},
		{"pointer conflict", dispatchDrag("a", "b"), kbReorder("a"), http.StatusNoContent, false, "", "b,c,a@v2"},
		{"pending move fails", kbReorder("a"), dispatchDrag("a", "c"), http.StatusInternalServerError, false, "b,c,a@v1", "c,b,a@v7"},
		{"move fails before refresh", dispatchDrag("a", "b"), kbReorder("a"), http.StatusInternalServerError, false, "", "c,b,a@v7"},
		{"pending move saves", dispatchDrag("a", "b"), kbReorder("a"), http.StatusNoContent, false, "b,c,a@v1", "b,c,a@v2"},
		{"pending cross-list move fails", kbReorder("a"), kbCrossMove("a"), http.StatusInternalServerError, true, "b,c@v1", "c,b,a@v7"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sortableIgnoresLateConflictRefresh(t, tc)
		})
	}
}

func sortableIgnoresLateConflictRefresh(t *testing.T, tc lateRefreshCase) {
	board, page := lateRefreshBoard(tc)
	refreshed := SortableItems(SortableListProps{Items: board.rows("a")}, nil)
	refreshStarted, releaseRefresh := make(chan struct{}), make(chan struct{})
	releaseNext := make(chan struct{})
	release := sync.OnceFunc(func() { close(releaseRefresh) })
	finishNext := sync.OnceFunc(func() { close(releaseNext) })
	server := startBehaviorServer(t, page, func(mux *http.ServeMux) {
		mux.HandleFunc("/move", lateRefreshMove(releaseNext, tc.nextStatus))
		mux.HandleFunc("/conflict", func(w http.ResponseWriter, r *http.Request) {
			close(refreshStarted)
			<-releaseRefresh
			RenewSortableVersion(w, board.token())
			fmt.Fprint(w, refreshed)
		})
	})
	defer release()
	defer finishNext()
	ctx := behaviorPage(t, server)
	if !pollTrue(ctx, sortableLoaded) {
		t.Fatal("sortable module never loaded")
	}
	chromedptest.MustDo(t, ctx, tc.first)
	waitSignal(t, refreshStarted, 4*time.Second, "conflict refresh never reached the server")
	chromedptest.MustDo(t, ctx, tc.next)
	if tc.pending != "" {
		release()
	} else {
		finishNext()
	}
	if !pollTrue(ctx, `document.querySelector('[data-hui-sortable]').__huiN === 1`) {
		t.Fatal("the first response did not settle while the other was pending")
	}
	if tc.pending != "" {
		if got := domOrder(t, ctx, "a"); got != tc.pending {
			t.Fatalf("while the newer move is pending the list shows %q, want %s", got, tc.pending)
		}
	}
	release()
	finishNext()
	checkLateRefreshSettled(t, ctx, tc)
}

// lateRefreshBoard is tc's board at v1, a second linked column when
// tc crosses, and the page that shows it; when tc's next move fails,
// the server's rows have already moved on to v7.
func lateRefreshBoard(tc lateRefreshCase) (*versionBoard, string) {
	board := &versionBoard{cols: map[string][]string{"a": {"a", "b", "c"}}, version: 1}
	page := sortableLayout + board.list("a", true, tc.cross)
	if tc.cross {
		board.cols["b"] = []string{"d"}
		page += board.list("b", true, true)
	}
	if tc.nextStatus == http.StatusInternalServerError {
		board.cols["a"], board.version = []string{"c", "b", "a"}, 7
	}
	return board, page
}

// lateRefreshMove answers the first move with a conflict and the next
// one with nextStatus once releaseNext closes.
func lateRefreshMove(releaseNext <-chan struct{}, nextStatus int) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.FormValue("version") != "v1" {
			http.Error(w, "unexpected version", http.StatusBadRequest)
			return
		}
		switch r.FormValue("order") {
		case "b,a,c":
			w.WriteHeader(http.StatusConflict)
		case "b,c,a", "d,a":
			<-releaseNext
			if nextStatus == http.StatusNoContent {
				RenewSortableVersion(w, "v2")
			}
			w.WriteHeader(nextStatus)
		default:
			http.Error(w, "unexpected order", http.StatusBadRequest)
		}
	}
}

// checkLateRefreshSettled checks the lists once both responses have
// landed: tc's final order, an untouched destination for a failed
// cross-list move, and the refresh announced when it applied.
func checkLateRefreshSettled(t *testing.T, ctx context.Context, tc lateRefreshCase) {
	t.Helper()
	if !pollTrue(ctx, `document.querySelector('[data-hui-sortable]').__huiN === 0`) {
		t.Fatal("conflict refresh never settled")
	}
	if got := domOrder(t, ctx, "a"); got != tc.want {
		t.Fatalf("after both responses the list shows %q, want %s", got, tc.want)
	}
	if tc.cross {
		if got := domOrder(t, ctx, "b"); got != "d@v1" {
			t.Fatalf("after the failed cross-list move its destination shows %q, want d@v1", got)
		}
	}
	if tc.nextStatus == http.StatusInternalServerError && !pollTrue(ctx, `(() => {
		const list = document.querySelector('[data-hui-sortable]');
		return document.getElementById('hui-sortable-live').textContent ===
			list.getAttribute('data-hui-sortable-s-conflict-refreshed');
	})()`) {
		t.Fatal("the applied conflict refresh was not announced")
	}
}

// A versioned list saves move after move: each 2xx renews the token,
// so the next commit sends the version the server holds. An
// unversioned list is the control (it never sends one), and a server
// that does not renew shows what the renewal fixes.
func TestSortableVersionRenews(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		versioned bool
		renew     bool
		posts     []string
		token     string
	}{
		{name: "versioned, renewed", versioned: true, renew: true, posts: []string{"204 v1", "204 v2", "204 v3"}, token: "v4"},
		{name: "unversioned", renew: true, posts: []string{"204 ", "204 ", "204 "}, token: ""},
		{name: "versioned, never renewed", versioned: true, posts: []string{"204 v1", "409 v1", "409 v1"}, token: "v1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			board := &versionBoard{cols: map[string][]string{"a": {"a", "b", "c"}}, version: 1, renew: tc.renew}
			server := startBehaviorServer(t, board.list("a", tc.versioned, false), board.routes)
			ctx := behaviorPage(t, server)
			if !pollTrue(ctx, sortableLoaded) {
				t.Fatal("the sortable marker never loaded headless-sortablelist")
			}
			versionMove(t, ctx, board, "a", "ArrowDown")
			versionMove(t, ctx, board, "a", "ArrowDown")
			versionMove(t, ctx, board, "b", "ArrowDown")
			if got := board.log(); !slices.Equal(got, tc.posts) {
				t.Fatalf("the server answered %q, want %q", got, tc.posts)
			}
			if got, want := domOrder(t, ctx, "a"), board.order("a")+"@"+tc.token; got != want {
				t.Fatalf("the list shows %q, want %q (the server's rows and token)", got, want)
			}
		})
	}
}

// A versioned list that conflicts with another writer's move takes the
// server's rows AND their version from the conflict refresh, so the
// move after it saves. Linked columns share the board's token: a
// saved move renews every column still holding the token it sent, and
// a column whose token another writer's move made stale keeps it,
// conflicts on its own next move, and recovers the same way.
func TestSortableConflictRenewsToken(t *testing.T) {
	t.Parallel()
	board := &versionBoard{cols: map[string][]string{"a": {"a1", "a2", "a3"}, "b": {"b1", "b2"}}, version: 1, renew: true}
	server := startBehaviorServer(t, board.list("a", true, true)+board.list("b", true, true), board.routes)
	ctx := behaviorPage(t, server)
	if !pollTrue(ctx, sortableLoaded) {
		t.Fatal("the sortable marker never loaded headless-sortablelist")
	}

	versionMove(t, ctx, board, "a1", "ArrowDown")
	if got := domOrder(t, ctx, "b"); got != "b1,b2@v2" {
		t.Fatalf("after a saved move in column a, column b shows %q, want b1,b2@v2", got)
	}
	versionMove(t, ctx, board, "a1", "ArrowRight")
	versionMove(t, ctx, board, "b1", "ArrowDown")
	if got, want := board.log(), []string{"204 v1", "204 v2", "204 v3"}; !slices.Equal(got, want) {
		t.Fatalf("the linked moves were answered %q, want %q", got, want)
	}

	board.bump()
	versionMove(t, ctx, board, "a2", "ArrowDown")
	if got, want := domOrder(t, ctx, "a"), board.order("a")+"@v5"; got != want {
		t.Fatalf("after the conflict refresh column a shows %q, want %q", got, want)
	}
	if got := domOrder(t, ctx, "b"); !strings.HasSuffix(got, "@v4") {
		t.Fatalf("column b was not refreshed, so it must keep its token; it shows %q", got)
	}
	versionMove(t, ctx, board, "a3", "ArrowDown")
	versionMove(t, ctx, board, "b2", "ArrowDown")
	versionMove(t, ctx, board, "b2", "ArrowDown")
	want := []string{"204 v1", "204 v2", "204 v3", "409 v4", "204 v5", "409 v4", "204 v6"}
	if got := board.log(); !slices.Equal(got, want) {
		t.Fatalf("the server answered %q, want %q", got, want)
	}
	for _, col := range []string{"a", "b"} {
		if got, want := domOrder(t, ctx, col), board.order(col)+"@"+board.token(); got != want {
			t.Fatalf("column %s shows %q, want %q", col, got, want)
		}
	}
}

func sortKeysOf(id string) string {
	return `[...document.querySelectorAll('#` + id + ` [data-hui-sort-key]')].map(r => r.getAttribute('data-hui-sort-key') + (r.classList.contains('is-grabbed') ? '*' : '')).join(',')`
}

func overlapSortableList() string {
	return string(SortableList(SortableListProps{ID: "ol", Label: "Order", RPCPath: "/__hui/order", Items: []SortableItem{
		{Key: "a", Label: "A"}, {Key: "b", Label: "B"}, {Key: "c", Label: "C"},
	}}, nil))
}

func startOverlapOrder(t *testing.T, handle func(w http.ResponseWriter, r *http.Request)) context.Context {
	t.Helper()
	_, ctx := openBehaviorMux(t, overlapSortableList(), func(mux *http.ServeMux) {
		mux.HandleFunc("/__hui/order", func(w http.ResponseWriter, r *http.Request) {
			r.Body = http.MaxBytesReader(w, r.Body, 4096)
			if err := r.ParseForm(); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			handle(w, r)
		})
	}, "headless-sortablelist")
	chromedptest.MustDo(t, ctx,
		chromedp.Focus(chromedp.CSS(`[data-hui-sort-key="a"]`)),
		chromedp.KeyEvent(" "), chromedp.KeyEvent(kb.ArrowDown), chromedp.KeyEvent(" "),
		chromedp.Focus(chromedp.CSS(`[data-hui-sort-key="c"]`)),
		chromedp.KeyEvent(" "), chromedp.KeyEvent(kb.ArrowUp), chromedp.KeyEvent(" "),
	)
	return ctx
}

func waitCommitsOut(t *testing.T, ctx context.Context, n int) {
	t.Helper()
	mustPollf(t, ctx, fmt.Sprintf(`document.getElementById('ol').__huiN === %d`, n), "the list never came down to %d commits in flight", n)
}

func overlapStatusOrder(t *testing.T, firstStatus, laterStatus int) string {
	t.Helper()
	release := make(chan struct{})
	ctx := startOverlapOrder(t, func(w http.ResponseWriter, r *http.Request) {
		if order := r.PostForm.Get("order"); order != "b,a,c" {
			if order != "b,c,a" {
				t.Errorf("the second commit sent %q, want b,c,a", order)
			}
			w.WriteHeader(laterStatus)
			return
		}
		select {
		case <-release:
		case <-time.After(30 * time.Second):
		}
		w.WriteHeader(firstStatus)
	})
	answer := sync.OnceFunc(func() { close(release) })
	defer answer()
	waitCommitsOut(t, ctx, 1)
	answer()
	waitCommitsOut(t, ctx, 0)
	return evalString(t, ctx, sortKeysOf("ol"))
}

func TestE2E_SortableOverlappingFailuresRestoreTheConfirmedOrder(t *testing.T) {
	t.Parallel()
	if got := overlapStatusOrder(t, http.StatusInternalServerError, http.StatusInternalServerError); got != "a,b,c" {
		t.Fatalf("after both overlapping commits failed the list shows %q, want a,b,c", got)
	}
}

func TestE2E_SortableLateSaveAfterANewerFailureShowsTheSave(t *testing.T) {
	t.Parallel()
	if got := overlapStatusOrder(t, http.StatusNoContent, http.StatusInternalServerError); got != "b,a,c" {
		t.Fatalf("the older commit saved b,a,c after the newer one failed, but the list shows %q", got)
	}
}

func TestE2E_SortableLateFailureDoesNotRevertALaterSave(t *testing.T) {
	if got := overlapStatusOrder(t, http.StatusInternalServerError, http.StatusNoContent); got != "b,c,a" {
		t.Fatalf("the server saved order b,c,a but the list shows %q", got)
	}
}

func TestE2E_SortableSupersededFailureLeavesTheNewerMoveShown(t *testing.T) {
	secondArrived, releaseSecond := make(chan struct{}), make(chan struct{})
	arrived, answer := sync.OnceFunc(func() { close(secondArrived) }), sync.OnceFunc(func() { close(releaseSecond) })
	ctx := startOverlapOrder(t, func(w http.ResponseWriter, r *http.Request) {
		wait, status := secondArrived, http.StatusInternalServerError
		if r.PostForm.Get("order") != "b,a,c" {
			arrived()
			wait, status = releaseSecond, http.StatusNoContent
		}
		select {
		case <-wait:
		case <-time.After(30 * time.Second):
		}
		w.WriteHeader(status)
	})
	defer answer()
	waitCommitsOut(t, ctx, 1)
	if shown := evalString(t, ctx, sortKeysOf("ol")); shown != "b,c,a" {
		t.Fatalf("with the newer commit still out, list shows %q, want b,c,a", shown)
	}
	answer()
	waitCommitsOut(t, ctx, 0)
	if shown := evalString(t, ctx, sortKeysOf("ol")); shown != "b,c,a" {
		t.Fatalf("after the newer commit saved b,c,a the list shows %q", shown)
	}
}

type heldGrabCase struct {
	name         string
	status       int
	arrow, newer bool
	held, want   string
}

// heldGrabPage answers the b,a,c commit with status once release
// closes and every other commit once done closes.
func heldGrabPage(t *testing.T, status int, release <-chan struct{}) context.Context {
	t.Helper()
	done := make(chan struct{})
	list := string(SortableList(SortableListProps{ID: "ol", Label: "Order", RPCPath: "/__hui/order", Version: "v1", ConflictRPC: "/__hui/rows", Items: []SortableItem{
		{Key: "a", Label: "A"}, {Key: "b", Label: "B"}, {Key: "c", Label: "C"},
	}}, nil))
	_, ctx := openBehaviorMux(t, list, func(mux *http.ServeMux) {
		mux.HandleFunc("/__hui/rows", func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprint(w, `<li data-hui-sortable-item data-hui-sort-key="c" tabindex="0">C</li><li data-hui-sortable-item data-hui-sort-key="b" tabindex="0">B</li>`)
		})
		mux.HandleFunc("/__hui/order", func(w http.ResponseWriter, r *http.Request) {
			wait := release
			if r.FormValue("order") != "b,a,c" {
				wait = done
			}
			select {
			case <-wait:
			case <-done:
			}
			w.WriteHeader(status)
		})
	}, "headless-sortablelist")
	t.Cleanup(func() { close(done) })
	return ctx
}

func grabRow(t *testing.T, ctx context.Context, key string, then ...string) {
	t.Helper()
	chromedptest.MustDo(t, ctx, chromedp.Focus(chromedp.CSS(`[data-hui-sort-key="`+key+`"]`)), chromedp.KeyEvent(" "))
	for _, k := range then {
		chromedptest.MustDo(t, ctx, chromedp.KeyEvent(k))
	}
}

func checkHeldGrab(t *testing.T, tc heldGrabCase) {
	release := make(chan struct{})
	ctx := heldGrabPage(t, tc.status, release)
	grabRow(t, ctx, "a", kb.ArrowDown, " ")
	out := 0
	if tc.newer {
		grabRow(t, ctx, "c", kb.ArrowUp, " ")
		out = 1
	}
	grabRow(t, ctx, tc.held)
	if tc.arrow {
		chromedptest.MustDo(t, ctx, chromedp.KeyEvent(kb.ArrowUp))
	}
	if shown := evalString(t, ctx, sortKeysOf("ol")); !strings.Contains(shown, tc.held+"*") {
		t.Fatalf("before the answer the list shows %q, want %s held", shown, tc.held)
	}
	close(release)
	waitCommitsOut(t, ctx, out)
	mustPoll(t, ctx, sortKeysOf("ol")+` === '`+tc.want+`'`, "the list does not show "+tc.want)
	if tc.status == http.StatusConflict {
		return
	}
	mustPoll(t, ctx, `document.activeElement.getAttribute('data-hui-sort-key') === '`+tc.held+`'`, "the held row lost the focus")
	chromedptest.MustDo(t, ctx, chromedp.KeyEvent(kb.Escape))
	want := strings.ReplaceAll(tc.want, "*", "")
	mustPoll(t, ctx, sortKeysOf("ol")+` === '`+want+`'`, "Escape does not go back to "+want)
}

func TestE2E_SortableRepaintKeepsAHeldRow(t *testing.T) {
	t.Parallel()
	for _, tc := range []heldGrabCase{
		{name: "failed save, row held", status: http.StatusInternalServerError, held: "c", want: "a,b,c*"},
		{name: "failed save, row held and moved", status: http.StatusInternalServerError, arrow: true, held: "c", want: "a,b,c*"},
		{name: "conflict refresh ends the grab", status: http.StatusConflict, arrow: true, held: "c", want: "c,b"},
		{name: "superseded failure repaints nothing", status: http.StatusInternalServerError, newer: true, held: "b", want: "b*,c,a"},
	} {
		t.Run(tc.name, func(t *testing.T) { checkHeldGrab(t, tc) })
	}
}

func TestE2E_SortableCrossColumnArrowsFlipInRTL(t *testing.T) {
	col := func(id, key string) string {
		return string(SortableList(SortableListProps{ID: id, Label: id, Group: "board", Container: id, Items: []SortableItem{{Key: key, Label: key}}}, nil))
	}
	ctx := openBehavior(t, `<div dir="rtl">`+col("todo", "t1")+col("done", "d1")+`</div>`, "headless-sortablelist")
	const where = `document.querySelector('[data-hui-sort-key="t1"]').closest('[data-hui-sortable]').id`
	chromedptest.MustDo(t, ctx, chromedp.Focus(chromedp.CSS(`[data-hui-sort-key="t1"]`)), chromedp.KeyEvent(" "), chromedp.KeyEvent(kb.ArrowLeft))
	if got := evalString(t, ctx, where); got != "done" {
		t.Fatalf("ArrowLeft in RTL left the card in %q, want done", got)
	}
	chromedptest.MustDo(t, ctx, chromedp.KeyEvent(kb.ArrowRight))
	if got := evalString(t, ctx, where); got != "todo" {
		t.Fatalf("ArrowRight in RTL left the card in %q, want todo", got)
	}
}

func TestE2E_SortableGrabEndsWhenFocusLeaves(t *testing.T) {
	list := SortableList(SortableListProps{ID: "sl", Label: "Order", Items: []SortableItem{
		{Key: "a", Label: "A"}, {Key: "b", Label: "B"}, {Key: "c", Label: "C"},
	}}, nil)
	ctx := openBehavior(t, string(list)+`<button id="elsewhere">x</button>`, "headless-sortablelist")
	chromedptest.MustDo(t, ctx, chromedp.Focus(chromedp.CSS(`[data-hui-sort-key="a"]`)), chromedp.KeyEvent(" "), chromedp.KeyEvent(kb.ArrowDown), chromedp.KeyEvent(kb.ArrowDown))
	time.Sleep(100 * time.Millisecond)
	if got := evalString(t, ctx, sortKeysOf("sl")); got != "b,c,a*" {
		t.Fatalf("two moves of a grabbed row read %q, want b,c,a*", got)
	}
	chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.ID(`elsewhere`)))
	mustPoll(t, ctx, sortKeysOf("sl")+` === 'a,b,c'`, "after focus left a grabbed row the grab did not cancel")
}
