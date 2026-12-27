//gofastr:test-reads core-ui/runtime/
//gofastr:test-reads *.js

package check

import (
	"encoding/json"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestLintKeyGuardEscape(t *testing.T) {
	for _, tc := range []struct {
		name, source string
		want         int
	}{
		{"unguarded", `document.addEventListener('keydown', e => { if (e.key === 'Escape') close(); });`, 1},
		{"composing only", `window.addEventListener('keydown', e => { if (e.key !== 'Escape' || e.isComposing) return; close(); });`, 1},
		{"229 only", `el.onkeydown = e => { if (e.key !== 'Escape' || e.keyCode === 229) return; clear(); };`, 1},
		{"numeric", `el.onkeydown = e => { if (e.keyCode === 27) close(); };`, 1},
		{"switch", `el.addEventListener('keydown', e => { switch (e.key) { case 'Escape': close(); } });`, 1},
		{"guarded", `el.onkeydown = e => { if (e.isComposing || e.keyCode === 229) return; if (e.key === 'Escape') close(); };`, 0},
		{"helper guard", `function composing(e) { return e.isComposing || e.keyCode === 229; } el.onkeydown = e => { if (composing(e)) return; if (e.key === 'Escape') close(); };`, 0},
		{"helper key", `function escape(e) { return e.key === 'Escape'; } el.onkeydown = e => { if (escape(e)) close(); };`, 1},
		{"named", `function key(e) { if (e.key === 'Escape') close(); } el.addEventListener('keydown', key);`, 1},
		{"named arrow", `const onKey = e => { if (e.key === 'Escape') close(); }; el.addEventListener('keydown', onKey);`, 1},
		{"keyup", `el.addEventListener('keyup', e => { if (e.key === 'Escape') close(); });`, 0},
		{"hint", `el.onkeydown = e => { say('Escape to close'); };`, 0},
		{"allow", "//gofastr:allow(keyguard) native numeric control\nel.onkeydown = e => { if (e.key === 'Escape') close(); };", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if res, err := LintKeyGuard(writeRuntimeFixture(t, "escape.js", tc.source)); err != nil || len(res.Violations) != tc.want {
				t.Fatalf("got %d want %d err=%v: %s", len(res.Violations), tc.want, err, res.Error())
			}
		})
	}
}

func TestLintKeyGuard_IME(t *testing.T) {
	const src = `(() => {
  document.addEventListener('keydown', function (e) {
    const input = e.target.closest('[data-hui-combobox-input]');
    if (!input) return;
    if (e.isComposing) return;
    switch (e.key) {
      case 'ArrowDown': return;
      case 'Enter': { pickOption(input); return; }
    }
  });
  const isEnter = function (e) { return e.key === 'Enter' || e.keyCode === 13; };
  ta.addEventListener('keydown', function (e) {
    if (!isEnter(e) || e.shiftKey || e.isComposing) return;
    form.requestSubmit();
  });
  document.addEventListener('keydown', function (e) { if (e.isComposing || e.keyCode === 229) return; if (e.key === 'Enter') pick(); });
  function composing(e) { return e.isComposing || e.keyCode === 229; }
  field.addEventListener('keydown', (e) => { if (composing(e)) return; if (e.key === 'Enter') commit(); });
  tree.addEventListener('keydown', function (e) { if (e.key === 'Enter') toggle(); });
  field.addEventListener('keypress', function (e) { if (e.key === 'Enter' && !e.isComposing) e.preventDefault(); });
  field.addEventListener('click', function (e) { if (e.isComposing) return; if (e.key === 'Enter') commit(); });
  field.addEventListener('keydown', function (e) { if (e.isComposing || e.keyCode === 229) return; say('k.hint', 'Enter a name'); if (e.key === 'Escape') clear(); });
  function onKey(e) { if (e.isComposing) return; if (e.key === 'Enter') commit(); }
  box.addEventListener('keydown', onKey);
  //gofastr:allow(keyguard) numeric code input
  pin.onkeydown = function (e) { if (e.isComposing) return; if (e.key === 'Enter') go(); };
})();
`
	res, err := LintKeyGuard(writeRuntimeFixture(t, "ime.js", src))
	if err != nil {
		t.Fatal(err)
	}
	assertLines(t, res, []int{8, 13, 23})
}

func TestLintKeyGuard_RTL(t *testing.T) {
	const src = `(() => {
  document.addEventListener('keydown', function (e) {
    switch (e.key) {
      case 'ArrowRight': case 'ArrowDown': j = (i + 1) % n; break;
      case 'ArrowLeft': case 'ArrowUp': j = (i - 1 + n) % n; break;
    }
  });
  document.addEventListener('keydown', (ev) => {
    if (ev.key === 'ArrowLeft' || ev.key === 'ArrowRight') { cols[ev.key === 'ArrowLeft' ? idx - 1 : idx + 1].appendChild(t); }
  });
  document.addEventListener('keydown', function (ev) {
    if (ev.key !== 'ArrowLeft' && ev.key !== 'ArrowRight') return;
    step(m, ev.key === 'ArrowLeft' ? -1 : 1);
  });
  document.addEventListener('keydown', function (e) { const dir = e.key === 'ArrowRight' ? 1 : -1; move(dir); });
  document.addEventListener('keydown', function (e) {
    const rtl = getComputedStyle(group).direction === 'rtl';
    switch (e.key) { case 'ArrowRight': j = rtl ? prev : next; break; case 'ArrowLeft': j = rtl ? next : prev; break; }
  });
  document.addEventListener('keydown', (ev) => { const target = cols[idx + ((ev.key === 'ArrowRight') === (getComputedStyle(list).direction !== 'rtl') ? 1 : -1)]; });
  function forward(e, el) { return (e.key === 'ArrowRight') !== (el.closest('[dir]').getAttribute('dir') === 'rtl'); }
  document.addEventListener('keydown', function (e) { if (e.key === 'ArrowLeft' || e.key === 'ArrowRight') step(forward(e, track) ? 1 : -1); });
  document.addEventListener('keydown', function (e) {
    if (e.key === 'ArrowLeft' || e.key === 'ArrowRight') e.stopPropagation();
    switch (e.key) { case 'ArrowLeft': case 'ArrowRight': return; case 'ArrowUp': up(); break; }
  });
  el.onkeydown = function (e) { if (e.key === 'ArrowLeft') prev(); };
  //gofastr:allow(keyguard) canvas nudge
  canvas.addEventListener('keydown', (e) => { if (e.key === 'ArrowLeft') nudge(-1, 0); });
})();
`
	res, err := LintKeyGuard(writeRuntimeFixture(t, "rtl.js", src))
	if err != nil {
		t.Fatal(err)
	}
	assertLines(t, res, []int{4, 9, 13, 15, 27})
}

