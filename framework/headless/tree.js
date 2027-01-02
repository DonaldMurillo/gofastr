// headless-tree: WAI-ARIA tree keyboard contract on [data-hui-tree].
(() => {
  'use strict';
  const D = document, N = 'headless-tree', NS = window.__gofastr ||= {};
  if (NS.loadedModules && Object.prototype.hasOwnProperty.call(NS.loadedModules, N)) return;
  (NS.loadedModules ||= {})[N] = true;

  const T = '[role="treeitem"]', T0 = T + '[tabindex="0"]', G = '[data-hui-tree-toggle]',
    R = '[data-hui-tree]', A = 'aria-expanded', X = 'tabindex', S = ':scope>', GR = S + '[role="group"]',
    DW = S + 'div', ga = (e, a) => e.getAttribute(a), sa = (e, a, v) => e.setAttribute(a, v),
    qs = (e, s) => e.querySelector(s), qsa = (e, s) => e.querySelectorAll(s),
    cl = (e, s) => e?.closest?.(s), on = (e, f) => D.addEventListener(e, f), st = new Map(),
    rov = (tr, it) => { qsa(tr, T0).forEach((n) => sa(n, X, '-1')); sa(it, X, '0'); },
    foc = (tr, it) => { rov(tr, it); it.focus(); },
    setOpen = (it, o, g = qs(it, GR)) => { sa(it, A, o); g?.toggleAttribute('hidden', !o); };

  on('click', (e) => {
    const t = e.target, it = cl(t, T), tr = cl(it, R);
    if (!it) return;
    if (cl(t, G)) {
      const cur = ga(it, A);
      if (!cur) return;
      const o = cur !== 'true';
      setOpen(it, o);
      tr?.id && it.id && st.set(tr.id + '\0' + it.id, o);
      tr ? foc(tr, it) : it.focus();
      return;
    }
    const r = tr && qs(it, DW);
    if (!tr || r && !r.contains(t)) return;
    rov(tr, it);
    if (!cl(t, 'a,button,input,select,textarea')) {
      const tg = ga(it, A) && qs(it, G);
      tg ? tg.click() : it.focus();
    }
  });

  const rowsOf = (tr) => [...qsa(tr, T)].filter((n) => {
    const h = cl(n.parentElement, '[hidden]');
    return !h || !tr.contains(h);
  });

  const lbl = (e) => {
    let s = '';
    for (const n of e.childNodes) {
      s += n.nodeType - 3 ? n.nodeType - 1 || ga(n, 'aria-hidden') === 'true' ? '' : lbl(n) : n.nodeValue;
    }
    return s.trim().toLowerCase();
  };

  let buf = '', at = 0;
  on('keydown', (e) => {
    if (e.isComposing) return;
    const it = cl(e.target, T), tr = cl(it, R);
    if (!tr) return;
    const rows = rowsOf(tr), idx = rows.indexOf(it);
    if (idx < 0) return;
    const exp = ga(it, A), k = e.key,
      go = (n) => n && (e.preventDefault(), foc(tr, n)),
      flip = (v) => { e.preventDefault(); const g = qs(it, G); g ? g.click() : sa(it, A, v); };
    if (k === 'Enter' || k === ' ') {
      e.preventDefault();
      const rl = qs(it, DW + '>a[href],' + S + 'a[href]');
      if (k === 'Enter' && rl) return rl.click();
      return exp ? flip(exp !== 'true') : qs(it, 'a,button')?.click();
    }
    if (NS._modKey?.(e)) return;
    const to = { ArrowDown: idx + 1, ArrowUp: idx - 1, Home: 0, End: rows.length - 1 }[k];
    if (to !== undefined) return go(rows[Math.max(0, Math.min(rows.length - 1, to))]);
    if (k === 'ArrowRight' || k === 'ArrowLeft') {
      if ((k === 'ArrowRight') !== (getComputedStyle(it).direction === 'rtl')) {
        if (exp) exp === 'false' ? flip(true) : go(qs(it, GR + '>' + T));
      } else {
        exp === 'true' ? flip(false) : go(cl(it.parentElement, T));
      }
      return;
    }
    if (k.length === 1) {
      const now = Date.now(), lo = k.toLowerCase();
      buf = now - at > 800 ? lo : buf + lo;
      at = now;
      const q = /^(.)\1+$/.test(buf) ? buf[0] : buf;
      for (let i = 1; i <= rows.length; i++) {
        const c = rows[(idx + i) % rows.length];
        if (lbl(c).startsWith(q)) return go(c);
      }
    }
  });

  const rest = (tr, fb) => {
    if (tr.id) for (const it of qsa(tr, T + '[id][' + A + ']')) {
      const o = st.get(tr.id + '\0' + it.id), g = qs(it, GR);
      if (o == null || !o && qs(it, '[aria-selected="true"]') || o && g && ga(g, 'data-cui-signal') != null && !g.children.length) continue;
      setOpen(it, o, g);
    }
    const r = rowsOf(tr);
    r[0] && !r.includes(qs(tr, T0)) && rov(tr, r.includes(fb) ? fb : r[0]);
  };

  (NS._moduleScanners ||= {})[N] = (r) => {
    const s = r?.querySelectorAll ? r : D, p = cl(s, R);
    p ? rest(p, cl(s, T)) : qsa(s, R).forEach(rest);
  };
})();
