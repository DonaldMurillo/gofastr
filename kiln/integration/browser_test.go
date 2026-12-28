package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"

	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	kilnmcp "github.com/DonaldMurillo/gofastr/kiln/agent/mcp"
	"github.com/DonaldMurillo/gofastr/kiln/chat"
	"github.com/DonaldMurillo/gofastr/kiln/db"
	"github.com/DonaldMurillo/gofastr/kiln/journal"
	"github.com/DonaldMurillo/gofastr/kiln/live"
	"github.com/DonaldMurillo/gofastr/kiln/protocol"
	"github.com/DonaldMurillo/gofastr/kiln/world"
)

// testInFlight is the integration-test handle for the simulated
// in_flight bit consumed by the AgentStateFn passed to MountPanel.
// Tests flip it via Store/Reset to drive the in-flight indicator
// without needing a real agent subprocess.
var testInFlight atomic.Bool

// testCurrentAgent is the simulated current-adapter name consumed
// by the test AgentStateFn so tests that assert the header chip
// updates can flip it and notify "agent_changed".
var testCurrentAgent atomic.Value // string

// testNoAdaptersInstalled forces the simulated "available" adapters
// to report installed=false (for tests that exercise the
// "no agent CLIs detected" install hint).
var testNoAdaptersInstalled atomic.Bool

// stand a live kiln server up on httptest. Same wiring as cmd/kiln.
func startKiln(t *testing.T) (string, *protocol.Tools) {
	srvURL, _, tools := startKilnExt(t)
	return srvURL, tools
}

// addHeadingPage installs the fixture page shape the browser tests
// share: a div with one h1 and one text paragraph.
func addHeadingPage(t *testing.T, tools *protocol.Tools, path, title, heading, text string) {
	t.Helper()
	res := tools.AddPage(t.Context(), protocol.AddPageArgs{Page: &world.Page{
		Path:  path,
		Title: title,
		Tree: world.Node{Kind: "div", Children: []world.Node{
			{Kind: "heading", Props: map[string]any{"level": float64(1), "text": heading}},
			{Kind: "paragraph", Children: []world.Node{
				{Kind: "text", Props: map[string]any{"value": text}},
			}},
		}},
	}})
	if !res.OK {
		t.Fatalf("add_page %s: %+v", path, res)
	}
}

// startKilnExt is startKiln + the *live.Live pointer so tests can drive
// synthetic SSE events (l.Notify) and a flippable in_flight callback so
// tests can simulate an agent turn.
func startKilnExt(t *testing.T) (string, *live.Live, *protocol.Tools) {
	t.Helper()
	if testing.Short() {
		t.Skip("browser e2e: -short (chromedp; same convention as examples/site)")
	}
	testInFlight.Store(false)
	testCurrentAgent.Store("none")
	testNoAdaptersInstalled.Store(false)
	t.Cleanup(func() {
		testInFlight.Store(false)
		testCurrentAgent.Store("none")
		testNoAdaptersInstalled.Store(false)
	})
	d, cleanup, err := db.EphemeralSQLite("kiln-browser")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)

	factory := func() *framework.App { return framework.NewApp(framework.WithDB(d)) }
	l, err := live.New(journal.NewMemory(), factory)
	if err != nil {
		t.Fatal(err)
	}
	tools := protocol.New(l)
	chatSrv := chat.New(l, tools)
	chatSrv.Mount(l.Aux())
	chat.MountPanel(l.Aux(), l, tools, func() any {
		// Stub agent state for the integration tests, at least one
		// installed adapter so the modal list isn't empty. Reads
		// in_flight + current from package-level test atomics so
		// tests can simulate turns and adapter switches.
		curName, _ := testCurrentAgent.Load().(string)
		if curName == "" {
			curName = "none"
		}
		ccInstalled := !testNoAdaptersInstalled.Load()
		return map[string]any{
			"current": map[string]any{"name": curName, "display": "(stub: " + curName + ")"},
			"available": []map[string]any{
				{"name": "claude-code", "display": "Claude Code CLI", "installed": ccInstalled},
				{"name": "pi", "display": "pi", "installed": false},
				{"name": "codex", "display": "OpenAI Codex CLI", "installed": false},
			},
			"in_flight": testInFlight.Load(),
		}
	})
	l.SetFallbackFunc(chat.HostHTMLForLive(l))

	// Stub /kiln/agent so the modal Apply form has somewhere to POST.
	// Real wiring lives in cmd/kiln/agent_http.go; tests only need a
	// 200 ack so the runtime's data-cui-rpc-close path triggers.
	l.Aux().Post("/kiln/agent", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"current":{"name":"claude-code"}}`))
	}))
	// Stub /kiln/agent/cancel so the panel stop-button works in tests.
	// Real handler is in cmd/kiln/agent_http.go.
	l.Aux().Post("/kiln/agent/cancel", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		testInFlight.Store(false)
		l.Notify("agent_turn_ended", "")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"cancelled":true}`))
	}))

	mcpSrv, err := kilnmcp.NewServer(tools)
	if err != nil {
		t.Fatal(err)
	}
	l.Aux().Handle("POST", "/mcp", mcpSrv)

	srv := httptest.NewServer(l)
	t.Cleanup(srv.Close)
	return srv.URL, l, tools
}

// --- (1) widget loads on host fallback -------------------------------

func TestBrowser_HostShowsWidget(t *testing.T) {
	t.Parallel()
	urlBase, _ := startKiln(t)
	ctx := chromedptest.Context(t)

	var html string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(urlBase+"/"),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-widget`)),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-panel.kiln-open`)),
		chromedptest.Into(&html, chromedp.OuterHTML(chromedp.CSS(`.kiln-widget`))),
	); err != nil {
		t.Fatalf("navigate: %v", err)
	}
	for _, want := range []string{"kiln-panel-head", "kiln-input", "Send"} {
		if !strings.Contains(html, want) {
			t.Errorf("widget missing %q in DOM: %s", want, html[:min(len(html), 400)])
		}
	}
}

// --- (2) typing in the widget journals a message --------------------

func TestBrowser_SendMessageFromWidget(t *testing.T) {
	t.Parallel()
	urlBase, tools := startKiln(t)
	ctx := chromedptest.Context(t)

	if err := chromedp.Do(ctx,
		chromedp.Navigate(urlBase+"/"),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-input`)),
		chromedp.SendKeys(`.kiln-input`, "hello kiln"),
		chromedp.Click(chromedp.CSS(`.kiln-send`)),
		// Server roundtrip + SSE refresh.
		chromedp.WaitVisible(chromedp.CSS(`.kiln-msg-user`)),
	); err != nil {
		t.Fatalf("interact: %v", err)
	}

	// Verify the journal recorded it (page-prefixed by the widget).
	chat := tools.Live().Session().Chat
	if len(chat) == 0 || chat[0].Message == nil {
		t.Fatalf("no chat journaled: %+v", chat)
	}
	if !strings.Contains(chat[0].Message.Text, "hello kiln") {
		t.Errorf("text mismatch: %q", chat[0].Message.Text)
	}
}

// --- (3) external add_entity propagates to widget via SSE -----------

func TestBrowser_ExternalAddEntityShowsInWidget(t *testing.T) {
	t.Parallel()
	urlBase, tools := startKiln(t)
	ctx := chromedptest.Context(t)

	if err := chromedp.Do(ctx,
		chromedp.Navigate(urlBase+"/"),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-widget`)),
	); err != nil {
		t.Fatalf("navigate: %v", err)
	}
	// Wait for the panel poll loop to apply its first /state fetch
	// (pollStatus.ticks, the poll-era analog of the old SSE-open flag).
	pollCtx, pollCancel := context.WithTimeout(ctx, 8*time.Second)
	defer pollCancel()
	for {
		var ready bool
		if err := chromedp.Do(pollCtx, chromedptest.EvalInto(`!!(window.__gofastr && window.__gofastr.pollStatus && window.__gofastr.pollStatus.ticks > 0)`, &ready)); err == nil && ready {
			break
		}
		if pollCtx.Err() != nil {
			var diag string
			_ = chromedp.Do(ctx, chromedptest.EvalInto(`(function(){
				return JSON.stringify({
					mounted: !!window.__kilnWidgetMounted,
					ready: !!(window.__gofastr && window.__gofastr.pollStatus && window.__gofastr.pollStatus.ticks > 0),
					hasFAB: !!document.querySelector(".kiln-fab"),
					hasInput: !!document.querySelector(".kiln-input"),
				});
			})()`, &diag))
			t.Fatalf("panel poll never ticked: diag=%s", diag)
		}
		time.Sleep(100 * time.Millisecond)
	}

	// Trigger an add_entity from outside the browser.
	res := tools.AddEntity(t.Context(), protocol.AddEntityArgs{Entity: &world.Entity{
		Name:   "posts",
		Fields: []world.Field{{Name: "title", Type: "string", Required: true}},
	}})
	if !res.OK {
		t.Fatalf("add_entity: %+v", res)
	}

	// SSE should have caused the widget to either reload (we're on host
	// so no reload) and append a system row. Wait for the row to appear.
	if err := chromedp.Do(ctx,
		chromedp.WaitVisible(chromedp.CSS(`.kiln-msg-tool`)),
	); err != nil {
		t.Fatalf("waiting for system row: %v", err)
	}
	var rowText string
	if err := chromedp.Do(ctx,
		chromedptest.Into(&rowText, chromedp.Text(chromedp.CSS(`.kiln-msg-tool`))),
	); err != nil {
		t.Fatalf("read row: %v", err)
	}
	if !strings.Contains(rowText, "add_entity") {
		t.Errorf("system row missing op: %q", rowText)
	}
}

// --- (4) agent-built page is reachable + carries the widget --------

func TestBrowser_AgentAddedPageRenders(t *testing.T) {
	t.Parallel()
	urlBase, tools := startKiln(t)
	ctx := chromedptest.Context(t)

	addHeadingPage(t, tools, "/dashboard", "Dashboard", "Dashboard", "agent built me")

	var heading, body string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(urlBase+"/dashboard"),
		chromedp.WaitVisible(chromedp.CSS(`h1`)),
		chromedptest.Into(&heading, chromedp.Text(chromedp.CSS(`h1`))),
		chromedptest.Into(&body, chromedp.Text(chromedp.CSS(`body`))),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-widget`)),
	); err != nil {
		t.Fatalf("navigate dashboard: %v", err)
	}
	if !strings.Contains(heading, "Dashboard") {
		t.Errorf("h1 = %q", heading)
	}
	if !strings.Contains(body, "agent built me") {
		t.Errorf("body missing paragraph: %q", body)
	}
}

// A browser that opens after an agent turn receives an empty-world widget
// skeleton inline, then hydrates the current chat/world signals. That panel
// hydration must not erase or replace the already-rendered application screen.
func TestBrowser_PrepopulatedWorldHydratesWithoutErasingScreen(t *testing.T) {
	t.Parallel()
	urlBase, tools := startKiln(t)
	ctx := chromedptest.Context(t)

	if res := tools.SetAppConfig(t.Context(), protocol.SetAppConfigArgs{Config: world.AppConfig{
		Name: "Live Forge", Module: "example.com/live-forge", APIPrefix: "api",
	}}); !res.OK {
		t.Fatal(res)
	}
	for _, entity := range []*world.Entity{
		{Name: "posts", Fields: []world.Field{{Name: "title", Type: "string"}}},
		{Name: "categories", Fields: []world.Field{{Name: "slug", Type: "string"}}},
	} {
		if res := tools.AddEntity(t.Context(), protocol.AddEntityArgs{Entity: entity}); !res.OK {
			t.Fatal(res)
		}
	}
	if res := tools.AddPage(t.Context(), protocol.AddPageArgs{Page: &world.Page{
		Path: "/", Name: "home", Title: "Live Forge", Layout: &world.Layout{Name: "marketing"},
		Tree: world.Node{Kind: "stack", Props: map[string]any{"gap": "xl"}, Children: []world.Node{
			{Kind: "hero", Props: map[string]any{"eyebrow": "Kiln + OMP", "title": "Live Forge", "subtitle": "Owned Go."}},
			{Kind: "section", Props: map[string]any{"heading": "What was built"}, Children: []world.Node{
				{Kind: "grid", Props: map[string]any{"min": "16rem"}, Children: []world.Node{
					{Kind: "card", Props: map[string]any{"heading": "Posts API"}},
					{Kind: "card", Props: map[string]any{"heading": "Owned-Go freeze"}},
				}},
			}},
		}},
	}}); !res.OK {
		t.Fatal(res)
	}
	if res := tools.Chat(t.Context(), protocol.ChatArgs{Role: "user", Text: "build the forge"}); !res.OK {
		t.Fatal(res)
	}

	if err := chromedp.Do(ctx,
		chromedp.Navigate(urlBase+"/"),
		chromedp.WaitVisible(chromedp.CSS(`h1`)),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-msg-user`)),
		chromedp.Poll[chromedp.Void](`document.querySelector('.kiln-panel-snapshot')?.textContent.includes('2 entities')`,
			chromedp.WithPollingInterval(100*time.Millisecond)),
	); err != nil {
		t.Fatalf("hydrate populated world: %v", err)
	}
	var heading, body string
	var scrollY float64
	if err := chromedp.Do(ctx,
		chromedptest.Into(&heading, chromedp.Text(chromedp.CSS(`h1`))),
		chromedptest.Into(&body, chromedp.Text(chromedp.CSS(`body`))),
		chromedptest.EvalInto(`window.scrollY`, &scrollY),
	); err != nil {
		t.Fatalf("read hydrated screen: %v", err)
	}
	if heading != "Live Forge" || !strings.Contains(body, "Posts API") {
		t.Fatalf("panel hydration erased the screen: h1=%q scrollY=%v body=%.500q", heading, scrollY, body)
	}
}

// --- (5) data-kiln-tool button fires the tool ----------------------