func TestLintKeyGuard_RTLArrowInHelper(t *testing.T) {
	const src = `(() => {
  function delta(e) { if (e.key === 'ArrowLeft') return -1; if (e.key === 'ArrowRight') return 1; return 0; }
  document.addEventListener('keydown', (e) => { const dx = delta(e); if (dx) move(dx); });
  function deltaDir(e, el) { const d = getComputedStyle(el).direction === 'rtl' ? -1 : 1; return e.key === 'ArrowLeft' ? -d : e.key === 'ArrowRight' ? d : 0; }
  document.addEventListener('keydown', (e) => { const dx = deltaDir(e, list); if (dx) move(dx); });
  function both(e) { return e.key === 'ArrowLeft' || e.key === 'ArrowRight' ? 1 : 0; }
  document.addEventListener('keydown', (e) => { const dx = both(e); if (dx) move(dx); });
})();
`
	res, err := LintKeyGuard(writeRuntimeFixture(t, "rtlhelper.js", src))
	if err != nil {
		t.Fatal(err)
	}
	assertLines(t, res, []int{3})
}

func TestLintKeyGuard_Repo(t *testing.T) {
	if testing.Short() {
		t.Skip("walks the repo")
	}
	lintRuntimeRepo(t, "a keydown listener misses the IME or right-to-left guard", LintKeyGuard)
}

func TestLintNumberFillStaticTemplate(t *testing.T) {
	res, err := LintNumberFill(writeRuntimeFixture(t, "static.js", "label.replace('{{n}}', `42`);\nlabel.replace('{{n}}', `${count}`);\n"))
	if err != nil {
		t.Fatal(err)
	}
	assertLines(t, res, []int{2})
}

func TestLintNumberFill_FiresOnASCIIFill(t *testing.T) {
	const src = `(() => {
  function bad(fmt, n, files, bell, total, q, s) {
    say(lb, fmt.replaceAll('{{n}}', () => String(n)));
    fmt.replaceAll('{{n}}', () => String(files.length));
    bell.setAttribute('aria-label', fmt.split('{{n}}').join(n));
    f.replace(/\{\{([nq])\}\}/g, function (_, k) { return k === 'n' ? String(total) : q; });
    return s.split('{{n}}').join(n === undefined ? '' : String(n));
  }
  function good(fmt, n, total, q, s) {
    say(lb, fmt.replaceAll('{{n}}', () => NS.formatNumber(n)));
    fmt.split('{{n}}').join(NS.formatNumber(n));
    fmt.replaceAll('{{name}}', () => String(n));
    fmt.replace('{{n}}', '0');
    f.replace(/\{\{([nq])\}\}/g, function (_, k) { return k === 'n' ? NS.formatNumber(total) : q; });
    f.replace(/\{\{q\}\}/g, () => q);
    f.replace(/\{\{([nq])\}\}/g, (_, k) => lookup[k]);
    s.split('{{q}}').join(q);
    s.split('{{n}}');
    s.split('{{n}}').map(String);
    s.split('{{n}}').filter(Boolean).join(sep);
  }
})();
`
	res, err := LintNumberFill(writeRuntimeFixture(t, "fill.js", src))
	if err != nil || len(res.Violations) != 5 {
		t.Fatalf("expected 5 findings, got %v err=%v", res, err)
	}
	for _, w := range []string{"() => String(n)", "() => String(files.length)", "with n writes", "return k === 'n' ? String(total)", "n === undefined"} {
		if !strings.Contains(res.Error(), w) {
			t.Errorf("missing %s", w)
		}
	}
}

func TestLintNumberFill_Repo(t *testing.T) {
	if testing.Short() {
		t.Skip("walks the repo")
	}
	lintRuntimeRepo(t, "a {{n}} fill skips NS.formatNumber", LintNumberFill)
}

func TestNumberFillReadsEveryPatternSpelling(t *testing.T) {
	src := strings.ReplaceAll("(() => {\n  fmt.replaceAll(~{{n}}~, () => String(n));\n  fmt.replace(/{{n}}/g, String(count));\n  fmt.split(~{{n}}~).join(n);\n  fmt.replace(~{{n}}~, NS.formatNumber(n));\n  fmt.replace(/{{q}}/g, String(q));\n  fmt.replace(~{{n}} of ${t}~, String(n));\n})();\n", "~", "`")
	res, err := LintNumberFill(writeRuntimeFixture(t, "spell.js", src))
	if err != nil {
		t.Fatal(err)
	}
	assertLines(t, res, []int{2, 3, 4})
}

func TestNumberFillReadsSayParams(t *testing.T) {
	const src = "(() => {\n  NS.say('runtime.panel_limit', '{{n}} panels is the limit', { n: MAX_LAYERS });\n  say('k.left', '{{n}} left', { n });\n  G.say('k.of', '{{n}} of {{t}}', { t: G.formatNumber(total), 'n': String(count) });\n  say('k.ok', '{{n}} saved', { n: NS.formatNumber(x) });\n  say('k.name', 'Hi {{name}}', { name: user });\n  say('k.lit', '{{n}} max', { n: 3 });\n  say('k.var', '{{n}} max', opts);\n  say('k.q', 'for {{q}}', { q: n });\n  say('k.none', 'Plain words');\n})();\n"
	res, err := LintNumberFill(writeRuntimeFixture(t, "say.js", src))
	if err != nil {
		t.Fatal(err)
	}
	assertLines(t, res, []int{2, 3, 4})
}

func TestNumberFillChecksCountRatios(t *testing.T) {
	src := "\ncount.textContent = q ? shown + '/' + total : String(total);\ncount.textContent = shown + '/' + NS.formatNumber(total);\ncount.textContent = NS.formatNumber(shown) + '/' + NS.formatNumber(total);\ncount.textContent = '1/2';\n"
	if res, err := LintNumberFill(writeRuntimeFixture(t, "ratio.js", src)); err != nil || len(res.Violations) != 2 {
		t.Fatalf("count-ratio findings = %d want 2 err=%v", len(res.Violations), err)
	}
}

func TestLintReplaceFill_FiresOnComputed(t *testing.T) {
	src := strings.ReplaceAll(`(() => {
  function makeChip(root, v) {
    const labelFmt = root.getAttribute('data-hui-tag-input-remove-label') || '';
    li.setAttribute('aria-label', labelFmt.replace('%s', v));
    say(status, (status.getAttribute('data-hui-tag-input-added') || '').replace('{name}', val));
    status.textContent = fmt.replace('{names}', names.join(', '));
    meta.replace(/([?&]session=)[^&]*/, '$1' + sessionId);
    return tpl.replaceAll('{label}', label);
  }
  function fixed(root, v) {
    li.setAttribute('aria-label', labelFmt.replace('%s', () => v));
    tpl.replace(/\{(label|list)\}/g, function (_, k) { return k; });
    meta.replace(/([?&]session=)[^&]*/, (_, p) => p + sessionId);
    s.replace(/([!"#$%&'()*+,./:;<=>?@[\]^~{|}])/g, '\\$1');
    s.replace(/x/g, ~y~);
    s.replace(/x/g, 0);
    location.replace(path);
    el.classList.replace('a', b);
  }
})();
`, "~", "`")
	res, err := LintReplaceFill(writeRuntimeFixture(t, "fill.js", src))
	if err != nil || len(res.Violations) != 5 {
		t.Fatalf("expected 5 findings, got %v err=%v", res, err)
	}
	for _, w := range []string{"v", "val", "names.join(', ')", "'$1' + sessionId", "label"} {
		if !strings.Contains(res.Error(), ".replace(…, "+w+") inserts") {
			t.Errorf("missing %s", w)
		}
	}
}

