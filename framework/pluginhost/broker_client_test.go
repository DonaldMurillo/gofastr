package pluginhost

import (
	"net/http/httptest"
	"os"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/internal/jstest"
)

var pluginAttrPattern = regexp.MustCompile(`data-fui-plugin[a-z-]*`)

func tokensIn(t *testing.T, path string) map[string]bool {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	set := map[string]bool{}
	for _, m := range pluginAttrPattern.FindAllString(string(raw), -1) {
		set[strings.TrimRight(m, "-")] = true
	}
	return set
}

func funcBody(code, marker string) string {
	start := strings.Index(code, marker)
	if start < 0 {
		return ""
	}
	depth := 0
	for i := start; i < len(code); i++ {
		switch code[i] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return code[start : i+1]
			}
		}
	}
	return code[start:]
}

//gofastr:test-reads framework/docs/content/runtime-contract.md
func TestPluginAttrsAreDocumented(t *testing.T) {
	const archPath = "../docs/content/runtime-contract.md"
	documented := tokensIn(t, archPath)
	used := map[string]bool{}
	for _, p := range []string{"mount.go", "host/pluginhost.js"} {
		for tok := range tokensIn(t, p) {
			used[tok] = true
		}
	}
	var missing []string
	for tok := range used {
		if !documented[tok] {
			missing = append(missing, tok)
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		t.Fatalf("undocumented data-fui-plugin* attrs in %s: %v", archPath, missing)
	}
}

func TestBrokerThemeTokenListMatchesTheme(t *testing.T) {
	js := string(brokerJSBytes)
	start := strings.Index(js, "const THEME_TOKENS = [")
	if start < 0 {
		t.Fatal("THEME_TOKENS missing")
	}
	end := strings.Index(js[start:], "];")
	if end < 0 {
		t.Fatal("THEME_TOKENS unterminated")
	}
	inJS := map[string]bool{}
	for _, m := range regexp.MustCompile(`"--([A-Za-z0-9_-]+)"`).FindAllStringSubmatch(js[start:start+end], -1) {
		inJS[m[1]] = true
	}
	canonical := style.TokenNames()
	if len(canonical) == 0 {
		t.Fatal("style.TokenNames() empty")
	}
	for _, name := range canonical {
		if !inJS[name] {
			t.Errorf("theme token %q missing from broker THEME_TOKENS", name)
		}
		delete(inJS, name)
	}
	for extra := range inJS {
		t.Errorf("extra token %q in broker THEME_TOKENS", extra)
	}
}

func TestBrokerJS_ValidatesMessageSource(t *testing.T) {
	code := jstest.NonCommentJS(string(brokerJSBytes))
	for _, want := range []string{"contentWindow === event.source", "msg.v !== ENVELOPE_VERSION", `msg.src !== "plugin"`} {
		if !strings.Contains(code, want) {
			t.Errorf("broker missing %q", want)
		}
	}
}

func TestBrokerJS_NeverEmitsAllowSameOrigin(t *testing.T) {
	for line := range strings.SplitSeq(string(brokerJSBytes), "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "//") {
			continue
		}
		if idx := strings.Index(trimmed, "//"); idx >= 0 {
			trimmed = strings.TrimSpace(trimmed[:idx])
		}
		if strings.Contains(trimmed, "allow-same-origin") {
			t.Errorf("allow-same-origin in executable code: %q", strings.TrimSpace(line))
		}
	}
}

func caseSlice(code, label string) string {
	idx := strings.Index(code, label)
	if idx < 0 {
		return ""
	}
	s := code[idx:]
	if end := strings.Index(s, "break;"); end >= 0 {
		return s[:end]
	}
	return s
}

func TestBrokerJS_FallbackLifecycle(t *testing.T) {
	code := jstest.NonCommentJS(string(brokerJSBytes))
	if !strings.Contains(code, `querySelector("[data-fui-plugin-fallback]")`) {
		t.Error("broker must locate fallback node")
	}
	if !strings.Contains(caseSlice(code, `case "bootError":`), "showFallback(st)") {
		t.Error("bootError must showFallback")
	}
	if !strings.Contains(caseSlice(code, `case "ready":`), "showFrame(st)") {
		t.Error("ready must showFrame")
	}
	if !strings.Contains(funcBody(code, "function mountMarker("), "showFallback(st)") {
		t.Error("mountMarker must showFallback")
	}
	if !strings.Contains(funcBody(code, "function cleanup("), "showFallback(st)") {
		t.Error("cleanup must showFallback")
	}
}

func TestBrokerPostsToFrameWithWildcardOrigin(t *testing.T) {
	code := jstest.NonCommentJS(string(brokerJSBytes))
	if !strings.Contains(code, `frame.contentWindow.postMessage(env, "*")`) {
		t.Fatal(`broker must postMessage(env, "*")`)
	}
	for _, line := range strings.Split(code, "\n") {
		l := strings.TrimSpace(line)
		if strings.Contains(l, "postMessage(") && !strings.Contains(l, `postMessage(env, "*")`) && !strings.Contains(l, `postMessage(fallback, "*")`) {
			t.Errorf("non-wildcard postMessage: %s", l)
		}
	}
	if strings.Contains(code, "event.origin") || !strings.Contains(code, "event.source") {
		t.Error("broker must gate on event.source, never event.origin")
	}
}

