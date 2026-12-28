package integration_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/framework/testkit/axetest"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/DonaldMurillo/gofastr/kiln/journal"
	"github.com/DonaldMurillo/gofastr/kiln/protocol"
	"github.com/DonaldMurillo/gofastr/kiln/world"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
	"github.com/chromedp/cdproto/fetch"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
)

// captureEventSources keeps every EventSource the page opens on window,
// so the test can drop the reload client's connection the way a network
// blip does: the client's error listener runs, closes, and reconnects.
// While __kilnOffline is set no new connection gets through.
const captureEventSources = `(() => {
  const ES = window.EventSource;
  window.__kilnES = [];
  window.EventSource = class extends ES {
    constructor(u, o) { super(window.__kilnOffline ? '/.kiln/offline' : u, o); window.__kilnES.push(this); }
  };
})();`

// A shell edit (here the theme) made while the reload client was
// disconnected reaches the page once it reconnects. The bus has no
// replay, so the client cannot tell which events it missed, and the
// reconnect used to run a same-route SPA navigation, which keeps the head:
// the page kept the old stylesheet until a manual reload.
func TestBrowser_ReconnectReloadsShell(t *testing.T) {
	t.Parallel()
	urlBase, tools := startKiln(t)
	ctx := chromedptest.Context(t)

	if res := tools.AddPage(t.Context(), protocol.AddPageArgs{Page: &world.Page{
		Path: "/dashboard", Title: "Dashboard",
		Tree: world.Node{Kind: "div", Children: []world.Node{
			{Kind: "heading", Props: map[string]any{"level": float64(1), "text": "Dashboard"}},
		}},
	}}); !res.OK {
		t.Fatalf("add_page: %+v", res)
	}
	if err := chromedp.Do(ctx,
		chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
			_, err := chromedp.Call(ctx, page.AddScriptToEvaluateOnNewDocument, page.AddScriptToEvaluateOnNewDocumentParams{Source: captureEventSources})
			return err
		}),
		chromedp.Navigate(urlBase+"/dashboard"),
		chromedp.WaitVisible(chromedp.CSS(`h1`)),
	); err != nil {
		t.Fatalf("navigate: %v", err)
	}
	waitJS(t, ctx, `document.body.classList.contains('cui-sse-up')`, "reload client never connected")

	const drop = `(() => {
	  const es = window.__kilnES.filter(e => e.url.includes('/.kiln/events') && e.readyState !== 2).pop();
	  if (!es) return false;
	  window.__kilnOffline = true;
	  es.dispatchEvent(new Event('error'));
	  return true;
	})()`
	var dropped bool
	if err := chromedp.Do(ctx, chromedptest.EvalInto(drop, &dropped)); err != nil || !dropped {
		t.Fatalf("drop the reload client's connection: dropped=%v err=%v", dropped, err)
	}
	waitJS(t, ctx, `document.body.classList.contains('cui-sse-down')`, "reload client did not mark the drop")
	if res := tools.SetTheme(t.Context(), protocol.SetThemeArgs{Theme: map[string]string{"primary": "#123456"}}); !res.OK {
		t.Fatalf("set_theme: %+v", res)
	}
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](`window.__kilnOffline = false`)); err != nil {
		t.Fatal(err)
	}

	const themed = `[...document.querySelectorAll('style')].some(s => s.textContent.includes('--color-primary:#123456'))`
	deadline := time.Now().Add(12 * time.Second)
	for time.Now().Before(deadline) {
		var ok bool
		if err := chromedp.Do(ctx, chromedptest.EvalInto(themed, &ok)); err == nil && ok {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("theme edit made while disconnected never reached the page after the reconnect")
}

// An element edit on the page the visitor is looking at refreshes that
// page, and so does undoing it. The reload client refreshed only on
// add/delete page and route, and undo sent no event, so both left the
// old screen up until a manual reload. The refresh is an SPA navigation:
// a marker set on window before the edit survives it.
func TestBrowser_PageEditRefreshesScreen(t *testing.T) {
	t.Parallel()
	urlBase, tools := startKiln(t)
	ctx := chromedptest.Context(t)

	if res := tools.AddPage(t.Context(), protocol.AddPageArgs{Page: &world.Page{
		Path: "/dashboard", Title: "Dashboard",
		Tree: world.Node{Kind: "div", Children: []world.Node{
			{Kind: "heading", Props: map[string]any{"level": float64(1), "text": "Before edit"}},
		}},
	}}); !res.OK {
		t.Fatalf("add_page: %+v", res)
	}
	if err := chromedp.Do(ctx,
		chromedp.Navigate(urlBase+"/dashboard"),
		chromedp.WaitVisible(chromedp.CSS(`h1`)),
	); err != nil {
		t.Fatalf("navigate: %v", err)
	}
	waitJS(t, ctx, `document.body.classList.contains('cui-sse-up')`, "reload client never connected")
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](`window.__kilnNoHardReload = 1`)); err != nil {
		t.Fatal(err)
	}

	headingID := tools.Live().Session().World.Pages["/dashboard"].Tree.Children[0].ID
	if res := tools.UpdatePageElement(t.Context(), protocol.UpdatePageElementArgs{
		Path: "/dashboard", ElementID: headingID,
		Patch: protocol.PageElementOp{Op: "set_props", SetProps: map[string]any{"text": "After edit"}},
	}); !res.OK {
		t.Fatalf("update_page_element: %+v", res)
	}
	waitH1(t, ctx, "After edit")

	if res := tools.Undo(t.Context(), protocol.UndoArgs{}); !res.OK {
		t.Fatalf("undo: %+v", res)
	}
	waitH1(t, ctx, "Before edit")

	var marker bool
	if err := chromedp.Do(ctx, chromedptest.EvalInto(`window.__kilnNoHardReload === 1`, &marker)); err != nil {
		t.Fatal(err)
	}
	if !marker {
		t.Error("refresh was a hard reload: the window marker did not survive")
	}
}