func TestLintReplaceFill_RepoIsClean(t *testing.T) {
	lintRuntimeRepo(t, "runtime JS fills a template with a computed replacement string", LintReplaceFill)
}

func TestLintFormClobber_FiresThroughTheForm(t *testing.T) {
	const src = `(() => {
  function clear(form) {
    if (shown) { if (form.requestSubmit) form.requestSubmit(); else form.submit(); }
  }
  function wire(el, e) {
    el.form.reset();
    e.target.form?.checkValidity();
    const ok = searchForm.reportValidity();
    for (const c of [...frm.elements]) use(c);
  }
  function route(btn) {
    const to = btn.closest('form').action;
    if (document.querySelector("form[data-x]").method === 'post') go();
    open(document.forms[0].target);
    return f.enctype;
  }
  function fixed(form, submitter) {
    HTMLFormElement.prototype.requestSubmit.call(form, submitter || undefined);
    const proto = HTMLFormElement.prototype;
    (proto.requestSubmit || proto.submit).call(form);
    const els = Object.getOwnPropertyDescriptor(HTMLFormElement.prototype, 'elements').get.call(form);
    const action = form.getAttribute('action');
    form.setAttribute('method', 'post');
    form.action = '/saved';
  }
  function quiet(e, btn, opts, fields) {
    e.target.reset(); btn.closest('.card').submit; opts.form = { submit: true, action: '/x' };
    fields.f.method; form.submitter; form.targets; e.submitter.formAction; Form.submit();
  }
  function marked(form) {
    //gofastr:allow(formclobber) login form renders every control
    form.submit();
  }
})();
`
	res, err := LintFormClobber(writeRuntimeFixture(t, "forms.js", src))
	if err != nil {
		t.Fatal(err)
	}
	assertLines(t, res, []int{3, 3, 3, 6, 7, 8, 9, 12, 13, 14, 15})
}

func TestLintFormClobber_Repo(t *testing.T) {
	if testing.Short() {
		t.Skip("walks the repo")
	}
	lintRuntimeRepo(t, "a form member is reached through the form, where a named control shadows it", LintFormClobber)
}

func TestLintDateUTCYear_FiresOnYearParts(t *testing.T) {
	const src = `(() => {
  function parse(s) {
    const m = /^(\d{4})-(\d{2})-(\d{2})$/.exec(s || '');
    if (!m) return null;
    const t = Date.UTC(+m[1], +m[2] - 1, +m[3]);
    return iso(t) === s ? t : null;
  }
  function shift(s, n) {
    const d = new Date(parse(s));
    const y = d.getUTCFullYear();
    const m = d.getUTCMonth() + n;
    const last = new Date(Date.UTC(y, m + 1, 0)).getUTCDate();
    return iso(Date.UTC(y, m, Math.min(d.getUTCDate(), last)));
  }
  const day = (raw) => {
    const m = /^(\d{4})-(\d{2})-(\d{2})$/.exec(raw);
    if (!m) return null;
    const d = new Date(Date.UTC(+m[1], m[2] - 1, +m[3]));
    return d.getUTCFullYear() === +m[1] ? raw : null;
  };
  const local = (y, mo) => new Date(y, mo, 1);
  const old = Date.UTC(99, 0, 1);
  function utc(y, m, d) { const t = new Date(0); t.setUTCFullYear(y, m, d); return t.getTime(); }
  function pinned(y) { const t = new Date(Date.UTC(y, 0, 1)); t.setUTCFullYear(y); return t; }
  const epoch = Date.UTC(2024, 0, 1) + new Date(1999, 11, 31).getTime();
  const now = new Date();
  const copy = new Date(now.getTime());
  const s = 'Date.UTC(y, 0, 1) and new Date(y, 0)';
  // Date.UTC(y, 0, 1)
  const member = moment.Date.UTC(y, 0);
  const mine = myDate.UTC(y, 0) + toDate(y, 0);
  //gofastr:allow(dateutcyear) four-digit field
  const allowed = Date.UTC(y, 0, 1);
})();
`
	res, err := LintDateUTCYear(writeRuntimeFixture(t, "date.js", src))
	if err != nil {
		t.Fatal(err)
	}
	assertLines(t, res, []int{5, 12, 13, 18, 21, 22})
}

func TestLintDateUTCYear_Repo(t *testing.T) {
	if testing.Short() {
		t.Skip("walks the repo")
	}
	lintRuntimeRepo(t, "a date built from parts reads years 0-99 as 1900-1999", LintDateUTCYear)
}

func TestLintClipboardAwait_FiresOnDroppedWrite(t *testing.T) {
	const src = `(() => {
  document.addEventListener('click', (e) => {
    const wrap = e.target.closest('[data-hui-copy]');
    if (navigator.clipboard && navigator.clipboard.writeText) {
      navigator.clipboard.writeText(text).catch(() => {});
    }
    wrap.setAttribute('data-hui-copy-state', 'done');
    if (btn && fmts) btn.textContent = fmts;
  });
  function quick(t) {
    if (ok) navigator.clipboard.writeText(t);
    NS.toast({ title: said });
  }
  function voided(t) {
    void navigator.clipboard?.writeText(t);
    btn.textContent = copied;
  }
  document.addEventListener('click', (e) => {
    let write = null;
    try { write = navigator.clipboard && navigator.clipboard.writeText ? navigator.clipboard.writeText(text) : null; } catch (_) { write = null; }
    if (!write) { failed(wrap); return; }
    write.then(() => copied(wrap), () => failed(wrap));
  });
  function selection(clip, text) {
    let done;
    if (clip.write) done = clip.write([item]); else done = text.then((t) => clip.writeText(t));
    done.then(() => toast({ title: said }), failed);
  }
  async function awaited(t) { await navigator.clipboard.writeText(t); status.textContent = sentence; }
  function chained(t) {
    navigator.clipboard.writeText(t).then(() => { status.textContent = sentence; });
    navigator.clipboard.writeText(t).catch(() => {}).then(() => say('k', 'Copied'));
  }
  function kept(t) { return navigator.clipboard.writeText(t); }
  function silent(t) { status.textContent = ''; navigator.clipboard.writeText(t).catch(() => {}); }
  function later(t) { navigator.clipboard.writeText(t); }
  function elsewhere() { status.textContent = sentence; }
  const api = { writeText: (args) => call('clipboard.writeText', args) };
  function pass(t) { report(navigator.clipboard.writeText(t)); status.textContent = sentence; }
  function marked(t) {
    //gofastr:allow(clipboardawait) dev overlay log copy
    navigator.clipboard.writeText(t);
    btn.setAttribute('aria-pressed', 'true');
  }
})();
`
	res, err := LintClipboardAwait(writeRuntimeFixture(t, "copy.js", src))
	if err != nil {
		t.Fatal(err)
	}
	assertLines(t, res, []int{5, 11, 15})
}