func TestChannelPendingMapsArePrototypeFree(t *testing.T) {
	client, broker := jstest.NonCommentJS(string(frameClientJSBytes)), jstest.NonCommentJS(string(brokerJSBytes))
	for _, want := range []string{"pending = Object.create(null)", "pending[msg.id]"} {
		if !strings.Contains(client, want) {
			t.Errorf("frame client missing %q", want)
		}
	}
	for _, want := range []string{"pending: Object.create(null)", "st.pending = Object.create(null)", "st.pending[msg.id]"} {
		if !strings.Contains(broker, want) {
			t.Errorf("broker missing %q", want)
		}
	}
	for name, src := range map[string]string{"client": client, "broker": broker} {
		if strings.Contains(src, "pending = {}") || strings.Contains(src, "pending: {}") {
			t.Errorf("%s declares literal {} pending map", name)
		}
	}
}

func TestBrokerRedInboundSaturation(t *testing.T) {
	code := jstest.NonCommentJS(string(brokerJSBytes))
	body := funcBody(code, "function handleRequest(")
	if body == "" {
		t.Fatal("handleRequest not found")
	}
	disp := strings.Index(body, "then(run")
	if disp < 0 {
		disp = strings.Index(body, "handler(")
	}
	lower, boundAt := strings.ToLower(body), -1
	for _, m := range []string{"max_inflight", "e_saturated", "saturat", "inflight", "in_flight", "semaphore"} {
		if i := strings.Index(lower, m); i >= 0 && (boundAt < 0 || i < boundAt) {
			boundAt = i
		}
	}
	if boundAt < 0 || (disp >= 0 && boundAt > disp) {
		t.Errorf("handleRequest lacks pre-dispatch saturation bound:\n%s", body)
	}
	if !strings.Contains(body, "reply(") || !(strings.Contains(body, "E_SATURATED") || strings.Contains(lower, "saturat") || strings.Contains(body, "E_BUSY")) {
		t.Errorf("handleRequest lacks saturation reply:\n%s", body)
	}
}

func TestFrameClientJS_ValidatesMessageSource(t *testing.T) {
	code := jstest.NonCommentJS(string(frameClientJSBytes))
	if !strings.Contains(code, "event.source === window.parent") && !strings.Contains(code, "window.parent === event.source") {
		t.Error("onMessage must check event.source === window.parent")
	}
	if !strings.Contains(code, "msg.v !== ENVELOPE_VERSION") || !strings.Contains(code, `msg.src !== "host"`) {
		t.Error("onMessage must check version and src:host")
	}
}

func TestFrameClientJS_PostsWithWildcardTargetOrigin(t *testing.T) {
	if !strings.Contains(string(frameClientJSBytes), `postMessage(env, "*")`) {
		t.Error(`postToHost must use targetOrigin "*"`)
	}
}

func TestFrameClientJS_NoExternalURLs(t *testing.T) {
	for _, line := range jstest.ExternalURLCodeLines(string(frameClientJSBytes)) {
		t.Errorf("external URL in executable code: %q", line)
	}
}

func TestEnvelopeVersionsAgree(t *testing.T) {
	re := regexp.MustCompile(`ENVELOPE_VERSION = (\d+)`)
	b, c := re.FindStringSubmatch(string(brokerJSBytes)), re.FindStringSubmatch(string(frameClientJSBytes))
	if b == nil || c == nil || b[1] != c[1] {
		t.Fatalf("envelope versions disagree: broker=%v client=%v", b, c)
	}
}

func TestChannelContractPins(t *testing.T) {
	broker, client := string(brokerJSBytes), string(frameClientJSBytes)
	for _, s := range []string{"MAX_INFLIGHT = 64", `"E_SATURATED"`, `"E_TEARDOWN"`, `"E_NO_HANDLER"`, `"E_HANDLER"`, `"E_SEND"`} {
		if !strings.Contains(broker, s) || !strings.Contains(client, s) {
			t.Errorf("channel contract literal %s missing from broker or client", s)
		}
	}
	for _, s := range []string{
		"st.requestHandlers[msg.method]", "onRequest: function (method, handler)",
		"pending: Object.create(null)", "st.pending = Object.create(null)",
		"Object.keys(st.pending).length >= MAX_INFLIGHT",
	} {
		if !strings.Contains(broker, s) {
			t.Errorf("broker missing %q", s)
		}
	}
	if !strings.Contains(client, "Object.keys(pending).length >= MAX_INFLIGHT") {
		t.Error("frame client missing saturation check")
	}
	if !strings.Contains(funcBody(broker, "function cleanup("), `"E_TEARDOWN"`) {
		t.Error("broker cleanup must reject with E_TEARDOWN")
	}
}

func TestRegisterFrameClientRoute_Idempotent(t *testing.T) {
	rt := router.New()
	RegisterFrameClientRoute(rt)
	RegisterFrameClientRoute(rt)
	RegisterFrameClientRoute(rt)
	n := 0
	for _, rr := range rt.Routes() {
		if rr.Method == FrameClientRouteMethod && rr.Pattern == FrameClientScriptURL {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("frame client route registered %d times, want 1", n)
	}
}

func TestFrameClientRouteServedFramed(t *testing.T) {
	rt := router.New()
	RegisterFrameClientRoute(rt)
	srv := httptest.NewServer(rt)
	defer srv.Close()
	resp, body := httpGetOK(t, srv.URL+FrameClientScriptURL)
	if !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/javascript") ||
		resp.Header.Get("Cross-Origin-Resource-Policy") != "cross-origin" ||
		resp.Header.Get("X-Content-Type-Options") != "nosniff" || len(body) == 0 {
		t.Errorf("unexpected frame client headers: %v len=%d", resp.Header, len(body))
	}
}
