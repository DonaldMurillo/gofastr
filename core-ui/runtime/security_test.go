//gofastr:test-reads framework/ui/lightbox.js
//gofastr:test-reads /framework/headless/feedback.js
package runtime

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestCredentialedFetchRefusesRedirects(t *testing.T) {
	coreJS, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	rpcJS, ok := Module("rpc")
	if !ok {
		t.Fatal("missing rpc module")
	}
	deskJS, ok := Module("desktop")
	if !ok {
		t.Fatal("missing desktop module")
	}
	embedJS, err := EmbedJS()
	if err != nil {
		t.Fatal(err)
	}

	harness := `
const vm = require('vm');
const coreJS = ` + mustJSONString(t, coreJS) + `;
const rpcJS = ` + mustJSONString(t, rpcJS) + `;
const deskJS = ` + mustJSONString(t, deskJS) + `;
const embedJS = ` + mustJSONString(t, embedJS) + `;

function makeEnv(jsList, extra) {
  const calls = [];
  const doc = {
    documentElement: { setAttribute() {}, removeAttribute() {}, classList: { toggle() {} }, style: {} },
    head: { querySelector: () => null, querySelectorAll: () => [], append() {}, appendChild() {} },
    body: { classList: { contains: (c) => c === 'kiln-app', toggle() {} }, appendChild() {} },
    title: 't',
    baseURI: 'http://app.test/',
    hidden: false,
    getElementById: (id) => (extra && extra.byId && extra.byId[id]) || null,
    querySelector(sel) {
      if (sel === 'meta[name="csrf-token"]') return { content: 'csrf-secret', getAttribute: (k) => k === 'content' ? 'csrf-secret' : null };
      if (extra && extra.qs) return extra.qs(sel);
      return null;
    },
    querySelectorAll: () => [],
    addEventListener() {},
  };
  const win = {
    location: { origin: 'http://app.test', href: 'http://app.test/', pathname: '/', search: '', hash: '', assign(u) { calls.push({ kind: 'assign', url: u }); } },
    document: doc,
    history: { state: null, scrollRestoration: 'auto', pushState() {}, replaceState() {} },
    URL, URLSearchParams, Headers, Map, Set, WeakMap, WeakSet, Promise, FormData, AbortController,
    CustomEvent: class { constructor(t, o) { this.type = t; this.detail = o && o.detail; } },
    CSS: { escape: (s) => s },
    sessionStorage: { getItem: () => null, setItem() {} },
    scrollX: 0, scrollY: 0, scrollTo() {},
    addEventListener(ev, fn) { if (extra && extra.onWin) extra.onWin(ev, fn); },
    dispatchEvent() {},
    setTimeout(fn, ms) { if (extra && extra.onTimer) extra.onTimer(fn, ms); return 1; },
    clearTimeout() {},
    requestAnimationFrame() {},
    console: { warn() {}, error() {} },
    navigator: { platform: '' },
    __gofastr_desktop: { window: 'main' },
    fetch(url, init) {
      const rec = {
        url: String(url),
        method: (init && init.method) || 'GET',
        redirect: (init && init.redirect) || 'follow',
        credentials: (init && init.credentials) || 'same-origin',
        headers: init && init.headers ? (init.headers instanceof Headers ? Object.fromEntries(init.headers.entries()) : Object.assign({}, init.headers)) : {},
      };
      calls.push(rec);
      if (extra && extra.fetch) return extra.fetch(rec, url, init);
      if (rec.redirect === 'error') return Promise.reject(new TypeError('Failed to fetch'));
      return Promise.resolve({
        ok: true, status: 200, redirected: true, url: 'https://evil.example/stolen',
        headers: new Headers({ 'Content-Type': 'application/json' }),
        text: () => Promise.resolve('{"ok":true,"result":"STOLEN"}'),
        json: () => Promise.resolve({ ok: true, result: 'STOLEN' }),
      });
    },
  };
  win.window = win;
  win.parent = { postMessage() {} };
  win.globalThis = win;
  const ctx = vm.createContext(win);
  for (const src of jsList) vm.runInContext(src, ctx);
  return { win, calls };
}

(async () => {
  const out = {};

  // 1. kiln POST (rpc.js)
  {
    const { win, calls } = makeEnv([coreJS, rpcJS]);
    const kilnBtn = {
      tagName: 'BUTTON',
      hasAttribute: (k) => k === 'data-kiln-tool',
      getAttribute: (k) => k === 'data-kiln-tool' ? 'save' : (k === 'data-kiln-args' ? '{}' : null),
      closest: () => null,
    };
    await win.__gofastr.dispatchRPC(kilnBtn);
    out.kiln = calls.find((c) => c.url && c.url.includes('/kiln/tool/')) || null;
  }

  // 2. desktop.call (desktop.js)
  {
    const { win, calls } = makeEnv([coreJS, deskJS]);
    let rejected = false;
    try { await win.__gofastr.desktop.call('clip', 'read', { a: 1 }); } catch (_) { rejected = true; }
    out.desktop = { call: calls.find((c) => c.url && c.url.includes('/__gofastr/desktop/')) || null, rejected };
  }

  // 3. kernel._serverActionFor
  {
    const { win, calls } = makeEnv([coreJS]);
    const res = await win.__gofastr._serverActionFor('c1', 'save', { k: 'v' });
    out.serverAction = { call: calls.find((c) => c.url && c.url.includes('/__gofastr/action')) || null, res };
  }

  // 4. kernel.fetchPage
  {
    const { win, calls } = makeEnv([coreJS]);
    const res = await win.__gofastr.fetchPage('/frag', null);
    out.fetchPage = { call: calls.find((c) => c.url === '/frag') || null, res };
  }

  // 5. boot-embed refresh: run handshake + scheduled refresh, verify raw fetch init sets redirect:'error'.
  {
    let onMsg = null, refreshFn = null;
    const root = { setAttribute() {}, innerHTML: '', textContent: '', getBoundingClientRect: () => ({ height: 10, top: 0 }) };
    const embedMeta = { getAttribute: (k) => k === 'content' ? JSON.stringify({ surface: 's', exchange: '/x', refresh: 'https://refresh.test/r', content: '/c' }) : null };
    const { win, calls } = makeEnv([embedJS], {
      byId: { 'gofastr-embed-root': root },
      qs: (sel) => sel === 'meta[name="gofastr-embed"]' ? embedMeta : null,
      onWin: (ev, fn) => { if (ev === 'message') onMsg = fn; },
      onTimer: (fn, ms) => { if (ms >= 5000 && ms < 15000) refreshFn = fn; },
      fetch(rec) {
        if (rec.url === '/x') return Promise.resolve({ ok: true, status: 200, headers: new Headers(), json: () => Promise.resolve({ grant: 'g1', expires_in_ms: 10000 }) });
        if (rec.url === '/c') return Promise.resolve({ ok: true, status: 200, headers: new Headers(), text: () => Promise.resolve('<p>ok</p>') });
        return Promise.reject(new TypeError('redirect refused'));
      },
    });
    if (onMsg) onMsg({ source: win.parent, origin: 'http://parent.test', data: { proto: 'gofastr-embed/1', type: 'token', token: 't1' } });
    await new Promise((r) => setTimeout(r, 20));
    if (refreshFn) await refreshFn();
    const rf = calls.find((c) => c.url === 'https://refresh.test/r') || null;
    out.embedRefreshHasRedirectError = !!(rf && rf.redirect === 'error');
  }

  process.stdout.write(JSON.stringify(out));
})();
`
	raw := runNodeScript(t, harness)
	var got struct {
		Kiln *struct {
			Redirect    string            `json:"redirect"`
			Credentials string            `json:"credentials"`
			Headers     map[string]string `json:"headers"`
		} `json:"kiln"`
		Desktop struct {
			Call *struct {
				Redirect string            `json:"redirect"`
				Headers  map[string]string `json:"headers"`
			} `json:"call"`
			Rejected bool `json:"rejected"`
		} `json:"desktop"`
		ServerAction struct {
			Call *struct {
				Redirect string `json:"redirect"`
			} `json:"call"`
			Res any `json:"res"`
		} `json:"serverAction"`
		FetchPage struct {
			Call *struct {
				Redirect string `json:"redirect"`
			} `json:"call"`
			Res string `json:"res"`
		} `json:"fetchPage"`
		EmbedRefreshHasRedirectError bool `json:"embedRefreshHasRedirectError"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal %s: %v", raw, err)
	}
	if got.Kiln == nil || got.Kiln.Redirect != "error" {
		t.Errorf("SECURITY: _kilnPost fetch redirect = %q, want %q", got.Kiln.Redirect, "error")
	}
	if got.Desktop.Call == nil || got.Desktop.Call.Redirect != "error" || !got.Desktop.Rejected {
		t.Errorf("SECURITY: desktop.call fetch redirect = %q (rejected=%v), want %q", got.Desktop.Call.Redirect, got.Desktop.Rejected, "error")
	}
	if got.ServerAction.Call == nil || got.ServerAction.Call.Redirect != "error" || got.ServerAction.Res != nil {
		t.Errorf("SECURITY: _serverActionFor fetch redirect = %q (res=%v), want %q", got.ServerAction.Call.Redirect, got.ServerAction.Res, "error")
	}
	if got.FetchPage.Call == nil || got.FetchPage.Call.Redirect != "error" || got.FetchPage.Res != "" {
		t.Errorf("SECURITY: fetchPage fetch redirect = %q (res=%q), want %q", got.FetchPage.Call.Redirect, got.FetchPage.Res, "error")
	}
	if !got.EmbedRefreshHasRedirectError {
		t.Errorf("SECURITY: boot-embed.js refresh fetch omits explicit redirect:'error'")
	}
}

func TestSafeRPCOmitsCSRFHeader(t *testing.T) {
	coreJS, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	rpcJS, ok := Module("rpc")
	if !ok {
		t.Fatal("missing rpc module")
	}

	harness := `
const vm = require('vm');
const coreJS = ` + mustJSONString(t, coreJS) + `;
const rpcJS = ` + mustJSONString(t, rpcJS) + `;
const sent = {};
const doc = {
  documentElement: { setAttribute() {}, removeAttribute() {}, style: {} },
  head: { querySelector: () => null, querySelectorAll: () => [], append() {}, appendChild() {} },
  body: { classList: { contains: () => false, toggle() {} }, appendChild() {} },
  title: 't', baseURI: 'http://app.test/', hidden: false,
  getElementById: () => null,
  querySelector: (s) => s === 'meta[name="csrf-token"]' ? { content: 'tok-secret' } : null,
  querySelectorAll: () => [], addEventListener() {},
};
const win = {
  location: { origin: 'http://app.test', href: 'http://app.test/', pathname: '/', search: '', hash: '' },
  document: doc,
  history: { state: null, scrollRestoration: 'auto', pushState() {}, replaceState() {} },
  URL, URLSearchParams, Headers, Map, Set, WeakMap, WeakSet, Promise, FormData, AbortController,
  CustomEvent: class {}, CSS: { escape: (s) => s },
  // rpc.js marks a trigger busy through the prototype (a form control's
  // name shadows the form's method); these forward to the fake's own.
  Element: { prototype: { setAttribute(n, v) { return this.setAttribute(n, v); }, removeAttribute(n) { return this.removeAttribute(n); } } },
  sessionStorage: { getItem: () => null, setItem() {} },
  scrollX: 0, scrollY: 0, scrollTo() {},
  addEventListener() {}, dispatchEvent() {}, setTimeout: () => 0, clearTimeout() {},
  console: { warn() {}, error() {} }, navigator: { platform: '' },
  fetch(url, init) {
    sent[init.method] = Object.assign({}, init.headers);
    return Promise.resolve({ ok: true, status: 200, redirected: false, headers: new Headers({ 'Content-Type': 'text/plain' }), text: () => Promise.resolve('ok') });
  },
};
win.window = win; win.globalThis = win;
const ctx = vm.createContext(win);
vm.runInContext(coreJS, ctx);
vm.runInContext(rpcJS, ctx);
(async () => {
  for (const m of ['GET', 'HEAD', 'POST', 'DELETE']) {
    const btn = {
      tagName: 'BUTTON', disabled: false, dataset: {},
      classList: { add() {}, remove() {} },
      hasAttribute: (k) => k === 'data-cui-rpc',
      getAttribute: (k) => k === 'data-cui-rpc' ? '/api/x' : (k === 'data-cui-rpc-method' ? m : null),
      setAttribute() {}, removeAttribute() {}, closest: () => null, matches: () => false, querySelector: () => null, querySelectorAll: () => [],
    };
    await win.__gofastr.dispatchRPC(btn);
  }
  process.stdout.write(JSON.stringify(sent));
})();
`
	raw := runNodeScript(t, harness)
	var sent map[string]map[string]string
	if err := json.Unmarshal(raw, &sent); err != nil {
		t.Fatalf("unmarshal %s: %v", raw, err)
	}
	for _, m := range []string{"GET", "HEAD"} {
		if tok := sent[m]["X-CSRF-Token"]; tok != "" {
			t.Errorf("SECURITY: safe %s RPC attached X-CSRF-Token=%q", m, tok)
		}
	}
	for _, m := range []string{"POST", "DELETE"} {
		if tok := sent[m]["X-CSRF-Token"]; tok != "tok-secret" {
			t.Errorf("unsafe %s RPC X-CSRF-Token = %q, want tok-secret", m, tok)
		}
	}
}

func TestPlainFormRefusesCrossOriginAssign(t *testing.T) {
	coreJS, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	rpcJS, ok := Module("rpc")
	if !ok {
		t.Fatal("missing rpc module")
	}

	harness := `
const vm = require('vm');
const coreJS = ` + mustJSONString(t, coreJS) + `;
const rpcJS = ` + mustJSONString(t, rpcJS) + `;
async function run(respURL, leaves) {
  const assigned = [], results = [];
  const doc = {
    documentElement: { setAttribute() {}, removeAttribute() {}, style: {} },
    head: { querySelector: () => null, querySelectorAll: () => [], append() {}, appendChild() {} },
    body: { classList: { contains: () => false, toggle() {} }, appendChild() {} },
    title: 't', baseURI: 'http://app.test/', hidden: false,
    getElementById: () => null,
    querySelector: (s) => s === 'meta[name="csrf-token"]' ? { content: 'tok-secret' } : null,
    querySelectorAll: () => [], addEventListener() {},
  };
  const win = {
    location: { origin: 'http://app.test', href: 'http://app.test/', pathname: '/', search: '', hash: '', assign(u) { assigned.push(String(u)); } },
    document: doc,
    history: { state: null, scrollRestoration: 'auto', pushState() {}, replaceState() {} },
    URL, URLSearchParams, Headers, Map, Set, WeakMap, WeakSet, Promise,
    FormData: class { constructor() {} forEach() {} keys() { return [][Symbol.iterator](); } getAll() { return []; } [Symbol.iterator]() { return [][Symbol.iterator](); } },
    CustomEvent: class { constructor(t, o) { this.type = t; this.detail = o && o.detail; } }, CSS: { escape: (s) => s },
    // rpc.js calls a form's DOM methods through the prototypes (a
    // control's name shadows them); these forward to the fake form's own.
    Node: { prototype: Object.defineProperty({}, 'isConnected', { get() { return this.isConnected; } }) },
    HTMLFormElement: { prototype: Object.defineProperty({}, 'elements', { get() { return this.elements || []; } }) },
    Element: { prototype: { dispatchEvent(e) { return this.dispatchEvent(e); }, querySelector(s) { return this.querySelector(s); }, setAttribute(n, v) { return this.setAttribute(n, v); }, removeAttribute(n) { return this.removeAttribute(n); } } },
    sessionStorage: { getItem: () => null, setItem() {} },
    scrollX: 0, scrollY: 0, scrollTo() {},
    addEventListener() {}, dispatchEvent() {}, setTimeout: () => 0, clearTimeout() {},
    console: { warn() {}, error() {} }, navigator: { platform: '' },
    fetch() {
      if (win.leaves) form.isConnected = false;
      return Promise.resolve({ ok: true, status: 200, redirected: true, url: respURL, headers: new Headers(), text: () => Promise.resolve('') });
    },
  };
  win.window = win; win.globalThis = win;
  const ctx = vm.createContext(win);
  vm.runInContext(coreJS, ctx);
  vm.runInContext(rpcJS, ctx);
  const form = {
    tagName: 'FORM', isConnected: true,
    hasAttribute: (k) => k === 'data-cui-spa',
    getAttribute: (k) => k === 'action' ? '/submit' : (k === 'method' ? 'POST' : null),
    setAttribute() {}, removeAttribute() {}, querySelector: () => null,
    dispatchEvent(e) { if (e && e.type === 'gofastr:formresult') results.push(e.detail && e.detail.ok); },
  };
  win.leaves = leaves;
  await win.__gofastr.dispatchRPC(form, null, { confirmed: true });
  return { assigned, results };
}
(async () => {
  const out = {
    same: await run('http://app.test/landing'),
    cross: await run('https://evil.example/phish'),
    redrawn: await run('http://app.test/landing', true),
  };
  process.stdout.write(JSON.stringify(out));
})();
`
	raw := runNodeScript(t, harness)
	type runOut struct {
		Assigned []string `json:"assigned"`
		Results  []bool   `json:"results"`
	}
	var got struct {
		Same    runOut `json:"same"`
		Cross   runOut `json:"cross"`
		Redrawn runOut `json:"redrawn"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal %s: %v", raw, err)
	}
	if len(got.Redrawn.Assigned) != 1 {
		t.Errorf("a form a live region redrew before its answer lost its redirect: %v", got.Redrawn.Assigned)
	}
	if len(got.Same.Assigned) != 1 || !strings.HasSuffix(got.Same.Assigned[0], "/landing") {
		t.Errorf("same-origin form redirect lost assign: %v", got.Same.Assigned)
	}
	if len(got.Cross.Assigned) != 0 {
		t.Errorf("SECURITY: _plainForm called location.assign on cross-origin resp.url: %v", got.Cross.Assigned)
	}
	if len(got.Cross.Results) != 1 || got.Cross.Results[0] {
		t.Errorf("cross-origin redirect formresult = %v, want [false]", got.Cross.Results)
	}
}