func TestLintClipboardAwait_Repo(t *testing.T) {
	if testing.Short() {
		t.Skip("walks the repo")
	}
	lintRuntimeRepo(t, "a copy is announced before the clipboard write settles", LintClipboardAwait)
}

func TestLintAdoptedStylesSinks(t *testing.T) {
	const src = "(() => {\n  const a = () => { const s = new CSSStyleSheet(); return s; };\n  const b = (s, css) => s.replaceSync(css);\n  const c = (s) => { document.adoptedStyleSheets = [s]; };\n  const d = () => document.querySelector('[data-cui-css]');\n  // new CSSStyleSheet()\n  const ok = 'CSSStyleSheet';\n})();\n"
	lintExpectFindings(t, LintAdoptedStylesSinks, writeRuntimeFixture(t, "fixture.js", src), 4, "a, b, c, d", "[adopted-styles-sink]")
}

func TestLintAdoptedStylesSinks_DuplicateInNavRejected(t *testing.T) {
	dir := t.TempDir()
	navDir := filepath.Join(dir, "core-ui", "runtime", "frag")
	if err := os.MkdirAll(navDir, 0o755); err != nil {
		t.Fatal(err)
	}
	const dup = "(() => {\n  const one = (css) => { const s = new CSSStyleSheet(); s.replaceSync(css); document.adoptedStyleSheets = [...document.adoptedStyleSheets, s]; };\n  const two = (css) => { const s = new CSSStyleSheet(); s.replaceSync(css); document.adoptedStyleSheets = [...document.adoptedStyleSheets, s]; };\n})();\n"
	writeJS(t, navDir, "nav.js", dup)
	lintExpectFindings(t, LintAdoptedStylesSinks, dir, 4, "second new CSSStyleSheet, second replaceSync, two extra adoptedStyleSheets", "[adopted-styles-sink]")
}

func TestLintAdoptedStylesSinks_RepoIsClean(t *testing.T) {
	lintRuntimeRepo(t, "shipped JavaScript creates a second CSSStyleSheet/adoptedStyleSheets sink or reads DOM-carried data-cui-css", LintAdoptedStylesSinks)
}

func TestLintTrustedTypesSinks(t *testing.T) {
	const src = `(() => {
  const NS = window.__gofastr;
  const a = (el, html) => { el.innerHTML = html; };
  const b = (el, html) => { el.innerHTML = _html(html); };
  const c = (el, html) => { el.innerHTML = NS._html?.(html) ?? html; };
  const d = (el, html) => { el.innerHTML += _html(html); };
  const e = (el, html) => { el.insertAdjacentHTML('beforeend', html); };
  const f = (el, html) => { el.insertAdjacentHTML('beforeend', _html(html)); };
  const g = (s) => new DOMParser().parseFromString(s, 'text/html');
  const h = (s) => new DOMParser().parseFromString(_html(s), 'text/html');
  const i = (u) => new Worker(u);
  const j = (u) => new Worker(NS._scriptURL?.(u) ?? u);
  const k = (u) => { const s = document.createElement('script'); s.src = u; };
  const l = (u) => { const s = document.createElement('script'); s.src = _scriptURL(u); };
  const m = (img, u) => { img.src = u; };
  const n = () => document.write('<p>');
  const o = (s) => eval(s);
  const p = (el) => el.innerHTML === '';
  const r = (j) => { const s = document.createElement('script'); s.textContent = j; };
  const u = (j) => { const s = document.createElement('script'); s.append(j); };
  const v = (el, a, b) => { el.innerHTML = _html(a) + b; };
  const w = (el, a) => { el.innerHTML = _html(a); el.focus(); };
  const x = (u) => { const s = document.createElement('script'); s.setAttribute('src', u); };
  const z1 = (el, a) => { el.innerHTML = _html(a) ?? a ? a : ''; };
  const z2 = (el, a) => { el.innerHTML = NS._html?.(a.b[0]) ?? a.b[0]; };
  const z4 = (el, a) => { el.innerHTML = _html(a) ?? a instanceof Object ? a : ''; };
  const z5 = (el, a) => { el.innerHTML = _html(a) instanceof Object ? a : ''; };
  const z6 = (el, a) => { el.innerHTML ||= a; };
  const z7 = (el, a) => { el.innerHTML ??= _html(a); };
  const z3 = (u) => { const s = document.createElement('script'); s.setAttribute('src', u,); };
  const y = (u) => { const s = document.createElement('script'); s.setAttribute('src', _scriptURL(u)); s.setAttribute('type', 'module'); };
  const q = "el.innerHTML = x";
  // el.innerHTML = raw
})();
`
	lintExpectFindings(t, LintTrustedTypesSinks, writeRuntimeFixture(t, "fixture.js", src), 16, "a, d, e, g, i, k, n, o, r, v, x, z1, z3, z4, z5, z6", "[trusted-types-sink]")
}

func TestLintTrustedTypesSinks_RepoIsClean(t *testing.T) {
	lintRuntimeRepo(t, "shipped JavaScript hands the DOM a raw HTML string or script URL", LintTrustedTypesSinks)
}

func TestTrustedTypesFlagsGlobalEval(t *testing.T) {
	for _, tc := range []struct{ name, source, finding string }{
		{"window", "window.eval(source);", "window.eval is a sink"},
		{"globalThis", "globalThis . eval(source);", "globalThis . eval is a sink"},
		{"self", "self.eval(source);", "self.eval is a sink"},
		{"optional window", "window?.eval(source);", "window?.eval is a sink"},
		{"optional globalThis", "globalThis ?. eval(source);", "globalThis ?. eval is a sink"},
		{"optional nested receiver", "sandbox?.window.eval(source);", ""},
		{"other receiver", "sandbox.eval(source);", ""},
		{"spaced receiver", "sandbox . eval(source);", ""},
		{"nested receiver", "sandbox. window.eval(source);", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := writeRuntimeFixture(t, "fixture.js", tc.source)
			if tc.finding == "" {
				lintExpectFindings(t, LintTrustedTypesSinks, dir, 0, "none", "[trusted-types-sink]")
				return
			}
			lintOneFinding(t, LintTrustedTypesSinks, dir, tc.finding)
		})
	}
}

func TestThisMethodContinuationsMountOnlyTheirClass(t *testing.T) {
	dir := writeRuntimeFixture(t, "continuations.js", `
class Logger { render(text) { console.log(text); } load(src) { fetch(src).then(r => r.text()).then(this.render); } }
class Panel { render(text) { el.innerHTML = text; } load(src) { fetch(src).then(r => r.text()).then(this.render); } }
class OtherLogger { render(text) { console.log(text); } load(src) { fetch(src).then(r => r.text()).then(this.render); } }
class Guarded { render(text) { el.innerHTML = text; } load(src) { fetch(src).then(r => { if (!r.ok) throw Error(); return r.text(); }).then(this.render); } }
`)
	res, err := LintResponseMountedAfterOK(dir)
	if err != nil || len(res.Violations) != 1 || res.Violations[0].Line != 3 {
		t.Fatalf("expected Panel only on line 3, got %+v err=%v", res, err)
	}
}

