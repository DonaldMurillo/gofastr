package harnesscmd

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"testing"

	xharness "github.com/DonaldMurillo/gofastr/framework/experimental/harness"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/ids"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/logging"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/profile"
)

func assertContainsAll(t *testing.T, label, out string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(out, w) {
			t.Errorf("%s missing %q\n--- preview ---\n%s", label, w, truncateFor(out, 800))
		}
	}
}

func truncateFor(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

func mustChatJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestRenderLandingIsGofastrSSR(t *testing.T) {
	assertContainsAll(t, "rendered landing", string(renderLanding("127.0.0.1:18423")),
		"<!doctype html>", `<html lang="en">`, "<title>gofastr harness</title>",
		"<h1", ">gofastr harness</h1>", "<h2", ">Endpoints</h2>", "<ul",
		"/v1/handshake", "/v1/ws?session=&lt;id&gt;", "127.0.0.1:18423",
		`class="method method-get"`, `class="method method-post"`, `class="method method-ws"`, "<small>",
	)
}

func TestRenderLandingEscapesUserContent(t *testing.T) {
	out := string(renderLanding("evil<script>alert(1)</script>"))
	if strings.Contains(out, "<script>") {
		t.Errorf("unescaped <script> in rendered landing — XSS risk:\n%s", out)
	}
	assertContainsAll(t, "escaped host", out, "&lt;script&gt;")
}

func TestRenderChatHasInteractiveControls(t *testing.T) {
	out := string(renderChat("127.0.0.1:18424", "sess_01HARNESSCHATTESTSESSIONID", "eyJhbGciOiJ...test-token"))
	assertContainsAll(t, "chat page", out,
		`id="scrollback"`, `id="input-form"`, `id="input"`, `id="layout"`, `id="sidebar"`, `id="main"`,
		`id="status-session"`, `id="status-model"`, `id="status-cost"`,
		`id="permission-modal"`, `id="perm-yes"`, `id="perm-no"`, `id="perm-tool-btn"`, `id="perm-session"`,
		`id="session-list"`, `id="quick-cmds"`,
		`name="harness-session"`, "sess_01HARNESSCHATTESTSESSIONID",
		`name="harness-token"`, "eyJhbGciOiJ...test-token",
		"new EventSource(", "/v1/sessions/", "/events?token=", "X-Harness-Token", "/input", "/permission",
		"--accent", ".bubble.user", ".bubble.assistant", ".tool-card", ".modal-panel", ".spinner",
		`href="/endpoints"`,
	)
}

func TestChatJSHasWebFeatures(t *testing.T) {
	out := string(renderChat("h", "sess_x", "tok"))
	for label, fp := range map[string]string{
		"1. message bubbles":        ".bubble.user",
		"2. session sidebar":        "refreshSessions",
		"3. collapsible tool cards": "tool-card",
		"4. live cost meter":        "bumpCost",
		"5. permission modal":       "openPermissionModal",
		"6. inline diff preview":    "renderDiff",
		"7. markdown rendering":     "renderMarkdown",
		"8. spinner during think":   "className = 'spinner'",
		"9. copy buttons":           "makeCopyBtn",
		"10. history pane":          "session-item",
	} {
		if !strings.Contains(out, fp) {
			t.Errorf("feature missing — %s — fingerprint %q not in served HTML", label, fp)
		}
	}
}

func TestChatJSRegistersEventListeners(t *testing.T) {
	out := string(renderChat("h", "sess_x", "tok"))
	assertContainsAll(t, "chat JS", out,
		"'TextDelta'", "'ThinkingDelta'", "'ToolCallStarted'", "'ToolResult'",
		"'TurnEnded'", "'PermissionRequested'", "'Error'", "addEventListener(k, handleEvent)",
	)
}

func TestChatJSSendsContentAsArray(t *testing.T) {
	out := string(renderChat("h", "sess_x", "tok"))
	if strings.Contains(out, "{ blocks:") || strings.Contains(out, "blocks: [") {
		t.Errorf("chat JS still wraps content in {blocks: ...} — server expects flat array.")
	}
	assertContainsAll(t, "chat JS", out, "content: [{ type: 'text'")
}

func TestRenderChatEscapesSession(t *testing.T) {
	out := string(renderChat("h", "sess<x>", "tok"))
	if strings.Contains(out, "<x>") && !strings.Contains(out, "&lt;x&gt;") {
		t.Errorf("session string not escaped in chat page:\n%s", out)
	}
}

func TestChatJSHasDiffRendererClasses(t *testing.T) {
	assertContainsAll(t, "chat page diff", string(renderChat("h", "sess_x", "tok")),
		"renderDiff", "diff-add", "diff-del", "diff-hunk", "detectDiff",
	)
}

func TestChatHasAllowAlwaysButton(t *testing.T) {
	assertContainsAll(t, "permission modal", string(renderChat("h", "sess_x", "tok")),
		`id="perm-always"`, `>Allow always</button>`, `answerPermission('allow', 'always')`,
	)
}

func TestChatHasTaskPanel(t *testing.T) {
	assertContainsAll(t, "task-panel", string(renderChat("h", "sess_x", "tok")),
		`id="task-panel"`, "refreshTasks", "/v1/sessions/' + SESSION + '/tasks",
		`data-status="in_progress"`, `data-status="completed"`, `data-status="pending"`,
	)
}

func TestChatJSDoesNotOverEscape(t *testing.T) {
	out := string(renderChat("h", "sess_x", "tok"))
	badInRegex := regexp.MustCompile(`/[^/\n]*\\\\[snStdwbW*+.\\][^/\n]*/`)
	if loc := badInRegex.FindStringIndex(out); loc != nil {
		start, end := max(0, loc[0]-30), min(len(out), loc[1]+30)
		t.Errorf("over-escaped regex literal in served JS.\nContext: …%s…", out[start:end])
	}
	badInString := regexp.MustCompile(`split\(\s*'\\\\[nrt]\s*'\s*\)`)
	if loc := badInString.FindStringIndex(out); loc != nil {
		t.Errorf("over-escaped string literal in served JS: %s", out[loc[0]:loc[1]])
	}
}

func TestChatJSParsesAsValidJS(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not available; relying on TestChatJSDoesNotOverEscape")
	}
	cmd := exec.Command("node", "--check", "-")
	cmd.Stdin = strings.NewReader(chatJS)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Errorf("chatJS failed node --check syntax validation:\n%s", string(out))
	}
}