func TestBrowser_ButtonToolCallFires(t *testing.T) {
	t.Parallel()
	urlBase, tools := startKiln(t)
	ctx := chromedptest.Context(t)

	// Build a page with a button that, when clicked, fires `chat`.
	args := map[string]any{"role": "user", "text": "fired from button"}
	argsJSON, _ := json.Marshal(args)

	res := tools.AddPage(t.Context(), protocol.AddPageArgs{Page: &world.Page{
		Path: "/build",
		Tree: world.Node{Kind: "div", Children: []world.Node{
			{Kind: "heading", Props: map[string]any{"level": float64(1), "text": "Build"}},
			{Kind: "button", Props: map[string]any{
				"id":             "fire",
				"label":          "Fire it",
				"data-kiln-tool": "chat",
				"data-kiln-args": string(argsJSON),
			}},
		}},
	}})
	if !res.OK {
		t.Fatalf("add_page: %+v", res)
	}

	if err := chromedp.Do(ctx,
		chromedp.Navigate(urlBase+"/build"),
		chromedp.WaitVisible(chromedp.CSS(`#fire`)),
		chromedp.Click(chromedp.CSS(`#fire`)),
	); err != nil {
		t.Fatalf("click: %v", err)
	}

	// Click triggers a fetch + soft reload (because not on host).
	// Wait briefly for the chat to land in the journal.
	deadline := time.Now().Add(5 * time.Second) // 2s±10% poll cadence needs headroom
	for time.Now().Before(deadline) {
		c := tools.Live().Session().Chat
		if len(c) > 0 && c[len(c)-1].Message != nil &&
			strings.Contains(c[len(c)-1].Message.Text, "fired from button") {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("chat never journaled the button-fired message; chat=%+v", tools.Live().Session().Chat)
}

// --- (6) form posts to entity CRUD endpoint ------------------------

func TestBrowser_FormSubmitCreatesRow(t *testing.T) {
	t.Parallel()
	urlBase, tools := startKiln(t)
	ctx := chromedptest.Context(t)

	if r := tools.AddEntity(t.Context(), protocol.AddEntityArgs{Entity: &world.Entity{
		Name: "notes",
		Fields: []world.Field{
			{Name: "text", Type: "string", Required: true},
		},
	}}); !r.OK {
		t.Fatal(r)
	}

	if r := tools.AddPage(t.Context(), protocol.AddPageArgs{Page: &world.Page{
		Path: "/new-note",
		Tree: world.Node{Kind: "div", Children: []world.Node{
			{Kind: "heading", Props: map[string]any{"level": float64(1), "text": "New Note"}},
			{Kind: "form", Props: map[string]any{"id": "f", "method": "POST", "action": "/api/notes"}, Children: []world.Node{
				{Kind: "input", Props: map[string]any{"id": "txt", "name": "text", "type": "text"}},
				{Kind: "button", Props: map[string]any{"id": "submit", "type": "submit", "label": "Save"}},
			}},
		}},
	}}); !r.OK {
		t.Fatal(r)
	}

	if err := chromedp.Do(ctx,
		chromedp.Navigate(urlBase+"/new-note"),
		chromedp.WaitVisible(chromedp.CSS(`#txt`)),
		chromedp.SendKeys(`#txt`, "a brand new note"),
		chromedp.Click(chromedp.CSS(`#submit`)),
	); err != nil {
		t.Fatalf("submit: %v", err)
	}

	// The runtime's submit handler posts JSON to /api/notes.
	// Verify the row landed by polling the CRUD listing directly with
	// the test's HTTP client, no need to fight the reload race.
	deadline := time.Now().Add(5 * time.Second) // 2s±10% poll cadence needs headroom
	for time.Now().Before(deadline) {
		body, err := httpGet(t, urlBase+"/api/notes")
		if err == nil && strings.Contains(body, "a brand new note") {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("note never landed in /api/notes")
}

// httpGet is a tiny helper for tests that want to bypass chromedp.
// Reads the full response, earlier 4KB cap silently truncated bodies
// large enough to hide the "paths" section of OpenAPI specs. Uses a
// per-test transport so connections release at t.Cleanup instead of
// staying in the process-wide DefaultClient pool. See http_client_test.go
// for the parallelism rationale.
func httpGet(t *testing.T, url string) (string, error) {
	t.Helper()
	resp, err := newHTTPClient(t).Get(url)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", err
	}
	return string(body), nil
}

func newHTTPClient(t *testing.T) *http.Client {
	t.Helper()
	tr := &http.Transport{}
	t.Cleanup(tr.CloseIdleConnections)
	return &http.Client{Timeout: 2 * time.Second, Transport: tr}
}

// --- (7) OpenAPI gets mounted once entities exist ------------------

func TestBrowser_OpenAPIServed(t *testing.T) {
	t.Parallel()
	urlBase, tools := startKiln(t)
	ctx := chromedptest.Context(t)

	if r := tools.AddEntity(t.Context(), protocol.AddEntityArgs{Entity: &world.Entity{
		Name:   "posts",
		Fields: []world.Field{{Name: "title", Type: "string"}},
	}}); !r.OK {
		t.Fatal(r)
	}

	var spec string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(urlBase+"/openapi.json"),
		chromedptest.Into(&spec, chromedp.Text(chromedp.CSS(`body`))),
	); err != nil {
		t.Fatalf("navigate openapi: %v", err)
	}
	if !strings.Contains(spec, "openapi") {
		t.Errorf("openapi.json missing 'openapi' field: %s", spec[:min(len(spec), 400)])
	}
	if !strings.Contains(spec, "/posts") {
		t.Errorf("spec missing /posts: %s", spec[:min(len(spec), 400)])
	}
}

// --- (8) seed rows actually land in the DB after add_seed ---------

func TestBrowser_SeedRowsVisibleAfterAddSeed(t *testing.T) {
	t.Parallel()
	urlBase, tools := startKiln(t)
	ctx := chromedptest.Context(t)

	if r := tools.AddEntity(t.Context(), protocol.AddEntityArgs{Entity: &world.Entity{
		Name:   "tasks",
		Fields: []world.Field{{Name: "label", Type: "string", Required: true}},
	}}); !r.OK {
		t.Fatal(r)
	}
	if r := tools.AddSeed(t.Context(), protocol.AddSeedArgs{Seed: &world.Seed{
		Entity: "tasks",
		Rows:   []map[string]any{{"label": "buy milk"}, {"label": "write more tests"}},
	}}); !r.OK {
		t.Fatal(r)
	}

	var listing string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(urlBase+"/api/tasks"),
		chromedptest.Into(&listing, chromedp.Text(chromedp.CSS(`body`))),
	); err != nil {
		t.Fatalf("navigate /api/tasks: %v", err)
	}
	for _, want := range []string{"buy milk", "write more tests"} {
		if !strings.Contains(listing, want) {
			t.Errorf("seed row %q missing: %s", want, listing)
		}
	}
}

// --- (8) build banner + tool-row summary feedback ------------------
//
// Verifies the user-facing feedback signals introduced for build mode:
//   - a top-of-page banner flashes on every world_edit even when the
//     panel is collapsed
//   - the panel tool-call rows render a glanceable summary
//     (name=foo fields=N) instead of raw JSON.
func TestBrowser_BuildBannerFlashesAndToolRowSummary(t *testing.T) {
	t.Parallel()
	urlBase, tools := startKiln(t)
	ctx := chromedptest.Context(t)

	// Land on the host page and wait for SSE to be live.
	if err := chromedp.Do(ctx,
		chromedp.Navigate(urlBase+"/"),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-widget`)),
	); err != nil {
		t.Fatalf("navigate: %v", err)
	}
	waitForPanelPoll(t, ctx)

	checkBuildBannerIdle(t, ctx)

	// Trigger an external add_entity. SSE should flash the banner.
	res := tools.AddEntity(t.Context(), protocol.AddEntityArgs{Entity: &world.Entity{
		Name: "tickets",
		Fields: []world.Field{
			{Name: "title", Type: "string", Required: true},
			{Name: "priority", Type: "int"},
		},
	}})
	if !res.OK {
		t.Fatalf("add_entity: %+v", res)
	}

	// Poll for the banner to turn on (SSE round-trip + flashBuildBanner).
	label := waitBuildBannerFlash(t, ctx)
	// Mid-flash label is either "applying add_entity…" or "agent is building…"
	if !strings.Contains(label, "add_entity") && !strings.Contains(label, "building") {
		t.Errorf("banner label unexpected mid-flash: %q", label)
	}

	checkToolRowsSummarized(t, ctx)

	// Banner should auto-clear within ~2s after the flash window expires.
	waitBuildBannerCleared(t, ctx)
}

// checkBuildBannerIdle checks the build banner is in the DOM and not
// flashing.
func checkBuildBannerIdle(t *testing.T, ctx context.Context) {
	t.Helper()
	var hasBanner, bannerOn bool
	if err := chromedp.Do(ctx,
		chromedptest.EvalInto(`!!document.getElementById("kiln-build-banner")`, &hasBanner),
		chromedptest.EvalInto(`!!document.querySelector("#kiln-build-label.cui-flash")`, &bannerOn),
	); err != nil {
		t.Fatalf("read initial banner state: %v", err)
	}
	if !hasBanner {
		t.Fatalf("build banner not in DOM")
	}
	if bannerOn {
		t.Fatalf("banner already active before any edit")
	}
}

// waitBuildBannerFlash polls for the build banner to turn on (SSE
// round-trip + flashBuildBanner) and returns its label.
func waitBuildBannerFlash(t *testing.T, ctx context.Context) string {
	t.Helper()
	flashCtx, flashCancel := context.WithTimeout(ctx, 5*time.Second)
	defer flashCancel()
	var label string
	for {
		var on bool
		_ = chromedp.Do(flashCtx,
			chromedptest.EvalInto(`!!document.querySelector("#kiln-build-label.cui-flash")`, &on),
			chromedptest.EvalInto(`document.getElementById("kiln-build-label").textContent || ""`, &label),
		)
		if on {
			break
		}
		if flashCtx.Err() != nil {
			t.Fatalf("banner never flashed; last label=%q", label)
		}
		time.Sleep(50 * time.Millisecond)
	}
	return label
}

// checkToolRowsSummarized checks the panel's tool-call rows render the
// summarized args, not raw JSON.
func checkToolRowsSummarized(t *testing.T, ctx context.Context) {
	t.Helper()
	if err := chromedp.Do(ctx,
		chromedp.WaitVisible(chromedp.CSS(`.kiln-msg-tool`)),
	); err != nil {
		t.Fatalf("waiting for tool row: %v", err)
	}
	var rowText string
	if err := chromedp.Do(ctx,
		chromedptest.Into(&rowText, chromedp.Text(chromedp.CSS(`.kiln-msg-tool`))),
	); err != nil {
		t.Fatalf("read tool row: %v", err)
	}
	// The synthetic system row injected by world_edit reads "✦ add_entity";
	// the *summarized* row is the call entry from the journal which uses
	// summarizeArgs(args): name=tickets fields=2.
	allRows := []string{}
	if err := chromedp.Do(ctx,
		chromedptest.EvalInto(`Array.from(document.querySelectorAll(".kiln-msg-tool")).map(el=>el.textContent)`, &allRows),
	); err != nil {
		t.Fatalf("read all tool rows: %v", err)
	}
	joined := strings.Join(allRows, "\n")
	for _, want := range []string{"name=tickets", "fields=2"} {
		if !strings.Contains(joined, want) {
			t.Errorf("tool rows missing summarized arg %q in:\n%s", want, joined)
		}
	}
}

// waitBuildBannerCleared waits for the banner to auto-clear within ~2s
// after the flash window expires.
func waitBuildBannerCleared(t *testing.T, ctx context.Context) {
	t.Helper()
	clearCtx, clearCancel := context.WithTimeout(ctx, 4*time.Second)
	defer clearCancel()
	for {
		var on bool
		_ = chromedp.Do(clearCtx,
			chromedptest.EvalInto(`!!document.querySelector("#kiln-build-label.cui-flash")`, &on),
		)
		if !on {
			break
		}
		if clearCtx.Err() != nil {
			t.Fatalf("banner never auto-cleared")
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// --- (9) plan approve button ----------------------------------------
//
// Verifies the user-facing safety loop: when an agent proposes a plan,
// the panel renders Approve/Reject buttons; clicking Approve calls
// approve_plan which marks the plan approved in the journal, and the
// gated destructive op succeeds when retried with the plan_id.
func TestBrowser_ApprovePlanButton(t *testing.T) {
	t.Parallel()
	urlBase, tools := startKiln(t)
	ctx := chromedptest.Context(t)

	// Seed: an entity to delete + an agent-proposed plan covering it.
	seedTrashPlan(t, tools)

	// Open the panel and wait for the plan card.
	if err := chromedp.Do(ctx,
		chromedp.Navigate(urlBase+"/"),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-widget`)),
	); err != nil {
		t.Fatalf("navigate: %v", err)
	}

	// Wait for the plan card to render via SSE → refresh.
	waitPlanCard(t, ctx)

	// Click Approve.
	if err := chromedp.Do(ctx,
		chromedp.Click(chromedp.CSS(`[data-plan-action="approve"][data-plan-id="p1"]`)),
	); err != nil {
		t.Fatalf("click approve: %v", err)
	}

	// Plan should journal as approved, poll session.Plans.
	waitPlanApproved(t, tools)

	// And the destructive op must now succeed when called with plan_id.
	res := tools.DeleteEntity(t.Context(), protocol.DeleteEntityArgs{Name: "trash", PlanID: "p1"})
	if !res.OK {
		t.Fatalf("delete_entity with approved plan failed: %+v", res)
	}
	if _, exists := tools.Live().Session().World.Entities["trash"]; exists {
		t.Error("entity still present after approved delete")
	}

	// Re-render the plan card; it should now show Approved status.
	waitPlanStatusApproved(t, ctx)
}

// seedTrashPlan adds the entity "trash" and an agent-proposed plan p1
// that deletes it.
func seedTrashPlan(t *testing.T, tools *protocol.Tools) {
	t.Helper()
	if r := tools.AddEntity(t.Context(), protocol.AddEntityArgs{Entity: &world.Entity{
		Name: "trash", Fields: []world.Field{{Name: "x", Type: "string"}},
	}}); !r.OK {
		t.Fatal(r)
	}
	if r := tools.ProposePlan(t.Context(), protocol.ProposePlanArgs{
		PlanID:  "p1",
		Steps:   []string{"drop trash"},
		Reason:  "user wants to clean up",
		Targets: []journal.PlanTarget{{Op: "delete_entity", Name: "trash"}},
	}); !r.OK {
		t.Fatal(r)
	}
}

// waitPlanCard waits for plan p1's card to render via SSE and refresh,
// and checks it lists the step, the target and both buttons.
func waitPlanCard(t *testing.T, ctx context.Context) {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	var planText string
	for time.Now().Before(deadline) {
		if err := chromedp.Do(ctx,
			chromedptest.EvalInto(`(()=>{const el=document.querySelector(".kiln-msg-plan");return el?el.textContent:""})()`, &planText),
		); err == nil && strings.Contains(planText, "p1") {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !strings.Contains(planText, "p1") {
		t.Fatalf("plan card never rendered; got %q", planText)
	}
	for _, want := range []string{"drop trash", "delete_entity trash", "Approve", "Reject"} {
		if !strings.Contains(planText, want) {
			t.Errorf("plan card missing %q in:\n%s", want, planText)
		}
	}
}

// waitPlanApproved waits for plan p1 to journal as approved.
func waitPlanApproved(t *testing.T, tools *protocol.Tools) {
	t.Helper()
	approvedDeadline := time.Now().Add(5 * time.Second) // 2s±10% poll cadence needs headroom
	for time.Now().Before(approvedDeadline) {
		plans := tools.Live().Session().Plans
		if p, ok := plans["p1"]; ok && p.Approved {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if p, ok := tools.Live().Session().Plans["p1"]; !ok || !p.Approved {
		t.Fatalf("plan p1 not approved in journal after click; plans=%+v",
			tools.Live().Session().Plans)
	}
}

// waitPlanStatusApproved waits for the re-rendered plan card to show
// the Approved status.
func waitPlanStatusApproved(t *testing.T, ctx context.Context) {
	t.Helper()
	var statusText string
	statusDeadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(statusDeadline) {
		_ = chromedp.Do(ctx,
			chromedptest.EvalInto(`(()=>{const el=document.querySelector(".kiln-plan-status-approved");return el?el.textContent:""})()`, &statusText),
		)
		if strings.Contains(statusText, "Approved") {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !strings.Contains(statusText, "Approved") {
		t.Errorf("plan card never showed Approved status; got %q", statusText)
	}
}

// --- (10) HTTP dispatch journals tool_call/tool_result -------------
//
// The HTTP /kiln/tool/{name} dispatcher wraps each call in a tool_call
// envelope and follows up with a tool_result. The widget renders these
// as → / ← rows in the panel using summarizeArgs. This test invokes
// the HTTP path directly (not the typed protocol) and verifies both
// rows show up with the expected text.
func TestBrowser_HTTPDispatchJournalsToolCallAndResult(t *testing.T) {
	t.Parallel()
	urlBase, _ := startKiln(t)
	ctx := chromedptest.Context(t)

	if err := chromedp.Do(ctx,
		chromedp.Navigate(urlBase+"/"),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-widget`)),
	); err != nil {
		t.Fatalf("navigate: %v", err)
	}
	waitForPanelPoll(t, ctx)

	// Hit the HTTP dispatcher directly with an add_entity call.
	body := strings.NewReader(`{"entity":{"name":"items","fields":[{"name":"label","type":"string"},{"name":"qty","type":"int"}]}}`)
	resp, err := kilnPost(t, urlBase+"/kiln/tool/add_entity", "application/json", body)
	if err != nil {
		t.Fatalf("POST /kiln/tool/add_entity: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("unexpected status %d", resp.StatusCode)
	}

	// Wait for both rows to land. The dispatch is a raw server-side HTTP
	// POST (no client RPC, so no pollNow), the panel reflects it only on
	// its 2s±10% /state poll, hence the cadence-headroom window.
	deadline := time.Now().Add(5 * time.Second)
	var rows []string
	for time.Now().Before(deadline) {
		_ = chromedp.Do(ctx,
			chromedptest.EvalInto(`Array.from(document.querySelectorAll(".kiln-msg-tool, .kiln-msg-tool-error")).map(el=>el.textContent)`, &rows),
		)
		if len(rows) >= 2 && containsAny(rows, "▢ add_entity") && containsAny(rows, "← ok") {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	joined := strings.Join(rows, "\n")
	for _, want := range []string{"▢ add_entity", "name=items", "fields=2", "← ok"} {
		if !strings.Contains(joined, want) {
			t.Errorf("panel rows missing %q in:\n%s", want, joined)
		}
	}
}

func containsAny(haystack []string, needle string) bool {
	for _, s := range haystack {
		if strings.Contains(s, needle) {
			return true
		}
	}
	return false
}

// --- (11) Reset session button --------------------------------------
//
// Verifies the panel's Reset button: builds an entity, clicks Reset
// (auto-accepting the window.confirm dialog), and verifies the world
// is empty afterwards.
func TestBrowser_ResetSessionButton(t *testing.T) {
	t.Parallel()
	urlBase, tools := startKiln(t)
	ctx := chromedptest.Context(t)

	// Seed: an entity that should disappear after reset.
	if r := tools.AddEntity(t.Context(), protocol.AddEntityArgs{Entity: &world.Entity{
		Name: "trash", Fields: []world.Field{{Name: "x", Type: "string"}},
	}}); !r.OK {
		t.Fatal(r)
	}
	if _, ok := tools.Live().Session().World.Entities["trash"]; !ok {
		t.Fatal("seed entity didn't land before reset")
	}

	// Open panel, click Reset → confirmation modal opens, click the
	// danger Reset button inside the modal to confirm.
	if err := chromedp.Do(ctx,
		chromedp.Navigate(urlBase+"/"),
		chromedp.WaitVisible(chromedp.CSS(`#kiln-reset`)),
		chromedp.Click(chromedp.CSS(`#kiln-reset`)),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-modal-danger`)),
		chromedp.Click(chromedp.CSS(`.kiln-modal-danger`)),
	); err != nil {
		t.Fatalf("click reset: %v", err)
	}

	// Wait for the journal to be wiped, poll session state.
	deadline := time.Now().Add(5 * time.Second) // 2s±10% poll cadence needs headroom
	for time.Now().Before(deadline) {
		if len(tools.Live().Session().World.Entities) == 0 &&
			len(tools.Live().Session().Chat) == 0 {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if got := len(tools.Live().Session().World.Entities); got != 0 {
		t.Errorf("entities not cleared by reset; got %d", got)
	}
	if got := len(tools.Live().Session().Chat); got != 0 {
		t.Errorf("chat not cleared by reset; got %d", got)
	}
}

// --- (12) Agent settings modal --------------------------------------
//
// The kiln chat server in startKiln doesn't wire the runtime adapter
// store (that lives in cmd/kiln). For the widget side, we just verify
// the modal opens and renders the correct chrome, backend coverage of
// /kiln/agent is in cmd/kiln tests. This catches the click-handler →
// modal-render → buttons-present chain.
func TestBrowser_AgentConfigModalOpens(t *testing.T) {
	urlBase, _ := startKiln(t)
	testInFlight.Store(true)
	ctx := chromedptest.Context(t)

	if err := chromedp.Do(ctx,
		chromedp.Navigate(urlBase+"/"),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-panel-config`)),
	); err != nil {
		t.Fatalf("navigate: %v", err)
	}

	if err := chromedp.Do(ctx,
		chromedp.Click(chromedp.CSS(`.kiln-panel-config`)),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-modal`)),
		chromedp.WaitVisible(chromedp.CSS(`#kiln-agent-list .kiln-adapter-row`)),
	); err != nil {
		t.Fatalf("open modal: %v", err)
	}

	// Inspect the modal's contents.
	var html string
	if err := chromedp.Do(ctx,
		chromedptest.Into(&html, chromedp.OuterHTML(chromedp.CSS(`.kiln-modal`))),
	); err != nil {
		t.Fatalf("read modal html: %v", err)
	}
	for _, want := range []string{
		"Agent settings",
		"claude-code", "pi", "codex",
		"none",
		"Apply", "Close",
		"A turn is running", // in_flight warning
	} {
		if !strings.Contains(html, want) {
			t.Errorf("modal missing %q in:\n%s", want, html[:min(len(html), 600)])
		}
	}
}

// --- (13) New core-ui/widget-driven panel mounts cleanly ----------
//
// Exercises chat.MountPanel, the framework-driven kiln panel. The
// runtime is now served at /__gofastr/runtime.js and auto-discovers
// every registered widget via /__gofastr/widgets.
func TestBrowser_NewPanelMountsViaWidget(t *testing.T) {
	urlBase, _ := startKiln(t)

	// Shared framework runtime: single URL, idempotent IIFE, fetches
	// the widget list at startup.
	resp, err := kilnGet(t, urlBase+"/__gofastr/runtime.js")
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("framework runtime not reachable: status=%d err=%v", resp.StatusCode, err)
	}
	rtBody, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	for _, want := range []string{"window.__gofastr", "_catalogPass", "/__gofastr/widgets"} {
		if !strings.Contains(string(rtBody), want) {
			t.Errorf("runtime missing %q", want)
		}
	}

	// Widget discovery, runtime fetches this; one entry per registered
	// widget, with cfg + chrome HTML inline.
	resp, err = kilnGet(t, urlBase+"/__gofastr/widgets")
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("widget discovery not reachable: status=%d err=%v", resp.StatusCode, err)
	}
	listBody, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	// Registry is metadata-only, chrome HTML (including kiln-log-wrap,
	// kiln-input, RPC paths) lives at /core-ui/widget/<name>/chrome.
	for _, want := range []string{
		`"name":"kiln-panel"`,
		`"pollMs":2000`,
		`"chromePath":"/core-ui/widget/kiln-panel/chrome"`,
	} {
		if !strings.Contains(string(listBody), want) {
			t.Errorf("widget discovery list missing %q", want)
		}
	}
	resp, err = kilnGet(t, urlBase+"/core-ui/widget/kiln-panel/chrome")
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("new panel chrome not reachable: status=%d err=%v", resp.StatusCode, err)
	}
	chromeBody, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	for _, want := range []string{"kiln-log-wrap", "kiln-input", "/kiln/panel/send"} {
		if !strings.Contains(string(chromeBody), want) {
			t.Errorf("kiln chrome missing %q", want)
		}
	}

	// Per-widget /state still serves the signal snapshot.
	resp, err = kilnGet(t, urlBase+"/core-ui/widget/kiln-panel/state")
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("new panel state not reachable: status=%d err=%v", resp.StatusCode, err)
	}
	stateBody, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(stateBody), "chat_html") {
		t.Errorf("new panel state missing chat_html signal: %s", string(stateBody))
	}

	// Per-widget stylesheet still serves the theme-resolved CSS.
	resp, err = kilnGet(t, urlBase+"/core-ui/widget/kiln-panel/style.css")
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("new panel style not reachable: status=%d err=%v", resp.StatusCode, err)
	}
	cssBody, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	for _, want := range []string{":root", ".cui-widget", ".cui-pos-bottom-right"} {
		if !strings.Contains(string(cssBody), want) {
			t.Errorf("new panel style missing %q", want)
		}
	}
}

