// GoFastr runtime module, form errors
// Attributes: data-cui-rpc.
(() => {
  'use strict';
  const NS = window.__gofastr ||= {};
  const FIELD = '[data-hui-field]';
  const CHOICE = '[data-hui-choice]';
  const ERR = '[data-hui-field-error]';
  const DESC = '[aria-describedby]';
  // A form's own DOM calls go through the prototypes: a control named
  // elements, querySelectorAll, contains or isConnected shadows the
  const E = Element.prototype;
  const get = (C, k, o) => Object.getOwnPropertyDescriptor(C.prototype, k).get.call(o);
  const els = (f) => get(HTMLFormElement, 'elements', f);
  const conn = (n) => get(Node, 'isConnected', n);
  const has = (f, n) => Node.prototype.contains.call(f, n);
  const qsa = (f, s) => [...E.querySelectorAll.call(f, s)];
  const bad = (e) => e.getAttribute('aria-invalid') === 'true';

  // say writes text into the one polite region, emptied first and
  // filled a beat later so the same words twice are read twice. Each
  const queue = new Map();
  let shown = new Map(), beat = 0, seq = 0;
  function say(text, form) {
    let r = document.getElementById('cui-form-errors');
    if (!text) {
      form ? queue.delete(form) : (queue.clear(), shown.clear());
      if (!queue.size) clearTimeout(beat);
      if (r && (!form || shown.delete(form))) r.textContent = [...shown.values()].join('. ');
      return;
    }
    queue.set(form, text);
    if (!r) {
      r = document.createElement('div');
      r.id = 'cui-form-errors';
      r.setAttribute('role', 'status');
      r.setAttribute('aria-live', 'polite');
      r.className = 'cui-visually-hidden';
      document.body.append(r);
    }
    clearTimeout(beat);
    r.textContent = '';
    shown.clear();
    beat = setTimeout(() => {
      for (const f of queue.keys()) conn(f) || queue.delete(f);
      r.textContent = [...queue.values()].join('. ');
      shown = new Map(queue);
      queue.clear();
    }, 50);
  }

  // describe adds id to a control's aria-describedby tokens (on) or
  // drops it, keeping every other token: a hint stays described.
  function describe(el, id, on) {
    const t = (el.getAttribute('aria-describedby') || '').split(/\s+/).filter((x) => x && x !== id);
    if (on) t.push(id);
    if (t.length) el.setAttribute('aria-describedby', t.join(' '));
    else el.removeAttribute('aria-describedby');
  }

  // drop takes one error away: a live paragraph goes with its describedby
  // token, and any other error node empties back to reserved.
  function drop(e, ctrls) {
    if (e.matches('[data-hui-field-error="live"]')) {
      if (e.id) ctrls.forEach((c) => describe(c, e.id, false));
      e.remove();
    } else {
      e.textContent = '';
      e.setAttribute('data-hui-field-error', '');
    }
  }

  // clear removes every error the form shows, so a retry starts clean
  // and a success leaves no stale error behind: live paragraphs go with
  function clear(form) {
    if (!form) return;
    say('', form);
    E.querySelector.call(form, ':scope[data-hui-form-errors]>[role="alert"][tabindex="-1"]')?.remove();
    E.removeAttribute.call(form, 'data-hui-form-errors');
    // The form's own error nodes and described controls, plus those of
    // every control associated from outside it (form="id"), which
    const errs = qsa(form, ERR);
    const ctrls = qsa(form, DESC);
    for (const e of els(form)) {
      if (has(form, e)) continue;
      ctrls.push(e);
      const f = e.closest(FIELD);
      const c = !f && e.closest(CHOICE);
      if (f) {
        errs.push(...f.querySelectorAll(ERR));
        ctrls.push(...f.querySelectorAll(DESC));
      } else if (c?.nextElementSibling?.matches(ERR)) {
        errs.push(c.nextElementSibling);
      }
    }
    for (const e of new Set(errs)) drop(e, ctrls);
    for (const e of [...qsa(form, '[aria-invalid="true"]'), ...els(form)]) {
      if (bad(e)) e.removeAttribute('aria-invalid');
    }
  }

  // report renders the envelope into the form. status and txt are the
  // response's; a body that is not the envelope falls back to a toast
  function report(form, status, txt, opts, ep) {
    if (!form || !conn(form) || (ep !== undefined && ep !== NS._navShown)) return;
    // The first refusal in a document loads this module after the
    // request, so rpc.js could not clear the server's own messages.
    clear(form);
    // "Saved" over a refusal would tell the reader both.
    for (const e of document.querySelectorAll('[data-cui-clear-on-refusal]')) e.remove();
    let d;
    try { d = JSON.parse(txt); } catch (_) {}
    // Every route refuses in one envelope ({error: "...", code, reason,
    // fields}): the CRUD routes and core/handler.WriteError, which every
    const fields = d?.fields && typeof d.fields === 'object' ? d.fields : {};
    let n = 0;
    const said = [];
    for (const name of Object.keys(fields)) {
      let el = els(form).namedItem(name);
      // A repeated name (the hidden+checkbox pair) answers a list; the
      // last control is the visible one.
      if (el && !el.tagName && el.length) el = el[el.length - 1];
      const field = el?.closest?.(FIELD);
      const choice = !field && el?.closest?.(CHOICE);
      if (!field && !choice) continue;
      el.setAttribute('aria-invalid', 'true');
      // Every closed <details> around a refused control opens, so the
      // error is on screen. Setting open fires the element's toggle
      for (let d = el.closest('details'); d; d = d.parentElement?.closest('details')) {
        if (!d.open) d.open = true;
      }
      // The error node the server shipped for this control: a field's
      // is its own child, a bare choice's follows the label (the errored
      let p = field ? field.querySelector(':scope>' + ERR) : choice.nextElementSibling;
      if (p?.matches(ERR)) {
        p.setAttribute('data-hui-field-error', 'filled');
      } else {
        p = document.createElement('p');
        p.setAttribute('data-hui-field-error', 'live');
        // Always an id, so the control is described by its message.
        p.id = (el.id || 'cui-fe-' + ++seq) + '-error';
        field ? field.append(p) : choice.after(p);
      }
      if (p.id) describe(el, p.id, true);
      p.textContent = [].concat(fields[name]).join(', ');
      // A radio is named by its group's legend, never one option.
      const g = el.type === 'radio' && el.closest('fieldset');
      const l = (g && g.querySelector(':scope>legend')) || el.labels?.[0];
      said.push((l?.textContent.trim() || el.getAttribute('aria-label') || name) + ': ' + p.textContent);
      n++;
    }
    if (n) say(said.join('. '), form);
    if (n && opts && 'submitter' in opts) {
      const a = document.activeElement;
      // form.elements, not a descendant query: it is in tree order and
      // holds a control associated from outside the form (form="id").
      const all = [...els(form)];
      const groups = new Set(all.filter((r) => r.type === 'radio' && bad(r)).map((r) => r.name));
      // A control the page does not render (in a display:none, hidden or
      // inert container) refuses focus without a word, so each refused
      const ok = all.filter((e) => e.type !== 'hidden' && !e.matches(':disabled'));
      if (!a || a === document.body || has(form, a) || a.form === form) {
        for (const e of ok) {
          if (e.type === 'radio' ? !groups.has(e.name) : !bad(e)) continue;
          for (const t of [e.type === 'radio' && ok.find((r) => r.type === 'radio' && r.name === e.name && r.checked), e]) {
            if (t) { t.focus(); if (document.activeElement === t) return; }
          }
        }
      }
    }
    if (!n) {
      const title = (typeof d?.error === 'string' && d.error) || NS.say('runtime.request_failed_status', 'Request failed ({{status}})', { status });
      let seen;
      if (qsa(form, 'textarea,select,input:not([type=hidden])')[0]) {
        const p = document.createElement('p');
        p.setAttribute('data-hui-field-error', 'live');
        p.textContent = title;
        E.append.call(form, p);
        let b = p.getBoundingClientRect();
        // Near enough that its button stays in sight.
        if (b.top < innerHeight * 1.5) p.scrollIntoView({ block: 'nearest', behavior: 'instant' }), b = p.getBoundingClientRect();
        seen = b.height && b.top > -1 && b.bottom < innerHeight + 1;
      }
      if (seen) say(title, form);
      else NS._toastOrFallback?.({ variant: 'error', title, ttl: 6000 });
    }
  }

  // A refused field the reader has changed is no longer the one the server
  // refused. A radio answers for its group, which its last one marks. Typing
  for (const k of ['input', 'change']) document.addEventListener(k, ({ target: t }) => {
    const field = t.closest(FIELD), box = field || t.closest(CHOICE);
    const on = box ? [...box.querySelectorAll('*')].filter(bad) : [];
    // A file field's own refusal answers this very change, and the module
    // that wrote it takes it away.
    if (!on[0] || box.querySelector('[data-hui-drop-error]')) return;
    const p = field ? box.querySelector(':scope>' + ERR) : box.nextElementSibling;
    if (p?.matches(ERR)) drop(p, on);
    // What the browser or a JSON field's own check still refuses stays marked.
    on.forEach((c) => c.matches(':user-invalid') || c.validity?.customError || c.removeAttribute('aria-invalid'));
  });

  // A page the reader navigated to keeps no other page's refusal.
  addEventListener('gofastr:navigate', () => say(''));
  NS._formErrors = { clear, report };
  (NS.loadedModules ||= {}).formerrors = true;
})();