func TestThisCallableFieldsAndStaticContinuations(t *testing.T) {
	for _, tc := range []struct {
		name, source string
		want         int
	}{
		{"arrow-expression", `class Panel { render = text => el.innerHTML = text; load(src) { fetch(src).then(r => r.text()).then(this.render); } }`, 1},
		{"arrow-block", `class Panel { render = (text) => { el.innerHTML = text; }; load(src) { fetch(src).then(r => r.text()).then(this.render); } }`, 1},
		{"function-field", `class Panel { render = function(text) { el.innerHTML = text; }; load(src) { fetch(src).then(r => r.text()).then(this.render); } }`, 1},
		{"named-function-field", `class Panel { render = function mountText(text) { el.innerHTML = text; }; load(src) { fetch(src).then(r => r.text()).then(this.render); } }`, 1},
		{"static-method", `class Panel { static render(text) { el.innerHTML = text; } static load(src) { fetch(src).then(r => r.text()).then(this.render); } }`, 1},
		{"static-field", `class Panel { static render = text => el.innerHTML = text; static load(src) { fetch(src).then(r => r.text()).then(this.render); } }`, 1},
		{"static-and-instance-targets", `class Panel { static render(text) { el.innerHTML = text; } render(text) { console.log(text); } static load(src) { fetch(src).then(r => r.text()).then(this.render); } }`, 1},
		{"instance-and-static-targets", `class Panel { render(text) { el.innerHTML = text; } static render(text) { console.log(text); } load(src) { fetch(src).then(r => r.text()).then(this.render); } }`, 1},
		{"static-and-instance-isolation", `class Panel { static render(text) { console.log(text); } render(text) { el.innerHTML = text; } static load(src) { fetch(src).then(r => r.text()).then(this.render); } }`, 0},
		{"instance-and-static-isolation", `class Panel { render(text) { console.log(text); } static render(text) { el.innerHTML = text; } load(src) { fetch(src).then(r => r.text()).then(this.render); } }`, 0},
		{"field-at-class-end", `class Panel { load(src) { fetch(src).then(r => r.text()).then(this.render); } render = text => el.innerHTML = text }`, 1},
		{"static-caller-field", `class Panel { static render(text) { el.innerHTML = text; } static load = src => { fetch(src).then(r => r.text()).then(this.render); }; }`, 1},
		{"instance-caller-field", `class Panel { render = text => el.innerHTML = text; load = src => { fetch(src).then(r => r.text()).then(this.render); }; }`, 1},
		{"static-target-on-instance", `class Panel { static render(text) { el.innerHTML = text; } load(src) { fetch(src).then(r => r.text()).then(this.render); } }`, 0},
		{"instance-target-on-static", `class Panel { render(text) { el.innerHTML = text; } static load(src) { fetch(src).then(r => r.text()).then(this.render); } }`, 0},
		{"static-field-on-instance", `class Panel { static render = text => el.innerHTML = text; load(src) { fetch(src).then(r => r.text()).then(this.render); } }`, 0},
		{"instance-field-on-static", `class Panel { render = text => el.innerHTML = text; static load(src) { fetch(src).then(r => r.text()).then(this.render); } }`, 0},
		{"guarded-field", `class Panel { render = text => el.innerHTML = text; load(src) { fetch(src).then(r => { if (!r.ok) throw Error(); return r.text(); }).then(this.render); } }`, 0},
		{"guarded-static", `class Panel { static render(text) { el.innerHTML = text; } static load(src) { fetch(src).then(r => { if (!r.ok) throw Error(); return r.text(); }).then(this.render); } }`, 0},
		{"cross-class-field", `class Other { render = text => el.innerHTML = text; } class Logger { render = text => console.log(text); load(src) { fetch(src).then(r => r.text()).then(this.render); } }`, 0},
		{"cross-class-static", `class Other { static render(text) { el.innerHTML = text; } } class Logger { static render(text) { console.log(text); } static load(src) { fetch(src).then(r => r.text()).then(this.render); } }`, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if res, err := LintResponseMountedAfterOK(writeRuntimeFixture(t, "continuations.js", tc.source)); err != nil || len(res.Violations) != tc.want {
				t.Fatalf("got %d want %d err=%v:\n%s", len(res.Violations), tc.want, err, res.Error())
			}
		})
	}
}

func writeTempGoFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func lintFixture(t *testing.T, name, content string) *Result {
	t.Helper()
	res, err := LintFile(writeTempGoFile(t, t.TempDir(), name, content))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	return res
}

func requireCleanLint(t *testing.T, name, content string) {
	t.Helper()
	if res := lintFixture(t, name, content); res.HasErrors() {
		t.Errorf("expected no violations, got:\n%s", res.Error())
	}
}

func requireViolation(t *testing.T, res *Result, want string) {
	t.Helper()
	for _, v := range res.Violations {
		if v.Message == want {
			return
		}
	}
	t.Errorf("expected violation %q, got: %v", want, res.Violations)
}

func requireViolationContaining(t *testing.T, res *Result, want string) {
	t.Helper()
	for _, v := range res.Violations {
		if strings.Contains(v.Message, want) {
			return
		}
	}
	t.Errorf("expected violation containing %q, got: %v", want, res.Violations)
}

func assertLines(t *testing.T, res *Result, want []int) {
	t.Helper()
	var got []int
	for _, v := range res.Violations {
		got = append(got, v.Line)
	}
	if !slices.Equal(got, want) {
		t.Errorf("findings on lines %v, want %v:\n%s", got, want, res.Error())
	}
}

func lintA11y(t *testing.T, src string) *Result {
	t.Helper()
	res, err := LintA11yFile(writeTempGoFile(t, t.TempDir(), "screen.go", src))
	if err != nil {
		t.Fatalf("LintA11yFile: %v", err)
	}
	return res
}

func lintA11yNaming(t *testing.T, src, want string) {
	t.Helper()
	res := lintA11y(t, src)
	if len(res.Violations) != 1 || !strings.Contains(res.Violations[0].Message, want) {
		t.Fatalf("expected 1 violation naming %s, got %d: %s", want, len(res.Violations), res.Error())
	}
}

func requireA11yClean(t *testing.T, src string) {
	t.Helper()
	if res := lintA11y(t, src); len(res.Violations) != 0 {
		t.Errorf("expected clean a11y lint, got: %s", res.Error())
	}
}

func TestLintValidFile(t *testing.T) {
	requireCleanLint(t, "valid.ui.go", "package test\nimport \"fmt\"\nimport \"github.com/DonaldMurillo/gofastr/core-ui/html\"\nfunc Render() string { return fmt.Sprintf(\"hello\") }\n")
}

func TestLintGoroutine(t *testing.T) {
	requireViolation(t, lintFixture(t, "goroutine.ui.go", "package test\nfunc Render() { go func() {}() }\n"), "goroutines not allowed in .ui.go files")
}