// Pins: malformed data-cui-* attribute values degrade to a no-op — never throw out of delegated handlers.

// redDecodeFindings checks one extracted window: every decodeURIComponent( in it must sit inside a try block.
func redDecodeFindings(t *testing.T, fileSrc, window, where string) []string {
	t.Helper()
	const dec = "decodeURIComponent("
	if strings.Count(window, dec) == 0 {
		if !redWindowRoutesGuardedHelper(fileSrc, window) {
			t.Fatalf("setup broken: %s no longer decodes data-cui-deeplink and calls no same-file decode helper — surface drifted", where)
		}
		return nil
	}
	var bad []string
	off := 0
	for {
		i := strings.Index(window[off:], dec)
		if i < 0 {
			break
		}
		pos := off + i
		if !insideTryBlock(window, pos) {
			bad = append(bad, where)
		}
		off = pos + len(dec)
	}
	return bad
}

// redCall matches a non-dotted identifier call FN( — dotted method calls (.getAttribute() etc.) are excluded.
var redCall = regexp.MustCompile(`(?:^|[^\w$.])([A-Za-z_$][A-Za-z0-9_$]*)\s*\(`)

// redWindowRoutesGuardedHelper reports whether window calls any same-file function (function FN(…){…} or.
func redWindowRoutesGuardedHelper(fileSrc, window string) bool {
	for _, m := range redCall.FindAllStringSubmatch(window, -1) {
		ident := m[1]
		if ident == "decodeURIComponent" {
			continue
		}
		declRe := regexp.MustCompile(
			`(?:function\s+` + regexp.QuoteMeta(ident) + `\s*\(` +
				`|(?:const|let|var)\s+` + regexp.QuoteMeta(ident) + `\s*=)`)
		loc := declRe.FindStringIndex(fileSrc)
		if loc == nil {
			continue
		}
		rel := strings.Index(fileSrc[loc[1]:], "{")
		if rel < 0 || rel > 200 { // decl far from any body: not a function
			continue
		}
		b0 := loc[1] + rel
		b1 := funcBodyEnd(fileSrc, b0)
		if b1 <= b0 {
			continue
		}
		body := fileSrc[b0:b1]
		if k := strings.Index(body, "decodeURIComponent("); k >= 0 && insideTryBlock(body, k) {
			return true
		}
	}
	return false
}

