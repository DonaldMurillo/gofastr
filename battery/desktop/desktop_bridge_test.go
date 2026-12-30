package desktop

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	appui "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/localapp"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/DonaldMurillo/gofastr/internal/outputtest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
	"github.com/chromedp/chromedp"
)

//gofastr:test-reads /gofastr.settings.yml
//gofastr:test-reads /framework/docs/content/desktop.md

func serveBridge(t *testing.T, b *Battery) *httptest.Server {
	t.Helper()
	b.freezeForTest()
	r := router.New()
	r.Get(enterPath, b.enterHandler())
	r.Post(callPattern, http.HandlerFunc(b.handleCall))
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	return srv
}

func newChokepointBattery(t *testing.T) (*Battery, *fakeShell, *atomic.Int64) {
	t.Helper()
	b, shell := newTestBattery(t)
	var called atomic.Int64
	if err := b.Register(Capability{
		Name: "testcap", Version: 1,
		Methods: []Method{
			{Name: "ungated", Handler: func(context.Context, json.RawMessage) (any, error) {
				called.Add(1)
				return map[string]any{"echo": "ungated"}, nil
			}},
			{Name: "gated", Permission: "test:thing", Handler: func(context.Context, json.RawMessage) (any, error) {
				called.Add(1)
				return map[string]any{"echo": "gated"}, nil
			}},
			{Name: "boom", Handler: func(context.Context, json.RawMessage) (any, error) {
				called.Add(1)
				return nil, errors.New("secret detail: /etc/passwd DSN postgres://u:p@h/db")
			}},
			{Name: "unimplemented", Handler: func(context.Context, json.RawMessage) (any, error) { return nil, ErrUnsupported }},
			{Name: "canceller", Handler: func(context.Context, json.RawMessage) (any, error) { return nil, context.Canceled }},
		},
	}); err != nil {
		t.Fatal(err)
	}
	return b, shell, &called
}

func doBridgeReq(t *testing.T, method, url, contentType, body string, hdr map[string]string) (*http.Response, string) {
	t.Helper()
	var r io.Reader
	if body != "" || method == http.MethodPost {
		r = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, url, r)
	if err != nil {
		t.Fatal(err)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := noRedirectClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	return resp, string(b)
}

func postCall(t *testing.T, srv *httptest.Server, path, contentType, body string) (int, string) {
	t.Helper()
	resp, out := doBridgeReq(t, http.MethodPost, srv.URL+path, contentType, body, nil)
	return resp.StatusCode, out
}

type brokenBodyReader struct{}

func (brokenBodyReader) Read([]byte) (int, error) { return 0, errors.New("broken body") }

func TestChokepointMethodAndContentTypeChecks(t *testing.T) {
	b, _, _ := newChokepointBattery(t)
	srv := serveBridge(t, b)
	if resp, _ := doBridgeReq(t, http.MethodGet, srv.URL+"/__gofastr/desktop/call/testcap/ungated", "", "", nil); resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("GET: %d, want 405", resp.StatusCode)
	}
	for _, tc := range []struct {
		ct, body string
		want     int
		sub      string
	}{
		{"text/plain", "{}", 415, ""},
		{"application/x-www-form-urlencoded", "a=b", 415, ""},
		{"application/json; charset=utf-8", "{}", 200, `"ok":true`},
		{"application/vnd.gofastr+json", "{}", 200, `"ok":true`},
	} {
		status, body := postCall(t, srv, "/__gofastr/desktop/call/testcap/ungated", tc.ct, tc.body)
		if status != tc.want || (tc.sub != "" && !strings.Contains(body, tc.sub)) {
			t.Fatalf("%s: %d %s, want %d %s", tc.ct, status, body, tc.want, tc.sub)
		}
	}
}

func TestChokepointSecFetchSiteRefused(t *testing.T) {
	b, _, _ := newChokepointBattery(t)
	srv := serveBridge(t, b)
	url := srv.URL + "/__gofastr/desktop/call/testcap/ungated"
	resp, body := doBridgeReq(t, http.MethodPost, url, "application/json", "{}", map[string]string{"Sec-Fetch-Site": "cross-site"})
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, `"denied"`) {
		t.Fatalf("cross-site: %d %s", resp.StatusCode, body)
	}
	for _, v := range []string{"same-origin", "none", ""} {
		hdr := map[string]string{}
		if v != "" {
			hdr["Sec-Fetch-Site"] = v
		}
		if r, _ := doBridgeReq(t, http.MethodPost, url, "application/json", "{}", hdr); r.StatusCode != 200 {
			t.Fatalf("Sec-Fetch-Site %q: %d, want 200", v, r.StatusCode)
		}
	}
}

func TestChokepointCrossSiteByOrigin(t *testing.T) {
	b, _, _ := newChokepointBattery(t)
	srv := serveBridge(t, b)
	url := srv.URL + "/__gofastr/desktop/call/testcap/ungated"
	host := strings.TrimPrefix(srv.URL, "http://")
	for _, c := range []struct {
		site, origin string
		want         int
	}{
		{"same-site", "http://evil.localhost:1", http.StatusForbidden},
		{"", "null", http.StatusForbidden},
		{"", "http://" + host, http.StatusOK},
	} {
		hdr := map[string]string{"Origin": c.origin}
		if c.site != "" {
			hdr["Sec-Fetch-Site"] = c.site
		}
		if r, _ := doBridgeReq(t, http.MethodPost, url, "application/json", "{}", hdr); r.StatusCode != c.want {
			t.Errorf("Sec-Fetch-Site %q Origin %q: %d, want %d", c.site, c.origin, r.StatusCode, c.want)
		}
	}
}

func TestChokepointOversizeBody(t *testing.T) {
	b, _, _ := newChokepointBattery(t)
	srv := serveBridge(t, b)
	big := `{"x":"` + strings.Repeat("a", 2<<20) + `"}`
	if status, body := postCall(t, srv, "/__gofastr/desktop/call/testcap/ungated", "application/json", big); status != http.StatusRequestEntityTooLarge || !strings.Contains(body, `"invalid_input"`) {
		t.Fatalf("oversize: %d %s", status, body)
	}
	req := httptest.NewRequest(http.MethodPost, "/__gofastr/desktop/call/testcap/ungated", brokenBodyReader{})
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	b.handleCall(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("unreadable body: %d %s, want 400", rec.Code, rec.Body.String())
	}
}

func TestChokepointUnknownCapabilityAndMethodIdenticalBodies(t *testing.T) {
	b, _, _ := newChokepointBattery(t)
	srv := serveBridge(t, b)
	capStatus, capBody := postCall(t, srv, "/__gofastr/desktop/call/nosuchcap/ungated", "application/json", "{}")
	_, methBody := postCall(t, srv, "/__gofastr/desktop/call/testcap/nosuchmethod", "application/json", "{}")
	if capStatus != 404 || capBody != methBody {
		t.Fatalf("404 mismatch: %d cap=%s method=%s", capStatus, capBody, methBody)
	}
	var env struct {
		OK    bool `json:"ok"`
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(capBody), &env); err != nil || env.OK || env.Error.Code != "not_found" {
		t.Fatalf("404 envelope: %s (%v)", capBody, err)
	}
}

func TestChokepointNonObjectBody(t *testing.T) {
	b, _, _ := newChokepointBattery(t)
	srv := serveBridge(t, b)
	path := "/__gofastr/desktop/call/testcap/ungated"
	for _, body := range []string{`[1,2]`, `5`, `"text"`, `true`} {
		if status, respBody := postCall(t, srv, path, "application/json", body); status != http.StatusBadRequest || !strings.Contains(respBody, `"invalid_input"`) {
			t.Fatalf("body %q: %d %s", body, status, respBody)
		}
	}
	if status, body := postCall(t, srv, path, "application/json", ""); status != 200 || !strings.Contains(body, `"ungated"`) {
		t.Fatalf("empty body: %d %s", status, body)
	}
	if status, _ := postCall(t, srv, path, "application/json", `{"x":1,"x":2}`); status != http.StatusBadRequest {
		t.Fatalf("duplicate keys: %d, want 400", status)
	}
}