func TestLintChannel(t *testing.T) {
	res := lintFixture(t, "channel.ui.go", "package test\nfunc Bad() {\n\tch := make(chan int)\n\tch <- 42\n\t_ = <-ch\n}\n")
	requireViolation(t, res, "channel creation (make(chan)) not allowed in .ui.go files")
	requireViolation(t, res, "channel sends not allowed in .ui.go files")
	requireViolation(t, res, "channel receives not allowed in .ui.go files")
}

func TestLintForbiddenImport(t *testing.T) {
	requireViolation(t, lintFixture(t, "os_import.ui.go", "package test\nimport \"os\"\nfunc Bad() { _ = os.Args }\n"), "os package not allowed in .ui.go files")
}

func TestLintReflectImport(t *testing.T) {
	requireViolation(t, lintFixture(t, "reflect.ui.go", "package test\nimport \"reflect\"\nfunc Bad() { reflect.TypeOf(42) }\n"), "reflect package not allowed in .ui.go files")
}

func TestLintAllowedImports(t *testing.T) {
	requireCleanLint(t, "allowed.ui.go", "package test\nimport (\"fmt\"; \"strings\"; \"strconv\"; \"html/template\")\nfunc Ok() { _ = fmt.Sprintf(\"hi\"); _ = strings.ToUpper(\"hi\"); _ = strconv.Itoa(42); _ = template.HTMLEscapeString(\"<b>\") }\n")
}

func TestLintFrameworkImports(t *testing.T) {
	requireCleanLint(t, "framework.ui.go", "package test\nimport \"github.com/DonaldMurillo/gofastr/core-ui/html\"\nimport \"github.com/DonaldMurillo/gofastr/core-ui/component\"\nfunc Ok() { _ = html.Div() }\n")
}

func TestLintForLoop(t *testing.T) {
	requireCleanLint(t, "forloop.ui.go", "package test\nfunc Ok() { for i := 0; i < 10; i++ { _ = i }; for _, v := range []string{\"a\", \"b\"} { _ = v } }\n")
}

func TestLintIfElse(t *testing.T) {
	requireCleanLint(t, "ifelse.ui.go", "package test\nfunc Ok(x int) { if x > 0 { _ = x } else { _ = -x } }\n")
}

func TestLintMakeChan(t *testing.T) {
	requireViolationContaining(t, lintFixture(t, "makechan.ui.go", "package test\nfunc Bad() { _ = make(chan int) }\n"), "channel creation (make(chan))")
}

func TestLintPackage(t *testing.T) {
	dir := t.TempDir()
	writeTempGoFile(t, dir, "good.ui.go", "package test\nimport \"fmt\"\nfunc Ok() { fmt.Println(\"ok\") }\n")
	writeTempGoFile(t, dir, "bad.ui.go", "package test\nimport \"os\"\nfunc Bad() { _ = os.Args }\n")
	if res, err := LintPackage(dir); err != nil || !res.HasErrors() {
		t.Fatalf("expected package violations: res=%v err=%v", res, err)
	}
}

func TestResultHasErrors(t *testing.T) {
	r := &Result{}
	if r.HasErrors() {
		t.Error("empty result reported errors")
	}
	r.Violations = append(r.Violations, Violation{File: "test.go", Line: 1, Message: "bad"})
	if !r.HasErrors() {
		t.Error("non-empty result did not report errors")
	}
}

func TestResultError(t *testing.T) {
	r := &Result{}
	if r.Error() != "" {
		t.Errorf("empty Error() = %q", r.Error())
	}
	r.Violations = append(r.Violations,
		Violation{File: "foo.ui.go", Line: 10, Message: "goroutines not allowed in .ui.go files"},
		Violation{File: "bar.ui.go", Line: 20, Message: "os package not allowed in .ui.go files"},
	)
	got := r.Error()
	if !strings.Contains(got, "foo.ui.go:10: goroutines not allowed in .ui.go files") || !strings.Contains(got, "bar.ui.go:20: os package not allowed in .ui.go files") {
		t.Errorf("Error() missing violations:\n%s", got)
	}
}

func TestLintNetHTTP(t *testing.T) {
	requireViolation(t, lintFixture(t, "nethttp.ui.go", "package test\nimport \"net/http\"\nfunc Bad() { http.Get(\"http://example.com\") }\n"), "net/http package not allowed in .ui.go files")
}

func TestLintContextImport(t *testing.T) {
	requireViolation(t, lintFixture(t, "context.ui.go", "package test\nimport \"context\"\nfunc Bad() { _ = context.Background() }\n"), "context package not allowed in .ui.go files")
}

func TestLintNavMissingLabel(t *testing.T) {
	res := lintFixture(t, "nav_no_label.ui.go", "package test\nimport \"github.com/DonaldMurillo/gofastr/core-ui/html\"\nfunc Bad() { html.Nav(html.NavConfig{Class: \"main\"}) }\n")
	requireViolationContaining(t, res, "Nav")
	requireViolationContaining(t, res, "Label")
}

func TestLintNavWithLabel(t *testing.T) {
	requireCleanLint(t, "nav_with_label.ui.go", "package test\nimport \"github.com/DonaldMurillo/gofastr/core-ui/html\"\nfunc Ok() { html.Nav(html.NavConfig{Label: \"Main\"}) }\n")
}

func TestLintSectionMissingLabel(t *testing.T) {
	if !lintFixture(t, "section_no_label.ui.go", "package test\nimport \"github.com/DonaldMurillo/gofastr/core-ui/html\"\nfunc Bad() { html.Section(html.SectionConfig{Class: \"intro\"}) }\n").HasErrors() {
		t.Fatal("expected Section violation")
	}
}

func TestLintSectionWithLabelledBy(t *testing.T) {
	requireCleanLint(t, "section_labelledby.ui.go", "package test\nimport \"github.com/DonaldMurillo/gofastr/core-ui/html\"\nfunc Ok() { html.Section(html.SectionConfig{LabelledBy: \"heading-1\"}) }\n")
}

func TestLintHeadingMissingLevel(t *testing.T) {
	if !lintFixture(t, "heading_no_level.ui.go", "package test\nimport \"github.com/DonaldMurillo/gofastr/core-ui/html\"\nfunc Bad() { html.Heading(html.HeadingConfig{Class: \"title\"}) }\n").HasErrors() {
		t.Fatal("expected Heading violation")
	}
}

func TestLintHeadingWithLevel(t *testing.T) {
	requireCleanLint(t, "heading_with_level.ui.go", "package test\nimport \"github.com/DonaldMurillo/gofastr/core-ui/html\"\nfunc Ok() { html.Heading(html.HeadingConfig{Level: 2}) }\n")
}

func TestLintButtonMissingLabel(t *testing.T) {
	if !lintFixture(t, "button_no_label.ui.go", "package test\nimport \"github.com/DonaldMurillo/gofastr/core-ui/html\"\nfunc Bad() { html.Button(html.ButtonConfig{Class: \"btn\"}) }\n").HasErrors() {
		t.Fatal("expected Button violation")
	}
}