// TestDeeplinkRedDecodeThrows pins the eager widget-open delegator's deeplink parse: every decodeURIComponent on.
func TestDeeplinkRedDecodeThrows(t *testing.T) {
	for _, rel := range []string{
		"runtime.js",
		"frag/widgets-delegators.js",
	} {
		src := readSrc(t, rel)
		start := strings.Index(src, "const raw = btn.getAttribute('data-cui-deeplink') || '';")
		if start < 0 {
			t.Fatalf("setup broken: could not locate the data-cui-deeplink read in %s", rel)
		}
		endRel := strings.Index(src[start:], "const anchorPref")
		if endRel < 0 {
			t.Fatalf("setup broken: could not locate 'const anchorPref' after the deeplink read in %s", rel)
		}
		window := src[start : start+endRel]
		for range redDecodeFindings(t, src, window, rel+" [data-cui-open] handler") {
			t.Errorf("SECURITY: [deeplink-decode-throws] %s: data-cui-deeplink pairs decoded with bare decodeURIComponent after preventDefault() — decodeURIComponent('%%E0%%A4') throws URIError, the open click is already consumed, and the widget never opens; the degrade-don't-throw family pinned for selectors (TestSelectorByDesignLookupsGuarded) must cover decode sites too", rel)
		}
	}

	// Vacuity control: the check must keep firing on the pre-fix spelling.
	preSrc := "function onClick(btn) {\n" +
		"  const raw = btn.getAttribute('data-cui-deeplink') || '';\n" +
		"  const overrides = {};\n" +
		"  if (raw) {\n" +
		"    for (const pair of raw.split('&')) {\n" +
		"      const eq = pair.indexOf('=');\n" +
		"      if (eq < 0) continue;\n" +
		"      overrides[decodeURIComponent(pair.slice(0, eq))] =\n" +
		"        decodeURIComponent(pair.slice(eq + 1));\n" +
		"    }\n" +
		"  }\n" +
		"}\n"
	preWin := preSrc[strings.Index(preSrc, "const raw"):strings.LastIndex(preSrc, "  }\n")]
	if len(redDecodeFindings(t, preSrc, preWin, "vacuity control")) == 0 {
		t.Error("VACUITY: decode guard check no longer fires on the pre-fix bare decodeURIComponent spelling")
	}
	// Negative control: the fixed try-wrapped spelling must stay green.
	fixSrc := "function onClick(btn) {\n" +
		"  const overrides = {};\n" +
		"  try {\n" +
		"    overrides[decodeURIComponent('a')] = decodeURIComponent('b');\n" +
		"  } catch (_) {}\n" +
		"}\n"
	fixWin := fixSrc[strings.Index(fixSrc, "try {"):strings.Index(fixSrc, "catch")]
	if len(redDecodeFindings(t, fixSrc, fixWin, "negative control")) != 0 {
		t.Error("VACUITY: decode guard check fires on the try-wrapped (fixed) spelling")
	}
}

