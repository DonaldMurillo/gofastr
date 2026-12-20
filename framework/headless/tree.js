// headless-tree: WAI-ARIA tree keyboard contract on [data-hui-tree].
(() => {
  'use strict';
  const D = document, N = 'headless-tree', NS = window.__gofastr ||= {};
  if (NS.loadedModules && Object.prototype.hasOwnProperty.call(NS.loadedModules, N)) return;
  (NS.loadedModules ||= {})[N] = true;

  const TI = '[role="treeitem"]', TG = '[data-hui-tree-toggle]', TR = '[data-hui-tree]',
    AE = 'aria-expanded', TX = 'tabindex', GR = ':scope>[role="group"]',
    ga = (e, a) => e.getAttribute(a), sa = (e, a, v) => e.setAttribute(a, v),
    qs = (e, s) => e.querySelector(s), qsa = (e, s) => e.querySelectorAll(s),
    cl = (e, s) => e?.closest?.(s), st = new Map();

  const rov = (tr, it) => {
    qsa(tr, TI + '[tabindex="0"]').forEach((n) => sa(n, TX, '-1'));
    sa(it, TX, '0');
  };
  const foc = (tr, it) => { rov(tr, it); it.focus(); };
  const setOpen = (it, open, g = qs(it, GR)) => {
    sa(it, AE, open ? 'true' : 'false');
    g?.toggleAttribute('hidden', !open);
  };

  D.addEventListener('click', (e) => {
    const it = cl(e.target, TI);
    if (!it) return;
    const tr = cl(it, TR);
    if (cl(e.target, TG)) {
      const cur = ga(it, AE);
      if (cur === null) return;
      const open = cur !== 'true';
      setOpen(it, open);
      if (tr?.id && it.id) st.set(tr.id + '\0' + it.id, open);
      tr ? foc(tr, it) : it.focus();
      return;
    }
    if (!tr) return;
    rov(tr, it);
    if (!cl(e.target, 'a,button,input,select,textarea')) {
      const tg = ga(it, AE) !== null && qs(it, TG);
      tg ? tg.click() : it.focus();
    }
  });

  const rowsOf = (tr) => [...qsa(tr, TI)].filter((n) => {
    const h = cl(n.parentElement, '[hidden]');
    return !h || !tr.contains(h);
  });

  const lbl = (el) => {
    let s = '';
    for (const n of el.childNodes) {
      s += n.nodeType === 3 ? n.nodeValue : n.nodeType === 1 && ga(n, 'aria-hidden') !== 'true' ? lbl(n) : '';
    }
    return s.trim().toLowerCase();
  };

  let buf = '', at = 0;
  D.addEventListener('keydown', (e) => {
    const it = cl(e.target, TI), tr = cl(it, TR);
    if (!tr) return;
    const rows = rowsOf(tr), idx = rows.indexOf(it);
    if (idx < 0) return;
    const exp = ga(it, AE), leaf = exp === null, k = e.key;
    const flip = (v) => { const tg = qs(it, TG); tg ? tg.click() : sa(it, AE, v); };
    const to = { ArrowDown: idx + 1, ArrowUp: idx - 1, Home: 0, End: rows.length - 1 }[k];
    if (to !== undefined) { e.preventDefault(); return foc(tr, rows[Math.max(0, Math.min(rows.length - 1, to))]); }
    if (k === 'ArrowRight' || k === 'ArrowLeft') {
      if ((k === 'ArrowRight') !== (getComputedStyle(it).direction === 'rtl')) {
        if (leaf) return;
        if (exp === 'false') { e.preventDefault(); return flip('true'); }
        const c = qs(it, GR + '>' + TI);
        if (c) { e.preventDefault(); foc(tr, c); }
      } else {
        if (!leaf && exp === 'true') { e.preventDefault(); return flip('false'); }
        const p = cl(it.parentElement, TI);
        if (p) { e.preventDefault(); foc(tr, p); }
      }
      return;
    }
    if (k === 'Enter' || k === ' ') {
      e.preventDefault();
      const rl = qs(it, ':scope>div>a[href],:scope>a[href]');
      if (k === 'Enter' && rl) return rl.click();
      if (!leaf) return flip(exp === 'true' ? 'false' : 'true');
      qs(it, 'a,button')?.click();
      return;
    }
    if (k.length === 1 && !e.ctrlKey && !e.metaKey && !e.altKey) {
      const now = Date.now();
      if (now - at > 800) buf = '';
      at = now;
      buf += k.toLowerCase();
      const q = [...buf].every((c) => c === buf[0]) ? buf[0] : buf;
      for (let i = 1; i <= rows.length; i++) {
        const c = rows[(idx + i) % rows.length];
        if (lbl(c).startsWith(q)) { e.preventDefault(); foc(tr, c); return; }
      }
    }
  });

  const rest = (tr) => {
    if (!tr.id) return;
    for (const it of qsa(tr, TI + '[id][' + AE + ']')) {
      const open = st.get(tr.id + '\0' + it.id);
      if (open === undefined || (!open && qs(it, '[aria-selected="true"]'))) continue;
      const g = qs(it, GR);
      if (open && g && ga(g, 'data-cui-signal') !== null && !g.children.length) continue;
      setOpen(it, open, g);
    }
  };

  const scan = (r) => {
    const sc = r?.querySelectorAll ? r : D;
    if (sc.matches?.(TR)) rest(sc);
    qsa(sc, TR).forEach(rest);
  };
  (NS._moduleScanners ||= {})[N] = scan;
})();