func assertGatePersistCase(t *testing.T, decisions []Decision, wantStatus, wantPrompts int, wantFound bool, wantGrant string) {
	t.Helper()
	b, shell, _ := newChokepointBattery(t)
	shell.promptDecisions = decisions
	srv := serveBridge(t, b)
	for i := range 2 {
		if status, _ := postCall(t, srv, "/__gofastr/desktop/call/testcap/gated", "application/json", "{}"); status != wantStatus {
			t.Fatalf("call %d: status %d, want %d", i, status, wantStatus)
		}
	}
	if n := len(shell.prompts()); n != wantPrompts {
		t.Fatalf("prompted %d times, want %d", n, wantPrompts)
	}
	dec, found, _ := b.grants.Get(context.Background(), "testcap", "test:thing")
	if found != wantFound || (wantFound && dec != wantGrant) {
		t.Fatalf("grant = (%q, %v), want (%q, %v)", dec, found, wantGrant, wantFound)
	}
}

func TestChokepointPermissionGate(t *testing.T) {
	path := "/__gofastr/desktop/call/testcap/gated"
	t.Run("ungated method skips prompt", func(t *testing.T) {
		b, shell, _ := newChokepointBattery(t)
		srv := serveBridge(t, b)
		if status, _ := postCall(t, srv, "/__gofastr/desktop/call/testcap/ungated", "application/json", "{}"); status != 200 || len(shell.prompts()) != 0 {
			t.Fatalf("status=%d prompts=%d", status, len(shell.prompts()))
		}
	})
	t.Run("denied grant never reaches handler", func(t *testing.T) {
		b, _, called := newChokepointBattery(t)
		if err := b.grants.Set(context.Background(), "testcap", "test:thing", grantDeny); err != nil {
			t.Fatal(err)
		}
		srv := serveBridge(t, b)
		if status, body := postCall(t, srv, path, "application/json", "{}"); status != http.StatusForbidden || !strings.Contains(body, `"denied"`) || called.Load() != 0 {
			t.Fatalf("deny: %d %s called=%d", status, body, called.Load())
		}
	})
	t.Run("allowOnce does not persist and prompts again", func(t *testing.T) {
		assertGatePersistCase(t, []Decision{DecisionAllowOnce, DecisionAllowOnce}, 200, 2, false, "")
	})
	t.Run("allow persists and does not prompt again", func(t *testing.T) {
		assertGatePersistCase(t, []Decision{DecisionAllow}, 200, 1, true, grantAllow)
	})
	t.Run("deny persists", func(t *testing.T) {
		assertGatePersistCase(t, []Decision{DecisionDeny, DecisionDeny}, http.StatusForbidden, 1, true, grantDeny)
	})
	t.Run("prompt error is 500 internal", func(t *testing.T) {
		b, shell, _ := newChokepointBattery(t)
		shell.promptErr = errors.New("shell exploded")
		srv := serveBridge(t, b)
		if status, body := postCall(t, srv, path, "application/json", "{}"); status != http.StatusInternalServerError || strings.Contains(body, "shell exploded") {
			t.Fatalf("prompt error: %d %s", status, body)
		}
	})
	t.Run("concurrent first calls prompt once", func(t *testing.T) { assertConcurrentFirstCallsPromptOnce(t, path) })
}

func assertConcurrentFirstCallsPromptOnce(t *testing.T, path string) {
	t.Helper()
	b, shell, _ := newChokepointBattery(t)
	shell.promptDecisions = []Decision{DecisionAllow}
	srv := serveBridge(t, b)
	var wg sync.WaitGroup
	for range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if status, _ := postCall(t, srv, path, "application/json", "{}"); status != 200 {
				t.Errorf("concurrent call status %d", status)
			}
		}()
	}
	wg.Wait()
	if n := len(shell.prompts()); n != 1 {
		t.Fatalf("concurrent first calls prompted %d times, want 1", n)
	}
}

func TestChokepointErrorMapping(t *testing.T) {
	b, _, _ := newChokepointBattery(t)
	srv := serveBridge(t, b)
	status, body := postCall(t, srv, "/__gofastr/desktop/call/testcap/boom", "application/json", "{}")
	if status != http.StatusInternalServerError || !strings.Contains(body, "internal error") || strings.Contains(body, "secret detail") || strings.Contains(body, "postgres://") {
		t.Fatalf("boom: %d %s", status, body)
	}
	if status, _ := postCall(t, srv, "/__gofastr/desktop/call/testcap/unimplemented", "application/json", "{}"); status != http.StatusNotImplemented {
		t.Fatalf("unsupported: %d, want 501", status)
	}
	if status, _ := postCall(t, srv, "/__gofastr/desktop/call/testcap/canceller", "application/json", "{}"); status != http.StatusConflict {
		t.Fatalf("cancelled: %d, want 409", status)
	}
}

func TestChokepointResponseHeaders(t *testing.T) {
	b, _, _ := newChokepointBattery(t)
	srv := serveBridge(t, b)
	resp, _ := doBridgeReq(t, http.MethodPost, srv.URL+"/__gofastr/desktop/call/testcap/ungated", "application/json", "{}", nil)
	if resp.Header.Get("Content-Type") != "application/json" || resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("headers: ct=%q cc=%q", resp.Header.Get("Content-Type"), resp.Header.Get("Cache-Control"))
	}
}

func serveManifestAndScript(t *testing.T, freeze bool) *httptest.Server {
	t.Helper()
	b, _ := newTestBattery(t)
	if freeze {
		b.freezeForTest()
	}
	r := router.New()
	r.Get(manifestPath, b.serveManifest())
	r.Get(bridgeScriptFn, b.serveBridgeScript())
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	return srv
}

func TestBridgeScriptAndManifestBeforeFreeze503(t *testing.T) {
	srv := serveManifestAndScript(t, false)
	if resp, _ := doBridgeReq(t, http.MethodGet, srv.URL+manifestPath, "", "", nil); resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("manifest before freeze: %d, want 503", resp.StatusCode)
	}
	sresp, sbody := doBridgeReq(t, http.MethodGet, srv.URL+bridgeScriptFn, "", "", nil)
	if sresp.StatusCode != http.StatusOK || !strings.HasPrefix(sresp.Header.Get("Content-Type"), "application/javascript") ||
		!strings.Contains(sbody, "not running") || strings.Contains(sbody, "D.manifest") {
		t.Fatalf("bridge.js before freeze: %d ct=%q body=%.120s", sresp.StatusCode, sresp.Header.Get("Content-Type"), sbody)
	}
}

func TestBridgeScriptAndManifestAfterFreeze(t *testing.T) {
	srv := serveManifestAndScript(t, true)
	resp, body := doBridgeReq(t, http.MethodGet, srv.URL+manifestPath, "", "", nil)
	if resp.StatusCode != 200 || !strings.Contains(body, `"clipboard"`) || !strings.Contains(body, `"schema":1`) || resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("manifest: %d cc=%q body=%s", resp.StatusCode, resp.Header.Get("Cache-Control"), body)
	}
	sresp, sbody := doBridgeReq(t, http.MethodGet, srv.URL+bridgeScriptFn, "", "", nil)
	if sresp.StatusCode != 200 || !strings.Contains(sbody, "JSON.parse") || !strings.Contains(sbody, `D["clipboard"]`) || sresp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("bridge.js: %d cc=%q body=%s", sresp.StatusCode, sresp.Header.Get("Cache-Control"), sbody[:min(200, len(sbody))])
	}
}