func TestChatMarkdownKeepsModelOutputInert(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not available; TestChatJSParsesAsValidJS carries the same environment gate")
	}
	start, end := strings.Index(chatJS, "function esc("), strings.Index(chatJS, "function makeCopyBtn(")
	if start < 0 || end < 0 || end <= start {
		t.Fatalf("could not extract esc/renderMarkdown from chatJS (start=%d end=%d)", start, end)
	}
	payloads := []string{
		`<img src=x onerror=PWN()>`,
		`<script>PWN()</script>`,
		`[click me](javascript:PWN())`,
		`https://ok.test/a" onmouseover="PWN()`,
		`https://x.test/"onmouseover="PWN()"`,
		"```html\n<img src=x onerror=PWN()>\n```",
	}
	script := `
const chunk = ` + mustChatJSON(t, chatJS[start:end]) + `;
eval(chunk);
const payloads = ` + mustChatJSON(t, payloads) + `;
const allowed = /<\/?(a|code|pre|strong|em|h[1-6]|ul|li|p|br)(\s[^>]*)?>/g;
const problems = [];
for (const p of payloads) {
  const out = renderMarkdown(p);
  if (out.replace(allowed, '').includes('<')) problems.push({payload: p, out, why: 'unescaped < from payload'});
  for (const tag of out.matchAll(allowed)) {
    const attrs = tag[2] || '';
    const attr = /\s*([^\s"'>\/=]+)(?:="([^"]*)")?/y;
    let i = 0;
    while (/\S/.test(attrs.slice(i))) {
      attr.lastIndex = i;
      const m = attr.exec(attrs);
      if (!m) { problems.push({payload: p, out, why: 'unparsed attribute text: ' + attrs.slice(i)}); break; }
      if (!['href', 'target', 'rel'].includes(m[1])) problems.push({payload: p, out, why: 'attribute ' + m[1] + ' in a renderer tag'});
      i = attr.lastIndex;
    }
  }
  for (const href of out.matchAll(/href="([^"]*)"/g)) {
    if (!/^https?:\/\//.test(href[1])) problems.push({payload: p, out, why: 'href not http(s): ' + href[1]});
  }
}
if (problems.length) { console.error(JSON.stringify(problems)); process.exit(1); }
console.error('OK');
`
	out, err := exec.Command(node, "-e", script).CombinedOutput()
	if err != nil {
		t.Fatalf("SECURITY: [chat-xss] model output reached markup in the token-bearing chat page: %s\n%s", err, out)
	}
	if !strings.Contains(string(out), "OK") {
		t.Fatalf("node harness did not report success: %s", out)
	}
}

