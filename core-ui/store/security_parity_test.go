package store

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/runtime"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

type lockedFlag bool
type paintFlag bool
type paintPair struct {
	A string `json:"a"`
	B int    `json:"10"`
}

func bindTagForAttr(attr string) string {
	if strings.EqualFold(attr, "src") {
		return "img"
	}
	return "a"
}

func hasDangerousScheme(out string) bool {
	low := strings.ReplaceAll(strings.ToLower(out), " ", "")
	return strings.Contains(low, "javascript:") || strings.Contains(low, "vbscript:") || strings.Contains(low, "data:text/html")
}

func TestBindAttrBlocksDangerousSchemeAtSSR(t *testing.T) {
	dangerous := []string{
		"javascript:alert(1)", "vbscript:msgbox(1)", "data:text/html,<script>alert(1)</script>",
		"  javascript:alert(1)", "java\tscript:alert(1)", "JavaScript:alert(1)",
	}
	for _, attr := range []string{"href", "src", "action", "xlink:href", "formaction"} {
		for _, val := range dangerous {
			resetForTest()
			out := string(New("t").String("u", val).BindAttr(context.Background(), bindTagForAttr(attr), attr, nil))
			if hasDangerousScheme(out) {
				t.Errorf("SECURITY: [ssr-scheme] BindAttr stamped %q into %s: %s", val, attr, out)
			}
		}
	}
}

func TestBindAttrAllowsSafeURLAtSSR(t *testing.T) {
	for _, val := range []string{"/logo.png", "https://example.com/x", "#frag", "data:image/png;base64,AAAA"} {
		resetForTest()
		out := string(New("t").String("u", val).BindAttr(context.Background(), "a", "href", nil))
		if !strings.Contains(out, "href=") || (!strings.Contains(out, val) && !strings.Contains(out, strings.ReplaceAll(val, "&", "&amp;"))) {
			t.Errorf("SECURITY: [ssr-scheme] safe URL %q dropped: %s", val, out)
		}
	}
}

func TestBindAttrLeavesNonURLAttrsAlone(t *testing.T) {
	resetForTest()
	out := string(New("t").String("u", "javascript:not-a-url-here").BindAttr(context.Background(), "img", "alt", map[string]string{"src": "/x.png"}))
	if !strings.Contains(out, "javascript:not-a-url-here") {
		t.Errorf("non-URL attr alt modified: %s", out)
	}
}

func TestSignalAttrModeDeniesSrcdoc(t *testing.T) {
	for _, attr := range []string{"srcdoc", "style", "data-behavior", "onclick", "OnClick", "data-cui-rpc", "sandbox"} {
		resetForTest()
		out := string(New("t").String("u", "PAYLOAD").BindAttr(context.Background(), "iframe", attr, nil))
		if strings.Contains(strings.ToLower(out), strings.ToLower(attr)) || strings.Contains(out, "PAYLOAD") {
			t.Errorf("SECURITY: [xss] BindAttr allowed %q: %s", attr, out)
		}
	}
	for _, attr := range []string{"value", "href", "src", "alt", "class", "data-active", "aria-checked"} {
		resetForTest()
		out := string(New("t").String("u", "ok").BindAttr(context.Background(), "a", attr, nil))
		if !strings.Contains(out, `data-cui-signal-attr="`+attr+`"`) {
			t.Errorf("BindAttr refused legitimate attr %q: %s", attr, out)
		}
	}
}

func TestSignalURLGuardMirrorsRuntimeAttrs(t *testing.T) {
	for _, attr := range []string{"href", "src", "action", "xlink:href", "formaction", "HREF", "Src", "ACTION", "XLink:Href", "FORMACTION"} {
		resetForTest()
		out := string(New("t").String("u", "javascript:alert(1)").BindAttr(context.Background(), bindTagForAttr(attr), attr, nil))
		if hasDangerousScheme(out) || !strings.Contains(out, `data-cui-signal-attr="`+attr+`"`) {
			t.Errorf("SECURITY: [signal-url-parity] case variant %q failed: %s", attr, out)
		}
	}
	b, err := os.ReadFile("../runtime/frag/kernel.js")
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	_, rest, ok := strings.Cut(src, "_isUnsafeSignalUrl(attr, value)")
	if !ok {
		t.Fatal("missing _isUnsafeSignalUrl in kernel.js")
	}
	body, _, _ := strings.Cut(rest, "register(id")
	if !strings.Contains(body, "toLowerCase()") {
		t.Error("SECURITY: _isUnsafeSignalUrl missing toLowerCase()")
	}
	for _, attr := range []string{"href", "src", "action", "xlink:href", "formaction"} {
		if !strings.Contains(body, "'"+attr+"'") {
			t.Errorf("SECURITY: _isUnsafeSignalUrl missing %q", attr)
		}
	}
}