func testManifest(t *testing.T) Manifest {
	t.Helper()
	b, _ := newTestBattery(t)
	noop := func(context.Context, json.RawMessage) (any, error) { return nil, nil }
	if err := b.Register(Capability{
		Name: "systeminfo", Description: "Host information.", Version: 2,
		Methods: []Method{
			{Name: "cpuCount", Description: "Number of CPUs.", Output: json.RawMessage(`{"type":"object","properties":{"count":{"type":"integer"}}}`), Handler: noop},
			{Name: "env", Description: "Environment name.", Input: json.RawMessage(`{"type":"object","properties":{"verbose":{"type":"boolean"}},"required":["verbose"]}`), Handler: noop},
		},
	}); err != nil {
		t.Fatal(err)
	}
	b.freezeForTest()
	m, err := b.Manifest()
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func assertBridgeJSStructure(t *testing.T, js string) {
	t.Helper()
	trimmed := strings.TrimSpace(js)
	for strings.HasPrefix(trimmed, "//") {
		_, after, found := strings.Cut(trimmed, "\n")
		if !found {
			break
		}
		trimmed = strings.TrimSpace(after)
	}
	if !strings.HasPrefix(trimmed, "(() => {") || !strings.HasSuffix(strings.TrimSpace(js), "})();") {
		t.Fatalf("bridge.js is not an IIFE: %q", trimmed[:min(60, len(trimmed))])
	}
	for _, pair := range [][2]string{{"{", "}"}, {"(", ")"}, {"[", "]"}} {
		if strings.Count(js, pair[0]) != strings.Count(js, pair[1]) {
			t.Errorf("unbalanced %q in bridge.js", pair[0])
		}
	}
}

func TestBridgeJSBracketStringAccessOnly(t *testing.T) {
	m := testManifest(t)
	js := string(BridgeJS(m))
	for _, l := range regexp.MustCompile(`D\.[a-z]+\s*=`).FindAllString(js, -1) {
		if l != "D.manifest =" && !strings.HasPrefix(l, "D.manifest=") {
			t.Fatalf("bare identifier assignment %q in generated bridge:\n%s", l, js)
		}
	}
	for _, want := range []string{`D["systeminfo"]`, `"cpuCount": (input) => D.call("systeminfo", "cpuCount", input)`, `D["clipboard"]`, `D["fs"]`, `D.manifest = JSON.parse("`} {
		if !strings.Contains(js, want) {
			t.Fatalf("generated bridge missing %q", want)
		}
	}
	_, rest, _ := strings.Cut(js, `JSON.parse("`)
	rawQuoted, _, ok := strings.Cut(rest, `")`)
	if !ok {
		t.Fatal("cannot find end of manifest string")
	}
	var unquoted string
	var parsed Manifest
	if err := json.Unmarshal([]byte(`"`+rawQuoted+`"`), &unquoted); err != nil {
		t.Fatalf("manifest literal unquote: %v", err)
	}
	if err := json.Unmarshal([]byte(unquoted), &parsed); err != nil || len(parsed.Capabilities) != len(m.Capabilities) {
		t.Fatalf("embedded manifest: len=%d want=%d err=%v", len(parsed.Capabilities), len(m.Capabilities), err)
	}
	assertBridgeJSStructure(t, js)
}

func TestBridgeJSNamesRefusedByRegistryNeverEmit(t *testing.T) {
	b, _ := newTestBattery(t)
	func() {
		defer func() { _ = recover() }()
		_ = b.Register(Capability{Name: "Bad Name", Version: 1,
			Methods: []Method{{Name: "x", Handler: func(context.Context, json.RawMessage) (any, error) { return nil, nil }}}})
	}()
	b.freezeForTest()
	m, err := b.Manifest()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(BridgeJS(m)), "Bad Name") {
		t.Fatal("unvalidated name reached generated script")
	}
}

func TestDTSNamespacesPerCapability(t *testing.T) {
	dts := DTS(testManifest(t))
	for _, want := range []string{
		"declare global", "interface Window", `"systeminfo": {`, "// v2",
		`"cpuCount": (): Promise<{ "count"?: number }>;`,
		`"env": (input: { "verbose": boolean }): Promise<void>;`,
		`"clipboard": {`, `"fs": {`,
	} {
		if !strings.Contains(dts, want) {
			t.Fatalf("DTS missing %q:\n%s", want, dts)
		}
	}
}

func unfrozenCallRouter(t *testing.T) (*Battery, *router.Router) {
	t.Helper()
	b, _ := newTestBattery(t)
	r := router.New()
	r.Post(callPattern, http.HandlerFunc(b.handleCall))
	return b, r
}

func bridgeInputRouter(t *testing.T) (*Battery, *router.Router) {
	t.Helper()
	b, r := unfrozenCallRouter(t)
	b.freezeForTest()
	return b, r
}

func postBridge(t *testing.T, r *router.Router, capName, method, body string) (int, string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, bridgePrefix+"/call/"+capName+"/"+method, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec.Code, rec.Body.String()
}

func TestCallRefusedBeforeRun(t *testing.T) {
	b, r := unfrozenCallRouter(t)
	reached := false
	if err := b.Register(Capability{Name: "probe", Version: 1, Methods: []Method{{
		Name: "ungated", Handler: func(context.Context, json.RawMessage) (any, error) {
			reached = true
			return map[string]any{"ok": true}, nil
		},
	}}}); err != nil {
		t.Fatal(err)
	}
	for _, p := range [][2]string{{"probe", "ungated"}, {"windows", "list"}, {"window", "title"}, {"clipboard", "writeText"}} {
		if code, body := postBridge(t, r, p[0], p[1], "{}"); code != http.StatusNotFound {
			t.Errorf("%s.%s before Run: %d %s, want 404", p[0], p[1], code, strings.TrimSpace(body))
		}
	}
	if reached {
		t.Fatal("capability handler ran before desktop host started")
	}
}

func TestCapsNotEnumerableBeforeRun(t *testing.T) {
	_, r := unfrozenCallRouter(t)
	rc, rb := postBridge(t, r, "clipboard", "writeText", "{}")
	ac, ab := postBridge(t, r, "nosuchcap", "writeText", "{}")
	mc, mb := postBridge(t, r, "clipboard", "nosuchmethod", "{}")
	if rc != ac || rb != ab || mc != ac || mb != ab {
		t.Errorf("pre-Run 404 bodies differ: reg=(%d %s) absent=(%d %s) missing=(%d %s)", rc, rb, ac, ab, mc, mb)
	}
}

func TestCallWorksOnceRunFroze(t *testing.T) {
	b, r := unfrozenCallRouter(t)
	b.freezeForTest()
	if code, body := postBridge(t, r, "windows", "list", "{}"); code != http.StatusOK {
		t.Fatalf("windows.list after freeze: %d %s", code, body)
	}
	if absent, _ := postBridge(t, r, "nosuchcap", "x", "{}"); absent != http.StatusNotFound {
		t.Fatalf("absent capability after freeze: %d, want 404", absent)
	}
}

func TestBridgeRefusesNULInBody(t *testing.T) {
	_, r := bridgeInputRouter(t)
	for _, s := range []struct{ cap, method, body string }{
		{"window", "setTitle", `{"title":"a\u0000b"}`},
		{"tray", "setTitle", `{"title":"a\u0000b"}`},
		{"windows", "open", `{"path":"/x","title":"a\u0000b"}`},
		{"dialogs", "saveFile", `{"defaultName":"a\u0000b"}`},
		{"dialogs", "openFile", `{"filters":[{"name":"n","extensions":["a\u0000b"]}]}`},
		{"clipboard", "writeText", `{"text":"a\u0000b"}`},
		{"notifications", "show", `{"title":"ok","body":"a\u0000b"}`},
		{"fs", "writeText", `{"path":"/tmp/x","text":"a\u0000b"}`},
	} {
		t.Run(s.cap+"."+s.method, func(t *testing.T) {
			if code, body := postBridge(t, r, s.cap, s.method, s.body); code != http.StatusBadRequest || !strings.Contains(body, CodeInvalidInput) {
				t.Fatalf("NUL body not refused: %d %s", code, strings.TrimSpace(body))
			}
		})
	}
}

func TestBridgeRefusesNULInNestedKey(t *testing.T) {
	_, r := bridgeInputRouter(t)
	if code, body := postBridge(t, r, "dialogs", "openFile", `{"filters":[{"name":"n","a\u0000b":1}]}`); code != http.StatusBadRequest || !strings.Contains(body, "NUL") {
		t.Fatalf("NUL nested key not refused: %d %s", code, strings.TrimSpace(body))
	}
}

func TestBridgeKeepsNormalBodies(t *testing.T) {
	_, r := bridgeInputRouter(t)
	for _, body := range []string{`{"title":"ok"}`, `{"title":"emoji 😀 and \"quotes\""}`, `{"title":"line\nbreak\ttab"}`} {
		if code, got := postBridge(t, r, "window", "setTitle", body); code == http.StatusBadRequest {
			t.Errorf("body %s refused: %s", body, strings.TrimSpace(got))
		}
	}
}

func TestBridgeRefusesNullBody(t *testing.T) {
	_, r := bridgeInputRouter(t)
	for _, body := range []string{"null", "123", `"s"`, "[]", "true"} {
		if code, got := postBridge(t, r, "window", "title", body); code != http.StatusBadRequest {
			t.Errorf("body %s: status %d, want 400: %s", body, code, strings.TrimSpace(got))
		}
	}
	for _, body := range []string{"", "{}"} {
		if code, _ := postBridge(t, r, "window", "title", body); code == http.StatusBadRequest {
			t.Errorf("body %q refused", body)
		}
	}
}

func TestNULRefusalBeatsThePermissionGate(t *testing.T) {
	b, r := bridgeInputRouter(t)
	shell := b.shell.(*fakeShell)
	if code, _ := postBridge(t, r, "clipboard", "writeText", `{"text":"a\u0000b"}`); code != http.StatusBadRequest {
		t.Fatalf("status %d, want 400", code)
	}
	if got := len(shell.prompts()); got != 0 {
		t.Fatalf("%d permission prompts for NUL body", got)
	}
}