func TestChatPageRefusesFraming(t *testing.T) {
	for _, path := range []string{"/", "/endpoints"} {
		rec := httptest.NewRecorder()
		chatPage(rec, httptest.NewRequest(http.MethodGet, path, nil), ids.NewSessionID(), "frame-test-token") // not-a-secret: synthetic fixture
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: setup broken: status %d", path, rec.Code)
		}
		if got := rec.Header().Get("X-Frame-Options"); got != "DENY" {
			t.Errorf("%s: X-Frame-Options = %q, want DENY", path, got)
		}
		if csp := rec.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "frame-ancestors 'none'") {
			t.Errorf("%s: Content-Security-Policy = %q, want frame-ancestors 'none'", path, csp)
		}
	}
}

func TestChatPageRedNoStore(t *testing.T) {
	const token = "red-harness-token-canary" // not-a-secret: synthetic fixture
	rec := httptest.NewRecorder()
	chatPage(rec, httptest.NewRequest(http.MethodGet, "/", nil), ids.NewSessionID(), token)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), token) {
		t.Fatalf("setup broken: status %d", rec.Code)
	}
	if cc := rec.Header().Get("Cache-Control"); !strings.Contains(cc, "no-store") {
		t.Errorf("SECURITY: [harness-chatpage-nostore] Cache-Control %q missing no-store", cc)
	}
}

func TestChatPageCarriesTheTokenInAMetaTag(t *testing.T) {
	out := string(renderChat("127.0.0.1:1", "sess_meta", "meta-token")) // not-a-secret: synthetic fixture
	for _, name := range []string{"harness-session", "harness-token"} {
		if !regexp.MustCompile(`<meta [^>]*name="` + name + `"[^>]*>`).MatchString(out) {
			t.Errorf("no meta tag named %s in the chat page", name)
		}
	}
	if !regexp.MustCompile(`<meta [^>]*content="meta-token"[^>]*>`).MatchString(out) {
		t.Error("the token is not carried in a meta tag")
	}
}

func TestChatJSEscapeDenies(t *testing.T) {
	if !strings.Contains(chatJS, "if (e.key === 'Escape' && !permModal.classList.contains('hidden')) {\n      answerPermission('deny', 'once');") {
		t.Fatal("Escape on an open permission modal must answer deny, once")
	}
}

func TestChatPageHandler(t *testing.T) {
	sess := ids.NewSessionID()
	for _, tc := range []struct {
		path string
		code int
		want string
	}{
		{"/", http.StatusOK, "gofastr harness"},
		{"/endpoints", http.StatusOK, ""},
		{"/nope", http.StatusNotFound, ""},
	} {
		rec := httptest.NewRecorder()
		chatPage(rec, httptest.NewRequest(http.MethodGet, tc.path, nil), sess, "tok")
		if rec.Code != tc.code || (tc.want != "" && !strings.Contains(rec.Body.String(), tc.want)) {
			t.Fatalf("%s: code=%d want %d", tc.path, rec.Code, tc.code)
		}
	}
}

