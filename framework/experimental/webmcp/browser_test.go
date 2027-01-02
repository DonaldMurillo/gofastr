package webmcp

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/internal/browserpath"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

const wantBrowserTools = "broken,echo_upper,get_app_instructions,grouped_probe,proto_probe,search"

type webmcpServer struct {
	srv          *httptest.Server
	mu           sync.Mutex
	echoBody     string
	echoHdr      http.Header
	searchQ      string
	searchSource string
	echoStarted  chan struct{}
	echoCanceled chan struct{}
}

func newWebmcpServer(t *testing.T, opts ...MountOption) *webmcpServer {
	t.Helper()
	ws := &webmcpServer{echoStarted: make(chan struct{}, 1), echoCanceled: make(chan struct{}, 1)}
	rt := router.New()
	rt.Post("/api/echo", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		ws.mu.Lock()
		ws.echoBody, ws.echoHdr = string(b), r.Header.Clone()
		ws.mu.Unlock()
		var in struct {
			Msg string `json:"msg"`
		}
		_ = json.Unmarshal(b, &in)
		if in.Msg == "wait-for-abort" {
			ws.echoStarted <- struct{}{}
			<-r.Context().Done()
			ws.echoCanceled <- struct{}{}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"msg": strings.ToUpper(in.Msg)})
	}))
	rt.Get("/api/search", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws.mu.Lock()
		ws.searchQ, ws.searchSource = r.URL.Query().Get("q"), r.URL.Query().Get("source")
		ws.mu.Unlock()
		fmt.Fprintf(w, `{"hits":["%s-1"]}`, r.URL.Query().Get("q"))
	}))
	rt.Post("/api/broken", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "boom", http.StatusInternalServerError) }))

	h := New(WithInstructions("Probe the scene before mutating it."))
	h.Group("scene", WithDescription("Scene tools."))
	for _, tl := range []Tool{
		{Name: "echo_upper", Description: "Uppercases msg.", InputSchema: json.RawMessage(`{"type":"object","properties":{"msg":{"type":"string"}},"required":["msg"]}`), Method: http.MethodPost, Path: "/api/echo"},
		{Name: "search", Description: "Searches by q.", InputSchema: json.RawMessage(`{"type":"object","properties":{"q":{"type":"string"}},"required":["q"]}`), Method: http.MethodGet, Path: "/api/search?source=baked", ReadOnlyHint: true, UntrustedContentHint: true, ConsequentialHint: true, Debugging: true},
		{Name: "broken", Description: "Always fails server-side.", Method: http.MethodPost, Path: "/api/broken"},
		{Name: "proto_probe", Description: "Schema stress: own __proto__ property.", InputSchema: json.RawMessage(`{"type":"object","properties":{"__proto__":{"type":"string"}}}`), Method: http.MethodPost, Path: "/api/echo"},
		{Name: "grouped_probe", Group: "scene", Description: "Schema stress: group, examples, output schema.", InputSchema: json.RawMessage(`{"type":"object","properties":{"msg":{"type":"string"}},"required":["msg"]}`), Examples: []Example{{Summary: "Shout a message", Input: json.RawMessage(`{"msg":"hello"}`)}}, OutputSchema: json.RawMessage(`{"type":"object","properties":{"msg":{"type":"string"}}}`), Method: http.MethodPost, Path: "/api/echo"},
	} {
		must(t, h.Register(tl))
	}
	scriptURL, err := h.Mount(rt, nil, append(opts, WithBridgeDebug())...)
	must(t, err)
	rt.Get("/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: "session", Value: "user-42", Path: "/"})
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "script-src 'self'")
		fmt.Fprintf(w, `<!doctype html><html><head><title>webmcp e2e</title><meta name="csrf-token" content=%q><script defer src=%q></script></head><body><h1>webmcp</h1></body></html>`,
			middleware.TokenFromContext(r.Context()), scriptURL)
	}))
	ws.srv = httptest.NewServer(middleware.CSRF(middleware.CSRFConfig{SecretKey: []byte("webmcp-e2e-test-key")})(rt))
	t.Cleanup(ws.srv.Close)
	return ws
}

func webmcpBrowserCtx(t *testing.T, native bool) context.Context {
	t.Helper()
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	execPath, ok := browserpath.Find()
	if !ok {
		t.Skip("browser E2E requires Chrome, Chromium, or Edge")
	}
	feature := "disable-blink-features"
	if native {
		feature = "enable-blink-features"
	}
	opts := append(chromedp.DefaultExecAllocatorOptions[:],
		chromedp.ExecPath(execPath), chromedp.Flag("headless", true), chromedp.Flag("disable-gpu", true),
		chromedp.Flag("no-sandbox", true), chromedp.WSURLReadTimeout(90*time.Second),
		chromedp.StartTimeout(90*time.Second), chromedp.Flag(feature, "WebMCP"))
	allocCtx, allocCancel := chromedp.NewExecAllocator(context.Background(), opts...)
	t.Cleanup(allocCancel)
	ctx, cancel := chromedp.NewContext(allocCtx)
	t.Cleanup(cancel)
	ctx, tcancel := context.WithTimeout(ctx, 90*time.Second)
	t.Cleanup(tcancel)
	return ctx
}