func TestBridgeScriptsIgnoreChildFrames(t *testing.T) {
	script := BootstrapJS("main", false) + ";\n" + string(BridgeJS(Manifest{}))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `<script>window.loads=0;window.__gofastr={loadModule:()=>{window.loads++;return Promise.resolve()},desktop:{}};</script><script>%s</script>`, script)
		if r.URL.Path == "/" {
			fmt.Fprint(w, `<iframe src="/child"></iframe>`)
		}
	}))
	defer server.Close()
	ctx := chromedptest.Context(t)
	var result struct {
		Main, Child bool
		Loads       int
	}
	if err := chromedp.Do(ctx, chromedp.Navigate(server.URL),
		chromedp.Poll[chromedp.Void](`document.querySelector('iframe').contentWindow.document.readyState === 'complete'`),
		chromedptest.EvalInto(`({Main:!!window.__gofastr_desktop,Child:!!frames[0].__gofastr_desktop,Loads:frames[0].loads})`, &result)); err != nil {
		t.Fatal(err)
	}
	if !result.Main || result.Child || result.Loads != 0 {
		t.Fatalf("top-frame scripts: %+v", result)
	}
}

func regCap(name string) Capability {
	return Capability{Name: name, Version: 1, Methods: []Method{{
		Name: "do", Handler: func(context.Context, json.RawMessage) (any, error) { return nil, nil },
	}}}
}

func TestRegistryValidationRules(t *testing.T) {
	h := regCap("x").Methods[0].Handler
	for _, tc := range []struct {
		name string
		cap  Capability
		want string
	}{
		{"bad capability name", Capability{Name: "Bad-Name", Version: 1, Methods: regCap("x").Methods}, "capability name"},
		{"leading digit capability name", Capability{Name: "9clip", Version: 1, Methods: regCap("x").Methods}, "capability name"},
		{"version zero", Capability{Name: "clip", Version: 0, Methods: regCap("x").Methods}, "version"},
		{"no methods", Capability{Name: "clip", Version: 1}, "at least one method"},
		{"bad method name", Capability{Name: "clip", Version: 1, Methods: []Method{{Name: "Do-Thing", Handler: h}}}, "method name"},
		{"method name starts uppercase", Capability{Name: "clip", Version: 1, Methods: []Method{{Name: "Do", Handler: h}}}, "method name"},
		{"duplicate method names", Capability{Name: "clip", Version: 1, Methods: []Method{{Name: "do", Handler: h}, {Name: "do", Handler: h}}}, "duplicate method"},
		{"bad permission grammar", Capability{Name: "clip", Version: 1, Methods: []Method{{Name: "do", Permission: "clipboard", Handler: h}}}, "permission"},
		{"permission with wildcard", Capability{Name: "clip", Version: 1, Methods: []Method{{Name: "do", Permission: "clip:*", Handler: h}}}, "permission"},
		{"uppercase permission", Capability{Name: "clip", Version: 1, Methods: []Method{{Name: "do", Permission: "Clip:Write", Handler: h}}}, "permission"},
		{"nil handler", Capability{Name: "clip", Version: 1, Methods: []Method{{Name: "do"}}}, "Handler"},
		{"invalid input schema", Capability{Name: "clip", Version: 1, Methods: []Method{{Name: "do", Input: json.RawMessage(`{no`), Handler: h}}}, "Input"},
		{"invalid output schema", Capability{Name: "clip", Version: 1, Methods: []Method{{Name: "do", Output: json.RawMessage(`{no`), Handler: h}}}, "Output"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := newRegistry().register(tc.cap, "test"); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want substring %q", err, tc.want)
			}
		})
	}
}

func TestValidPermissionGrammarAccepted(t *testing.T) {
	cap := regCap("clip")
	cap.Methods[0].Permission = "clipboard:write"
	if err := newRegistry().register(cap, "test"); err != nil {
		t.Fatalf("valid permission rejected: %v", err)
	}
}

func TestDuplicateNamesFirstRegistrantSite(t *testing.T) {
	b, _ := newTestBattery(t)
	noop := func(context.Context, json.RawMessage) (any, error) { return nil, nil }
	_, file, firstLine, _ := runtime.Caller(0)
	if err := b.Register(Capability{Name: "myplug", Version: 1, Methods: []Method{{Name: "go", Handler: noop}}}); err != nil {
		t.Fatal(err)
	}
	err := b.Register(Capability{Name: "myplug", Version: 2, Methods: []Method{{Name: "other", Handler: noop}}})
	wantSite := filepath.Base(file) + ":" + strconv.Itoa(firstLine+1) + ")"
	if err == nil || !strings.Contains(err.Error(), wantSite) || !strings.Contains(err.Error(), "already registered") {
		t.Fatalf("duplicate err = %v, want %q and already registered", err, wantSite)
	}
}

func TestRegisterAfterFreezeFails(t *testing.T) {
	b, _ := newTestBattery(t)
	b.freezeForTest()
	if err := b.Register(regCap("lateplug")); err == nil || !strings.Contains(err.Error(), "froze") {
		t.Fatalf("register after freeze: %v", err)
	}
}