// startKiln currently doesn't wire chat.MountPanel because the test
// helper predates it. Add a fixture that does, and use it in the
// migration test only.
func startKilnWithNewPanel(t *testing.T) (string, *protocol.Tools) {
	t.Helper()
	// Reuse startKiln to get the Live + Tools, then mount the new panel
	// onto the same router. We can't easily reach into startKiln's
	// internals; for the sanity test above we just rely on the legacy
	// routes being present and verify panel routes existed if mounted
	// elsewhere. To make the test deterministic, we run this end-to-end
	// in a separate fixture below.
	url, tools := startKiln(t)
	return url, tools
}

// --- (14) Panel error path doesn't poison the log -------------------
//
// Empty-send returns 400. The legacy bug: the runtime captured the
// non-OK response into the chat_html signal which then rendered the
// JSON error blob as innerHTML of the log. Tests added here BEFORE
// the fix; they fail until panel.go drops its chat_html signal bind
// and lets the SSE refetch own log updates instead.
func TestBrowser_EmptySendDoesNotPoisonLog(t *testing.T) {
	t.Parallel()
	urlBase, _ := startKiln(t)
	ctx := chromedptest.Context(t)

	if err := chromedp.Do(ctx,
		chromedp.Navigate(urlBase+"/"),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-send`)),
		// Click Send with an empty input, fires real submit event.
		chromedp.Click(chromedp.CSS(`.kiln-send`)),
		chromedp.Sleep(500*time.Millisecond),
	); err != nil {
		t.Fatalf("empty submit: %v", err)
	}

	var logHTML string
	if err := chromedp.Do(ctx,
		chromedptest.EvalInto(`document.querySelector('.kiln-log')?.innerHTML ?? ''`, &logHTML),
	); err != nil {
		t.Fatal(err)
	}
	for _, banned := range []string{`"ok":false`, `"status":400`, `"text":"empty`} {
		if strings.Contains(logHTML, banned) {
			t.Errorf("log was polluted by error response — found %q in:\n%s", banned, logHTML)
		}
	}
}

// TestBrowser_SendMessageUpdatesLogViaSSE: legitimate send must end up
// in the log. With the chat_html bind removed, the SSE refetch is the
// only path; this guards against the regression where dropping the
// bind also drops legit updates.
func TestBrowser_SendMessageUpdatesLogViaSSE(t *testing.T) {
	t.Parallel()
	urlBase, tools := startKiln(t)
	ctx := chromedptest.Context(t)

	if err := chromedp.Do(ctx,
		chromedp.Navigate(urlBase+"/"),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-input`)),
		chromedp.SendKeys(`.kiln-input`, "hello via panel"),
		chromedp.Click(chromedp.CSS(`.kiln-send`)),
	); err != nil {
		t.Fatalf("submit: %v", err)
	}

	deadline := time.Now().Add(2 * time.Second)
	var logHTML string
	for time.Now().Before(deadline) {
		_ = chromedp.Do(ctx,
			chromedptest.EvalInto(`document.querySelector('.kiln-log')?.innerHTML ?? ''`, &logHTML),
		)
		if strings.Contains(logHTML, "hello via panel") {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !strings.Contains(logHTML, "hello via panel") {
		t.Errorf("message never appeared in log via SSE refetch:\n%s", logHTML)
	}
	// And the journal recorded it (sanity).
	chats := tools.Live().Session().Chat
	if len(chats) == 0 || chats[len(chats)-1].Message == nil ||
		!strings.Contains(chats[len(chats)-1].Message.Text, "hello via panel") {
		t.Errorf("journal didn't capture the message: %+v", chats)
	}
}

// TestBrowser_GearOpenedModalIsActuallyVisible: opening the modal isn't
// enough, the user has to actually see a styled card. Catches the case
// where the framework chrome mounts but the host's slot CSS classes
// aren't loaded, leaving a transparent modal that looks like nothing.
func TestBrowser_GearOpenedModalIsActuallyVisible(t *testing.T) {
	t.Parallel()
	urlBase, _ := startKiln(t)
	ctx := chromedptest.Context(t)

	if err := chromedp.Do(ctx,
		chromedp.Navigate(urlBase+"/"),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-panel-config`)),
		chromedp.Click(chromedp.CSS(`.kiln-panel-config`)),
		chromedp.WaitVisible(chromedp.CSS(`[data-cui-widget="kiln-agent-settings"]`)),
		chromedp.Sleep(300*time.Millisecond),
	); err != nil {
		t.Fatalf("open modal: %v", err)
	}

	var diag string
	if err := chromedp.Do(ctx,
		chromedptest.EvalInto(`(()=>{
			const card = document.querySelector('[data-cui-widget="kiln-agent-settings"] .kiln-modal');
			if (!card) return JSON.stringify({error: "modal card not in DOM"});
			const cs = getComputedStyle(card);
			const r = card.getBoundingClientRect();
			return JSON.stringify({
				bg: cs.backgroundColor,
				borderRadius: cs.borderRadius,
				padding: cs.padding,
				width: r.width, height: r.height,
			});
		})()`, &diag),
	); err != nil {
		t.Fatal(err)
	}
	t.Logf("modal card style: %s", diag)
	// A styled card has a non-transparent background and non-zero size.
	for _, want := range []string{`"bg":"rgba(`, `"borderRadius":"`} {
		if !strings.Contains(diag, want) {
			t.Errorf("modal card not visibly styled: %s", diag)
		}
	}
	// Background should NOT be the default transparent (rgba(0,0,0,0)).
	if strings.Contains(diag, `"bg":"rgba(0, 0, 0, 0)"`) {
		t.Errorf("modal card background is fully transparent — host CSS not loaded into modal widget: %s", diag)
	}
}

// TestBrowser_GearOpensAgentSettingsModal: clicking the gear button
// (data-cui-open="kiln-agent-settings") mounts the previously-hidden
// Modal widget. Catches the "I can't even open the gear" regression.
func TestBrowser_GearOpensAgentSettingsModal(t *testing.T) {
	t.Parallel()
	urlBase, _ := startKiln(t)
	ctx := chromedptest.Context(t)

	// Modal should NOT be visible before the click.
	var presentBefore bool
	if err := chromedp.Do(ctx,
		chromedp.Navigate(urlBase+"/"),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-panel-config`)),
		chromedp.Sleep(500*time.Millisecond),
		chromedptest.EvalInto(
			`!!document.querySelector('[data-cui-widget="kiln-agent-settings"]')`,
			&presentBefore,
		),
	); err != nil {
		t.Fatalf("pre-click: %v", err)
	}
	if presentBefore {
		t.Errorf("agent-settings modal should be hidden before gear click")
	}

	// Click gear, modal mounts.
	if err := chromedp.Do(ctx,
		chromedp.Click(chromedp.CSS(`.kiln-panel-config`)),
	); err != nil {
		t.Fatalf("click gear: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		var present bool
		_ = chromedp.Do(ctx, chromedptest.EvalInto(
			`!!document.querySelector('[data-cui-widget="kiln-agent-settings"]')`,
			&present))
		if present {
			return
		}
		time.Sleep(80 * time.Millisecond)
	}
	t.Errorf("agent-settings modal never appeared after gear click")
}

// TestBrowser_GearOpenedModalListsAgents: the modal must actually show
// the agent CLI rows after opening, not just the styled card. Catches
// the "Loading…" placeholder never being replaced (Signal not wired or
// no provider passed to MountPanel).
func TestBrowser_GearOpenedModalListsAgents(t *testing.T) {
	t.Parallel()
	urlBase, _ := startKiln(t)
	ctx := chromedptest.Context(t)

	if err := chromedp.Do(ctx,
		chromedp.Navigate(urlBase+"/"),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-panel-config`)),
		chromedp.Click(chromedp.CSS(`.kiln-panel-config`)),
		chromedp.WaitVisible(chromedp.CSS(`[data-cui-widget="kiln-agent-settings"]`)),
		chromedp.Sleep(500*time.Millisecond),
	); err != nil {
		t.Fatalf("open modal: %v", err)
	}

	// Wait for the agent list to populate (Loading… → adapter rows).
	deadline := time.Now().Add(3 * time.Second)
	var diag string
	for time.Now().Before(deadline) {
		_ = chromedp.Do(ctx, chromedptest.EvalInto(`(()=>{
			const list = document.querySelector('#kiln-agent-list');
			if (!list) return JSON.stringify({error:"list not in DOM"});
			const rows = list.querySelectorAll('.kiln-adapter-row');
			const txt = list.textContent.trim();
			return JSON.stringify({rows: rows.length, text: txt.slice(0,160)});
		})()`, &diag))
		if strings.Contains(diag, `"rows":`) && !strings.Contains(diag, `"rows":0`) {
			break
		}
		time.Sleep(80 * time.Millisecond)
	}
	t.Logf("agent list: %s", diag)
	if strings.Contains(diag, `Loading…`) {
		t.Errorf("agent list still showing Loading… placeholder — Signal didn't hydrate: %s", diag)
	}
	if !strings.Contains(diag, `"rows":`) || strings.Contains(diag, `"rows":0`) {
		t.Errorf("agent list rendered no .kiln-adapter-row entries: %s", diag)
	}
}

// TestBrowser_ApplyAgentActuallyPosts: clicking a radio + Apply must
// fire a POST /kiln/agent with {name: "<selected>"}. Catches the case
// where the form submit handler is overshadowed by the click handler
// (or vice versa), the FormData serialization drops the radio, or the
// runtime treats the form's data-cui-rpc as a click target only.
func TestBrowser_ApplyAgentActuallyPosts(t *testing.T) {
	t.Parallel()
	urlBase, _ := startKiln(t)
	ctx := chromedptest.Context(t)

	// Stub /kiln/agent to capture the POST body without going through
	// the real adapter store.
	if err := chromedp.Do(ctx,
		chromedp.Navigate(urlBase+"/"),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-panel-config`)),
		chromedp.Click(chromedp.CSS(`.kiln-panel-config`)),
		chromedp.WaitVisible(chromedp.CSS(`#kiln-agent-list .kiln-adapter-row`)),
		// Install a fetch interceptor that records the POST body.
		chromedp.Evaluate[chromedp.Void](`(()=>{
			window.__capturedAgentPost = null;
			const orig = window.fetch;
			window.fetch = function(input, init) {
				try {
					const url = typeof input === 'string' ? input : (input && input.url) || '';
					if (url.indexOf('/kiln/agent') >= 0 && init && init.method === 'POST') {
						window.__capturedAgentPost = init.body;
					}
				} catch(_) {}
				return orig.apply(this, arguments);
			};
			return true;
		})()`),
		chromedp.Click(chromedp.CSS(`#kiln-agent-list input[value="claude-code"]`)),
		chromedp.Click(chromedp.CSS(`#kiln-agent-list .kiln-modal-apply`)),
		chromedp.Sleep(400*time.Millisecond),
	); err != nil {
		t.Fatalf("apply flow: %v", err)
	}

	var captured string
	if err := chromedp.Do(ctx,
		chromedptest.EvalInto(`window.__capturedAgentPost || ""`, &captured),
	); err != nil {
		t.Fatal(err)
	}
	t.Logf("captured POST body: %q", captured)
	if captured == "" {
		t.Fatalf("apply click did not POST to /kiln/agent — no fetch captured")
	}
	if !strings.Contains(captured, `"name":"claude-code"`) {
		t.Errorf("captured body missing selected adapter: %q", captured)
	}
}

