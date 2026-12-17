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
  const _ctls = new Map(), _la = new WeakMap(), _own = new WeakMap(), _rb = new WeakSet(), _po = new WeakMap(), _idt = new WeakMap(), _fi = new WeakMap();
  // _fd is the payload f sends: the one a queued save snapshotted
  // (o.fd), else the form's fields now, with the pressed submit button.
  const _fd = (f, o) => o?.fd || new FormData(f, o?.submitter?.form === f ? o.submitter : null);
  // _formSig is what a POST form would send (b, a data-cui-rpc-body,
  // in place of its fields), on the page generation (NS._navShown) it
  // is sent on: a re-submit is a double click only when it matches the
  // request in flight. A save still in flight from a page the reader
  // has left is not the same save: dropped as a double click, the next
  // page's save never went out and the old page's answer, its own page
  // gone, reported nothing. An edit check passes no b: a form whose
  // body is fixed still holds what the reader typed in its fields.
  const _cb = /^(checkbox|radio)$/, _btn = /^(button|submit|reset|image)$/;
  let _fn = 0;
  // _fv turns a FormData/FileList entry into a JSON-safe token: strings stay
  // strings, an unselected file placeholder (name="" and size=0) is 0, and
  // each distinct File object gets a unique integer id so two files with the
  // same name, size and lastModified still compare distinct.
  const _fv = (v) => typeof v !== 'string' ? (v.name || v.size) && (_fi.get(v) || (_fi.set(v, ++_fn), _fn)) : v;
  const _sig = (f, o, b) => NS._navShown + (b || JSON.stringify([..._fd(f, o)].map(([k, v]) => [k, _fv(v)])));
  // _edit snapshots every editable control on f (named and unnamed,
  // including form="id" controls), ignoring buttons/fieldsets so signal
  // updates that insert or remove non-editable chrome never count as edits.
  const _edit = (f) => JSON.stringify([..._els(f)].filter((c) => c.matches('input,select,textarea'))
    .map((c) => _cb.test(c.type) ? c.checked : c.files ? [...c.files].map(_fv) : c.selectedOptions ? [...c.selectedOptions].map((o) => o.value) : c.value));
  // _ie returns the baseline edit snapshot for a dispatch: a queued save
  // brings its own (o.ed); a cold submit from boot.js brings o.fd, and if live
  // FormData already diverged while rpc.js loaded, '' keeps the form dirty.
  const _ie = (f, o) => o?.ed || (o?.fd && _sig(f, o) !== _sig(f, { ...o, fd: 0 }) ? '' : _edit(f));
  // _hold reports whether a POST is in flight for form, dropping a
  // re-submit of its payload (and any queued edit: the newest value is
  // the one already out) or queueing a different one. The queued save
  // keeps the page generation it was asked on (e, NS._navShown), the
  // payload the reader confirmed (fd), its JSON body (json), its edit
  // snapshot (ed) and any explicit data-cui-rpc-body (b).
  const _hd = (form, sig, opts, b) => {
    const f = _po.get(form), fd = f && _fd(form, opts);
    if (!f) return false;
    if (f.sig !== sig) _la.set(form, f.q = { ...opts, confirmed: true, e: NS._navShown, fd, json: _fj(fd, form), ed: _edit(form), b });
    else if (f.q) { f.q = null; _la.set(form, f.tok); }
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
    if (f.q && !_gone(form, f.q.e)) (form.hasAttribute('data-cui-rpc') ? _rpc : _plain)(form, f.q);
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
    if (!document.body.classList.contains('kiln-app') && !node.closest('[data-cui-trusted]')) return;
    let body = node.getAttribute('data-kiln-args') || '';
    // A form sends its fields. A form control that belongs to a form
    // (radio/select/input/textarea with node.form set) carries its value
    // by serializing the enclosing form, the same class as the
    // data-cui-rpc fix below. Explicit data-kiln-args wins on a control;
    // a control with no form keeps the legacy '' body rather than erroring.
    const f = node.tagName === 'FORM' ? node : !body && node.form;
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
  const _E = (m, o, a, b) => Element.prototype[m].call(o, a, b);
  const _conn = (n) => Object.getOwnPropertyDescriptor(Node.prototype, 'isConnected').get.call(n);
  const _res = (form, ok) => {
    try { form && _E('dispatchEvent', form, new CustomEvent('gofastr:formresult', { bubbles: true, detail: { ok } })); } catch (_) {}
  };
  // _gone reports whether the page of a dispatch at page generation e
  // (NS._navShown) is gone: a client navigation committed another page
  // since, or form, when given, left the document. Its answer, whatever
  // it is, is the left page's: it must not land in the next page's
  // signal, nor its errors, toasts or clean state in a layout form that
  // outlived the swap. A write still evicts the cache. The generation
  // counts with no form too: a button's late answer navigated or opened
  // its widget on the next page.
  const _gone = (form, e) => e !== NS._navShown || form && !_conn(form);
  // _errToast says a request failed, through the toasts module or its
  // fallback.
  const _et = (title, body) => NS._toastOrFallback?.({ variant: 'error', title, body, ttl: 6000 });

  // _els is a form's controls, the ones associated from outside the
  // form (form="id") included.
  const _els = (form) => Object.getOwnPropertyDescriptor(HTMLFormElement.prototype, 'elements').get.call(form);
  // hasFormErrors reports whether form shows an error: the validation
  // summary a server-rendered form marks data-hui-form-errors (any child
  // of a form so marked), or a field error, inside it or on a control
  // associated from outside it. A field the server renders with an
  // error marks its control aria-invalid (headless.Field), as
  // formerrors' report does, so the mark finds both.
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
    const attr = (k) => NS._formAttr(src, opts?.submitter, k);
    const url = attr('action') || location.href;
    // Re-check in the module even though core checks before preventing the
    // native submit. The DOM can change while the script is downloading.
    if (!NS._sameOrigin(new URL(url, document.baseURI))) return;
    const enctype = (attr('enctype') || '').toLowerCase();
    const json = enctype === 'application/json';
    if (!json && !src.hasAttribute('data-cui-spa')) return;

    const fd = _fd(src, opts);
    // A file goes by its name; a string has none.
    const params = new URLSearchParams([...fd].map(([k, v]) => [k, v.name ?? v]));
    // A control named "method" shadows form.method. Read attributes instead.
    // Only an explicit GET navigates: a missing method stays the POST this
    // bridge has always sent, so its fields never land in the URL.
    const method = (attr('method') || 'POST').toUpperCase();
    if (method === 'GET') {
      // GET filters are route navigation, not a mutation fetch with a body.
      // Match native GET forms: successful controls replace the action query,
      // repeated names stay repeated, and the action's fragment is retained.
      const dest = new URL(NS._lp?.(url) ?? url, document.baseURI);
      dest.search = params;
      // Programmatic navigation replaces the page instead of opening an
      // intercept layer. Ask the existing guard about that discard scope;
      // its dialog can replay this exact destination after Discard.
      const nav = () => NS.navigate(dest.pathname + dest.search + dest.hash);
      if (!NS._leaveGuard || NS._leaveGuard.ok(document, nav)) nav();
      return;
    }
    // data-cui-spa with no enctype defaults to urlencoded so r.ParseForm()
    // sees the same shape as a native form submit; fetch owns multipart
    // boundaries. The page's token rides the header, as on data-cui-rpc:
    // a JSON body has no field middleware.CSRF reads, and a page may
    // carry only the meta.
    const body = json ? opts?.json ?? _fj(fd, src) : enctype === 'multipart/form-data' ? fd : params;
    const headers = _csrf(body === fd ? {} : { 'Content-Type': json ? 'application/json' : 'application/x-www-form-urlencoded' });
    return _rpc(src, opts, { url, method, body, headers });
  }


  async function _rpc(node, opts, p) {
    let url = p ? p.url : node.getAttribute('data-cui-rpc');
    const method = p ? p.method : (node.getAttribute('data-cui-rpc-method') || 'POST').toUpperCase();
    const sn = node.getAttribute('data-cui-rpc-signal');
    const dismiss = node.hasAttribute('data-cui-rpc-close');
    const et = node.getAttribute('data-cui-rpc-error-toast');
    const ot = node.getAttribute('data-cui-rpc-success-toast');

    // Confirm before touching abort state. Canceling must not abort an older
    // request or leave an unused controller in the per-signal map.
    // opts.confirmed === true means the caller (a submit bridge) already ran
    // the gate on this submit; skip so the user is not prompted twice.

    // A form control that belongs to a form (every radio/input/select/
    // textarea with node.form set) carries its value exactly like a FORM
    // node: serialize the enclosing form so the handler sees name=value.
    // An explicit data-cui-rpc-body (read below) still wins; a control with
    // no enclosing form and no explicit body keeps the legacy empty body.
    // src is node only when node is the form itself.
    const src = node.tagName === 'FORM' ? node : node.form;
    const once = src === node && method === 'POST' && !opts?.input;
    const reset = src === node && node.hasAttribute('data-cui-rpc-reset');
    // sig is a POST form's payload, its lock's key.
    let body = p ? p.body : opts?.b !== undefined ? opts.b : node.getAttribute('data-cui-rpc-body');
    const sig = once && (p ? url + _sig(node, opts) : _sig(node, opts, body));
    // A double click drops before the confirm asks; a changed save asks
    // first, so the queued one goes out confirmed.
    if (once && _po.get(node)?.sig === sig) return void _hd(node, sig, opts, body);
    // The page generation is taken before the confirm module loads: a
    // navigation that commits during the load drops the question, and
    // one that commits while the dialog is open drops the accept, which
    // would read a layout form holding the next page's unsaved edits.
    if (node.getAttribute('data-cui-confirm') && opts?.confirmed !== true) {
      const e = NS._navShown;
      await NS.loadModule('confirm');
      if (!(await NS.ask(node, e))) return;
    }
    if (once && _hd(node, sig, opts, body)) return;
    // The form holds an edit newer than the save while its editable
    // controls now (live) differ from edit, which starts from the
    // queued or current snapshot and moves on reset.
    const live = () => src && _edit(src);
    let edit = src && _ie(src, opts);

    // A trigger that carries a value (a form, a control, a carrier of
    // controls) keeps superseding: the newest value must reach the server.
    const busy = !sn && !src &&
      !node.matches('input,select,textarea') &&
      !node.querySelector(':is(input,select,textarea)[name]');
    if (busy && _rb.has(node)) return;

    // No signal is never a key here, so its lookup aborts nothing.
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
    let fd = null;
    if (!p && !body && src) {
      // The pressed submit button's name=value rides along, as on a
      // native submit; FormData throws on a submitter the form does not own.
      fd = _fd(src, opts);
    } else if (!p && !body) {
      const cs = node.querySelectorAll(':is(input:not([type=file]),select,textarea)[name]');
      if (cs.length) {
        fd = new FormData();
        for (const c of cs) {
          // A form submits a button input only as its submitter: here
          // there is none, and each rode every request with its label.
          // An unchecked box or radio is not sent either.
          if (c.disabled || _btn.test(c.type) || _cb.test(c.type) && !c.checked) continue;
          if (c.selectedOptions) {
            for (const o of c.selectedOptions) fd.append(c.name, o.value);
            continue;
          }
          fd.append(c.name, c.value);
        }
      }
    }
    if (fd) {
      if (method === 'GET') {
        const qs = '' + new URLSearchParams(fd);
        if (qs) url += (url.includes('?') ? '&' : '?') + qs;
      } else if (src && ((src.getAttribute('enctype') || '').toLowerCase() === 'multipart/form-data' || [...fd.values()].some((v) => typeof v !== 'string'))) {
        body = fd;
      } else body = opts?.json ?? _fj(fd, src);
    }

    const widget = p ? '' : node.closest('[data-cui-widget]')?.getAttribute('data-cui-widget') || '';
    // _w is the registered widget named n, never an inherited name.
    const _w = (n) => n && NS._widgets && Object.hasOwn(NS._widgets, n) && NS._widgets[n];
    const we = _w(widget);
    // Bodyless writes also need JSON content type; fetch owns multipart boundaries.
    const headers = p ? p.headers : method === 'GET' || method === 'HEAD'
      ? {} : _csrf(body instanceof FormData ? {} : { 'Content-Type': 'application/json' });
    if (widget) headers['X-FUI-Widget'] = widget;

    // Signal-targeted requests stay clickable because their abort controller
    // makes rapid replacement safe. Value-bearing named inputs inside a form
    // stay enabled too so an overlapping form submit still serializes them;
    // button triggers (including button-type inputs) and unnamed inputs are
    // disabled while in flight.
    const di = !sn && /^(BUTTON|INPUT)$/.test(node.tagName) && (!(src && node.name) || _btn.test(node.type));
    if (di) node.disabled = true;
    if (busy) _rb.add(node);
    if (!p || once) {
      p || node.classList.add('cui-loading');
      _E('setAttribute', node, 'aria-busy', 'true');
      _own.set(node, tok);
    }
    if (once) _lk(node, sig, tok);
    let got; // answered: a later throw is no network failure
    try {
      if (!p && !NS._originOK(url)) return;
      const r = await NS.fetch(NS._lp?.(url) ?? url, {
        method,
        headers,
        body: body || undefined,
        signal: ctl?.signal,
        credentials: 'same-origin',
      });
      got = true;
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
      if (r.ok && !r.redirected) {
        NS._inval?.(r);
        if (ro && method !== 'GET') NS.invalidate(ro);
      }
      if (gone()) return;
      if (r.redirected) {
        if (p) {
          if (r.url) {
            if (!r.ok || edit === live()) _res(src, r.ok);
            if (!NS._originOK(r.url)) throw new Error('cross-origin redirect');
            location.assign(r.url);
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
          } catch (_) {}
          _et(et || NS.say('runtime.request_failed_status', 'Request failed ({{status}})', { status: r.status }), msg);
        }
        return;
      }
      // A form the reader edited after this save went out stays dirty
      // and keeps the edits: no clean report, and (asked again once the
      // body is read) no reset, close or navigate below.
      if (edit === live()) _res(src, true);
      // Clear prior errors only after the server accepts the form (not before
      // fetch, which flashes borders and collapses error slots mid-flight).
      if (src) _ce(src, gone);
      const th = r.headers.get('X-Gofastr-Toast');
      if (th) NS._dispatchToastHeader(th);
      if (p) return;
      const ps = r.headers.get('X-Gofastr-Push-State') || node.getAttribute('data-cui-push-state');
      if (ps) try {
        // Through the router's choke point (entry id + currentPath).
        // nav is absent from the embed composition, so fall back to a
        // raw write there, an embed has no router state to keep.
        NS._pushURL ? NS._pushURL(ps) : (history.pushState(null, '', ps), NS._setCurrentPath(location.pathname + location.search));
      } catch (_) {}

      const data = await (isJSON(r) ? r.json() : r.text());
      // A newer dispatch may own the form, or its page may have gone,
      // during the body read.
      if (gone()) return;
      if (sn) NS.setSignal(sn, data);
      // Checked after the body read and the signal broadcast: a newer
      // dispatch may have started during either, and a signal listener
      // may have started one itself or detached the form.
      if (gone()) return;
      // An edit typed while the body streamed in (e) keeps the form: it
      // is not closed, reset or navigated away from.
      const e = edit !== live();
      let cl = dismiss && !e && we;
      cl?.dismiss?.();
      cl &&= _gone(src, tok.e);
      const left = () => st() || _gone(!cl && src, tok.e) || !cl && edit !== live();
      // Through the prototype: a control named reset shadows the form's.
      // Refresh edit after reset so the runtime's own reset never reads
      // as a newer edit when an open or navigate checks left() below.
      if (reset && !e) HTMLFormElement.prototype.reset.call(node), edit = live();

      // data-cui-rpc-after-done is written through dataset so repeated clicks
      // cannot reapply one-shot text or disabled state.
      if (!node.dataset.cuiRpcAfterDone) {
        const af = node.getAttribute('data-cui-rpc-after-text');
        if (af !== null) node.textContent = af;
        if (node.hasAttribute('data-cui-rpc-after-disable')) {
          _E('setAttribute', node, 'aria-disabled', 'true');
          if ('disabled' in node) node.disabled = true;
        }
        node.dataset.cuiRpcAfterDone = '1';
      }
      const scrollSel = node.getAttribute('data-cui-rpc-scroll-to');
      if (scrollSel) {
        // The hint must never corrupt the result: this lookup runs after
        // the response signal is set, in its own try, so a malformed
        // selector degrades to a no-op instead of landing in the outer
        // catch that would overwrite the signal with the network-error
        // object.
        try {
          const tg = document.querySelector(scrollSel);
          queueMicrotask(() => tg?.scrollIntoView({ behavior: 'smooth', block: 'nearest' }));
        } catch (_) {}
      }

      _w(node.getAttribute('data-cui-rpc-refresh') || widget)?.pollNow?.();

      const op = node.getAttribute('data-cui-rpc-open');
      if (op) NS.loadModule('widgets').then(() => left() || NS.openWidget(op)).catch(() => {});
      // A success toast fires BEFORE the navigate below: the stack lives
      // outside the swapped region, so the toast outlives the navigation
      // its RPC triggered — a save that lands on the record page still
      // says "Saved". _toastOrFallback keeps it reachable when the
      // feedback module cannot load.
      // Its action (Undo) passes through as the attribute's JSON: the
      // feedback module parses it and puts it on the toast's button.
      if (ot !== null) await NS._toastOrFallback?.({ variant: 'success', title: ot || NS.say('runtime.done', 'Done'), ttl: 6000, action: node.getAttribute('data-cui-rpc-success-action') });
      const dest = node.getAttribute('data-cui-rpc-navigate');
      // A save inside an intercept layer returns to the layer (or the
      // page under the stack) it names instead of leaving the stack.
      // A navigation that committed while the toast module loaded took
      // the reader elsewhere: the save's destination is not theirs now.
      if (dest && !left() && !NS._interceptReturn?.(dest, node)) {
        // The page this ran on left the screen cache above, so Back
        // after a delete fetches the record again.
        try { NS.navigate(dest, { force: true }); }
        catch (_) {}
      }
    } catch (err) {
      if (err?.name === 'AbortError' || gone()) return;
      if (p) {
        // The write may have committed. Surface the failure so the user does not
        // press submit again and duplicate it.
        console.error('[gofastr] form submit could not complete', err);
        _res(src, false);
        NS.toast?.({ variant: 'error', title: NS.say('runtime.submit_failed', 'Could not complete that submission.'), ttl: 6000 });
        return;
      }
      // A form fetch that never answered (offline) toasts, opted in or
      // not, and the leave guard keeps the edits unsaved.
      const lost = src && !got;
      lost && _res(src, false);
      const text = NS.say('runtime.network_error', 'Network error: please try again');
      if (lost || et !== null) _et(et || NS.say('runtime.request_failed', 'Request failed'), text);
      if (sn) NS.setSignal(sn, { ok: false, status: 0, text });
    } finally {
      // First: the form's hold ends whatever the cleanup below meets,
      // and a dropped queued save hands the busy state back to tok.
      if (once) _rel(node, tok);
      if (_ctls.get(sn) === ctl) _ctls.delete(sn);
      if (busy) _rb.delete(node);
      // A dispatch that took the node over owns its busy state now.
      if (_own.get(node) === tok) {
        // An after-disable that already ran keeps the node disabled.
        if (di && !(node.hasAttribute('data-cui-rpc-after-disable') && node.dataset.cuiRpcAfterDone)) node.disabled = false;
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
    if (!node) return;
    // Any dispatch drops the node's pending input timer: an input
    // re-arms it below, and a submit or click sends the newest value
    // now, so the timer would only POST the same form a second time.
    const k = node.tagName === 'FORM' ? node : node.form || node;
    clearTimeout(_idt.get(k));
    if (sr === 'input') {
      const ms = parseInt(node.getAttribute('data-cui-rpc-debounce-ms'), 10) || 250, e = NS._navShown;
      _idt.set(k, setTimeout(() => {
        // A form that left the page (a navigation, a swap) is gone
        // with what the reader typed, and a layout form that outlived
        // the swap holds the next page's edits by now: neither value
        // may land on the next page.
        _gone(node, e) || _rpc(node, { input: true });
      }, ms));
      return;
    }
    if (node.hasAttribute('data-kiln-tool')) return _kiln(node);
    return (node.hasAttribute('data-cui-rpc') ? _rpc : _plain)(node, opts);
  }

  NS._csrf = _csrf;
  NS.dispatchRPC = dispatchRPC;
  (NS.loadedModules ||= {}).rpc = true;
})();