func TestManifestDeterministicAcrossRegistrationOrders(t *testing.T) {
	build := func(order []string) []byte {
		b, _ := newTestBattery(t)
		for _, name := range order {
			if err := b.Register(regCap(name)); err != nil {
				t.Fatal(err)
			}
		}
		b.freezeForTest()
		m, err := b.Manifest()
		if err != nil {
			t.Fatal(err)
		}
		out, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	if a, b2 := build([]string{"alpha", "zeta", "mid"}), build([]string{"zeta", "mid", "alpha"}); string(a) != string(b2) {
		t.Fatalf("manifest not deterministic:\n%s\n%s", a, b2)
	}
}

func TestManifestKeepsBigIntegers(t *testing.T) {
	b, _ := newTestBattery(t)
	cap := regCap("ledger")
	cap.Methods[0].Input = json.RawMessage(`{"type":"integer", "maximum":9007199254740993}`)
	if err := b.Register(cap); err != nil {
		t.Fatal(err)
	}
	b.freezeForTest()
	m, err := b.Manifest()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range m.Capabilities {
		if c.Name == "ledger" {
			if got := string(c.Methods[0].Input); got != `{"maximum":9007199254740993,"type":"integer"}` {
				t.Fatalf("manifest input schema = %s", got)
			}
			return
		}
	}
	t.Fatal("ledger capability missing from manifest")
}

func TestManifestBeforeFreezeIsError(t *testing.T) {
	b, _ := newTestBattery(t)
	if _, err := b.Manifest(); err == nil {
		t.Fatal("Manifest before freeze must error")
	}
}

func TestManifestShape(t *testing.T) {
	b, _ := newTestBattery(t)
	b.freezeForTest()
	m, err := b.Manifest()
	if err != nil {
		t.Fatal(err)
	}
	if m.Schema != 1 || m.Host.OS == "" || m.Host.Arch == "" || m.Host.Version == "" {
		t.Fatalf("manifest header incomplete: %+v", m)
	}
	got := map[string]bool{}
	for i, c := range m.Capabilities {
		got[c.Name] = true
		if i > 0 && m.Capabilities[i-1].Name > c.Name {
			t.Fatalf("capabilities not sorted at %s", c.Name)
		}
		checkManifestMethods(t, c)
	}
	for _, n := range []string{"window", "windows", "dialogs", "clipboard", "notifications", "fs", "tray"} {
		if !got[n] {
			t.Fatalf("core capability %s missing from manifest", n)
		}
	}
}

func checkManifestMethods(t *testing.T, c CapabilityInfo) {
	t.Helper()
	for j, mm := range c.Methods {
		if j > 0 && c.Methods[j-1].Name > mm.Name {
			t.Fatalf("methods of %s not sorted", c.Name)
		}
		if mm.Permission != "" && !rePermission.MatchString(mm.Permission) {
			t.Fatalf("manifest carries invalid permission %q", mm.Permission)
		}
	}
}

type manifestScreen struct{ component.ContextOnly }

func (manifestScreen) RenderCtx(context.Context) render.HTML {
	return html.Heading(html.HeadingConfig{Level: 1}, render.Text("Manifest"))
}

var _ component.Component = manifestScreen{}

func newManifestApp(name, id string, shell *fakeShell) (*framework.App, *Battery) {
	site := appui.NewApp(name)
	site.Register("/", manifestScreen{}, containerLayout("public"))
	b := New(Config{ID: id, Title: "M", Shell: shell})
	app := framework.NewApp(framework.WithConfig(framework.AppConfig{Name: strings.ToLower(name)}))
	app.Mount(uihost.New(site))
	app.RegisterBattery(b)
	return app, b
}

func captureManifestRun(t *testing.T, b *Battery, app *framework.App) string {
	t.Helper()
	var out string
	defer func() {
		if v := recover(); v != nil {
			t.Fatalf("panic: %v", v)
		}
	}()
	out = outputtest.Stdout(t, func() {
		if err := b.Run(app); err != nil {
			t.Errorf("Run in manifest mode: %v", err)
		}
	})
	return out
}

func TestRunManifestModePrintsManifestWithoutWindow(t *testing.T) {
	t.Setenv(ManifestEnv, "1")
	shell := newFakeShell()
	app, b := newManifestApp("ManifestApp", "manifest.example.app", shell)
	out := captureManifestRun(t, b, app)
	for _, sub := range []string{`"schema": 1`, `"clipboard"`, `"window"`, `"fs"`} {
		if !strings.Contains(out, sub) {
			t.Fatalf("manifest output missing %s:\n%s", sub, out)
		}
	}
	if _, ran := shell.config(); ran {
		t.Fatal("manifest mode ran the shell")
	}
	if err := b.Register(Capability{Name: "late", Version: 1}); err == nil {
		t.Fatal("Register after manifest-mode freeze accepted")
	}
}

type capPlugin struct{ b *Battery }

func (p capPlugin) Name() string { return "capplugin" }
func (p capPlugin) Init(*framework.App) error {
	return p.b.Register(Capability{Name: "plugcap", Version: 1, Methods: []Method{{
		Name: "go", Handler: func(context.Context, json.RawMessage) (any, error) { return nil, nil },
	}}})
}

func TestManifestModeIncludesPluginCapabilities(t *testing.T) {
	t.Setenv(ManifestEnv, "1")
	t.Setenv("GOFASTR_DESKTOP_DATA_DIR", t.TempDir())
	app, b := newManifestApp("ManifestPlugin", "manifestplug.example.app", newFakeShell())
	app.RegisterPlugin(capPlugin{b})
	if out := captureManifestRun(t, b, app); !strings.Contains(out, `"plugcap"`) {
		t.Fatalf("plugin capability missing from manifest:\n%s", out)
	}
}

func TestInitTwiceIsRefused(t *testing.T) {
	site := appui.NewApp("Twice")
	site.Register("/", manifestScreen{}, containerLayout("public"))
	app := framework.NewApp(framework.WithConfig(framework.AppConfig{Name: "twice"}))
	app.Mount(uihost.New(site))
	b := New(Config{ID: "twice.example.app", Shell: newFakeShell(), DataDir: t.TempDir()})
	if err := b.Init(app); err != nil {
		t.Fatal(err)
	}
	if err := b.Init(app); err == nil {
		t.Fatal("second Init accepted")
	}
}

func TestRunRefusesAnUnregisteredBattery(t *testing.T) {
	shell := newFakeShell()
	b := New(Config{ID: "unregistered.example.app", Shell: shell})
	err := b.Run(framework.NewApp(framework.WithConfig(framework.AppConfig{Name: "unregistered"})))
	if err == nil || !strings.Contains(err.Error(), "not registered") {
		t.Fatalf("Run unregistered = %v", err)
	}
	if _, ran := shell.config(); ran {
		t.Fatal("Run reached shell")
	}
}

func TestRunTurnsWorktreeIsolationOff(t *testing.T) {
	t.Setenv("GOFASTR_ISOLATION", "probe")
	t.Setenv("GOFASTR_DESKTOP_DATA_DIR", t.TempDir())
	shell := newFakeShell()
	app, b := newManifestApp("Isolation", "isolation.example.app", shell)
	done := make(chan error, 1)
	go func() { done <- b.Run(app) }()
	waitFor(t, "the shell to run", func() bool { _, ok := shell.config(); return ok })
	got := os.Getenv("GOFASTR_ISOLATION")
	shell.Quit()
	<-done
	if got != "off" {
		t.Fatalf("GOFASTR_ISOLATION during Run = %q, want off", got)
	}
}

type failingEvalWindow struct{ *fakeWindow }

func (failingEvalWindow) Eval(string) error { return fmt.Errorf("eval failed") }

func TestEmitKeepsGoingPastAFailedWindow(t *testing.T) {
	b, _ := newTestBattery(t)
	main, w2 := failingEvalWindow{&fakeWindow{id: MainWindowID}}, &fakeWindow{id: "w2"}
	b.window, b.windows[MainWindowID], b.windows["w2"], b.winOrder = main, main, w2, []string{"w2"}
	if err := b.Emit("ping", nil); err == nil {
		t.Fatal("Emit hid failed window error")
	}
	if len(w2.evaluated) != 1 {
		t.Fatalf("w2 evals = %d, want 1", len(w2.evaluated))
	}
}

func TestFocusBeforeAnyWindowIsDroppedQuietly(t *testing.T) {
	b, _ := newTestBattery(t)
	var buf bytes.Buffer
	b.logger = slog.New(slog.NewTextHandler(&buf, nil))
	b.emitWindowFocus(MainWindowID)
	b.emitAppearance(Appearance{ReduceTransparency: true})
	if buf.Len() != 0 {
		t.Fatalf("startup focus/appearance logged:\n%s", buf.String())
	}
}

func TestEmitAfterStopFails(t *testing.T) {
	b, _ := newTestBattery(t)
	w := &fakeWindow{id: MainWindowID}
	b.window, b.windows[MainWindowID] = w, w
	if err := b.OnStop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := b.Emit("late", nil); err == nil {
		t.Fatal("Emit after OnStop reached stopped window")
	}
}

func assertGrantStoreRoundTrip(t *testing.T, s GrantStore) {
	t.Helper()
	ctx := context.Background()
	if _, found, err := s.Get(ctx, "clipboard", "clipboard:read"); err != nil || found {
		t.Fatalf("initial Get = (%v, %v)", found, err)
	}
	if err := s.Set(ctx, "clipboard", "clipboard:read", grantAllow); err != nil {
		t.Fatal(err)
	}
	if dec, found, err := s.Get(ctx, "clipboard", "clipboard:read"); err != nil || !found || dec != grantAllow {
		t.Fatalf("Get after Set = (%q, %v, %v)", dec, found, err)
	}
	if err := s.Set(ctx, "clipboard", "clipboard:read", grantDeny); err != nil {
		t.Fatal(err)
	}
	if dec, _, _ := s.Get(ctx, "clipboard", "clipboard:read"); dec != grantDeny {
		t.Fatalf("decision after overwrite = %q", dec)
	}
	if err := s.Reset(ctx); err != nil {
		t.Fatal(err)
	}
	if _, found, err := s.Get(ctx, "clipboard", "clipboard:read"); err != nil || found {
		t.Fatalf("Get after Reset = (%v, %v)", found, err)
	}
	if err := s.Set(ctx, "x", "x:y", "maybe"); err == nil {
		t.Fatal("garbage decision accepted")
	}
}

func TestSQLGrantStoreRoundTrip(t *testing.T) {
	db, err := localapp.OpenDB(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	s := newSQLGrantStore(db)
	if err := s.ensureSchema(context.Background()); err != nil {
		t.Fatal(err)
	}
	assertGrantStoreRoundTrip(t, s)
}

func TestSQLGrantStoreSurvivesReopen(t *testing.T) {
	dir := t.TempDir()
	db1, err := localapp.OpenDB(dir)
	if err != nil {
		t.Fatal(err)
	}
	s1 := newSQLGrantStore(db1)
	if err := errors.Join(s1.ensureSchema(context.Background()), s1.Set(context.Background(), "fs", "fs:read", grantAllow)); err != nil {
		t.Fatal(err)
	}
	db1.Close()
	db2, err := localapp.OpenDB(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db2.Close() })
	if dec, found, err := newSQLGrantStore(db2).Get(context.Background(), "fs", "fs:read"); err != nil || !found || dec != grantAllow {
		t.Fatalf("reopened Get = (%q, %v, %v)", dec, found, err)
	}
}

func TestMemGrantStore(t *testing.T) { assertGrantStoreRoundTrip(t, newMemGrantStore()) }

type promptCancelShell struct {
	*fakeShell
	cancel   func()
	decision Decision
}

func (s *promptCancelShell) Prompt(_ context.Context, req PermissionRequest) (Decision, error) {
	s.fakeShell.mu.Lock()
	s.fakeShell.promptRequests = append(s.fakeShell.promptRequests, req)
	s.fakeShell.mu.Unlock()
	if s.cancel != nil {
		s.cancel()
		s.cancel = nil
	}
	return s.decision, nil
}

func newSQLiteGrants(t *testing.T) *sqlGrantStore {
	t.Helper()
	db, err := sql.Open("sqlite3", "file:"+filepath.ToSlash(filepath.Join(t.TempDir(), "grants.db")))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	store := newSQLGrantStore(db)
	if err := store.ensureSchema(context.Background()); err != nil {
		t.Fatal(err)
	}
	return store
}

func methodNamed(t *testing.T, b *Battery, capName, method string) (Capability, Method) {
	t.Helper()
	c, ok := b.reg.lookup(capName)
	if !ok {
		t.Fatalf("capability %q not registered", capName)
	}
	for _, m := range c.Methods {
		if m.Name == method {
			return c, m
		}
	}
	t.Fatalf("method %s.%s not registered", capName, method)
	return Capability{}, Method{}
}

func assertAbortPersistence(t *testing.T, dec Decision, wantProceed bool, wantCode string) {
	t.Helper()
	b, fake := newTestBattery(t)
	b.grants = newSQLiteGrants(t)
	ctx, cancel := context.WithCancel(context.Background())
	b.shell = &promptCancelShell{fakeShell: fake, cancel: cancel, decision: dec}
	c, m := methodNamed(t, b, "clipboard", "writeText")
	if proceed, code := b.authorizeCall(ctx, c, m); proceed != wantProceed {
		t.Fatalf("first call: proceed=%v code=%q, want %v", proceed, code, wantProceed)
	}
	if proceed, code := b.authorizeCall(context.Background(), c, m); proceed != wantProceed || (wantCode != "" && code != wantCode) {
		t.Fatalf("second call: proceed=%v code=%q", proceed, code)
	}
	if got := len(fake.prompts()); got != 1 {
		t.Fatalf("%d alerts, want 1", got)
	}
}

func TestDenyPersistsWhenPageAborts(t *testing.T) {
	assertAbortPersistence(t, DecisionDeny, false, CodeDenied)
}
func TestAllowPersistsWhenPageAborts(t *testing.T) {
	assertAbortPersistence(t, DecisionAllow, true, "")
}

func TestAllowOnceStillNeverPersists(t *testing.T) {
	b, fake := newTestBattery(t)
	b.grants = newSQLiteGrants(t)
	fake.promptDecisions = []Decision{DecisionAllowOnce, DecisionAllowOnce}
	c, m := methodNamed(t, b, "clipboard", "writeText")
	for i := range 2 {
		if proceed, _ := b.authorizeCall(context.Background(), c, m); !proceed {
			t.Fatalf("call %d refused", i)
		}
	}
	if got := len(fake.prompts()); got != 2 {
		t.Fatalf("%d alerts, want 2", got)
	}
}

func TestGrantIsKeyedOnItsCapability(t *testing.T) {
	b, fake := newTestBattery(t)
	b.grants = newSQLiteGrants(t)
	if err := b.Register(Capability{Name: "sidecar", Version: 1, Methods: []Method{{
		Name: "readText", Permission: "fs:read", Handler: func(context.Context, json.RawMessage) (any, error) { return nil, nil },
	}}}); err != nil {
		t.Fatal(err)
	}
	fake.promptDecisions = []Decision{DecisionAllow, DecisionAllow}
	coreCap, coreM := methodNamed(t, b, "fs", "readText")
	if proceed, _ := b.authorizeCall(context.Background(), coreCap, coreM); !proceed {
		t.Fatal("core fs.readText refused")
	}
	sideCap, sideM := methodNamed(t, b, "sidecar", "readText")
	b.authorizeCall(context.Background(), sideCap, sideM)
	if got := len(fake.prompts()); got != 2 {
		t.Fatalf("%d alerts, want 2", got)
	}
}

type blockingPromptShell struct {
	*fakeShell
	entered chan struct{}
	release chan Decision
}

func (s *blockingPromptShell) Prompt(_ context.Context, req PermissionRequest) (Decision, error) {
	s.fakeShell.mu.Lock()
	s.fakeShell.promptRequests = append(s.fakeShell.promptRequests, req)
	s.fakeShell.mu.Unlock()
	s.entered <- struct{}{}
	return <-s.release, nil
}

func TestQueuedPromptGivesUpWithItsRequest(t *testing.T) {
	b, fake := newTestBattery(t)
	shell := &blockingPromptShell{fakeShell: fake, entered: make(chan struct{}, 2), release: make(chan Decision, 1)}
	b.shell = shell
	c, m := methodNamed(t, b, "clipboard", "writeText")
	first := make(chan bool, 1)
	go func() { proceed, _ := b.authorizeCall(context.Background(), c, m); first <- proceed }()
	<-shell.entered
	ctx, cancel := context.WithCancel(context.Background())
	queued := make(chan string, 1)
	go func() { _, code := b.authorizeCall(ctx, c, m); queued <- code }()
	cancel()
	select {
	case code := <-queued:
		if code != CodeCancelled {
			t.Fatalf("aborted queued call: code %q, want %q", code, CodeCancelled)
		}
	case <-time.After(2 * time.Second):
		shell.release <- DecisionDeny
		t.Fatal("queued call kept waiting after request ended")
	}
	shell.release <- DecisionAllow
	if !<-first {
		t.Fatal("answered call did not proceed")
	}
	if proceed, _ := b.authorizeCall(context.Background(), c, m); !proceed || len(fake.prompts()) != 1 {
		t.Fatalf("follow-up proceed=%v prompts=%d", proceed, len(fake.prompts()))
	}
}

func TestConcurrentFirstCallsShowOneAlert(t *testing.T) {
	b, fake := newTestBattery(t)
	shell := &blockingPromptShell{fakeShell: fake, entered: make(chan struct{}, 2), release: make(chan Decision, 2)}
	b.shell = shell
	c, m := methodNamed(t, b, "clipboard", "writeText")
	results := make(chan bool, 2)
	go func() { proceed, _ := b.authorizeCall(context.Background(), c, m); results <- proceed }()
	<-shell.entered
	go func() { proceed, _ := b.authorizeCall(context.Background(), c, m); results <- proceed }()
	time.Sleep(50 * time.Millisecond)
	shell.release <- DecisionAllow
	shell.release <- DecisionDeny
	for range 2 {
		if !<-results {
			t.Fatal("waiting call refused")
		}
	}
	if got := len(fake.prompts()); got != 1 {
		t.Fatalf("%d alerts, want 1", got)
	}
}

func TestUnknownStoredDecisionReadsAsDeny(t *testing.T) {
	b, fake := newTestBattery(t)
	store := newSQLiteGrants(t)
	b.grants = store
	if _, err := store.db.Exec(`INSERT INTO desktop_grants (capability, permission, decision, granted_at) VALUES ('clipboard', 'clipboard:write', 'garbage', CURRENT_TIMESTAMP)`); err != nil {
		t.Fatal(err)
	}
	c, m := methodNamed(t, b, "clipboard", "writeText")
	if proceed, code := b.authorizeCall(context.Background(), c, m); proceed || code != CodeDenied || len(fake.prompts()) != 0 {
		t.Fatalf("garbage grant: proceed=%v code=%q prompts=%d", proceed, code, len(fake.prompts()))
	}
}

type deadlineStore struct {
	*memGrantStore
	deadline time.Time
	bounded  bool
}

func (s *deadlineStore) Set(ctx context.Context, capability, permission, decision string) error {
	s.deadline, s.bounded = ctx.Deadline()
	return s.memGrantStore.Set(ctx, capability, permission, decision)
}

func TestGrantWriteIsBoundedByGrantWriteTimeout(t *testing.T) {
	b, fake := newTestBattery(t)
	store := &deadlineStore{memGrantStore: newMemGrantStore()}
	b.grants, fake.promptDecisions = store, []Decision{DecisionDeny}
	c, m := methodNamed(t, b, "clipboard", "writeText")
	before := time.Now()
	b.authorizeCall(context.Background(), c, m)
	if !store.bounded || store.deadline.After(time.Now().Add(grantWriteTimeout)) || store.deadline.Before(before) {
		t.Fatalf("grant write deadline = (%v, %v), want within %v", store.deadline, store.bounded, grantWriteTimeout)
	}
}

type failingReadStore struct {
	*memGrantStore
	failOn, gets int
}

func (s *failingReadStore) Get(ctx context.Context, capability, permission string) (string, bool, error) {
	s.gets++
	if s.gets == s.failOn {
		return "", false, errors.New("disk I/O error")
	}
	return s.memGrantStore.Get(ctx, capability, permission)
}

func TestGrantReadErrorFailsClosed(t *testing.T) {
	for _, failOn := range []int{1, 2} {
		t.Run(fmt.Sprintf("read %d", failOn), func(t *testing.T) {
			b, shell, called := newChokepointBattery(t)
			b.grants = &failingReadStore{memGrantStore: newMemGrantStore(), failOn: failOn}
			shell.promptDecisions = []Decision{DecisionAllow}
			srv := serveBridge(t, b)
			status, body := postCall(t, srv, "/__gofastr/desktop/call/testcap/gated", "application/json", "{}")
			if status != http.StatusInternalServerError || !strings.Contains(body, `"`+CodeInternal+`"`) || len(shell.prompts()) != 0 || called.Load() != 0 {
				t.Fatalf("failOn=%d: %d %s prompts=%d called=%d", failOn, status, body, len(shell.prompts()), called.Load())
			}
		})
	}
}

func noRedirectClient() *http.Client {
	return &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func serveHandshake(t *testing.T, b *Battery) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.Handle(enterPath, b.enterHandler())
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") })
	srv := httptest.NewServer(b.gateMiddleware()(mux))
	t.Cleanup(srv.Close)
	b.armGate()
	b.setHostPin(strings.TrimPrefix(srv.URL, "http://"))
	return srv
}

func doGet(t *testing.T, url, cookie string) *http.Response {
	t.Helper()
	hdr := map[string]string{}
	if cookie != "" {
		hdr["Cookie"] = cookie
	}
	resp, _ := doBridgeReq(t, http.MethodGet, url, "", "", hdr)
	return resp
}

func TestGateRefusesWithoutCookie(t *testing.T) {
	b, _ := newTestBattery(t)
	srv := serveHandshake(t, b)
	if resp := doGet(t, srv.URL+"/", ""); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("no cookie: %d, want 403", resp.StatusCode)
	}
}