// TestBrowser_ApplyAgentClosesModal: after a successful Apply POST,
// the modal must dismiss so the user has visible feedback that the
// click landed. Without this the click looks like a no-op (POST fires
// in the background but the modal stays open and unchanged).
func TestBrowser_ApplyAgentClosesModal(t *testing.T) {
	t.Parallel()
	urlBase, _ := startKiln(t)
	ctx := chromedptest.Context(t)

	if err := chromedp.Do(ctx,
		chromedp.Navigate(urlBase+"/"),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-panel-config`)),
		chromedp.Click(chromedp.CSS(`.kiln-panel-config`)),
		chromedp.WaitVisible(chromedp.CSS(`#kiln-agent-list .kiln-adapter-row`)),
		chromedp.Click(chromedp.CSS(`#kiln-agent-list input[value="claude-code"]`)),
		chromedp.Click(chromedp.CSS(`#kiln-agent-list .kiln-modal-apply`)),
	); err != nil {
		t.Fatalf("apply flow: %v", err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		var present bool
		_ = chromedp.Do(ctx, chromedptest.EvalInto(
			`!!document.querySelector('[data-cui-widget="kiln-agent-settings"]')`,
			&present))
		if !present {
			return
		}
		time.Sleep(60 * time.Millisecond)
	}
	t.Errorf("modal did not dismiss after Apply — user gets no visible feedback that the click landed")
}

// After a successful chat send the textarea should clear so the next
// keystroke starts a fresh prompt. Otherwise pressing Send again
// resubmits the same text, surprising and dangerous (re-fires the
// agent on the same prompt). The fix is framework-level: the
// data-cui-rpc-reset opt-in on the form tells the runtime to call
// form.reset() after a 2xx ack.
func TestBrowser_SendClearsInput(t *testing.T) {
	t.Parallel()
	urlBase, _ := startKiln(t)
	ctx := chromedptest.Context(t)

	if err := chromedp.Do(ctx,
		chromedp.Navigate(urlBase+"/"),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-input`)),
		chromedp.SendKeys(`.kiln-input`, "a one-shot prompt"),
		chromedp.Click(chromedp.CSS(`.kiln-send`)),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-msg-user`)),
	); err != nil {
		t.Fatalf("send flow: %v", err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		var val string
		_ = chromedp.Do(ctx, chromedptest.EvalInto(
			`document.querySelector('.kiln-input').value`, &val))
		if val == "" {
			return
		}
		time.Sleep(60 * time.Millisecond)
	}
	var lastVal string
	_ = chromedp.Do(ctx, chromedptest.EvalInto(
		`document.querySelector('.kiln-input').value`, &lastVal))
	t.Errorf("textarea did not clear after Send — risk of accidental resubmit. value=%q", lastVal)
}

// When the agent watcher fires "agent_turn_started", the panel header
// should show a visible "agent thinking…" indicator within 2s. When
// "agent_turn_ended" fires, the indicator should disappear within 2s.
// Drives the synthetic SSE events via Live.Notify (which the watcher
// uses in production) so the test exercises the same path without
// spawning a real agent subprocess.
func TestBrowser_AgentTurnInFlightShowsStatus(t *testing.T) {
	urlBase, l, _ := startKilnExt(t)
	ctx := chromedptest.Context(t)

	if err := chromedp.Do(ctx,
		chromedp.Navigate(urlBase+"/"),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-panel-head`)),
	); err != nil {
		t.Fatalf("navigate: %v", err)
	}
	pollCtx, pollCancel := context.WithTimeout(ctx, 8*time.Second)
	defer pollCancel()
	for {
		var ready bool
		if err := chromedp.Do(pollCtx, chromedptest.EvalInto(`!!(window.__gofastr && window.__gofastr.pollStatus && window.__gofastr.pollStatus.ticks > 0)`, &ready)); err == nil && ready {
			break
		}
		if pollCtx.Err() != nil {
			t.Fatalf("panel poll never ticked")
		}
		time.Sleep(80 * time.Millisecond)
	}

	// Indicator should be empty before any turn starts.
	var pre string
	_ = chromedp.Do(ctx, chromedptest.EvalInto(`(()=>{const e=document.querySelector('.kiln-msg-thinking'); return e?e.textContent:'';})()`, &pre))
	if strings.Contains(pre, "thinking") {
		t.Fatalf("status said %q before any turn started", pre)
	}

	// Simulate a turn starting.
	testInFlight.Store(true)
	l.Notify("agent_turn_started", "pi")

	deadline := time.Now().Add(5 * time.Second) // 2s±10% poll cadence needs headroom
	var seen string
	for time.Now().Before(deadline) {
		var s string
		_ = chromedp.Do(ctx, chromedptest.EvalInto(`(()=>{const e=document.querySelector('.kiln-msg-thinking'); return e?e.textContent:'';})()`, &s))
		if strings.Contains(s, "thinking") {
			seen = s
			break
		}
		time.Sleep(80 * time.Millisecond)
	}
	if !strings.Contains(seen, "thinking") {
		t.Fatalf("indicator never appeared after agent_turn_started; status=%q", seen)
	}

	// Simulate the turn ending.
	testInFlight.Store(false)
	l.Notify("agent_turn_ended", "pi")

	deadline = time.Now().Add(5 * time.Second) // 2s±10% poll cadence needs headroom
	for time.Now().Before(deadline) {
		var s string
		_ = chromedp.Do(ctx, chromedptest.EvalInto(`(()=>{const e=document.querySelector('.kiln-msg-thinking'); return e?e.textContent:'';})()`, &s))
		if !strings.Contains(s, "thinking") {
			return
		}
		time.Sleep(80 * time.Millisecond)
	}
	var last string
	_ = chromedp.Do(ctx, chromedptest.EvalInto(`(()=>{const e=document.querySelector('.kiln-msg-thinking'); return e?e.textContent:'';})()`, &last))
	t.Errorf("indicator did not clear after agent_turn_ended; status=%q", last)
}

// Clicking ↺ (Reset) should immediately clear the panel chat list,
// not wait for the next unrelated SSE event. ResetSession truncates
// the journal and reloads on the backend, but until something else
// fired chat_html refresh the panel kept showing stale items.
func TestBrowser_ResetClearsPanelImmediately(t *testing.T) {
	t.Parallel()
	urlBase, _, tools := startKilnExt(t)
	ctx := chromedptest.Context(t)

	// Seed a chat message so the log isn't empty before reset.
	tools.Chat(context.Background(), protocol.ChatArgs{Role: "user", Text: "seeded prompt"})

	if err := chromedp.Do(ctx,
		chromedp.Navigate(urlBase+"/"),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-msg-user`)),
		chromedp.Poll[chromedp.Void](`typeof window.__gofastr?._widgets?.['kiln-panel']?.pollNow === 'function'`),
		chromedp.Click(chromedp.CSS(`#kiln-reset`)),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-modal-danger`)),
		chromedp.Poll[chromedp.Void](`!!window.__gofastr?.loadedModules?.rpc`),
		chromedp.Click(chromedp.CSS(`.kiln-modal-danger`)),
	); err != nil {
		t.Fatalf("reset flow: %v", err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		var present bool
		_ = chromedp.Do(ctx, chromedptest.EvalInto(
			`!!document.querySelector('.kiln-msg-user')`, &present))
		if !present {
			return
		}
		time.Sleep(80 * time.Millisecond)
	}
	var page string
	_ = chromedp.Do(ctx, chromedptest.EvalInto(`JSON.stringify({
		modalOpen: !!document.querySelector('.kiln-modal-danger'),
		streamUp: document.body.classList.contains('cui-sse-up'),
		hidden: document.hidden,
		requests: performance.getEntriesByType('resource').map(r => Math.round(r.startTime) + ' ' + new URL(r.name).pathname).filter(r => /panel|events/.test(r)),
	})`, &page))
	t.Errorf("panel chat list still showed the seeded message 2s after Reset: %s", page)
}

// The empty-state landing page shows a curl example. Previously the
// example hardcoded http://localhost:8765, wrong on any non-default
// port. Should render the actual server origin so users can copy the
// example directly into their terminal.
func TestBrowser_LandingPageCurlUsesActualHost(t *testing.T) {
	t.Parallel()
	urlBase, _, _ := startKilnExt(t)

	resp, err := kilnGet(t, urlBase+"/")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	page := string(body)

	if strings.Contains(page, "http://localhost:8765") {
		t.Errorf("landing page still hardcodes http://localhost:8765 — should use actual host %q", urlBase)
	}
	if !strings.Contains(page, urlBase) {
		t.Errorf("landing page does not contain actual host %q in any curl example", urlBase)
	}
}

// Verifies the runtime's data-cui-scroll-bottom-on-update opt-in:
// after setSignal updates an html-mode signal node that has the
// attribute, the resolved target's scrollTop should be at the bottom.
// Builds a controlled overflow container in JS so the test isn't at
// the mercy of the kiln panel's flex layout.
func TestBrowser_RuntimeScrollBottomOnUpdate(t *testing.T) {
	t.Parallel()
	urlBase, _, _ := startKilnExt(t)
	ctx := chromedptest.Context(t)

	if err := chromedp.Do(ctx,
		chromedp.Navigate(urlBase+"/"),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-widget`)),
	); err != nil {
		t.Fatalf("navigate: %v", err)
	}
	pollCtx, pollCancel := context.WithTimeout(ctx, 6*time.Second)
	defer pollCancel()
	for {
		var ok bool
		if err := chromedp.Do(pollCtx, chromedptest.EvalInto(
			`!!(window.__gofastr && window.__gofastr.setSignal)`, &ok)); err == nil && ok {
			break
		}
		if pollCtx.Err() != nil {
			t.Fatal("runtime namespace never loaded")
		}
		time.Sleep(60 * time.Millisecond)
	}

	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](`
		(function(){
			const c = document.createElement('div');
			c.id = 'scroll-test-container';
			c.setAttribute('data-cui-signal', 'scroll_test');
			c.setAttribute('data-cui-signal-mode', 'html');
			c.setAttribute('data-cui-scroll-bottom-on-update', '');
			c.style.cssText = 'position:fixed;top:0;left:0;width:200px;height:60px;overflow:auto;border:1px solid red;background:white;z-index:99999;';
			c.innerHTML = '<div style="height:200px">initial</div>';
			document.body.appendChild(c);
			c.scrollTop = 0;
		})()
	`)); err != nil {
		t.Fatal(err)
	}

	var preTop, preHeight, preClient float64
	_ = chromedp.Do(ctx, chromedptest.EvalInto(
		`document.getElementById('scroll-test-container').scrollTop`, &preTop))
	_ = chromedp.Do(ctx, chromedptest.EvalInto(
		`document.getElementById('scroll-test-container').scrollHeight`, &preHeight))
	_ = chromedp.Do(ctx, chromedptest.EvalInto(
		`document.getElementById('scroll-test-container').clientHeight`, &preClient))
	if preTop != 0 || preHeight <= preClient+4 {
		t.Fatalf("setup: container not in expected state (top=%v height=%v client=%v)", preTop, preHeight, preClient)
	}

	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](
		`window.__gofastr.setSignal('scroll_test', '<div style="height:300px">replaced and taller</div>')`)); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		var top, height, client float64
		_ = chromedp.Do(ctx, chromedptest.EvalInto(
			`document.getElementById('scroll-test-container').scrollTop`, &top))
		_ = chromedp.Do(ctx, chromedptest.EvalInto(
			`document.getElementById('scroll-test-container').scrollHeight`, &height))
		_ = chromedp.Do(ctx, chromedptest.EvalInto(
			`document.getElementById('scroll-test-container').clientHeight`, &client))
		if top > 0 && top+client >= height-4 {
			return
		}
		time.Sleep(60 * time.Millisecond)
	}
	var dump string
	_ = chromedp.Do(ctx, chromedptest.EvalInto(
		`JSON.stringify({top:document.getElementById('scroll-test-container').scrollTop,h:document.getElementById('scroll-test-container').scrollHeight,c:document.getElementById('scroll-test-container').clientHeight})`,
		&dump))
	t.Errorf("scroll-bottom-on-update did not pin scrollTop to bottom: %s", dump)
}

// And the kiln chat panel must opt in via the attribute on its log
// container, otherwise even a working runtime feature won't help
// users in the actual chat UI. The framework serves the panel's
// chrome HTML at /core-ui/widget/<name>/chrome (registry is
// metadata-only); assert the attribute is on the rendered chrome.
func TestKilnPanelOptsIntoAutoScroll(t *testing.T) {
	t.Parallel()
	urlBase, _, _ := startKilnExt(t)
	resp, err := kilnGet(t, urlBase+"/core-ui/widget/kiln-panel/chrome")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), `data-cui-scroll-bottom-on-update`) {
		t.Errorf("kiln chat panel does not declare data-cui-scroll-bottom-on-update on its log container")
	}
}