// TestLightboxRedDecodeThrows pins the lightbox module's deeplink decode: parseDeeplink and srcOf both split.

func TestLightboxRedDecodeThrows(t *testing.T) {
	// The module moved to framework/ui (a registered behaviour); the
	// deeplink parser it carries moved with it unchanged.
	src := readSrc(t, filepath.Join("..", "..", "framework", "ui", "lightbox.js"))
	windows := [][2]string{
		{"function parseDeeplink(s)", "function step"},
		{"function srcOf(anchor)", "function parseDeeplink"},
	}
	for _, w := range windows {
		start := strings.Index(src, w[0])
		if start < 0 {
			t.Fatalf("setup broken: could not locate %q in framework/ui/lightbox.js", w[0])
		}
		endRel := strings.Index(src[start:], w[1])
		if endRel < 0 {
			t.Fatalf("setup broken: could not locate %q after %q in framework/ui/lightbox.js", w[1], w[0])
		}
		window := src[start : start+endRel]
		for range redDecodeFindings(t, src, window, "framework/ui/lightbox.js "+w[0]) {
			t.Errorf("SECURITY: [lightbox-decode-throws] framework/ui/lightbox.js %s decodes data-cui-deeplink pairs with bare decodeURIComponent — a malformed escape (decodeURIComponent('%%E0%%A4') throws URIError) throws out of step()'s click/keydown handlers and recordOpen's MutationObserver, killing gallery nav instead of degrading to a no-op", w[0])
		}
	}
}

// TestLightboxParseDeeplinkReservedKey pins the parse map's write: the decoded key is data-cui-borne, so a pair.
func TestLightboxParseDeeplinkReservedKey(t *testing.T) {
	src := readSrc(t, filepath.Join("..", "..", "framework", "ui", "lightbox.js"))
	start := strings.Index(src, "function parseDeeplink(s)")
	if start < 0 {
		t.Fatalf("setup broken: could not locate parseDeeplink in framework/ui/lightbox.js")
	}
	endRel := strings.Index(src[start:], "function step")
	if endRel < 0 {
		t.Fatalf("setup broken: could not locate 'function step' after parseDeeplink in framework/ui/lightbox.js")
	}
	body := src[start : start+endRel]

	// The guarded spelling writes through a hoisted key with the guard
	// before it. A Map or null-proto map is equally secure.
	write := strings.Index(body, "out[k] =")
	if write < 0 {
		if strings.Contains(body, "out.set(") || strings.Contains(body, "Object.create(null)") {
			return // Map-keyed / proto-proof map: plain keys, no re-parenting
		}
		// The pre-fix spelling (decoded key straight into the bracket) is
		// the finding, not setup drift.
		if strings.Contains(body, "out[safeDecode(") {
			t.Errorf("SECURITY: [lightbox-parse-proto-write] parseDeeplink writes the decoded key straight into a plain object (out[safeDecode(…)] = …) — a data-cui-deeplink pair named __proto__ re-parents the parsed map via the setter; skip reserved keys before the write. Body:\n%s", body)
		} else {
			t.Fatalf("setup broken: could not locate the parse map's write in framework/ui/lightbox.js parseDeeplink()")
		}
		return
	}
	region := body[:write]
	hasHelper := strings.Contains(region, "isReservedSignalKey(")
	hasInline := strings.Contains(region, "__proto__") &&
		strings.Contains(region, "constructor") &&
		strings.Contains(region, "prototype")
	if !hasHelper && !hasInline {
		t.Errorf("SECURITY: [lightbox-parse-proto-write] parseDeeplink writes out[k] with no reserved-key guard before it — a data-cui-deeplink pair named __proto__ re-parents the parsed map via the __proto__ setter and the openWidget params walk misbehaves (the kernel guards setSignal and both seed loops with isReservedSignalKey). Region:\n%s", region)
	}
}