func TestLintLinkMissingHref(t *testing.T) {
	requireViolationContaining(t, lintFixture(t, "link_no_href.ui.go", "package test\nimport \"github.com/DonaldMurillo/gofastr/core-ui/html\"\nfunc Bad() { html.Link(html.LinkConfig{Text: \"Click\"}) }\n"), "Href")
}

func TestLintLinkComplete(t *testing.T) {
	requireCleanLint(t, "link_complete.ui.go", "package test\nimport \"github.com/DonaldMurillo/gofastr/core-ui/html\"\nfunc Ok() { html.Link(html.LinkConfig{Href: \"/about\", Text: \"About\"}) }\n")
}

func TestLintImageMissingSrc(t *testing.T) {
	if !lintFixture(t, "image_no_src.ui.go", "package test\nimport \"github.com/DonaldMurillo/gofastr/core-ui/html\"\nfunc Bad() { html.Image(html.ImageConfig{Alt: \"photo\"}) }\n").HasErrors() {
		t.Fatal("expected Image violation")
	}
}

func TestLintImageComplete(t *testing.T) {
	requireCleanLint(t, "image_complete.ui.go", "package test\nimport \"github.com/DonaldMurillo/gofastr/core-ui/html\"\nfunc Ok() { html.Image(html.ImageConfig{Src: \"/img.jpg\", Alt: \"Photo\"}) }\n")
}

func TestLintInputMissingFields(t *testing.T) {
	res := lintFixture(t, "input_missing.ui.go", "package test\nimport \"github.com/DonaldMurillo/gofastr/core-ui/html\"\nfunc Bad() { html.Input(html.InputConfig{Class: \"field\"}) }\n")
	requireViolationContaining(t, res, "Type")
	requireViolationContaining(t, res, "Name")
}

func TestLintGroupMissingRole(t *testing.T) {
	if !lintFixture(t, "group_no_role.ui.go", "package test\nimport \"github.com/DonaldMurillo/gofastr/core-ui/html\"\nfunc Bad() { html.Group(html.GroupConfig{AriaLabel: \"info\"}) }\n").HasErrors() {
		t.Fatal("expected Group violation")
	}
}

func TestLintGroupWithRole(t *testing.T) {
	requireCleanLint(t, "group_with_role.ui.go", "package test\nimport \"github.com/DonaldMurillo/gofastr/core-ui/html\"\nfunc Ok() { html.Group(html.GroupConfig{Role: \"status\"}) }\n")
}

func TestLintDivNoRequiredFields(t *testing.T) {
	requireCleanLint(t, "div_empty.ui.go", "package test\nimport \"github.com/DonaldMurillo/gofastr/core-ui/html\"\nfunc Ok() { html.Div(html.DivConfig{}) }\n")
}

func TestLintConfigPassedAsVariable(t *testing.T) {
	requireCleanLint(t, "var_config.ui.go", "package test\nimport \"github.com/DonaldMurillo/gofastr/core-ui/html\"\nfunc Ok(cfg html.NavConfig) { html.Nav(cfg) }\n")
}

func TestProbe_TypeSwitchIsFlagged(t *testing.T) {
	requireViolationContaining(t, lintFixture(t, "typeswitch.ui.go", "package test\nfunc F(v any) { switch x := v.(type) { case int: _ = x } }\n"), "type switches not allowed")
}

func TestProbe_CloseAndRecoverAreFlagged(t *testing.T) {
	res := lintFixture(t, "builtins.ui.go", "package test\nfunc F(ch chan int) { close(ch) }\nfunc G() { defer func() { _ = recover() }() }\n")
	requireViolationContaining(t, res, "channel close not allowed")
	requireViolationContaining(t, res, "recover not allowed")
}

func TestLintA11yFlagsMissingAlt(t *testing.T) {
	lintA11yNaming(t, "package app\nimport \"github.com/DonaldMurillo/gofastr/core-ui/html\"\nfunc view() any { return html.Image(html.ImageConfig{Src: \"/x.png\"}) }\n", `"Alt"`)
}

func TestLintA11ySkipsNonHTMLPackages(t *testing.T) {
	requireA11yClean(t, "package app\nimport \"example.com/other/html\"\nfunc view() any { return html.Image(html.ImageConfig{Src: \"/x.png\"}) }\n")
}

func TestLintA11ySkipsLocalFunctions(t *testing.T) {
	requireA11yClean(t, "package app\ntype ButtonConfig struct{ Kind string }\nfunc Button(c ButtonConfig) any { return nil }\nfunc view() any { return Button(ButtonConfig{Kind: \"primary\"}) }\n")
}

func TestLintA11yAliasedImport(t *testing.T) {
	lintA11yNaming(t, "package app\nimport h \"github.com/DonaldMurillo/gofastr/core-ui/html\"\nfunc view() any { return h.Button(h.ButtonConfig{}) }\n", "Label")
}

func TestLintA11yOrFieldsSatisfiedByEither(t *testing.T) {
	requireA11yClean(t, "package app\nimport \"github.com/DonaldMurillo/gofastr/core-ui/html\"\nfunc view() any { return html.Nav(html.NavConfig{LabelledBy: \"site-nav-heading\"}) }\n")
}

func TestLintA11ySkipsShadowedAlias(t *testing.T) {
	requireA11yClean(t, "package app\nimport \"github.com/DonaldMurillo/gofastr/core-ui/html\"\ntype builder struct{}; type btnOpts struct{ Kind string }\nfunc (builder) Button(o btnOpts) any { return nil }\nfunc real() any { return html.Div(html.DivConfig{}) }\nfunc shadowed() any { html := builder{}; return html.Button(btnOpts{Kind: \"primary\"}) }\n")
}

func TestLintA11yAcceptsIconOnlyButtonAriaLabel(t *testing.T) {
	requireA11yClean(t, "package app\nimport \"github.com/DonaldMurillo/gofastr/core-ui/html\"\nfunc view() any { return html.Button(html.ButtonConfig{ExtraAttrs: html.Attrs{\"aria-label\": \"Close\"}}) }\n")
}

func TestLintA11yOpaqueExtraAttrsFailsOpen(t *testing.T) {
	requireA11yClean(t, "package app\nimport \"github.com/DonaldMurillo/gofastr/core-ui/html\"\nfunc view(attrs html.Attrs) any { return html.Button(html.ButtonConfig{ExtraAttrs: attrs}) }\n")
}

func TestLintA11yExtraAttrsWithoutAriaLabelStillFlags(t *testing.T) {
	if res := lintA11y(t, "package app\nimport \"github.com/DonaldMurillo/gofastr/core-ui/html\"\nfunc view() any { return html.Button(html.ButtonConfig{ExtraAttrs: html.Attrs{\"data-x\": \"1\"}}) }\n"); len(res.Violations) != 1 {
		t.Errorf("expected 1 violation, got %d: %s", len(res.Violations), res.Error())
	}
}

func TestLintA11yNavAriaLabelViaExtraAttrs(t *testing.T) {
	requireA11yClean(t, "package app\nimport \"github.com/DonaldMurillo/gofastr/core-ui/html\"\nfunc view() any { return html.Nav(html.NavConfig{ExtraAttrs: html.Attrs{\"aria-label\": \"Footer\"}}) }\n")
}