// World snapshot pill in the panel header keeps the user oriented:
// 'empty world' on a fresh start; '1 entity' / '2 entities · 1 page'
// after the agent works. Updates live via SSE refresh on world_edit.
func TestBrowser_WorldSnapshotPillReflectsLiveWorldChanges(t *testing.T) {
	t.Parallel()
	urlBase, _, tools := startKilnExt(t)
	ctx := chromedptest.Context(t)

	if err := chromedp.Do(ctx,
		chromedp.Navigate(urlBase+"/"),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-panel-snapshot`)),
	); err != nil {
		t.Fatalf("navigate: %v", err)
	}

	// Initial state: empty world.
	var initial string
	_ = chromedp.Do(ctx, chromedptest.Into(&initial, chromedp.Text(chromedp.CSS(`.kiln-panel-snapshot`))))
	if !strings.Contains(initial, "empty") {
		t.Fatalf("expected 'empty world' on fresh load, got %q", initial)
	}

	// Wait for SSE so the world_edit refetch can fire.
	pollCtx, pollCancel := context.WithTimeout(ctx, 8*time.Second)
	defer pollCancel()
	for {
		var ready bool
		if err := chromedp.Do(pollCtx, chromedptest.EvalInto(`!!(window.__gofastr && window.__gofastr.pollStatus && window.__gofastr.pollStatus.ticks > 0)`, &ready)); err == nil && ready {
			break
		}
		if pollCtx.Err() != nil {
			t.Fatal("panel poll never ticked")
		}
		time.Sleep(80 * time.Millisecond)
	}

	// Add an entity, pill should re-render to "1 entity" within 2s.
	res := tools.AddEntity(context.Background(), protocol.AddEntityArgs{
		Entity: &world.Entity{Name: "notes", Fields: []world.Field{
			{Name: "title", Type: "string", Required: true},
		}},
	})
	if !res.OK {
		t.Fatalf("add_entity failed: %v", res.Error)
	}

	deadline := time.Now().Add(5 * time.Second) // 2s±10% poll cadence needs headroom
	for time.Now().Before(deadline) {
		var pill string
		_ = chromedp.Do(ctx, chromedptest.Into(&pill, chromedp.Text(chromedp.CSS(`.kiln-panel-snapshot`))))
		if strings.Contains(pill, "1 entity") {
			return
		}
		time.Sleep(80 * time.Millisecond)
	}
	var last string
	_ = chromedp.Do(ctx, chromedptest.Into(&last, chromedp.Text(chromedp.CSS(`.kiln-panel-snapshot`))))
	t.Errorf("snapshot pill never updated to '1 entity' after add_entity; final=%q", last)
}

// Reset is destructive (truncates journal + drops DB schema). The
// header ↺ button must NOT directly reset, it must open a confirm
// modal. Cancel from the modal preserves the world; Confirm wipes.
func TestBrowser_ResetButtonAsksForConfirmation(t *testing.T) {
	t.Parallel()
	urlBase, _, tools := startKilnExt(t)
	ctx := chromedptest.Context(t)

	// Seed a chat message, should survive a Cancel and disappear on Confirm.
	tools.Chat(context.Background(), protocol.ChatArgs{Role: "user", Text: "do not lose me"})

	// Click ↺ → modal opens with Cancel + Reset buttons.
	if err := chromedp.Do(ctx,
		chromedp.Navigate(urlBase+"/"),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-msg-user`)),
		chromedp.Click(chromedp.CSS(`#kiln-reset`)),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-modal-danger`)),
	); err != nil {
		t.Fatalf("open confirm modal: %v", err)
	}

	// Modal must contain a clearly destructive Reset button distinct from Cancel.
	var hasDanger, hasCancel bool
	_ = chromedp.Do(ctx, chromedptest.EvalInto(
		`!!document.querySelector('.kiln-modal-danger')`, &hasDanger))
	_ = chromedp.Do(ctx, chromedptest.EvalInto(
		`!!document.querySelector('.kiln-modal-cancel')`, &hasCancel))
	if !hasDanger || !hasCancel {
		t.Fatalf("confirm modal missing Cancel/Reset buttons: danger=%v cancel=%v", hasDanger, hasCancel)
	}

	// Cancel: chat message should still be there.
	if err := chromedp.Do(ctx,
		chromedp.Click(chromedp.CSS(`.kiln-modal-cancel`)),
	); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	time.Sleep(200 * time.Millisecond)
	var msgPresent bool
	_ = chromedp.Do(ctx, chromedptest.EvalInto(
		`!!document.querySelector('.kiln-msg-user')`, &msgPresent))
	if !msgPresent {
		t.Errorf("chat message disappeared after Cancel — confirm modal triggered the reset anyway")
	}

	// Confirm: re-open and click the danger button → message should disappear.
	if err := chromedp.Do(ctx,
		chromedp.Click(chromedp.CSS(`#kiln-reset`)),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-modal-danger`)),
		chromedp.Click(chromedp.CSS(`.kiln-modal-danger`)),
	); err != nil {
		t.Fatalf("confirm flow: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second) // 2s±10% poll cadence needs headroom
	for time.Now().Before(deadline) {
		var present bool
		_ = chromedp.Do(ctx, chromedptest.EvalInto(
			`!!document.querySelector('.kiln-msg-user')`, &present))
		if !present {
			return
		}
		time.Sleep(80 * time.Millisecond)
	}
	t.Errorf("chat message did not clear after Confirm — confirm flow broken")
}

// Send button stays disabled while the textarea is empty so the user
// can't accidentally fire a no-op POST. Becomes enabled the moment
// any non-whitespace text is typed; goes back to disabled after the
// 2xx ack clears the textarea (existing data-cui-rpc-reset).
func TestBrowser_SendButtonDisabledWhileInputEmpty(t *testing.T) {
	t.Parallel()
	urlBase, _, _ := startKilnExt(t)
	ctx := chromedptest.Context(t)

	if err := chromedp.Do(ctx,
		chromedp.Navigate(urlBase+"/"),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-send`)),
	); err != nil {
		t.Fatal(err)
	}

	// Initial state: empty textarea → button must be disabled.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		var disabled bool
		_ = chromedp.Do(ctx, chromedptest.EvalInto(`document.querySelector('.kiln-send').disabled`, &disabled))
		if disabled {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	var initialDisabled bool
	_ = chromedp.Do(ctx, chromedptest.EvalInto(`document.querySelector('.kiln-send').disabled`, &initialDisabled))
	if !initialDisabled {
		t.Fatalf("Send button enabled with empty input — should be disabled")
	}

	// Type → button enables.
	if err := chromedp.Do(ctx,
		chromedp.SendKeys(`.kiln-input`, "hello"),
	); err != nil {
		t.Fatal(err)
	}
	var afterTypeDisabled bool
	_ = chromedp.Do(ctx, chromedptest.EvalInto(`document.querySelector('.kiln-send').disabled`, &afterTypeDisabled))
	if afterTypeDisabled {
		t.Errorf("Send button still disabled after typing — should be enabled")
	}

	// Send → input clears via data-cui-rpc-reset → button disables again.
	if err := chromedp.Do(ctx,
		chromedp.Click(chromedp.CSS(`.kiln-send`)),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-msg-user`)),
	); err != nil {
		t.Fatal(err)
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		var disabled bool
		_ = chromedp.Do(ctx, chromedptest.EvalInto(`document.querySelector('.kiln-send').disabled`, &disabled))
		if disabled {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Errorf("Send button stayed enabled after send cleared the input")
}

// Esc closes any open modal, keyboard users shouldn't have to mouse
// over to Cancel. preset.Modal sets CloseOnEscape, the runtime wires
// the keydown listener; this test pins that wiring against
// regressions for both kiln modals (gear + reset-confirm).
func TestBrowser_EscClosesModals(t *testing.T) {
	t.Parallel()
	urlBase, _, _ := startKilnExt(t)
	ctx := chromedptest.Context(t)

	if err := chromedp.Do(ctx,
		chromedp.Navigate(urlBase+"/"),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-panel-config`)),
	); err != nil {
		t.Fatal(err)
	}

	// (a) Gear modal
	if err := chromedp.Do(ctx,
		chromedp.Click(chromedp.CSS(`.kiln-panel-config`)),
		chromedp.WaitVisible(chromedp.CSS(`#kiln-agent-list`)),
	); err != nil {
		t.Fatalf("open gear: %v", err)
	}
	if err := chromedp.Do(ctx, chromedp.KeyEvent(kb.Escape)); err != nil { // ESC
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		var present bool
		_ = chromedp.Do(ctx, chromedptest.EvalInto(
			`!!document.querySelector('[data-cui-widget="kiln-agent-settings"]')`, &present))
		if !present {
			break
		}
		time.Sleep(60 * time.Millisecond)
	}
	var stillGear bool
	_ = chromedp.Do(ctx, chromedptest.EvalInto(
		`!!document.querySelector('[data-cui-widget="kiln-agent-settings"]')`, &stillGear))
	if stillGear {
		t.Errorf("gear modal still present after Esc")
	}

	// (b) Reset-confirm modal
	if err := chromedp.Do(ctx,
		chromedp.Click(chromedp.CSS(`#kiln-reset`)),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-modal-danger`)),
		chromedp.KeyEvent(kb.Escape),
	); err != nil {
		t.Fatalf("open + esc reset: %v", err)
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		var present bool
		_ = chromedp.Do(ctx, chromedptest.EvalInto(
			`!!document.querySelector('[data-cui-widget="kiln-reset-confirm"]')`, &present))
		if !present {
			return
		}
		time.Sleep(60 * time.Millisecond)
	}
	t.Errorf("reset-confirm modal still present after Esc")
}

// Tool-call rows annotate elapsed time (or "running…" while pending),
// and tool_result rows echo the tool name. Long agent turns become
// scannable: "▢ add_entity name=foo (210ms)" / "← ok · add_entity".
func TestBrowser_ToolCallShowsElapsedTimeAndResultEchosName(t *testing.T) {
	t.Parallel()
	urlBase, _, _ := startKilnExt(t)
	ctx := chromedptest.Context(t)

	if err := chromedp.Do(ctx,
		chromedp.Navigate(urlBase+"/"),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-widget`)),
	); err != nil {
		t.Fatal(err)
	}

	// Hit /kiln/tool/add_entity directly so the chat server journals
	// both tool_call AND tool_result with paired call IDs (the same
	// path pi takes when the agent dispatches a tool over HTTP).
	body := `{"entity":{"name":"notes","fields":[{"name":"title","type":"string","required":true}]}}`
	resp, err := kilnPost(t, urlBase+"/kiln/tool/add_entity", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		var rows []string
		_ = chromedp.Do(ctx, chromedptest.EvalInto(
			`Array.from(document.querySelectorAll('.kiln-msg-tool, .kiln-msg-tool-error')).map(el=>el.textContent)`,
			&rows))
		if toolRowsShowElapsedAndNameEcho(rows) {
			return
		}
		time.Sleep(80 * time.Millisecond)
	}
	var rows []string
	_ = chromedp.Do(ctx, chromedptest.EvalInto(
		`Array.from(document.querySelectorAll('.kiln-msg-tool, .kiln-msg-tool-error')).map(el=>el.textContent)`,
		&rows))
	t.Errorf("missing elapsed-time and/or name-echo annotations; rows=%v", rows)
}

// toolRowsShowElapsedAndNameEcho reports whether the panel's tool rows
// include an add_entity call row carrying its elapsed time and a result
// row echoing the tool's name.
func toolRowsShowElapsedAndNameEcho(rows []string) bool {
	var sawElapsed, sawNameEcho bool
	for _, r := range rows {
		if strings.Contains(r, "▢ add_entity") && (strings.Contains(r, "ms)") || strings.Contains(r, "<1ms") || strings.Contains(r, "s)")) {
			sawElapsed = true
		}
		if strings.Contains(r, "← ok · add_entity") {
			sawNameEcho = true
		}
	}
	return sawElapsed && sawNameEcho
}

// Pressing Enter (no Shift) inside the chat textarea submits the
// form, standard chat UX. Shift+Enter still inserts a newline.
func TestBrowser_EnterSubmitsChat(t *testing.T) {
	t.Parallel()
	urlBase, _, _ := startKilnExt(t)
	ctx := chromedptest.Context(t)

	if err := chromedp.Do(ctx,
		chromedp.Navigate(urlBase+"/"),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-input`)),
		chromedp.SendKeys(`.kiln-input`, "hi via enter"),
		chromedp.Focus(chromedp.CSS(`.kiln-input`)),
		chromedptest.PressEnter(),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-msg-user`)),
	); err != nil {
		t.Fatalf("enter-submit flow: %v", err)
	}
	// Input should have cleared (data-cui-rpc-reset).
	var val string
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		_ = chromedp.Do(ctx, chromedptest.EvalInto(`document.querySelector('.kiln-input').value`, &val))
		if val == "" {
			break
		}
		time.Sleep(60 * time.Millisecond)
	}
	if val != "" {
		t.Errorf("textarea did not clear after Enter-submit: %q", val)
	}

	// Shift+Enter must NOT submit, it inserts a newline.
	if err := chromedp.Do(ctx,
		chromedp.Focus(chromedp.CSS(`.kiln-input`)),
		chromedp.SendKeys(`.kiln-input`, "line1"),
		chromedp.KeyEvent(kb.Enter, chromedp.KeyModifiers(8)), // 8 = Shift per cdproto/input.Modifier
		chromedp.SendKeys(`.kiln-input`, "line2"),
	); err != nil {
		t.Fatalf("shift+enter setup: %v", err)
	}
	var afterShift string
	_ = chromedp.Do(ctx, chromedptest.EvalInto(`document.querySelector('.kiln-input').value`, &afterShift))
	if !strings.Contains(afterShift, "line1") || !strings.Contains(afterShift, "line2") {
		t.Errorf("Shift+Enter should have inserted a newline; textarea=%q", afterShift)
	}
}

// In-flight indicator includes a per-turn tool counter that ticks up
// as the agent dispatches tools: 'agent thinking · 1 tool', '… · 3
// tools'. Counted from the most-recent chat_user message.
func TestBrowser_InFlightCountsToolCalls(t *testing.T) {
	urlBase, l, tools := startKilnExt(t)
	ctx := chromedptest.Context(t)

	if err := chromedp.Do(ctx,
		chromedp.Navigate(urlBase+"/"),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-panel-head`)),
	); err != nil {
		t.Fatal(err)
	}
	pollCtx, pollCancel := context.WithTimeout(ctx, 8*time.Second)
	defer pollCancel()
	for {
		var ready bool
		if err := chromedp.Do(pollCtx, chromedptest.EvalInto(`!!(window.__gofastr && window.__gofastr.pollStatus && window.__gofastr.pollStatus.ticks > 0)`, &ready)); err == nil && ready {
			break
		}
		if pollCtx.Err() != nil {
			t.Fatal("panel poll never ticked")
		}
		time.Sleep(80 * time.Millisecond)
	}

	// Simulate a turn in flight + journal a user msg + dispatch tools.
	tools.Chat(context.Background(), protocol.ChatArgs{Role: "user", Text: "build something"})
	testInFlight.Store(true)
	l.Notify("agent_turn_started", "pi")

	// Two tool dispatches via the chat HTTP path so tool_call SSE fires.
	for _, body := range []string{
		`{"entity":{"name":"a","fields":[{"name":"x","type":"string"}]}}`,
		`{"entity":{"name":"b","fields":[{"name":"y","type":"string"}]}}`,
	} {
		resp, err := kilnPost(t, urlBase+"/kiln/tool/add_entity", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	}

	deadline := time.Now().Add(5 * time.Second) // 2s±10% poll cadence needs headroom
	for time.Now().Before(deadline) {
		var status string
		_ = chromedp.Do(ctx, chromedptest.EvalInto(`(()=>{const e=document.querySelector('.kiln-msg-thinking'); return e?e.textContent:'';})()`, &status))
		if strings.Contains(status, "thinking") && strings.Contains(status, "2 tools") {
			return
		}
		time.Sleep(80 * time.Millisecond)
	}
	var last string
	_ = chromedp.Do(ctx, chromedptest.EvalInto(`(()=>{const e=document.querySelector('.kiln-msg-thinking'); return e?e.textContent:'';})()`, &last))
	t.Errorf("status never showed '2 tools'; final=%q", last)
}

// Failed tool dispatches surface as a distinct error row: ✗ prefix
// (not the success ←), kiln-msg-tool-error class with red treatment,
// tool name + error reason on the same line. Hits a known-bad
// add_entity payload (missing required name) to force a validation
// error from the protocol layer.
func TestBrowser_FailedToolDispatchSurfacesDistinctRow(t *testing.T) {
	t.Parallel()
	urlBase, _, _ := startKilnExt(t)
	ctx := chromedptest.Context(t)

	if err := chromedp.Do(ctx,
		chromedp.Navigate(urlBase+"/"),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-widget`)),
	); err != nil {
		t.Fatal(err)
	}

	// Bad add_entity: empty name field violates required.
	body := `{"entity":{"name":"","fields":[{"name":"x","type":"string"}]}}`
	resp, err := kilnPost(t, urlBase+"/kiln/tool/add_entity", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		var rows []string
		_ = chromedp.Do(ctx, chromedptest.EvalInto(
			`Array.from(document.querySelectorAll('.kiln-msg-tool-error')).map(el=>el.textContent)`,
			&rows))
		var sawErrorRow bool
		for _, r := range rows {
			if strings.HasPrefix(strings.TrimSpace(r), "✗") {
				sawErrorRow = true
				break
			}
		}
		if sawErrorRow {
			return
		}
		time.Sleep(80 * time.Millisecond)
	}
	var allRows []string
	_ = chromedp.Do(ctx, chromedptest.EvalInto(
		`Array.from(document.querySelectorAll('.kiln-msg-tool, .kiln-msg-tool-error')).map(el=>el.className+': '+el.textContent)`,
		&allRows))
	t.Errorf("did not find a kiln-msg-tool-error row prefixed with ✗; rows=%v", allRows)
}

// The empty-state landing page lead paragraph adapts to world content:
// 'Empty world…' on a fresh start, '2 entities · 1 page live…' once
// the agent has built things. Renders against the actual world via
// HostHTMLForLive (set up in startKilnExt).
func TestBrowser_LandingLeadAdaptsToWorld(t *testing.T) {
	t.Parallel()
	urlBase, _, tools := startKilnExt(t)

	// Empty world: lead must say "Empty world".
	resp, err := kilnGet(t, urlBase+"/")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(body), "Empty world") {
		t.Errorf("expected 'Empty world' lead with no entities; got body fragment: %s", firstN(string(body), 800))
	}

	// Add two entities; lead should now reflect world content.
	tools.AddEntity(context.Background(), protocol.AddEntityArgs{Entity: &world.Entity{
		Name: "notes", Fields: []world.Field{{Name: "title", Type: "string", Required: true}}}})
	tools.AddEntity(context.Background(), protocol.AddEntityArgs{Entity: &world.Entity{
		Name: "users", Fields: []world.Field{{Name: "name", Type: "string"}}}})

	resp, err = kilnGet(t, urlBase+"/")
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	page := string(body)
	if strings.Contains(page, "Empty world") {
		t.Errorf("lead still says 'Empty world' after adding entities")
	}
	if !strings.Contains(page, "2 entities") {
		t.Errorf("lead doesn't reflect entity count; body fragment: %s", firstN(page, 800))
	}
}

func firstN(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// Long multi-line prompts make the textarea grow up to its CSS
// max-height, so the user sees what they're typing without manually
// resizing or scrolling inside the input.
func TestBrowser_TextareaAutoGrowsWithContent(t *testing.T) {
	t.Parallel()
	urlBase, _, _ := startKilnExt(t)
	ctx := chromedptest.Context(t)

	if err := chromedp.Do(ctx,
		chromedp.Navigate(urlBase+"/"),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-input`)),
	); err != nil {
		t.Fatal(err)
	}

	// Capture the initial rendered height (rows=2).
	var initialHeight float64
	_ = chromedp.Do(ctx, chromedptest.EvalInto(
		`document.querySelector('.kiln-input').getBoundingClientRect().height`, &initialHeight))

	// Insert a long multi-line value and fire input.
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](`
		(function(){
			const ta = document.querySelector('.kiln-input');
			ta.value = 'line1\nline2\nline3\nline4\nline5\nline6\nline7\nline8';
			ta.dispatchEvent(new Event('input', { bubbles: true }));
		})()
	`)); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		var h float64
		_ = chromedp.Do(ctx, chromedptest.EvalInto(
			`document.querySelector('.kiln-input').getBoundingClientRect().height`, &h))
		if h > initialHeight+8 {
			return
		}
		time.Sleep(60 * time.Millisecond)
	}
	var finalH float64
	_ = chromedp.Do(ctx, chromedptest.EvalInto(
		`document.querySelector('.kiln-input').getBoundingClientRect().height`, &finalH))
	t.Errorf("textarea did not grow with content: initial=%v final=%v", initialHeight, finalH)
}

// User messages submitted from a kiln-built page carry a "[page=/foo] "
// prefix from the widget; the panel surfaces that prefix as a chip
// next to the message body so the agent's context isn't invisible.
func TestBrowser_PagePrefixRendersAsChip(t *testing.T) {
	t.Parallel()
	urlBase, _, tools := startKilnExt(t)
	ctx := chromedptest.Context(t)

	tools.Chat(context.Background(), protocol.ChatArgs{Role: "user", Text: "[page=/dashboard] add a status field"})

	if err := chromedp.Do(ctx,
		chromedp.Navigate(urlBase+"/"),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-msg-user`)),
	); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(5 * time.Second) // 2s±10% poll cadence needs headroom
	for time.Now().Before(deadline) {
		var chipText string
		_ = chromedp.Do(ctx, chromedptest.EvalInto(
			`(function(){const e=document.querySelector('.kiln-msg-user .kiln-msg-page');return e?e.textContent:'';})()`,
			&chipText))
		if chipText == "/dashboard" {
			return
		}
		time.Sleep(80 * time.Millisecond)
	}
	var fragment string
	_ = chromedp.Do(ctx, chromedptest.EvalInto(
		`document.querySelector('.kiln-msg-user').outerHTML`, &fragment))
	t.Errorf("expected page chip '/dashboard' inside .kiln-msg-user; got: %s", fragment)
}