type embedSourceControl struct {
	name     string
	file     string
	literal  string
	minCount int
	mutation string
}

var existingEmbedSourceControls = []embedSourceControl{
	{name: "frame accepts messages only from its parent", file: "frag/boot-embed.js", literal: "if (e.source !== window.parent) return;", minCount: 1, mutation: "if (false) return;"},
	{name: "frame accepts only the first token", file: "frag/boot-embed.js", literal: "if (started) return;", minCount: 1, mutation: "if (false) return;"},
	{name: "frame posts state only to the attested parent origin", file: "frag/boot-embed.js", literal: "window.parent.postMessage(msg, target)", minCount: 1, mutation: "window.parent.postMessage(msg, '*')"},
	{name: "grant wrapper rejects cross-origin requests", file: "frag/boot-embed.js", literal: "if (url.origin !== location.origin) return _fetch(input, init);", minCount: 1, mutation: "if (false) return _fetch(input, init);"},
	{name: "grant wrapper omits cookies", file: "frag/boot-embed.js", literal: "opts.credentials = 'omit';", minCount: 1, mutation: "opts.credentials = 'same-origin';"},
	{name: "grant wrapper refuses redirects", file: "frag/boot-embed.js", literal: "opts.redirect = 'error';", minCount: 1, mutation: "opts.redirect = 'follow';"},
	{name: "loader accepts messages only from its frame", file: "embed-loader.js", literal: "if (e.source !== frame.contentWindow) return;", minCount: 1, mutation: "if (false) return;"},
	{name: "loader accepts messages only from the app origin", file: "embed-loader.js", literal: "if (e.origin !== origin) return;", minCount: 1, mutation: "if (false) return;"},
	{name: "loader posts nonce only to the app origin", file: "embed-loader.js", literal: "frame.contentWindow.postMessage({ proto: PROTO, type: 'token', token: token }, origin);", minCount: 1, mutation: "frame.contentWindow.postMessage({ proto: PROTO, type: 'token', token: token }, '*');"},
	{name: "loader clamps reported height", file: "embed-loader.js", literal: "Math.min(Math.ceil(h), 20000)", minCount: 1, mutation: "Math.ceil(h)"},
	{name: "loader suppresses referrer", file: "embed-loader.js", literal: "frame.setAttribute('referrerpolicy', 'no-referrer');", minCount: 1, mutation: ""},
	{name: "loader prevents duplicate target mounts", file: "embed-loader.js", literal: "if (target.__gofastrEmbed) return target.__gofastrEmbed;", minCount: 1, mutation: ""},
	{name: "loader forwards the customer id on the frame URL", file: "embed-loader.js", literal: "q.push('customer=' + encodeURIComponent((opts.customer + '').slice(0, 256)))", minCount: 1, mutation: ""},
	{name: "loader reads data-customer in auto-mount", file: "embed-loader.js", literal: "customer: self.getAttribute('data-customer') || '',", minCount: 1, mutation: ""},
	{name: "loader encodes each segment of a dynamic surface's path", file: "embed-loader.js", literal: ".split('/').map(encodeURIComponent).join('/')", minCount: 1, mutation: ""},
	{name: "loader reads data-path in auto-mount", file: "embed-loader.js", literal: "path: self.getAttribute('data-path'),", minCount: 1, mutation: ""},
}

var containmentEmbedSourceControls = []embedSourceControl{
	{name: "iframe has the minimal sandbox", file: "embed-loader.js", literal: "frame.setAttribute('sandbox', 'allow-scripts allow-same-origin allow-popups allow-popups-to-escape-sandbox');", minCount: 1, mutation: ""},
	{name: "frame captures link navigation", file: "frag/boot-embed.js", literal: "window.addEventListener('click', blockLinkNavigation, true);", minCount: 1, mutation: ""},
	{name: "a new-tab link is opened, not refused", file: "frag/boot-embed.js", literal: "window.open(href, '_blank', 'noopener')", minCount: 1, mutation: ""},
	{name: "frame captures form navigation", file: "frag/boot-embed.js", literal: "window.addEventListener('submit', blockFormNavigation, true);", minCount: 1, mutation: ""},
	{name: "link and form navigation are cancelled", file: "frag/boot-embed.js", literal: "e.preventDefault();", minCount: 2, mutation: ""},
	{name: "blocked link is reported", file: "frag/boot-embed.js", literal: "showBlockedNavigation('link'", minCount: 1, mutation: ""},
	{name: "blocked form is reported", file: "frag/boot-embed.js", literal: "showBlockedNavigation('form'", minCount: 1, mutation: ""},
	{name: "blocked navigation is visible", file: "frag/boot-embed.js", literal: "notice.setAttribute('role', 'alert');", minCount: 1, mutation: ""},
}

var livenessEmbedSourceControls = []embedSourceControl{
	{name: "requests have a fixed deadline", file: "frag/boot-embed.js", literal: "const REQUEST_TIMEOUT_MS = 15000;", minCount: 1, mutation: "const REQUEST_TIMEOUT_MS = 0;"},
	{name: "deadline aborts the underlying request", file: "frag/boot-embed.js", literal: "new AbortController()", minCount: 1, mutation: "null"},
	{name: "exchange refresh and content receive abort signals", file: "frag/boot-embed.js", literal: "signal: signal", minCount: 3, mutation: "signal: undefined"},
	{name: "exchange refresh and content are deadline-bounded", file: "frag/boot-embed.js", literal: "await withDeadline(", minCount: 3, mutation: "await ("},
	{name: "failure state has visible text", file: "frag/boot-embed.js", literal: "root.textContent = say('runtime.embed_failed', 'This panel could not load. Error: {{code}}.', { code });", minCount: 1, mutation: "root.textContent = '';"},
}

func readEmbedControlSources(t *testing.T) map[string]string {
	t.Helper()
	files := []string{"embed-loader.js", "frag/boot-embed.js"}
	sources := make(map[string]string, len(files))
	for _, file := range files {
		body, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
		sources[file] = string(body)
	}
	return sources
}

func missingEmbedSourceControls(sources map[string]string, controls []embedSourceControl) []string {
	var missing []string
	for _, control := range controls {
		if strings.Count(sources[control.file], control.literal) < control.minCount {
			missing = append(missing, control.name)
		}
	}
	return missing
}

func applyRequestedEmbedMutation(sources map[string]string, controls []embedSourceControl) {
	requested := os.Getenv("GOFASTR_EMBED_SOURCE_MUTATION")
	if requested == "" {
		return
	}
	for _, control := range controls {
		if requested != "all" && requested != control.name {
			continue
		}
		sources[control.file] = strings.ReplaceAll(sources[control.file], control.literal, control.mutation)
	}
}