func openNativeWebMCP(t *testing.T, ws *webmcpServer) context.Context {
	t.Helper()
	ctx := webmcpBrowserCtx(t, true)
	must(t, chromedp.Do(ctx, chromedp.Navigate(ws.srv.URL+"/")))
	var has bool
	must(t, chromedp.Do(ctx, chromedptest.EvalInto(`("modelContext" in document) || ("modelContext" in navigator)`, &has)))
	if !has {
		t.Skip("modelContext absent; browser predates WebMCP (needs Chromium 146+)")
	}
	waitForTools(t, ctx, wantBrowserTools)
	return ctx
}

func waitForTools(t *testing.T, ctx context.Context, want string) {
	t.Helper()
	var names string
	for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		must(t, evalAwait(ctx, `(document.modelContext || navigator.modelContext).getTools().then(ts => ts.map(t => t.name).sort().join(","))`, &names))
		if names == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("tools never registered; getTools() = %q, want %q", names, want)
		}
	}
}

func evalAwait(ctx context.Context, expr string, out *string) error {
	return chromedp.Do(ctx, chromedptest.EvalInto(expr, out, chromedp.EvalAwaitPromise))
}

func execTool(t *testing.T, ctx context.Context, name, input string, wantErr bool, wantText string) {
	t.Helper()
	var raw string
	must(t, evalAwait(ctx, chromedptest.WebMCPExecuteExpr(name, input), &raw))
	var res struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		IsError bool `json:"isError"`
	}
	must(t, json.Unmarshal([]byte(raw), &res))
	if res.IsError != wantErr || len(res.Content) != 1 || res.Content[0].Type != "text" || !strings.Contains(res.Content[0].Text, wantText) {
		t.Fatalf("%s(%s): isError=%v content=%+v", name, input, res.IsError, res.Content)
	}
}

func TestBridgeRegistersAndExecutesTools(t *testing.T) {
	ws := newWebmcpServer(t)
	ctx := openNativeWebMCP(t, ws)
	var dbg string
	must(t, chromedp.Do(ctx, chromedptest.EvalInto(`JSON.stringify(window.__gofastrWebMCP)`, &dbg)))
	if want := `{"supported":true,"attempted":6,"registered":6,"failed":[],"lastStatus":""}`; dbg != want {
		t.Fatalf("debug state = %s, want %s", dbg, want)
	}
	execTool(t, ctx, InstructionsToolName, `{}`, false, `{"instructions":"Probe the scene before mutating it."}`)
	execTool(t, ctx, "echo_upper", `{msg:"hi"}`, false, `{"msg":"HI"}`)
	ws.mu.Lock()
	if ws.echoBody != `{"msg":"hi"}` || !strings.Contains(ws.echoHdr.Get("Cookie"), "session=user-42") || ws.echoHdr.Get(MarkerHeader) != "1" || ws.echoHdr.Get("X-CSRF-Token") == "" {
		t.Fatalf("echo mismatch: body=%q hdr=%v", ws.echoBody, ws.echoHdr)
	}
	ws.mu.Unlock()
	execTool(t, ctx, "search", `{q:"gopher", source:"agent"}`, false, `{"hits":["gopher-1"]}`)
	ws.mu.Lock()
	if ws.searchQ != "gopher" || ws.searchSource != "agent" {
		t.Fatalf("search saw q=%q source=%q", ws.searchQ, ws.searchSource)
	}
	ws.mu.Unlock()
	execTool(t, ctx, "search", `{q:"nulltest", source:null}`, false, `{"hits":["nulltest-1"]}`)
	ws.mu.Lock()
	if ws.searchSource != "baked" {
		t.Fatalf("null input clobbered source=%q", ws.searchSource)
	}
	ws.mu.Unlock()
	execTool(t, ctx, "broken", `{}`, true, "boom")
	must(t, chromedp.Do(ctx, chromedptest.EvalInto(`window.__gofastrWebMCP.lastStatus`, &dbg)))
	if dbg != "http_500" {
		t.Fatalf("debug lastStatus = %q, want http_500", dbg)
	}
	checkStaticPageGetsNoBridge(t, ctx)
}

func checkStaticPageGetsNoBridge(t *testing.T, ctx context.Context) {
	t.Helper()
	var src string
	must(t, evalAwait(ctx, `fetch([...document.scripts].find((s) => s.src.includes("webmcp")).src).then((r) => r.text())`, &src))
	for attr, want := range map[string]string{"data-other": "object", "data-cui-static": "undefined"} {
		var got string
		must(t, chromedp.Do(ctx, chromedptest.EvalInto(`document.documentElement.setAttribute("`+attr+`", ""); delete window.__gofastrWebMCP; `+src+`; document.documentElement.removeAttribute("`+attr+`"); typeof window.__gofastrWebMCP`, &got)))
		if got != want {
			t.Fatalf("bridge on a page with %s: debug state is %s, want %s", attr, got, want)
		}
	}
}

