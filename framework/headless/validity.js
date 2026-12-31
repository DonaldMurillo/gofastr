// headless-validity syncs :user-invalid/:user-valid onto aria-invalid and Live ValidationSummary.
(function () {
  'use strict';
  const NAME = 'headless-validity';
  const NS = window.__gofastr = window.__gofastr || {};
  if (NS.loadedModules && Object.prototype.hasOwnProperty.call(NS.loadedModules, NAME)) return;
  NS.loadedModules = NS.loadedModules || {};
  NS.loadedModules[NAME] = true;
  try { document.documentElement.matches(':user-invalid'); } catch (_) { return; }

  const boundary = NS.root || document;
  const inside = (el) => !!el && boundary.contains(el);
  const field = (el) => {
    const f = el.closest('[data-hui-field]');
    return inside(f) ? f : null;
  };
  const said = (n) => inside(n) && n.matches('[data-hui-field-error]') && n.textContent.trim() !== '';
  const told = (el) => {
    if (el.matches('[data-hui-otp-cell]') && inside(el.closest('[data-hui-otp][data-invalid]'))) return true;
    if ((el.getAttribute('aria-describedby') || '').split(/\s+/).some((id) => said(id && document.getElementById(id)))) return true;
    const f = field(el);
    if (f) return [...f.querySelectorAll('[data-hui-field-error]')].some(said);
    const c = el.closest('[data-hui-choice]');
    return inside(c) && said(c.nextElementSibling);
  };

  const getElements = Object.getOwnPropertyDescriptor(HTMLFormElement.prototype, 'elements').get;
  const formEls = (f) => [...getElements.call(f)].filter(inside);
  const group = (el) => el.type !== 'radio' || !el.name ? [el]
    : (el.form ? formEls(el.form) : [...boundary.querySelectorAll('input[type="radio"]')])
      .filter((r) => r.type === 'radio' && r.name === el.name && r.form === el.form);
  const fieldLabel = (el) => {
    const lbl = (el.labels && [...el.labels].find(inside)) || field(el)?.querySelector('label, legend');
    if (lbl && lbl.textContent.trim()) return lbl.textContent.trim().replace(/\s*\*$/, '');
    return el.getAttribute('aria-label') || el.name || '';
  };
  const fieldMsg = (el) => (el.validity && el.validity.patternMismatch && el.title) ? el.title : el.validationMessage;

  const armLiveForms = (root) => {
    const scope = root && root.querySelectorAll ? root : document;
    for (const s of scope.querySelectorAll('[data-hui-validation-live]')) {
      const f = s.closest('form');
      if (f && !f.hasAttribute('novalidate')) Element.prototype.setAttribute.call(f, 'novalidate', '');
    }
  };
  // An external control may belong to a scoped form. Leave native validation
  // active so the browser still checks those controls before submission.
  if (!NS.root) {
    armLiveForms(document);
    NS._moduleScanners = NS._moduleScanners || {};
    NS._moduleScanners[NAME] = armLiveForms;
  }

  function syncSummary(form, fromSubmit) {
    if (!inside(form)) return false;
    const summary = Element.prototype.querySelector.call(form, '[data-hui-validation-live]');
    if (!summary) return false;
    const list = summary.querySelector('ul');
    if (!list) return false;
    for (const li of [...list.querySelectorAll('li[data-hui-validation-client]')]) li.remove();
    const serverHrefs = new Set(
      [...list.querySelectorAll('li:not([data-hui-validation-client]) a[href^="#"]')].map((a) => a.getAttribute('href'))
    );
    const seenRadio = new Set();
    let clientCount = 0;
    for (const el of formEls(form)) {
      if (!el.willValidate || !el.matches('input,select,textarea')) continue;
      if (el.type === 'radio' && el.name) {
        if (seenRadio.has(el.name)) continue;
        seenRadio.add(el.name);
      }
      const isBad = fromSubmit ? (el.validity && !el.validity.valid) : el.matches(':user-invalid');
      if (!isBad) continue;
      if (fromSubmit) el.setAttribute('aria-invalid', 'true');
      const href = el.id ? '#' + encodeURIComponent(el.id) : '';
      if (href && serverHrefs.has(href)) continue;
      const msg = fieldMsg(el);
      if (!msg) continue;
      const lbl = fieldLabel(el);
      const text = lbl ? lbl + ': ' + msg : msg;
      const li = document.createElement('li');
      li.setAttribute('data-hui-validation-client', '');
      if (href) {
        const a = document.createElement('a');
        a.setAttribute('href', href);
        a.textContent = text;
        li.appendChild(a);
      } else {
        li.textContent = text;
      }
      list.appendChild(li);
      clientCount++;
    }
    summary.hidden = list.children.length === 0;
    if (fromSubmit && clientCount > 0) summary.focus();
    return clientCount > 0;
  }

  // mirror copies the browser's verdict, and only once it has one.
  function mirror(el) {
    if (!inside(el) || !el.willValidate || !el.matches('input,select,textarea')) return;
    // Only a control in a Field or a Choice, the markup that loaded this.
    if (!inside(el.closest('[data-hui-field],[data-hui-choice]'))) {
      if (NS.root) syncSummary(el.form, false);
      return;
    }
    const all = group(el);
    const bad = all.some((r) => r.matches(':user-invalid'));
    if (!bad && (!all.some((r) => r.matches(':user-valid')) || all.some(told))) {
      syncSummary(el.form, false);
      return;
    }
    for (const r of all) r.setAttribute('aria-invalid', bad ? 'true' : 'false');
    syncSummary(el.form, false);
  }

  for (const type of ['change', 'input']) boundary.addEventListener(type, (e) => mirror(e.target), true);
  // focusout fires before the browser flips :user-invalid on the control
  // losing focus, so read on the next turn as well.
  boundary.addEventListener('focusout', (e) => { const el = e.target; mirror(el); setTimeout(() => mirror(el), 0); }, true);
  // A blocked submit marks every refused control at once; the browser
  // sets their user validity in the same task, so the read waits a turn.
  boundary.addEventListener('invalid', (e) => {
    const el = e.target;
    // A scripted checkValidity also fires invalid. Let the browser decide
    // whether the control should show an error before updating the summary.
    setTimeout(() => mirror(el), 0);
  }, true);
  // Capture-phase submit on forms carrying a Live ValidationSummary:
  // block submission when native client constraints fail and populate
  // all errors into the summary with zero server round-trip.
  boundary.addEventListener('submit', (e) => {
    const form = e.target;
    if (NS.root || !form || form.tagName !== 'FORM') return;
    if (!Element.prototype.querySelector.call(form, '[data-hui-validation-live]')) return;
    if (syncSummary(form, true)) {
      e.preventDefault();
      e.stopImmediatePropagation();
    }
  }, true);
})();
