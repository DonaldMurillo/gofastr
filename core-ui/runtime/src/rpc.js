// GoFastr runtime module, RPC dispatch
//
// Core owns the document click, submit, and input bridges so an interaction
// that lands before this file arrives is retained. This module owns request
// construction, response effects, abort deduplication, and kiln POSTs. It
// registers no document listeners; every entry comes through dispatchRPC.
(() => {
  'use strict';
  /* gofastr:json-response-check */
  window.__gofastr = window.__gofastr || {};
  const NS = window.__gofastr;

  // Per-signal abort controllers make rapid clicks last-write-wins. A new
  // dispatch aborts the prior request targeting the same signal so network
  // response order cannot roll pagination or filtering back.
  const _rpcInFlight = new Map();
  // The latest dispatch per node and per form. A node with no signal has
  // no abort controller, so two quick submits of one form race; an answer
  // to a dispatch its form (or, outside a form, its node) has since
  // superseded is dropped before it touches the page (a late refusal must
  // not paint over a newer success, nor a late success clear a newer
  // refusal). The node's own entry decides only its busy state, so a
  // button superseded by its form's submit still re-enables.
  const _rpcLatest = new WeakMap();
  // Triggers with nothing to supersede them (no response signal, no form)
  // while a dispatch is in flight. A second click on such a node is
  // dropped: a span or link cannot be disabled, and two clicks during the
  // cold module load both reached dispatch, so both POSTs landed.
  const _rpcBusy = new WeakSet();
  // FORM node -> its submitted POST in flight: {sig, tok, q}. A POST
  // creates: a double-click plus Ctrl+S sent three and an entity with no
  // unique key got three rows. A re-submit of the payload in flight is
  // dropped; one that differs is queued (the latest only, in q) and goes
  // out when the first settles, because the newest value must reach the
  // server. The queued save supersedes the one in flight, so the older
  // answer touches nothing. A POST that has not answered in POST_HOLD_MS
  // releases the form (the request is left to finish), so a hung request
  // never locks it until reload. PUT and PATCH replace state, so their
  // newest value supersedes at once, and an input-triggered dispatch
  // (search as you type) always goes out.
  const _formPosting = new WeakMap();
  const POST_HOLD_MS = 30000;
  // _formSig is what a POST form would send: a re-submit is a double
  // click only when it matches the request in flight.
  const _formSig = (f, o) => f.getAttribute('data-cui-rpc-body') ||
    JSON.stringify([...new FormData(f, o?.submitter?.form === f ? o.submitter : null)]
      .map(([k, v]) => [k, v.name ? [v.name, v.size, v.lastModified] : v]));
  // _formHold reports whether a POST is in flight for form, dropping a
  // re-submit of its payload (and any queued edit: the newest value is
  // the one already out) or queueing a different one.
  const _formHold = (form, sig, opts) => {
    const f = _formPosting.get(form);
    if (!f) return false;
    if (f.sig !== sig) _rpcLatest.set(form, f.q = { ...opts, confirmed: true });
    else if (f.q) { f.q = null; _rpcLatest.set(form, f.tok); }
    return true;
  };
  // _formRelease ends the hold tok placed and sends the queued save.
  const _formRelease = (form, tok) => {
    const f = _formPosting.get(form);
    if (!f || f.tok !== tok) return;
    clearTimeout(f.timer);
    _formPosting.delete(form);
    if (f.q && form.isConnected) (form.hasAttribute('data-cui-rpc') ? _dispatchRPC : _dispatchPlainForm)(form, f.q);
  };
  // Input-triggered RPC debounce belongs with dispatch state, not the core
  // bridge. The bridge loads this module on the first input and asks this map
  // to schedule the request.
  const _idt = new WeakMap();

  function _csrf(headers) {
    const token = document.querySelector('meta[name="csrf-token"]')?.content;
    if (token) headers['X-CSRF-Token'] = token;
    return headers;
  }

  const _kilnOK = (el) =>
    document.body.classList.contains('kiln-app') || el.closest('[data-cui-trusted]');

  const _kilnPost = (el, body) => {
    // The tool name is DOM-borne (data-kiln-tool) and lands in a URL
    // PATH: without a shape gate a "../../admin/…" value normalizes and
    // re-targets the POST onto any same-origin route, carrying the
    // page's CSRF token. Kiln emits tool names as plain identifiers, so
    // the anchored [A-Za-z0-9_-] class rejects nothing legitimate — the
    // same posture as loadModule's name gate in boot.js.
    const tool = el.getAttribute('data-kiln-tool') || '';
    if (!/^[A-Za-z0-9_-]+$/.test(tool)) return Promise.resolve();
    return NS.fetch('/kiln/tool/' + tool, {
      method: 'POST',
      headers: _csrf({ 'Content-Type': 'application/json' }),
      body,
      credentials: 'same-origin',
      redirect: 'error',
    }).catch(() => {});
  };

  async function _dispatchKiln(node) {
    if (!_kilnOK(node)) return;
    let body = node.getAttribute('data-kiln-args') || '';
    // A form sends its fields. A form control that belongs to a form
    // (radio/select/input/textarea with node.form set) carries its value
    // by serializing the enclosing form, the same class as the
    // data-cui-rpc fix below. Explicit data-kiln-args wins on a control;
    // a control with no form keeps the legacy '' body rather than erroring.
    const f = node.tagName === 'FORM' ? node : !body && node.form;
    if (f) {
      const obj = {};
      new FormData(f).forEach((v, k) => { obj[k] = v; });
      body = JSON.stringify(obj);
    }
    await _kilnPost(node, body);
  }


  // formResult tells one shared "changed" state (headless-leaveguard's
  // data-hui-leave-guard hook) whether a form submit committed: ok on a
  // 2xx, ok:false on a refusal, so a refused save puts the dirt back.
  const formResult = (form, ok) => {
    try { form?.dispatchEvent(new CustomEvent('gofastr:formresult', { bubbles: true, detail: { ok } })); } catch (_) {}
  };

  // _els is a form's controls read through the prototype, so a control
  // named elements cannot shadow the collection. It holds the controls
  // associated from outside the form (form="id") too.
  const _els = (form) => Object.getOwnPropertyDescriptor(HTMLFormElement.prototype, 'elements').get.call(form);
  // hasFormErrors reports whether form shows a field error, inside it or
  // on a control associated from outside it. A field the server renders
  // with an error marks its control aria-invalid (headless.Field), as
  // formerrors' report does, so the mark finds both.
  const INVALID = '[aria-invalid="true"]';
  const hasFormErrors = (form) => form.querySelector(INVALID) || [..._els(form)].some((e) => e.matches(INVALID));
  // clearErrors empties form's field errors once the server accepts it:
  // at once with formerrors loaded, else after loading it, which only a
  // form showing an error (the server's own, on a cold module) pays for.
  // stale reports a newer dispatch owning the form by then.
  const clearErrors = (form, stale) => {
    if (NS._formErrors) NS._formErrors.clear(form);
    else if (hasFormErrors(form)) NS.loadModule('formerrors').then(() => stale() || NS._formErrors.clear(form)).catch(() => {});
  };

  async function _dispatchPlainForm(form, opts) {
    const submitter = opts?.submitter;
    const attr = (name) => NS._formAttr(form, submitter, name);
    const action = attr('action') || location.href;
    // Re-check in the module even though core checks before preventing the
    // native submit. The DOM can change while the script is downloading.
    if (!NS._sameOrigin(new URL(action, document.baseURI))) return;
    const enctype = (attr('enctype') || '').toLowerCase();
    const wantsJSON = enctype === 'application/json';
    if (!wantsJSON && !form.hasAttribute('data-cui-spa')) return;

    const fd = new FormData(form, submitter);
    const params = new URLSearchParams();
    fd.forEach((value, key) => params.append(key, typeof value === 'string' ? value : value.name));
    // A control named "method" shadows form.method. Read attributes instead.
    // Only an explicit GET navigates: a missing method stays the POST this
    // bridge has always sent, so its fields never land in the URL.
    const method = (attr('method') || 'POST').toUpperCase();
    if (method === 'GET') {
      // GET filters are route navigation, not a mutation fetch with a body.
      // Match native GET forms: successful controls replace the action query,
      // repeated names stay repeated, and the action's fragment is retained.
      const dest = new URL(NS._lp?.(action) ?? action, document.baseURI);
      dest.search = params.toString();
      const path = dest.pathname + dest.search + dest.hash;
      // Programmatic navigation replaces the page instead of opening an
      // intercept layer. Ask the existing guard about that discard scope;
      // its dialog can replay this exact destination after Discard.
      const navigate = () => NS.navigate(path);
      if (!NS._leaveGuard || NS._leaveGuard.ok(document, navigate)) navigate();
      return;
    }
    // A POST creates, on this bridge as on a data-cui-rpc form: the
    // same hold drops a re-submit of the payload in flight and queues a
    // changed one behind it. Three quick submits sent three POSTs here.
    // tok.e is the page generation (NS._navShown, bumped when a
    // navigation commits its swap), so a refusal that answers after
    // another page took over is dropped, and one that answers while a
    // navigation is still loading, or after it failed, is reported.
    const postOnce = method === 'POST', tok = { e: NS._navShown };
    if (postOnce) {
      const sig = action + _formSig(form, opts);
      if (_formHold(form, sig, opts)) return;
      const f = { sig, tok, q: null };
      f.timer = setTimeout(() => _formRelease(form, tok), POST_HOLD_MS);
      _formPosting.set(form, f);
      form.setAttribute('aria-busy', 'true');
    }
    // The same supersede rule as a data-cui-rpc form: only the newest
    // submit's answer, and its deferred formerrors work, touches the form.
    _rpcLatest.set(form, tok);
    const stale = () => _rpcLatest.get(form) !== tok;
    // data-cui-spa with no enctype defaults to urlencoded so r.ParseForm()
    // sees the same shape as a native form submit; fetch owns multipart
    // boundaries. The page's token rides the header, as on data-cui-rpc:
    // a JSON body has no field middleware.CSRF reads, and a page may
    // carry only the meta.
    const body = wantsJSON ? _formJSON(fd, form) : enctype === 'multipart/form-data' ? fd : params;
    const headers = _csrf(body === fd ? {} : { 'Content-Type': wantsJSON ? 'application/json' : 'application/x-www-form-urlencoded' });

    try {
      const resp = await NS.fetch(NS._lp?.(action) ?? action, {
        method,
        headers,
        body,
        redirect: 'follow',
        credentials: 'same-origin',
      });
      // A newer submit owns the form: an older answer, a success
      // included, must not clear its refusal or report the form clean.
      if (stale()) return;
      // Reported before the redirect below: a committed form must be
      // clean by the time the page unloads.
      formResult(form, resp.ok);
      if (resp.redirected && resp.url) {
        if (!NS._originOK(resp.url)) throw new Error('cross-origin redirect');
        // A hard navigation preserves the original form contract: the target
        // may not be in the SPA route table, and rebuilding also resets SSE.
        window.location.assign(resp.url);
        return;
      }
      if (!resp.ok) {
        // A refusal is never silent: the server's field errors go in place,
        // or a toast names the status, as on a data-cui-rpc form.
        // tok.e, the page generation at submit, lets formerrors drop a
        // refusal that answers after the reader moved to another page.
        const txt = await resp.text();
        NS.loadModule('formerrors').then(() => stale() || NS._formErrors.report(form, resp.status, txt, opts, tok.e)).catch(() => {});
        return;
      }
      clearErrors(form, stale);
      NS._inval?.(resp);
      const toastHeader = resp.headers.get('X-Gofastr-Toast');
      if (toastHeader) NS._dispatchToastHeader(toastHeader);
    } catch (err) {
      if (stale()) return;
      // The write may have committed. Surface the failure so the user does not
      // press submit again and duplicate it.
      formResult(form, false);
      console.error('[gofastr] form submit could not complete', err);
      NS.toast?.({ variant: 'error', title: NS.say('runtime.submit_failed', 'Could not complete that submission.'), ttl: 6000 });
    } finally {
      if (postOnce) {
        // A dispatch the 30s release let go must not clear the busy
        // mark of the newer one holding the form now.
        const h = _formPosting.get(form);
        if (!h || h.tok === tok) form.removeAttribute('aria-busy');
        _formRelease(form, tok);
      }
    }
  }


  async function _dispatchRPC(node, opts) {
    const path = node.getAttribute('data-cui-rpc');
    const method = (node.getAttribute('data-cui-rpc-method') || 'POST').toUpperCase();
    const responseSignal = node.getAttribute('data-cui-rpc-signal');
    const closeOnSuccess = node.hasAttribute('data-cui-rpc-close');
    const resetOnSuccess = node.hasAttribute('data-cui-rpc-reset') && node.tagName === 'FORM';
    const errToast = node.getAttribute('data-cui-rpc-error-toast');
    const successToast = node.getAttribute('data-cui-rpc-success-toast');

    // Confirm before touching abort state. Canceling must not abort an older
    // request or leave an unused controller in the per-signal map.
    // opts.confirmed === true means the caller (a submit bridge) already ran
    // the gate on this submit; skip so the user is not prompted twice.
    const postOnce = node.tagName === 'FORM' && method === 'POST' && !opts?.input;
    const sig = postOnce ? _formSig(node, opts) : '';
    // A double click drops before the confirm asks; a changed save asks
    // first, so the queued one goes out confirmed.
    if (postOnce && _formPosting.get(node)?.sig === sig) return void _formHold(node, sig, opts);
    if (node.getAttribute('data-cui-confirm') && opts?.confirmed !== true) {
      await NS.loadModule('confirm');
      if (!(await NS.ask(node))) return;
    }
    if (postOnce && _formHold(node, sig, opts)) return;

    // A form control that belongs to a form (every radio/input/select/
    // textarea with node.form set) carries its value exactly like a FORM
    // node: serialize the enclosing form so the handler sees name=value.
    // An explicit data-cui-rpc-body (read above) still wins; a control with
    // no enclosing form and no explicit body keeps the legacy empty body.
    const formSource = node.tagName === 'FORM' ? node : (node.form || null);
    // A trigger that carries a value (a form, a control, a carrier of
    // controls) keeps superseding: the newest value must reach the server.
    const guardBusy = !responseSignal && !formSource &&
      !node.matches('input,select,textarea') &&
      !node.querySelector('input[name],select[name],textarea[name]');
    if (guardBusy && _rpcBusy.has(node)) return;

    // No signal is never a key here, so its lookup aborts nothing.
    _rpcInFlight.get(responseSignal)?.abort();
    const ctl = new AbortController();
    if (responseSignal) _rpcInFlight.set(responseSignal, ctl);

    let body = node.getAttribute('data-cui-rpc-body');
    let resolvedPath = path;
    // The page this dispatch runs on, read before the request: by the
    // time it answers, a push-state or a navigation may have moved the
    // URL. Selectors carry no locale prefix (the kernel's _unlocalize).
    // nav is absent from the embed composition: no cache, nothing to name.
    const ranOn = NS.invalidate && NS._unlocalize(location.pathname) + location.search;
    const tok = { e: NS._navShown };
    _rpcLatest.set(node, tok);
    if (formSource) _rpcLatest.set(formSource, tok);
    const stale = () => _rpcLatest.get(formSource || node) !== tok;
    // A non-form carrier can still own form controls: the combobox
    // renders a <div> carrier so an embedding host <form> survives HTML
    // parsing. Serialize its named, enabled controls exactly like a
    // form so the handler sees name=value; a carrier with no named
    // controls (a plain RPC button) keeps the legacy empty body.
    let fd = null;
    if (!body && formSource) {
      // The pressed submit button's name=value rides along, as on a
      // native submit; FormData throws on a submitter the form does not own.
      const sub = opts?.submitter;
      fd = new FormData(formSource, sub?.form === formSource ? sub : null);
    } else if (!body && !formSource) {
      const controls = node.querySelectorAll('input[name]:not([type=file]),select[name],textarea[name]');
      if (controls.length) {
        fd = new FormData();
        for (const c of controls) {
          // A form submits a button input only as its submitter: here
          // there is none, and each rode every request with its label.
          if (c.disabled || /^(button|submit|reset|image)$/.test(c.type)) continue;
          if ((c.type === 'checkbox' || c.type === 'radio') && !c.checked) continue;
          if (c.tagName === 'SELECT' && c.multiple) {
            for (const o of c.selectedOptions) fd.append(c.name, o.value);
            continue;
          }
          fd.append(c.name, c.value);
        }
      }
    }
    if (fd) {
      if (method === 'GET') {
        const params = new URLSearchParams();
        fd.forEach((v, k) => { if (v != null) params.append(k, String(v)); });
        const qs = params.toString();
        if (qs) resolvedPath = path + (path.includes('?') ? '&' : '?') + qs;
      } else if (formSource && ((formSource.getAttribute('enctype') || '').toLowerCase() === 'multipart/form-data' || formSource.querySelector('input[type="file"]'))) {
        body = fd;
      } else {
        body = _formJSON(fd, formSource);
      }
    }

    const widgetName = node.closest('[data-cui-widget]')?.getAttribute('data-cui-widget') || '';
    const wentry = widgetName && NS._widgets && Object.hasOwn(NS._widgets, widgetName) && NS._widgets[widgetName];
    // Bodyless writes also need JSON content type; fetch owns multipart boundaries.
    const headers = method === 'GET' || method === 'HEAD'
      ? {} : _csrf(body instanceof FormData ? {} : { 'Content-Type': 'application/json' });
    if (widgetName) headers['X-FUI-Widget'] = widgetName;

    // Signal-targeted requests stay clickable because their abort controller
    // makes rapid replacement safe. Other button/input triggers are disabled.
    const wantDisable = !responseSignal && (node.tagName === 'BUTTON' || node.tagName === 'INPUT');
    if (wantDisable) node.disabled = true;
    if (guardBusy) _rpcBusy.add(node);
    if (postOnce) {
      const f = { sig, tok, q: null };
      f.timer = setTimeout(() => _formRelease(node, tok), POST_HOLD_MS);
      _formPosting.set(node, f);
    }
    node.classList.add('cui-loading');
    node.setAttribute('aria-busy', 'true');
    let answered = false; // a later throw is no network failure
    try {
      if (!NS._originOK(resolvedPath)) return;
      const r = await NS.fetch(NS._lp?.(resolvedPath) ?? resolvedPath, {
        method,
        headers,
        body: body || undefined,
        signal: ctl.signal,
        credentials: 'same-origin',
      });
      answered = true;
      if (stale()) return;
      // fetch followed a 3xx (an expired session sends the action to the
      // sign-in page), so this 200 is another URL's answer, not the
      // action's: it did not happen here. No success effect runs and the
      // signal never takes the target's body. A form stays put with what
      // the reader typed (navigating would discard it; a leave guard gets
      // ok:false and keeps the dirt) and says the submit did not complete.
      // Anything else hands the target to the navigator (nav.js
      // _followed: another origin or document loads as one), the way an
      // intercepted overlay hands it a redirect.
      if (r.redirected) {
        if (responseSignal) NS.setSignal(responseSignal, { ok: false, status: 0, text: '' });
        if (formSource) {
          formResult(formSource, false);
          NS._toastOrFallback?.({ variant: 'error', title: NS.say('runtime.submit_failed', 'Could not complete that submission.'), ttl: 6000 });
        } else {
          const to = NS._followed?.(r, '');
          if (to) NS.navigate(to, { force: true });
        }
        return;
      }
      if (!r.ok) {
        const txt = await r.text();
        // A refused form whose page is gone (the form left the document,
        // or a client navigation committed another page) is the left
        // page's: its refusal must not land in the next page's signal,
        // nor its errors in a layout form that outlived the swap.
        if (stale() || (formSource && (!formSource.isConnected || tok.e !== NS._navShown))) return;
        if (responseSignal) NS.setSignal(responseSignal, { ok: false, status: r.status, text: txt });
        // A refused form submission is never silent: the formerrors
        // module renders the server's validation envelope into the
        // fields (demand-loaded; the happy path never pays for it).
        if (formSource) {
          formResult(formSource, false);
          NS.loadModule('formerrors')
            .then(() => { if (!stale()) NS._formErrors.report(formSource, r.status, txt, opts, tok.e); })
            .catch(() => {});
        } else if (errToast !== null) {
          // An opted-in button: the attribute is the title, the server's
          // JSON "error" (textContent in the toast, never markup) the body.
          let msg = '';
          try {
            // The one error envelope every route answers: {error: "..."}.
            const m = JSON.parse(txt)?.error;
            if (typeof m === 'string') msg = m.slice(0, 300);
          } catch (_) {}
          NS._toastOrFallback?.({ variant: 'error', title: errToast || NS.say('runtime.request_failed_status', 'Request failed ({{status}})', { status: r.status }), body: msg, ttl: 6000 });
        }
        return;
      }
      formResult(formSource, true);
      // Clear prior errors only after the server accepts the form (not before
      // fetch, which flashes borders and collapses error slots mid-flight).
      if (formSource) clearErrors(formSource, stale);

      // nav is absent from the embed composition, so invalidation is optional.
      NS._inval?.(r);
      // A write leaves the page it ran on stale: the screen cache holds
      // that page as fetched, before the write, and Back replayed it (a
      // row an island had just added was gone, a deleted record was
      // back). Evict it so the next visit fetches; the visible page is
      // the island answer's or data-cui-rpc-navigate's to update.
      if (ranOn && method !== 'GET') NS.invalidate(ranOn);
      const pushState = r.headers.get('X-Gofastr-Push-State') ||
        node.getAttribute('data-cui-push-state');
      if (pushState) {
        try {
          // Through the router's choke point (entry id + currentPath).
          // nav is absent from the embed composition, so fall back to a
          // raw write there, an embed has no router state to keep.
          if (NS._pushURL) NS._pushURL(pushState);
          else {
            history.pushState(null, '', pushState);
            NS._setCurrentPath(location.pathname + location.search);
          }
        } catch (_) {}
      }

      const toastHeader = r.headers.get('X-Gofastr-Toast');
      if (toastHeader) NS._dispatchToastHeader(toastHeader);
      const data = isJSON(r) ? await r.json() : await r.text();
      if (responseSignal) NS.setSignal(responseSignal, data);
      // Checked after the body read and the signal broadcast: a newer
      // dispatch may have started during either, and a signal listener
      // may have started one itself.
      if (stale()) return;
      if (closeOnSuccess) wentry?.dismiss?.();
      if (resetOnSuccess) node.reset();

      // data-cui-rpc-after-done is written through dataset so repeated clicks
      // cannot reapply one-shot text or disabled state.
      if (!node.dataset.cuiRpcAfterDone) {
        const afterText = node.getAttribute('data-cui-rpc-after-text');
        if (afterText !== null) node.textContent = afterText;
        if (node.hasAttribute('data-cui-rpc-after-disable')) {
          node.setAttribute('aria-disabled', 'true');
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
          const target = document.querySelector(scrollSel);
          if (target) Promise.resolve().then(() => {
            try { target.scrollIntoView({ behavior: 'smooth', block: 'nearest' }); }
            catch (_) {}
          });
        } catch (_) {}
      }

      const refreshName = node.getAttribute('data-cui-rpc-refresh') || widgetName;
      (NS._widgets && Object.hasOwn(NS._widgets, refreshName) && NS._widgets[refreshName])?.pollNow?.();

      const openWidgetName = node.getAttribute('data-cui-rpc-open');
      if (openWidgetName) {
        NS.loadModule('widgets').then(() => {
          if (!stale()) NS.openWidget(openWidgetName);
        }).catch(() => {});
      }
      // A success toast fires BEFORE the navigate below: the stack lives
      // outside the swapped region, so the toast outlives the navigation
      // its RPC triggered — a save that lands on the record page still
      // says "Saved". _toastOrFallback keeps it reachable when the
      // feedback module cannot load.
      // Its action (Undo) passes through as the attribute's JSON: the
      // feedback module parses it and puts it on the toast's button.
      if (successToast !== null) await NS._toastOrFallback?.({ variant: 'success', title: successToast || NS.say('runtime.done', 'Done'), ttl: 6000, action: node.getAttribute('data-cui-rpc-success-action') });
      const dest = node.getAttribute('data-cui-rpc-navigate');
      // A save inside an intercept layer returns to the layer (or the
      // page under the stack) it names instead of leaving the stack.
      if (dest && !stale() && !NS._interceptReturn?.(dest, node)) {
        // The page this ran on left the screen cache above, so Back
        // after a delete fetches the record again.
        try { NS.navigate(dest, { force: true }); }
        catch (_) {}
      }
    } catch (err) {
      if (err?.name === 'AbortError' || stale()) return;
      // A form fetch that never answered (offline) toasts, opted in or
      // not, and the leave guard keeps the edits unsaved.
      const lost = formSource && !answered;
      if (lost) formResult(formSource, false);
      const text = NS.say('runtime.network_error', 'Network error: please try again');
      if (lost || errToast !== null) {
        NS._toastOrFallback?.({ variant: 'error', title: errToast || NS.say('runtime.request_failed', 'Request failed'), body: text, ttl: 6000 });
      }
      if (responseSignal) NS.setSignal(responseSignal, { ok: false, status: 0, text });
    } finally {
      if (_rpcInFlight.get(responseSignal) === ctl) _rpcInFlight.delete(responseSignal);
      if (guardBusy) _rpcBusy.delete(node);
      // A superseded dispatch leaves the busy state to the newer one.
      if (_rpcLatest.get(node) === tok) {
        const sticky = node.hasAttribute('data-cui-rpc-after-disable') &&
          node.dataset.cuiRpcAfterDone === '1';
        if (!sticky && wantDisable) node.disabled = false;
        node.classList.remove('cui-loading');
        node.removeAttribute('aria-busy');
      }
      if (postOnce) _formRelease(node, tok);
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
  function _formJSON(fd, form) {
    const obj = {};
    for (const k of fd.keys()) {
      const v = fd.getAll(k);
      obj[k] = v.length > 1 && !_hiddenCheckboxPair(form, k) ? v : v[v.length - 1];
    }
    return JSON.stringify(obj);
  }

  // _hiddenCheckboxPair reports whether name's controls in form are
  // exactly one hidden input followed by one checkbox: the pair a bool
  // field renders so an unchecked box still submits its value.
  function _hiddenCheckboxPair(form, name) {
    const els = form && _els(form).namedItem(name);
    return els?.length === 2 && els[0].type === 'hidden' && els[1].type === 'checkbox';
  }

  async function dispatchRPC(node, source, opts) {
    if (!node) return;
    // Any dispatch drops the node's pending input timer: an input
    // re-arms it below, and a submit or click sends the newest value
    // now, so the timer would only POST the same form a second time.
    clearTimeout(_idt.get(node));
    if (source === 'input') {
      const ms = parseInt(node.getAttribute('data-cui-rpc-debounce-ms'), 10) || 250;
      _idt.set(node, setTimeout(() => {
        // A form that left the page (a navigation, a swap) is gone
        // with what the reader typed: its stale value must not land
        // on the next page.
        if (node.isConnected) _dispatchRPC(node, { input: true });
      }, ms));
      return;
    }
    if (node.hasAttribute('data-kiln-tool')) return _dispatchKiln(node);
    return (node.hasAttribute('data-cui-rpc') ? _dispatchRPC : _dispatchPlainForm)(node, opts);
  }

  Object.assign(NS, {
    _csrf,
    dispatchRPC,
  });
  (NS.loadedModules ||= {}).rpc = true;
})();