func TestStandalonePolyfill(t *testing.T) {
	for _, tc := range []struct {
		name   string
		native bool
		opts   []MountOption
	}{
		{name: "disabled"},
		{name: "polyfilled", opts: []MountOption{WithPolyfill()}},
		{name: "preserves_native", native: true, opts: []MountOption{WithPolyfill()}},
	} {
		t.Run(tc.name, func(t *testing.T) { checkStandalonePolyfill(t, tc.native, tc.opts) })
	}
}

func checkStandalonePolyfill(t *testing.T, native bool, opts []MountOption) {
	ws := newWebmcpServer(t, opts...)
	ctx := webmcpBrowserCtx(t, native)
	must(t, chromedp.Do(ctx, chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
		_, err := chromedp.Call(ctx, page.AddScriptToEvaluateOnNewDocument, page.AddScriptToEvaluateOnNewDocumentParams{
			Source: `window.beforeBridge = document.modelContext || navigator.modelContext;`,
		})
		return err
	}), chromedp.Navigate(ws.srv.URL+"/")))
	var state struct{ Before, After, Same bool }
	must(t, chromedp.Do(ctx, chromedptest.EvalInto(`(() => { const c = document.modelContext || navigator.modelContext; return {before: !!window.beforeBridge, after: !!c, same: window.beforeBridge === c}; })()`, &state)))
	if native && !state.Before {
		t.Skip("Chromium build does not expose native WebMCP")
	}
	if state.Before != native || state.After != (len(opts) > 0) || (native && !state.Same) {
		t.Fatalf("unexpected context state: %+v", state)
	}
	if len(opts) == 0 {
		return
	}
	waitForTools(t, ctx, wantBrowserTools)
	if !native {
		assertPolyfillHints(t, ctx)
	}
	execTool(t, ctx, "echo_upper", `{msg:"fallback"}`, false, `{"msg":"FALLBACK"}`)
	ws.mu.Lock()
	hdr := ws.echoHdr
	ws.mu.Unlock()
	if !strings.Contains(hdr.Get("Cookie"), "session=user-42") || hdr.Get("X-CSRF-Token") == "" || hdr.Get(MarkerHeader) != "1" {
		t.Fatal("tool call lost cookie, CSRF token, or invocation marker")
	}
}

func assertPolyfillHints(t *testing.T, ctx context.Context) {
	t.Helper()
	var hints struct{ ReadOnlyHint, UntrustedContentHint, ConsequentialHint, Debugging bool }
	must(t, chromedp.Do(ctx, chromedptest.EvalInto(`(async () => (await document.modelContext.getTools()).find(t => t.name === "search").annotations)()`, &hints, chromedp.EvalAwaitPromise)))
	if !hints.ReadOnlyHint || !hints.UntrustedContentHint || !hints.ConsequentialHint || !hints.Debugging {
		t.Fatalf("tool annotations lost: %+v", hints)
	}
}

func TestPolyfillCancelsInFlightRequest(t *testing.T) {
	ws := newWebmcpServer(t, WithPolyfill())
	ctx := webmcpBrowserCtx(t, false)
	must(t, chromedp.Do(ctx, chromedp.Navigate(ws.srv.URL+"/")))
	waitForTools(t, ctx, wantBrowserTools)
	must(t, chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](`(() => {
		const c = document.modelContext;
		window.toolAbort = new AbortController();
		window.toolInvocation = c.getTools().then(ts => c.executeTool(ts.find(t => t.name === 'echo_upper'), {msg: 'wait-for-abort'}, {signal: window.toolAbort.signal})).then(() => 'resolved', err => err.name);
	})()`)))
	waitChan(t, ws.echoStarted, "tool never reached the endpoint")
	var result string
	must(t, evalAwait(ctx, `(window.toolAbort.abort(), window.toolInvocation)`, &result))
	if result != "AbortError" {
		t.Fatalf("canceled invocation returned %q", result)
	}
	waitChan(t, ws.echoCanceled, "invocation canceled without canceling the HTTP request")
}

func waitChan(t *testing.T, ch <-chan struct{}, msg string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatal(msg)
	}
}

func TestBridgeReadsCSRFMetaAtDispatchTime(t *testing.T) {
	ws := newWebmcpServer(t)
	ctx := openNativeWebMCP(t, ws)
	var token string
	must(t, chromedp.Do(ctx, chromedptest.EvalInto(`(() => { const m = document.querySelector('meta[name="csrf-token"]'); const v = m.content; m.remove(); return v; })()`, &token)))
	if token == "" {
		t.Fatal("page rendered an empty CSRF token")
	}
	execTool(t, ctx, "echo_upper", `{msg:"blocked"}`, true, "csrf")
	var ok bool
	must(t, chromedp.Do(ctx, chromedptest.EvalInto(fmt.Sprintf(`(() => { const m = document.createElement('meta'); m.name = 'csrf-token'; m.content = %q; document.head.appendChild(m); return true; })()`, token), &ok)))
	execTool(t, ctx, "echo_upper", `{msg:"ok"}`, false, `{"msg":"OK"}`)
}