func TestBindAttrAttrNameStaysInert(t *testing.T) {
	for _, attr := range []string{`aria-label" onclick="alert(1)`, `aria-"><img src=x onerror=alert(1)>`, `aria-x onmouseover=alert(1)`} {
		resetForTest()
		out := string(New("t").String("u", "PAYLOAD").BindAttr(context.Background(), "span", attr, nil))
		low := strings.ToLower(out)
		for _, live := range []string{`onclick="`, `onmouseover="`, `onerror="`, `<img`, `<svg`} {
			if strings.Contains(low, live) {
				t.Errorf("SECURITY: [signal-attr-name] %q smuggled %q: %s", attr, live, out)
			}
		}
		if !strings.Contains(out, `data-cui-signal-attr="`) {
			t.Errorf("binding marker dropped for %q: %s", attr, out)
		}
	}
}

func TestValidateNameRejectsReservedKeys(t *testing.T) {
	for _, name := range []string{"__proto__", "constructor", "prototype"} {
		t.Run(name, func(t *testing.T) {
			resetForTest()
			mustPanic(t, "reserved "+name, func() { _ = New("").String(name, "v") })
		})
	}
}

func assertBoolAttrAbsent(t *testing.T, attr, out string) {
	t.Helper()
	if strings.Contains(strings.ToLower(out), " "+strings.ToLower(attr)+"=") {
		t.Errorf("%s should be absent: %s", attr, out)
	}
}

func TestBindAttrBooleanOmitsFalse(t *testing.T) {
	ctx := context.Background()
	for _, attr := range []string{"disabled", "hidden", "checked", "open", "selected", "Disabled"} {
		resetForTest()
		st := New("t")
		assertBoolAttrAbsent(t, attr, string(st.Bool("off", false).BindAttr(ctx, "input", attr, map[string]string{attr: ""})))
		if on := string(st.Bool("on", true).BindAttr(ctx, "input", attr, nil)); !strings.Contains(on, " "+attr+`=""`) {
			t.Errorf("%s true missing attr: %s", attr, on)
		}
		assertBoolAttrAbsent(t, attr, string(st.String("sempty", "").BindAttr(ctx, "input", attr, nil)))
		assertBoolAttrAbsent(t, attr, string(st.String("sfalse", "false").BindAttr(ctx, "input", attr, nil)))
		assertBoolAttrAbsent(t, attr, string(st.Int("zero", 0).BindAttr(ctx, "input", attr, nil)))
	}
	resetForTest()
	if v := string(New("t").Bool("b", false).BindAttr(ctx, "div", "data-state", nil)); !strings.Contains(v, `data-state="false"`) {
		t.Errorf("data-state false: %s", v)
	}
}

func TestBooleanAttrOnFollowsJSON(t *testing.T) {
	for _, v := range []any{nil, false, "", "false", 0, int32(0), uint(0), uint8(0), float32(0), 0.0, lockedFlag(false), json.Number("0"), json.Number("1e-400")} {
		if booleanAttrOn(v) {
			t.Errorf("%T(%v) reads on, want off", v, v)
		}
	}
	for _, v := range []any{true, "x", "0", 1, uint(3), float32(0.5), lockedFlag(true), json.Number("2"), json.Number("1e400"), json.Number("-1e400"), []int{}, map[string]int{}} {
		if !booleanAttrOn(v) {
			t.Errorf("%T(%v) reads off, want on", v, v)
		}
	}
}

func TestSignalURLGuardParity(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("requires Node.js")
	}
	src, err := os.ReadFile("../runtime/frag/kernel.js")
	if err != nil {
		t.Fatal(err)
	}
	_, rest, ok := strings.Cut(string(src), "_isUnsafeSignalUrl(attr, value) {")
	body, ok2 := "", false
	if ok {
		body, _, ok2 = strings.Cut(rest, "\n    },")
	}
	if !ok || !ok2 {
		t.Fatal("could not locate _isUnsafeSignalUrl in kernel.js")
	}
	cases := [][2]string{
		{"href", "javascript:alert(1)"}, {"HREF", "JavaScript:x"}, {"src", " \tjava\nscript:x"},
		{"href", "\x00javascript:x"}, {"action", "vbscript:x"}, {"formaction", "data:text/html,x"},
		{"xlink:href", "data:image/png;base64,AA"}, {"src", "DATA:IMAGE/svg+xml,x"}, {"href", "/ok"},
		{"href", "https://example.com"}, {"title", "javascript:x"}, {"data-x", "data:text/html,x"},
		{"href", "\u00a0javascript:x"}, {"href", "\ufeffjavascript:x"}, {"href", "java\u2028script:x"},
		{"href", "\u0085javascript:x"}, {"href", "\u3000vbscript:x"}, {"href", "jav\x7fascript:x"},
	}
	in, _ := json.Marshal(cases)
	script := "const f = function(attr, value) {" + body + "\n};\nconst cases = JSON.parse(process.argv[1]);\nprocess.stdout.write(JSON.stringify(cases.map(c => f(c[0], c[1]))));\n"
	out, err := exec.Command(node, "-e", script, string(in)).Output()
	if err != nil {
		t.Fatalf("node: %v", err)
	}
	var js []bool
	if err := json.Unmarshal(out, &js); err != nil || len(js) != len(cases) {
		t.Fatalf("node answered %q: %v", out, err)
	}
	for i, c := range cases {
		if goBlank := sanitizeSignalURL(c[0], c[1]) == ""; goBlank != js[i] {
			t.Errorf("%s=%q: Go=%v runtime=%v", c[0], c[1], goBlank, js[i])
		}
	}
}

