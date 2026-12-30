// GoFastr runtime module, confirm
// Attributes: data-cui-confirm, data-cui-confirm-dialog, data-cui-confirm-title, data-cui-confirm-accept, data-cui-confirm-cancel, data-cui-confirm-tone, data-cui-confirm-if, data-cui-confirm-part.
(() => {
  'use strict';
  window.__gofastr = window.__gofastr || {};
  const NS = window.__gofastr;
  const A = 'data-cui-confirm';
  const _x = (m, el, ...a) => (NS._E ? NS._E(m, el, ...a) : el[m](...a));
  const _ga = (el, k) => _x('getAttribute', el, k);
  const _ok = () => (NS._ok ||= new WeakSet());

  function part(root, name) {
    for (const el of root.querySelectorAll('[data-cui-confirm-part]')) {
      if (el.getAttribute('data-cui-confirm-part') === name) return el;
    }
    return null;
  }

  // ask asks el's question on page generation e (NS._navShown when the
  // caller took it, before this module loaded). A navigation that
  function ask(el, e = NS._navShown) {
    const live = () => e === NS._navShown;
    // A second ask is declined here, before it could drop the first one's mark.
    if (!live() || busy()) return Promise.resolve(false);
    // A question nobody is asked answers in a task of its own: the browser
    // drops a requestSubmit made while the submit event is still going round.
    const held = _ga(el, A + '-if');
    if (held && ![...document.querySelectorAll(held)].some((c) => c.value?.trim())) return new Promise((r) => setTimeout(() => r(live())));
    // Regions that redraw wait while a control in them is asked about: a
    // form swapped out behind its dialog submits nothing. The mark goes
    _x('setAttribute', el, A + 'ing', '');
    return askWords({
      message: _ga(el, A) || '',
      title: _ga(el, A + '-title'),
      accept: _ga(el, A + '-accept'),
      cancel: _ga(el, A + '-cancel'),
      danger: _ga(el, A + '-tone') === 'danger',
    }, live).then((ok) => ok && live()).finally(() => setTimeout(() => {
      _x('removeAttribute', el, A + 'ing');
      document.dispatchEvent(new Event('gofastr:confirmed'));
    }));
  }

  // One question at a time. A second ask while one waits on its sheets
  // or stands open (a double click, a second gated control) is declined:
  let pending = null;
  const busy = () => !!pending && (pending.opened ? pending.dlg.isConnected : pending.live());

  // sheetsReady resolves when every sheet the dialog names (its own root
  // included) has loaded or failed, each wait bounded like the kernel's.
  function sheetsReady(dlg) {
    const els = [dlg, ...dlg.querySelectorAll('[data-cui-comp],[data-cui-scope]')];
    const waits = [];
    for (const el of els) {
      for (const n of [el.getAttribute('data-cui-comp'), el.getAttribute('data-cui-scope')]) {
        if (!n) continue;
        NS.loadComponentCSS(n);
        const link = document.querySelector('link[data-cui-style="' + CSS.escape(n) + '"]');
        if (!link || link.sheet) continue;
        waits.push(new Promise((r) => {
          link.addEventListener('load', r);
          link.addEventListener('error', r);
          setTimeout(r, 3000);
        }));
      }
    }
    return Promise.all(waits);
  }

  const focusables = (dlg, cancel, ok) => (NS._overlay
    ? NS._overlay.tabbables(dlg)
    : [cancel, ok].filter((el) => el && el.isConnected && !el.disabled && !el.closest('[hidden],[inert]')));

  // Warm the shared overlay module so full focus-candidate enumeration is ready
  // without blocking offline confirms.
  NS.loadModule?.('overlay')?.catch(() => {});

  // askWords: {message, title, accept, cancel, danger}; an empty title,
  // accept or cancel keeps the template's own. live reports whether the question
  function askWords(w, live = () => true) {
    const msg = w.message || '';
    if (busy()) return Promise.resolve(false);
    const tpl = document.querySelector('template[data-cui-confirm-dialog]');
    const dlg = tpl && tpl.content.firstElementChild && tpl.content.firstElementChild.cloneNode(true);
    if (!dlg || typeof dlg.showModal !== 'function') {
      return Promise.resolve(typeof window.confirm === 'function' && window.confirm(msg));
    }
    const title = w.title;
    const label = w.accept;
    const danger = !!w.danger;
    const t = part(dlg, 'title');
    const m = part(dlg, 'message');
    const ok = part(dlg, danger ? 'accept-danger' : 'accept');
    const other = part(dlg, danger ? 'accept' : 'accept-danger');
    const cancel = part(dlg, 'cancel');
    if (t && title) t.textContent = title;
    if (m) m.textContent = msg;
    if (other) other.remove();
    if (ok && label) {
      const text = part(ok, 'label') || ok;
      text.textContent = label;
    }
    if (cancel && w.cancel) (part(cancel, 'label') || cancel).textContent = w.cancel;
    const back = document.activeElement;
    const mine = { dlg, opened: false, live };
    pending = mine;
    return new Promise((resolve) => {
      let answer = false;
      let done = false;
      const finish = (v) => {
        answer = v;
        if (dlg.open) dlg.close();
      };
      const onKey = (e) => {
        if (!mine.opened || done) return;
        if (!dlg.isConnected || !dlg.open) {
          document.removeEventListener('keydown', onKey, true);
          return;
        }
        if (e.defaultPrevented || e.isComposing || e.keyCode === 229 || e.altKey || e.ctrlKey || e.metaKey) return;
        let top = dlg;
        try {
          const modals = document.querySelectorAll('dialog:modal');
          if (modals.length) top = modals[modals.length - 1];
        } catch (_) {}
        if (top !== dlg) return;
        if (e.key === 'Tab') {
          const items = focusables(dlg, cancel, ok);
          e.preventDefault();
          if (!items.length) return;
          const active = document.activeElement;
          const idx = items.indexOf(active);
          let next;
          if (idx < 0) {
            const target = dlg.contains(active) && (e.shiftKey
              ? items.findLast((el) => el.compareDocumentPosition(active) & 4)
              : items.find((el) => el.compareDocumentPosition(active) & 2));
            next = target || items[e.shiftKey ? items.length - 1 : 0];
          } else {
            next = items[(idx + (e.shiftKey ? -1 : 1) + items.length) % items.length];
          }
          next.focus();
          return;
        }
        if (e.shiftKey) return;
        const active = document.activeElement;
        if (active && dlg.contains(active) && (active.isContentEditable || /^(INPUT|TEXTAREA|SELECT)$/.test(active.tagName))) return;
        const btns = focusables(dlg, cancel, ok).filter((el) => el.tagName === 'BUTTON');
        if (btns.length < 2) return;
        const rtl = getComputedStyle(dlg).direction === 'rtl';
        let step = 0, edge = -1;
        if (e.key === 'ArrowRight') step = rtl ? -1 : 1;
        else if (e.key === 'ArrowLeft') step = rtl ? 1 : -1;
        else if (e.key === 'ArrowDown') step = 1;
        else if (e.key === 'ArrowUp') step = -1;
        else if (e.key === 'Home') edge = 0;
        else if (e.key === 'End') edge = btns.length - 1;
        else return;
        e.preventDefault();
        const idx = btns.indexOf(active);
        const next = edge >= 0 ? edge : idx < 0 ? (step > 0 ? 0 : btns.length - 1) : (idx + step + btns.length) % btns.length;
        btns[next].focus();
      };
      if (ok) ok.addEventListener('click', (e) => { e.preventDefault(); finish(true); });
      if (cancel) cancel.addEventListener('click', (e) => { e.preventDefault(); finish(false); });
      // A click on the backdrop lands on the dialog element itself.
      dlg.addEventListener('click', (e) => { if (e.target === dlg) finish(false); });
      const settle = (restoreFocus) => {
        if (done) return;
        done = true;
        gone.disconnect();
        detached.disconnect();
        document.removeEventListener('keydown', onKey, true);
        if (pending === mine) pending = null;
        if (dlg.isConnected) dlg.remove();
        if (restoreFocus && back && back.isConnected && typeof back.focus === 'function') back.focus();
        resolve(answer);
      };
      // runtime/confirm-closes-in-the-closing-task: not the close event.
      const gone = new MutationObserver(() => {
        if (!mine.opened || dlg.open) return;
        settle(true);
      });
      const detached = new MutationObserver(() => {
        if (!mine.opened || dlg.isConnected) return;
        answer = false;
        settle(false);
      });
      gone.observe(dlg, { attributes: true, attributeFilter: ['open'] });
      // The template is inert, so the host's first paint left the
      // dialog's sheets out. Open once they have loaded: showModal on an
      (NS.loadComponentCSS ? sheetsReady(dlg) : Promise.resolve()).then(() => {
        // A navigation that committed during the wait made this the
        // left page's question: opening it would take the next page's
        if (!live()) {
          gone.disconnect();
          if (pending === mine) pending = null;
          return resolve(false);
        }
        document.body.appendChild(dlg);
        detached.observe(document.body, { childList: true });
        mine.opened = true;
        document.addEventListener('keydown', onKey, true);
        dlg.showModal();
        // Cancel takes focus: Enter on an open confirm must never be
        // the destructive answer.
        if (cancel) cancel.focus();
      });
    });
  }

  // confirmSubmit finishes a submit the boot gate cancelled. The
  // submitter's data-cui-confirm wins over the form's; on an accept the
  function confirmSubmit(form, sub, e) {
    const el = sub && _ga(sub, A) ? sub : form;
    return ask(el, e).then((ok) => {
      if (!ok) return;
      _ok().add(form);
      try {
        HTMLFormElement.prototype.requestSubmit.call(form, sub && sub.form === form ? sub : null);
      } finally {
        _ok().delete(form);
      }
    });
  }

  NS.ask = ask;
  NS.askWords = askWords;
  NS.confirm = confirmSubmit;
  (NS.loadedModules ||= {}).confirm = true;
})();
