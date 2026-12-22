// headless-carry keeps what the other guarded forms on a page hold over
// the redraw a save makes. It reads what headless-leaveguard knows.
(function () {
  'use strict';
  const NAME = 'headless-carry';
  const NS = window.__gofastr ||= {};
  NS.loadedModules ||= {};
  if (Object.hasOwn(NS.loadedModules, NAME)) return;
  NS.loadedModules[NAME] = true;
  const GUARD = '[data-hui-leave-guard]';
  const { dirty, dirtyIn, within, stateOf, mark } = NS._leaveGuard;

  // A save that comes back to its own page redraws the page, and the
  // other forms on it with it. carry puts what they hold aside for the
  // redraw, so one save neither discards nor asks about the rest, and
  // this file's own load puts it back. It stays in this tab, for this
  // path, for one load within a minute. An edit that cannot be put back (a file, an
  // editor, a password, a guard that is no form), or an answer with no
  // guarded form to look for it, carries nothing, and the browser asks as
  // before.
  // What a form was about is what it sends that its reader did not
  // enter: its hidden inputs, its buttons and the page's query. It
  // comes back only to a form about the same. A hidden input marked
  // data-hui-carry (the version an edit began from) comes back with the
  // edit instead, one marked data-hui-carry="new" says nothing about the
  // record, and data-hui-carry on the form says the query does not.
  const KEEP = 'gofastr:carry';
  const named = (f) => within(f).filter((c) => c.name && (stateOf(c) !== null || c.getAttribute('data-hui-carry') === ''));
  // A password, shown or not, never goes into the tab's storage.
  const secret = (c) => c.hasAttribute('data-hui-password') || /password/.test(c.type + c.getAttribute('autocomplete'));
  const kept = (c) => c.tagName === 'SELECT' ? [...c.options].filter((o) => o.selected).map((o) => o.value) : /^(checkbox|radio)$/.test(c.type) ? [c.value, c.checked] : c.value;
  const about = (f) => JSON.stringify([...within(f).filter((c) => c.type === 'hidden' && !c.hasAttribute('data-hui-carry')), ...f.querySelectorAll('button')].filter((c) => (c.name && c.name !== '_csrf') || c.hasAttribute('formaction')).map((c) => [c.name, c.value, c.getAttribute('formaction')]));
  // What an edit reads as when it cannot go back to its form.
  const words = (c) => c.tagName === 'SELECT' ? [...c.selectedOptions].map((o) => o.label).join(', ') : /^(checkbox|radio)$/.test(c.type) ? (c.checked && c.labels?.[0]?.textContent) || '' : c.value;
  const place = (f) => {
    // Forms nothing tells apart are counted: with one more or less of
    // them, which is which is a guess.
    const to = (x) => (x.getAttribute('action') || x.getAttribute('data-cui-rpc') || '') + ' ' + about(x), a = to(f);
    const same = [...document.querySelectorAll('form' + GUARD)].filter((x) => to(x) === a);
    return [a, same.length, same.indexOf(f)];
  };
  // carry takes the answer the page is about to be loaded from.
  NS._carry = async (answer) => {
    if (new URL(answer.url, location.href).pathname !== location.pathname || !dirtyIn(document)) return;
    const page = new DOMParser().parseFromString(NS._html(await answer.text().catch(() => '')), 'text/html');
    if (!page.querySelector(GUARD)) return;
    const held = [...document.querySelectorAll(GUARD)].filter((f) => dirty.has(f));
    if (!held.length || held.some((f) => f.tagName !== 'FORM' || dirty.get(f).has(f) || [...dirty.get(f)].some(secret))) return;
    const forms = held.map((f) => ({
      at: place(f),
      said: [...dirty.get(f)].map((c) => words(c).trim()).filter(Boolean).join('\n\n'),
      // Only what the reader changed: the save may have changed the rest.
      has: named(f).map((c) => [c.name, c.type === 'hidden' || dirty.get(f).has(c) ? kept(c) : null]),
    }));
    try { sessionStorage.setItem(KEEP, JSON.stringify({ path: location.pathname, query: location.search, at: Date.now(), forms })); } catch { return; }
    for (const f of held) mark(f, false);
  };

  let k = null;
  try {
    k = JSON.parse(sessionStorage.getItem(KEEP));
    sessionStorage.removeItem(KEEP);
  } catch {}
  if (!k || k.path !== location.pathname || Date.now() - k.at > 60000) return;
  const all = [...document.querySelectorAll('form' + GUARD)];
  for (const h of k.forms) {
    const f = all.find((x) => String(place(x)) === String(h.at));
    const now = f ? named(f) : [];
    // A form that asks for other things now is another form. The words
    // for a form that is gone are shown until the reader closes them.
    if (!f || !(f.hasAttribute('data-hui-carry') || location.search === k.query) || now.length !== h.has.length || now.some((c, i) => c.name !== h.has[i][0])) {
      NS._toastOrFallback?.({ variant: 'warning', title: NS.say('headless.leave_guard_unsent', 'What you wrote was not sent.'), body: h.said });
      continue;
    }
    now.forEach((c, i) => {
      const v = h.has[i][1];
      if (v === null) return;
      if (c.tagName === 'SELECT') for (const o of c.options) o.selected = v.includes(o.value);
      else if (/^(checkbox|radio)$/.test(c.type)) { if (c.value === v[0]) c.checked = v[1]; }
      else c.value = v;
      if (c.type === 'hidden' || stateOf(c) === stateOf(c, true)) return;
      c.dispatchEvent(new Event('input', { bubbles: true }));
      for (let d = c.closest('details'); d; d = d.parentElement?.closest('details')) d.open = true;
    });
  }
})();