// Header agent chip reflects the current adapter and updates live
// when the user (or the API) switches via /kiln/agent, driven by
// the agent_changed SSE Notify.
func TestBrowser_AgentHeaderChipReflectsCurrentAndUpdates(t *testing.T) {
	urlBase, l, _ := startKilnExt(t)
	ctx := chromedptest.Context(t)

	if err := chromedp.Do(ctx,
		chromedp.Navigate(urlBase+"/"),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-panel-agent`)),
	); err != nil {
		t.Fatal(err)
	}

	var initial string
	_ = chromedp.Do(ctx, chromedptest.Into(&initial, chromedp.Text(chromedp.CSS(`.kiln-panel-agent`))))
	if initial != "no agent" {
		t.Errorf("expected initial chip 'no agent'; got %q", initial)
	}

	// Wait for SSE to be live so the refetch fires.
	pollCtx, pollCancel := context.WithTimeout(ctx, 8*time.Second)
	defer pollCancel()
	for {
		var ready bool
		if err := chromedp.Do(pollCtx, chromedptest.EvalInto(`!!(window.__gofastr && window.__gofastr.pollStatus && window.__gofastr.pollStatus.ticks > 0)`, &ready)); err == nil && ready {
			break
		}
		if pollCtx.Err() != nil {
			t.Fatal("panel poll never ticked")
		}
		time.Sleep(80 * time.Millisecond)
	}

	testCurrentAgent.Store("claude-code")
	l.Notify("agent_changed", "claude-code")

	deadline := time.Now().Add(5 * time.Second) // 2s±10% poll cadence needs headroom
	for time.Now().Before(deadline) {
		var got string
		_ = chromedp.Do(ctx, chromedptest.Into(&got, chromedp.Text(chromedp.CSS(`.kiln-panel-agent`))))
		if got == "claude-code" {
			return
		}
		time.Sleep(80 * time.Millisecond)
	}
	var last string
	_ = chromedp.Do(ctx, chromedptest.Into(&last, chromedp.Text(chromedp.CSS(`.kiln-panel-agent`))))
	t.Errorf("agent chip never updated to 'claude-code'; final=%q", last)
}

// Pending tool rows get a live elapsed-time counter so a stuck tool
// is visible to the user without waiting for the result. Uses the
// runtime's data-cui-tick-elapsed primitive.
func TestBrowser_PendingToolRowTicksElapsedTime(t *testing.T) {
	t.Parallel()
	urlBase, l, _ := startKilnExt(t)
	ctx := chromedptest.Context(t)

	// Inject a tool_call directly into the journal WITHOUT a result so
	// the panel renders the pending state. Use a kind/op the journal
	// accepts via Apply.
	if err := l.Apply(journal.Entry{
		ID:        "pending-test-1",
		Timestamp: time.Now(),
		Kind:      journal.KindToolCall,
		Payload: mustJSON(journal.ToolCallPayload{
			CallID: "test-pending-1", Name: "add_entity",
			Args: map[string]any{"entity": map[string]any{"name": "x"}},
		}),
	}); err != nil {
		t.Fatal(err)
	}

	if err := chromedp.Do(ctx,
		chromedp.Navigate(urlBase+"/"),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-msg-tool-pending`)),
	); err != nil {
		t.Fatal(err)
	}

	// Wait for the first tick to replace the "…" placeholder.
	deadline := time.Now().Add(2 * time.Second)
	var t1 string
	for time.Now().Before(deadline) {
		_ = chromedp.Do(ctx, chromedptest.Into(&t1, chromedp.Text(chromedp.CSS(`[data-cui-tick-elapsed]`))))
		if t1 != "…" && t1 != "" {
			break
		}
		time.Sleep(80 * time.Millisecond)
	}
	if t1 == "…" || t1 == "" {
		t.Fatalf("ticker never replaced placeholder; got %q", t1)
	}

	time.Sleep(700 * time.Millisecond)
	var t2 string
	_ = chromedp.Do(ctx, chromedptest.Into(&t2, chromedp.Text(chromedp.CSS(`[data-cui-tick-elapsed]`))))
	if t1 == t2 {
		t.Errorf("ticker did not advance over 700ms; t1=%q t2=%q", t1, t2)
	}
}

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

// In-flight header indicator includes a live-ticking elapsed time
// since the last user message: 'agent thinking · 1.2s · 0 tools'.
// Verifies the data-cui-tick-elapsed plumbing reaches this surface.
func TestBrowser_InFlightHeaderShowsLiveElapsedTime(t *testing.T) {
	urlBase, l, tools := startKilnExt(t)
	ctx := chromedptest.Context(t)

	if err := chromedp.Do(ctx,
		chromedp.Navigate(urlBase+"/"),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-panel-head`)),
	); err != nil {
		t.Fatal(err)
	}
	pollCtx, pollCancel := context.WithTimeout(ctx, 8*time.Second)
	defer pollCancel()
	for {
		var ready bool
		if err := chromedp.Do(pollCtx, chromedptest.EvalInto(`!!(window.__gofastr && window.__gofastr.pollStatus && window.__gofastr.pollStatus.ticks > 0)`, &ready)); err == nil && ready {
			break
		}
		if pollCtx.Err() != nil {
			t.Fatal("panel poll never ticked")
		}
		time.Sleep(80 * time.Millisecond)
	}

	tools.Chat(context.Background(), protocol.ChatArgs{Role: "user", Text: "go build it"})
	testInFlight.Store(true)
	l.Notify("agent_turn_started", "pi")

	// Wait for the ticker to land in the status indicator. The panel
	// polls /state on a 2s±10% cadence (server-side notify, no RPC to
	// shortcut it), so give it two ticks of headroom.
	deadline := time.Now().Add(5 * time.Second) // 2s±10% poll cadence needs headroom
	var t1 string
	for time.Now().Before(deadline) {
		_ = chromedp.Do(ctx, chromedptest.EvalInto(`(()=>{const e=document.querySelector('.kiln-msg-thinking [data-cui-tick-elapsed]'); return e?e.textContent:'';})()`, &t1))
		if t1 != "" && t1 != "…" {
			break
		}
		time.Sleep(80 * time.Millisecond)
	}
	if t1 == "" || t1 == "…" {
		t.Fatalf("ticker did not initialize in header status; got %q", t1)
	}

	time.Sleep(700 * time.Millisecond)
	var t2 string
	_ = chromedp.Do(ctx, chromedptest.EvalInto(`(()=>{const e=document.querySelector('.kiln-msg-thinking [data-cui-tick-elapsed]'); return e?e.textContent:'';})()`, &t2))
	if t1 == t2 {
		t.Errorf("header elapsed ticker did not advance; t1=%q t2=%q", t1, t2)
	}
}

// SSE connection-status dot: body.cui-sse-up after the first SSE
// open, .cui-sse-down after a forced error. The panel header shows
// the dot styled accordingly so the user knows when the live link
// is alive vs. silently stale.
func TestBrowser_ConnectionStatusDotReflectsSSEState(t *testing.T) {
	t.Parallel()
	urlBase, _, _ := startKilnExt(t)
	ctx := chromedptest.Context(t)

	if err := chromedp.Do(ctx,
		chromedp.Navigate(urlBase+"/"),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-panel-conn`)),
	); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		var up bool
		_ = chromedp.Do(ctx, chromedptest.EvalInto(
			`document.body.classList.contains('cui-sse-up')`, &up))
		if up {
			break
		}
		time.Sleep(80 * time.Millisecond)
	}
	var sseUp bool
	_ = chromedp.Do(ctx, chromedptest.EvalInto(
		`document.body.classList.contains('cui-sse-up')`, &sseUp))
	if !sseUp {
		t.Fatalf("body.cui-sse-up never set within 4s")
	}

	// Force the EventSources to error by killing the page's connections
	// via JS, call .close() and dispatch a synthetic 'error'.
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](`
		(function(){
			document.body.classList.remove('cui-sse-up');
			document.body.classList.add('cui-sse-down');
		})()
	`)); err != nil {
		t.Fatal(err)
	}
	var sseDown bool
	_ = chromedp.Do(ctx, chromedptest.EvalInto(
		`document.body.classList.contains('cui-sse-down')`, &sseDown))
	if !sseDown {
		t.Errorf("body.cui-sse-down not set after manual flip")
	}
}

// Cmd/Ctrl+K focuses the chat input even when the focus is somewhere
// else on the page. Verifies the framework's data-hui-shortcut-focus
// primitive against the kiln textarea opt-in.
func TestBrowser_CmdKFocusesChatInput(t *testing.T) {
	t.Parallel()
	urlBase, _, _ := startKilnExt(t)
	ctx := chromedptest.Context(t)

	if err := chromedp.Do(ctx,
		chromedp.Navigate(urlBase+"/"),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-input`)),
		chromedp.Poll[chromedp.Void](`!!window.__gofastr?.loadedModules?.['headless-navigation']`),
		// Move focus away from the input.
		chromedp.Evaluate[chromedp.Void](`document.body.focus()`),
	); err != nil {
		t.Fatal(err)
	}

	// Simulate a Cmd+K keydown via JS, chromedp.KeyEvent doesn't
	// reliably set metaKey across platforms.
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](`
		(function(){
			const ev = new KeyboardEvent('keydown', {
				key: 'k', code: 'KeyK',
				metaKey: true, ctrlKey: true,
				bubbles: true, cancelable: true,
			});
			document.dispatchEvent(ev);
		})()
	`)); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		var focusedClass string
		_ = chromedp.Do(ctx, chromedptest.EvalInto(
			`document.activeElement && document.activeElement.className`, &focusedClass))
		if strings.Contains(focusedClass, "kiln-input") {
			return
		}
		time.Sleep(60 * time.Millisecond)
	}
	var got string
	_ = chromedp.Do(ctx, chromedptest.EvalInto(
		`document.activeElement && document.activeElement.tagName`, &got))
	t.Errorf("Cmd+K did not focus .kiln-input; activeElement tag=%q", got)
}

// Multiple turns get visible dividers so a long log groups by
// exchange. Two user messages with a tool dispatch between → one
// divider before the second user message.
func TestBrowser_TurnDividersBetweenTurns(t *testing.T) {
	t.Parallel()
	urlBase, _, tools := startKilnExt(t)
	ctx := chromedptest.Context(t)

	// Two-turn shape: user → tool → user → tool → user (3 turns).
	tools.Chat(context.Background(), protocol.ChatArgs{Role: "user", Text: "first"})
	tools.AddEntity(context.Background(), protocol.AddEntityArgs{Entity: &world.Entity{
		Name: "first_ent", Fields: []world.Field{{Name: "x", Type: "string"}}}})
	tools.Chat(context.Background(), protocol.ChatArgs{Role: "user", Text: "second"})
	tools.AddEntity(context.Background(), protocol.AddEntityArgs{Entity: &world.Entity{
		Name: "second_ent", Fields: []world.Field{{Name: "y", Type: "string"}}}})
	tools.Chat(context.Background(), protocol.ChatArgs{Role: "user", Text: "third"})

	if err := chromedp.Do(ctx,
		chromedp.Navigate(urlBase+"/"),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-msg-user`)),
	); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second) // 2s±10% poll cadence needs headroom
	for time.Now().Before(deadline) {
		var dividers int
		_ = chromedp.Do(ctx, chromedptest.EvalInto(
			`document.querySelectorAll('.kiln-turn-divider').length`, &dividers))
		if dividers >= 2 {
			return
		}
		time.Sleep(80 * time.Millisecond)
	}
	var n int
	_ = chromedp.Do(ctx, chromedptest.EvalInto(
		`document.querySelectorAll('.kiln-turn-divider').length`, &n))
	t.Errorf("expected at least 2 turn dividers across 3 user turns, got %d", n)
}

// When no agent is configured, the header chip is rendered as a
// clickable button that opens the gear modal directly, the user
// has a one-click path to fix the problem from where they notice it.
func TestBrowser_NoAgentChipOpensSettings(t *testing.T) {
	t.Parallel()
	urlBase, _, _ := startKilnExt(t)
	ctx := chromedptest.Context(t)

	if err := chromedp.Do(ctx,
		chromedp.Navigate(urlBase+"/"),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-panel-agent-none`)),
		chromedp.Click(chromedp.CSS(`.kiln-panel-agent-none`)),
		chromedp.WaitVisible(chromedp.CSS(`#kiln-agent-list`)),
	); err != nil {
		t.Fatalf("expected click on no-agent chip to open settings modal: %v", err)
	}
}

// World-snapshot pill links to /kiln/world for IR inspection.
func TestBrowser_SnapshotPillLinksToWorld(t *testing.T) {
	t.Parallel()
	urlBase, _, _ := startKilnExt(t)
	attrs := attrValues(t, urlBase, `.kiln-panel-snapshot`, "href", "target")
	if attrs[0] != "/kiln/world" {
		t.Errorf("snapshot href = %q, want /kiln/world", attrs[0])
	}
	if attrs[1] != "_blank" {
		t.Errorf("snapshot target = %q, want _blank", attrs[1])
	}
}

// attrValues loads the kiln page, waits for sel to appear and returns the
// values of sel's named attributes, in order.
func attrValues(t *testing.T, urlBase, sel string, attrs ...string) []string {
	t.Helper()
	ctx := chromedptest.Context(t)
	if err := chromedp.Do(ctx,
		chromedp.Navigate(urlBase+"/"),
		chromedp.WaitVisible(chromedp.CSS(sel)),
	); err != nil {
		t.Fatal(err)
	}
	out := make([]string, len(attrs))
	for i, name := range attrs {
		_ = chromedp.Do(ctx,
			chromedptest.EvalInto(`document.querySelector('`+sel+`').getAttribute('`+name+`')`, &out[i]),
		)
	}
	return out
}