func waitH1(t *testing.T, ctx context.Context, want string) {
	t.Helper()
	var got string
	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		if err := chromedp.Do(ctx, chromedptest.EvalInto(
			`(document.querySelector('h1') || {}).textContent || ''`, &got)); err == nil &&
			strings.Contains(got, want) {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("h1 = %q after 6s, want %q: the screen did not refresh", got, want)
}

func waitJS(t *testing.T, ctx context.Context, expr, msg string) {
	t.Helper()
	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		var ok bool
		if err := chromedp.Do(ctx, chromedptest.EvalInto(expr, &ok)); err == nil && ok {
			return
		}
		time.Sleep(80 * time.Millisecond)
	}
	t.Fatal(msg)
}

// A theme edit and a nav edit change the document shell, not the screen
// under it: the stylesheet in the head and the layout's sidebar. A forced
// SPA navigation keeps both, so the page kept the old colors and nav
// until a manual reload. Undoing the theme edit restores the old colors
// the same way.
func TestBrowser_ShellEditRefreshesDocument(t *testing.T) {
	t.Parallel()
	urlBase, tools := startKiln(t)
	ctx := chromedptest.Context(t)

	if res := tools.AddPage(t.Context(), protocol.AddPageArgs{Page: &world.Page{
		Path: "/dashboard", Title: "Dashboard",
		Tree: world.Node{Kind: "div", Children: []world.Node{
			{Kind: "heading", Props: map[string]any{"level": float64(1), "text": "Dashboard"}},
		}},
	}}); !res.OK {
		t.Fatalf("add_page: %+v", res)
	}
	if err := chromedp.Do(ctx,
		chromedp.Navigate(urlBase+"/dashboard"),
		chromedp.WaitVisible(chromedp.CSS(`h1`)),
	); err != nil {
		t.Fatalf("navigate: %v", err)
	}
	waitJS(t, ctx, `document.body.classList.contains('cui-sse-up')`, "reload client never connected")

	// The light palette carries the edit; the headless browser may render
	// dark, so read the head's styles rather than the computed token.
	const themed = `[...document.querySelectorAll('style')].some(s => s.textContent.includes('--color-primary:#123456'))`
	if res := tools.SetTheme(t.Context(), protocol.SetThemeArgs{Theme: map[string]string{"primary": "#123456"}}); !res.OK {
		t.Fatalf("set_theme: %+v", res)
	}
	waitJS(t, ctx, themed, "theme edit did not reach the page's stylesheet")

	if res := tools.Undo(t.Context(), protocol.UndoArgs{}); !res.OK {
		t.Fatalf("undo: %+v", res)
	}
	waitJS(t, ctx, `document.body.classList.contains('cui-sse-up') && document.querySelector('h1') && !`+themed,
		"undoing the theme edit did not restore the stylesheet")

	if res := tools.SetScaffold(t.Context(), protocol.SetScaffoldArgs{Nav: []world.NavItem{
		{Label: "Quarterly reports", Href: "/dashboard"},
	}}); !res.OK {
		t.Fatalf("set_scaffold: %+v", res)
	}
	waitJS(t, ctx, `[...document.querySelectorAll('nav a')].some(a => a.textContent.includes('Quarterly reports'))`,
		"nav edit did not reach the page's sidebar")
}