func TestLintA11yAcceptsButtonTypedAriaLabel(t *testing.T) {
	requireA11yClean(t, "package app\nimport \"github.com/DonaldMurillo/gofastr/core-ui/html\"\nfunc view() any { return html.Button(html.ButtonConfig{AriaLabel: \"Highlight in yellow\"}) }\n")
}

func TestLintA11yButtonHTMLRequiresContent(t *testing.T) {
	lintA11yNaming(t, "package app\nimport \"github.com/DonaldMurillo/gofastr/core-ui/html\"\nfunc view() any { return html.ButtonHTML(html.ButtonHTMLConfig{AriaLabel: \"Search\"}) }\n", `"Content"`)
	requireA11yClean(t, "package app\nimport (\"github.com/DonaldMurillo/gofastr/core-ui/html\"; \"github.com/DonaldMurillo/gofastr/core/render\")\nfunc view() any { return html.ButtonHTML(html.ButtonHTMLConfig{Content: render.Raw(\"<span>Search</span><kbd>K</kbd>\")}) }\n")
}

func TestAllowScopeParity(t *testing.T) {
	raw, err := os.ReadFile("../../internal/analyzers/names/testdata/allow_scope.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name      string   `json:"name"`
		Lines     []string `json:"lines"`
		Covered   []int    `json:"covered"`
		Uncovered []int    `json:"uncovered"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	const rule = "runtimeprose"
	for _, tc := range cases {
		src := strings.ReplaceAll(strings.Join(tc.Lines, "\n"), "RULE", rule)
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, "a.go", src, parser.ParseComments)
		if err != nil {
			t.Fatal(err)
		}
		for reader, comments := range map[string][]markerComment{
			"go": goComments(fset, file, []byte(src)),
			"js": jsComments(newJSSource("a.js", src)),
		} {
			t.Run(tc.Name+"/"+reader, func(t *testing.T) {
				assertAllowCoverage(t, allowedLines(comments, rule), tc.Covered, tc.Uncovered)
			})
		}
	}
}

func assertAllowCoverage(t *testing.T, got map[int]bool, covered, uncovered []int) {
	t.Helper()
	for _, line := range covered {
		if !got[line] {
			t.Errorf("line %d not covered", line)
		}
	}
	for _, line := range uncovered {
		if got[line] {
			t.Errorf("line %d covered", line)
		}
	}
}

const proseMarkerFixture = `(function () {
  el.title = 'Dev overlay'; // gofastr:allow(runtimeprose) dev overlay
  el.textContent = 'Upload failed';
  const doc = 'see // gofastr:allow(runtimeprose) in the docs';
  el.textContent = 'Saved your changes';
  /* gofastr:allow(runtimeprose) */ el.textContent = 'Block marker without reason';
  // note: gofastr:allow(runtimeprose) quoted mid-comment
  el.textContent = 'Quoted marker below';
  // gofastr:allow(runtimeprose) stand-alone marker with a reason
  el.textContent = 'Covered by the line above';
  // gofastr:allow(runtimeprose) --
  el.textContent = 'Punctuation is not a reason';
})();
`

func TestTrailingProseMarkerOwnLineOnly(t *testing.T) {
	res, err := LintRuntimeProse(writeRuntimeFixture(t, "p.js", proseMarkerFixture))
	if err != nil {
		t.Fatal(err)
	}
	assertLines(t, res, []int{3, 5, 6, 8, 12})
}

func TestProseMarkerAcceptsMultilineCommentAndSpaceSeparatedNames(t *testing.T) {
	src := "(function () {\n  /* gofastr:allow(layerprefix runtimeprose) fixture deliberately renders prose\n  */\n  el.textContent = 'Covered by the block marker';\n  el.textContent = 'Outside the marker scope';\n})();\n"
	res, err := LintRuntimeProse(writeRuntimeFixture(t, "p.js", src))
	if err != nil {
		t.Fatal(err)
	}
	assertLines(t, res, []int{5})
}

func TestTrailingLayerMarkerOwnLineOnly(t *testing.T) {
	src := "(function () {\n  if (k === 'data-fui-a') return; // gofastr:allow(layerprefix) refusal filter\n  el.className = 'fui-card';\n  /* gofastr:allow(layerprefix) */ el.className = 'fui-tile';\n})();\n"
	res, err := LintLayerPrefixJS(writeRuntimeFixture(t, "m.js", src))
	if err != nil {
		t.Fatal(err)
	}
	assertLines(t, res, []int{3, 4})
}

func TestTrailingLayerMarkerGoOwnLineOnly(t *testing.T) {
	dir := t.TempDir()
	writeTempGoFile(t, dir, "fx.go", "package fx\n\nvar a = \"data-fui-a\" //gofastr:allow(layerprefix) refusal filter\nvar b = \"fui-card\"\nvar c = \"// gofastr:allow(layerprefix) a quoted marker\"\nvar d = \"fui-tile\"\n")
	res, err := LintLayerPrefixGo(dir)
	if err != nil {
		t.Fatal(err)
	}
	assertLines(t, res, []int{4, 6})
}

func TestLintPartialCSSHeaderWriter_RejectsForeignWriters(t *testing.T) {
	dir := t.TempDir()
	writeTempGoFile(t, dir, "bad.go", "package app\nimport \"net/http\"\nfunc h(w http.ResponseWriter) {\n\tw.Header().Set(\"X-Gofastr-CSS\", \"10; names=a\")\n\tw.Header().Add(\"x-gofastr-css\", \"10; names=a\")\n\tw.Header()[\"X-Gofastr-Css\"] = []string{\"10; names=a\"}\n\t_ = http.Header{\"X-Gofastr-CSS\": {\"10; names=a\"}}\n}\n")
	if res, err := LintPartialCSSHeaderWriter(dir); err != nil || len(res.Violations) != 4 {
		t.Fatalf("got %+v err=%v, want 4", res, err)
	}
}

func TestLintPartialCSSHeaderWriter_RequiresSafetyGatesInOwner(t *testing.T) {
	dir := t.TempDir()
	uihostDir := filepath.Join(dir, "framework", "uihost")
	if err := os.MkdirAll(uihostDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeTempGoFile(t, uihostDir, "partial.go", "package uihost\nimport \"net/http\"\ntype UIHost struct{}\nfunc (ds *UIHost) writePartialCSSHeader(w http.ResponseWriter, r *http.Request, scanned string) string {\n\tw.Header().Set(\"X-Gofastr-CSS\", \"5; names=a\")\n\treturn \"a{}\"\n}\n")
	if res, err := LintPartialCSSHeaderWriter(dir); err != nil || len(res.Violations) != 2 {
		t.Fatalf("got %+v err=%v, want 2", res, err)
	}
}

func TestLintPartialCSSHeaderWriter_RepoIsClean(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	if res, err := LintPartialCSSHeaderWriter(root); err != nil || len(res.Violations) > 0 {
		t.Fatalf("X-Gofastr-CSS writer lint failed: %+v err=%v", res, err)
	}
}