func TestListenRefusesNonLoopback(t *testing.T) {
	for _, addr := range []string{"0.0.0.0:0", ":0"} {
		if ln, err := listenLoopback(addr); err == nil {
			ln.Close()
			t.Fatalf("listenLoopback(%q) bound a non-loopback address", addr)
		}
	}
	if ip := lanIP(); ip != "" {
		if ln, err := listenLoopback(net.JoinHostPort(ip, "0")); err == nil {
			ln.Close()
			t.Fatalf("listenLoopback bound the LAN address %s", ip)
		}
	}
	for _, addr := range []string{"127.0.0.1:0", "localhost:0"} {
		ln, err := listenLoopback(addr)
		if err != nil {
			t.Fatalf("listenLoopback(%q): %v", addr, err)
		}
		ln.Close()
	}
	probe, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	port := strconv.Itoa(probe.Addr().(*net.TCPAddr).Port)
	probe.Close()
	if ln, err := listenLoopback("0.0.0.0:" + port); err == nil {
		ln.Close()
		t.Fatal("wildcard bind accepted")
	}
	again, err := net.Listen("tcp", "0.0.0.0:"+port)
	if err != nil {
		t.Fatalf("refused bind kept port %s: %v", port, err)
	}
	again.Close()
}

func TestHTTPListenerRefusesWildcard(t *testing.T) {
	_, _, _, err := startHTTPListener(nil, ids.NewSessionID(), "0.0.0.0:0")
	if err == nil || !strings.Contains(err.Error(), "not a loopback address") {
		t.Fatalf("startHTTPListener on 0.0.0.0: err = %v, want the loopback refusal", err)
	}
}

func lanIP() string {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return ""
	}
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && !n.IP.IsLoopback() && n.IP.To4() != nil {
			return n.IP.String()
		}
	}
	return ""
}

func doAuthGet(t *testing.T, url, token, path, host, origin string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, url+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = host
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b)
}

func doWSUpgrade(t *testing.T, url string, sess ids.SessionID, token, host string) int {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, url+"/v1/ws?session="+string(sess)+"&token="+token, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = host
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "websocket")
	req.Header.Set("Sec-WebSocket-Version", "13")
	req.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	return res.StatusCode
}

func TestHTTPListenerPinsTheBoundAuthority(t *testing.T) {
	t.Setenv("GOFASTR_HARNESS_MACHINE_KEY", "")
	prof, err := profile.Embedded("default")
	if err != nil {
		t.Fatal(err)
	}
	h, err := xharness.New(xharness.Config{
		Profile: prof, WorkingDir: t.TempDir(), XDGConfig: t.TempDir(), XDGState: t.TempDir(),
		Logger: logging.New(nil, logging.LevelWarn), CredstorePass: "listener-pass",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer h.Shutdown()
	sess, err := h.CreateSession(h.Providers[0], "m")
	if err != nil {
		t.Fatal(err)
	}
	url, token, shutdown, err := startHTTPListener(h, sess, "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer shutdown()
	bound := strings.TrimPrefix(url, "http://")
	rebound := "rebound.example:" + strings.Split(bound, ":")[1]

	for _, tc := range []struct {
		name, path, host, origin string
		wantCode                 int
		wantTok, forbidTok       bool
	}{
		{"chat bound", "/", bound, "", http.StatusOK, true, false},
		{"chat rebound", "/", rebound, "", http.StatusForbidden, false, true},
		{"REST bound", "/v1/sessions", bound, "", http.StatusOK, false, false},
		{"REST rebound", "/v1/sessions", "rebound.example", "", http.StatusForbidden, false, false},
		{"REST cross-origin", "/v1/sessions", bound, "http://evil.example", http.StatusForbidden, false, false},
	} {
		code, body := doAuthGet(t, url, token, tc.path, tc.host, tc.origin)
		if code != tc.wantCode || (tc.wantTok && !strings.Contains(body, token)) || (tc.forbidTok && strings.Contains(body, token)) {
			t.Errorf("%s: code=%d want %d, hasTok=%v", tc.name, code, tc.wantCode, strings.Contains(body, token))
		}
	}
	for _, tc := range []struct {
		name, host string
		want       int
	}{
		{"WS bound", bound, http.StatusSwitchingProtocols},
		{"WS rebound", rebound, http.StatusForbidden},
	} {
		if code := doWSUpgrade(t, url, sess, token, tc.host); code != tc.want {
			t.Errorf("%s: code=%d want %d", tc.name, code, tc.want)
		}
	}
}