// An edit that lands after a page is rendered but before its event
// stream connects reaches no one: the broadcaster has no replay. The
// stream's ready event names the world the server holds now, the page
// names the world it was rendered from, and a mismatch reloads the
// document. The test holds the page's stream request while the edit
// lands, the window a reload after a shell edit opened in CI.
func TestBrowser_EditBeforeConnectReloads(t *testing.T) {
	t.Parallel()
	urlBase, tools := startKiln(t)
	ctx := chromedptest.Context(t)

	if res := tools.AddPage(t.Context(), protocol.AddPageArgs{Page: &world.Page{
		Path: "/dashboard", Title: "Dashboard",
		Tree: world.Node{Kind: "div", Children: []world.Node{
			{Kind: "heading", Props: map[string]any{"level": float64(1), "text": "Dashboard"}},
		}},
	}}); !res.OK {
		t.Fatalf("add_page: %+v", res)
	}

	held := make(chan fetch.RequestID, 8)
	chromedp.Listen(ctx, func(ev any) {
		if e, ok := ev.(*fetch.EventRequestPaused); ok {
			held <- e.RequestID
		}
	})
	if err := chromedp.Do(ctx,
		chromedptest.Send(fetch.Enable, fetch.EnableParams{Patterns: []*fetch.RequestPattern{{URLPattern: "*/.kiln/events*"}}}),
		chromedp.Navigate(urlBase+"/dashboard"),
		chromedp.WaitVisible(chromedp.CSS(`h1`)),
	); err != nil {
		t.Fatalf("navigate: %v", err)
	}
	var first fetch.RequestID
	select {
	case first = <-held:
	case <-time.After(6 * time.Second):
		t.Fatal("the page never opened its event stream")
	}

	const themed = `[...document.querySelectorAll('style')].some(s => s.textContent.includes('--color-primary:#123456'))`
	if res := tools.SetTheme(t.Context(), protocol.SetThemeArgs{Theme: map[string]string{"primary": "#123456"}}); !res.OK {
		t.Fatalf("set_theme: %+v", res)
	}
	// Release the held stream, and every later one (the reloaded page's).
	go func() {
		id := first
		for {
			if err := chromedp.Do(ctx, chromedptest.Send(fetch.ContinueRequest, fetch.ContinueRequestParams{RequestID: id})); err != nil {
				return
			}
			select {
			case id = <-held:
			case <-ctx.Done():
				return
			}
		}
	}()
	waitJS(t, ctx, themed, "an edit made before the stream connected never reached the page")
}

// screenshotDir is where we drop captured PNGs for human review.
func screenshotDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join("testdata", "screenshots")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