func TestGateRefusesForgedCookieOfRightLength(t *testing.T) {
	b, _ := newTestBattery(t)
	srv := serveHandshake(t, b)
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		t.Fatal(err)
	}
	if resp := doGet(t, srv.URL+"/", sessionCookieName+"="+base64.RawURLEncoding.EncodeToString(raw[:])); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("forged cookie: %d, want 403", resp.StatusCode)
	}
}

func TestGateRefusesWrongHost(t *testing.T) {
	b, _ := newTestBattery(t)
	srv := serveHandshake(t, b)
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/", nil)
	req.Header.Set("Cookie", sessionCookieName+"="+b.sessionValue)
	req.Host = "evil.example:8080"
	resp, err := noRedirectClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("wrong Host: %d, want 403", resp.StatusCode)
	}
}

func TestGateAcceptsWithSessionCookie(t *testing.T) {
	b, _ := newTestBattery(t)
	srv := serveHandshake(t, b)
	if resp := doGet(t, srv.URL+"/anything", sessionCookieName+"="+b.sessionValue); resp.StatusCode != http.StatusOK {
		t.Fatalf("valid cookie: %d, want 200", resp.StatusCode)
	}
}

func TestGateAcceptsStaleDuplicateCookieBeforeRealOne(t *testing.T) {
	b, _ := newTestBattery(t)
	srv := serveHandshake(t, b)
	cookie := sessionCookieName + "=stalevalue; " + sessionCookieName + "=" + b.sessionValue
	if resp := doGet(t, srv.URL+"/", cookie); resp.StatusCode != http.StatusOK {
		t.Fatalf("stale duplicate cookie: %d, want 200", resp.StatusCode)
	}
}

