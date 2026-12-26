// GoFastr runtime module, RPC dispatch
//
// Core owns the document click, submit, and input bridges so an interaction
// that lands before this file arrives is retained. This module owns request
// construction, response effects, abort deduplication, and kiln POSTs. It
// registers no document listeners; every entry comes through dispatchRPC.
(() => {
  'use strict';
  /* gofastr:json-response-check */
  const NS = window.__gofastr ||= {};

  // Per-signal abort controllers make rapid clicks last-write-wins. A new
  // dispatch aborts the prior request targeting the same signal so network
  // response order cannot roll pagination or filtering back.
  const _ctls = new Map(), _la = new WeakMap(), _own = new WeakMap(), _rb = new WeakSet(), _po = new WeakMap(), _idt = new WeakMap(), _idf = new WeakMap();
  const { _E, _isF, _conn, _els, _eq, _res, _edit } = NS;
  const _ga = (o, k) => _E('getAttribute', o, k), _ha = (o, k) => _E('hasAttribute', o, k);
  // _fd is the payload f sends: the one a queued/cold save snapshotted
  // (o.fd), else the form's fields now, with the pressed submit button.
  const _fd = (f, o) => o?.fd || new FormData(f, o?.submitter?.form === f ? o.submitter : null);
  const _cb = /^(checkbox|radio)$/, _btn = /^(button|submit|reset|image)$/;
  // _sig keys a POST form's hold by page generation, destination URL, and
  // payload (or explicit data-cui-rpc-body). Empty unselected file
  // placeholders normalize to 0 while distinct File objects keep identity.
  const _sig = (f, o, url, b) => [NS._navShown, url, ...(b ? [b] : [..._fd(f, o)].flatMap(([k, v]) => [k, typeof v !== 'string' && !v.name && !v.size ? 0 : v]))];
  // _ie returns the baseline edit snapshot for a dispatch: a cold or queued
  // save brings its own submit-time snapshot (o.ed); direct calls fall back to
  // live controls. Uses ?? so an empty snapshot is never discarded.
  const _ie = (f, o) => o?.ed ?? _edit(f);
  // _eds holds the edit snapshot of each form's request until it is done.
  const _eds = new Set();
  // _hd reports whether a POST is in flight for form, dropping a
  // re-submit of its payload (and any queued edit: the newest value is
  // the one already out) or queueing a different one. The queued save
  // keeps the page generation (e), FormData (fd), JSON body (json),
  // submit-time edit snapshot (ed), and snapshotted destination/method/
  // encoding/RPC attributes (a).
  const _hd = (form, sig, opts, a) => {
    const f = _po.get(form), fd = f && _fd(form, opts);
    if (!f) return false;
    const old = f.q?.w;
    if (!_eq(f.sig, sig)) {
      const w = _send(form, form, opts, !a[5]);
      _la.set(form, f.q = { ...opts, w, a, confirmed: true, e: NS._navShown, fd, json: _fj(fd, form), ed: w.e });
    } else if (f.q) { f.q = null; _la.set(form, f.tok); }
    _end(old);
    return true;
  };
  // _rel ends the hold tok placed and sends the queued save.
  // A save queued on a page that is gone is dropped, not sent: a layout
  // form that outlived the swap is the next page's now.
  const _rel = (form, tok) => {
    const f = _po.get(form);
    if (!f || f.tok !== tok) return;
    clearTimeout(f.timer);
    _po.delete(form);
    if (f.q && !_gone(form, f.q.e)) (f.q.a[3] !== null ? _rpc : _plain)(form, f.q);
    else if (f.q) _end(f.q.w);
  };
  // _lk holds form for the POST tok sends, sig its payload, until
  // the answer or 30 seconds.
  const _lk = (form, sig, tok) => _po.set(form, { sig, tok, q: null, timer: setTimeout(() => _rel(form, tok), 30000) });
  function _csrf(headers) {
    const token = document.querySelector('meta[name="csrf-token"]')?.content;
    if (token) headers['X-CSRF-Token'] = token;
    return headers;
  }

  const _kilnPost = (el, body) => {
    // The tool name is DOM-borne (data-kiln-tool) and lands in a URL
    // PATH: without a shape gate a "../../admin/…" value normalizes and
    // re-targets the POST onto any same-origin route, carrying the
    // page's CSRF token. Kiln emits tool names as plain identifiers, so
    // the anchored [A-Za-z0-9_-] class rejects nothing legitimate — the
    // same posture as loadModule's name gate in boot.js.
    const tool = el.getAttribute('data-kiln-tool') || '';
    if (!/^[A-Za-z0-9_-]+$/.test(tool)) return;
    return NS.fetch('/kiln/tool/' + tool, {
      method: 'POST',
      headers: _csrf({ 'Content-Type': 'application/json' }),
      body,
      credentials: 'same-origin',
      redirect: 'error',
    }).catch(() => {});
  };

  async function _kiln(node) {
    // Kiln tools run only on a kiln app page or inside a trusted region.
    if (!document.body.classList.contains('kiln-app') && !_E('closest', node, '[data-cui-trusted]')) return;
    let body = _ga(node, 'data-kiln-args') || '';
    // A form sends its fields. A form control that belongs to a form
    // (radio/select/input/textarea with node.form set) carries its value
    // by serializing the enclosing form, the same class as the
    // data-cui-rpc fix below. Explicit data-kiln-args wins on a control;
    // a control with no form keeps the legacy '' body rather than erroring.
    const f = _isF(node) ? node : !body && node.form;
    if (f) body = JSON.stringify(Object.fromEntries(new FormData(f)));
    await _kilnPost(node, body);
  }


  // formResult tells one shared "changed" state (headless-leaveguard's
  // data-hui-leave-guard hook) whether a form submit committed: ok on a
  // 2xx, ok:false on a refusal, so a refused save puts the dirt back.
  // A form's own DOM calls go through the prototypes: a control named
  // dispatchEvent, querySelector, isConnected, elements or
  // removeAttribute shadows the form's property of that name (HTML's
  // named access), and the call threw or read the control instead.
  // Read at call time: a page without the DOM classes (a test harness)
  // still evaluates the module.
  // _gone reports whether the page of a dispatch at page generation e
  // (NS._navShown) is gone: a client navigation committed another page
  // since, or form, when given, left the document.
  const _gone = (form, e) => e !== NS._navShown || form && !_conn(form);
  // _errToast says a request failed, through the toasts module or its
  // fallback.
  const _et = (title, body, lost) => NS._toastOrFallback?.({ variant: 'error', title, body, ttl: 6000, lost });

  // hasFormErrors reports whether form shows an error: the validation
  // summary a server-rendered form marks data-hui-form-errors (any child
  // of a form so marked), or a field error, inside it or on a control
  // associated from outside it.
  const _he = (form) => _E('querySelector', form, ':scope[data-hui-form-errors]>*,[aria-invalid="true"]') || [..._els(form)].some((e) => e.matches('[aria-invalid="true"]'));
  // _ce empties form's field errors once the server accepts it:
  // at once with formerrors loaded, else after loading it, which only a
  // form showing an error (the server's own, on a cold module) pays for.
  // gone reports, once the module is in, that a newer dispatch owns the
  // form or its page is gone: the errors left are another answer's or
  // another page's.
  const _ce = (form, gone) => {
    if (NS._formErrors) NS._formErrors.clear(form);
    else if (_he(form)) NS.loadModule('formerrors').then(() => gone() || NS._formErrors.clear(form)).catch(() => {});
  };

  // _plain validates a plain form (data-cui-spa or enctype="application/json"),
  // navigates GET forms directly, and hands POST/PUT/PATCH to _rpc so both
  // form paths share one hold, edit-tracking, fetch, error and toast lifecycle.
  async function _plain(src, opts) {
    const attr = (k) => NS._formAttr(src, opts?.submitter, k), a = opts?.a;
    const url = a ? a[0] : (attr('action') || location.href);
    // Re-check in the module even though core checks before preventing the
    // native submit. The DOM can change while the script is downloading.
    if (!NS._sameOrigin(new URL(url, document.baseURI))) return;
    const enctype = ((a ? a[2] : attr('enctype')) || '').toLowerCase();
    const json = enctype === 'application/json';
    if (!json && !a && !_ha(src, 'data-cui-spa')) return;

    const fd = _fd(src, opts);
    // A file goes by its name; a string has none.
    const params = new URLSearchParams([...fd].map(([k, v]) => [k, v.name ?? v]));
    // Only an explicit GET navigates: a missing method stays POST.
    const method = ((a ? a[1] : attr('method')) || 'POST').toUpperCase();
    if (method === 'GET') {
      const dest = new URL(NS._lp?.(url) ?? url, document.baseURI);
      dest.search = params;
      const nav = () => NS.navigate(dest.pathname + dest.search + dest.hash);
      if (!NS._leaveGuard || NS._leaveGuard.ok(document, nav)) nav();
      return;
    }
    const body = json ? opts?.json ?? _fj(fd, src) : enctype === 'multipart/form-data' ? fd : params;
    const headers = _csrf(body === fd ? {} : { 'Content-Type': json ? 'application/json' : 'application/x-www-form-urlencoded' });
    return _rpc(src, opts, { url, method, body, headers, a: [url, method, enctype, null, null, null] });
  }


  // _rz holds the edit of a form its save has just emptied, for a moment.
  const _rz = new WeakMap();

  // A clicked checkbox or radio shows the reader's choice before the
  // server has it, so each request that carries choices is recorded while
  // it is out: s orders them, m maps each control to the state it sends, n
  // is the clicked control whose own request it is, f its form and e the
  // edit snapshot a queued save starts from. _has holds
  // the state each control last had accepted. A choice whose own request
  // failed is marked in _bad, by control and state, while a request still
  // carries it. It goes back once none does, unless the reader chose again:
  // to the newest state among those out and the one accepted, else to the
  // rendered one. Controls are keys, so an answer that lands after a swap
  // leaves the new ones alone. defaultChecked stays as it is: a form reset
  // reads it.
  // runtime/refused-rpc-choice-goes-back
  const _out = new Set(), _has = new WeakMap(), _bad = { true: new WeakSet(), false: new WeakSet() };
  let _seq = 0;
  // _key is a radio's group by name, any other control itself.
  const _key = (c) => c.type === 'radio' && c.name || c;
  const _state = (c) => {
    let s = _has.get(c) || [0, c.defaultChecked];
    for (const d of _out) if (d.s > s[0] && d.m.has(c)) s = [d.s, d.m.get(c)];
    return s[1];
  };
  // _send records n's request. all says its body is its whole form: a
  // form's own submit then carries every choice in it, and a control's
  // those that go to the same path. A group is carried whole.
  function _send(n, f, o, all, pick) {
    const m = new Map(), path = _ga(n, 'data-cui-rpc'), at = new Set([_key(n)]);
    const cs = f ? _ie(f, o) : [...document.querySelectorAll('input[type=radio]')].flatMap((c) => c.form ? [] : [c, c.checked]);
    if (all) for (const c of cs) if (_cb.test(c?.type) && c.name && (f === n || _ga(c, 'data-cui-rpc') === path)) at.add(_key(c));
    // The body leaves out a disabled choice, and with it a radio's group.
    cs.forEach((c, i) => cs[i + 1] === true && c.matches(':disabled') && at.delete(_key(c)));
    cs.forEach((c, i) => _cb.test(c?.type) && at.has(_key(c)) && m.set(c, cs[i + 1]));
    if (pick) m.set(n, n.checked);
    const d = { s: ++_seq, m, n: pick && n, f, e: cs };
    _out.add(d);
    return d;
  }
  // _end takes d's answer: ok when the server accepted it. 1 is an answer
  // never read, since a newer request on the signal replaced this one: each
  // choice counts as taken unless a newer request sends it too.
  function _end(d, ok) {
    if (!_out.delete(d)) return;
    for (const [c, on] of d.m) {
      if (!ok || ok === 1 && [..._out].some((o) => o.s > d.s && o.m.get(c) === on)) c === d.n && _bad[on].add(c);
      else if (!(_has.get(c)?.[0] > d.s)) _has.set(c, [d.s, on]);
    }
    for (const c of d.m.keys()) {
      if (_bad[c.checked].has(c) && _state(c) !== c.checked) _back(c, d.f);
      for (const on of [true, false]) if (![..._out].some((o) => o.m.get(c) === on)) _bad[on].delete(c);
    }
  }
  // _back shows c's group as _state has it. A swapped-out c still reads as
  // checked, so a group that shows another choice was chosen again. The
  // snapshots of the forms out move too: a put-back is not the reader's edit.
  function _back(c, f) {
    const g = [...(f ? _els(f) : document.querySelectorAll('input[type=radio]'))].filter((x) => x !== c && _key(x) === _key(c) && (f || !x.form));
    if (g.some((x) => x.checked)) return;
    let to = c;
    for (const x of [c, ...g]) {
      const on = _state(x);
      for (const e of [..._eds, ...[..._out].map((d) => d.e)]) {
        const i = e.indexOf(x) + 1;
        if (i) e[i] = on;
      }
      // Shown for a request still out, it goes when that is refused too.
      _bad[on].add(x);
      if ((x.checked = on)) to = x;
    }
    _said(to);
  }
  const _said = (c) => ['input', 'change'].forEach((t) => c.dispatchEvent(new Event(t, { bubbles: true })));

  async function _rpc(node, opts, p) {
    const a = p ? p.a : opts?.a;
    let url = p ? p.url : (a ? a[3] : _ga(node, 'data-cui-rpc'));
    const method = p ? p.method : ((a ? a[4] : _ga(node, 'data-cui-rpc-method')) || 'POST').toUpperCase();
    const sn = !p && _ga(node, 'data-cui-rpc-signal');
    const dismiss = _ha(node, 'data-cui-rpc-close');
    const et = _ga(node, 'data-cui-rpc-error-toast');
    const ot = _ga(node, 'data-cui-rpc-success-toast');

    // src is node only when node is the form itself. Use prototype-safe _isF
    // so a control named "tagName" cannot shadow form identity.
    const src = p || _isF(node) ? node : node.form;
    const once = src === node && method === 'POST' && !opts?.input;
    const reset = src === node && _ha(node, 'data-cui-rpc-reset');
    // The second press of a pair, landing after the first one's answer
    // emptied the form, would only earn an error about empty fields.
    if (_rz.has(node) && _eq(_rz.get(node), _edit(node))) return;
    // sig is a POST form's destination + payload, its lock's key.
    let body = p ? p.body : (a ? a[5] : _ga(node, 'data-cui-rpc-body'));
    const en = ((a ? a[2] : src && _ga(src, 'enctype')) || '').toLowerCase();
    const snap = a || [url, method, en, url, method, body];
    const sig = once && _sig(node, opts, url, p ? 0 : body);
    // A double click drops before the confirm asks; a changed save asks
    // first, so the queued one goes out confirmed.
    if (once && _po.get(node) && _eq(_po.get(node).sig, sig)) return void _hd(node, sig, opts, snap);
    // w is the record of the choices this request carries (_send). A
    // clicked control's is made before the question, so a second click
    // cannot answer it.
    const pick = !p && !opts?.input && _cb.test(node.type), sends = () => _send(node, src, opts, !snap[5], pick);
    let w = opts?.w;
    if (pick) {
      // A checkbox was the other way round before the click, whoever set
      // it. An older core does not say what the click showed (on).
      if (opts?.on !== undefined && node.type === 'checkbox' && ![..._out].some((d) => d.m.has(node))) _has.set(node, [_seq, !opts.on]);
      w = sends();
    }
    // The page generation is taken before the confirm module loads: a
    // navigation that commits during the load drops the question, and
    // one that commits while the dialog is open drops the accept.
    if (_ga(node, 'data-cui-confirm') && opts?.confirmed !== true) {
      const e = NS._navShown;
      try {
        await NS.loadModule('confirm');
        if (!(await NS.ask(node, e))) return _end(w);
      } catch (x) {
        // Core's own put-back is for a page without this module.
        if (!pick) throw x;
        console.warn('[gofastr] no confirm module');
        return _end(w);
      }
      if (pick) {
        const on = w.m.get(node);
        _out.delete(w);
        if (node.checked !== on) node.checked = on, _said(node);
        w = sends();
      }
    }
    if (once && _hd(node, sig, opts, snap)) return;
    // The form holds an edit newer than the save while its editable
    // controls now differ from edit, which starts from the queued/cold
    // or current snapshot and moves on reset.
    const edit = src && _ie(src, opts);
    const same = () => !src || _eq(edit, _edit(src));

    // A trigger that carries a value (a form, a control, a carrier of
    // controls) keeps superseding: the newest value must reach the server.
    const busy = !sn && !src &&
      !node.matches('input,select,textarea') &&
      !node.querySelector(':is(input,select,textarea)[name]');
    if (busy && _rb.has(node)) return;

    // No signal is never a key here, so its lookup aborts nothing.
    if (src && method !== 'GET') w ||= sends();
    _ctls.get(sn)?.abort();
    const ctl = !p && new AbortController();
    if (sn) _ctls.set(sn, ctl);

    // The page this dispatch runs on, read before the request: by the
    // time it answers, a push-state or a navigation may have moved the
    // URL. While a navigation loads, the URL already names its
    // destination and the page still shown is NS._navBase (its path
    // and query, as currentPath spells them). Selectors carry no locale
    // prefix (the kernel's _unlocalize).
    // nav is absent from the embed composition: no cache, nothing to name.
    const ro = !p && NS.invalidate && NS._unlocalize(NS._navBase ?? location.pathname + location.search);
    const tok = { e: NS._navShown };
    _la.set(src || node, tok);
    const st = () => _la.get(src || node) !== tok;
    const gone = () => st() || _gone(src, tok.e);
    // A non-form carrier can still own form controls: the combobox
    // renders a <div> carrier so an embedding host <form> survives HTML
    // parsing. Serialize its named, enabled controls exactly like a
    // form so the handler sees name=value; a carrier with no named
    // controls (a plain RPC button) keeps the legacy empty body.
    let fd;
    if (!p && !body) {
      const cs = !src && node.querySelectorAll(':is(input:not([type=file]),select,textarea)[name]');
      // The pressed submit button's name=value rides along, as on a
      // native submit; FormData throws on a submitter the form does not own.
      if (src) fd = _fd(src, opts);
      else if (cs.length) {
        fd = new FormData();
        for (const c of cs) {
          // A form submits a button input only as its submitter: here
          // there is none, and each rode every request with its label.
          // An unchecked box or radio is not sent either.
          if (!c.disabled && !_btn.test(c.type) && (!_cb.test(c.type) || c.checked)) {
            for (const o of c.selectedOptions || [c]) fd.append(c.name, o.value);
          }
        }
      }
    }
    if (fd) {
      if (method === 'GET') {
        const qs = '' + new URLSearchParams(fd);
        if (qs) url += (url.includes('?') ? '&' : '?') + qs;
      } else if (src && (en === 'multipart/form-data' || edit.some((c) => c?.type === 'file') || [...fd.values()].some((v) => typeof v !== 'string'))) {
        body = fd;
      } else body = opts?.json ?? _fj(fd, src);
    }

    const widget = !p && _E('closest', node, '[data-cui-widget]')?.getAttribute('data-cui-widget');
    // _w is the registered widget named n, never an inherited name.
    const _w = (n) => n && NS._widgets && Object.hasOwn(NS._widgets, n) && NS._widgets[n];
    const we = _w(widget);
    // What the intercepted pane the control is in shows now. None on the page.
    const pane = !p && NS._paneOf?.(node, we);
    // Bodyless writes also need JSON content type; fetch owns multipart boundaries.
    const headers = p ? p.headers : method === 'GET' || method === 'HEAD'
      ? {} : _csrf(body instanceof FormData ? {} : { 'Content-Type': 'application/json' });
    if (widget) headers['X-FUI-Widget'] = widget;

    // Signal-targeted requests stay clickable because their abort controller
    // makes rapid replacement safe. Value-bearing named inputs inside a form
    // stay enabled too so an overlapping form submit still serializes them;
    // button triggers (including button-type inputs) and unnamed inputs are
    // disabled while in flight.
    const di = !sn && src !== node && /^(BUTTON|INPUT)$/.test(node.tagName) && (!(src && node.name) || _btn.test(node.type));
    if (di) node.disabled = true;
    if (busy) _rb.add(node);
    if (!p || once) {
      p || node.classList.add('cui-loading');
      _E('setAttribute', node, 'aria-busy', 'true');
      _own.set(node, tok);
    }
    if (once) _lk(node, sig, tok);
    if (src) _eds.add(edit);
    let got; // answered (2: refused): a later throw is no network failure
    const off = navigator.onLine === false;
    try {
      if (!p && !NS._originOK(url)) return;
      const r = await NS.fetch(NS._lp?.(url) ?? url, {
        method,
        headers,
        body: body || undefined,
        signal: ctl.signal,
        credentials: 'same-origin',
        redirect: 'follow',
      });
      got = 1;
      // A write leaves the page it ran on stale: the screen cache holds
      // that page as fetched, before the write, and Back replayed it (a
      // row an island had just added was gone, a deleted record was
      // back). Evict it, and what the server names, so the next visit
      // fetches; the visible page is the island answer's or
      // data-cui-rpc-navigate's to update. The cache learns the write
      // even when a newer dispatch superseded this one or its page is
      // gone. A followed redirect is another URL's answer (below).
      // nav is absent from the embed composition, so invalidation is
      // optional.
      // A plain form's save answers with a redirect; it ends here, not
      // after the body, which a newer request on the signal can cut off.
      // A refused one ends below, after the signal has its value: that
      // paints a control bound to it.
      if (r.ok && (p || !r.redirected)) _end(w, true);
      else got = 2;
      if (r.ok && !r.redirected) {
        NS._inval?.(r);
        if (ro && method !== 'GET') NS.invalidate(ro);
      }
      // A plain form follows its own redirect even when a live region
      // already redrew without it: the write went through on this page.
      if (st() || _gone(r.redirected && p ? 0 : src, tok.e)) return;
      if (r.redirected) {
        if (p) {
          if (r.url) {
            if (!NS._originOK(r.url)) throw new Error('cross-origin redirect');
            const s = same();
            if (!r.ok || s) _res(src, r.ok);
            if (s) {
              await NS._carry?.(r);
              // Back on the page it left, the save redraws it under the
              // reader: the entry takes the address and keeps their place.
              // Another page, or an address the browser refused, loads as
              // a document from its top.
              const u = r.url;
              _gone(0, tok.e) || (u.split('?')[0] === location.origin + location.pathname && !NS._pane?.() && NS.replaceURL?.(u) ? location.reload() : location.assign(u));
            }
            return;
          }
        } else {
          // fetch followed a 3xx (an expired session sends the action to the
          // sign-in page), so this 200 is another URL's answer, not the
          // action's: it did not happen here. No success effect runs and the
          // signal never takes the target's body. A form stays put with what
          // the reader typed (navigating would discard it; a leave guard gets
          // ok:false and keeps the dirt) and says the submit did not complete.
          // Anything else hands the target to the navigator (nav.js
          // _followed: another origin or document loads as one), the way an
          // intercepted overlay hands it a redirect.
          if (sn) NS.setSignal(sn, { ok: false, status: 0, text: '' });
          if (src) {
            _res(src, false);
            _et(NS.say('runtime.submit_failed', 'Could not complete that submission.'));
          } else {
            const to = NS._followed?.(r, '');
            if (to) NS.navigate(to, { force: true });
          }
          return;
        }
      }
      if (!r.ok) {
        const txt = await r.text();
        // A refused form whose page is gone (the form left the document,
        // or a client navigation committed another page) is the left
        // page's: its refusal must not land in the next page's signal,
        // nor its errors in a layout form that outlived the swap.
        if (gone()) return;
        if (sn) NS.setSignal(sn, { ok: false, status: r.status, text: txt });
        // A refused form submission is never silent: the formerrors
        // module renders the server's validation envelope into the
        // fields (demand-loaded; the happy path never pays for it).
        if (src) {
          _res(src, false);
          NS.loadModule('formerrors')
            .then(() => gone() || NS._formErrors.report(src, r.status, txt, opts, tok.e))
            .catch(() => {});
        } else if (et !== null) {
          // An opted-in button: the attribute is the title, the server's
          // JSON "error" (textContent in the toast, never markup) the body.
          let msg = '';
          try {
            // The one error envelope every route answers: {error: "..."}.
            const m = JSON.parse(txt).error;
            if (typeof m === 'string') msg = m.slice(0, 300);
          } catch {}
          _et(et || NS.say('runtime.request_failed_status', 'Request failed ({{status}})', { status: r.status }), msg);
        }
        return;
      }
      // A form the reader edited after this save went out stays dirty
      // and keeps the edits: no clean report, and (asked again once the
      // body is read) no reset, close or navigate below.
      if (same()) _res(src, true);
      // Clear prior errors only after the server accepts the form (not before
      // fetch, which flashes borders and collapses error slots mid-flight).
      if (src) _ce(src, gone);
      const th = r.headers.get('X-Gofastr-Toast');
      if (th) NS._dispatchToastHeader(th);
      if (p) return;
      const data = await (isJSON(r) ? r.json() : r.text());
      // A newer dispatch may own the form, or its page may have gone,
      // during the body read.
      if (gone()) return;
      // The address says what the page now shows, so it waits for the whole
      // answer. It is left alone while a navigation loads, whose page it
      // names already, and when it is that of another pane, or of the page
      // under one. Past its limit of writes a browser throws, which _pushURL
      // catches, or only leaves the entry as it was. An embed has no router
      // and shares the host page's history, so it writes none.
      const ps = !NS._navBase && NS._pane?.() === pane && NS._pushURL && (r.headers.get('X-Gofastr-Push-State') || _ga(node, 'data-cui-push-state'));
      if (ps) {
        const at = history.state;
        NS._pushURL(ps);
        if (history.state === at) _et(NS.say('runtime.address_failed', 'Could not change the address: a reload shows an earlier state.'));
      }
      if (sn) NS.setSignal(sn, data);
      // Checked after the body read and the signal broadcast: a newer
      // dispatch may have started during either, and a signal listener
      // may have started one itself or detached the form.
      if (gone()) return;
      // An edit typed while the body streamed in (e) keeps the form: it
      // is not closed, reset or navigated away from.
      const e = !same();
      let cl = dismiss && !e && we;
      cl?.dismiss?.();
      cl &&= _gone(src, tok.e);
      const left = () => st() || _gone(!cl && src, tok.e) || !cl && !same();
      // Through the prototype: a control named reset shadows the form's.
      // Refresh edit after reset so the runtime's own reset never reads
      // as a newer edit when an open or navigate checks left() below.
      // What it shows counts as accepted now, over any request out.
      if (reset && !e) HTMLFormElement.prototype.reset.call(node), edit.splice(0, edit.length, ..._edit(src)), edit.forEach((c) => c?.type && _has.set(c, [++_seq, c.checked])), _rz.set(node, edit), setTimeout(() => _rz.delete(node), 250);

      // data-cui-rpc-after-done is written through dataset so repeated clicks
      // cannot reapply one-shot text or disabled state.
      if (!node.dataset.cuiRpcAfterDone) {
        const af = _ga(node, 'data-cui-rpc-after-text');
        if (af !== null) node.textContent = af;
        if (_ha(node, 'data-cui-rpc-after-disable')) {
          _E('setAttribute', node, 'aria-disabled', 'true');
          if ('disabled' in node) node.disabled = true;
        }
        node.dataset.cuiRpcAfterDone = '1';
      }
      const scrollSel = _ga(node, 'data-cui-rpc-scroll-to');
      if (scrollSel) {
        try {
          const tg = document.querySelector(scrollSel);
          queueMicrotask(() => tg?.scrollIntoView({ behavior: 'smooth', block: 'nearest' }));
        } catch {}
      }

      _w(_ga(node, 'data-cui-rpc-refresh') || widget)?.pollNow?.();

      const op = _ga(node, 'data-cui-rpc-open'), dest = _ga(node, 'data-cui-rpc-navigate');
      // The widget is the pane's, unless what comes next can close the pane.
      if (op) NS.loadModule('widgets').then(() => left() || NS.openWidget(op, { origin: !dest && pane?.el })).catch(() => {});
      if (ot !== null) await NS._toastOrFallback?.({ variant: 'success', title: ot || NS.say('runtime.done', 'Done'), ttl: 6000, action: _ga(node, 'data-cui-rpc-success-action') });
      if (dest && !left() && !NS._interceptReturn?.(dest, node)) {
        try { NS.navigate(dest, { force: true }); } catch {}
      }
    } catch (err) {
      if (ctl.signal?.aborted || gone()) return;
      if (p) {
        // The write may have committed. Surface the failure so the user does not
        // press submit again and duplicate it.
        console.error('[gofastr] form submit', err);
        _res(src, false);
        NS.toast?.({ variant: 'error', title: NS.say('runtime.submit_failed', 'Could not complete that submission.'),
          body: got ? '' : off ? NS.say('runtime.submit_offline', 'You are offline, so nothing was sent.') : NS.say('runtime.submit_lost', 'No answer came back. Check whether it went through before sending it again.'), ttl: 6000, lost: !got });
        return;
      }
      // A form fetch that never answered (offline) toasts, opted in or
      // not, and the leave guard keeps the edits unsaved.
      const lost = src && !got;
      lost && _res(src, false);
      const text = NS.say('runtime.network_error', 'Network error: please try again');
      if (lost || et !== null) _et(et || NS.say('runtime.request_failed', 'Request failed'), text, lost);
      if (sn) NS.setSignal(sn, { ok: false, status: 0, text });
    } finally {
      // First: the form's hold ends whatever the cleanup below meets,
      // and a dropped queued save hands the busy state back to tok.
      if (once) _rel(node, tok);
      if (_ctls.get(sn) === ctl) _ctls.delete(sn);
      if (busy) _rb.delete(node);
      _eds.delete(edit);
      _end(w, got !== 2 && ctl.signal?.aborted && 1);
      // A dispatch that took the node over owns its busy state now.
      if (_own.get(node) === tok) {
        // An after-disable that already ran keeps the node disabled.
        if (di && !(_ha(node, 'data-cui-rpc-after-disable') && node.dataset.cuiRpcAfterDone)) node.disabled = false;
        p || node.classList.remove('cui-loading');
        _E('removeAttribute', node, 'aria-busy');
      }
    }
  }

  // _formJSON is a form's JSON body, for a data-cui-rpc form and for a
  // plain enctype="application/json" one alike (the plain bridge wrote
  // obj[k] = v, so a checkbox group or a multi-select posted its last
  // value only). Repeated keys become arrays; one value stays scalar.
  // getAll avoids inherited names such as constructor and toString on
  // the plain object. The one repeated shape that is NOT a list is the
  // HTML checkbox idiom, a hidden input followed by a checkbox of the
  // same name (hidden "false", checkbox "true"): the checkbox overrides
  // the hidden when checked, so the pair is one value, the last one.
  // pair is k's controls in form when they are exactly one hidden input
  // followed by one checkbox: the pair a bool field renders so an
  // unchecked box still submits its value.
  function _fj(fd, form) {
    const obj = {};
    for (const k of fd.keys()) {
      const v = fd.getAll(k), pair = form && _els(form).namedItem(k);
      obj[k] = v.length > 1 && !(pair?.length === 2 && pair[0].type === 'hidden' && pair[1].type === 'checkbox') ? v : v.at(-1);
    }
    return JSON.stringify(obj);
  }

  async function dispatchRPC(node, sr, opts) {
    // A radio another one replaced while this module loaded is not sent:
    // its request would carry the newer choice.
    if (!node || (node.type === 'radio' && !node.checked)) return;
    // Any dispatch drops the node's pending input timer; a form submit
    // drops every pending child input timer in that form while keeping
    // sibling debounced inputs independent.
    const isF = _isF(node);
    clearTimeout(_idt.get(node));
    if (isF) _idf.get(node)?.forEach((c) => clearTimeout(_idt.get(c))), _idf.delete(node);
    if (sr === 'input') {
      const ms = parseInt(_ga(node, 'data-cui-rpc-debounce-ms'), 10) || 250, e = NS._navShown, f = !isF && (_E('closest', node, 'form') || node.form);
      let s = f ? _idf.get(f) : null;
      if (f && !s) _idf.set(f, s = new Set());
      s?.add(node);
      _idt.set(node, setTimeout(() => {
        s?.delete(node);
        _gone(node, e) || _rpc(node, { input: true });
      }, ms));
      return;
    }
    if (_ha(node, 'data-kiln-tool')) return _kiln(node);
    return ((opts?.a ? opts.a[3] !== null : _ha(node, 'data-cui-rpc')) ? _rpc : _plain)(node, opts);
  }

  NS._csrf = _csrf;
  NS.dispatchRPC = dispatchRPC;
  (NS.loadedModules ||= {}).rpc = true;
})();