func saveShot(t *testing.T, name string, buf []byte) string {
	t.Helper()
	if len(buf) < 1000 {
		t.Errorf("%s: screenshot too small (%d bytes) — likely blank", name, len(buf))
	}
	path := filepath.Join(screenshotDir(t), name+".png")
	if err := os.WriteFile(path, buf, 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	return path
}

// (1) Empty state on host renders the current framework floating panel and
// its server-rendered quick-start tray.
func TestVisual_HostEmptyState(t *testing.T) {
	t.Parallel()
	urlBase, _ := startKiln(t)
	ctx := chromedptest.Context(t)

	if err := chromedp.Do(ctx,
		chromedp.EmulateViewport(1280, 800),
		chromedp.Navigate(urlBase+"/"),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-panel.kiln-open`)),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-quickstart`)),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-input`)),
	); err != nil {
		t.Fatalf("navigate: %v", err)
	}
	// The landing is themed by app.css tokens; capture it in both schemes.
	for _, scheme := range axetest.Schemes {
		var shot []byte
		if err := chromedp.Do(ctx,
			axetest.Prepare(scheme),
			chromedp.Sleep(300*time.Millisecond),
			chromedptest.Into(&shot, chromedp.FullScreenshot(90)),
		); err != nil {
			t.Fatalf("capture %s: %v", scheme, err)
		}
		path := saveShot(t, "01_host_empty_"+scheme, shot)
		t.Logf("saved: %s", path)
	}
}

// (2) Agent-turn state is visibly delivered by the current SSE signal path.
func TestVisual_StatusFeedbackDuringTurn(t *testing.T) {
	urlBase, l, _ := startKilnExt(t)
	ctx := chromedptest.Context(t)

	if err := chromedp.Do(ctx,
		chromedp.EmulateViewport(1280, 800),
		chromedp.Navigate(urlBase+"/"),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-panel-head`)),
	); err != nil {
		t.Fatalf("setup: %v", err)
	}
	waitForPanelPoll(t, ctx)
	testInFlight.Store(true)
	l.Notify("agent_turn_started", "omp")

	var statusVisibleText string
	var shotPending []byte
	if err := chromedp.Do(ctx,
		chromedp.WaitVisible(chromedp.CSS(`.kiln-msg-thinking`)),
		chromedptest.Into(&statusVisibleText, chromedp.Text(chromedp.CSS(`.kiln-msg-thinking`))),
		chromedptest.Into(&shotPending, chromedp.FullScreenshot(90)),
	); err != nil {
		t.Fatalf("pending: %v", err)
	}
	saveShot(t, "02_status_pending", shotPending)
	if !strings.Contains(statusVisibleText, "thinking") {
		t.Errorf("expected thinking status, got %q", statusVisibleText)
	}

	testInFlight.Store(false)
	l.Notify("agent_turn_ended", "omp")
	deadline := time.Now().Add(3 * time.Second)
	present := true
	for time.Now().Before(deadline) {
		_ = chromedp.Do(ctx, chromedptest.EvalInto(`!!document.querySelector('.kiln-msg-thinking')`, &present))
		if !present {
			break
		}
		time.Sleep(60 * time.Millisecond)
	}
	if present {
		t.Error("thinking status remained after agent_turn_ended")
	}
	var shotOK []byte
	if err := chromedp.Do(ctx, chromedptest.Into(&shotOK, chromedp.FullScreenshot(90))); err != nil {
		t.Fatal(err)
	}
	saveShot(t, "03_status_after_send", shotOK)
}