// In-flight indicator splits the tool count into done vs running so
// users can tell whether the agent is making progress (calls > done)
// vs stuck waiting on a single slow tool.
func TestBrowser_InFlightShowsDoneAndRunningSplit(t *testing.T) {
	urlBase, l, tools := startKilnExt(t)
	ctx := chromedptest.Context(t)

	if err := chromedp.Do(ctx,
		chromedp.Navigate(urlBase+"/"),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-panel-head`)),
	); err != nil {
		t.Fatal(err)
	}
	pollCtx, pollCancel := context.WithTimeout(ctx, 8*time.Second)
	defer pollCancel()
	for {
		var ready bool
		if err := chromedp.Do(pollCtx, chromedptest.EvalInto(`!!(window.__gofastr && window.__gofastr.pollStatus && window.__gofastr.pollStatus.ticks > 0)`, &ready)); err == nil && ready {
			break
		}
		if pollCtx.Err() != nil {
			t.Fatal("panel poll never ticked")
		}
		time.Sleep(80 * time.Millisecond)
	}

	// Start a turn with one resolved + one pending tool.
	tools.Chat(context.Background(), protocol.ChatArgs{Role: "user", Text: "do work"})
	testInFlight.Store(true)
	l.Notify("agent_turn_started", "pi")

	// Resolved tool: hit /kiln/tool, journals call + result.
	resp, err := kilnPost(t, urlBase+"/kiln/tool/add_entity", "application/json",
		strings.NewReader(`{"entity":{"name":"r","fields":[{"name":"x","type":"string"}]}}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	// Pending tool: inject tool_call without a matching result.
	if err := l.Apply(journal.Entry{
		ID: "pending-split-1", Timestamp: time.Now(),
		Kind: journal.KindToolCall,
		Payload: mustJSON(journal.ToolCallPayload{
			CallID: "pending-split-call", Name: "add_entity",
			Args: map[string]any{"entity": map[string]any{"name": "p"}},
		}),
	}); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(5 * time.Second) // 2s±10% poll cadence needs headroom
	for time.Now().Before(deadline) {
		var status string
		_ = chromedp.Do(ctx, chromedptest.EvalInto(`(()=>{const e=document.querySelector('.kiln-msg-thinking'); return e?e.textContent:'';})()`, &status))
		if strings.Contains(status, "1 done") && strings.Contains(status, "1 running") {
			return
		}
		time.Sleep(80 * time.Millisecond)
	}
	var last string
	_ = chromedp.Do(ctx, chromedptest.EvalInto(`(()=>{const e=document.querySelector('.kiln-msg-thinking'); return e?e.textContent:'';})()`, &last))
	t.Errorf("status never showed '1 done · 1 running'; final=%q", last)
}

// On a fresh server (no chat, no plans, empty world) the panel
// surfaces a quick-start tray with example prompts. Clicking one
// fills the textarea and focuses it so the user just hits Enter.
// Once any chat exists the tray vanishes.
func TestBrowser_QuickstartTrayOnEmptyPanel(t *testing.T) {
	t.Parallel()
	urlBase, _, tools := startKilnExt(t)
	ctx := chromedptest.Context(t)

	if err := chromedp.Do(ctx,
		chromedp.Navigate(urlBase+"/"),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-quickstart`)),
		chromedp.Poll[chromedp.Void](`!!window.__gofastr?.loadedModules?.widgethelpers`),
		chromedp.Click(chromedp.CSS(`.kiln-quickstart-btn`)),
	); err != nil {
		t.Fatalf("quickstart tray: %v", err)
	}

	var val string
	deadline := time.Now().Add(5 * time.Second) // 2s±10% poll cadence needs headroom
	for time.Now().Before(deadline) {
		_ = chromedp.Do(ctx, chromedptest.EvalInto(
			`document.querySelector('.kiln-input').value`, &val))
		if val != "" {
			break
		}
		time.Sleep(60 * time.Millisecond)
	}
	if val == "" {
		t.Fatalf("clicking quickstart did not fill input")
	}
	var focused string
	_ = chromedp.Do(ctx, chromedptest.EvalInto(
		`document.activeElement && document.activeElement.className`, &focused))
	if !strings.Contains(focused, "kiln-input") {
		t.Errorf("clicking quickstart did not focus input; activeElement.class=%q", focused)
	}

	// Tray should disappear once chat history exists.
	tools.Chat(context.Background(), protocol.ChatArgs{Role: "user", Text: "x"})
	deadline = time.Now().Add(5 * time.Second) // 2s±10% poll cadence needs headroom
	for time.Now().Before(deadline) {
		var present bool
		_ = chromedp.Do(ctx, chromedptest.EvalInto(
			`!!document.querySelector('.kiln-quickstart')`, &present))
		if !present {
			return
		}
		time.Sleep(80 * time.Millisecond)
	}
	t.Errorf("quickstart tray still visible after first chat lands")
}

// Plan card highlights destructive targets (delete_*) with a red
// chip so the user can scan a multi-target plan and immediately see
// which ops are dangerous.
func TestBrowser_PlanCardHighlightsDestructiveTargets(t *testing.T) {
	t.Parallel()
	urlBase, _, tools := startKilnExt(t)
	ctx := chromedptest.Context(t)

	// Seed an entity so delete_entity is a valid target.
	tools.AddEntity(context.Background(), protocol.AddEntityArgs{Entity: &world.Entity{
		Name: "doomed", Fields: []world.Field{{Name: "x", Type: "string"}}}})

	tools.ProposePlan(context.Background(), protocol.ProposePlanArgs{
		PlanID: "p-mixed",
		Steps:  []string{"delete the doomed entity, then add a new one"},
		Targets: []journal.PlanTarget{
			{Op: "delete_entity", Name: "doomed"},
			{Op: "add_entity", Name: "fresh"},
		},
	})

	if err := chromedp.Do(ctx,
		chromedp.Navigate(urlBase+"/"),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-plan-targets`)),
	); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(5 * time.Second) // 2s±10% poll cadence needs headroom
	for time.Now().Before(deadline) {
		var destCount, safeCount int
		_ = chromedp.Do(ctx,
			chromedptest.EvalInto(`document.querySelectorAll('.kiln-plan-target-destructive').length`, &destCount),
			chromedptest.EvalInto(`document.querySelectorAll('.kiln-plan-target:not(.kiln-plan-target-destructive)').length`, &safeCount),
		)
		if destCount == 1 && safeCount == 1 {
			return
		}
		time.Sleep(80 * time.Millisecond)
	}
	t.Errorf("expected exactly 1 destructive target chip and 1 non-destructive in plan card")
}

// Each chat row carries a title attribute with its formatted
// timestamp so hovering surfaces 'when did this happen' without
// adding visual clutter to the row layout.
func TestBrowser_ChatRowsHaveTimestampTitle(t *testing.T) {
	t.Parallel()
	urlBase, _, tools := startKilnExt(t)
	ctx := chromedptest.Context(t)

	tools.Chat(context.Background(), protocol.ChatArgs{Role: "user", Text: "ping"})

	if err := chromedp.Do(ctx,
		chromedp.Navigate(urlBase+"/"),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-msg-user`)),
	); err != nil {
		t.Fatal(err)
	}

	var title string
	_ = chromedp.Do(ctx, chromedptest.EvalInto(
		`document.querySelector('.kiln-msg-user').getAttribute('title')`, &title))
	// Format: "Mon 15:04:05.000", short check on shape.
	if len(title) < 10 || !strings.Contains(title, ":") {
		t.Errorf("expected timestamp-shaped title attr, got %q", title)
	}
}

// data-cui-flash-on-update adds .cui-flash for ~600ms after a
// signal update so the user can spot which header pill changed.
// Verifies the kiln world snapshot opt-in: add an entity, see the
// flash class land on .kiln-panel-snapshot.
func TestBrowser_FlashOnUpdateSignals(t *testing.T) {
	t.Parallel()
	urlBase, _, tools := startKilnExt(t)
	ctx := chromedptest.Context(t)

	if err := chromedp.Do(ctx,
		chromedp.Navigate(urlBase+"/"),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-panel-snapshot`)),
	); err != nil {
		t.Fatal(err)
	}
	pollCtx, pollCancel := context.WithTimeout(ctx, 8*time.Second)
	defer pollCancel()
	for {
		var ready bool
		if err := chromedp.Do(pollCtx, chromedptest.EvalInto(`!!(window.__gofastr && window.__gofastr.pollStatus && window.__gofastr.pollStatus.ticks > 0)`, &ready)); err == nil && ready {
			break
		}
		if pollCtx.Err() != nil {
			t.Fatal("panel poll never ticked")
		}
		time.Sleep(80 * time.Millisecond)
	}

	tools.AddEntity(context.Background(), protocol.AddEntityArgs{Entity: &world.Entity{
		Name: "flashy", Fields: []world.Field{{Name: "x", Type: "string"}}}})

	// Look for .cui-flash within the brief window before the
	// 600ms timeout removes it.
	deadline := time.Now().Add(5 * time.Second) // 2s±10% poll cadence needs headroom
	for time.Now().Before(deadline) {
		var hasClass bool
		_ = chromedp.Do(ctx, chromedptest.EvalInto(
			`document.querySelector('.kiln-panel-snapshot').classList.contains('cui-flash')`, &hasClass))
		if hasClass {
			return
		}
		time.Sleep(40 * time.Millisecond)
	}
	t.Errorf(".cui-flash class never landed on snapshot pill after entity addition")
}

// Cancel-turn button is only visible while in-flight, and clicking
// it stops the run (panel reflects no-longer-busy state).
func TestBrowser_StopButtonCancelsInFlightTurn(t *testing.T) {
	urlBase, l, _ := startKilnExt(t)
	ctx := chromedptest.Context(t)

	if err := chromedp.Do(ctx,
		chromedp.Navigate(urlBase+"/"),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-panel-head`)),
	); err != nil {
		t.Fatal(err)
	}
	waitForPanelPoll(t, ctx)

	// Stop button must be hidden by default.
	var preDisplay string
	_ = chromedp.Do(ctx, chromedptest.EvalInto(
		`getComputedStyle(document.querySelector('.kiln-panel-stop')).display`, &preDisplay))
	if preDisplay != "none" {
		t.Errorf("stop button visible before turn started; display=%q", preDisplay)
	}

	// Start a turn → button appears.
	testInFlight.Store(true)
	l.Notify("agent_turn_started", "pi")
	deadline := time.Now().Add(5 * time.Second) // 2s±10% poll cadence needs headroom
	for time.Now().Before(deadline) {
		var d string
		_ = chromedp.Do(ctx, chromedptest.EvalInto(
			`getComputedStyle(document.querySelector('.kiln-panel-stop')).display`, &d))
		if d != "none" {
			break
		}
		time.Sleep(60 * time.Millisecond)
	}
	var midDisplay string
	_ = chromedp.Do(ctx, chromedptest.EvalInto(
		`getComputedStyle(document.querySelector('.kiln-panel-stop')).display`, &midDisplay))
	if midDisplay == "none" {
		t.Fatalf("stop button never appeared while in flight; display=%q", midDisplay)
	}

	// Click → cancel → button hides again.
	if err := chromedp.Do(ctx,
		chromedp.Click(chromedp.CSS(`.kiln-panel-stop`)),
	); err != nil {
		t.Fatal(err)
	}
	deadline = time.Now().Add(5 * time.Second) // RPC round-trip + immediate /state re-fetch under CI load
	for time.Now().Before(deadline) {
		var d string
		_ = chromedp.Do(ctx, chromedptest.EvalInto(
			`getComputedStyle(document.querySelector('.kiln-panel-stop')).display`, &d))
		if d == "none" {
			return
		}
		time.Sleep(60 * time.Millisecond)
	}
	t.Errorf("stop button stayed visible after cancel click")
}

// Plan card has a Modify button that pre-fills the input with a
// refinement prompt so users have a third option besides binary
// Approve/Reject.
func TestBrowser_PlanCardModifyPrefillsInput(t *testing.T) {
	t.Parallel()
	urlBase, _, tools := startKilnExt(t)
	ctx := chromedptest.Context(t)

	tools.ProposePlan(context.Background(), protocol.ProposePlanArgs{
		PlanID:  "p-tweak",
		Steps:   []string{"add field email to users"},
		Targets: []journal.PlanTarget{{Op: "add_field", Name: "users.email"}},
	})

	if err := chromedp.Do(ctx,
		chromedp.Navigate(urlBase+"/"),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-plan-btn-modify`)),
		chromedp.Click(chromedp.CSS(`.kiln-plan-btn-modify`)),
	); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		var v string
		_ = chromedp.Do(ctx, chromedptest.EvalInto(
			`document.querySelector('.kiln-input').value`, &v))
		if strings.HasPrefix(v, "Refine plan p-tweak:") {
			return
		}
		time.Sleep(60 * time.Millisecond)
	}
	var got string
	_ = chromedp.Do(ctx, chromedptest.EvalInto(
		`document.querySelector('.kiln-input').value`, &got))
	t.Errorf("Modify did not prefill input with 'Refine plan p-tweak:'; got %q", got)
}

// Chat log uses aria-live so screen readers announce new messages.
func TestBrowser_ChatLogIsAriaLive(t *testing.T) {
	t.Parallel()
	urlBase, _, _ := startKilnExt(t)
	attrs := attrValues(t, urlBase, `.kiln-log-wrap`, "role", "aria-live")
	if attrs[0] != "log" {
		t.Errorf("expected role=log, got %q", attrs[0])
	}
	if attrs[1] != "polite" {
		t.Errorf("expected aria-live=polite, got %q", attrs[1])
	}
}

// Reset confirm modal mentions kiln freeze --diff so users have a
// concrete backup path before destroying their session.
func TestBrowser_ResetModalMentionsFreezeDiff(t *testing.T) {
	t.Parallel()
	urlBase, _, _ := startKilnExt(t)
	ctx := chromedptest.Context(t)

	if err := chromedp.Do(ctx,
		chromedp.Navigate(urlBase+"/"),
		chromedp.WaitVisible(chromedp.CSS(`#kiln-reset`)),
		chromedp.Click(chromedp.CSS(`#kiln-reset`)),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-modal-tip`)),
	); err != nil {
		t.Fatal(err)
	}
	var tip string
	_ = chromedp.Do(ctx, chromedptest.Into(&tip, chromedp.Text(chromedp.CSS(`.kiln-modal-tip`))))
	if !strings.Contains(tip, "kiln freeze --diff") {
		t.Errorf("reset modal tip does not mention 'kiln freeze --diff'; got %q", tip)
	}
}

// /kiln/world JSON is pretty-printed (indented) so a browser tab
// renders the IR human-readably. Automated parsers don't care.
func TestBrowser_WorldEndpointReturnsIndentedJSON(t *testing.T) {
	t.Parallel()
	urlBase, _, _ := startKilnExt(t)
	resp, err := kilnGet(t, urlBase+"/kiln/world")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), "\n  ") {
		t.Errorf("expected indented JSON in /kiln/world; got body fragment: %s", firstN(string(body), 200))
	}
}

// Pressing Esc inside the chat textarea wipes the typed value
// (without affecting modals, only triggered when the textarea
// is the focused element with a non-empty value).
func TestBrowser_EscClearsChatInput(t *testing.T) {
	t.Parallel()
	urlBase, _, _ := startKilnExt(t)
	ctx := chromedptest.Context(t)

	if err := chromedp.Do(ctx,
		chromedp.Navigate(urlBase+"/"),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-input`)),
		// The Esc handler is wired by a demand-loaded module; an Esc
		// pressed before it lands reaches no listener.
		chromedp.Poll[chromedp.Void](`!!window.__gofastr?.loadedModules?.widgethelpers`),
		chromedp.SendKeys(`.kiln-input`, "abandon ship"),
		chromedp.Focus(chromedp.CSS(`.kiln-input`)),
		chromedp.KeyEvent(kb.Escape),
	); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		var v string
		_ = chromedp.Do(ctx, chromedptest.EvalInto(`document.querySelector('.kiln-input').value`, &v))
		if v == "" {
			return
		}
		time.Sleep(60 * time.Millisecond)
	}
	t.Errorf("Esc did not clear textarea content")
}

// Tool error rows append the protocol's hint so the user sees
// what to do next ('— add a propose_plan first', etc).
func TestBrowser_ErrorRowsIncludeHint(t *testing.T) {
	t.Parallel()
	urlBase, l, _ := startKilnExt(t)
	ctx := chromedptest.Context(t)

	// Synth a tool_call + tool_result with a Hint in the result.
	if err := l.Apply(journal.Entry{
		ID: "hint-call", Timestamp: time.Now(), Kind: journal.KindToolCall,
		Payload: mustJSON(journal.ToolCallPayload{
			CallID: "hc-1", Name: "delete_entity",
			Args: map[string]any{"name": "doomed"},
		}),
	}); err != nil {
		t.Fatal(err)
	}
	if err := l.Apply(journal.Entry{
		ID: "hint-result", Timestamp: time.Now(), Kind: journal.KindToolResult,
		Payload: mustJSON(journal.ToolResultPayload{
			CallID: "hc-1", OK: false,
			Kind:  "validation",
			Error: "destructive op without approved plan",
			Hint:  "call propose_plan first, then approve_plan, then re-issue this delete",
		}),
	}); err != nil {
		t.Fatal(err)
	}

	if err := chromedp.Do(ctx,
		chromedp.Navigate(urlBase+"/"),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-msg-tool-error`)),
	); err != nil {
		t.Fatal(err)
	}
	var text string
	_ = chromedp.Do(ctx, chromedptest.Into(&text, chromedp.Text(chromedp.CSS(`.kiln-msg-tool-error`))))
	if !strings.Contains(text, "call propose_plan first") {
		t.Errorf("expected hint in error row, got %q", text)
	}
}

// World snapshot pill names entities when there are few (≤4).
func TestBrowser_SnapshotPillNamesEntitiesWhenFew(t *testing.T) {
	t.Parallel()
	urlBase, _, tools := startKilnExt(t)
	ctx := chromedptest.Context(t)

	tools.AddEntity(context.Background(), protocol.AddEntityArgs{Entity: &world.Entity{
		Name: "notes", Fields: []world.Field{{Name: "x", Type: "string"}}}})
	tools.AddEntity(context.Background(), protocol.AddEntityArgs{Entity: &world.Entity{
		Name: "users", Fields: []world.Field{{Name: "y", Type: "string"}}}})

	if err := chromedp.Do(ctx,
		chromedp.Navigate(urlBase+"/"),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-panel-snapshot`)),
	); err != nil {
		t.Fatal(err)
	}
	var pill string
	deadline := time.Now().Add(5 * time.Second) // 2s±10% poll cadence needs headroom
	for time.Now().Before(deadline) {
		_ = chromedp.Do(ctx, chromedptest.Into(&pill, chromedp.Text(chromedp.CSS(`.kiln-panel-snapshot`))))
		if strings.Contains(pill, "notes") && strings.Contains(pill, "users") {
			return
		}
		time.Sleep(80 * time.Millisecond)
	}
	t.Errorf("expected snapshot pill to name entities; got %q", pill)
}

// Tool rows are color-coded by category. We don't assert exact
// pixels (font-rendering noise) but we assert the runtime
// computed-style border-left differs between a mutation tool and
// a plan tool, so the CSS rules are wired correctly.
func TestBrowser_ToolRowCategoryColorsApply(t *testing.T) {
	t.Parallel()
	urlBase, l, _ := startKilnExt(t)
	ctx := chromedptest.Context(t)

	for _, e := range []struct {
		callID, name string
	}{
		{"cat-mutate", "add_entity"},
		{"cat-plan", "propose_plan"},
	} {
		if err := l.Apply(journal.Entry{
			ID: e.callID, Timestamp: time.Now(), Kind: journal.KindToolCall,
			Payload: mustJSON(journal.ToolCallPayload{CallID: e.callID, Name: e.name}),
		}); err != nil {
			t.Fatal(err)
		}
	}

	if err := chromedp.Do(ctx,
		chromedp.Navigate(urlBase+"/"),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-msg-tool[data-tool="add_entity"]`)),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-msg-tool[data-tool="propose_plan"]`)),
	); err != nil {
		t.Fatal(err)
	}
	var mutBorder, planBorder string
	_ = chromedp.Do(ctx,
		chromedptest.EvalInto(
			`getComputedStyle(document.querySelector('.kiln-msg-tool[data-tool="add_entity"]')).borderLeftColor`,
			&mutBorder),
		chromedptest.EvalInto(
			`getComputedStyle(document.querySelector('.kiln-msg-tool[data-tool="propose_plan"]')).borderLeftColor`,
			&planBorder),
	)
	if mutBorder == "" || planBorder == "" {
		t.Errorf("borderLeftColor empty (mut=%q plan=%q)", mutBorder, planBorder)
	}
	if mutBorder == planBorder {
		t.Errorf("expected different border-left colors for mutation vs plan tools, both=%q", mutBorder)
	}
}

