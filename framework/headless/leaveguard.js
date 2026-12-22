(function () {
  'use strict';
  const NAME = 'headless-leaveguard';
  const NS = window.__gofastr = window.__gofastr || {};
  if (NS.loadedModules && Object.prototype.hasOwnProperty.call(NS.loadedModules, NAME)) return;
  NS.loadedModules = NS.loadedModules || {};
  NS.loadedModules[NAME] = true;

  // One shared "changed" state per guarded form. A form marked
  // data-hui-leave-guard becomes dirty on input/change and clean again
  // once a submit commits (the rpc module's gofastr:formresult ok, or a
  // native submit nobody cancelled), on a reset, or once every edited
  // control is back to what it held at the last save or as rendered. A move asks only when
  // it would discard a dirty form: a link (gofastr:beforenavigate),
  // Back or Forward on a page (the router's first popstate hook), and
  // the intercept module's close paths (through _leaveGuard.ok, scoped
  // to the layers they drop); beforeunload is armed while any form is
  // dirty so a reload or tab close gets the browser's own prompt.
  //
  // The hooks the guard answers are synchronous, and the kit's dialog is
  // not. On a page carrying the kit's <template data-cui-confirm-dialog>
  // the guard declines the move at once, then asks in that dialog (the
  // confirm module's askWords, worded by the form's
  // data-hui-leave-guard-message, -title, -accept and -cancel, with the danger
  // accept); Cancel leaves everything where the decline put it, and
  // Discard cleans the dirty forms in the move's scope and makes the
  // move again through the retry its caller passed. A page without the
  // template, a caller that passes no retry, or a browser with no
  // module loader asks with window.confirm, the synchronous fallback.
  const GUARD = '[data-hui-leave-guard]';
  // dirty maps a form to what was edited in it: the native controls
  // that differ now, and the form itself for an edit that cannot be
  // compared. saved holds a control's state at the last save, which
  // stands in for the rendered one.
  const dirty = new WeakMap();
  const saved = new WeakMap();
  let armed = false;

  // The guarded form an event belongs to: a control's own form, which
  // form="id" names even from outside the form element (a header
  // field, a toolbar select), else the guard around the node.
  function guardOf(el) {
    if (!el) return null;
    // A form's own .form is a named control called "form", never an owner.
    const f = el.tagName !== 'FORM' ? el.form : null;
    if (f && f.matches && f.matches(GUARD)) return f;
    return el.closest ? el.closest(GUARD) : null;
  }

  // dirtyIn walks the scope the move would discard: an element (a
  // layer), several (a stack's closing layers), or the whole document.
  function dirtyIn(scope) {
    const roots = scope ? (Array.isArray(scope) ? scope : [scope]) : [document];
    for (const root of roots) {
      if (!root) continue;
      if (root.matches && root.matches(GUARD) && dirty.has(root)) return root;
      if (root.querySelectorAll) {
        for (const f of root.querySelectorAll(GUARD)) {
          if (dirty.has(f)) return f;
        }
      }
    }
    return null;
  }

  function messageOf(f) {
    return f.getAttribute('data-hui-leave-guard-message') || NS.say('headless.leave_guard', 'You have unsaved changes.');
  }

  // Asks the document at the moment it fires: a dirty form removed since
  // (a closed layer, a replaced pane, a dismissed widget) discards
  // nothing on reload, and no removal path has to remember to disarm.
  function onBeforeUnload(e) {
    if (!dirtyIn(document)) { syncBeforeUnload(); return; }
    e.preventDefault();
    e.returnValue = '';
  }

  function syncBeforeUnload() {
    const any = !!dirtyIn(document);
    if (any && !armed) {
      window.addEventListener('beforeunload', onBeforeUnload);
      armed = true;
    } else if (!any && armed) {
      window.removeEventListener('beforeunload', onBeforeUnload);
      armed = false;
    }
  }

  // The state also shows as data-hui-dirty, on the form and on every
  // control that names it by form= from outside (a header Save), so
  // styling can follow it.
  function setDirty(el, on) {
    if (on) el.setAttribute('data-hui-dirty', '');
    else el.removeAttribute('data-hui-dirty');
  }

  function reflect(f, on) {
    setDirty(f, on);
    if (!f.id) return;
    for (const c of document.querySelectorAll('[form="' + CSS.escape(f.id) + '"]')) {
      setDirty(c, on);
    }
  }

  function mark(f, on) {
    if (!f) return;
    if (on) dirty.has(f) || dirty.set(f, new Set([f]));
    else dirty.delete(f);
    reflect(f, on);
    syncBeforeUnload();
  }

  // stateOf reads a control the reader edits directly, now or as it was
  // rendered, and answers null for anything else: a hidden input's
  // rendered value follows its value, and an editor or a file has none.
  function stateOf(c, first) {
    if (c.tagName === 'SELECT') {
      const o = [...c.options], some = o.some((x) => x.defaultSelected);
      return JSON.stringify(o.map((x, i) => first ? (some || c.multiple ? x.defaultSelected : i === 0) : x.selected));
    }
    if (c.tagName !== 'TEXTAREA' && (c.tagName !== 'INPUT' || /^(hidden|file|button|submit|reset|image)$/.test(c.type))) return null;
    if (/^(checkbox|radio)$/.test(c.type)) return String(first ? c.defaultChecked : c.checked);
    return first ? c.defaultValue : c.value;
  }

  // A control outside its form names it, so every named one is a candidate.
  const controls = () => document.querySelectorAll(GUARD + ' :is(input,select,textarea),[form]');
  function forget(f) {
    for (const c of controls()) if (guardOf(c) === f) saved.delete(c);
  }
  // keep takes the form as it stands for the saved one.
  function keep(f) {
    for (const c of controls()) if (guardOf(c) === f) saved.set(c, stateOf(c));
  }

  function edited(e) {
    const c = e.target, f = guardOf(c);
    if (!f) return;
    const edits = dirty.get(f) || new Set(), now = stateOf(c);
    // Picking one radio also unpicks another, so each of the group counts.
    const all = c.type === 'radio' && c.name ? [...controls(f)].filter((r) => r.type === 'radio' && r.name === c.name && guardOf(r) === f) : [c];
    for (const x of all) {
      if (now !== null && stateOf(x) === (saved.get(x) ?? stateOf(x, true))) edits.delete(x);
      else edits.add(now === null ? f : x);
    }
    if (edits.size) dirty.set(f, edits);
    mark(f, edits.size > 0);
  }

  // Capture so a component that stops propagation cannot hide an edit.
  document.addEventListener('input', edited, true);
  document.addEventListener('change', edited, true);
  document.addEventListener('reset', function (e) {
    const f = guardOf(e.target);
    if (f) forget(f);
    mark(f, false);
  }, true);
  // A submit commits the form only when it goes ahead. The router's
  // submit listener cancels both a declined data-cui-confirm and every
  // submit it carries over RPC, so the outcome is read at each end: a
  // native submit still uncancelled when it reaches window (after every
  // document listener) leaves the page, and a carried one reports
  // through gofastr:formresult; until then the edits are unsaved.
  window.addEventListener('submit', function (e) {
    if (!e.defaultPrevented) mark(guardOf(e.target), false);
  });
  document.addEventListener('gofastr:formresult', function (e) {
    if (!e.detail) return;
    const f = guardOf(e.target), ok = e.detail.ok !== false;
    if (f && ok) keep(f);
    mark(f, !ok);
  });

  // One dialog at a time: a move made while it is open (Back under a
  // modal dialog) is declined without a second ask.
  let asking = false;

  function themed() {
    return typeof NS.loadModule === 'function' &&
      !!document.querySelector('template[data-cui-confirm-dialog]');
  }

  function discard(scope) {
    for (let f = dirtyIn(scope); f; f = dirtyIn(scope)) mark(f, false);
  }

  // ask answers whether the move may go ahead now. retry makes the same
  // move again; with it, on a themed page, the answer is no for now and
  // the dialog decides.
  function ask(scope, retry) {
    const f = dirtyIn(scope);
    if (!f) return true;
    if (asking) return false;
    if (typeof retry !== 'function' || !themed()) {
      return typeof window.confirm !== 'function' || !!window.confirm(messageOf(f));
    }
    asking = true;
    NS.loadModule('confirm')
      .then(function () {
        return NS.askWords({
          message: messageOf(f),
          title: f.getAttribute('data-hui-leave-guard-title'),
          accept: f.getAttribute('data-hui-leave-guard-accept'),
          cancel: f.getAttribute('data-hui-leave-guard-cancel'),
          danger: true,
        });
      })
      .then(function (yes) {
        asking = false;
        if (!yes) return;
        discard(scope);
        retry();
      }, function () { asking = false; });
    return false;
  }

  // Fires only for clicks the router is about to take. The intercept
  // module, when loaded, says what the click discards: nothing when it
  // stacks a layer over the edits (or refuses at the cap), the top pane
  // when a query move re-renders it, and the whole document when it
  // will not claim the click at all.
  // Discard clicks the link again (its forms clean now, so the router
  // takes it), or navigates to its path when it has left the page.
  document.addEventListener('gofastr:beforenavigate', function (e) {
    const d = e.detail || {};
    const scope = NS._interceptScope ? NS._interceptScope(d.path || '', d.anchor) : undefined;
    if (scope === null) return;
    const again = function () {
      if (d.anchor && d.anchor.isConnected) d.anchor.click();
      else if (typeof NS.navigate === 'function' && d.path) NS.navigate(d.path);
    };
    if (!ask(scope, again)) {
      const epoch = NS._navEpoch;
      ++NS._navEpoch;
      const base = NS._navBase;
      if (base != null) {
        NS._pushURL(base, { replace: true });
        NS._setCurrentPath(base);
        NS._navBase = null;
        NS.doc.removeHtmlAttr('aria-busy');
        for (const el of document.querySelectorAll('[aria-busy]')) {
          if (el._cuiBusy === epoch) el.removeAttribute('aria-busy');
        }
      }
      e.preventDefault();
    }
  });

  // Back and Forward. Back cannot be cancelled, and a popstate listener
  // of our own would run after the router's (it registered first), which
  // may already have swapped a cached page in. So the guard rides the
  // one hook the router calls before it does anything:
  // _interceptPopstate, true = handled, stand down. The property is
  // wrapped rather than assigned so the intercept module, loaded before
  // or after this one, keeps its claim: an open stack guards its own
  // moves, and the guard asks only when no stack is open and the move
  // leaves this page (a hash-only move discards nothing). A move whose
  // only change is a pane or widget deep link asks too: it can drop a
  // form inside that pane or widget, and the guard cannot see which.
  //
  // Declined, the move is undone with history.go(delta), so no entry is
  // added or dropped. Every entry the router writes through _pushURL is
  // tagged {hlg: {d, i}}: d names this numbering, i the entry's
  // position in it. A push numbers its entry one past the entry it
  // left, and only when that entry carries a tag of the same numbering;
  // anything else starts a fresh one, so a position is never derived
  // across an entry the guard did not write (an intercept layer's raw
  // push). A destination without a usable tag falls back to pushing
  // the left URL again. `repair` is the position the undo must land
  // on; a landing anywhere else falls back the same way. Discard makes
  // the move again: by the same distance (the dialog answers after the
  // undo has landed), or, when the distance was not known, to the URL
  // it was headed for.
  let here = location.pathname + location.search;
  let inner = NS._interceptPopstate;
  let numbering = '';
  let pos = 0;
  let repair = null;
  function tagOf() {
    const t = history.state && history.state.hlg;
    return t && t.d === numbering ? t : null;
  }
  function tag(i) {
    if (i === null) {
      numbering = Math.random().toString(36).slice(2);
      i = 0;
    }
    pos = i;
    try { history.replaceState(Object.assign({}, history.state, { hlg: { d: numbering, i: i } }), '', location.href); } catch (_) {}
  }
  function pushBack() {
    history.pushState(null, '', here);
    tag(null);
  }
  function replay(delta, dest) {
    if (delta) history.go(delta);
    else if (typeof NS.navigate === 'function') NS.navigate(dest);
  }
  function guardedPopstate() {
    const t = tagOf();
    const to = location.pathname + location.search;
    if (repair !== null) {
      const want = repair;
      repair = null;
      if (!t || t.i !== want || to !== here) pushBack();
      return true;
    }
    if (!(NS._interceptOpen && NS._interceptOpen())) {
      if (to !== here) {
        const delta = t && pos !== null && t.i !== pos ? t.i - pos : 0;
        const dest = to + location.hash;
        if (!ask(document, function () { replay(delta, dest); })) {
          if (delta) {
            repair = pos;
            history.go(-delta);
          } else {
            pushBack();
          }
          return true;
        }
        here = to;
      }
    }
    pos = t ? t.i : null;
    return inner ? inner() : false;
  }
  Object.defineProperty(NS, '_interceptPopstate', {
    configurable: true,
    get: function () { return guardedPopstate; },
    set: function (f) { inner = f; },
  });

  // The kernel-side seam: the intercept module's close paths (Esc, the
  // close control, a popstate that would close layers or refetch a
  // pane) ask through here, scoped to the content the move discards,
  // passing the retry that makes their move again.
  NS._leaveGuard = { ok: ask, carry: carry };

  // A save that comes back to its own page redraws the page, and the
  // other forms on it with it. carry puts what they hold aside for the
  // redraw, so one save neither discards nor asks about the rest, and
  // bring puts it back. It stays in this tab, for this path, for one
  // load within a minute. An edit that cannot be put back (a file, an
  // editor, a guard that is no form) carries nothing, and the browser
  // asks as before.
  // A hidden input keeps the new page's value unless it is marked
  // data-hui-carry: the version an edit began from belongs to the edit.
  const KEEP = 'gofastr:carry';
  const named = (f) => [...controls(f)].filter((c) => c.name && guardOf(c) === f && (stateOf(c) !== null || c.hasAttribute('data-hui-carry')));
  const place = (f) => {
    const a = f.getAttribute('action') || '';
    return [a, [...document.querySelectorAll('form' + GUARD)].filter((x) => (x.getAttribute('action') || '') === a).indexOf(f)];
  };
  function carry(url) {
    if (new URL(url, location.href).pathname !== location.pathname) return;
    const held = [...document.querySelectorAll(GUARD)].filter((f) => dirty.has(f));
    if (!held.length || held.some((f) => f.tagName !== 'FORM' || dirty.get(f).has(f))) return;
    const forms = held.map((f) => ({
      at: place(f),
      said: [...dirty.get(f)].filter((c) => /^(TEXTAREA|INPUT)$/.test(c.tagName) && !/^(checkbox|radio|password)$/.test(c.type) && c.value.trim()).map((c) => c.value).join('\n\n'),
      has: named(f).map((c) => [c.name, c.tagName === 'SELECT' ? [...c.options].filter((o) => o.selected).map((o) => o.value) : /^(checkbox|radio)$/.test(c.type) ? [c.value, c.checked] : c.value]),
    }));
    try { sessionStorage.setItem(KEEP, JSON.stringify({ path: location.pathname, at: Date.now(), forms: forms })); } catch (_) { return; }
    for (const f of held) mark(f, false);
  }
  function bring() {
    let k = null;
    try {
      k = JSON.parse(sessionStorage.getItem(KEEP));
      sessionStorage.removeItem(KEEP);
    } catch (_) {}
    if (!k || k.path !== location.pathname || Date.now() - k.at > 60000) return;
    const all = [...document.querySelectorAll('form' + GUARD)];
    for (const h of k.forms) {
      const f = all.find((x) => String(place(x)) === String(h.at));
      const now = f ? named(f) : [];
      // A form that asks for other things now is another form. The words
      // for a form that is gone are shown until the reader closes them.
      if (!f || now.length !== h.has.length || now.some((c, i) => c.name !== h.has[i][0])) {
        if (h.said) NS._toastOrFallback?.({ variant: 'warning', title: NS.say('headless.leave_guard_unsent', 'What you wrote was not sent.'), body: h.said });
        continue;
      }
      now.forEach((c, i) => {
        const v = h.has[i][1];
        if (c.tagName === 'SELECT') for (const o of c.options) o.selected = v.includes(o.value);
        else if (/^(checkbox|radio)$/.test(c.type)) { if (c.value === v[0]) c.checked = v[1]; }
        else c.value = v;
        if (c.type === 'hidden' || stateOf(c) === stateOf(c, true)) return;
        c.dispatchEvent(new Event('input', { bubbles: true }));
        for (let d = c.closest('details'); d; d = d.parentElement?.closest('details')) d.open = true;
      });
    }
  }

  // The page the popstate guard compares against moves with the router:
  // every history write it makes (a click, navigate(), an RPC's
  // X-Gofastr-Push-State, a widget deep link) goes through _pushURL,
  // and a load it starts from popstate ends in gofastr:navigate. A
  // navigation's dropped forms are the scanner's job (the kernel reruns
  // it on gofastr:navigate).
  // The same wrap numbers the entry: a push one past a tagged entry it
  // left, a replace (which writes a fresh state) the left entry's own
  // position.
  const push = NS._pushURL;
  if (typeof push === 'function') {
    NS._pushURL = function (...args) {
      const o = args[1];
      const left = tagOf();
      const r = push.apply(this, args);
      here = location.pathname + location.search;
      tag(left ? left.i + (o && o.replace ? 0 : 1) : null);
      return r;
    };
  }
  tag(null);
  window.addEventListener('gofastr:navigate', function () {
    here = location.pathname + location.search;
  });

  function scan() { syncBeforeUnload(); }
  scan();
  bring();
  NS._moduleScanners = NS._moduleScanners || {};
  NS._moduleScanners[NAME] = scan;
})();