// (3) After SSE delivers a world_edit, the system row is visibly stacked
// in the chat log alongside the user message.
func TestVisual_WorldEditSystemRow(t *testing.T) {
	t.Parallel()
	urlBase, tools := startKiln(t)
	ctx := chromedptest.Context(t)

	if err := chromedp.Do(ctx,
		chromedp.EmulateViewport(1280, 800),
		chromedp.Navigate(urlBase+"/"),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-widget`)),
	); err != nil {
		t.Fatal(err)
	}
	waitForPanelPoll(t, ctx)

	// Type a user message to seat the panel.
	if err := chromedp.Do(ctx,
		chromedp.SendKeys(`.kiln-input`, "build me a posts entity"),
		chromedp.Click(chromedp.CSS(`.kiln-send`)),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-msg-user`)),
	); err != nil {
		t.Fatal(err)
	}

	// External agent makes a change.
	if r := tools.AddEntity(t.Context(), protocol.AddEntityArgs{Entity: &world.Entity{
		Name:   "posts",
		Fields: []world.Field{{Name: "title", Type: "string", Required: true}},
	}}); !r.OK {
		t.Fatal(r)
	}

	var shot []byte
	if err := chromedp.Do(ctx,
		chromedp.WaitVisible(chromedp.CSS(`.kiln-msg-tool`)),
		chromedptest.Into(&shot, chromedp.FullScreenshot(90)),
	); err != nil {
		t.Fatal(err)
	}
	saveShot(t, "04_world_edit_system_row", shot)

	// Assert two distinct rows: user + tool.
	var rowCount int
	if err := chromedp.Do(ctx,
		chromedptest.EvalInto(`document.querySelectorAll('.kiln-msg').length`, &rowCount),
	); err != nil {
		t.Fatal(err)
	}
	if rowCount < 2 {
		t.Errorf("expected at least 2 rows in log, got %d", rowCount)
	}
}