func TestGateArmingDecidesWhetherItGates(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") })
	b, _ := newTestBattery(t)
	srv := httptest.NewServer(b.gateMiddleware()(mux))
	t.Cleanup(srv.Close)
	b.armGate()
	if resp := doGet(t, srv.URL+"/", sessionCookieName+"="+b.sessionValue); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("armed before pin: %d, want 403", resp.StatusCode)
	}
	b2, _ := newTestBattery(t)
	srv2 := httptest.NewServer(b2.gateMiddleware()(mux))
	t.Cleanup(srv2.Close)
	if resp := doGet(t, srv2.URL+"/", ""); resp.StatusCode != http.StatusOK {
		t.Fatalf("unarmed: %d, want 200", resp.StatusCode)
	}
}

func TestEnterFlow(t *testing.T) {
	b, _ := newTestBattery(t)
	srv := serveHandshake(t, b)
	if resp := doGet(t, srv.URL+enterPath, ""); resp.StatusCode != http.StatusForbidden || resp.Header.Get("Content-Type") == "application/json" {
		t.Fatalf("enter without token: %d ct=%q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	if presp, _ := doBridgeReq(t, http.MethodPost, srv.URL+enterPath+"?t="+b.bootToken, "", "", nil); presp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("POST enter: %d, want 405", presp.StatusCode)
	}
	resp := doGet(t, srv.URL+enterPath+"?t="+b.bootToken, "")
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/" {
		t.Fatalf("enter with token: %d loc=%q", resp.StatusCode, resp.Header.Get("Location"))
	}
	cookies := resp.Cookies()
	if len(cookies) != 1 || cookies[0].Name != sessionCookieName {
		t.Fatalf("cookies = %+v", cookies)
	}
	c := cookies[0]
	if !c.HttpOnly || c.SameSite != http.SameSiteStrictMode || c.Secure || c.MaxAge != 0 || !c.Expires.IsZero() || c.Path != "/" {
		t.Fatalf("unexpected cookie attributes: %+v", c)
	}
	if resp := doGet(t, srv.URL+enterPath+"?t="+b.bootToken, ""); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("token replay: %d, want 403", resp.StatusCode)
	}
}

func TestEnterSingleUseUnderConcurrency(t *testing.T) {
	b, _ := newTestBattery(t)
	srv := httptest.NewServer(b.enterHandler())
	t.Cleanup(srv.Close)
	var wg sync.WaitGroup
	statuses := make([]int, 8)
	for i := range statuses {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			statuses[i] = doGet(t, srv.URL+enterPath+"?t="+b.bootToken, "").StatusCode
		}(i)
	}
	wg.Wait()
	found, forbidden := 0, 0
	for _, s := range statuses {
		if s == http.StatusFound {
			found++
		} else if s == http.StatusForbidden {
			forbidden++
		}
	}
	if found != 1 || forbidden != len(statuses)-1 {
		t.Fatalf("single-use enter under race: found=%d forbidden=%d", found, forbidden)
	}
}

func serveOpen(t *testing.T) (*Battery, *httptest.Server) {
	t.Helper()
	b := New(Config{ID: "test.example.app", Title: "Test", Shell: newFakeShell(), Logger: testLogger(t), OpenPrefixes: []string{"/api"}})
	b.grants, b.user = newMemGrantStore(), localapp.ForID("local-user")
	who := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u, ok := handler.GetUser(r.Context()); ok {
			if lu, ok := u.(*localapp.User); ok {
				_, _ = io.WriteString(w, lu.GetID())
				return
			}
		}
		_, _ = io.WriteString(w, "anonymous")
	})
	srv := httptest.NewServer(b.gateMiddleware()(b.localUserMiddleware()(who)))
	t.Cleanup(srv.Close)
	b.armGate()
	b.setHostPin(strings.TrimPrefix(srv.URL, "http://"))
	return b, srv
}

