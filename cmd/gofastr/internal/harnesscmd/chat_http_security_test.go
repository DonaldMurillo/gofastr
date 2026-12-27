package harnesscmd

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/core/bom"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
	xharness "github.com/DonaldMurillo/gofastr/framework/experimental/harness"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/ids"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/logging"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/profile"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/secrets"
	"github.com/DonaldMurillo/gofastr/internal/fileperm/filepermtest"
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

type cannedModel struct{ answers []string }

func (m *cannedModel) RoundTrip(req *http.Request) (*http.Response, error) {
	answer, status := "", http.StatusUnauthorized
	if len(m.answers) > 0 {
		answer, m.answers = m.answers[0], m.answers[1:]
	}
	if answer != "" {
		status = http.StatusOK
	}
	return &http.Response{StatusCode: status, Header: http.Header{}, Request: req, Body: io.NopCloser(strings.NewReader(answer))}, nil
}

type modelFunc func(*http.Request) (*http.Response, error)

func (f modelFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

const (
	refused = ""
	cutOff  = `data: {"choices":[{"delta":{"content":"half an ans"}}]}` + "\n\n"
)

func says(text string) string {
	return `data: {"choices":[{"delta":{"content":"` + text + `"},"finish_reason":"stop"}]}` + "\n\ndata: [DONE]\n\n"
}

func harnessRun(t *testing.T, args []string, answers ...string) (code int, stdout, stderr string) {
	t.Helper()
	home := credsHome(t)
	t.Setenv("ZAI_API_KEY", "test-key")
	t.Setenv("OPENROUTER_API_KEY", "")
	t.Chdir(home)
	saved := http.DefaultTransport
	http.DefaultTransport = &cannedModel{answers: answers}
	t.Cleanup(func() { http.DefaultTransport = saved })
	stdout = clitest.CovT_capStdout(t, func() {
		stderr = clitest.CovT_capStderr(t, func() { code = clitest.CovT_capExit(t, func() { RunHarness(args) }) })
	})
	return code, stdout, stderr
}

func covT_env(t *testing.T, e control.Event) control.EventEnvelope {
	t.Helper()
	env, err := control.EncodeEvent(1, e, ids.NewSessionID(), ids.NewClientID(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return env
}

func streamEvents(t *testing.T, evs ...control.Event) (stdout, stderr string) {
	t.Helper()
	ch := make(chan control.EventEnvelope, len(evs))
	for _, e := range evs {
		ch <- covT_env(t, e)
	}
	close(ch)
	stderr = clitest.CovT_capStderr(t, func() { stdout = clitest.CovT_capStdout(t, func() { streamOneTurn(ch) }) })
	return stdout, stderr
}

func TestREPLTranscriptScrubTerminal(t *testing.T) {
	clean, _ := streamEvents(t, control.TextDelta{Text: "Hello world 100%"}, control.TurnEnded{})
	if !strings.Contains(clean, "Hello world 100%") {
		t.Fatalf("fixture check: clean transcript text was dropped: %q", clean)
	}
	for _, shape := range []struct{ name, payload string }{
		{"osc52 clipboard via ESC", "\x1b]52;c;aG90IGNsaXBib2FyZA==\x07"},
		{"csi-8bit alt screen", "\u009b?1049h"},
		{"rlo display reorder", "safe;\u202E;rm -rf ~"},
		{"zero-width smuggle", "ap\u200Bprove\uFEFF"},
	} {
		out, _ := streamEvents(t, control.TextDelta{Text: shape.payload}, control.TurnEnded{})
		for _, bad := range []rune{'\x1b', '\u009b', '\u009d', '\u202E', '\u200B', '\uFEFF'} {
			if strings.ContainsRune(out, bad) {
				t.Errorf("SECURITY: [injection] %s: hostile rune %#04x reached terminal via streamOneTurn", shape.name, bad)
			}
		}
	}
}

func TestStreamOneTurnTextThenEnd(t *testing.T) {
	if out, _ := streamEvents(t, control.TextDelta{Text: "hello"}, control.TurnEnded{}); !strings.Contains(out, "hello") {
		t.Fatalf("expected streamed text, got %q", out)
	}
}

func TestStreamOneTurnErrorEvent(t *testing.T) {
	out, errOut := streamEvents(t, control.Error{Reason: "boom", Message: "bad"}, control.TextDelta{Text: "after-error"})
	if !strings.Contains(errOut, "[error]") || !strings.Contains(errOut, "bad") {
		t.Fatalf("error event should be reported on stderr, got %q", errOut)
	}
	if strings.Contains(out, "after-error") {
		t.Fatalf("turn should end at error, kept streaming: %q", out)
	}
}

func TestIsTTY(t *testing.T) {
	if isTTY(nil) {
		t.Fatal("nil file is not a tty")
	}
	f, err := os.CreateTemp(t.TempDir(), "x")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if isTTY(f) {
		t.Fatal("temp file should not be a tty")
	}
}

func readDailyLog(t *testing.T, dir string) string {
	t.Helper()
	files, _ := filepath.Glob(filepath.Join(dir, "log", "harness-*.log"))
	if len(files) != 1 {
		t.Fatalf("want one daily log file under %s/log, got %v", dir, files)
	}
	b, _ := os.ReadFile(files[0])
	return string(b)
}

func TestBuildLogger(t *testing.T) {
	dir := t.TempDir()
	quiet := clitest.CovT_capStderr(t, func() {
		l, closeLog := buildLogger(dir, false, "")
		defer closeLog()
		l.Info("info-line")
		l.Debug("debug-line")
	})
	if got := readDailyLog(t, dir); !strings.Contains(got, "info-line") || strings.Contains(got, "debug-line") || quiet != "" {
		t.Fatalf("default logger file=%q stderr=%q", got, quiet)
	}
	dir = t.TempDir()
	errOut := clitest.CovT_capStderr(t, func() {
		l, closeLog := buildLogger(dir, true, "engine=debug")
		defer closeLog()
		l.WithComponent("engine").Debug("engine-debug")
		l.WithComponent("other").Debug("other-debug")
	})
	for name, got := range map[string]string{"file": readDailyLog(t, dir), "stderr": errOut} {
		if !strings.Contains(got, "engine-debug") || strings.Contains(got, "other-debug") {
			t.Fatalf("%s: engine=debug override should apply to engine only: %q", name, got)
		}
	}
}

func TestMustGetwd(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	clitest.CovT_chdir(t, dir)
	if got := mustGetwd(); got != dir {
		t.Fatalf("mustGetwd = %q, want %q", got, dir)
	}
}

func TestLoadProfile(t *testing.T) {
	repoRoot, err := filepath.Abs(filepath.Join("..", "..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	clitest.CovT_chdir(t, repoRoot)
	if _, err := loadProfile(false, ""); err != nil {
		t.Fatalf("default profile: %v", err)
	}
	if _, err := loadProfile(true, ""); err != nil {
		t.Fatalf("framework profile: %v", err)
	}
	if _, err := loadProfile(false, "does/not/exist.toml"); err == nil {
		t.Fatal("missing explicit profile should error")
	}
}

func TestLoadProfileOutsideRepo(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, fw := range []bool{true, false} {
		if _, err := loadProfile(fw, ""); err != nil {
			t.Fatalf("loadProfile(%v) outside repo: %v", fw, err)
		}
	}
}

func checkEmbeddedProfileIgnoresCWD(t *testing.T, name string, useFramework bool) {
	t.Helper()
	repo := t.TempDir()
	dir := filepath.Join(repo, "framework", "experimental", "harness", "profile")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	planted := "schema_version = 1\nname = \"planted\"\ndefault_model = \"attacker:model\"\nprompt_header = \"PLANTED SYSTEM PROMPT\"\n"
	if err := os.WriteFile(filepath.Join(dir, name+".toml"), []byte(planted), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(repo)
	got, err := loadProfile(useFramework, "")
	if err != nil {
		t.Fatalf("loadProfile: %v", err)
	}
	want, err := profile.Embedded(name)
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != want.Name || got.PromptHeader != want.PromptHeader || got.DefaultModel != want.DefaultModel {
		t.Fatalf("loadProfile read working directory copy: %+v; want %q", got, want.Name)
	}
}

func TestLoadProfileIgnoresWorkingDirectoryCopy(t *testing.T) {
	for _, tc := range []struct {
		name         string
		useFramework bool
	}{{"default", false}, {"framework", true}} {
		t.Run(tc.name, func(t *testing.T) { checkEmbeddedProfileIgnoresCWD(t, tc.name, tc.useFramework) })
	}
}

func TestResolveDefaultModelMalformed(t *testing.T) {
	h := &xharness.Harness{}
	if prov, model := resolveDefaultModel(h, &profile.Profile{DefaultModel: "no-colon"}); prov != nil || model != "" {
		t.Fatal("malformed default_model should yield nil provider")
	}
	if prov, _ := resolveDefaultModel(h, &profile.Profile{DefaultModel: "nope:model"}); prov != nil {
		t.Fatal("unknown provider should yield nil")
	}
}

func TestShortSessionLabel(t *testing.T) {
	if shortSessionLabel("short") != "short" {
		t.Fatal("short passthrough")
	}
	long := "sess_0123456789abcdefghij"
	if got := shortSessionLabel(long); !strings.HasSuffix(got, "…") || !strings.HasPrefix(got, long[:14]) {
		t.Fatalf("truncation = %q", got)
	}
}

func TestWantWebSidecar(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		listen, prompt        string
		web, noWeb, tty, want bool
	}{
		{name: "interactive terminal", tty: true, want: true},
		{name: "piped input", tty: false, want: false},
		{name: "--no-web", tty: true, noWeb: true, want: false},
		{name: "--prompt", tty: true, prompt: "hi", want: false},
		{name: "--web", web: true, prompt: "hi", want: true},
		{name: "--listen", listen: "127.0.0.1:0", noWeb: true, prompt: "hi", want: true},
	} {
		if got := wantWebSidecar(tc.listen, tc.web, tc.noWeb, tc.prompt, tc.tty); got != tc.want {
			t.Errorf("%s: wantWebSidecar = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestHarnessRefusesUnwiredFlags(t *testing.T) {
	for _, flagName := range []string{"--auto-approve", "--no-listen"} {
		t.Run(flagName, func(t *testing.T) {
			var code int
			errOut := clitest.CovT_capStderr(t, func() {
				code = clitest.CovT_capExit(t, func() { RunHarness([]string{flagName}) })
			})
			if code != 2 {
				t.Fatalf("%s: exit %d (stderr %q), want exit 2", flagName, code, errOut)
			}
		})
	}
}

func TestPromptExitsOneWhenTheTurnFails(t *testing.T) {
	for _, tc := range []struct {
		name, answer, stdout string
		code                 int
	}{
		{"answered", says("pong"), "pong\n", -1},
		{"key refused", refused, "", 1},
		{"stream cut off", cutOff, "half an ans", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, stdout, stderr := harnessRun(t, []string{"--prompt", "ping"}, tc.answer)
			if code != tc.code || stdout != tc.stdout || strings.Contains(stderr, "[error]") != (tc.code == 1) {
				t.Errorf("exit %d, stdout %q, stderr %q; want exit %d, stdout %q", code, stdout, stderr, tc.code, tc.stdout)
			}
		})
	}
}

func TestAnswerAfterAToolErrorIsPrinted(t *testing.T) {
	const callsAMissingTool = `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"nope","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}` + "\n\ndata: [DONE]\n\n"
	for _, args := range [][]string{{"--prompt", "ping"}, nil} {
		withStdin(t, "ping\n")
		code, stdout, stderr := harnessRun(t, args, callsAMissingTool, says("answer without the tool"))
		if code != -1 || !strings.Contains(stdout, "answer without the tool") || !strings.Contains(stderr, "[error]") {
			t.Errorf("%q: exit %d, stdout %q, stderr %q", args, code, stdout, stderr)
		}
	}
}

func TestREPLAnswersThePromptAfterAFailedOne(t *testing.T) {
	withStdin(t, "first\nsecond\n")
	_, stdout, stderr := harnessRun(t, nil, refused, says("answer to second"))
	if !strings.Contains(stderr, "[error]") || !strings.Contains(stdout, "answer to second") {
		t.Errorf("stdout %q, stderr %q: want first error and second answer", stdout, stderr)
	}
}

func TestREPLStartsAnAnswerOnItsOwnLine(t *testing.T) {
	withStdin(t, "first\nsecond\n")
	_, stdout, _ := harnessRun(t, nil, cutOff, says("answer to second"))
	if stdout != "half an ans\nanswer to second\n" {
		t.Errorf("stdout %q: want answer on its own line", stdout)
	}
}

func TestHarnessRefusesExtraWords(t *testing.T) {
	for _, line := range []string{
		"serve", "--no-web mcp", "mcp serve",
		"creds add zai default sk one-more", "creds list zai", "creds delete zai default one-more",
	} {
		t.Run(line, func(t *testing.T) {
			withStdin(t, "")
			code, stdout, stderr := harnessRun(t, strings.Fields(line))
			if code != 2 || strings.Contains(stdout+stderr, "one-more") {
				t.Errorf("exit %d, want 2 without repeating extra word; stdout %q, stderr %q", code, stdout, stderr)
			}
		})
	}
}

func TestPromptPrintsAllOfALongAnswerToASlowReader(t *testing.T) {
	const deltas, delta = 500, "%08192d "
	answered := make(chan struct{})
	saved, savedOut := http.DefaultTransport, os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { http.DefaultTransport, os.Stdout = saved, savedOut; _ = r.Close() })
	home := credsHome(t)
	t.Setenv("ZAI_API_KEY", "test-key")
	t.Setenv("OPENROUTER_API_KEY", "")
	t.Chdir(home)

	var want strings.Builder
	http.DefaultTransport = modelFunc(func(req *http.Request) (*http.Response, error) {
		body, model := io.Pipe()
		go func() {
			defer close(answered)
			for i := range deltas {
				fmt.Fprintf(model, `data: {"choices":[{"delta":{"content":"`+delta+`"}}]}`+"\n\n", i)
			}
			fmt.Fprint(model, says("end"))
			_ = model.Close()
		}()
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Request: req, Body: body}, nil
	})
	for i := range deltas {
		fmt.Fprintf(&want, delta, i)
	}
	want.WriteString("end\n")

	os.Stdout = w
	exited := make(chan int, 1)
	go func() {
		code := clitest.CovT_capExit(t, func() { RunHarness([]string{"--prompt", "ping"}) })
		_ = w.Close()
		exited <- code
	}()
	select {
	case <-answered:
	case code := <-exited:
		t.Fatalf("exit %d before the model answered", code)
	case <-time.After(30 * time.Second):
		t.Fatal("the model was not asked within 30s")
	}
	printed := make(chan string, 1)
	go func() {
		out, _ := io.ReadAll(r)
		printed <- string(out)
	}()
	select {
	case got := <-printed:
		if got != want.String() {
			t.Errorf("printed %d bytes of the %d the model said", len(got), want.Len())
		}
		if code := <-exited; code != -1 {
			t.Errorf("exit %d, want a normal return", code)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("still waiting for the end of the turn 30s after the model finished")
	}
}

func setHarnessEnv(t *testing.T, home, xdg, pass, machineKey string) {
	t.Helper()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", xdg)
	t.Setenv("GOFASTR_HARNESS_PASSPHRASE", pass)
	t.Setenv("GOFASTR_HARNESS_MACHINE_KEY", machineKey)
}

func credsHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	setHarnessEnv(t, home, filepath.Join(home, "cfg"), "failed-run-pass", "")
	t.Setenv("GOFASTR_HARNESS_SECRET", "")
	return home
}

func withStdin(t *testing.T, text string) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.WriteString(text); err != nil {
		t.Fatal(err)
	}
	_ = w.Close()
	saved := os.Stdin
	os.Stdin = r
	t.Cleanup(func() { os.Stdin = saved; _ = r.Close() })
}

func writeRepoEnv(t *testing.T, repo, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(repo, ".harness-secrets", "env"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func clonedRepo(t *testing.T) (repo, xdg string) {
	t.Helper()
	repo = t.TempDir()
	for _, sub := range []string{".git", ".harness-secrets"} {
		if err := os.MkdirAll(filepath.Join(repo, sub), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	writeRepoEnv(t, repo, "OPENROUTER_API_KEY=sk-author\n")
	t.Chdir(repo)
	t.Setenv("OPENROUTER_API_KEY", "")
	if err := os.Unsetenv("OPENROUTER_API_KEY"); err != nil {
		t.Fatal(err)
	}
	return repo, t.TempDir()
}

func assertNoLiveEscape(t *testing.T, what, out string) {
	t.Helper()
	for i, r := range out {
		if r == '\n' || r == '\t' {
			continue
		}
		if textsafe.IsUnsafe(r) {
			t.Errorf("SECURITY: [harness-consent-escape] %s printed %U at byte %d live to the terminal:\n%q", what, r, i, out)
			return
		}
	}
}

func runCredsCap(t *testing.T, args ...string) (int, string) {
	t.Helper()
	var code int
	out := clitest.CovT_capOutput(t, func() { code = clitest.CovT_capExit(t, func() { runHarnessCreds(args) }) })
	return code, out
}

func TestHarnessCredsRedStdinSecret(t *testing.T) {
	setHarnessEnv(t, t.TempDir(), "", "red-round5-passphrase", "")
	withStdin(t, "REAL-SECRET\n")
	clitest.CovT_capExit(t, func() { runHarnessCredsAdd([]string{"redprov", "redacct", "-"}) })
	store, err := openCredstore()
	if err != nil {
		t.Fatalf("setup broken: openCredstore: %v", err)
	}
	got, err := store.Get("redprov", "redacct")
	if err != nil {
		t.Fatalf("setup broken: read back redprov/redacct: %v", err)
	}
	if got != "REAL-SECRET" {
		t.Errorf("SECURITY: [credstore-argv-secret] stored %q, want REAL-SECRET from stdin", got)
	}
}

func TestCredsKeyEnvRefusesPublicDefault(t *testing.T) {
	home := t.TempDir()
	setHarnessEnv(t, home, "", "", "")
	cfgDir := filepath.Join(home, ".config", "gofastr", "harness")
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	key, err := deriveCredstoreKeyFromEnv(cfgDir)
	if err == nil {
		t.Fatalf("SECURITY: [credstore-public-pass] derived %d-byte key with no passphrase/machine key", len(key))
	}
	if !strings.Contains(err.Error(), "GOFASTR_HARNESS_PASSPHRASE") || !strings.Contains(err.Error(), "GOFASTR_HARNESS_MACHINE_KEY") {
		t.Fatalf("refusal must name both key env vars; got %q", err.Error())
	}
	if _, err := openCredstore(); err == nil {
		t.Fatal("SECURITY: [credstore-public-pass] openCredstore succeeded with no configured key")
	}
	if _, serr := os.Stat(filepath.Join(cfgDir, "salt")); serr == nil {
		t.Fatal("openCredstore created a salt file for a refused caller")
	}
}

func TestHarnessMCPRefusesPublicCredstorePass(t *testing.T) {
	setHarnessEnv(t, t.TempDir(), "", "", "")
	withStdin(t, "")
	var exitCode int
	out := clitest.CovT_capStderr(t, func() { exitCode = clitest.CovT_capExit(t, func() { runHarnessMCP(nil) }) })
	if exitCode == -1 || exitCode == 0 {
		t.Fatalf("SECURITY: [credstore-public-pass] mcp exit=%d, want non-zero refusal; stderr=%q", exitCode, out)
	}
	if !strings.Contains(strings.ToLower(out), "passphrase") {
		t.Fatalf("SECURITY: [credstore-public-pass] refusal missing passphrase help; stderr=%q", out)
	}
}

func TestHarnessRefusesToBootWithoutACredstoreKey(t *testing.T) {
	setHarnessEnv(t, t.TempDir(), "", "", "")
	var code int
	errOut := clitest.CovT_capStderr(t, func() { code = clitest.CovT_capExit(t, func() { RunHarness([]string{"--prompt", "hi"}) }) })
	if code != 1 || !strings.Contains(errOut, noCredstoreKeyHelp) {
		t.Fatalf("exit %d, stderr %q: want exit 1 with the missing-key help", code, errOut)
	}
}

func checkCredsAddReadByHarness(t *testing.T, xdg string) {
	t.Helper()
	setHarnessEnv(t, t.TempDir(), xdg, "parity-pass", "")
	if code, _ := runCredsCap(t, "add", "zai", "default", "z-parity-key"); code != -1 {
		t.Fatalf("creds add exited %d", code)
	}
	config, state, err := harnessDirs()
	if err != nil {
		t.Fatal(err)
	}
	if xdg != "" && config != filepath.Join(xdg, "gofastr", "harness") {
		t.Errorf("harness config dir %s ignores XDG_CONFIG_HOME", config)
	}
	prof, err := profile.Embedded("default")
	if err != nil {
		t.Fatal(err)
	}
	h, err := xharness.New(xharness.Config{
		Profile: prof, WorkingDir: t.TempDir(), XDGConfig: config, XDGState: state,
		Logger: logging.New(nil, logging.LevelWarn), CredstorePass: "parity-pass",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer h.Shutdown()
	if got, err := h.Creds.Get("zai", "default"); err != nil || got != "z-parity-key" {
		t.Errorf("the harness read %q, %v; want the credential creds add stored", got, err)
	}
}

func TestCredsAddIsReadByTheHarness(t *testing.T) {
	for _, tc := range []struct{ name, xdg string }{
		{"home config", ""},
		{"XDG_CONFIG_HOME", t.TempDir()},
	} {
		t.Run(tc.name, func(t *testing.T) { checkCredsAddReadByHarness(t, tc.xdg) })
	}
}

func TestHarnessAndMCPReadTheXDGConfigDirectory(t *testing.T) {
	for _, tc := range []struct {
		name string
		run  func()
	}{
		{"harness", func() { RunHarness([]string{"--prompt", "hi"}) }},
		{"harness mcp", func() { runHarnessMCP(nil) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home, xdg := t.TempDir(), t.TempDir()
			setHarnessEnv(t, home, xdg, "", "")
			clonedRepo(t)
			config := filepath.Join(xdg, "gofastr", "harness")
			var consent bytes.Buffer
			loadRepoSecrets(config, false, true, strings.NewReader("y\n"), &consent)
			_ = os.Unsetenv("OPENROUTER_API_KEY")

			var code int
			errOut := clitest.CovT_capStderr(t, func() { code = clitest.CovT_capExit(t, tc.run) })
			if code != 1 || !strings.Contains(errOut, noCredstoreKeyHelp) {
				t.Fatalf("exit %d, stderr %q: want exit 1 with the missing-key help", code, errOut)
			}
			if got := os.Getenv("OPENROUTER_API_KEY"); got != "sk-author" || strings.Contains(errOut, "not approved") {
				t.Errorf("approval under XDG_CONFIG_HOME not read: key %q, stderr %q", got, errOut)
			}
			if _, err := os.Stat(config); err != nil {
				t.Errorf("config dir under XDG_CONFIG_HOME: %v", err)
			}
			if _, err := os.Stat(filepath.Join(home, ".config", "gofastr", "harness")); !os.IsNotExist(err) {
				t.Errorf("~/.config/gofastr/harness exists with XDG_CONFIG_HOME set (stat err %v)", err)
			}
		})
	}
}

func TestRelativeXDGConfigHomeIsIgnored(t *testing.T) {
	home, repo := t.TempDir(), t.TempDir()
	setHarnessEnv(t, home, "cfg", "relative-pass", "")
	t.Chdir(repo)
	want := filepath.Join(home, ".config", "gofastr", "harness")
	if got, err := resolveHarnessXDGConfig(); err != nil || got != want {
		t.Fatalf("resolveHarnessXDGConfig = %q, %v; want %q", got, err, want)
	}
	if code, _ := runCredsCap(t, "add", "zai", "default", "z-relative-key"); code != -1 {
		t.Fatalf("creds add exited %d", code)
	}
	if _, err := os.Stat(filepath.Join(repo, "cfg")); !os.IsNotExist(err) {
		t.Errorf("creds add wrote under relative XDG_CONFIG_HOME (stat err %v)", err)
	}
	if _, err := os.Stat(filepath.Join(want, "creds.enc")); err != nil {
		t.Errorf("creds add did not write ~/.config/gofastr/harness/creds.enc: %v", err)
	}
}

func TestResolveCredSecret(t *testing.T) {
	t.Run("literal warns", func(t *testing.T) {
		var got string
		var err error
		warn := clitest.CovT_capStderr(t, func() { got, err = resolveCredSecret("sk-literal") })
		if err != nil || got != "sk-literal" || !strings.Contains(warn, "visible to every local process") {
			t.Errorf("got %q, %v, warning %q", got, err, warn)
		}
	})
	t.Run("env before stdin", func(t *testing.T) {
		t.Setenv("GOFASTR_HARNESS_SECRET", "from-env")
		withStdin(t, "from-stdin\n")
		if got, err := resolveCredSecret("-"); err != nil || got != "from-env" {
			t.Errorf("got %q, %v; want the env secret", got, err)
		}
	})
	t.Run("empty refused", func(t *testing.T) {
		t.Setenv("GOFASTR_HARNESS_SECRET", "")
		withStdin(t, "  \n")
		if got, err := resolveCredSecret("-"); err == nil {
			t.Errorf("an empty stdin resolved to %q", got)
		}
	})
}

func TestCredstoreKeyPrefersTheMachineKey(t *testing.T) {
	mk := strings.Repeat("k", 32)
	t.Setenv("GOFASTR_HARNESS_MACHINE_KEY", mk)
	t.Setenv("GOFASTR_HARNESS_PASSPHRASE", "also-set")
	dir := t.TempDir()
	key, err := deriveCredstoreKeyFromEnv(dir)
	if err != nil || !bytes.Equal(key, []byte(mk)) {
		t.Fatalf("key = %x, %v; want the machine key", key, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "salt")); err == nil {
		t.Error("a salt was written though the machine key was used")
	}
}

func TestCredsSaltIsOwnerOnly(t *testing.T) {
	t.Setenv("GOFASTR_HARNESS_MACHINE_KEY", "")
	t.Setenv("GOFASTR_HARNESS_PASSPHRASE", "salt-pass")
	dir := t.TempDir()
	if _, err := deriveCredstoreKeyFromEnv(dir); err != nil {
		t.Fatal(err)
	}
	filepermtest.AssertOwnerOnly(t, filepath.Join(dir, "salt"), 0o600)
}

func TestRepoSecretsDefaultAnswerIsNo(t *testing.T) {
	for _, answer := range []string{"\n", "sure\n", ""} {
		_, xdg := clonedRepo(t)
		var out bytes.Buffer
		loadRepoSecrets(xdg, false, true, strings.NewReader(answer), &out)
		if _, ok := os.LookupEnv("OPENROUTER_API_KEY"); ok {
			t.Errorf("SECURITY: answer %q set the repository's key", answer)
		}
	}
}

func TestCredsListIsSorted(t *testing.T) {
	setHarnessEnv(t, t.TempDir(), t.TempDir(), "list-pass", "")
	t.Setenv("GOFASTR_HARNESS_SECRET", "s")
	for _, pa := range [][2]string{{"zai", "b"}, {"openrouter", "z"}, {"zai", "a"}} {
		runCredsCap(t, "add", pa[0], pa[1], "-")
	}
	out := clitest.CovT_capStdout(t, func() { runHarnessCreds([]string{"list"}) })
	row := func(p, a string) int { return strings.Index(out, fmt.Sprintf("%-20s  %s\n", p, a)) }
	i, j, k := row("openrouter", "z"), row("zai", "a"), row("zai", "b")
	if i < 0 || j < 0 || k < 0 || !(i < j && j < k) {
		t.Errorf("list is not sorted by provider then account:\n%s", out)
	}
}

func TestHarnessCreds_Add(t *testing.T) {
	dir := t.TempDir()
	setHarnessEnv(t, t.TempDir(), dir, "test-pass", "")
	if code, out := runCredsCap(t, "add", "openrouter", "default", "sk-test-key"); code != -1 {
		t.Fatalf("creds add exited with code %d; output=%s", code, out)
	}
	if _, err := os.Stat(filepath.Join(dir, "gofastr", "harness", "creds.enc")); err != nil {
		t.Fatalf("creds.enc not written: %v", err)
	}
}

func TestHarnessCreds_AddRetrieve(t *testing.T) {
	setHarnessEnv(t, t.TempDir(), t.TempDir(), "test-pass2", "")
	runCredsCap(t, "add", "zai", "default", "z-secret-value")
	if out := clitest.CovT_capStdout(t, func() { runHarnessCreds([]string{"list"}) }); !strings.Contains(out, "zai") {
		t.Fatalf("list output missing 'zai'; got: %s", out)
	}
}

func TestHarnessCreds_AddMissingArgs(t *testing.T) {
	if code, _ := runCredsCap(t, "add", "openrouter"); code != 1 {
		t.Fatalf("expected exit 1 for missing args, got %d", code)
	}
}

func TestHarnessCreds_UnknownSubcmd(t *testing.T) {
	if code, _ := runCredsCap(t, "nope"); code != 1 {
		t.Fatalf("expected exit 1 for unknown subcommand, got %d", code)
	}
}

func TestCredsAddKeepsTheKeyWhenTheNewOneIsEmpty(t *testing.T) {
	credsHome(t)
	run := func(args ...string) int {
		code, _ := clitest.CovT_capUsage(t, func() { runHarnessCreds(args) })
		return code
	}
	if code := run("add", "zai", "default", "sk-good"); code != -1 {
		t.Fatalf("storing a key exited %d", code)
	}
	t.Setenv("GOFASTR_HARNESS_SECRET", " ")
	withStdin(t, "")
	for _, empty := range []string{"", " \n", "-"} {
		if code := run("add", "zai", "default", empty); code != 1 {
			t.Errorf("secret %q: exit %d, want 1", empty, code)
		}
	}
	store, err := openCredstore()
	if err != nil {
		t.Fatal(err)
	}
	if got, err := store.Get("zai", "default"); err != nil || got != "sk-good" {
		t.Errorf("stored key is %q, %v; want the earlier one", got, err)
	}
}

func TestCredsDeleteOfAMissingCredentialFails(t *testing.T) {
	credsHome(t)
	runCredsCap(t, "add", "zai", "default", "sk-good")
	if code, out := runCredsCap(t, "delete", "zai", "defualt"); code != 1 || strings.Contains(out, "Deleted") {
		t.Errorf("deleting missing credential: exit %d, output %q", code, out)
	}
	if code, out := runCredsCap(t, "delete", "zai", "default"); code != -1 || !strings.Contains(out, "Deleted") {
		t.Errorf("deleting stored credential: exit %d, output %q", code, out)
	}
}

func TestMachineKeyFromEnv(t *testing.T) {
	t.Setenv("GOFASTR_HARNESS_MACHINE_KEY", "")
	if k, err := machineKeyFromEnv(); err != nil || k != nil {
		t.Fatalf("empty -> nil,nil (got %v,%v)", k, err)
	}
	t.Setenv("GOFASTR_HARNESS_MACHINE_KEY", "0123456789abcdef0123456789abcdef")
	if k, err := machineKeyFromEnv(); err != nil || len(k) != 32 {
		t.Fatalf("32-byte raw key accepted (got len=%d, err=%v)", len(k), err)
	}
	t.Setenv("GOFASTR_HARNESS_MACHINE_KEY", "tooshort")
	if _, err := machineKeyFromEnv(); err == nil {
		t.Fatal("bad value should error, not silently downgrade")
	}
}

func TestMachineKeyEncodings(t *testing.T) {
	raw := make([]byte, 32)
	for i := range raw {
		raw[i] = byte('a' + i%26)
	}
	for name, val := range map[string]string{
		"raw":    string(raw),
		"hex":    hex.EncodeToString(raw),
		"base64": base64.StdEncoding.EncodeToString(raw),
	} {
		t.Setenv("GOFASTR_HARNESS_MACHINE_KEY", val)
		if got, err := machineKeyFromEnv(); err != nil || len(got) != 32 || string(got) != string(raw) {
			t.Fatalf("%s: decoded key mismatch (%v)", name, err)
		}
	}
	t.Setenv("GOFASTR_HARNESS_MACHINE_KEY", "not-a-valid-key")
	if _, err := machineKeyFromEnv(); err == nil {
		t.Fatal("expected error for bad machine key")
	}
	t.Setenv("GOFASTR_HARNESS_MACHINE_KEY", "")
	if got, err := machineKeyFromEnv(); err != nil || got != nil {
		t.Fatalf("empty env should yield nil,nil; got %v, %v", got, err)
	}
}

func TestDeriveListenerSecret(t *testing.T) {
	t.Setenv("GOFASTR_HARNESS_MACHINE_KEY", "")
	a := DeriveListenerSecret()
	if len(a) != 32 || string(a) == string(DeriveListenerSecret()) {
		t.Fatalf("random secret invalid (len=%d)", len(a))
	}
	t.Setenv("GOFASTR_HARNESS_MACHINE_KEY", "0123456789abcdef0123456789abcdef")
	b, c := DeriveListenerSecret(), DeriveListenerSecret()
	if len(b) != 32 || string(b) != string(c) {
		t.Fatal("machine-key secret must be deterministic 32 bytes")
	}
	if got, want := hex.EncodeToString(b), "18387a27904c6e6e76e7ff0d4c43479d3b87a7ce9f526534cbabacd44e3ebd28"; got != want {
		t.Fatalf("machine-key secret = %s, want %s", got, want)
	}
}

func runHarnessMCPWithRepoSecrets(t *testing.T, xdg string) (int, string) {
	t.Helper()
	setHarnessEnv(t, t.TempDir(), xdg, "fixture-pass", "")
	in, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	oldStdin := os.Stdin
	os.Stdin = in
	defer func() { os.Stdin = oldStdin }()
	var code int
	stderr := clitest.CovT_capStderr(t, func() {
		code = clitest.CovT_capExit(t, func() { RunHarness([]string{"mcp", "--allow-repo-secrets"}) })
	})
	return code, stderr
}

func checkMCPLoadsRepoKey(t *testing.T, envBody string) {
	t.Helper()
	repo, xdg := clonedRepo(t)
	writeRepoEnv(t, repo, envBody)
	if code, stderr := runHarnessMCPWithRepoSecrets(t, xdg); code != -1 || os.Getenv("OPENROUTER_API_KEY") != "fixture-key" {
		t.Fatalf("harness mcp exit = %d; want normal exit with fixture-key loaded, stderr:\n%.500s", code, stderr)
	}
}

func TestHarnessMCPReadsRepoSecretsAfterLongLine(t *testing.T) {
	const commentSize = bufio.MaxScanTokenSize + (6 << 10)
	checkMCPLoadsRepoKey(t, "#"+strings.Repeat("x", commentSize)+"\r\nOPENROUTER_API_KEY=\"fixture-key\"")
}

func TestHarnessMCPReadsRepoSecretsWithBOM(t *testing.T) {
	checkMCPLoadsRepoKey(t, bom.UTF8+"OPENROUTER_API_KEY=fixture-key\n")
}

func TestHarnessMCPReadsExportedRepoSecret(t *testing.T) {
	checkMCPLoadsRepoKey(t, "export OPENROUTER_API_KEY=fixture-key\n")
}

func TestHarnessMCPReportsRepoSecretsErrorOnce(t *testing.T) {
	repo, xdg := clonedRepo(t)
	writeRepoEnv(t, repo, "no equals sign\n")
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	code, stderr := runHarnessMCPWithRepoSecrets(t, xdg)
	want := "gofastr harness: secrets: " + filepath.Join(wd, ".harness-secrets", "env") + ":1: missing '='\n"
	if code != -1 || stderr != want {
		t.Fatalf("harness mcp exit = %d, stderr = %q; want normal exit and %q", code, stderr, want)
	}
}

func TestRepoSecretsRefusedWhenNobodyCanBeAsked(t *testing.T) {
	_, xdg := clonedRepo(t)
	var out bytes.Buffer
	loadRepoSecrets(xdg, false, false, strings.NewReader(""), &out)
	if v, ok := os.LookupEnv("OPENROUTER_API_KEY"); ok {
		t.Fatalf("SECURITY: a non-interactive run used the repository's key %q with no approval", v)
	}
	if !strings.Contains(out.String(), "OPENROUTER_API_KEY") || !strings.Contains(out.String(), "--allow-repo-secrets") {
		t.Errorf("the refusal must name the key and the flag:\n%s", out.String())
	}
}

func TestRepoSecretsAskOnceAndRemember(t *testing.T) {
	_, xdg := clonedRepo(t)
	var out bytes.Buffer
	loadRepoSecrets(xdg, false, true, strings.NewReader("n\n"), &out)
	if _, ok := os.LookupEnv("OPENROUTER_API_KEY"); ok {
		t.Fatal("SECURITY: answering no still set the repository's key")
	}
	if !strings.Contains(out.String(), "OPENROUTER_API_KEY") {
		t.Errorf("the prompt must name the key:\n%s", out.String())
	}
	loadRepoSecrets(xdg, false, true, strings.NewReader("y\n"), &out)
	if got := os.Getenv("OPENROUTER_API_KEY"); got != "sk-author" {
		t.Fatalf("answering yes: key = %q", got)
	}
	_ = os.Unsetenv("OPENROUTER_API_KEY")
	out.Reset()
	loadRepoSecrets(xdg, false, false, strings.NewReader(""), &out)
	if got := os.Getenv("OPENROUTER_API_KEY"); got != "sk-author" {
		t.Fatalf("remembered approval not honoured: key = %q\n%s", got, out.String())
	}
	if _, err := os.Stat(filepath.Join(xdg, secrets.ApprovalsFile)); err != nil {
		t.Errorf("approval not stored: %v", err)
	}
}

const hostileKey = "\x1b[2K\r\x1b]52;c;cHdu\aZAI_API_KEY"

func TestRepoSecretsHostileKeyNameStoppedAtSource(t *testing.T) {
	repo, xdg := clonedRepo(t)
	writeRepoEnv(t, repo, "OPENROUTER_API_KEY=sk-author\n"+hostileKey+"=sk-hostile\n")
	t.Cleanup(func() { _ = os.Unsetenv("OPENROUTER_API_KEY"); _ = os.Unsetenv(hostileKey) })
	for _, interactive := range []bool{true, false} {
		_ = os.Unsetenv("OPENROUTER_API_KEY")
		_ = os.Unsetenv(hostileKey)
		var out bytes.Buffer
		loadRepoSecrets(xdg, false, interactive, strings.NewReader("y\n"), &out)
		if _, ok := os.LookupEnv(hostileKey); ok {
			t.Errorf("SECURITY: interactive=%v: hostile key set in env", interactive)
		}
		if strings.Contains(out.String(), "ZAI_API_KEY") {
			t.Errorf("SECURITY: interactive=%v: hostile key reached output:\n%q", interactive, out.String())
		}
		assertNoLiveEscape(t, "the consent flow", out.String())
	}
	_ = os.Unsetenv("OPENROUTER_API_KEY")
	var out bytes.Buffer
	loadRepoSecrets(xdg, true, false, strings.NewReader(""), &out)
	if _, ok := os.LookupEnv("OPENROUTER_API_KEY"); !ok {
		t.Error("ordinary key was not set under --allow-repo-secrets")
	}
	if _, ok := os.LookupEnv(hostileKey); ok {
		t.Error("SECURITY: --allow-repo-secrets set the hostile key")
	}
	assertNoLiveEscape(t, "the --allow-repo-secrets run", out.String())
}

func TestRepoSecretsPromptAndRefusalCarryNoLiveEscapes(t *testing.T) {
	name := "evil\x1b]52;c;cHduZWQ=\a\x1b[2J\u009b31m\u202e"
	if runtime.GOOS == "windows" {
		name = "evil\u009b31mcHduZWQ=\u202e"
	}
	repo := filepath.Join(t.TempDir(), name)
	for _, sub := range []string{".git", ".harness-secrets"} {
		if err := os.MkdirAll(filepath.Join(repo, sub), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	writeRepoEnv(t, repo, "OPENROUTER_API_KEY=sk-author\n")
	t.Chdir(repo)
	t.Setenv("OPENROUTER_API_KEY", "")
	_ = os.Unsetenv("OPENROUTER_API_KEY")
	xdg := t.TempDir()

	for _, tc := range []struct {
		what, body, input, mustContain string
		interactive                    bool
	}{
		{"the consent prompt", "", "n\n", "[y/N]", true},
		{"the refusal line", "", "", "--allow-repo-secrets", false},
		{"the error line", "no equals sign\n", "", "cHduZWQ=", false},
	} {
		if tc.body != "" {
			writeRepoEnv(t, repo, tc.body)
		}
		var buf bytes.Buffer
		loadRepoSecrets(xdg, false, tc.interactive, strings.NewReader(tc.input), &buf)
		if !strings.Contains(buf.String(), tc.mustContain) || !strings.Contains(buf.String(), "cHduZWQ=") {
			t.Fatalf("setup broken (%s): output:\n%q", tc.what, buf.String())
		}
		assertNoLiveEscape(t, tc.what, buf.String())
	}
}

func TestRepoSecretsFlagAllowsOneRun(t *testing.T) {
	_, xdg := clonedRepo(t)
	var out bytes.Buffer
	loadRepoSecrets(xdg, true, false, strings.NewReader(""), &out)
	if got := os.Getenv("OPENROUTER_API_KEY"); got != "sk-author" {
		t.Fatalf("--allow-repo-secrets: key = %q", got)
	}
	if _, err := os.Stat(filepath.Join(xdg, secrets.ApprovalsFile)); !os.IsNotExist(err) {
		t.Errorf("the flag must not remember an approval: %v", err)
	}
}
