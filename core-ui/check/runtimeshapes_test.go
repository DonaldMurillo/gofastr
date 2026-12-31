package check

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Fixtures for the four runtime-shape lints. Every positive case is
// reduced from the pre-fix sources at commit 7bd789e9 (the shapes the
// adversarial-probe audit found, real API names kept); every negative
// case is the fixed spelling from e936f791; each file also carries at
// least two synthetic positives — the same shape under names that never
// existed in this repo — so the rules are proven shape-wise, not
// site-wise. The whole-repo posture is pinned separately by the
// RepoIsClean tests at the bottom.

func writeRuntimeFixture(t *testing.T, name, body string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

// lintRuntimeRepo runs one clean-tree lint over the runtime package
// and every registered behaviour, and fails the test with failMsg when
// the lint fires. A missing core-ui/runtime is a failure, not a skip: it
// ships in every checkout, so a gate that cannot find it guards nothing.
func lintRuntimeRepo(t *testing.T, failMsg string, lint func(roots ...string) (*Result, error)) {
	t.Helper()
	repoRoot, err := findRepoRoot()
	if err != nil {
		t.Skipf("can't locate repo root: %v", err)
	}
	runtimeDir := filepath.Join(repoRoot, "core-ui", "runtime")
	if _, err := os.Stat(runtimeDir); err != nil {
		t.Fatalf("runtime dir not present: %v", err)
	}
	res, err := lint(runtimeLintRoots(t, runtimeDir)...)
	if err != nil {
		t.Fatal(err)
	}
	if res.HasErrors() {
		t.Errorf("%s:\n%s", failMsg, res.Error())
	}
}

// selectorFixture uses ~ for JS backticks (Go raw strings cannot carry
// them); untailed below.
const selectorFixtureRaw = `// Reduced from the pre-fix sources at 7bd789e9 (real API names):
// rangeslider.js, conditionalfield.js, multiselect.js, slider.js,
// carousel.js, widgets.js, frag/kernel.js, frag/boot.js.
(() => {
  'use strict';

  function pairFor(id) { // rangeslider.js, pre-fix: 2 lookups, 1 helper
    return {
      min: document.querySelector('input[data-cui-range-slider="' + id + '"].ui-range-slider__input--min'),
      out: document.querySelector('output[data-cui-range-slider-value="' + id + '"]'),
    };
  }

  function wireField(form, whenName) { // conditionalfield.js, pre-fix
    return form.querySelectorAll('[name="' + whenName + '"]');
  }

  function labelFor(root, cb) { // multiselect.js, pre-fix
    return root.querySelector('label[for="' + cb.id + '"] .ui-multiselect__row-label');
  }

  function mirrorFor(id) { // slider.js, pre-fix
    return document.querySelector('output[for="' + id + '"]');
  }

  function deferFor(carousel, id, k) { // carousel.js, pre-fix
    carousel.querySelector('script[type="application/json"][data-cui-carousel-deferred-for="' + id + '"]');
    return carousel.querySelector('[data-cui-carousel-defer="' + k + '"]');
  }

  function styleLoaded(name) { // frag/kernel.js, pre-fix
    return !!document.querySelector('link[data-cui-style="' + name + '"]');
  }

  const hydrate = (componentId) => { // frag/boot.js, pre-fix
    return document.querySelector(~[data-widget="${componentId}"]~)
      ?? document.querySelector(~[data-component="${componentId}"]~);
  };

  // Synthetic positives (never in this repo): different names, same shape.
  function glossaryFind(term) {
    return document.querySelectorAll('dt[data-gloss="' + term + '"]');
  }
  function badgeFor(chip) {
    return chip.closest('[data-chip-badge="' + chip.dataset.badge + '"]');
  }

  // Fixed spellings (e936f791): must stay quiet.
  function pairForFixed(id) {
    const sel = CSS.escape(id);
    return document.querySelector('input[data-cui-range-slider="' + sel + '"].ui-range-slider__input--min');
  }
  function wireFieldFixed(form, whenName) {
    return form.querySelectorAll('[name="' + CSS.escape(whenName) + '"]');
  }
  const hydrateFixed = (name) => {
    return document.querySelector(~[data-widget="${CSS.escape(name)}"]~);
  };

  // Postures that stay silent: module-local cssEscape shim, const string
  // literal, for-of over literal array, bare variable, getElementById.
  const cssEscape = (s) => window.CSS ? CSS.escape(s) : s;
  function shimmed(anchorId) {
    return document.querySelector('#' + cssEscape(anchorId));
  }
  const IS_OPEN = 'data-cui-dropdown-open';
  document.querySelectorAll('[' + IS_OPEN + ']');
  for (const ev of ['input', 'change']) {
    document.querySelector(~[data-action-type="${ev}"]~);
  }
  const prebuilt = '[data-x="y"]';
  document.querySelector(prebuilt);
  document.getElementById('plain');
})();
`

var selectorFixture = strings.ReplaceAll(selectorFixtureRaw, "~", "\x60")

func TestLintSelectorInterpolation_FiresOnPreFixShapes(t *testing.T) {
	dir := writeRuntimeFixture(t, "selector.js", selectorFixture)
	res, err := LintSelectorInterpolation(dir)
	if err != nil {
		t.Fatal(err)
	}
	// The twelve unescaped lookups: pairFor (min, out), wireField,
	// labelFor, mirrorFor, deferFor (×2), styleLoaded, hydrate (×2),
	// glossaryFind, badgeFor.
	wantOperands := map[string]bool{
		"id": false, "whenName": false, "cb.id": false, "k": false,
		"name": false, "componentId": false, "term": false, "chip.dataset.badge": false,
	}
	seen := 0
	for _, v := range res.Violations {
		if !strings.HasPrefix(v.Message, "[selector-interpolation]") {
			t.Errorf("unexpected message: %s", v.Message)
		}
		found := false
		for op := range wantOperands {
			if strings.Contains(v.Message, `"`+op+`"`) {
				wantOperands[op] = true
				found = true
				break
			}
		}
		if !found {
			t.Errorf("finding on a fixed/silent spelling: %s:%d: %s", v.File, v.Line, v.Message)
		}
		seen++
	}
	for op, got := range wantOperands {
		if !got {
			t.Errorf("expected a finding interpolating %q, got none (full result:\n%s)", op, res.Error())
		}
	}
	if seen < 12 {
		t.Errorf("expected at least 12 findings (one per unescaped lookup), got %d:\n%s", seen, res.Error())
	}
}

func TestLintSelectorInterpolation_SyntheticPositives(t *testing.T) {
	// Shape-only positives in a package layout that never existed here:
	// a glossary module and a chip module, neither name in the runtime.
	dir := writeRuntimeFixture(t, "glossary.js", `(() => {
  const lookup = (term) => document.querySelectorAll('dt[data-gloss="' + term + '"]');
  const byId = (el) => el.closest('[data-gloss-group="' + el.dataset.group + '"]');
  return { lookup, byId };
})();
`)
	res, err := LintSelectorInterpolation(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Violations) != 2 {
		t.Fatalf("expected 2 findings, got %d:\n%s", len(res.Violations), res.Error())
	}
}

//gofastr:test-reads core-ui/runtime/
func TestLintSelectorInterpolation_RepoIsClean(t *testing.T) {
	lintRuntimeRepo(t, "runtime JS contains unescaped selector interpolations", LintSelectorInterpolation)
}

// ── LintRegistryOwnProps ───────────────────────────────────────────────

const registryDeclsFixture = `// Registry declaration forms from the real corpus: boot.js's
// NS.X = NS.X || {}, kernel.js's object-literal properties, and a
// top-level const.
window.__gofastr = window.__gofastr || {};
const G = window.__gofastr;
G._widgetCatalog = G._widgetCatalog || {};
G.kernel = {
  _widgets: {},
  loadedModules: {},
};
const modulePromises = {};
const notARegistry = Object.create(null);
const own = (o, k) => Object.prototype.hasOwnProperty.call(o, k);
const arr = [];
`

const registryReadsFixture = `// Pre-fix reads (real API names) from widgets.js, rpc.js,
// widgetfocus.js; fixed spellings from e936f791; silent postures; and
// two synthetic positives.
const NS = window.__gofastr;

function openWidget(name) {
  const entry = NS._widgetCatalog && NS._widgetCatalog[name];
  return entry;
}
function rpcRefresh(widgetName) {
  const wentry = NS._widgets && NS._widgets[widgetName];
  return wentry;
}
function loadModule(name) {
  if (modulePromises[name]) return modulePromises[name];
}

// Fixed spellings (e936f791): quiet — guard on the same line and on
// the previous line.
function openWidgetFixed(name) {
  const entry = NS._widgetCatalog
    && Object.prototype.hasOwnProperty.call(NS._widgetCatalog, name)
      ? NS._widgetCatalog[name]
      : undefined;
  return entry;
}
function refreshFixed(widgetName) {
  const rentry = NS._widgets
    && Object.prototype.hasOwnProperty.call(NS._widgets, widgetName)
      ? NS._widgets[widgetName]
      : undefined;
  return rentry;
}

// Silent postures: writes, write-through, delete, in-check, literal
// index, composite key, Object.create(null), for-in index.
NS._widgets[name] = { cfg: name };
NS._widgets[name].outsideHandler = 1;
delete NS._widgets[name];
if (name in NS._widgetCatalog) {}
NS._widgets['literal'];
const byKey = name + '\0' + (ctx || '');
NS._widgets[byKey];
notARegistry[name];
for (const k in NS._widgetCatalog) {
  NS._widgetCatalog[k];
}

// Silent posture: the module-local own() helper (the kernel fragment's
// compact spelling of the idiom), declared in the OTHER fixture file —
function loadModuleHelper(name) {
  const lm = NS.kernel.loadedModules;
  if (lm && own(lm, name) && lm[name]) return true;
  if (own(NS.kernel.loadedModules, name) && NS.kernel.loadedModules[name]) return true;
  return false;
}
// Synthetic positives (never in this repo): different domains, same shape.
const glyphIndex = {};
function lookupGlyph(g) { return glyphIndex[g]; }
const zoneMap = {};
function zoneOf(code) { return zoneMap[code] ?? null; }
`

func TestLintRegistryOwnProps_FiresOnPreFixShapes(t *testing.T) {
	dir := t.TempDir()
	for name, body := range map[string]string{
		"decls.js":   registryDeclsFixture,
		"readers.js": registryReadsFixture,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	res, err := LintRegistryOwnProps(dir)
	if err != nil {
		t.Fatal(err)
	}
	// Cross-file: _widgets/_widgetCatalog are declared in decls.js and
	// read in readers.js. Expected: openWidget, rpcRefresh, loadModule
	// (×2 reads on one line), glyphIndex, zoneOf.
	wantRegistries := map[string]int{
		"_widgetCatalog": 1,
		"_widgets":       1,
		"modulePromises": 1,
		"glyphIndex":     1,
		"zoneMap":        1,
	}
	for _, v := range res.Violations {
		if !strings.HasPrefix(v.Message, "[registry-own-prop]") {
			t.Errorf("unexpected message: %s", v.Message)
			continue
		}
		matched := false
		for reg := range wantRegistries {
			if strings.HasPrefix(v.Message, "[registry-own-prop] "+reg+"[") {
				matched = true
				break
			}
		}
		if !matched {
			t.Errorf("finding on a fixed/silent spelling: %s:%d: %s", v.File, v.Line, v.Message)
		}
	}
	for reg := range wantRegistries {
		if !strings.Contains(res.Error(), "[registry-own-prop] "+reg+"[") {
			t.Errorf("expected a finding reading registry %q, got none (full result:\n%s)", reg, res.Error())
		}
	}
}

func TestLintRegistryOwnProps_SyntheticPositives(t *testing.T) {
	dir := writeRuntimeFixture(t, "glyph.js", `const glyphIndex = {};
const zoneMap = {};
function lookupGlyph(g) { return glyphIndex[g]; }
function zoneOf(code) { return zoneMap[code] ?? null; }
`)
	res, err := LintRegistryOwnProps(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Violations) != 2 {
		t.Fatalf("expected 2 findings, got %d:\n%s", len(res.Violations), res.Error())
	}
}

// TestLintRegistryOwnProps_EventDetailIndex: a CustomEvent's .detail
// is page-script data — any script can dispatchEvent(new
// CustomEvent(…, { detail: { name: 'constructor' } })) — so an index
// member-chain reading it is attribute-borne, not catalog config like
// cfg.name. Reduced from popover.js's fui:widget-close handler.
func TestLintRegistryOwnProps_EventDetailIndex(t *testing.T) {
	dir := writeRuntimeFixture(t, "detail.js", `const NS = window.__gofastr;
const widgetIndex = {};
function onClose(e) {
  const st = widgetIndex[(e.detail || {}).name];
  const cfg = widgetIndex[(e.cfg || {}).name];
  return [st, cfg];
}
`)
	// The detail-borne read fires; the cfg.name member chain stays the
	// declared catalog-config silence.
	lintOneFinding(t, LintRegistryOwnProps, dir, "widgetIndex[")
}

func TestLintRegistryOwnProps_RepoIsClean(t *testing.T) {
	lintRuntimeRepo(t, "runtime JS contains prototype-chain registry reads", LintRegistryOwnProps)
}

// ── LintResponseMountedAfterOK ─────────────────────────────────────────

const responseFixture = `// Reduced from the pre-fix sortablelist.js conflict-recovery refresh
// (real API shape), plus synthetic positives and the fixed spelling.
function conflictRefresh(dest, crpc, restoreFn) {
  fetch(crpc, { credentials: 'same-origin' })
    .then(function (r) { return r.text(); })
    .then(function (html) {
      dest.innerHTML = html;
      finishConflict();
    })
    .catch(function () { restoreFn(); });
}

// Synthetic positives (never in this repo): one of the runtime's own
// swap helpers and an insertAdjacentHTML mount.
function loadPanel(slot, path) {
  fetch(path).then(r => r.json()).then(d => { swapPane(slot, d.panel); });
}
function loadBadge(el, src) {
  fetch(src).then(r => r.text()).then(t => el.insertAdjacentHTML('beforeend', t));
}

// Fixed spelling (e936f791): quiet.
function conflictRefreshFixed(dest, crpc, restoreFn) {
  fetch(crpc, { credentials: 'same-origin' })
    .then(function (r) {
      if (!r.ok) throw new Error('conflict refresh failed: ' + r.status);
      return r.text();
    })
    .then(function (html) {
      dest.innerHTML = html;
    })
    .catch(function () { restoreFn(); });
}

// Silent postures: gated chain, no mount, no body read, await form.
fetch(src, {}).then(r => { if (!r.ok) throw new Error('x'); return r.text(); }).then(h => { el.innerHTML = h; });
fetch(src, {}).then(r => r.text()).then(t => console.log(t));
fetch(src, {}).then(r => { el.setAttribute('data-state', 'x'); });
async function awaitForm(path) {
  const r = await fetch(path);
  const h = await r.text();
  el.innerHTML = h;
}
`

func TestLintResponseMountedAfterOK_FiresOnPreFixShape(t *testing.T) {
	dir := writeRuntimeFixture(t, "response.js", responseFixture)
	lintExpectFindings(t, LintResponseMountedAfterOK, dir, 3, "conflictRefresh, loadPanel, loadBadge", "[response-mounted-unchecked]")
}

// TestLintResponseMountedAfterOK_MountSpells: the mounts that hand
// response text to the markup parser — DOMParser().parseFromString,
// document.write(ln), and an iframe srcdoc assignment — are mounts
// like innerHTML; a promise-chain spelling of them was invisible.
func TestLintResponseMountedAfterOK_MountSpells(t *testing.T) {
	dir := writeRuntimeFixture(t, "mounts.js", `function loadDoc(el, path) {
  fetch(path).then(r => r.text()).then(t => {
    const doc = new DOMParser().parseFromString(t, 'text/html');
    el.replaceChildren(doc.body.firstChild);
  });
}
function rewritePage(path) {
  fetch(path).then(r => r.text()).then(t => { document.write(t); });
}
function frameDoc(frame, path) {
  fetch(path).then(r => r.text()).then(t => { frame.srcdoc = t; });
}
function loadDocFixed(el, path) {
  fetch(path).then(r => { if (!r.ok) throw new Error('x'); return r.text(); })
    .then(t => { const doc = new DOMParser().parseFromString(t, 'text/html'); el.replaceChildren(doc.body.firstChild); });
}
`)
	res, err := LintResponseMountedAfterOK(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Violations) != 3 {
		t.Fatalf("expected exactly 3 findings (parseFromString, document.write, srcdoc), got %d:\n%s",
			len(res.Violations), res.Error())
	}
}

// TestLintAttributePathSegments_RegexBraceSkew: an odd brace inside a
// regex literal (/^\{/) inflates the depth walk of the code view, so a
// reject gate inside a nested callback — whose return only ends the
// callback — was credited as dominating the outer build. The gate walk
// must use the blank view, where regex bodies cannot carry braces.
func TestLintAttributePathSegments_RegexBraceSkew(t *testing.T) {
	dir := writeRuntimeFixture(t, "regexskew.js", `function gatedInCallback(el) {
  const v = el.getAttribute('data-kiln-tool');
  const cb = () => {
    if (!/^[A-Za-z0-9_-]+$/.test(v)) return;
    side(/^\{/);
  };
  fetch('/kiln/tool/' + v);
}
`)
	res, err := LintAttributePathSegments(dir)
	if err != nil {
		t.Fatal(err)
	}
	// The gate's return ends only cb: it does not dominate the fetch.
	if len(res.Violations) != 1 {
		t.Fatalf("expected 1 finding, got %d:\n%s", len(res.Violations), res.Error())
	}
}

// TestLintProtoKeyWrite_RegexBraceSkew: the same skew through lint 10's
// reserved-key guard walk.
func TestLintProtoKeyWrite_RegexBraceSkew(t *testing.T) {
	dir := writeRuntimeFixture(t, "protoskew.js", `const store = {};
function writeInCallback(el) {
  const k = el.getAttribute('data-cui-zone');
  const cb = () => {
    if (k === '__proto__') return;
    side(/^\{/);
  };
  store[k] = { value: 1 };
}
`)
	res, err := LintProtoKeyWrite(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Violations) != 1 {
		t.Fatalf("expected 1 finding, got %d:\n%s", len(res.Violations), res.Error())
	}
}

// TestLintAttributePathSegments_WrappedAttrAssign pins the wrapped
// assignment the R8-CK3-06 finding claimed was silent: the \s* between
// the '=' and the RHS capture consumes the newline, so `const tool =\n
// el.getAttribute(…)` is attribute-borne today — this test holds that.
func TestLintAttributePathSegments_WrappedAttrAssign(t *testing.T) {
	dir := writeRuntimeFixture(t, "wrapped.js", `function loadTool(el) {
  const tool =
    el.getAttribute('data-kiln-tool');
  fetch('/kiln/tool/' + tool);
}
`)
	res, err := LintAttributePathSegments(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Violations) != 1 {
		t.Fatalf("expected 1 finding, got %d:\n%s", len(res.Violations), res.Error())
	}
}

func TestNoVarAfterQuotedDivision(t *testing.T) {
	dir := writeRuntimeFixture(t, "division.js", "const ratio = '6' /* divisor follows */ / 2; var legacy = 1;\n")
	res, err := LintNoVarJS(dir)
	if err != nil {
		t.Fatal(err)
	}
	assertLines(t, res, []int{1})
}

// TestParenArrowParams covers decode provenance and shadowing for parenthesized arrows.
func TestParenArrowParams(t *testing.T) {
	decodeDir := writeRuntimeFixture(t, "parendecode.js", `(() => {
  const out = {};
  const parsePair = (raw) => { out[decodeURIComponent(raw)] = 1; };
  parsePair(btn.getAttribute('data-cui-deeplink'));
})();
`)
	res, err := LintDecodeURIRaw(decodeDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Violations) != 1 {
		t.Fatalf("expected 1 decode finding, got %d:\n%s", len(res.Violations), res.Error())
	}

	selDir := writeRuntimeFixture(t, "parensel.js", `const id = 'fixed';
const pick = (id) => document.querySelector('[data-tool="' + id + '"]');
pick(el.dataset.tool);
`)
	sres, err := LintSelectorInterpolation(selDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(sres.Violations) != 1 {
		t.Fatalf("expected 1 selector finding, got %d:\n%s", len(sres.Violations), sres.Error())
	}
}

// TestParenArrowParamsStayUntraceable: the fix must not over-reach — a
// paren-arrow parameter with NO attribute-derived call site stays the
// family's out-of-scope silence.
func TestParenArrowParamsStayUntraceable(t *testing.T) {
	dir := writeRuntimeFixture(t, "parenquiet.js", `const out = {};
const save = (key) => { out[decodeURIComponent(key)] = 1; };
save('static%20key');
`)
	res, err := LintDecodeURIRaw(dir)
	if err != nil {
		t.Fatal(err)
	}
	if res.HasErrors() {
		t.Errorf("expected silence, got:\n%s", res.Error())
	}
}

// TestWrappedBuildOperands: a build wrapped after a binary operator —
// Prettier's line-length wrapping — lost its unsafe operand because
// statementEnd stopped at the newline (R8-CK4-02). The operand beyond
// the wrap is still joined into the sink and must be judged.
func TestWrappedBuildOperands(t *testing.T) {
	urlDir := writeRuntimeFixture(t, "wrapurl.js", `function load(id) {
  const s = document.createElement('script');
  s.src = '/__gofastr/widget/' +
    id + '.js';
  document.head.append(s);
}
`)
	res, err := LintModuleURLShape(urlDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Violations) != 1 || !strings.Contains(res.Error(), `"id"`) {
		t.Fatalf("expected 1 module-url finding on id, got %d:\n%s", len(res.Violations), res.Error())
	}

	cookieDir := writeRuntimeFixture(t, "wrapcookie.js", `const PREFIX = 'gofastr.prefs.';
function setPref(id) {
  document.cookie = PREFIX +
    id + '=1; path=/';
}
`)
	cres, err := LintCookieConcat(cookieDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(cres.Violations) != 1 || !strings.Contains(cres.Error(), `"id"`) {
		t.Fatalf("expected 1 cookie finding on id, got %d:\n%s", len(cres.Violations), cres.Error())
	}

	// Quiet postfix: a statement whose line ends in ++ is closed, not a
	// wrapped binary operand.
	quietDir := writeRuntimeFixture(t, "wrappostfix.js", `let n = 0;
function tick() { n++; }
document.cookie = 'gofastr.seen=1; path=/';
`)
	qres, err := LintCookieConcat(quietDir)
	if err != nil {
		t.Fatal(err)
	}
	if qres.HasErrors() {
		t.Errorf("expected silence, got:\n%s", qres.Error())
	}
}

// TestStorageKeyLiteralMustPrefix: a literal anywhere in the key was
// credited as the namespace, so an encoded attribute value heading the
// key with a literal suffix passed (R8-CK4-03) — the attribute names
// the head of the key, and encoding leaves dots, so markup still writes
// "gofastr.sidebar….prefs". The literal (or provably-literal
// identifier) must sit BEFORE the first encoded operand.
func TestStorageKeyLiteralMustPrefix(t *testing.T) {
	dir := writeRuntimeFixture(t, "keyorder.js", `const SIDEBAR_PREFIX = 'gofastr.sidebar.';
function panePrefs(pane) { // FIRES: the suffix literal does not name the namespace
  localStorage.setItem(encodeURIComponent(pane.dataset.cuiPaneKey) + '.prefs', '1');
}
function paneFixed(pane) { // quiet: the prefix heads the key
  localStorage.setItem(SIDEBAR_PREFIX + encodeURIComponent(pane.dataset.cuiPaneKey) + '.prefs', '1');
}
`)
	lintOneFinding(t, LintStorageKeyRaw, dir, "names no namespace")
}

// TestProtoKeyBareComposite: a template holding one interpolation and
// no literal text, or an `x + ”` join, still equals the bare value —
// compositeKey's "can never equal a bare prototype property name" was
// false for them (R8-CK4-04), so `${name}` with data-cui-
// animate-signal="__proto__" re-parented the store silently.
func TestProtoKeyBareComposite(t *testing.T) {
	body := strings.ReplaceAll(`(() => {
  const G = window.__gofastr;
  const wireTpl = (el) => {
    const name = el.getAttribute('data-cui-animate-signal');
    G._signals[~${name}~] = { value: 1 };
  };
  const wireJoin = (el) => {
    const name = el.getAttribute('data-cui-animate-signal');
    G._signals[name + ''] = { value: 2 };
  };
  const wireComposite = (el) => { // quiet: a real join
    const name = el.getAttribute('data-cui-animate-signal');
    G._signals['sig.' + name] = { value: 3 };
  };
})();`, "~", "\x60")
	dir := writeRuntimeFixture(t, "barecomp.js", body)
	res, err := LintProtoKeyWrite(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Violations) != 2 {
		t.Fatalf("expected 2 findings, got %d:\n%s", len(res.Violations), res.Error())
	}
}

// TestProtoMapStoreFullReceiver: mapStore ORed the receiver's last
// dotted segment into the pattern, so `other.timers = new Map()`
// silenced a write to `G.timers[k]` — a different object (R8-CK4-05).
func TestProtoMapStoreFullReceiver(t *testing.T) {
	dir := writeRuntimeFixture(t, "maprecv.js", `(() => {
  const G = window.__gofastr;
  const other = {};
  other.timers = new Map();
  function rec(el) { // FIRES: other.timers is not G.timers
    const k = el.getAttribute('data-cui-timer');
    G.timers[k] = { at: 1 };
  }
  const slotMap = new Map();
  function mapBracket(el) { // quiet: the full receiver is a Map
    const k = el.getAttribute('data-cui-map-key');
    slotMap[k] = { v: 1 };
  }
  const cell = {};
  function chained(el) { // FIRES: cell[a] is a plain object
    const a = el.getAttribute('data-cui-a');
    const b = el.getAttribute('data-cui-b');
    cell[a][b] = { v: 2 };
  }
})();
`)
	res, err := LintProtoKeyWrite(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Violations) != 2 {
		t.Fatalf("expected 2 findings (G.timers, cell[a][b]), got %d:\n%s", len(res.Violations), res.Error())
	}
	for _, pair := range []string{"G.timers[k]", "cell[a][b]"} {
		if !strings.Contains(res.Error(), pair) {
			t.Errorf("expected a finding on %s (full result:\n%s)", pair, res.Error())
		}
	}
}

// TestProtoNestedBracketKey: reBracketAccess stopped at the first ']',
// so `X[keys[i]] = …` never saw its write and `X[a][b] = …` lost its
// receiver (R8-CK4-06). The bracket is delimiter-matched now.
func TestProtoNestedBracketKey(t *testing.T) {
	dir := writeRuntimeFixture(t, "nestedkey.js", `(() => {
  const q = btn.getAttribute('data-cui-q');
  function nested(el) { // FIRES on parts[0]
    const parts = el.getAttribute('data-cui-pane').split('.');
    const box = {};
    box[parts[0]] = { v: 1 };
  }
  // Quiet: destructuring binds names, it writes no property — not even
  // when the name is attr-borne at file scope (q here).
  function destructure(pair) {
    const [q, r] = pair;
    return [q, r];
  }
  window.__probe = { q: q };
})();
`)
	res, err := LintProtoKeyWrite(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Violations) != 1 {
		t.Fatalf("expected 1 finding, got %d:\n%s", len(res.Violations), res.Error())
	}
	if !strings.Contains(res.Error(), "box[parts[0]]") {
		t.Errorf("expected the finding on box[parts[0]]: %s", res.Error())
	}
}

// TestForOfDestructuredHead: reForOfHeader captured `(\w+)\s+of` only,
// so a destructured for…of head (`const [k, v] of …`) never bound its
// names and lints 9 and 10 stayed quiet on them (R8-CK4-07).
func TestForOfDestructuredHead(t *testing.T) {
	dir := writeRuntimeFixture(t, "forofhead.js", `function overridePrefs(el, overrides) {
  const raw = el.getAttribute('data-cui-prefs') || '';
  for (const [k, v] of raw.split('&')) {
    overrides[decodeURIComponent(k)] = decodeURIComponent(v);
  }
}
`)
	res, err := LintDecodeURIRaw(dir)
	if err != nil {
		t.Fatal(err)
	}
	// Both decodes: k and v each derive from the attribute-borne iterable.
	if len(res.Violations) != 2 {
		t.Fatalf("expected 2 decode findings, got %d:\n%s", len(res.Violations), res.Error())
	}

	pdir := writeRuntimeFixture(t, "forofproto.js", `const store = {};
function seedSignals(el) {
  for (const [k, v] of Object.entries(JSON.parse(el.getAttribute('data-cui-seed')))) {
    store[k] = { value: v };
  }
}
`)
	pres, err := LintProtoKeyWrite(pdir)
	if err != nil {
		t.Fatal(err)
	}
	if len(pres.Violations) != 1 || !strings.Contains(pres.Error(), "store[k]") {
		t.Fatalf("expected 1 proto-key finding on store[k], got %d:\n%s", len(pres.Violations), pres.Error())
	}
}

// TestStorageBracketAccessIsASink: the bracket spelling of a Web
// storage access (localStorage[el.dataset.k] = '1') is the same keyed
// sink as setItem — the WP file's trailing note; reStorageCall matched
// the method calls only.
func TestStorageBracketAccessIsASink(t *testing.T) {
	dir := writeRuntimeFixture(t, "storagesink.js", `const PREFIX = 'gofastr.prefs.';
function bracketKey(el) { // FIRES
  localStorage[el.dataset.prefKey] = '1';
}
function bracketFixed(el) { // quiet: namespaced and encoded at the sink
  localStorage[PREFIX + encodeURIComponent(el.dataset.prefKey)] = '1';
}
function bracketLiteral() { // quiet: a literal key
  localStorage['gofastr.seen'] = '1';
}
`)
	lintOneFinding(t, LintStorageKeyRaw, dir, "el.dataset.prefKey")
}

func TestLintResponseMountedAfterOK_RepoIsClean(t *testing.T) {
	lintRuntimeRepo(t, "runtime JS mounts fetched text without an .ok check", LintResponseMountedAfterOK)
}

// ── LintAttributePathSegments ──────────────────────────────────────────

const attrPathFixture = `// Reduced from the pre-fix _kilnPost in rpc.js (real API names),
// plus synthetic positives, the fixed spelling, and silent postures.
const _kilnPost = (el, body) => {
  return fetch('/kiln/tool/' + el.getAttribute('data-kiln-tool'), {
    method: 'POST',
    body,
  }).catch(() => {});
};

// Synthetic positives (never in this repo): a src assignment from
// dataset and an XHR open with an attribute variable.
function mountThumb(card) {
  const img = document.createElement('img');
  img.src = '/media/thumb/' + card.dataset.mediaId;
  return img;
}

// Synthetic positive 2: an XHR open with an attribute variable.
function fetchNote(btn) {
  const note = btn.getAttribute('data-note-id');
  const xhr = new XMLHttpRequest();
  xhr.open('GET', '/api/notes/' + note);
  xhr.send();
}

// Fixed spelling (e936f791): quiet — regex gate in the function.
const _kilnPostFixed = (el, body) => {
  const tool = el.getAttribute('data-kiln-tool') || '';
  if (!/^[A-Za-z0-9_-]+$/.test(tool)) return Promise.resolve();
  return fetch('/kiln/tool/' + tool, {
    method: 'POST',
    body,
  }).catch(() => {});
};

// Silent postures: query parameter, encodeURIComponent, SAFE_NAME-style
// gate, allowlist membership gate.
function trackPing(el) {
  fetch('/analytics/ping?src=' + el.getAttribute('data-src'));
}
function safeFetch(el) {
  const slug = el.getAttribute('data-slug');
  if (!/^[a-z0-9-]+$/.test(slug)) return;
  fetch('/wiki/' + slug);
}
const SAFE_NAME = /^[A-Za-z0-9_-]+$/;
function gatedFetch(el) {
  const name = el.getAttribute('data-name');
  if (!SAFE_NAME.test(name)) return;
  fetch('/items/' + name);
}
function manifestFetch(el) {
  const id = el.getAttribute('data-comp');
  const manifest = window.__manifest || {};
  if (!id || !manifest[id] || window.__seen.has(id)) return;
  const s = document.createElement('script');
  s.src = '/__gofastr/widget/' + id + '.js?v=' + manifest[id];
  document.head.appendChild(s);
}
function encodedFetch(el) {
  fetch('/search/' + encodeURIComponent(el.getAttribute('data-q')));
}
`

func TestLintAttributePathSegments_FiresOnPreFixShape(t *testing.T) {
	dir := writeRuntimeFixture(t, "attrpath.js", attrPathFixture)
	lintExpectFindings(t, LintAttributePathSegments, dir, 3, "_kilnPost, mountThumb, fetchNote", "[attr-path-segment]")
}

func TestLintAttributePathSegments_RepoIsClean(t *testing.T) {
	lintRuntimeRepo(t, "runtime JS joins attribute-borne values into URL paths ungated", LintAttributePathSegments)
}

// ── review findings (7-14): named .then handlers, statusText gates,
// template URLs, hoisted guards, long for-in bodies, window.CSS.escape,
// revocable safe identifiers ────────────────────────────────────────────

const namedThenFixture = `// .then continuations passed by bare reference (review finding 7):
// the fetched text is handed to a named function one declaration away,
// so nothing inside the chain span itself carries the mount token.
function mountPanel(el, html) {
  el.innerHTML = html;
}
function refresh(el, src) {
  fetch(src).then(r => r.text()).then(function (t) { mountPanel(el, t); }).catch(() => {});
}
// The handler itself passed by bare reference (function declaration).
function refresh2(el, src) {
  fetch(src).then(r => r.text()).then(bind);
  function bind(t) { mountPanel(el, t); }
}
// Bare reference to a const-arrow declaration.
function refresh3(el, src) {
  fetch(src).then(r => r.text()).then(panel);
  const panel = (t) => { el.insertAdjacentHTML('beforeend', t); };
}
// Control: the inline spelling the lint already catches.
function refreshInline(el, src) {
  fetch(src).then(r => r.text()).then(t => { el.innerHTML = t; });
}
// Silent: a named continuation that never mounts.
function logIt(t) { console.log(t); }
function refreshLog(el, src) {
  fetch(src).then(r => r.text()).then(logIt);
}
// Silent: a named continuation that gates before mounting.
function mountChecked(el, t) {
  if (!t.ok) return;
  el.innerHTML = t.body;
}
function refreshChecked(el, src) {
  fetch(src).then(r => r.json()).then(mountChecked);
}
`

func TestLintResponseMountedAfterOK_NamedThenHandler(t *testing.T) {
	dir := writeRuntimeFixture(t, "named.js", namedThenFixture)
	lintExpectFindings(t, LintResponseMountedAfterOK, dir, 4, "refresh, refresh2, refresh3, refreshInline", "[response-mounted-unchecked]")
}

const statusTextFixture = `// .statusText displayed is not a .status check (review finding 14):
// the gate is a whole-token .ok/.status read in a condition context,
// not the substring ".status" anywhere in the chain.
function load(el, src, note) {
  fetch(src).then(function (r) {
    note.textContent = 'HTTP ' + r.statusText;
    return r.text();
  }).then(function (t) { el.innerHTML = t; });
}
// Control: no status mention at all — fires.
function loadCtl(el, src, note) {
  fetch(src).then(function (r) {
    note.textContent = 'loading';
    return r.text();
  }).then(function (t) { el.innerHTML = t; });
}
// .okButton is not .ok either — token boundary required.
function loadOkButton(el, src, note) {
  fetch(src).then(function (r) {
    note.textContent = r.okButton;
    return r.text();
  }).then(function (t) { el.innerHTML = t; });
}
// Gates that count, all silent: negated .ok, compared .status, .ok in
// an if condition, ternary on .ok.
function loadNeg(el, src) {
  fetch(src).then(r => { if (!r.ok) throw new Error('x'); return r.text(); }).then(t => { el.innerHTML = t; });
}
function loadCmp(el, src) {
  fetch(src).then(r => { if (r.status !== 200) throw new Error('x'); return r.text(); }).then(t => { el.innerHTML = t; });
}
function loadTruthy(el, src) {
  fetch(src).then(r => { if (r.ok) return r.text(); throw new Error('x'); }).then(t => { el.innerHTML = t; });
}
function loadTern(el, src) {
  fetch(src).then(r => r.ok ? r.text() : Promise.reject(new Error('x'))).then(t => { el.innerHTML = t; });
}
`

func TestLintResponseMountedAfterOK_StatusTextIsNotAGate(t *testing.T) {
	dir := writeRuntimeFixture(t, "statustext.js", statusTextFixture)
	lintExpectFindings(t, LintResponseMountedAfterOK, dir, 3, "load, loadCtl, loadOkButton", "[response-mounted-unchecked]")
}

// attrTplFixtureRaw uses ~ for JS backticks; untailed below.
const attrTplFixtureRaw = `// Template-literal URL building (review finding 8): the same
// attribute-borne value joined into the path after a literal chunk
// ending in "/".
const postTpl = (el, body) => {
  return fetch(~/kiln/tool/${el.getAttribute('data-kiln-tool')}~, {
    method: 'POST',
    body,
  }).catch(() => {});
};
// Template via a variable holding the attribute read.
function loadNote(btn) {
  const note = btn.getAttribute('data-note-id');
  fetch(~ /api/notes/${note}~);
}
// Template plus a '+' operand on the same expression.
function mixed(el) {
  const id = el.dataset.rowId;
  fetch(~ /rows/${id}~ + '?full=1');
}
// Silent: the adjacent literal chunk does not end in "/" (query form).
function queryish(el) {
  fetch(~ /find?q=${el.getAttribute('data-q')}~);
}
// Control: the '+' spelling the lint already catches.
const postCat = (el, body) => {
  return fetch('/kiln/tool/' + el.getAttribute('data-kiln-tool'), {
    method: 'POST',
    body,
  }).catch(() => {});
};
`

var attrTplFixture = strings.ReplaceAll(attrTplFixtureRaw, "~", "\x60")

func TestLintAttributePathSegments_TemplateLiterals(t *testing.T) {
	dir := writeRuntimeFixture(t, "tpl.js", attrTplFixture)
	lintExpectFindings(t, LintAttributePathSegments, dir, 4, "postTpl, loadNote, mixed, postCat", "[attr-path-segment]")
}

const registryHoistedFixture = `// Guard hoisted into a compute-once boolean (review finding 9): a
// boolean assigned exactly once from the guard idiom, referenced in the
// condition of the if/ternary that guards the read, counts.
const catalog = {};
const other = {};
function find(name) {
  const known = Object.prototype.hasOwnProperty.call(catalog, name);
  if (!known) return null;
  return catalog[name];
}
function findTern(name) {
  const has = Object.prototype.hasOwnProperty.call(catalog, name);
  return has ? catalog[name] : null;
}
function findInline(name) {
  if (Object.prototype.hasOwnProperty.call(catalog, name)) {
    return catalog[name];
  }
  return null;
}
// The repo's own fixed spelling: guard on the previous line.
function findFixed(name) {
  const entry = Object.prototype.hasOwnProperty.call(catalog, name)
    ? catalog[name]
    : undefined;
  return entry;
}
// A boolean initialized from a guard on a DIFFERENT registry does not
// guard this one, and per-function scoping keeps one function's boolean
// from laundering another's read.
function findMixed(name) {
  const known = Object.prototype.hasOwnProperty.call(other, name);
  if (!known) return null;
  return catalog[name];
}
// Still fires: no guard at all.
function findAny(name) {
  return catalog[name];
}
`

// lintExpectFindings asserts lint fires exactly n findings on dir, each
// carrying prefix (want names the findings in the failure message).
func lintExpectFindings(t *testing.T, lint func(roots ...string) (*Result, error), dir string, n int, want, prefix string) {
	t.Helper()
	res, err := lint(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Violations) != n {
		t.Fatalf("expected exactly %d findings (%s), got %d:\n%s", n, want, len(res.Violations), res.Error())
	}
	for _, v := range res.Violations {
		if !strings.HasPrefix(v.Message, prefix) {
			t.Errorf("finding on a fixed/silent spelling: %s:%d: %s", v.File, v.Line, v.Message)
		}
	}
}

// lintOneFinding asserts lint fires exactly one finding on dir whose
// message contains want.
func lintOneFinding(t *testing.T, lint func(roots ...string) (*Result, error), dir, want string) {
	t.Helper()
	res, err := lint(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Violations) != 1 {
		t.Fatalf("expected 1 finding naming %s, got %d:\n%s", want, len(res.Violations), res.Error())
	}
	if !strings.Contains(res.Violations[0].Message, want) {
		t.Errorf("expected the finding to name %s: %s", want, res.Violations[0].Message)
	}
}

func TestSinkLintsReadADollarPrefixedNameAsAnotherFunction(t *testing.T) {
	const shape = `function a(el, name, id) {
  el.~querySelector('[data-x="' + name + '"]');
  const s = el.getAttribute('data-node');
  el.~closest(s);
  ~fetch('/api/' + id).then((r) => r.text()).then((h) => { el.innerHTML = h; });
  ~fetch('/api/' + el.getAttribute('data-id') + '/x');
  xhr.~open('GET', '/api/' + el.getAttribute('data-id'));
  ~localStorage.setItem(el.dataset.prefKey, '1');
  ~localStorage[el.dataset.prefKey] = '1';
  const v = ~decodeURIComponent(el.dataset.raw);
}
`
	sinks := writeRuntimeFixture(t, "sinks.js", strings.ReplaceAll(shape, "~", ""))
	lookalikes := writeRuntimeFixture(t, "lookalikes.js", strings.ReplaceAll(shape, "~", "$"))
	for _, tc := range []struct {
		lint   func(roots ...string) (*Result, error)
		n      int
		prefix string
	}{
		{LintSelectorInterpolation, 1, "[selector-interpolation]"},
		{LintSelectorBareArgGuarded, 1, "[selector-bare-arg]"},
		{LintResponseMountedAfterOK, 1, "[response-mounted-unchecked]"},
		{LintAttributePathSegments, 2, "[attr-path-segment]"},
		{LintStorageKeyRaw, 2, "[storage-key-raw]"},
		{LintDecodeURIRaw, 1, "[decode-uri-raw]"},
	} {
		lintExpectFindings(t, tc.lint, sinks, tc.n, tc.prefix, tc.prefix)
		lintExpectFindings(t, tc.lint, lookalikes, 0, tc.prefix+" on a $-prefixed name", tc.prefix)
	}
}

func TestRuntimeShapeHelpers(t *testing.T) {
	for op, want := range map[string]string{"<": ">", "<=": ">=", ">": "<", ">=": "<=", "===": "==="} {
		if got := mirrorCmp(op); got != want {
			t.Errorf("mirrorCmp(%q) = %q, want %q", op, got, want)
		}
	}
	for _, tc := range []struct {
		name string
		got  any
		want any
	}{
		{"word inside a longer name", containsWord("rekey = 1; keys", "key"), false},
		{"word at the end", containsWord("a.key", "key"), true},
		{"digits and dots", isNumericDotToken("1.25"), true},
		{"empty numeric token", isNumericDotToken(""), false},
		{"hex is not a dot token", isNumericDotToken("0x1"), false},
		{"upper bound under 300", lowerBoundConjoined("r.status >= 200 && r.status < 300) {", 0, 200), true},
		{"upper bound at 299", lowerBoundConjoined("r.status >= 200 && r.status <= 299;", 0, 200), true},
		{"upper bound too high", lowerBoundConjoined("r.status >= 200 && r.status < 400", 0, 200), false},
		{"bound past the statement", lowerBoundConjoined("r.status >= 200; x && r.status < 300", 0, 200), false},
		{"no conjunction", lowerBoundConjoined("r.status >= 200", 0, 200), false},
		{"lower bound under 200", lowerBoundConjoined("r.status >= 100 && r.status < 300", 0, 100), false},
		{"operator continues the line", closedExprTail("a +\nb", 3), false},
		{"postfix increment closes it", closedExprTail("a++\nb", 3), true},
		{"blank line closes it", closedExprTail("a\n \t\nb", 4), true},
		{"only spaces before", closedExprTail("  \nb", 2), true},
		{"identifier closes it", closedExprTail("a\nb", 1), true},
		{"negated by a bang", gateNegated("if (!re.test(v))", 5, 15), true},
		{"compared to false", gateNegated("if (re.test(v) === false)", 4, 13), true},
		{"compared to true", gateNegated("if (re.test(v) !== true)", 4, 13), true},
		{"equal to true is not negated", gateNegated("if (re.test(v) == true)", 4, 13), false},
		{"compared to something else", gateNegated("if (re.test(v) === other)", 4, 13), false},
		{"quote hides the brace", ifStillOpenAt("a('}'); b", 0, 9), true},
		{"escaped quote in a string", ifStillOpenAt(`a('\'}'); b`, 0, 11), true},
		{"closed before the position", ifStillOpenAt("a(); } b", 0, 8), false},
		{"encoded argument", encodedCallArg("encodeURIComponent( id )"), "id"},
		{"member encode call", encodedCallArg("window.encodeURIComponent(a.b)"), "a.b"},
		{"not an encode call", encodedCallArg("escape(id)"), ""},
		{"unclosed encode call", encodedCallArg("encodeURIComponent(id"), ""},
		{"for-of identifier", strings.Join(forOfBindingNames("item"), ","), "item"},
		{"for-of keyword", strings.Join(forOfBindingNames("await"), ","), ""},
		{"for-of destructuring", strings.Join(forOfBindingNames("[k, v]"), ","), "k,v"},
		{"for-of garbage", strings.Join(forOfBindingNames("a.b"), ","), ""},
		{"stray closer inside a pair", matchDelimForward("(a]b)", 0), 4},
		{"stray opener inside a pair", matchDelimBack("(a[b)", 4), 0},
		{"closer without an opener", matchDelimBack("a)", 1), -1},
		{"escaped backtick in a template", templateEnd("`a\\`b`", 0), 5},
		{"arrow body runs to the end", exprArrowBodyEnd("a + b", 0), 5},
		{"block at the start has no params", strings.Join(paramNames("{", 0), ","), ""},
		{"class body has no params", strings.Join(paramNames("class A {", 8), ","), ""},
		{"unbalanced parameter list", strings.Join(paramNames("a) {", 3), ","), ""},
		{"function parameters", strings.Join(paramNames("function f(a, {b}) {", 19), ","), "a,b"},
		{"arrow with nothing before it", strings.Join(arrowParams("=> {", 1), ","), ""},
		{"keyword before an arrow", strings.Join(arrowParams("return => {", 8), ","), ""},
		{"unbalanced arrow parameters", strings.Join(arrowParams("a) => {", 4), ","), ""},
		{"single arrow parameter", strings.Join(arrowParams("x => {", 3), ","), "x"},
		{"ternary condition from the start", ternaryCondition("a ? b", 2), "a "},
		{"condition from the start", condStart("a.ok", 4), 0},
		{"operand keeps a quoted comma", operandEnd(`'a,b' + c`, 0), 9},
		{"operand ends at its closer", operandEnd("a)", 0), 1},
		{"regex too short", regexGateAnchored("/a"), false},
		{"regex without slashes", regexGateAnchored("x^a$"), false},
		{"multiline flag unanchors", regexGateAnchored("/^a$/m"), false},
		{"control character in a regex", regexGateAnchored("/^a\x01$/"), false},
		{"anchored class regex", regexGateAnchored("/^[a-z]+$/i"), true},
		{"block at the start opens no function", isFunctionOpener("{", 0), false},
		{"unbalanced header opens no function", isFunctionOpener("a) {", 3), false},
		{"arrow before a parenthesised body", isFunctionOpener("x => (a) {", 9), true},
		{"optional chain is followed", chainEnd("f(x)?.then(a).catch(b); c", 3), 21},
		{"spaced optional chain", chainEnd("f(x) ?. then(a)", 3), 14},
		{"property read ends the chain", chainEnd("f(x).ok", 3), 3},
		{"unclosed chained call", chainEnd("f(x).then(a", 3), 3},
		{"unterminated template operands", strings.Join(templateOperands("`a${b}"), ","), "'a',b"},
		{"unclosed branch rejects nothing", branchRejects("{ return"), false},
		{"last statement returns", branchRejects("{ log(); return; }"), true},
		{"return before the last statement", branchRejects("{ return; log() }"), false},
		{"empty right-hand side", rhsSafeForm(""), false},
		{"arrow is not an assignment", topLevelAssignIndex("a => b"), -1},
		{"comparison is not an assignment", topLevelAssignIndex("a <= b"), -1},
		{"assignment after an equality", topLevelAssignIndex("a == b ? c : d = 1"), 15},
	} {
		if tc.got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, tc.got, tc.want)
		}
	}
	if start, end := enclosingFunction("a { b", 4); start != 0 || end != 5 {
		t.Errorf("a plain block is not a function: got [%d,%d), want the whole source", start, end)
	}
	if start, end := enclosingFunction("() => { a", 9); start != 6 || end != 9 {
		t.Errorf("an unclosed arrow body runs to the end: got [%d,%d), want [6,9)", start, end)
	}
	if _, _, ok := branchSpan("if (a)   ", 6); ok {
		t.Error("an if with nothing after its condition has no branch")
	}
}

func TestLintRegistryOwnProps_HoistedGuardBoolean(t *testing.T) {
	lintExpectFindings(t, LintRegistryOwnProps, writeRuntimeFixture(t, "hoisted.js", registryHoistedFixture),
		2, "findMixed, findAny", "[registry-own-prop] catalog[")
}

const longForInFixture = `// A for-in loop whose body far exceeds any fixed byte window (review
// finding 10): the loop span is brace-matched, so the enumeration-key
// read stays bound however long the body grows.
const reg = {};
for (const k in reg) {
  console.log('padding step 0 with a reasonably long line of ordinary code');
  console.log('padding step 1 with a reasonably long line of ordinary code');
  console.log('padding step 2 with a reasonably long line of ordinary code');
  console.log('padding step 3 with a reasonably long line of ordinary code');
  console.log('padding step 4 with a reasonably long line of ordinary code');
  console.log('padding step 5 with a reasonably long line of ordinary code');
  console.log('padding step 6 with a reasonably long line of ordinary code');
  console.log('padding step 7 with a reasonably long line of ordinary code');
  console.log('padding step 8 with a reasonably long line of ordinary code');
  console.log('padding step 9 with a reasonably long line of ordinary code');
  console.log('padding step 10 with a reasonably long line of ordinary code');
  console.log('padding step 11 with a reasonably long line of ordinary code');
  console.log('padding step 12 with a reasonably long line of ordinary code');
  console.log('padding step 13 with a reasonably long line of ordinary code');
  total += reg[k];
}
// The same identifier OUTSIDE the loop: the binding ends at the brace.
after += reg[k];
`

func TestLintRegistryOwnProps_LongForInBody(t *testing.T) {
	dir := writeRuntimeFixture(t, "longforin.js", longForInFixture)
	lintExpectFindings(t, LintRegistryOwnProps, dir, 1, "the read after the loop", "[registry-own-prop] reg[")
}

const selReassignFixture = `// window.CSS.escape (review finding 11): the defensive global
// reference is the same escape.
function viaWindow(id) {
  return document.querySelector('#' + window.CSS.escape(id));
}
// Reassigned literal (review finding 13): kind is initialized from a
// literal but REASSIGNED from an attribute before use — not provably a
// literal at the lookup.
let kind = 'input';
kind = el.dataset.kind;
document.querySelector('[data-kind="' + kind + '"]');
// Same name, different functions: the escape in viaEsc must not launder
// the attribute-borne sel in viaAttr.
function viaEsc(id) {
  const sel = CSS.escape(id);
  return document.querySelector('[data-x="' + sel + '"]');
}
function viaAttr(el) {
  const sel = el.dataset.sel;
  return document.querySelector('[data-x="' + sel + '"]');
}
// Silent postures that must survive: literal constant, literal read
// with no reassignment, for-of over an array of literals.
const IS_OPEN2 = 'data-cui-open';
document.querySelectorAll('[' + IS_OPEN2 + ']');
function viaLit() {
  const tag = 'section';
  return document.querySelector(tag + '[data-live]');
}
for (const ev of ['input', 'change']) {
  document.querySelector('[data-action-type="' + ev + '"]');
}
`

func TestLintSelectorInterpolation_WindowEscapeAndReassignedSafeIdents(t *testing.T) {
	dir := writeRuntimeFixture(t, "reassign.js", selReassignFixture)
	res, err := LintSelectorInterpolation(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Violations) != 2 {
		t.Fatalf("expected exactly 2 findings (the reassigned kind, viaAttr's sel), got %d:\n%s",
			len(res.Violations), res.Error())
	}
	for _, v := range res.Violations {
		if !strings.Contains(v.Message, `"kind"`) && !strings.Contains(v.Message, `"sel"`) {
			t.Errorf("finding on a fixed/silent spelling: %s:%d: %s", v.File, v.Line, v.Message)
		}
	}
}

// ── review 5 findings: revoked escape results, regex delimiters,
// numeric interpolation, string-literal code, inline registry decls,
// attribute indices, the in operator, compound mounts, optional
// chaining, unanchored and late gates, numeric coercion, fragments ──

// selRevTwoFixtureRaw uses ~ for JS backticks; untailed below.
const selRevTwoFixtureRaw = `// An escape result revoked by a later attribute reassignment
// (review 5): the safe set follows assignments, not spellings.
function findTarget(el) {
  let id = CSS.escape('fixed');
  id = el.dataset.target;
  return document.querySelector('[data-target="' + id + '"]');
}
// A regex literal carrying an unbalanced delimiter inside a selector
// call must not truncate the call span (review 5): the closing paren
// of selectorPrefix(/[}]/) is not the closing paren of querySelector.
function viaPrefix(el) {
  return document.querySelector(selectorPrefix(/[}]/) + el.dataset.target);
}
function selectorPrefix(pattern) { return '#'; }
// Arithmetic on a numeric literal cannot carry selector
// metacharacters (review 5): nth-child(index + 1) is quiet.
function rows(list) {
  const found = [];
  for (let index = 0; index < 3; index++) {
    found.push(list.querySelector(~li:nth-child(${index + 1})~));
  }
  return found;
}
`

var selRevTwoFixture = strings.ReplaceAll(selRevTwoFixtureRaw, "~", "\x60")

func TestLintSelectorInterpolation_Review5SpansAndArithmetic(t *testing.T) {
	dir := writeRuntimeFixture(t, "review5sel.js", selRevTwoFixture)
	res, err := LintSelectorInterpolation(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Violations) != 2 {
		t.Fatalf("expected exactly 2 findings (the revoked id, the regex-delim span), got %d:\n%s",
			len(res.Violations), res.Error())
	}
	if !strings.Contains(res.Violations[0].Message, `"id"`) &&
		!strings.Contains(res.Violations[1].Message, `"id"`) {
		t.Errorf("expected one finding on the revoked id: %s", res.Error())
	}
	if !strings.Contains(res.Error(), "selectorPrefix") {
		t.Errorf("expected a finding in the span past the regex delimiter: %s", res.Error())
	}
}

// Code-shaped text inside string literals is prose, not a call (review
// 5): both examples must stay quiet under the selector and attribute
// lints.
const stringCodeFixture = `const selectorExample = ~document.querySelector('[data-target="' + el.dataset.target + '"]')~;
const fetchExample = ~fetch('/kiln/tool/' + el.dataset.tool)~;
console.log(selectorExample, fetchExample);
`

var stringCodeFixtureJS = strings.ReplaceAll(stringCodeFixture, "~", "\x60")

func TestLintSelectorAndAttribute_StringLiteralCodeIsQuiet(t *testing.T) {
	dir := writeRuntimeFixture(t, "stringcode.js", stringCodeFixtureJS)
	sel, err := LintSelectorInterpolation(dir)
	if err != nil {
		t.Fatal(err)
	}
	if sel.HasErrors() {
		t.Errorf("selector lint fired on string-literal prose:\n%s", sel.Error())
	}
	attr, err := LintAttributePathSegments(dir)
	if err != nil {
		t.Fatal(err)
	}
	if attr.HasErrors() {
		t.Errorf("attribute lint fired on string-literal prose:\n%s", attr.Error())
	}
}

const registryReview5Fixture = `// Review 5: declarations mid-line (a one-line function or minified
// source declares its {} registry like any other), attribute-borne
// member indices, and the in operator.
function lookupInline(name){const REGISTRY={};return REGISTRY[name]}
const REGISTRY2 = {};
function lookupMember(el) {
  return REGISTRY2[el.dataset.name];
}
// The in operator walks the prototype chain — it is the bug this lint
// exists for, not a guard against it, so this read reports.
function lookupIn(name) {
  if (name in REGISTRY2) return REGISTRY2[name];
}
// A correctly dominating own-property guard spread over several lines
// by the formatter stays quiet.
function lookupMultiline(name) {
  if (
    Object.prototype.hasOwnProperty.call(
      REGISTRY2,
      name,
    )
  ) {
    return REGISTRY2[name];
  }
}
`

func TestLintRegistryOwnProps_Review5DeclsIndicesAndIn(t *testing.T) {
	lintExpectFindings(t, LintRegistryOwnProps, writeRuntimeFixture(t, "review5reg.js", registryReview5Fixture),
		3, "inline decl, member index, in-guarded read", "[registry-own-prop] REGISTRY")
}

const responseReview5Fixture = `// Review 5: every compound assignment to innerHTML/outerHTML is a
// mount, ?.then is a chain step, and the mount-helper list is
// explicit — swapCase is a string transform, not a mount.
function plusMount(target, src) {
  return fetch(src).then(r => r.text()).then(html => { target.innerHTML += html; });
}
function optionalChain(target, src) {
  return fetch(src)
    ?.then(r => r.text())
    ?.then(html => { target.innerHTML = html; });
}
function loadWord(src) {
  return fetch(src).then(r => r.text()).then(text => swapCase(text));
}
function swapCase(text) {
  return [...text].map(char => char === char.toUpperCase() ? char.toLowerCase() : char.toUpperCase()).join('');
}
// The runtime's own swap helpers (swapPane/swapAtSlot/swapShell) are
// mounts.
function loadSlot(slot, src) {
  return fetch(src).then(r => r.json()).then(d => { swapPane(slot, d.panel); });
}
`

func TestLintResponseMountedAfterOK_Review5MountsAndChains(t *testing.T) {
	dir := writeRuntimeFixture(t, "review5resp.js", responseReview5Fixture)
	lintExpectFindings(t, LintResponseMountedAfterOK, dir, 3, "+=, ?.then, swapPane", "[response-mounted-unchecked]")
}

// attrReview5FixtureRaw uses ~ for JS backticks; untailed below.
const attrReview5FixtureRaw = `// Review 5: bracket dataset reads, unanchored gates, gates after the
// construction, numeric coercion, and fragment hrefs.
function loadTool(el) {
  return fetch(~/kiln/tool/${el.dataset.tool}~);
}
function loadToolBracket(el) {
  return fetch('/kiln/tool/' + el.dataset['tool']);
}
// /./ accepts ../admin — an unanchored gate is no gate.
function loadDot(el) {
  const tool = el.dataset.tool;
  if (/./.test(tool)) {
    return fetch('/kiln/tool/' + tool);
  }
}
// The validating regex runs AFTER the request was built: too late.
function loadLate(el) {
  const tool = el.dataset.tool;
  const request = fetch('/kiln/tool/' + tool);
  if (!/^[A-Za-z0-9_-]+$/.test(tool)) return;
  return request;
}
// Number() output is a number or NaN: never a traversal segment.
function loadItem(el) {
  return fetch('/items/' + Number(el.dataset.itemId));
}
// A '#'-prefixed literal sets a fragment: no request path is built.
function setRoute(link, el) {
  link.href = '#/settings/' + el.dataset.tab;
}
`

var attrReview5Fixture = strings.ReplaceAll(attrReview5FixtureRaw, "~", "\x60")

func TestLintAttributePathSegments_Review5GatesAndSanitizers(t *testing.T) {
	dir := writeRuntimeFixture(t, "review5attr.js", attrReview5Fixture)
	res, err := LintAttributePathSegments(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Violations) != 4 {
		t.Fatalf("expected exactly 4 findings (template, bracket, unanchored gate, late gate), got %d:\n%s",
			len(res.Violations), res.Error())
	}
	for _, v := range res.Violations {
		if !strings.HasPrefix(v.Message, "[attr-path-segment]") {
			t.Errorf("unexpected message: %s", v.Message)
		}
		if strings.Contains(v.Message, "Number(") || strings.Contains(v.Message, "'#/settings/'") {
			t.Errorf("finding on a sanitized or fragment-only use: %s", v.Message)
		}
	}
}

// ── review 6 findings: status truthiness gates, non-dominating path
// gates, partial escape operands, unproven numeric identifiers,
// separator-matching regex escapes, member assignments and parameter
// shadowing in safe-identifier tracking, regex delimiters closing
// function scopes early ─────────────────────────────────────────────

const responseReview6Fixture = `// Review 6: a bare .status truthiness gate passes for 404 and 500,
// and < 400 admits every redirect — only .ok or a comparison that
// requires a 2xx response is a gate. A bound of 399 is the same leak
// in <= clothing, alone, mirrored, or conjoined with a >= 200 lower
// bound.
function mountStatusTruthy(target, src) {
  return fetch(src).then(r => { if (r.status) return r.text(); }).then(html => { target.innerHTML = html; });
}
function mountStatusWeakLt400(target, src) {
  return fetch(src).then(r => { if (r.status < 400) return r.text(); }).then(html => { target.innerHTML = html; });
}
function mountStatusLe399(target, src) {
  return fetch(src).then(r => { if (r.status <= 399) return r.text(); }).then(html => { target.innerHTML = html; });
}
function mountStatusMirror399(target, src) {
  return fetch(src).then(r => { if (399 >= r.status) return r.text(); }).then(html => { target.innerHTML = html; });
}
function mountStatusWeakRangeLt400(target, src) {
  return fetch(src).then(r => { if (r.status >= 200 && r.status < 400) return r.text(); }).then(html => { target.innerHTML = html; });
}
function mountStatusWeakRangeLe399(target, src) {
  return fetch(src).then(r => { if (r.status >= 200 && r.status <= 399) return r.text(); }).then(html => { target.innerHTML = html; });
}
// Valid gates stay quiet: .ok truthiness (negated or not) and 2xx-only
// status comparisons.
function mountOkChecked(target, src) {
  return fetch(src).then(r => { if (r.ok) return r.text(); }).then(html => { target.innerHTML = html; });
}
function mountStatusEq200(target, src) {
  return fetch(src).then(r => { if (r.status === 200) return r.text(); }).then(html => { target.innerHTML = html; });
}
function mountStatusLt300(target, src) {
  return fetch(src).then(r => { if (r.status < 300) return r.text(); }).then(html => { target.innerHTML = html; });
}
function mountStatus2xxRange(target, src) {
  return fetch(src).then(r => { if (r.status >= 200 && r.status < 300) return r.text(); }).then(html => { target.innerHTML = html; });
}
`

func TestLintResponseMountedAfterOK_Review6StatusGates(t *testing.T) {
	dir := writeRuntimeFixture(t, "review6resp.js", responseReview6Fixture)
	lintExpectFindings(t, LintResponseMountedAfterOK, dir, 6, "truthiness, < 400, <= 399, mirrored 399 >=, range < 400, range <= 399", "[response-mounted-unchecked]")
}

const attrReview6Fixture = `// Review 6: a matching validation in an unrelated earlier branch
// constrains nothing — the branch can be skipped and the URL still
// built — and a gate branch that does not reject (return/throw) only
// sets a flag.
function loadUnrelatedBranch(el, other) {
  const tool = el.getAttribute('data-tool');
  if (other) {
    if (!/^[A-Za-z0-9_-]+$/.test(tool)) { skipTool(tool); }
  }
  return fetch('/kiln/tool/' + tool);
}
function skipTool(t) {}
function loadFlagOnly(el) {
  const tool = el.getAttribute('data-tool');
  if (/^[A-Za-z0-9_-]+$/.test(tool)) { flagTool(); }
  return fetch('/kiln/tool/' + tool);
}
function flagTool() {}
// Dominating gates stay quiet: reject on failure, or enclose the
// construction in the branch where the gate held.
function loadRejectReturn(el) {
  const tool = el.getAttribute('data-tool');
  if (!/^[A-Za-z0-9_-]+$/.test(tool)) return;
  return fetch('/kiln/tool/' + tool);
}
function loadRejectThrow(el) {
  const tool = el.getAttribute('data-tool');
  if (!/^[A-Za-z0-9_-]+$/.test(tool)) throw new Error('bad tool');
  return fetch('/kiln/tool/' + tool);
}
function loadEnclosingBranch(el) {
  const tool = el.getAttribute('data-tool');
  if (/^[A-Za-z0-9_-]+$/.test(tool)) {
    return fetch('/kiln/tool/' + tool);
  }
}
`

func TestLintAttributePathSegments_Review6GateDominance(t *testing.T) {
	dir := writeRuntimeFixture(t, "review6attr.js", attrReview6Fixture)
	res, err := LintAttributePathSegments(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Violations) != 2 {
		t.Fatalf("expected exactly 2 findings (unrelated branch, flag-only gate), got %d:\n%s",
			len(res.Violations), res.Error())
	}
}

const selReview6FixtureRaw = `// Review 6: an escape call with a trailing || or ?: operand still
// carries the raw attribute value whenever the escape result is falsy
// (the empty string) — the operand must be the WHOLE escape call.
function escapeOrTrailing(el) {
  return document.querySelector('[data-or="' + CSS.escape(el.dataset.v) || el.dataset.v + '"]');
}
function escapeTernaryTrailing(el) {
  return document.querySelector('[data-q="' + CSS.escape(el.dataset.q) ? 'x' : el.dataset.q + '"]');
}
`

var selReview6Fixture = strings.ReplaceAll(selReview6FixtureRaw, "~", "\x60")

func TestLintSelectorInterpolation_Review6PartialEscapeOperands(t *testing.T) {
	dir := writeRuntimeFixture(t, "review6sel.js", selReview6Fixture)
	res, err := LintSelectorInterpolation(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Violations) != 2 {
		t.Fatalf("expected exactly 2 findings (trailing ||, trailing ?:), got %d:\n%s",
			len(res.Violations), res.Error())
	}
}

// numericReview6FixtureRaw uses ~ for JS backticks; untailed below.
const numericReview6FixtureRaw = `// Review 6: an identifier plus a number is numeric arithmetic only
// when the identifier is PROVEN numeric — from a DOM attribute it is a
// string, and idx + 1 is string concatenation into an nth-child.
function rowFromAttr(el) {
  const idx = el.dataset.rowIndex;
  return document.querySelector(~ul li:nth-child(${idx + 1})~);
}
function rowRevoked(el) {
  let n = 0;
  n = el.dataset.rowIndex;
  return document.querySelector(~ul li:nth-child(${n + 1})~);
}
// Proven numeric: a numeric-literal init and a for-loop counter stay
// quiet.
function rowFromCounter(list) {
  const found = [];
  for (let i = 0; i < 10; i++) {
    found.push(list.querySelector(~li:nth-child(${i + 1})~));
  }
  return found;
}
function rowFromInit() {
  const base = 3;
  return document.querySelector(~li:nth-child(${base + 1})~);
}
`

var numericReview6Fixture = strings.ReplaceAll(numericReview6FixtureRaw, "~", "\x60")

func TestLintSelectorInterpolation_Review6NumericIdentifiersMustBeProven(t *testing.T) {
	dir := writeRuntimeFixture(t, "review6num.js", numericReview6Fixture)
	res, err := LintSelectorInterpolation(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Violations) != 2 {
		t.Fatalf("expected exactly 2 findings (attribute-borne idx, revoked n), got %d:\n%s",
			len(res.Violations), res.Error())
	}
}

const regexEscapeReview6Fixture = `// Review 6: \x2f, \u002f, \/ and \\ in a "name-safe" gate match a
// path separator or an arbitrary character — the gate accepts foo/bar.
// The m flag is the same leak by other means: ^ and $ go line-bound,
// so "ok\n../admin" passes the gate.
function loadHexSlash(el) {
  const tool = el.getAttribute('data-tool');
  if (/^[A-Za-z0-9_\x2f-]+$/.test(tool)) {
    return fetch('/kiln/tool/' + tool);
  }
}
function loadUniSlash(el) {
  const tool = el.getAttribute('data-tool');
  if (/^[A-Za-z0-9_\u002f-]+$/.test(tool)) {
    return fetch('/kiln/tool/' + tool);
  }
}
function loadEscSlash(el) {
  const tool = el.getAttribute('data-tool');
  if (/^[A-Za-z0-9_\/]+$/.test(tool)) {
    return fetch('/kiln/tool/' + tool);
  }
}
function loadBackslash(el) {
  const tool = el.getAttribute('data-tool');
  if (/^[A-Za-z0-9\\-]+$/.test(tool)) {
    return fetch('/kiln/tool/' + tool);
  }
}
function loadMultiline(el) {
  const tool = el.getAttribute('data-tool');
  if (/^[A-Za-z0-9_-]+$/m.test(tool)) {
    return fetch('/kiln/tool/' + tool);
  }
}
`

func TestLintAttributePathSegments_Review6SeparatorMatchingEscapes(t *testing.T) {
	dir := writeRuntimeFixture(t, "review6re.js", regexEscapeReview6Fixture)
	res, err := LintAttributePathSegments(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Violations) != 5 {
		t.Fatalf("expected exactly 5 findings (\\x2f, \\u002f, \\/, \\\\, m flag), got %d:\n%s",
			len(res.Violations), res.Error())
	}
}

const safeIdentReview6Fixture = `// Review 6: a member assignment is not an identifier assignment, and
// a function parameter shadows a file-scope safe name inside that
// function. memberOnly's bare id sits in a scope that binds no id and
// precedes the const, so it fires today; were holder.id = 'fixed'
// recorded as a file-scope safe event (the guard this pins), it would
// launder that use instead.
const holder = {};
holder.id = 'fixed';
function memberOnly() {
  return document.querySelector('[data-member="' + id + '"]');
}
function usePlain(id) {
  return document.querySelector('[data-plain="' + id + '"]');
}
const id = 'fixed';
function useParam(id) {
  return document.querySelector('[data-param="' + id + '"]');
}
// The file-scope safe name still covers unshadowed uses, and a local
// literal init still counts.
function usesGlobal() {
  return document.querySelector('[data-global="' + id + '"]');
}
function localLiteral() {
  const kind = 'note';
  return document.querySelector('[data-kind="' + kind + '"]');
}
`

func TestLintSelectorInterpolation_Review6MemberAssignAndParamShadowing(t *testing.T) {
	dir := writeRuntimeFixture(t, "review6safe.js", safeIdentReview6Fixture)
	res, err := LintSelectorInterpolation(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Violations) != 3 {
		t.Fatalf("expected exactly 3 findings (unbound id before the const, plain parameter id, shadowed parameter id), got %d:\n%s",
			len(res.Violations), res.Error())
	}
}

const regexScopeReview6Fixture = `// Review 6: a '}' inside a regex literal must not close the function
// scope — after /[}]/, a parameter named like a file-scope safe
// identifier still shadows it.
const id = 'fixed';
function afterRegex(id) {
  const open = /[}]/;
  return document.querySelector('[data-after="' + id + '"]');
}
function plainAfterRegex() {
  const open = /[}]/;
  return document.querySelector('[data-plain2="' + id + '"]');
}
`

func TestLintSelectorInterpolation_Review6RegexLiteralMustNotCloseScopes(t *testing.T) {
	dir := writeRuntimeFixture(t, "review6scope.js", regexScopeReview6Fixture)
	res, err := LintSelectorInterpolation(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Violations) != 1 {
		t.Fatalf("expected exactly 1 finding (the shadowed parameter after the regex), got %d:\n%s",
			len(res.Violations), res.Error())
	}
	if !strings.Contains(res.Violations[0].Message, `"id"`) {
		t.Errorf("expected the finding on the shadowed id: %s", res.Error())
	}
}

// ── round-3 lints: bare attribute-borne selector arg, cookie concat,
// module URL shape ─────────────────────────────────────────────────────
//
// The three fixtures below reduce from the LIVE pre-fix tree (the
// 2026-09-03 round-3 red tests pinned the sites; the fixes are still
// pending), so each Fires test doubles as the vacuity control: it
// fails the moment a lint stops recognizing its pre-fix spelling.

const bareArgFixture = `// Reduced from the live pre-fix sites the round-3 red tests pinned
// (real attribute names kept): copy.js, widgethelpers.js (fill-input
// and wireCount), shortcut.js.
(function () {
  'use strict';

  // copy.js, pre-fix: data-cui-copy-text-from is a selector by design.
  document.addEventListener('click', function (e) {
    const btn = e.target && e.target.closest && e.target.closest('[data-cui-copy-text-from]');
    if (!btn) return;
    const sel = btn.getAttribute('data-cui-copy-text-from');
    if (!sel) return;
    const target = document.querySelector(sel); // FIRES: sel
    if (!target) return;
    e.preventDefault();
  });

  // widgethelpers.js fill-input, pre-fix: two lookups on one line.
  document.addEventListener('click', function (e) {
    const btn = e.target.closest && e.target.closest('[data-cui-fill-input]');
    if (!btn) return;
    const sel = btn.getAttribute('data-cui-fill-input');
    const widget = btn.closest('[data-cui-widget]');
    const target = sel && ((widget && widget.querySelector(sel)) || document.querySelector(sel)); // FIRES x2: sel
    if (!target) return;
    e.preventDefault();
  });

  // widgethelpers.js wireCount, pre-fix.
  function wireCount(el) {
    const sel = el.getAttribute('data-cui-charcount-source');
    const src = sel && document.querySelector(sel); // FIRES: sel
    if (!src) return;
    src.addEventListener('input', function () { el.textContent = src.value.length; });
  }

  // shortcut.js resolveTarget, pre-fix: two lookups on one line.
  function resolveTarget(el) {
    const sel = el.getAttribute('data-cui-shortcut-target');
    if (sel) {
      const t = el.querySelector(sel) || document.querySelector(sel); // FIRES x2: sel
      if (t) return t;
    }
    return el;
  }

  // Fixed spelling (the red tests' fix direction): try/catch around
  // the lookup, the containment copy.js's own fireToast practices
  // around JSON.parse. Quiet.
  function resolveTargetFixed(el) {
    const sel = el.getAttribute('data-cui-shortcut-target');
    if (sel) {
      try {
        const t = el.querySelector(sel) || document.querySelector(sel);
        if (t) return t;
      } catch (_) { /* malformed selector: degrade to a no-op */ }
    }
    return el;
  }

  // Silent postures. rpc.js's scroll-to lookup: attribute-borne but
  // inside the main try, so the throw is contained.
  function scrollAfter(r) {
    try {
      const scrollSel = r.node.getAttribute('data-cui-rpc-scroll-to');
      if (scrollSel) {
        const target = document.querySelector(scrollSel); // quiet: in try
        if (target) target.scrollIntoView();
      }
    } catch (_) { /* the whole success path sits in the dispatch try */ }
  }
  // menu.js / animate.js style: the deciding assignment is one string
  // literal, not an attribute read.
  const ITEM = '[role="menuitem"]';
  const TRIGGER_WRAP = '[data-cui-menu-trigger]';
  function menuRows(panel) {
    return Array.from(panel.querySelectorAll(ITEM)).filter(function (n) {
      return n.closest(TRIGGER_WRAP);
    });
  }
  // rangeslider style: the deciding assignment is an escape call, so
  // the bare argument provably holds an escaped value.
  function pairFor(id) {
    const sel = CSS.escape(id);
    return document.querySelector(sel); // quiet: escape result
  }
  // dropdown.js style: a literal concatenation, no attribute read.
  const IS_OPEN = 'data-cui-dropdown-open';
  const openSel = '[data-cui-dropdown-wrap][' + IS_OPEN + ']';
  document.querySelectorAll(openSel); // quiet: literal-built constant
  // kernel.js style: a selector PARAMETER; provenance is invisible.
  function updateText(selector, text) {
    const el = document.querySelector(selector); // quiet: parameter
    if (el) el.textContent = text;
  }
  // sse.js style: composite argument with CSS.escape — lint 1's shape.
  function islandEl(island) {
    return document.querySelector('[data-island="' + CSS.escape(String(island)) + '"]'); // quiet
  }
  // Provenance follows the LAST assignment: an escape init revoked by
  // an attribute reassignment reports again.
  function revoked(el) {
    let sel = CSS.escape('fixed');
    sel = el.dataset.target;
    return document.querySelector(sel); // FIRES: sel
  }
  // And the reverse of revoked: an attribute init rehabilitated by a
  // literal reassignment before the use. Quiet — the LAST assignment
  // decides.
  function rehabilitated(el) {
    let sel = el.dataset.target;
    sel = 'fixed-selector';
    return document.querySelector(sel); // quiet: latest assignment is a literal
  }

  // Synthetic positive (never in this repo): different domain, same shape.
  function glossaryPick(card) {
    const sel = card.getAttribute('data-gloss-pick');
    return document.querySelector(sel); // FIRES: sel
  }

  window.__probe = { wireCount: wireCount, resolveTarget: resolveTarget, resolveTargetFixed: resolveTargetFixed,
    scrollAfter: scrollAfter, menuRows: menuRows, pairFor: pairFor, updateText: updateText, islandEl: islandEl,
    revoked: revoked, glossaryPick: glossaryPick };
})();
`

func TestBareAttrSelectorFiresOnPreFixSites(t *testing.T) {
	dir := writeRuntimeFixture(t, "barearg.js", bareArgFixture)
	res, err := LintSelectorBareArgGuarded(dir)
	if err != nil {
		t.Fatal(err)
	}
	// Eight findings: copy (sel), fill-input (sel x2), wireCount (sel),
	// resolveTarget (sel x2), the revoked sel, glossaryPick (sel).
	if len(res.Violations) != 8 {
		t.Fatalf("expected 8 findings, got %d:\n%s", len(res.Violations), res.Error())
	}
	for _, v := range res.Violations {
		if !strings.HasPrefix(v.Message, "[selector-bare-arg]") {
			t.Errorf("unexpected message: %s", v.Message)
		}
		if !strings.Contains(v.Message, `"sel"`) {
			t.Errorf("finding on a fixed/silent spelling: %s:%d: %s", v.File, v.Line, v.Message)
		}
	}
	// The vacuity half: the pre-fix spellings must all be in the
	// result — copy, fill-input, wireCount, resolveTarget, and the
	// revoked reassignment, one line each.
	for _, line := range []int{13, 24, 32, 41, 105} {
		found := false
		for _, v := range res.Violations {
			if v.Line == line {
				found = true
			}
		}
		if !found {
			t.Errorf("expected a finding on fixture line %d (full result:\n%s)", line, res.Error())
		}
	}
}

func TestBareAttrSelectorShapeOnlyPositive(t *testing.T) {
	// Never-existed names in a never-existed module: same shape, fires.
	dir := writeRuntimeFixture(t, "glyphpick.js", `(function () {
  function pick(g) {
    const s = g.owner.getAttribute('data-glyph-node');
    return s && g.owner.closest(s);
  }
  window.__glyph = { pick: pick };
})();
`)
	res, err := LintSelectorBareArgGuarded(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Violations) != 1 {
		t.Fatalf("expected exactly 1 finding, got %d:\n%s", len(res.Violations), res.Error())
	}
	if !strings.Contains(res.Violations[0].Message, `"s"`) {
		t.Errorf("expected the finding on s: %s", res.Violations[0].Message)
	}
}

const cookieFixture = `// Reduced from the live pre-fix recordDismiss in src/banner.js
// (real attribute and prefix names kept), plus the fixed spelling,
// silent postures, and synthetic positives.
const STORAGE_PREFIX = 'gofastr.banner-dismiss.';

function recordDismiss(id) { // banner.js, pre-fix: FIRES on id
  try { localStorage.setItem(STORAGE_PREFIX + id, '1'); }
  catch (_) { /* best-effort */ }
  try {
    document.cookie = STORAGE_PREFIX + id + '=1; path=/; max-age=31536000; SameSite=Lax';
  } catch (_) { /* best-effort */ }
}

// Fixed spelling (the red test's fix direction): quiet.
function recordDismissFixed(id) {
  document.cookie = STORAGE_PREFIX + encodeURIComponent(id) + '=1; path=/; max-age=31536000; SameSite=Lax';
}

// Silent postures: all-literal write; literal-built const prefix;
// numeric literal; a cookie READ (kernel.js's session match).
document.cookie = 'gofastr.seen=1; path=/; SameSite=Lax';
const THEME_PREFIX = 'gofastr.theme.';
document.cookie = THEME_PREFIX + 'light; path=/';
document.cookie = 'gofastr.count=0';
const sessionCookie = document.cookie.match(/gofastr-session=([^;]+)/);
if (document.cookie === 'x') {}

// Synthetic positives (never in this repo): compound write from a
// parameter, dataset-sourced name, and a template write.
function bumpCounter(name) {
  document.cookie += name + '=1';
}
function dismissViaDataset(el) {
  document.cookie = STORAGE_PREFIX + el.dataset.bannerId + '=1; path=/';
}
function tplDismiss(id) {
  document.cookie = STORAGE_PREFIX + id + '=1; Max-Age=31536000';
}

window.__probe = { recordDismiss: recordDismiss, recordDismissFixed: recordDismissFixed,
  bumpCounter: bumpCounter, dismissViaDataset: dismissViaDataset, tplDismiss: tplDismiss, sessionCookie: sessionCookie };
`

func TestCookieConcatFiresOnRawOperand(t *testing.T) {
	dir := writeRuntimeFixture(t, "cookie.js", cookieFixture)
	res, err := LintCookieConcat(dir)
	if err != nil {
		t.Fatal(err)
	}
	// recordDismiss (id), bumpCounter (name), dismissViaDataset
	// (el.dataset.bannerId), tplDismiss (id).
	if len(res.Violations) != 4 {
		t.Fatalf("expected 4 findings, got %d:\n%s", len(res.Violations), res.Error())
	}
	for _, v := range res.Violations {
		if !strings.HasPrefix(v.Message, "[cookie-concat]") {
			t.Errorf("unexpected message: %s", v.Message)
		}
		if strings.Contains(v.Message, "STORAGE_PREFIX") || strings.Contains(v.Message, "THEME_PREFIX") {
			t.Errorf("finding on a provably-literal operand: %s", v.Message)
		}
	}
	for _, op := range []string{`"id"`, `"name"`, `"el.dataset.bannerId"`} {
		if !strings.Contains(res.Error(), op) {
			t.Errorf("expected a finding on operand %s (full result:\n%s)", op, res.Error())
		}
	}
}

// cookieTplFixtureRaw uses ~ for JS backticks; untailed below.
const cookieTplFixtureRaw = `// The template spelling of the raw cookie write.
const P = 'gofastr.banner-dismiss.';
function tplDismiss(id) {
  document.cookie = ~${P}${id}=1; path=/~;
}
// Fixed: encoded interpolation body. Quiet.
function tplDismissFixed(id) {
  document.cookie = ~${P}${encodeURIComponent(id)}=1; path=/~;
}
`

var cookieTplFixture = strings.ReplaceAll(cookieTplFixtureRaw, "~", "\x60")

func TestCookieConcatTemplateWrites(t *testing.T) {
	dir := writeRuntimeFixture(t, "cookietpl.js", cookieTplFixture)
	lintOneFinding(t, LintCookieConcat, dir, `"id"`)
}

// moduleURLFixtureRaw uses ~ for JS backticks; untailed below.
const moduleURLFixtureRaw = `// Reduced from the live pre-fix scan in src/actionloader.js (real
// route and attribute names kept) and the repo's own gated loader,
// loadModule in frag/boot.js.
const loaded = new Set();

const scan = (root) => { // actionloader.js, pre-fix: FIRES on id
  const manifest = window.__gofastr_actions;
  for (const el of root.querySelectorAll('[data-component],[data-widget]')) {
    const id = el.getAttribute('data-component') || el.getAttribute('data-widget');
    if (!id || !manifest[id] || loaded.has(id)) continue;
    const s = document.createElement('script');
    s.src = '/__gofastr/widget/' + id + '.js?v=' + manifest[id];
    document.head.appendChild(s);
  }
};

// loadModule (frag/boot.js), the parity bar: the regex gate on name
// dominates the build, and the src site assigns a bare variable.
// Quiet.
function loadModule(name) {
  return new Promise((resolve, reject) => {
    if (!/^[\w-]+$/.test(name)) return reject(new Error('module failed'));
    const url = '/__gofastr/runtime/' + name + '.js';
    const s = document.createElement('script');
    s.src = url;
    s.onload = () => resolve();
    document.head.appendChild(s);
  });
}

// Fixed spelling (the red test's fix direction): reject ids failing
// the shape before building the src (dots are legitimate in component
// ids). Quiet.
const scanFixed = (root) => {
  const manifest = window.__gofastr_actions;
  for (const el of root.querySelectorAll('[data-component],[data-widget]')) {
    const id = el.getAttribute('data-component') || el.getAttribute('data-widget');
    if (!id || !/^[\w.-]+$/.test(id) || !manifest[id]) continue;
    const s = document.createElement('script');
    s.src = '/__gofastr/widget/' + id + '.js';
    document.head.appendChild(s);
  }
};

// Silent postures: boot.js's data-behavior site (a bare attribute
// read, no build — its full-URL regex gate is pinned by the module-src
// probes); a literal-only src; an encoded operand; a named-constant
// gate; a data: URL from a call result.
function hydrate(el) {
  const scriptSrc = el.getAttribute('data-behavior');
  if (scriptSrc && /^\/__gofastr\/widget\/[A-Za-z0-9_-]+\.js$/.test(scriptSrc)) {
    const script = document.createElement('script');
    script.src = scriptSrc;
    document.head.appendChild(script);
  }
}
document.createElement('script').src = '/static/known.js';
function encModule(el) {
  const id = el.getAttribute('data-component');
  const s = document.createElement('script');
  s.src = '/mods/' + encodeURIComponent(id) + '.js';
  document.head.appendChild(s);
}
const MODULE_NAME = /^[A-Za-z0-9.-]+$/;
function gatedNamed(id) {
  if (!MODULE_NAME.test(id)) return;
  const s = document.createElement('script');
  s.src = '/mods/' + id + '.js';
  document.head.appendChild(s);
}
function preload(a) {
  const u = srcOf(a);
  const img = new Image();
  img.src = u;
}
function srcOf(anchor) { return anchor.getAttribute('data-src') || ''; }

// Synthetic positives (never in this repo): a dataset-sourced template
// build and an unproven import() argument.
function tplModule(el) {
  const id = el.dataset.component;
  const s = document.createElement('script');
  s.src = ~/__gofastr/widget/${id}.js~;
  document.head.appendChild(s);
}
function loadGlyph(id) {
  return import('/glyph/' + id + '.js');
}

window.__probe = { scan: scan, loadModule: loadModule, scanFixed: scanFixed, hydrate: hydrate,
  encModule: encModule, gatedNamed: gatedNamed, preload: preload, tplModule: tplModule, loadGlyph: loadGlyph };
`

var moduleURLFixture = strings.ReplaceAll(moduleURLFixtureRaw, "~", "\x60")

func TestModuleURLShapeFiresUngatedId(t *testing.T) {
	dir := writeRuntimeFixture(t, "modurl.js", moduleURLFixture)
	res, err := LintModuleURLShape(dir)
	if err != nil {
		t.Fatal(err)
	}
	// scan (id), tplModule (id), loadGlyph (id). The gated loadModule,
	// scanFixed, hydrate, encModule and named-constant spellings stay
	// quiet.
	if len(res.Violations) != 3 {
		t.Fatalf("expected 3 findings, got %d:\n%s", len(res.Violations), res.Error())
	}
	for _, v := range res.Violations {
		if !strings.HasPrefix(v.Message, "[module-url-shape]") {
			t.Errorf("unexpected message: %s", v.Message)
		}
		if !strings.Contains(v.Message, `"id"`) {
			t.Errorf("finding on a gated or out-of-scope spelling: %s:%d: %s", v.File, v.Line, v.Message)
		}
	}
}

func TestModuleURLShapeGateBreakTurnsRed(t *testing.T) {
	// The dominance posture, pinned from the other side: without the
	// gate line, the same loadModule build reports. Breaking the gate
	// recognition in the lint shows up here as the fixed-spelling test
	// above going red; this test pins that the SITE is reachable at
	// all, so a silent gate recognizer cannot hide behind an
	// unreachable fixture.
	dir := writeRuntimeFixture(t, "modurl2.js", `function loadModule(name) {
  return new Promise((resolve, reject) => {
    const url = '/__gofastr/runtime/' + name + '.js';
    const s = document.createElement('script');
    s.src = url;
    s.onload = () => resolve();
    document.head.appendChild(s);
  });
}
`)
	res, err := LintModuleURLShape(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Violations) != 1 {
		t.Fatalf("expected 1 finding without the gate, got %d:\n%s", len(res.Violations), res.Error())
	}
}

const storageKeyFixtureRaw = `// Reduced from the live pre-fix src/sidebar.js (real attribute and
// function names kept) plus the repo's own fixed spelling, banner.js's
// dismissKey.
const SIDEBAR_PREFIX = 'gofastr.sidebar.';
const DISMISS_PREFIX = 'gofastr.banner-dismiss.';

const setCollapsed = (root, collapsed, persist) => { // sidebar.js, pre-fix: FIRES on key
  if (!persist) return;
  const key = root.getAttribute('data-cui-sidebar-storage');
  if (!key) return;
  try { localStorage.setItem(key, collapsed ? 'true' : 'false'); } catch (_) {}
};
const setup = (root) => { // sidebar.js, pre-fix: FIRES on key
  const key = root.getAttribute('data-cui-sidebar-storage');
  let collapsed = false;
  if (key) {
    try { collapsed = localStorage.getItem(key) === 'true'; } catch (_) {}
  }
  setCollapsed(root, collapsed, false);
};

// Fixed spelling (the red test's fix direction): namespace AND encode,
// spelled at the sink. Quiet — the read side too.
const setupFixed = (root) => {
  const key = root.getAttribute('data-cui-sidebar-storage');
  let collapsed = false;
  if (key) {
    try { collapsed = localStorage.getItem(SIDEBAR_PREFIX + encodeURIComponent(key)) === 'true'; } catch (_) {}
    try { localStorage.setItem(SIDEBAR_PREFIX + encodeURIComponent(key), collapsed ? 'true' : 'false'); } catch (_) {}
  }
};

// Encoded but NOT namespaced: still fires. encodeURIComponent leaves
// dots and hyphens alone, so the probe's 'gofastr.planted-by-attr'
// survives encoding verbatim — the prefix is load-bearing.
function paneState(pane) {
  const k = pane.dataset.cuiPaneKey;
  sessionStorage.setItem(encodeURIComponent(k), '1');
}

// Synthetic positives (never in this repo): a dataset-borne template
// key with a literal chunk (the chunk does not save it — the value is
// still unwrapped), a getAttribute-borne cookie key, and an inline
// dataset read as the whole key.
function saveChord(el) {
  const chordKey = el.dataset.chordSlot;
  sessionStorage.setItem(~chord:${chordKey}~, 'on');
}
function stampCard(card) {
  const stampId = card.getAttribute('data-cui-stamp-id');
  document.cookie = 'app.stamp.' + stampId + '=1; path=/';
}
function quickTag(el) {
  localStorage.setItem(el.dataset.tagId, '1');
}

// Silent postures: banner.js's actual shape — the key arrives through a
// helper call at the sink, provenance is a parameter there; literal and
// provably-literal keys; a non-fui attribute; parameter provenance; a
// cookie READ.
function isDismissedLocal(id) {
  try { return localStorage.getItem(dismissKeyLocal(id)) === '1'; } catch (_) { return false; }
}
function dismissKeyLocal(id) { return DISMISS_PREFIX + encodeURIComponent(id); }
localStorage.setItem('gofastr.colorScheme', 'dark');
const SCROLL_KEY = 'gofastr:scroll';
sessionStorage.setItem(SCROLL_KEY, JSON.stringify({}));
document.cookie = 'gofastr.seen=1; path=/';
function anchorNote(a) {
  const name = a.getAttribute('name');
  localStorage.setItem(name, '1');
}
function storePref(pref) { localStorage.setItem(pref, '1'); }
const session = document.cookie.match(/gofastr-session=([^;]+)/);

window.__probe = { setCollapsed: setCollapsed, setup: setup, setupFixed: setupFixed,
  paneState: paneState, saveChord: saveChord, stampCard: stampCard, quickTag: quickTag,
  isDismissedLocal: isDismissedLocal, dismissKeyLocal: dismissKeyLocal,
  anchorNote: anchorNote, storePref: storePref, session: session };
`

var storageKeyFixture = strings.ReplaceAll(storageKeyFixtureRaw, "~", "\x60")

func TestStorageKeyRawFiresOnAttrKey(t *testing.T) {
	dir := writeRuntimeFixture(t, "storagekey.js", storageKeyFixture)
	res, err := LintStorageKeyRaw(dir)
	if err != nil {
		t.Fatal(err)
	}
	// setCollapsed (key), setup (key), paneState (k, encoded but
	// unnamed), saveChord (chordKey), stampCard (stampId),
	// quickTag (el.dataset.tagId).
	if len(res.Violations) != 6 {
		t.Fatalf("expected 6 findings, got %d:\n%s", len(res.Violations), res.Error())
	}
	for _, v := range res.Violations {
		if !strings.HasPrefix(v.Message, "[storage-key-raw]") {
			t.Errorf("unexpected message: %s", v.Message)
		}
	}
	for _, op := range []string{`"key"`, `"k"`, `"chordKey"`, `"stampId"`, `"el.dataset.tagId"`} {
		if !strings.Contains(res.Error(), op) {
			t.Errorf("expected a finding on operand %s (full result:\n%s)", op, res.Error())
		}
	}
	if !strings.Contains(res.Violations[2].Message, "names no namespace") {
		t.Errorf("paneState's finding must name the missing prefix: %s", res.Violations[2].Message)
	}
}

// ── LintDecodeURIRaw ───────────────────────────────────────────────────

// decodeFixtureRaw uses ~ for JS backticks (untailed below). Reduced
// from the live pre-fix tree (2026-09-06/07 round-5): the
// [data-cui-open] eager delegator (frag/widgets-boot.js and its
// widgets-boot-static twin) and src/lightbox.js srcOf/parseDeeplink,
// where parseDeeplink's parameter receives the attribute read from
// step()'s call one call-site away.
const decodeFixtureRaw = `(() => {
  'use strict';

  function installDelegators() { // frag/widgets-boot.js, pre-fix
    document.addEventListener('click', (e) => {
      const btn = e.target.closest('[data-cui-open]');
      if (!btn) return;
      e.preventDefault();
      const raw = btn.getAttribute('data-cui-deeplink') || '';
      const overrides = {};
      for (const pair of raw.split('&')) {
        if (!pair) continue;
        const eq = pair.indexOf('=');
        if (eq < 0) continue;
        overrides[decodeURIComponent(pair.slice(0, eq))] =
          decodeURIComponent(pair.slice(eq + 1));
      }
    });
  }

  function srcOf(anchor) { // src/lightbox.js, pre-fix
    const dl = anchor.getAttribute('data-cui-deeplink') || '';
    for (const pair of dl.split('&')) {
      const eq = pair.indexOf('=');
      if (eq < 0) continue;
      const k = decodeURIComponent(pair.slice(0, eq));
      if (k === 'src') return decodeURIComponent(pair.slice(eq + 1));
    }
    return '';
  }

  function parseDeeplink(s) { // src/lightbox.js, pre-fix: the attribute
    // value reaches the parameter from step()'s call below.
    const out = {};
    for (const pair of s.split('&')) {
      const eq = pair.indexOf('=');
      if (eq < 0) continue;
      out[decodeURIComponent(pair.slice(0, eq))] = decodeURIComponent(pair.slice(eq + 1));
    }
    return out;
  }
  function step(anchor) {
    const dl = anchor.getAttribute('data-cui-deeplink') || '';
    const params = parseDeeplink(dl);
    return params;
  }

  // Synthetic positives (never in this repo): different names, same shape.
  function decodeTag(el) {
    return decodeURI(el.dataset.cuiTag);
  }
  const viaVar = (node) => {
    const v = node.getAttribute('data-cui-via');
    return decodeURIComponent(v);
  };

  // Fixed spellings (the red tests' fix direction): must stay quiet.
  function parseFixed(btn) {
    const raw = btn.getAttribute('data-cui-deeplink') || '';
    const out = {};
    for (const pair of raw.split('&')) {
      const eq = pair.indexOf('=');
      if (eq < 0) continue;
      try {
        out[decodeURIComponent(pair.slice(0, eq))] = decodeURIComponent(pair.slice(eq + 1));
      } catch (_) { /* malformed escape: skip the pair */ }
    }
    return out;
  }
  function viaHelper(btn) {
    return safeDecode(btn.getAttribute('data-cui-deeplink'));
  }
  function safeDecode(v) {
    try { return decodeURIComponent(v); } catch (_) { return ''; }
  }

  // A header- or title-borne decode outside try fires (nav.js and
  // preload.js, pre-fix: a "50% Off" title threw out of navigation).
  function titleFrom(resp) {
    return decodeURIComponent(resp.headers.get('X-Gofastr-Title') || document.title);
  }
  // Quiet: the header decoded inside try, and a literal.
  function titleFixed(resp) {
    const t = resp.headers.get('X-Gofastr-Title');
    if (!t) return document.title;
    try { return decodeURIComponent(t); } catch (_) { return t; }
  }
  decodeURIComponent('static-value');

  window.__probe = { installDelegators: installDelegators, srcOf: srcOf,
    parseDeeplink: parseDeeplink, step: step, decodeTag: decodeTag,
    viaVar: viaVar, parseFixed: parseFixed, viaHelper: viaHelper,
    safeDecode: safeDecode, titleFrom: titleFrom, titleFixed: titleFixed };
})();
`

var decodeFixture = strings.ReplaceAll(decodeFixtureRaw, "~", "\x60")

func TestLintDecodeURIRaw_FiresOnAttrDerived(t *testing.T) {
	dir := writeRuntimeFixture(t, "decode.js", decodeFixture)
	res, err := LintDecodeURIRaw(dir)
	if err != nil {
		t.Fatal(err)
	}
	// The eight uncontained attribute-borne decodes: the delegator
	// (×2, raw), srcOf (×2, dl), parseDeeplink (×2, dl via step()'s
	// call), decodeTag (dataset read in the argument), viaVar (v); and
	// titleFrom's header-borne one.
	if len(res.Violations) != 9 {
		t.Fatalf("expected 9 findings, got %d:\n%s", len(res.Violations), res.Error())
	}
	for _, v := range res.Violations {
		if !strings.HasPrefix(v.Message, "[decode-uri-raw]") {
			t.Errorf("unexpected message: %s", v.Message)
		}
	}
	for _, w := range []string{`"raw"`, `"dl"`, `"el.dataset.cuiTag"`, `"v"`, `".headers.get("`} {
		if !strings.Contains(res.Error(), w) {
			t.Errorf("expected a finding naming witness %s (full result:\n%s)", w, res.Error())
		}
	}
}

func TestLintDecodeURIRaw_RepoIsClean(t *testing.T) {
	// The oracles this lint exists for (frag/widgets-boot.js and
	// frag/widgets-boot-static.js _installEagerWidgetDelegators,
	// src/lightbox.js srcOf/parseDeeplink —
	// core-ui/runtime/deeplink_decode_red_test.go) are still OPEN in
	// this worktree, so the live tree fires today. Delete this skip
	// once the fix worktree merges; the assertion below is the gate.
	lintRuntimeRepo(t, "runtime JS decodes data-fui values outside try blocks", LintDecodeURIRaw)
}

// ── LintProtoKeyWrite ──────────────────────────────────────────────────

const protoKeyFixture = `// Reduced from the live pre-fix tree (2026-09-06/07 round-5):
// src/animate.js wire (G._signals[name] = slot) and src/toasts.js
// _initToasts (NS._toastTimers[id] = rec); the quiet spellings are the
// kernel's guarded setSignal/seed-loop shapes (frag/signals.js) and the
// fix directions the red tests name.
(() => {
  'use strict';
  const G = window.__gofastr;
  const NS = window.__gofastr;
  const isReservedSignalKey = (k) =>
    k === '__proto__' || k === 'constructor' || k === 'prototype';

  const wire = (el) => { // src/animate.js, pre-fix
    const name = el.getAttribute('data-cui-animate-signal');
    const cls = el.getAttribute('data-cui-animate-class');
    if (!name || !cls) return;
    let slot = Object.prototype.hasOwnProperty.call(G._signals, name)
      ? G._signals[name]
      : undefined;
    if (!slot) {
      slot = { value: undefined, listeners: [] };
      G._signals[name] = slot;
    }
    return slot;
  };

  NS._toastTimers = NS._toastTimers || {};
  NS._initToasts = function (root) { // src/toasts.js, pre-fix
    const items = root.querySelectorAll('[data-cui-toast-id]');
    const present = {};
    items.forEach((item) => {
      const id = item.getAttribute('data-cui-toast-id');
      present[id] = true; // quiet: primitive RHS
      const ttl = parseInt(item.getAttribute('data-cui-toast-ttl-ms') || '0', 10);
      if (ttl > 0) {
        const rec = { remaining: ttl, startedAt: Date.now(), timer: 0 };
        NS._toastTimers[id] = rec;
      }
    });
  };

  // Synthetic positive (never in this repo): an unguarded cache keyed
  // by a dataset value.
  const glyphSlots = {};
  function cacheGlyph(node) {
    const g = node.dataset.cuiGlyph;
    glyphSlots[g] = { node: node };
  }

  // Fixed spellings: must stay quiet.
  function setSignal(name, value) { // the kernel's guarded write
    if (isReservedSignalKey(name)) {
      return;
    }
    if (!G._signals[name]) G._signals[name] = { value: value, listeners: [] };
  }
  function wireSignal(el) { // derived via the parameter, saved by the guard
    setSignal(el.getAttribute('data-cui-signal'), 1);
  }
  function mergeAttrSeeds(btn, store) { // the seed-loop guard
    const seed = JSON.parse(btn.getAttribute('data-cui-seed') || '{}');
    for (const k of Object.keys(seed)) {
      if (isReservedSignalKey(k)) continue;
      if (!store[k]) store[k] = { value: seed[k], listeners: [] };
    }
  }
  function inlineGuard(el, store) {
    const k = el.dataset.cuiZone;
    if (k === '__proto__' || k === 'constructor' || k === 'prototype') return;
    store[k] = { value: 1 };
  }
  function hasOwnGuard(el, store) {
    const k = el.dataset.cuiZone;
    if (!Object.hasOwn(store, k)) return;
    store[k] = { value: 1 };
  }
  function branchGuard(el, store) {
    const k = el.getAttribute('data-cui-zone');
    if (!isReservedSignalKey(k)) {
      store[k] = { value: 1 };
    }
  }
  const slotMap = new Map(); // Map-keyed store: credited
  function mapBracket(el) {
    const k = el.getAttribute('data-cui-map-key');
    slotMap[k] = { v: 1 };
  }
  function mapSet(el) { // the toast red test's fix spelling
    const t = el.getAttribute('data-cui-timer');
    NS.timerMap = new Map();
    NS.timerMap.set(t, { at: Date.now() });
  }

  // Quiet postures: composite key, decode-valued RHS, literal keys.
  NS._chromeCache = NS._chromeCache || {};
  function chromeFor(el, ctx) {
    const name = el.getAttribute('data-cui-chrome');
    NS._chromeCache[name + '\0' + (ctx || '')] = { at: 1 };
  }
  function parsePairs(btn) {
    const raw = btn.getAttribute('data-cui-deeplink') || '';
    const out = {};
    for (const pair of raw.split('&')) {
      const eq = pair.indexOf('=');
      if (eq < 0) continue;
      out[decodeURIComponent(pair.slice(0, eq))] = decodeURIComponent(pair.slice(eq + 1));
    }
    return out;
  }
  G._signals['literal'] = { value: 1 };
  G._signals[0] = { value: 2 };

  window.__probe = { wire: wire, cacheGlyph: cacheGlyph, setSignal: setSignal,
    wireSignal: wireSignal, mergeAttrSeeds: mergeAttrSeeds, inlineGuard: inlineGuard,
    hasOwnGuard: hasOwnGuard, branchGuard: branchGuard, mapBracket: mapBracket,
    mapSet: mapSet, chromeFor: chromeFor, parsePairs: parsePairs };
})();
`

func TestLintProtoKeyWrite_FiresOnAttrKey(t *testing.T) {
	dir := writeRuntimeFixture(t, "protokey.js", protoKeyFixture)
	res, err := LintProtoKeyWrite(dir)
	if err != nil {
		t.Fatal(err)
	}
	// The three unguarded writes: wire (G._signals[name], name),
	// _initToasts (NS._toastTimers[id], id), cacheGlyph (g).
	if len(res.Violations) != 3 {
		t.Fatalf("expected 3 findings, got %d:\n%s", len(res.Violations), res.Error())
	}
	for _, v := range res.Violations {
		if !strings.HasPrefix(v.Message, "[proto-key-write]") {
			t.Errorf("unexpected message: %s", v.Message)
		}
	}
	for _, pair := range []string{
		"G._signals[name]", "NS._toastTimers[id]", "glyphSlots[g]",
	} {
		if !strings.Contains(res.Error(), pair) {
			t.Errorf("expected a finding on %s (full result:\n%s)", pair, res.Error())
		}
	}
}

func TestLintProtoKeyWrite_RepoIsClean(t *testing.T) {
	// The oracles this lint exists for (src/animate.js wire,
	// src/toasts.js _initToasts —
	// core-ui/runtime/src_animate_proto_red_test.go) are still OPEN in
	// this worktree, so the live tree fires today. Delete this skip
	// once the fix worktree merges; the assertion below is the gate.
	lintRuntimeRepo(t, "runtime JS writes attribute-borne keys into shared stores with no reserved-key guard", LintProtoKeyWrite)
}

// The four shape lints below had fixture tests only: nothing ran them
// over the tree, so a finding in a real module was a finding nobody
// saw. Each now walks what every clean-tree lint walks, the runtime
// package and every registered behaviour.

func TestLintSelectorBareArgGuarded_RepoIsClean(t *testing.T) {
	lintRuntimeRepo(t, "runtime JS builds a selector from an unguarded bare argument", LintSelectorBareArgGuarded)
}

func TestLintCookieConcat_RepoIsClean(t *testing.T) {
	lintRuntimeRepo(t, "runtime JS writes a cookie by concatenation", LintCookieConcat)
}

func TestLintModuleURLShape_RepoIsClean(t *testing.T) {
	lintRuntimeRepo(t, "runtime JS builds a module URL in a shape the loader does not own", LintModuleURLShape)
}

func TestLintStorageKeyRaw_RepoIsClean(t *testing.T) {
	lintRuntimeRepo(t, "runtime JS builds a storage key from a raw value", LintStorageKeyRaw)
}

// ── review-8 findings (WP9): string-literal assignment prose, regex
// quotes, guard keys, composite separators, expression arrows,
// display-only gates, truncated templates, negated containment gates,
// alternation anchors, whole-operand encodes, join/concat builds ────

// TestSafeIdentsIgnoreStringProse: assignment-shaped text inside a
// string literal is prose, not an event (R8-CK-01). 'Rebuilt sel =
// "fallback"; retry' used to parse as a clean string-literal RHS on
// the code view and launder the attribute-borne sel past lint 5, and
// prose like 'sel = x failed' revoked a real escape result the other
// way. The prose rides a bare call so no member assignment swallows
// it first.
func TestSafeIdentsIgnoreStringProse(t *testing.T) {
	dir := writeRuntimeFixture(t, "proseassign.js", `(function () {
  function log(msg) { return msg; }
  function copyFrom(btn) { // FIRES: sel is attribute-borne
    const sel = btn.getAttribute('data-cui-copy-text-from');
    log('Rebuilt sel = "fallback"; retry');
    return document.querySelector(sel);
  }
  function laundersProse(el, id) { // quiet: the prose revokes nothing
    const sel = CSS.escape(id);
    log('sel = x failed; see logs');
    return document.querySelector('[data-x="' + sel + '"]');
  }
  window.__probe = { copyFrom: copyFrom, laundersProse: laundersProse };
})();`)
	bare, err := LintSelectorBareArgGuarded(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(bare.Violations) != 1 {
		t.Fatalf("expected 1 bare-arg finding (copyFrom's sel), got %d:\n%s", len(bare.Violations), bare.Error())
	}
	sel, err := LintSelectorInterpolation(dir)
	if err != nil {
		t.Fatal(err)
	}
	if sel.HasErrors() {
		t.Errorf("laundersProse's escaped sel must stay quiet:\n%s", sel.Error())
	}
}

// TestRegistryGuardKeyMustMatch: an own-property guard on one key does
// not guard a read of another (R8-CK2-01) — own(REG, first) must not
// silence REG[second], in the call idiom and the compute-once boolean
// alike.
func TestRegistryGuardKeyMustMatch(t *testing.T) {
	dir := writeRuntimeFixture(t, "guardkey.js", `const own = (o, k) => Object.prototype.hasOwnProperty.call(o, k);
const catalog = {};
function pick(first, second) { // FIRES: the guard named first
  if (own(catalog, first)) return catalog[second];
}
function pickInline(first, second) { // FIRES: same shape, inline idiom
  if (Object.prototype.hasOwnProperty.call(catalog, first)) {
    return catalog[second];
  }
}
function pickBool(first, second) { // FIRES: compute-once boolean on first
  const known = Object.prototype.hasOwnProperty.call(catalog, first);
  if (!known) return null;
  return catalog[second];
}
function pickFixed(name) { // quiet: guard and read share the key
  if (own(catalog, name)) return catalog[name];
}
`)
	res, err := LintRegistryOwnProps(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Violations) != 3 {
		t.Fatalf("expected 3 findings (pick, pickInline, pickBool), got %d:\n%s", len(res.Violations), res.Error())
	}
}

// TestCompositeIndexNeedsSeparator: lint 2's composite-key silence
// held for any '+' on the blank view, so `name + ”` (equal to the
// bare value) and `a + b` (two caller values) were silent although
// both can be "constructor" (R8-CK2-02). A non-empty literal separator
// ('\0') is what makes a composite key unable to equal a prototype
// property name.
func TestCompositeIndexNeedsSeparator(t *testing.T) {
	dir := writeRuntimeFixture(t, "composite.js", `const zoneMap = {};
function emptyJoin(name) { // FIRES: name + '' equals the bare value
  const k = name + '';
  return zoneMap[k];
}
function pairJoin(a, b) { // FIRES: two caller values still spell "constructor"
  const k2 = a + b;
  return zoneMap[k2];
}
function sepJoin(name, ctx) { // quiet: the \0 separator holds
  const k3 = name + '\0' + (ctx || '');
  return zoneMap[k3];
}
`)
	res, err := LintRegistryOwnProps(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Violations) != 2 {
		t.Fatalf("expected 2 findings (emptyJoin, pairJoin), got %d:\n%s", len(res.Violations), res.Error())
	}
}

// TestThenExpressionArrowBody: a continuation passed by bare reference
// to an expression-bodied arrow (const render = t => el.innerHTML = t)
// mounted unseen (R8-CK2-03) — only brace-bodied declarations
// resolved.
func TestThenExpressionArrowBody(t *testing.T) {
	dir := writeRuntimeFixture(t, "exprarrow.js", `function loadPanel(el, src) { // FIRES: render mounts
  fetch(src).then(r => r.text()).then(render);
  const render = t => el.innerHTML = t;
}
function loadPair(el, src) { // FIRES: parenthesised parameters, expression body
  fetch(src).then(r => r.text()).then(show);
  const show = (t) => (el.innerHTML = t);
}
function loadQuiet(el, src) { // quiet: the arrow never mounts
  fetch(src).then(r => r.text()).then(logLine);
  const logLine = t => console.log(t);
}
`)
	res, err := LintResponseMountedAfterOK(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Violations) != 2 {
		t.Fatalf("expected 2 findings (loadPanel, loadPair), got %d:\n%s", len(res.Violations), res.Error())
	}
}

// TestDisplayOnlyOKIsNotAGate: a .ok read that only paints a badge
// gates nothing (R8-CK2-04) — the gate must dominate the body read or
// the mount, the model lint 4's gates already use.
func TestDisplayOnlyOKIsNotAGate(t *testing.T) {
	dir := writeRuntimeFixture(t, "displayok.js", `function load(el, src, badge) { // FIRES: .ok displayed only
  fetch(src).then(function (r) {
    badge.textContent = r.ok ? 'OK' : 'ERR';
    return r.text();
  }).then(function (t) { el.innerHTML = t; });
}
function loadGated(el, src) { // quiet: the read sits in the gated arm
  fetch(src).then(r => r.ok ? r.text() : Promise.reject(new Error('x')))
    .then(t => { el.innerHTML = t; });
}
`)
	res, err := LintResponseMountedAfterOK(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Violations) != 1 {
		t.Fatalf("expected 1 finding (load), got %d:\n%s", len(res.Violations), res.Error())
	}
}

// TestTruncatedTemplateNoPanic: a template literal truncated by the
// end of the file (a lone backtick closing a src RHS) made
// templateOperands slice tpl[1:0] and crash the whole lint run
// (R8-CK2-05). Malformed JS must degrade to no finding, not a panic.
func TestTruncatedTemplateNoPanic(t *testing.T) {
	dir := writeRuntimeFixture(t, "trunc.js", "function load(el) {\n  const s = document.createElement('script');\n  s.src = `")
	attr, err := LintAttributePathSegments(dir)
	if err != nil {
		t.Fatal(err)
	}
	if attr.HasErrors() {
		t.Errorf("expected silence on a truncated template:\n%s", attr.Error())
	}
	mod, err := LintModuleURLShape(dir)
	if err != nil {
		t.Fatal(err)
	}
	if mod.HasErrors() {
		t.Errorf("expected silence on a truncated template:\n%s", mod.Error())
	}
}

// TestNegatedGateInBranchFires: lint 4's containment arm credited a
// gate anywhere in the if condition, negated included, so a URL built
// only when the check FAILED was quiet (R8-CK3-01). Negated gates stay
// valid through the reject arm only.
func TestNegatedGateInBranchFires(t *testing.T) {
	dir := writeRuntimeFixture(t, "neggate.js", `const loaded = new Set();
function loadIfMissing(el) { // FIRES: the build runs when the check failed
  const id = el.getAttribute('data-widget-id');
  if (!loaded.has(id)) {
    const s = document.createElement('script');
    s.src = '/w/' + id + '.js';
  }
}
function loadIfKnown(el) { // quiet: positive containment
  const id = el.getAttribute('data-widget-id');
  if (loaded.has(id)) {
    const s = document.createElement('script');
    s.src = '/w/' + id + '.js';
  }
}
function loadReject(el) { // quiet: the reject arm keeps negated gates
  const id = el.getAttribute('data-widget-id');
  if (!loaded.has(id)) return;
  const s = document.createElement('script');
  s.src = '/w/' + id + '.js';
}
`)
	res, err := LintAttributePathSegments(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Violations) != 1 {
		t.Fatalf("expected 1 finding (loadIfMissing), got %d:\n%s", len(res.Violations), res.Error())
	}
}

// TestAlternationGateNotAnchored: /^a|b$/ means (^a)|(b$), so it
// accepts "a/../../admin" — a top-level alternation is not an anchored
// gate (R8-CK3-02). Inside a group it is.
func TestAlternationGateNotAnchored(t *testing.T) {
	dir := writeRuntimeFixture(t, "alternation.js", `function loadAlt(el) { // FIRES: alternation splits the anchors
  const tool = el.getAttribute('data-tool');
  if (/^[a-z]+|basic$/.test(tool)) {
    return fetch('/kiln/tool/' + tool);
  }
}
function loadGrouped(el) { // quiet: the alternation sits in the group
  const tool = el.getAttribute('data-tool');
  if (/^([a-z]+|basic)$/.test(tool)) {
    return fetch('/kiln/tool/' + tool);
  }
}
`)
	res, err := LintAttributePathSegments(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Violations) != 1 {
		t.Fatalf("expected 1 finding (loadAlt), got %d:\n%s", len(res.Violations), res.Error())
	}
}

// TestEncodeWrapsWholeOperand: a value holding encodeURIComponent(
// anywhere in it was silently credited as encoded, though a ternary
// arm can carry the raw attribute read (R8-CK3-03) — the twin of lint
// 1's whole-operand CSS.escape rule.
func TestEncodeWrapsWholeOperand(t *testing.T) {
	dir := writeRuntimeFixture(t, "encwhole.js", `function loadMaybe(el, small) { // FIRES: dataset.b goes in raw
  fetch('/m/' + (small ? encodeURIComponent(el.dataset.a) : el.dataset.b));
}
function loadFixed(el) { // quiet: whole-operand encode
  fetch('/m/' + encodeURIComponent(el.dataset.a));
}
`)
	res, err := LintAttributePathSegments(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Violations) != 1 {
		t.Fatalf("expected 1 finding (loadMaybe), got %d:\n%s", len(res.Violations), res.Error())
	}
}

// TestSelectorJoinConcatBuilds: ['.a', v].join(”), ('.a' + v) and
// `.a`.concat(v) build a selector exactly like '+' does (R8-CK3-04);
// lint 1 judged only top-level '+' and templates.
func TestSelectorJoinConcatBuilds(t *testing.T) {
	body := strings.ReplaceAll(`(function () {
  function headFor(el) { // FIRES: .join() builds the selector
    return document.querySelector(['#head-', el.dataset.id].join(''));
  }
  function wrappedFor(el) { // FIRES: parenthesised concatenation
    return document.querySelector(('.tag-' + el.dataset.id));
  }
  function concatFor(el) { // FIRES: template .concat
    return document.querySelector(~.tag~.concat(el.dataset.id));
  }
  function headFixed(el) { // quiet: the element is escaped
    return document.querySelector(['#head-', CSS.escape(el.dataset.id)].join(''));
  }
  window.__probe = { headFor: headFor, wrappedFor: wrappedFor, concatFor: concatFor, headFixed: headFixed };
})();`, "~", "\x60")
	dir := writeRuntimeFixture(t, "joinbuild.js", body)
	res, err := LintSelectorInterpolation(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Violations) != 3 {
		t.Fatalf("expected 3 findings (join, paren, concat), got %d:\n%s", len(res.Violations), res.Error())
	}
	for _, op := range []string{`"el.dataset.id"`} {
		if !strings.Contains(res.Error(), op) {
			t.Errorf("expected a finding on %s (full result:\n%s)", op, res.Error())
		}
	}
}