func openDo(t *testing.T, method, url, host, cookie string, hdr map[string]string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(method, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	if host != "" {
		req.Host = host
	}
	if cookie != "" {
		req.Header.Set("Cookie", cookie)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := noRedirectClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

func TestDesktopOpenPrefixPassesAnonymous(t *testing.T) {
	_, srv := serveOpen(t)
	for _, m := range []string{http.MethodGet, http.MethodPost} {
		if code, body := openDo(t, m, srv.URL+"/api/things", "", "", nil); code != http.StatusOK || body != "anonymous" {
			t.Errorf("%s /api/things = %d %q", m, code, body)
		}
	}
}

func TestDesktopOpenPrefixLeavesEverythingElseGated(t *testing.T) {
	_, srv := serveOpen(t)
	for _, p := range []string{"/", "/apix", "/api//x", "/api%2F..%2Fadmin", "/__gofastr/desktop/bridge"} {
		if code, _ := openDo(t, http.MethodGet, srv.URL+p, "", "", nil); code != http.StatusForbidden {
			t.Errorf("GET %s = %d, want 403", p, code)
		}
	}
}

func TestDesktopOpenPrefixKeepsHostPin(t *testing.T) {
	_, srv := serveOpen(t)
	if code, _ := openDo(t, http.MethodGet, srv.URL+"/api/things", "attacker.example:80", "", nil); code != http.StatusForbidden {
		t.Fatalf("rebinding Host = %d, want 403", code)
	}
}

func TestDesktopOpenPrefixRefusesCrossSiteWrite(t *testing.T) {
	_, srv := serveOpen(t)
	for _, tc := range []struct {
		method string
		hdr    map[string]string
		want   int
	}{
		{http.MethodPost, map[string]string{"Sec-Fetch-Site": "cross-site"}, http.StatusForbidden},
		{http.MethodPost, map[string]string{"Sec-Fetch-Site": "cross-site", "Content-Type": "application/json"}, http.StatusOK},
		{http.MethodOptions, map[string]string{"Sec-Fetch-Site": "cross-site", "Origin": "https://spa.example", "Access-Control-Request-Method": "POST"}, http.StatusOK},
	} {
		if code, _ := openDo(t, tc.method, srv.URL+"/api/things", "", "", tc.hdr); code != tc.want {
			t.Fatalf("%s %v = %d, want %d", tc.method, tc.hdr, code, tc.want)
		}
	}
}

func TestDesktopOpenPrefixWindowStaysSignedIn(t *testing.T) {
	b, srv := serveOpen(t)
	if code, body := openDo(t, http.MethodGet, srv.URL+"/api/things", "", sessionCookieName+"="+b.sessionValue, nil); code != http.StatusOK || body != "local-user" {
		t.Fatalf("window GET = %d %q", code, body)
	}
}

func TestDesktopOpenPrefixValidatedAtNew(t *testing.T) {
	for _, p := range []string{"/", "/__gofastr/desktop", "api", "/api/"} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("New accepted OpenPrefixes %q", p)
				}
			}()
			New(Config{ID: "test.example.app", Title: "Test", Shell: newFakeShell(), Logger: testLogger(t), OpenPrefixes: []string{p}})
		}()
	}
}

func TestDesktopNewCopiesOpenPrefixes(t *testing.T) {
	prefixes := []string{"/api"}
	b := New(Config{ID: "test.example.app", Title: "Test", Shell: newFakeShell(), Logger: testLogger(t), OpenPrefixes: prefixes})
	prefixes[0] = "/"
	if b.cfg.OpenPrefixes[0] != "/api" {
		t.Fatalf("New aliased OpenPrefixes: %v", b.cfg.OpenPrefixes)
	}
}

type localeScreen struct{}

func (localeScreen) Render() render.HTML { return render.Text("home") }

func TestDesktopGateTakesLocaleOffOnce(t *testing.T) {
	t.Setenv("GOFASTR_ISOLATION", "off")
	cat := i18n.NewMapCatalog()
	cat.Set("pl", i18n.Define("desktop.locale.word", "word").Key(), i18n.Message{Text: "słowo"})
	site := appui.NewApp("DesktopLocale")
	site.Register("/", localeScreen{}, nil)
	b := New(Config{ID: "locale.example.app", Title: "L", Shell: newFakeShell(), Logger: testLogger(t), DataDir: t.TempDir(), OpenPrefixes: []string{"/api"}})
	app := framework.NewApp(framework.WithI18n(i18n.NewTranslator(cat, "en")), framework.WithLocalePrefixes())
	app.Mount(uihost.New(site))
	text := func(s string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, s) }
	}
	app.Router().Get("/api/things", text("open"))
	app.Router().Get("/{name}/api/things", text("param-route"))
	app.RegisterBattery(b)
	b.armGate()
	ready := make(chan string, 1)
	app.OnReady(func(addr string) {
		b.setHostPin(addr)
		select {
		case ready <- addr:
		default:
		}
	})
	go func() { _ = app.Start("127.0.0.1:0") }()
	addr := <-ready
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = app.Shutdown(ctx)
	})
	for _, c := range []struct {
		path string
		want int
	}{
		{"/api/things", http.StatusOK},
		{"/pl/api/things", http.StatusOK},
		{"/pl/pl/api/things", http.StatusForbidden},
		{"/x/pl/api/things", http.StatusForbidden},
		{"/pl/gated", http.StatusForbidden},
	} {
		if resp, body := doBridgeReq(t, http.MethodGet, "http://"+addr+c.path, "", "", nil); resp.StatusCode != c.want {
			t.Errorf("GET %s = %d %q; want %d", c.path, resp.StatusCode, body, c.want)
		}
	}
}

func TestJSStringsNeverUseGoUnicodeEscapes(t *testing.T) {
	const tag = "x\U000E0001y"
	b, _ := newTestBattery(t)
	win := &fakeWindow{}
	setMainWindow(b, win)
	if err := b.Emit("evt", map[string]any{"text": tag}); err != nil {
		t.Fatalf("Emit: %v", err)
	}
	evals := win.evals()
	if len(evals) == 0 || strings.Contains(evals[len(evals)-1], `\U`) {
		t.Fatalf("Emit evals invalid: %v", evals)
	}
	m := Manifest{Schema: 1, Capabilities: []CapabilityInfo{{
		Name: "demo", Version: 1, Description: tag,
		Methods: []MethodInfo{{Name: "ping", Description: tag}},
	}}}
	if js := string(BridgeJS(m)); strings.Contains(js, `\U`) {
		t.Fatalf("BridgeJS produced Go-only \\U escape:\n%s", js)
	}
}

func TestBootCookieDocsNameSession(t *testing.T) {
	data, err := os.ReadFile("../../framework/docs/content/desktop.md")
	if err != nil {
		t.Fatal(err)
	}
	_, authentication, found := strings.Cut(string(data), "## How the window authenticates")
	authentication, _, _ = strings.Cut(authentication, "### Local callers")
	want := "`" + sessionCookieName + "_<session value>`"
	if !found || !strings.Contains(authentication, want) || strings.Contains(authentication, "`"+sessionCookieName+"` cookie") {
		t.Fatalf("authentication docs mismatch for %s", want)
	}
}

func TestFrameCallbackDocsIncludeSecondary(t *testing.T) {
	source, err := os.ReadFile("shell.go")
	if err != nil {
		t.Fatal(err)
	}
	_, comment, found := strings.Cut(string(source), "// OnWindowFrame ")
	comment, _, _ = strings.Cut(comment, "OnWindowFrame func")
	if !found || strings.Contains(comment, "never fires") || !strings.Contains(comment, "secondary") {
		t.Fatalf("frame callback must include secondary windows: %s", comment)
	}
}

func TestPickerGrantDocsAreExact(t *testing.T) {
	battery, _ := newTestBattery(t)
	capability := battery.dialogsCapability()
	for _, claim := range []string{"exact", "fs.list", "confined", "never fs.writeText"} {
		if !strings.Contains(capability.Description, claim) {
			t.Errorf("dialogs description missing %q: %s", claim, capability.Description)
		}
	}
	for _, method := range capability.Methods {
		claims := []string{"exact"}
		if method.Name == "openFolder" {
			claims = []string{"fs.readText", "fs.list", "os.Root", "never fs.writeText"}
		}
		for _, claim := range claims {
			if !strings.Contains(method.Description, claim) {
				t.Errorf("%s missing %q: %s", method.Name, claim, method.Description)
			}
		}
	}
	doc, err := os.ReadFile("../../framework/docs/content/desktop.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, contract := range []string{"`openFolder` grants `fs.stat`, `fs.readText` and `fs.list`", "never `fs.writeText`", "`openFile` and `saveFile` grant only the exact"} {
		if !strings.Contains(string(doc), contract) {
			t.Errorf("desktop reference missing %q", contract)
		}
	}
}

func TestSQLGrantStoreNamesTheStepAClosedDatabaseFailed(t *testing.T) {
	db, err := localapp.OpenDB(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s := newSQLGrantStore(db)
	ctx := context.Background()
	if err := errors.Join(s.ensureSchema(ctx), db.Close()); err != nil {
		t.Fatal(err)
	}
	_, found, getErr := s.Get(ctx, "fs", "fs:read")
	for want, err := range map[string]error{
		"desktop: read grant: ":   getErr,
		"desktop: write grant: ":  s.Set(ctx, "fs", "fs:read", grantAllow),
		"desktop: reset grants: ": s.Reset(ctx),
	} {
		if err == nil || !strings.HasPrefix(err.Error(), want) {
			t.Errorf("err = %v, want it to start %q", err, want)
		}
	}
	if found {
		t.Error("a failed read reported a grant")
	}
}
