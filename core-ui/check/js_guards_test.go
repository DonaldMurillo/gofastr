package check

import (
	"os"
	"path/filepath"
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

//gofastr:test-reads core-ui/runtime/
//gofastr:test-reads *.js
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

//gofastr:test-reads core-ui/runtime/
//gofastr:test-reads *.js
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

//gofastr:test-reads core-ui/runtime/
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

//gofastr:test-reads core-ui/runtime/
//gofastr:test-reads *.js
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

//gofastr:test-reads core-ui/runtime/
//gofastr:test-reads *.js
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

//gofastr:test-reads core-ui/runtime/
//gofastr:test-reads *.js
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