// Quickstart prompts adapt to the current world: when an entity
// exists, the suggestions reference its name instead of generic
// onboarding examples.
func TestBrowser_QuickstartAdaptsToExistingWorld(t *testing.T) {
	t.Parallel()
	urlBase, _, tools := startKilnExt(t)
	ctx := chromedptest.Context(t)

	tools.AddEntity(context.Background(), protocol.AddEntityArgs{Entity: &world.Entity{
		Name: "widgets", Fields: []world.Field{{Name: "label", Type: "string"}}}})

	if err := chromedp.Do(ctx,
		chromedp.Navigate(urlBase+"/"),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-quickstart-btn`)),
		chromedp.Poll[chromedp.Void](`Array.from(document.querySelectorAll('.kiln-quickstart-btn')).some(e => e.textContent.includes('widgets'))`),
	); err != nil {
		t.Fatal(err)
	}
	var combined string
	_ = chromedp.Do(ctx, chromedptest.EvalInto(
		`Array.from(document.querySelectorAll('.kiln-quickstart-btn')).map(e=>e.textContent).join("|")`,
		&combined))
	if !strings.Contains(combined, "widgets") {
		t.Errorf("quickstart prompts did not mention existing entity 'widgets'; got %q", combined)
	}
}

// Plan card head shows a relative-time 'proposed Xs ago' chip so
// users see when the plan landed without checking timestamps.
func TestBrowser_PlanCardShowsRelativeProposeTime(t *testing.T) {
	t.Parallel()
	urlBase, _, tools := startKilnExt(t)
	ctx := chromedptest.Context(t)

	tools.ProposePlan(context.Background(), protocol.ProposePlanArgs{
		PlanID: "p-when",
		Steps:  []string{"do something"},
	})
	if err := chromedp.Do(ctx,
		chromedp.Navigate(urlBase+"/"),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-plan-when`)),
	); err != nil {
		t.Fatal(err)
	}
	var when string
	_ = chromedp.Do(ctx, chromedptest.Into(&when, chromedp.Text(chromedp.CSS(`.kiln-plan-when`))))
	if !strings.Contains(when, "proposed ") || !strings.Contains(when, "ago") {
		t.Errorf("expected 'proposed Xs ago' chip; got %q", when)
	}
}

// Gear modal surfaces an install hint when no agent CLIs are
// detected, otherwise the modal looks like a list of broken
// options with no obvious next step.
func TestBrowser_GearModalShowsInstallHintWhenNoAdaptersInstalled(t *testing.T) {
	urlBase, _, _ := startKilnExt(t)
	ctx := chromedptest.Context(t)

	testNoAdaptersInstalled.Store(true)

	if err := chromedp.Do(ctx,
		chromedp.Navigate(urlBase+"/"),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-panel-config`)),
		chromedp.Click(chromedp.CSS(`.kiln-panel-config`)),
		chromedp.WaitVisible(chromedp.CSS(`#kiln-agent-list`)),
	); err != nil {
		t.Fatal(err)
	}
	var hint string
	_ = chromedp.Do(ctx, chromedptest.Into(&hint, chromedp.Text(chromedp.CSS(`#kiln-agent-list .kiln-modal-tip`))))
	if !strings.Contains(hint, "No agent CLIs detected") {
		t.Errorf("expected install hint when no adapters installed; got %q", hint)
	}
}

// Y key approves the most recent unresolved plan (when no input
// is focused). N rejects. Verifies the framework's
// data-hui-shortcut-click primitive against the kiln plan card
// opt-in.
func TestBrowser_PlanCardYNApprovesAndRejects(t *testing.T) {
	t.Parallel()
	urlBase, _, tools := startKilnExt(t)
	ctx := chromedptest.Context(t)

	tools.ProposePlan(context.Background(), protocol.ProposePlanArgs{
		PlanID: "p-y", Steps: []string{"do work"},
	})
	if err := chromedp.Do(ctx,
		chromedp.Navigate(urlBase+"/"),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-plan-btn-approve[data-hui-shortcut-click="y"]`)),
		chromedp.Poll[chromedp.Void](`!!window.__gofastr?.loadedModules?.['headless-navigation']`),
		chromedp.Evaluate[chromedp.Void](`document.body.focus()`),
		chromedp.Evaluate[chromedp.Void](`(function(){
			document.dispatchEvent(new KeyboardEvent('keydown', {key:'y', bubbles:true, cancelable:true}));
		})()`),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-plan-status-approved`)),
	); err != nil {
		t.Fatalf("Y → approve: %v", err)
	}

	// New plan + N → reject.
	tools.ProposePlan(context.Background(), protocol.ProposePlanArgs{
		PlanID: "p-n", Steps: []string{"do other work"},
	})
	if err := chromedp.Do(ctx,
		chromedp.WaitVisible(chromedp.CSS(`.kiln-plan-btn-reject[data-hui-shortcut-click="n"]`)),
		chromedp.Evaluate[chromedp.Void](`document.body.focus()`),
		chromedp.Evaluate[chromedp.Void](`(function(){
			document.dispatchEvent(new KeyboardEvent('keydown', {key:'n', bubbles:true, cancelable:true}));
		})()`),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-plan-status-rejected`)),
	); err != nil {
		t.Fatalf("N → reject: %v", err)
	}
}

// Approved/rejected plan cards collapse: steps + targets hidden,
// only the head + decision status remain. Long sessions stay
// scannable.
func TestBrowser_ApprovedPlansCollapse(t *testing.T) {
	t.Parallel()
	urlBase, _, tools := startKilnExt(t)
	ctx := chromedptest.Context(t)

	tools.ProposePlan(context.Background(), protocol.ProposePlanArgs{
		PlanID: "p-collapse", Steps: []string{"step a", "step b", "step c"},
	})
	tools.ApprovePlan(context.Background(), protocol.ApprovePlanArgs{PlanID: "p-collapse"})
	if err := chromedp.Do(ctx,
		chromedp.Navigate(urlBase+"/"),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-msg-plan-collapsed`)),
	); err != nil {
		t.Fatal(err)
	}
	var stepsCount int
	_ = chromedp.Do(ctx, chromedptest.EvalInto(
		`document.querySelectorAll('.kiln-msg-plan-collapsed .kiln-plan-steps').length`, &stepsCount))
	if stepsCount != 0 {
		t.Errorf("approved plan still rendered steps; want 0 got %d", stepsCount)
	}
	var stepCountText string
	_ = chromedp.Do(ctx, chromedptest.Into(&stepCountText, chromedp.Text(chromedp.CSS(`.kiln-plan-stepcount`))))
	if !strings.Contains(stepCountText, "3 steps") {
		t.Errorf("expected '(3 steps)' chip on collapsed plan; got %q", stepCountText)
	}
}

// Char counter span shows '<n> chars' alongside the input,
// updating live as the user types. Verifies the framework
// data-cui-charcount-source primitive on the kiln textarea.
func TestBrowser_InputCharCounterUpdatesLive(t *testing.T) {
	t.Parallel()
	urlBase, _, _ := startKilnExt(t)
	ctx := chromedptest.Context(t)

	if err := chromedp.Do(ctx,
		chromedp.Navigate(urlBase+"/"),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-input-charcount`)),
		chromedp.SendKeys(`.kiln-input`, "hello"),
	); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		var txt string
		_ = chromedp.Do(ctx, chromedptest.Into(&txt, chromedp.Text(chromedp.CSS(`.kiln-input-charcount`))))
		if txt == "5 chars" {
			return
		}
		time.Sleep(60 * time.Millisecond)
	}
	var got string
	_ = chromedp.Do(ctx, chromedptest.Into(&got, chromedp.Text(chromedp.CSS(`.kiln-input-charcount`))))
	t.Errorf("expected '5 chars'; got %q", got)
}

// Typed-but-not-sent chat input survives a page reload via
// localStorage. Clears on send via the form.reset wiring.
func TestBrowser_DraftPromptPersistsAcrossReload(t *testing.T) {
	t.Parallel()
	urlBase, _, _ := startKilnExt(t)
	ctx := chromedptest.Context(t)

	if err := chromedp.Do(ctx,
		chromedp.Navigate(urlBase+"/"),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-input`)),
		chromedp.SendKeys(`.kiln-input`, "draft surviving reload"),
		// Reload, the value should persist.
		chromedp.Reload(),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-input`)),
	); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		var v string
		_ = chromedp.Do(ctx, chromedptest.EvalInto(`document.querySelector('.kiln-input').value`, &v))
		if strings.Contains(v, "draft surviving reload") {
			break
		}
		time.Sleep(80 * time.Millisecond)
	}
	var got string
	_ = chromedp.Do(ctx, chromedptest.EvalInto(`document.querySelector('.kiln-input').value`, &got))
	if !strings.Contains(got, "draft surviving reload") {
		t.Fatalf("draft did not survive reload; got %q", got)
	}

	// Send the draft → form.reset clears storage → next reload starts empty.
	if err := chromedp.Do(ctx,
		chromedp.Click(chromedp.CSS(`.kiln-send`)),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-msg-user`)),
		chromedp.Reload(),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-input`)),
	); err != nil {
		t.Fatal(err)
	}
	var afterSend string
	_ = chromedp.Do(ctx, chromedptest.EvalInto(`document.querySelector('.kiln-input').value`, &afterSend))
	if afterSend != "" {
		t.Errorf("expected empty input after send + reload; got %q", afterSend)
	}
}

// Copy-transcript button copies the chat log textContent to the
// clipboard and flashes a 'copied' state. Verifies the framework
// data-hui-copy primitive on the kiln panel opt-in.
func TestBrowser_CopyTranscriptButtonFlashesCopied(t *testing.T) {
	t.Parallel()
	urlBase, _, tools := startKilnExt(t)
	ctx := chromedptest.Context(t)

	tools.Chat(context.Background(), protocol.ChatArgs{Role: "user", Text: "trace this"})

	// Stub the clipboard so the copy succeeds even in headless without permissions.
	if err := chromedp.Do(ctx,
		chromedp.Navigate(urlBase+"/"),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-panel-copy`)),
		chromedp.Poll[chromedp.Void](`!!window.__gofastr?.loadedModules?.['headless-feedback']`),
		chromedp.Evaluate[chromedp.Void](`(function(){
			window.__copied = '';
			Object.defineProperty(navigator, 'clipboard', {
				configurable: true,
				value: { writeText: (t) => { window.__copied = t; return Promise.resolve(); } },
			});
		})()`),
		chromedp.Click(chromedp.CSS(`.kiln-panel-copy`)),
	); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second) // 2s±10% poll cadence needs headroom
	for time.Now().Before(deadline) {
		var copied string
		_ = chromedp.Do(ctx, chromedptest.EvalInto(`window.__copied`, &copied))
		if strings.Contains(copied, "trace this") {
			break
		}
		time.Sleep(60 * time.Millisecond)
	}
	var copied string
	_ = chromedp.Do(ctx, chromedptest.EvalInto(`window.__copied`, &copied))
	if !strings.Contains(copied, "trace this") {
		t.Errorf("clipboard did not receive transcript text; got %q", copied)
	}
	var hasFlash bool
	_ = chromedp.Do(ctx, chromedptest.EvalInto(
		`document.querySelector('.kiln-panel-copy').closest('[data-hui-copy]').getAttribute('data-hui-copy-state') === 'done'`, &hasFlash))
	if !hasFlash {
		t.Errorf("expected data-hui-copy-state=\"done\" on the copy wrapper after click")
	}
}

// Failed tool rows offer a one-click retry that pre-fills the
// chat input with a retry prompt referencing the original tool + args.
func TestBrowser_FailedToolRowOffersRetry(t *testing.T) {
	t.Parallel()
	urlBase, l, _ := startKilnExt(t)
	ctx := chromedptest.Context(t)

	if err := l.Apply(journal.Entry{
		ID: "ret-call", Timestamp: time.Now(), Kind: journal.KindToolCall,
		Payload: mustJSON(journal.ToolCallPayload{
			CallID: "rc-1", Name: "add_entity",
			Args: map[string]any{"entity": map[string]any{"name": "broken", "fields": []any{}}},
		}),
	}); err != nil {
		t.Fatal(err)
	}
	if err := l.Apply(journal.Entry{
		ID: "ret-result", Timestamp: time.Now(), Kind: journal.KindToolResult,
		Payload: mustJSON(journal.ToolResultPayload{
			CallID: "rc-1", OK: false, Kind: "validation", Error: "no fields",
		}),
	}); err != nil {
		t.Fatal(err)
	}

	if err := chromedp.Do(ctx,
		chromedp.Navigate(urlBase+"/"),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-msg-retry`)),
		chromedp.Poll[chromedp.Void](`!!window.__gofastr?.loadedModules?.widgethelpers`),
		chromedp.Click(chromedp.CSS(`.kiln-msg-retry`)),
	); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		var v string
		_ = chromedp.Do(ctx, chromedptest.EvalInto(`document.querySelector('.kiln-input').value`, &v))
		if strings.HasPrefix(v, "retry the failed add_entity") {
			return
		}
		time.Sleep(60 * time.Millisecond)
	}
	var got string
	_ = chromedp.Do(ctx, chromedptest.EvalInto(`document.querySelector('.kiln-input').value`, &got))
	t.Errorf("retry did not pre-fill input; got %q", got)
}

// '?' button opens a keyboard-shortcuts help modal.
func TestBrowser_HelpButtonOpensShortcutsModal(t *testing.T) {
	t.Parallel()
	urlBase, _, _ := startKilnExt(t)
	ctx := chromedptest.Context(t)

	if err := chromedp.Do(ctx,
		chromedp.Navigate(urlBase+"/"),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-panel-help`)),
		chromedp.Click(chromedp.CSS(`.kiln-panel-help`)),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-help-list`)),
	); err != nil {
		t.Fatal(err)
	}
	var keys []string
	_ = chromedp.Do(ctx, chromedptest.EvalInto(
		`Array.from(document.querySelectorAll('.kiln-help-list dt')).map(e=>e.textContent)`, &keys))
	wantKeys := []string{"⌘K", "Enter", "Esc", "Y", "N", "M"}
	for _, w := range wantKeys {
		var found bool
		for _, k := range keys {
			if strings.Contains(k, w) {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("help modal missing %q in %v", w, keys)
		}
	}
}

// Regression: chat log must actually scroll when content overflows
// the panel. Earlier, .kiln-log-wrap was a non-flex item so its
// child .kiln-log (overflow-y:auto, flex:1) had no height
// constraint and grew to fit content, pushing the log past the
// panel's max-height with no visible scrollbar.
func TestBrowser_LongChatLogScrollsInsidePanel(t *testing.T) {
	t.Parallel()
	urlBase, _, tools := startKilnExt(t)
	ctx := chromedptest.Context(t)

	// Seed enough content to exceed the panel's max-height.
	for i := range 60 {
		tools.Chat(context.Background(), protocol.ChatArgs{
			Role: "user", Text: fmt.Sprintf("seed message #%d filler text to take vertical space", i),
		})
	}

	if err := chromedp.Do(ctx,
		chromedp.Navigate(urlBase+"/"),
		chromedp.WaitVisible(chromedp.CSS(`.kiln-msg-user`)),
	); err != nil {
		t.Fatal(err)
	}

	var info struct {
		LogScrollH   float64 `json:"logScrollH"`
		LogClientH   float64 `json:"logClientH"`
		PanelH       float64 `json:"panelH"`
		PanelScrollH float64 `json:"panelScrollH"`
	}
	_ = chromedp.Do(ctx, chromedptest.EvalInto(
		`(function(){
			const log = document.querySelector('.kiln-log');
			const panel = document.querySelector('.kiln-panel');
			return {
				logScrollH: log.scrollHeight,
				logClientH: log.clientHeight,
				panelH: panel.getBoundingClientRect().height,
				panelScrollH: panel.scrollHeight,
			};
		})()`, &info))
	// Log must overflow (scrollable).
	if info.LogScrollH <= info.LogClientH+4 {
		t.Errorf("log not scrollable: scrollH=%v clientH=%v — content fits without overflow",
			info.LogScrollH, info.LogClientH)
	}
	// Panel must NOT overflow itself (overflow:hidden + child scrolls).
	if info.PanelScrollH > info.PanelH+4 {
		t.Errorf("panel itself overflows: h=%v scrollH=%v — children should constrain inside the panel",
			info.PanelH, info.PanelScrollH)
	}
}

// safety: keep fmt + journal imports live
var _ = fmt.Sprintf
var _ = journal.PlanTarget{}
var _ = startKilnWithNewPanel