// (4) Multiple rapid edits stack as a visible feed of system rows.
func TestVisual_RapidEditsAccumulate(t *testing.T) {
	t.Parallel()
	urlBase, tools := startKiln(t)
	ctx := chromedptest.Context(t)

	if err := chromedp.Do(ctx,
		chromedp.EmulateViewport(1280, 800),
		chromedp.Navigate(urlBase+"/"),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-widget`)),
	); err != nil {
		t.Fatal(err)
	}
	waitForPanelPoll(t, ctx)

	// Fire 5 add_entity calls quickly.
	for i, name := range []string{"posts", "users", "comments", "tags", "drafts"} {
		r := tools.AddEntity(t.Context(), protocol.AddEntityArgs{Entity: &world.Entity{
			Name:   name,
			Fields: []world.Field{{Name: "x", Type: "string"}},
		}})
		if !r.OK {
			t.Fatalf("add_entity %d (%s): %+v", i, name, r)
		}
	}

	// Wait for at least 5 tool rows to land via SSE.
	deadline := time.Now().Add(5 * time.Second) // 2s±10% poll cadence needs headroom
	for time.Now().Before(deadline) {
		var n int
		if err := chromedp.Do(ctx,
			chromedptest.EvalInto(`document.querySelectorAll('.kiln-msg-tool').length`, &n),
		); err == nil && n >= 5 {
			break
		}
		time.Sleep(80 * time.Millisecond)
	}

	var shot []byte
	if err := chromedp.Do(ctx, chromedptest.Into(&shot, chromedp.FullScreenshot(90))); err != nil {
		t.Fatal(err)
	}
	saveShot(t, "05_rapid_edits_accumulated", shot)

	var n int
	if err := chromedp.Do(ctx,
		chromedptest.EvalInto(`document.querySelectorAll('.kiln-msg-tool').length`, &n),
	); err != nil {
		t.Fatal(err)
	}
	if n < 5 {
		t.Errorf("expected ≥5 system rows after 5 add_entity, got %d", n)
	}
}

// (5) THE CRITICAL ONE: user is sitting on a page, the agent updates
// it, a cache-bypass SPA navigation swaps in the new content without a
// document reload.
// This is the "live build" claim.
func TestVisual_LivePageHotReload(t *testing.T) {
	t.Parallel()
	urlBase, tools := startKiln(t)
	ctx := chromedptest.Context(t)

	// Initial: page with heading "Version One"
	addHeadingPage(t, tools, "/draft", "Draft", "Version One", "first cut")

	// Navigate user to the page.
	var bodyV1 string
	var shotV1 []byte
	if err := chromedp.Do(ctx,
		chromedp.EmulateViewport(1280, 800),
		chromedp.Navigate(urlBase+"/draft"),
		chromedp.WaitVisible(chromedp.CSS(`h1`)),
		chromedptest.Into(&bodyV1, chromedp.Text(chromedp.CSS(`body`))),
		chromedptest.Into(&shotV1, chromedp.FullScreenshot(90)),
	); err != nil {
		t.Fatalf("navigate v1: %v", err)
	}
	saveShot(t, "06_live_v1_before", shotV1)
	if !strings.Contains(bodyV1, "Version One") {
		t.Fatalf("v1 body wrong: %q", bodyV1)
	}
	waitForPanelPoll(t, ctx)
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](`window.__kilnDocumentSentinel = "same-document"`),
	); err != nil {
		t.Fatalf("install document sentinel: %v", err)
	}

	// Agent rewrites the page in place: propose+approve a plan, delete, then add.
	if r := tools.ProposePlan(t.Context(), protocol.ProposePlanArgs{
		PlanID:  "rewrite-draft",
		Steps:   []string{"replace /draft with v2"},
		Targets: []journal.PlanTarget{{Op: "delete_page", Name: "/draft"}},
	}); !r.OK {
		t.Fatal(r)
	}
	if r := tools.ApprovePlan(t.Context(), protocol.ApprovePlanArgs{PlanID: "rewrite-draft"}); !r.OK {
		t.Fatal(r)
	}
	if r := tools.DeletePage(t.Context(), protocol.DeletePageArgs{Path: "/draft", PlanID: "rewrite-draft"}); !r.OK {
		t.Fatal(r)
	}
	addHeadingPage(t, tools, "/draft", "Draft", "Version Two", "agent rewrote me hot")

	// Browser should refresh through the GoFastr SPA runtime after the SSE edit.
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		var body string
		if err := chromedp.Do(ctx,
			chromedptest.Into(&body, chromedp.Text(chromedp.CSS(`body`))),
		); err == nil && strings.Contains(body, "Version Two") {
			break
		}
		time.Sleep(150 * time.Millisecond)
	}

	var bodyV2 string
	var shotV2 []byte
	var sentinel string
	if err := chromedp.Do(ctx,
		chromedp.WaitVisible(chromedp.CSS(`h1`)),
		chromedptest.Into(&bodyV2, chromedp.Text(chromedp.CSS(`body`))),
		chromedptest.EvalInto(`window.__kilnDocumentSentinel || ""`, &sentinel),
		chromedptest.Into(&shotV2, chromedp.FullScreenshot(90)),
	); err != nil {
		t.Fatalf("post-refresh: %v", err)
	}
	saveShot(t, "07_live_v2_after_hot_reload", shotV2)

	if !strings.Contains(bodyV2, "Version Two") {
		t.Fatalf("HOT-RELOAD FAILED: still seeing v1 content after agent rewrote /draft. body=%q", bodyV2)
	}
	if !strings.Contains(bodyV2, "agent rewrote me hot") {
		t.Errorf("body missing new paragraph: %q", bodyV2)
	}
	if sentinel != "same-document" {
		t.Errorf("hot refresh replaced the browser document; want SPA navigation sentinel, got %q", sentinel)
	}
}

// (6) Verify the widget chrome itself rendered (translucent panel,
// FAB hidden when open, gradient background).
func TestVisual_PanelChromeStyling(t *testing.T) {
	t.Parallel()
	urlBase, _ := startKiln(t)
	ctx := chromedptest.Context(t)

	var panelOpen bool
	if err := chromedp.Do(ctx,
		chromedp.EmulateViewport(1280, 800),
		chromedp.Navigate(urlBase+"/"),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-widget`)),
		// Panel always opens immediately under the new framework, the
		// legacy FAB-toggle no longer exists. Just confirm the panel is
		// rendered with the expected open state.
		chromedptest.EvalInto(`document.querySelector(".kiln-panel").classList.contains("kiln-open")`, &panelOpen),
	); err != nil {
		t.Fatal(err)
	}
	if !panelOpen {
		t.Error("panel should be open on host (always-open in new framework)")
	}

	var shot []byte
	if err := chromedp.Do(ctx, chromedptest.Into(&shot, chromedp.FullScreenshot(90))); err != nil {
		t.Fatal(err)
	}
	saveShot(t, "08_panel_styling", shot)
}