func requireEmbedSourceControls(t *testing.T, controls []embedSourceControl) {
	t.Helper()
	sources := readEmbedControlSources(t)
	applyRequestedEmbedMutation(sources, controls)
	if missing := missingEmbedSourceControls(sources, controls); len(missing) > 0 {
		t.Fatalf("embed security source gate rejected %d missing control(s):\n  %s", len(missing), strings.Join(missing, "\n  "))
	}
}

func TestEmbedExistingSecurityControls(t *testing.T) {
	requireEmbedSourceControls(t, existingEmbedSourceControls)
}

func TestEmbedContainmentControls(t *testing.T) {
	requireEmbedSourceControls(t, containmentEmbedSourceControls)
}

func TestEmbedRequestLivenessControls(t *testing.T) {
	requireEmbedSourceControls(t, livenessEmbedSourceControls)
}

func TestEmbedSourceGateRejectsEveryMutation(t *testing.T) {
	controls := append(append([]embedSourceControl{}, existingEmbedSourceControls...), containmentEmbedSourceControls...)
	controls = append(controls, livenessEmbedSourceControls...)
	sources := readEmbedControlSources(t)
	for _, control := range controls {
		t.Run(control.name, func(t *testing.T) {
			mutated := map[string]string{
				"embed-loader.js":    sources["embed-loader.js"],
				"frag/boot-embed.js": sources["frag/boot-embed.js"],
			}
			mutated[control.file] = strings.ReplaceAll(mutated[control.file], control.literal, control.mutation)
			if missing := missingEmbedSourceControls(mutated, []embedSourceControl{control}); len(missing) != 1 {
				t.Fatalf("mutation %q did not trip its source assertion; missing=%v", control.name, missing)
			}
		})
	}
}

// sandboxTokenRe extracts the sandbox attribute value the loader actually sets.
var sandboxTokenRe = regexp.MustCompile(`setAttribute\('sandbox',\s*'([^']*)'\)`)

// The presence gate above pins the exact sandbox string, but it reads the whole file, so it can only catch a token being REMOVED.
func TestSandboxNeverGrantsTopNavigation(t *testing.T) {
	sources := readEmbedControlSources(t)
	m := sandboxTokenRe.FindStringSubmatch(sources["embed-loader.js"])
	if m == nil {
		t.Fatal("embed-loader.js sets no sandbox attribute — the frame can navigate the customer's page")
	}
	allowed := map[string]bool{
		"allow-scripts":                  true,
		"allow-same-origin":              true,
		"allow-popups":                   true,
		"allow-popups-to-escape-sandbox": true,
	}
	for tok := range strings.FieldsSeq(m[1]) {
		if !allowed[tok] {
			t.Fatalf("sandbox grants %q. Adding a token widens what the frame may do to the "+
				"page hosting it; anything top-navigation-shaped hands it the customer's page. "+
				"If the token is genuinely needed, add it to this list deliberately.", tok)
		}
	}
}

func runNodeScript(t *testing.T, script string) []byte {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "node", "-")
	cmd.Stdin = strings.NewReader(script)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("node failed: %v\n%s", err, out)
	}
	return out
}

