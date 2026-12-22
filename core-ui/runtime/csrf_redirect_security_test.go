package runtime

import (
	"encoding/json"
	"strings"
	"testing"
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
