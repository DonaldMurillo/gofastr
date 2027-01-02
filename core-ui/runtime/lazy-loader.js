// GoFastr lazy runtime loader.
(() => {
  'use strict';
  const D = document, W = window, el = D.currentScript, EP = Element.prototype, FP = HTMLFormElement.prototype;
  const ga = (n, k) => EP.getAttribute.call(n, k);
  const mode = el && ga(el, 'data-cui-lazy') || '';
  if (!/^(interaction|hover|visible|idle)$/.test(mode)) return;

  const rid = ga(el, 'data-cui-hydration-root') || '';
  const so = (u) => { try { return new URL(u, location.href).origin === location.origin; } catch { return false; } };
  let op = '';
  try { op = new URL(el.src, location.href).pathname; } catch {}
  const pfx = op.endsWith('/__gofastr/lazy.js') ? op.slice(0, -7) : '/__gofastr/';
  const SEG = /^[\w.-]+(?:\/[\w.-]+)*\.js(?:\?[^"'<>#\s]*)?$/, DOT = /(?:^|\/)\.\.?(?:\/|$)/;
  const srcs = (ga(el, 'data-cui-lazy-scripts') || '').trim().split(/\s+/).filter((u) => {
    const rel = u.startsWith(pfx) ? u.slice(pfx.length) : '';
    return !!rel && SEG.test(rel) && !DOT.test(rel.split('?')[0]) && so(u);
  });
  if (!srcs.length) return;

  let _tp = W.__gofastr_tp;
  if (!_tp?.createHTML || !_tp?.createScriptURL) {
    try { _tp = W.__gofastr_tp = trustedTypes.createPolicy('gofastr', { createHTML: String, createScriptURL: String }); } catch {}
  }
  const _su = (u) => _tp?.createScriptURL(u) ?? u;

  const isE = (n) => n instanceof Element;
  const asE = (n) => isE(n) ? n : n?.parentElement;
  const cl = (n, s) => (n = asE(n)) && s ? EP.closest.call(n, s) : null;
  const mt = (n, s) => EP.matches.call(n, s);
  const qa = (s) => D.querySelectorAll(s);
  const lo = (s) => (s || '').toLowerCase();
  const warn = (e) => console.warn('[gofastr/lazy]', e);
  const gp = (P, k, n) => Object.getOwnPropertyDescriptor(P, k).get.call(n);
  const cn = (n) => gp(Node.prototype, 'isConnected', n);
  const js = (id) => { try { return JSON.parse(D.getElementById(id)?.textContent || 'null'); } catch { return null; } };
  const bh = () => (rid ? js('gofastr-root-behaviors') : (W.__gofastr_behaviors || js('gofastr-behaviors'))) || {};
  const inS = (sc, n) => sc.contains(n);
  const hu = (n, sc) => {
    for (; n && inS(sc, n); n = n.parentElement) for (const a of n.attributes || []) if (a.name.startsWith('data-hui-')) return n;
  };
  const jf = (f, sub) => {
    const fa = (k, v) => (isE(sub) && (v = ga(sub, 'form' + k)) != null ? v : ga(f, k)) || '';
    const b = qa('base[target]')[0], tgt = lo(fa('target') || b && ga(b, 'target'));
    return (!tgt || tgt === '_self') && lo(fa('method')) !== 'dialog' && sub?.type !== 'image' &&
      lo(fa('enctype')) === 'application/json' && so(fa('action') || location.href);
  };
  const IN = 'input,select,textarea', ms = (t) => t.type === 'select-multiple';
  const sp = (t) => (ms(t) ? [...t.options].map((o) => o.selected) : t.type === 'file' ? [...t.files] : [t.value, t.checked]);
  const sn = (els) => new Map(els.map((c) => [c, sp(c)]));
  const fs = (n) => sn([...(n instanceof HTMLFormElement ? gp(FP, 'elements', n) : [n, ...n.querySelectorAll('*')])].filter((c) => mt(c, IN) && !/^(button|submit|reset|image)$/.test(c.type)));
  // A radio takes its group with it: checking one unchecks the others.
  const ts = (t) => sn(t.type === 'radio' && t.name ? [...D.getElementsByName(t.name)].filter((c) => c.form === t.form) : [t]);
  const CF = '[data-cui-confirm]';
  const ic = (n) => isE(n) && mt(n, CF);
  const eq = (a, b) => a && b && a.length === b.length && a.every((v, j) => v === b[j]);
  const rs = (t, s) => {
    if (ms(t)) [...t.options].forEach((o, j) => { o.selected = !!s[j]; });
    else if (t.type !== 'file') { if (t.value !== s[0]) t.value = s[0]; if (t.checked !== s[1]) t.checked = s[1]; }
  };
  const sf = (it) => { try { FP.requestSubmit.call(it.t, it.s?.form === it.t ? it.s : undefined); } catch {} };

  const at = (p, s) => s.split(' ').map((k) => '[' + p + k + ']').join(',');
  const rl = (s) => at('role=', s);
  const RP = '[data-cui-rpc],[data-kiln-tool]', RC = ':is(' + RP + '):not(form)', ACT = RP + ',[data-action]', TAG = '[data-hui-tag-input-field]';
  const MR = rl('menuitem menuitemradio menuitemcheckbox');
  const RL = rl('tab option treeitem') + ',' + MR;
  const CS = ACT + ',' + at('data-cui-', 'signal-set signal-inc signal-toggle open toast dropdown fill-input action') + ',[data-fui-lightbox]';
  const CT = RL + ',button,' + rl('button switch checkbox radio') + ',[data-hui-table-row-click]';
  const HK = '[data-cui-clear-on-esc],form[data-cui-submit-on-enter]';
  const HI = at('data-cui-', 'persist-storage disable-when-invalid');
  const LR = /^(Arrow(Left|Right)|Home|End)$/;
  // The keys each control's own module acts on. 1 is a text field, which takes
  // them with any modifier; 2 ignores Shift too.
  const KT = [
    ['[role=tab],[role=separator][aria-orientation=vertical]', LR],
    ['[data-hui-carousel-track]', LR, 2],
    ['[role=separator]:not([aria-orientation=vertical])', /^(Arrow(Up|Down)|Home|End)$/],
    ['[role=separator],[role=treeitem]', /^( |Enter)$/],
    ['[role=treeitem],' + MR, /^(Arrow.+|Home|End|[^ ])$/],
    ['a[role^=menuitem]', /^ $/],
    ['[role=radio],[data-hui-date]', /^(Arrow.+|Home|End)$/],
    ['[data-hui-date]', /^Page/],
    ['[role=combobox]', /^(Arrow(Up|Down)|Enter)$/, 1],
    [TAG, /^Enter$/, 1],
  ];
  const SS = ACT + ',' + at('data-cui-', 'spa confirm') + ',' + at('data-action-', 'submit type="submit"') + ',[data-fui-local-form]';
  const IS = '[data-bind],' + HI + ',[data-cui-autogrow],' + at('data-action-', 'input change type="input" type="change"') + ',[data-cui-rpc][data-cui-rpc-trigger="input"]';
  const PS = '[role=separator],' + at('data-hui-', 'sortable-item carousel-track copy');
  const SH = at('data-hui-shortcut-', 'focus click');
  const NR = RL + ',[role=radio],[data-hui-date]';
  const CB = rl('tree tablist menu menubar listbox radiogroup') + ',[data-hui-datepicker-calendar],[data-hui-theme-picker]';
  const TR = rl('textbox searchbox combobox');
  const MD = [['dropdown', '[data-cui-dropdown-wrap]'], ['popover', '[data-cui-popover-anchor]'], ['widgets', at('data-cui-', 'widget open action')], ['widgethelpers', '[data-cui-fill-input],' + HI + ',' + HK], ['textarea', '[data-cui-autogrow]']];
  const B1 = { bubbles: true, cancelable: true, composed: true }, B0 = { composed: true }, CP = { capture: true, passive: true }, KI = 'key code location repeat';
  const md = (e) => e.ctrlKey || e.altKey || e.metaKey;
  const mi = (ev, ks) => {
    const i = { ...B1 };
    if (ev.type === 'click') i.view = W;
    for (const k of (ks + ' ctrlKey altKey shiftKey metaKey').split(' ')) i[k] = ev[k];
    return i;
  };
  const mc = (e, c) => {
    let k = '', m = 0, s = 0, a = 0;
    for (const r of c.split('+')) {
      const p = lo(r.trim());
      if (/^(mod|meta|ctrl|control|cmd)$/.test(p)) m = 1;
      else if (p === 'shift') s = 1;
      else if (/^(alt|option|opt)$/.test(p)) a = 1;
      else if (/^(up|down|left|right)$/.test(p)) k = 'arrow' + p;
      else if (p) k = ({ esc: 'escape', return: 'enter', space: ' ' })[p] || p;
    }
    if (!k || !!m !== !!(e.metaKey || e.ctrlKey) || !!a !== !!e.altKey) return 0;
    const cm = a && /^(?:Key|Digit)(.)$/.exec(e.code);
    if (lo(e.key) !== k && !(cm && lo(cm[1]) === k)) return 0;
    if (s ? !e.shiftKey : (e.shiftKey && (k.length > 1 || k.toUpperCase() !== k))) return 0;
    const x = D.activeElement;
    return m || a || !(x && (mt(x, IN) || x.isContentEditable || cl(x, TR)));
  };
  const fsc = (e) => {
    if (rid) return;
    for (const n of qa(SH)) if (cn(n) && !cl(n, '[inert]')) for (const a of ['focus', 'click']) if (mc(e, ga(n, 'data-hui-shortcut-' + a) || '')) return n;
  };

  function start() {
    let sc = D;
    if (rid) {
      sc = qa('#' + CSS.escape(rid));
      if (sc.length !== 1) return;
      sc = sc[0];
    } else if (W.__gofastr) return;

    const eL = [], dL = [CS], kx = [], wL = [SS, IS];
    for (const [n, v] of Object.entries(bh())) {
      for (const s of v?.s || []) { eL.push(s); if (!s.includes('data-hui-')) dL.push(s); }
      for (const x of v?.x || []) {
        if (x?.event === 'click' && x.selector) dL.push(x.selector);
        if (x?.event === 'keydown' && x.keys?.length && x.scope) { kx.push([n, x]); wL.push(x.scope); }
      }
    }
    const ex = eL.join(','), dir = dL.join(','), wS = [dir, ex, ...wL].filter(Boolean).join(',');
    const qs = (s) => { try { return sc !== D && mt(sc, s) || sc.querySelector(s); } catch {} };
    const q = [], got = new Set(), off = [];
    let bs, tid, io;

    // On window, so the loader sees an event before any module's own capture
    // listener, also when it answers for one root.
    const on = (t, fn, o = true) => {
      const f = (e) => { const x = asE(e.target) || D.body; if (inS(sc, x)) fn(e, x); };
      W.addEventListener(t, f, o);
      off.push([t, f, o]);
    };
    const stop = () => { (W.cancelIdleCallback || clearTimeout)(tid); io?.disconnect(); };
    const isB = (n) => !!(hu(n, sc) || inS(sc, cl(n, ex)));
    // A plain link keeps its click, and so does any link when a modifier asks
    // for a new tab, unless it carries a control that cancels every click.
    const hit = (e) => {
      const t = e.target, a = cl(t, 'a[href]'), m = cl(t, dir), c = cl(t, CT);
      if (inS(sc, m)) return a && a !== m && !mt(a, dir) ? null : m;
      if (a && (a !== c || e.shiftKey || md(e))) return null;
      return c && inS(sc, c) && !(c.form && c.tagName === 'BUTTON' && c.type === 'submit') && isB(c) ? c : null;
    };
    const add = (u) => got.has(u) ? Promise.resolve() : new Promise((ok, bad) => {
      const s = D.createElement('script');
      s.async = false;
      s._cuiLazyPending = true;
      if (rid) s.setAttribute('data-cui-hydration-root', rid);
      s.src = _su(u);
      s.onload = () => { delete s._cuiLazyPending; got.add(u); ok(); };
      s.onerror = () => { delete s._cuiLazyPending; s.remove(); bad(new Error(u)); };
      D.head.appendChild(s);
    });
    const eqC = (a, b) => { const ca = cl(a, CB), cb = cl(b, CB); return !!(ca && cb && (ca === cb || ca.contains(cb) || cb.contains(ca))); };
    const EV = { click: 'MouseEvent', keydown: 'KeyboardEvent', input: 'InputEvent', blur: 'FocusEvent' };
    const lm = (n) => W.__gofastr.loadModule(n).catch(() => {});
    // Replay repeats the user's own order. Queued edits and Saves carry field snapshots
    // (fv): the fields go back to the first, each item moves them on to its own
    // and runs, and the last move is to what the page showed when replay began.
    // A move writes only what the user changed, so what an item did stays.
    const rep = async () => {
      const its = q.splice(0), end = new Map(), usr = new Map(), foc = D.activeElement, sel = foc && [foc.selectionStart, foc.selectionEnd, foc.selectionDirection];
      const put = (to) => {
        for (const [c, s] of to) {
          if (end.has(c) && !eq(usr.get(c), s)) rs(c, s);
          usr.set(c, s);
        }
      };
      // An RPC control reads its form once the rpc module is in, and a confirm
      // when it is answered, so the next item waits for that. A GET form can
      // ask through the leave guard. A field edited meanwhile keeps that edit.
      const G = W.__gofastr;
      let ask, rpc;
      on('click', (e, t) => { ask ||= cl(t, CF + ':not(form)'); rpc ||= cl(t, RC); });
      on('submit', (e, t) => { rpc ||= cl(t, RP); ask ||= ic(e.submitter) || cl(t, CF + ',[method=get]'); });
      const ak = async () => {
        const was = sn([...end.keys()]);
        let p = G._asked;
        await Promise.all(['rpc', 'confirm'].slice(D.__fuiStaticDispatch ? 1 : 0, ask ? 2 : 1).map(lm));
        while (ask && (await new Promise((r) => setTimeout(r)), p !== G._asked)) await (p = G._asked);
        for (const [c, s] of was) if (!eq(sp(c), s)) end.delete(c);
      };
      for (const it of its) for (const [c, s] of it.fv || []) if (!usr.has(c)) { end.set(c, sp(c)); usr.set(c, s); }
      for (const [c, s] of usr) rs(c, s);
      for (const it of its) {
        const t = it.t;
        put(it.fv || []);
        if (!cn(t)) continue;
        try {
          // A script cannot put a file back, so a Save whose file changed is not sent.
          if (it.f && [...it.fv].some(([c, s]) => c.type === 'file' && !eq(s, end.get(c)))) continue;
          if (it.k === 'submit') sf(it);
          else {
            const i = it.k === 'blur' ? B0 : it.i || B1, act = D.activeElement;
            (it.k === 'keydown' && mt(t, NR) && inS(sc, act) && mt(act, NR) && eqC(t, act) ? act : t).dispatchEvent(new (W[EV[it.k]] || Event)(it.k, i));
          }
          ask ||= G?._leaveGuard?.asking();
          if (ask || rpc) await ak();
        } catch (err) { warn(err); }
      }
      clr();
      put(end);
      if (end.has(foc) && foc === D.activeElement && eq(sp(foc), end.get(foc))) try { foc.setSelectionRange(...sel); } catch {}
    };
    const clr = () => { while (off.length) W.removeEventListener(...off.pop()); };
    const fin = () => { stop(); clr(); rep(); };
    const okB = () => (rid ? W.__gofastr?.root === sc : !!W.__gofastr);
    const load = () => {
      if (bs) return;
      stop();
      bs = (async () => {
        const er = [];
        await Promise.all(srcs.map((u) => add(u).catch((e) => { warn(e); er.push(e); })));
        if (er.length && !okB()) throw er[0];
        const G = W.__gofastr;
        if (!rid && !D.__fuiStaticDispatch && G?.trigger && [...got].some((u) => /\/(widget\/|actions\.js)/.test(u))) {
          for (const m of qa('[data-action-mount]')) {
            const act = ga(m, 'data-action-mount'), own = cl(m, '[data-component],[data-widget]');
            const id = own && (ga(own, 'data-component') || ga(own, 'data-widget'));
            if (!act || !Object.hasOwn(G.handlers || {}, id)) continue;
            m._cuiM = 1;
            const p = {};
            for (const a of m.attributes) if (a.name.startsWith('data-param-')) p[a.name.slice(11)] = a.value;
            G.trigger(id, act, p);
          }
        }
        const ns = new Set();
        for (let had = -1; G?.loadModule && had < ns.size;) {
          const b = bh();
          had = ns.size;
          for (const it of q) {
            for (const n of it.n || []) ns.add(n);
            for (const nd of [it.t, it.m || it.t]) {
              if (!cn(nd)) continue;
              const h = hu(nd, sc);
              for (const [n, v] of Object.entries(b)) {
                const sel = [...(v?.s || []), ...(v?.x || []).flatMap((x) => x?.selector || [])].join(',');
                if (sel && (inS(sc, cl(nd, sel)) || h?.querySelector(sel))) ns.add(n);
              }
              if (!rid) for (const [n, s] of MD) if (cl(nd, s)) ns.add(n);
            }
          }
          await Promise.all([...ns].slice(had).map(lm));
        }
        fin();
      })().catch((e) => {
        if (okB()) { warn(e); fin(); return; }
        bs = 0;
        for (const it of q.splice(0)) {
          const cur = it.k === 'submit' && cn(it.t) ? fs(it.t) : null;
          if (!cur || cur.size !== it.fv.size || ![...it.fv].every(([c, s]) => eq(cur.get(c), s)) || mt(it.t, RP) ||
              ic(it.f) || ic(it.s) || jf(it.t, it.s)) continue;
          it.t._cuiLazyNative = true;
          try { sf(it); } finally { delete it.t._cuiLazyNative; }
        }
      });
    };

    // A captured press is a Save too: an RPC control sends its form, or the
    // fields inside it. What the press itself ticked is left out, since the
    // page already shows it ticked.
    const sav = (n) => {
      const s = cl(n, RC) || cl(n, 'button,input');
      return s && { f: s.type === 'submit' || mt(s, ACT), fv: [...fs(s.form || s)].filter(([c]) => c.type !== n.type || c.name !== n.name || !/^(checkbox|radio)$/.test(n.type)) };
    };
    const cap = (e, item, np) => { if (!np) e.preventDefault(); e.stopImmediatePropagation(); q.push(item); load(); };
    on('click', (e, t) => {
      if (e.defaultPrevented) return;
      let m = hit(e);
      if (m) cap(e, { k: 'click', t, i: mi(e, 'detail button buttons clientX clientY'), ...sav(t) });
      else if (inS(sc, m = cl(t, 'summary')) && isB(m)) load();
    });
    on('keydown', (e, t) => {
      if (e.defaultPrevented || e.isComposing || e.keyCode === 229) return;
      const sc1 = fsc(e);
      if (sc1) {
        const to = ga(sc1, 'data-hui-shortcut-target');
        cap(e, { k: 'keydown', t, m: sc1, i: mi(e, KI), ...sav(to && (sc1.querySelector(to) || D.querySelector(to)) || sc1) });
        return;
      }
      const k = e.key, gr = mt(t, '[data-hui-sortable-grip]');
      const kn = !e.shiftKey && !md(e) && kx.flatMap(([n, x]) => x.keys.includes(k) && qs(x.scope) ? n : []);
      // Alt, Ctrl or Meta with a moving or typing key is the browser's (Back).
      const fd = mt(t, IN + ',[contenteditable]'), mod = md(e) && !/^( |Enter)$/.test(k);
      const f = k === 'Enter' && !e.shiftKey && mt(t, 'textarea') && cl(t, 'form[data-cui-submit-on-enter]');
      if (kn?.length || f || (k === 'Escape' && (t.value && mt(t, '[role=combobox],[data-cui-clear-on-esc]') || cl(t, 'details[data-hui-disclosure][open]'))) ||
        (k === 'Backspace' && !t.value && mt(t, TAG)) ||
        ((gr || mt(t, '[data-hui-sortable-item]')) && (k === ' ' || (gr && k === 'Enter') || (q.length && !mod && /^(Arrow|Esc)/.test(k)))) ||
        KT.some(([s, r, x]) => r.test(k) && isB(cl(t, s)) && (x === 1 || !(fd || mod || (x && e.shiftKey))))) {
        cap(e, { k: 'keydown', t, n: kn, i: mi(e, KI), ...(f ? { f, fv: fs(f) } : sav(t)) });
      }
    });
    on('keypress', (e) => {
      if (e.key === 'Enter' && !e.isComposing && cl(e.target, TAG)) e.preventDefault();
    });
    on('submit', (e, t) => {
      if (e.defaultPrevented) return;
      const f = cl(t, 'form');
      if (!f || f._cuiLazyNative) return;
      if (ic(e.submitter) || mt(f, SS) || jf(f, e.submitter)) {
        cap(e, { k: 'submit', t: f, f, s: e.submitter, fv: fs(f) });
      }
    });
    for (const k of ['input', 'change']) {
      on(k, (e, t) => {
        if (inS(sc, cl(t, IS)) || hu(t, sc))
          cap(e, { k, t, fv: ts(t), i: { ...B1, data: e.data ?? null, inputType: e.inputType || '', isComposing: !!e.isComposing } }, 1);
      });
    }
    for (const k of ['blur', 'compositionend']) {
      on(k, (e, t) => {
        if (mt(t, TAG) && (k !== 'blur' || t.value?.trim())) cap(e, { k, t, fv: ts(t) }, 1);
      });
    }
    const wp = (e, t) => { if (inS(sc, cl(t, PS))) load(); };
    on('pointerdown', wp, CP);
    if (mode !== 'hover') on('pointerover', wp, CP);

    if (mode === 'hover') {
      const warm = (e, t) => { if (rid || hit(e) || inS(sc, cl(t, wS))) load(); };
      on('pointerover', warm, CP);
      on('focusin', warm);
    } else if (mode === 'visible') {
      io = new IntersectionObserver((es) => { if (es.some((x) => x.isIntersecting)) load(); }, { rootMargin: '200px' });
      if (rid) io.observe(sc);
      else for (const n of qa('*')) if (mt(n, wS) || hu(n, n)) io.observe(n);
    } else if (mode === 'idle') {
      tid = W.requestIdleCallback ? requestIdleCallback(load, { timeout: 2000 }) : setTimeout(load, 200);
    }
  }

  if (D.readyState === 'loading') D.addEventListener('DOMContentLoaded', start, { once: true });
  else start();
})();