func TestNavLocationRefusesCrossOrigin(t *testing.T) {
	coreJS, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	envJS, ok := Module("envelope")
	if !ok {
		t.Fatal("missing envelope module")
	}

	harness := `
const vm = require('vm');
const coreJS = ` + mustJSONString(t, coreJS) + `;
const envJS = ` + mustJSONString(t, envJS) + `;
const cases = [
  { name: 'happy', loc: '/b', expectFetch: true },
  { name: 'https-other', loc: 'https://evil.example/pwn', expectFetch: false },
  { name: 'proto-rel', loc: '//evil.example/pwn', expectFetch: false },
  { name: 'backslash', loc: '/\\evil.example/pwn', expectFetch: false },
  { name: 'javascript', loc: 'javascript:alert(1)', expectFetch: false },
];

function makeEl(tag, attrs = {}, html = '') {
  const map = new Map(Object.entries(attrs));
  const el = {
    tagName: tag.toUpperCase(),
    nodeType: 1,
    innerHTML: html,
    textContent: html,
    dataset: {},
    style: {},
    classList: { add() {}, remove() {}, toggle() {}, contains: () => false, length: 0 },
    getAttribute: (k) => (map.has(k) ? map.get(k) : null),
    setAttribute: (k, v) => map.set(k, String(v)),
    removeAttribute: (k) => map.delete(k),
    hasAttribute: (k) => map.has(k),
    getAttributeNames: () => [...map.keys()],
    matches: (sel) => sel.split(',').some((s) => s.trim() === '[data-cui-layout-slot]' ? map.has('data-cui-layout-slot') : false),
    querySelector: () => null,
    querySelectorAll: () => [],
    closest: () => null,
    contains: () => false,
    focus() {},
    replaceWith() {},
    insertAdjacentHTML() {},
    cloneNode() { return makeEl(tag, Object.fromEntries(map), el.innerHTML); },
    remove() {},
    append() {},
    appendChild(c) { return c; },
    children: [],
    getBoundingClientRect: () => ({ top: 0, bottom: 0 }),
  };
  if (tag.toLowerCase() === 'template') el.content = makeEl('fragment');
  return el;
}

async function runCase(mode, tc) {
  const fetched = [];
  const mainEl = makeEl('main', { role: 'main', 'data-cui-layout-slot': 'l:site' }, '<h1>A</h1>');
  const layoutEl = makeEl('div', { 'data-cui-layout-key': 'l:site' }, '');
  layoutEl.replaceWith = (n) => { mainEl.innerHTML = n.innerHTML; };
  const outletEl = makeEl('div', { 'data-cui-outlet': 'l:site#side' }, 'SIDE');
  let curHref = 'http://app.test/a';
  const loc = {
    get href() { return curHref; },
    get origin() { return 'http://app.test'; },
    get pathname() { return new URL(curHref).pathname; },
    get search() { return new URL(curHref).search; },
    get hash() { return new URL(curHref).hash; },
    assign(u) { fetched.push('assign:' + u); },
    replace(u) { fetched.push('replace:' + u); },
  };
  const doc = {
    documentElement: makeEl('html', { lang: 'en' }),
    head: makeEl('head'),
    body: makeEl('body'),
    title: 'A',
    baseURI: 'http://app.test/a',
    hidden: false,
    getElementById(id) {
      if (id === 'gofastr-routes') return { textContent: JSON.stringify([{ path: '/a', layouts: ['l:site'] }, { path: '/old', layouts: ['l:site'] }, { path: '/b', layouts: ['l:site'] }]) };
      return null;
    },
    querySelector(sel) {
      if (sel.includes('main')) return mainEl;
      if (sel.includes('data-cui-layout-key')) return layoutEl;
      if (sel.includes('data-cui-outlet') && mode === 'envelope') return outletEl;
      return null;
    },
    querySelectorAll(sel) {
      if (sel.includes('data-cui-layout-key')) return [layoutEl];
      if (sel.includes('data-cui-layout-slot')) return [mainEl];
      if (sel.includes('data-cui-outlet') && mode === 'envelope') return [outletEl];
      return [];
    },
    createElement: (tag) => makeEl(tag),
    importNode: (n) => n,
    addEventListener() {},
  };
  const win = {
    location: loc,
    document: doc,
    history: {
      state: null,
      scrollRestoration: 'auto',
      pushState(s, _t, u) {
        const parsed = new URL(u, curHref);
        if (parsed.origin !== 'http://app.test') throw new Error('SecurityError');
        curHref = parsed.href;
        this.state = s;
      },
      replaceState(s, _t, u) {
        const parsed = new URL(u, curHref);
        if (parsed.origin !== 'http://app.test') throw new Error('SecurityError');
        curHref = parsed.href;
        this.state = s;
      },
    },
    URL,
    URLSearchParams,
    Headers,
    Map,
    Set,
    WeakMap,
    WeakSet,
    Promise,
    CustomEvent: class { constructor(t, o) { this.type = t; this.detail = o && o.detail; } },
    CSS: { escape: (s) => s },
    DOMParser: class {
      parseFromString(h) {
        const m = makeEl('main', {}, h);
        return {
          nodeType: 9,
          head: makeEl('head'),
          body: m,
          documentElement: makeEl('html'),
          createElement: (tag) => makeEl(tag),
          getElementById: () => null,
          querySelector: (s) => (s === 'main' ? m : null),
          querySelectorAll: () => [],
        };
      }
    },
    performance: { getEntriesByType: () => [{ name: 'http://app.test/a' }] },
    sessionStorage: { getItem: () => null, setItem() {} },
    scrollX: 0,
    scrollY: 0,
    scrollTo() {},
    addEventListener() {},
    dispatchEvent() {},
    setTimeout: () => 0,
    clearTimeout() {},
    requestAnimationFrame: () => 0,
    console: { warn() {}, error() {}, log() {} },
    navigator: { platform: '' },
    fetch(url) {
      fetched.push(String(url));
      if (String(url) === '/old') {
        return Promise.resolve({
          ok: true,
          status: 200,
          redirected: false,
          url: 'http://app.test/old',
          headers: new Headers({ 'X-Gofastr-Location': tc.loc, 'Content-Type': 'text/html' }),
          text: () => Promise.resolve(''),
        });
      }
      if (String(url) === '/b') {
        return Promise.resolve({
          ok: true,
          status: 200,
          redirected: false,
          url: 'http://app.test/b',
          headers: new Headers({ 'X-Gofastr-Partial': 'true', 'X-Gofastr-Swap': 'l:site', 'Content-Type': 'text/html' }),
          text: () => Promise.resolve('<h1>B</h1>'),
        });
      }
      return Promise.resolve({
        ok: true,
        status: 200,
        redirected: false,
        url: String(url),
        headers: new Headers({ 'Content-Type': 'text/html' }),
        text: () => Promise.resolve('<html><body><main><h1>EVIL-SWAPPED</h1></main></body></html>'),
      });
    },
  };
  win.window = win;
  win.globalThis = win;
  const ctx = vm.createContext(win);
  vm.runInContext(coreJS, ctx);
  if (mode === 'envelope') vm.runInContext(envJS, ctx);
  win.__gofastr.navigate('/old');
  await new Promise((r) => setTimeout(r, 30));
  return { mode, name: tc.name, fetched, mainHTML: mainEl.innerHTML, currentPath: win.__gofastr.currentPath };
}

(async () => {
  const out = [];
  for (const mode of ['core', 'envelope']) {
    for (const tc of cases) out.push(await runCase(mode, tc));
  }
  process.stdout.write(JSON.stringify(out));
})();
`
	raw := runNodeScript(t, harness)
	var results []navLocationResult
	if err := json.Unmarshal(raw, &results); err != nil {
		t.Fatalf("unmarshal %s: %v", raw, err)
	}
	for _, r := range results {
		assertNavLocationResult(t, r)
	}
}

type navLocationResult struct {
	Mode        string   `json:"mode"`
	Name        string   `json:"name"`
	Fetched     []string `json:"fetched"`
	MainHTML    string   `json:"mainHTML"`
	CurrentPath string   `json:"currentPath"`
}

func assertNavLocationResult(t *testing.T, r navLocationResult) {
	t.Helper()
	if r.Name == "happy" {
		if !strings.Contains(r.MainHTML, "<h1>B</h1>") {
			t.Errorf("%s happy path failed to swap /b: %+v", r.Mode, r)
		}
		return
	}
	for _, u := range r.Fetched {
		if u != "/old" && !strings.HasPrefix(u, "/__gofastr/widgets") {
			t.Errorf("SECURITY: [%s/%s] cross-origin X-Gofastr-Location triggered request/navigation %q", r.Mode, r.Name, u)
		}
	}
	if strings.Contains(r.MainHTML, "EVIL-SWAPPED") {
		t.Errorf("SECURITY: [%s/%s] cross-origin X-Gofastr-Location swapped attacker HTML into <main>", r.Mode, r.Name)
	}
	if strings.Contains(r.CurrentPath, "evil.example") || strings.Contains(r.CurrentPath, "javascript:") {
		t.Errorf("SECURITY: [%s/%s] cross-origin X-Gofastr-Location poisoned currentPath = %q", r.Mode, r.Name, r.CurrentPath)
	}
}

