package runtime

import (
	"context"
	"encoding/json"
	"os/exec"
	"strings"
	"testing"
	"time"
)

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