func waitForPanelPoll(t *testing.T, ctx context.Context) {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		var ready bool
		if err := chromedp.Do(ctx, chromedptest.EvalInto(`!!(window.__gofastr && window.__gofastr.pollStatus && window.__gofastr.pollStatus.ticks > 0)`, &ready)); err == nil && ready {
			return
		}
		time.Sleep(80 * time.Millisecond)
	}
	t.Fatal("panel poll did not tick within 8s")
}

// Deleting a page the user is viewing must degrade to the Kiln host fallback,
// not a blank document: the SSE-triggered SPA refresh extracts <main> from the
// fallback response, so host.html must carry one.
func TestVisual_DeletePageShowsFallback(t *testing.T) {
	t.Parallel()
	urlBase, tools := startKiln(t)
	ctx := chromedptest.Context(t)

	add := tools.AddPage(t.Context(), protocol.AddPageArgs{Page: &world.Page{
		Path:  "/doomed",
		Title: "Doomed",
		Tree: world.Node{Kind: "div", Children: []world.Node{
			{Kind: "heading", Props: map[string]any{"level": float64(1), "text": "Short lived"}},
		}},
	}})
	if !add.OK {
		t.Fatal(add)
	}

	var body string
	if err := chromedp.Do(ctx,
		chromedp.EmulateViewport(1280, 800),
		chromedp.Navigate(urlBase+"/doomed"),
		chromedp.WaitVisible(chromedp.CSS(`h1`)),
		chromedptest.Into(&body, chromedp.Text(chromedp.CSS(`body`))),
	); err != nil {
		t.Fatalf("navigate: %v", err)
	}
	if !strings.Contains(body, "Short lived") {
		t.Fatalf("page body wrong before delete: %q", body)
	}
	waitForPanelPoll(t, ctx)

	if r := tools.ProposePlan(t.Context(), protocol.ProposePlanArgs{
		PlanID:  "kill-doomed",
		Steps:   []string{"remove /doomed"},
		Targets: []journal.PlanTarget{{Op: "delete_page", Name: "/doomed"}},
	}); !r.OK {
		t.Fatal(r)
	}
	if r := tools.ApprovePlan(t.Context(), protocol.ApprovePlanArgs{PlanID: "kill-doomed"}); !r.OK {
		t.Fatal(r)
	}
	if r := tools.DeletePage(t.Context(), protocol.DeletePageArgs{Path: "/doomed", PlanID: "kill-doomed"}); !r.OK {
		t.Fatal(r)
	}

	// The SSE edit forces an SPA refresh of /doomed, which now serves the
	// host fallback. The swapped-in content must not be blank.
	deadline := time.Now().Add(8 * time.Second)
	var after string
	for time.Now().Before(deadline) {
		if err := chromedp.Do(ctx,
			chromedptest.Into(&after, chromedp.Text(chromedp.CSS(`body`))),
		); err == nil && !strings.Contains(after, "Short lived") {
			break
		}
		time.Sleep(150 * time.Millisecond)
	}
	if strings.Contains(after, "Short lived") {
		t.Fatalf("refresh never happened; still showing deleted page: %q", after)
	}
	if !strings.Contains(after, "Talk to it") {
		t.Fatalf("EMPTY MAIN: host fallback content did not arrive after delete_page (host.html needs a <main> for the SPA swap): %q", after)
	}
}