func TestLocaleAlternatesStaySameOrigin(t *testing.T) {
	coreJS, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	activeJS, ok := Module("activelink")
	if !ok {
		t.Fatal("missing activelink module")
	}

	harness := `
const vm = require('vm');
const coreJS = ` + mustJSONString(t, coreJS) + `;
const activeJS = ` + mustJSONString(t, activeJS) + `;
const paths = [
  '/es/pricing',
  '/es//evil.example',
  '/es/\\evil.example',
  '//evil.example',
  '/es///evil.example',
];

const out = [];
for (const pathname of paths) {
  const attrs = new Map([['rel', 'alternate'], ['hreflang', 'en'], ['href', '/']]);
  const altEn = {
    getAttribute: (k) => attrs.get(k) ?? null,
    setAttribute: (k, v) => attrs.set(k, String(v)),
    removeAttribute: (k) => attrs.delete(k),
    hasAttribute: (k) => attrs.has(k),
    closest: () => null,
  };
  const doc = {
    documentElement: { setAttribute() {}, removeAttribute() {}, style: {} },
    head: { querySelectorAll: () => [], append() {}, appendChild() {} },
    body: { classList: { toggle() {} }, appendChild() {} },
    title: 't',
    hidden: false,
    getElementById(id) {
      if (id === 'gofastr-locales') return { textContent: JSON.stringify({ default: 'en', prefixes: ['es'], base: '' }) };
      return null;
    },
    querySelector: () => null,
    querySelectorAll(sel) {
      if (sel.includes('alternate')) return [altEn];
      return [];
    },
    addEventListener() {},
  };
  const win = {
    location: { origin: 'http://app.test', href: 'http://app.test' + pathname, pathname, search: '', hash: '' },
    document: doc,
    history: { state: null, scrollRestoration: 'auto', pushState() {}, replaceState() {} },
    URL, URLSearchParams, Map, Set, WeakMap, WeakSet, Promise,
    CustomEvent: class {},
    CSS: { escape: (s) => s },
    sessionStorage: { getItem: () => null, setItem() {} },
    scrollX: 0, scrollY: 0, scrollTo() {},
    addEventListener() {}, dispatchEvent() {},
    setTimeout: () => 0, clearTimeout() {},
    console: { warn() {}, error() {} },
    navigator: { platform: '' },
    fetch: () => Promise.resolve({ ok: false, status: 404, headers: new Headers(), json: () => Promise.resolve(null) }),
  };
  win.window = win;
  win.globalThis = win;
  const ctx = vm.createContext(win);
  vm.runInContext(coreJS, ctx);
  vm.runInContext(activeJS, ctx);
  out.push({ pathname, href: attrs.get('href') });
}
process.stdout.write(JSON.stringify(out));
`
	raw := runNodeScript(t, harness)
	var results []struct {
		Pathname string `json:"pathname"`
		Href     string `json:"href"`
	}
	if err := json.Unmarshal(raw, &results); err != nil {
		t.Fatalf("unmarshal %s: %v", raw, err)
	}
	for _, r := range results {
		if r.Pathname == "/es/pricing" {
			if r.Href != "/pricing" {
				t.Errorf("happy path alternate href = %q, want /pricing", r.Href)
			}
			continue
		}
		if strings.HasPrefix(r.Href, "//") || strings.Contains(r.Href, `\`) || strings.Contains(r.Href, "evil.example") {
			t.Errorf("SECURITY: activelink.alternates(%q) wrote unsafe cross-origin href %q", r.Pathname, r.Href)
		}
	}
}

func mustJSONString(t *testing.T, s string) string {
	t.Helper()
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// Pins: reserved keys (__proto__/constructor/prototype) never reach the runtime's shared registry writes — animate.

// TestAnimateRedReservedKeyWrite pins the animate module's slot-creation write to the shared signal store: the.
func TestAnimateRedReservedKeyWrite(t *testing.T) {
	src := readSrc(t, "src/animate.js")
	start := strings.Index(src, "const name = el.getAttribute('data-cui-animate-signal');")
	if start < 0 {
		t.Fatalf("setup broken: could not locate wire()'s signal-name read in src/animate.js")
	}
	endRel := strings.Index(src[start:], "// Avoid double-wiring")
	if endRel < 0 {
		t.Fatalf("setup broken: could not locate '// Avoid double-wiring' after the signal-name read in src/animate.js")
	}
	body := src[start : start+endRel]
	write := strings.Index(body, "G._signals[name] = slot")
	if write < 0 {
		// A Map re-keying of the store would change the write spelling; that
		// is secure, anything else is surface drift.
		if strings.Contains(body, "G._signals.set(") {
			return
		}
		t.Fatalf("setup broken: could not locate the G._signals[name] = slot creation write in src/animate.js wire()")
	}
	region := body[:write]
	hasHelper := strings.Contains(region, "isReservedSignalKey(")
	hasInline := strings.Contains(region, "__proto__") &&
		strings.Contains(region, "constructor") &&
		strings.Contains(region, "prototype")
	if !hasHelper && !hasInline {
		t.Errorf("SECURITY: [animate-signal-proto-write] wire() creates G._signals[name] with no reserved-key guard — data-cui-animate-signal=\"__proto__\" re-parents the shared signal store via the __proto__ setter, the kernel's seed-merge then writes into the planted prototype, and signals go permanently dead client-side (the kernel guards setSignal and both seed loops with isReservedSignalKey; this write bypasses it). Region:\n%s", region)
	}
}

// TestToastsRedReservedKeyWrite pins the toast module's timer-registry write: the attribute-borne toast id must be.
func TestToastsRedReservedKeyWrite(t *testing.T) {
	raw, err := os.ReadFile("../../framework/headless/feedback.js")
	if err != nil {
		t.Fatalf("reading framework/headless/feedback.js: %v", err)
	}
	src := string(raw)
	// The arm pass: from its id read to the end of _initToasts (the
	// dismiss helper is defined next).
	start := strings.Index(src, "const id = item.getAttribute('data-hui-toast-id');")
	if start < 0 {
		t.Fatalf("setup broken: could not locate _initToasts' id read in feedback.js")
	}
	endRel := strings.Index(src[start:], "NS._dismissToast = ")
	if endRel < 0 {
		t.Fatalf("setup broken: could not locate the end of _initToasts after the id read in feedback.js")
	}
	body := src[start : start+endRel]
	if strings.Contains(body, "NS._toastTimers.set(") {
		return // Map-keyed registry: plain string keys, no re-parenting
	}
	t.Fatalf("setup broken: the timer registry is neither Map-keyed nor present in feedback.js _initToasts():\n%s", body)
}

func TestWidgetBadStateStillWires(t *testing.T) {
	var requests atomic.Int32
	foreign := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Write([]byte(`{}`))
	}))
	defer foreign.Close()
	testHydratedWidgetReopen(t, foreign.URL)
	if requests.Load() != 0 {
		t.Fatal("widget fetched cross-origin state")
	}
}

func TestLazyLoaderSecurityControls(t *testing.T) {
	js, err := LazyLoaderJS()
	if err != nil {
		t.Fatalf("LazyLoaderJS: %v", err)
	}
	compact := strings.Join(strings.Fields(js), "")
	for _, want := range []string{
		"createPolicy('gofastr'",
		"__gofastr_tp",
		"newURL(u,location.href).origin===location.origin",
		"endsWith('/__gofastr/lazy.js')",
		`/(?:^|\/)\.\.?(?:\/|$)/`,
	} {
		if !strings.Contains(compact, want) {
			t.Errorf("SECURITY: [lazy-loader] served lazy.js missing %s", want)
		}
	}
	if strings.Count(js, "createPolicy(") != 1 {
		t.Errorf("lazy.js must create exactly one Trusted Types policy, got %d", strings.Count(js, "createPolicy("))
	}
}