func paintTestValues() []any {
	s := "say \"hi\" <b>"
	return []any{
		"", "plain", "a<b & c>d", "false", "0", true, false, paintFlag(false),
		0, 7, -3, int32(0), uint(5), 0.0, math.Copysign(0, -1), 0.1, -2.5, 1e-7, 0.000001,
		1e21, 1.23e23, 123456.5, float32(0.1), float32(1e-7), json.Number("1e-400"),
		json.Number("1e400"), json.Number("-1e400"), json.Number("-0"), json.Number("1.50"),
		int64(1<<53 + 1), int64(-(1<<60 + 1)), uint64(math.MaxUint64),
		nil, []string{"a<b", "c"}, []string{}, []int(nil), map[string]int{"10": 1, "9": 2, "a": 3, "01": 4},
		map[string]any{}, paintPair{A: "&", B: 2}, (*paintPair)(nil), []any{map[string]any{"10": "x", "9": []int{1}}},
		[]byte("hi"), &s,
	}
}

func TestSignalPaintMatchesSSRStamp(t *testing.T) {
	resetForTest()
	t.Cleanup(resetForTest)
	values := paintTestValues()
	st := New("paint")
	var body strings.Builder
	seeds := make([]string, len(values))
	for i, v := range values {
		sl := JSON[any](st, fmt.Sprintf("v%d", i), v)
		ctx := context.Background()
		body.WriteString(string(sl.Bind(ctx, "span", map[string]string{"id": fmt.Sprintf("t%d", i)})))
		body.WriteString(string(sl.BindAttr(ctx, "span", "title", map[string]string{"id": fmt.Sprintf("a%d", i)})))
		body.WriteString(string(sl.BindAttr(ctx, "span", "hidden", map[string]string{"id": fmt.Sprintf("b%d", i)})))
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatalf("value %d: %v", i, err)
		}
		seeds[i] = string(b)
	}
	js, err := runtime.RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	read := `(n) => [...Array(n).keys()].map(i => [document.getElementById('t'+i).textContent, document.getElementById('a'+i).getAttribute('title'), String(document.getElementById('b'+i).hasAttribute('hidden'))])`
	mux := http.NewServeMux()
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = w.Write([]byte(js))
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `<!doctype html><html><head><title>paint</title></head><body>%s<script>window.__ssr = (%s)(%d);</script><script src="/__gofastr/runtime.js"></script><p id="ready">ready</p></body></html>`, body.String(), read, len(values))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	seedJSON, _ := json.Marshal(seeds)
	paint := fmt.Sprintf(`(() => { const seeds = %s; seeds.forEach((s, i) => window.__gofastr.setSignal('paint.v' + i, JSON.parse(s))); return JSON.stringify({ssr: window.__ssr, client: (%s)(seeds.length)}); })()`, seedJSON, read)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
	var out string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`ready`)),
		chromedp.Poll[chromedp.Void](`!!window.__gofastr && typeof window.__gofastr.setSignal === 'function'`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedptest.EvalInto(paint, &out),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	var got struct{ SSR, Client [][3]*string }
	if err := json.Unmarshal([]byte(out), &got); err != nil || len(got.SSR) != len(values) || len(got.Client) != len(values) {
		t.Fatalf("browser answered %q: %v", out, err)
	}
	assertPaintParity(t, values, seeds, got.SSR, got.Client)
}

func assertPaintParity(t *testing.T, values []any, seeds []string, ssrRows, clientRows [][3]*string) {
	t.Helper()
	modes := [3]string{"text", "title", "hidden"}
	for i, v := range values {
		for m, name := range modes {
			if ssr, client := deref(ssrRows[i][m]), deref(clientRows[i][m]); ssr != client {
				t.Errorf("%T %s: SSR %s=%s runtime=%s", v, seeds[i], name, ssr, client)
			}
		}
	}
}

func deref(s *string) string {
	if s == nil {
		return "(absent)"
	}
	return fmt.Sprintf("%q", *s)
}
