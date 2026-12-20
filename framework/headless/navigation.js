// headless-navigation: the behaviour module for the page-level
// controls — the back-to-top link, the theme (colour-scheme) control
// group and the page-theme picker. Loaded by the kernel on one of its
// markers.
//
// The back-to-top link is a real anchor whose href is the no-script
// destination; the module adds the threshold, the scroll, and the
// focus return, and owns the visibility mark no component renders.
// The theme control group persists through the same storage key the
// bootstrap reads, so the scheme never flashes.
(() => {
  'use strict';
  const D = document, NAME = 'headless-navigation', NS = window.__gofastr ||= {};
  if (NS.loadedModules && Object.prototype.hasOwnProperty.call(NS.loadedModules, NAME)) return;
  (NS.loadedModules ||= {})[NAME] = true;

  const THEME_KEY = 'gofastr.colorScheme';
  const REDUCED = matchMedia?.('(prefers-reduced-motion: reduce)');

  // within(root, sel): root itself when it matches, plus everything
  // matching inside it — the kernel hands scan() one inserted subtree,
  // and a subtree whose root IS the marker is missed by
  // querySelectorAll alone.
  const ga = (el, a) => el.getAttribute(a);
  const sa = (el, a, v) => el.setAttribute(a, v);
  const ha = (el, a) => el.hasAttribute(a);
  const closest = (e, s) => e.target?.closest?.(s);
  const within = (r, s) => [...(r.matches?.(s) ? [r] : []), ...(r.querySelectorAll?.(s) || [])];

  // ─── back to top ─────────────────────────────────────────────────

  // One sentinel for the whole document (the singleton the retired
  // core module kept): the link shows past the threshold and hides
  // before it, through the runtime-owned data-hui-back-to-top-visible
  // mark a stylesheet keys off.
  let sentinel = null;
  let observer = null;
  let isVisible = false;
  const links = new Set();

  // A link leaves the set when it leaves the page. Its armed marker goes
  // with it, so the same node put back (a moved or re-inserted island)
  // arms again when the insertion scan reaches it.
  function forget(link) {
    links.delete(link);
    delete link.dataset.huiBttArmed;
  }

  function updateThreshold() {
    let t = 0;
    for (const l of links) {
      if (!l.isConnected) { forget(l); continue; }
      t = Math.max(t, parseInt(ga(l, 'data-hui-back-to-top-threshold'), 10) || 0);
    }
    if (sentinel) sentinel.style.height = t + 'px';
  }

  function applyVisible(v) {
    isVisible = v;
    for (const l of [...links]) {
      if (!l.isConnected) { forget(l); continue; }
      if (v) sa(l, 'data-hui-back-to-top-visible', '');
      else l.removeAttribute('data-hui-back-to-top-visible');
    }
  }

  // The sentinel is a document-top strip whose HEIGHT is the max
  // threshold across all links (the retired core module's recipe): the
  // observer reports not-intersecting exactly when the reader has
  // scrolled past that strip, which is the threshold, without a
  // scroll listener.
  function ensureSentinel() {
    if (sentinel && sentinel.isConnected) return;
    sentinel = NS.doc.singleton('cui-backtotop-sentinel', function () {
      const s = D.createElement('div');
      s.setAttribute('aria-hidden', 'true');
      // Pinned to the document's top and taken out of flow: an
      // in-flow sentinel appended at the end of a tall body sits
      // BELOW the fold and reports "scrolled" on every page at rest.
      s.style.cssText = 'position:absolute;top:0;left:0;width:1px;pointer-events:none;';
      return s;
    });
    if (!observer) new MutationObserver(updateThreshold).observe(D.body, { childList: true, subtree: true });
    observer?.disconnect();
    observer = new IntersectionObserver((es) => applyVisible(!es[0].isIntersecting), { rootMargin: '0px', threshold: 0 });
    observer.observe(sentinel);
  }

  function armLink(link) {
    if (link.dataset.huiBttArmed === '1') return;
    link.dataset.huiBttArmed = '1';
    links.add(link);
    link.toggleAttribute('data-hui-back-to-top-visible', isVisible);
    ensureSentinel();
  }

  D.addEventListener('click', (e) => {
    const link = closest(e, '[data-hui-back-to-top]');
    if (link) {
      e.preventDefault();
      const targetID = ga(link, 'data-hui-back-to-top-target');
      const dest = targetID && D.getElementById(targetID);
      const behavior = ha(link, 'data-hui-back-to-top-smooth') && !REDUCED?.matches ? 'smooth' : 'auto';
      if (dest) dest.scrollIntoView({ behavior, block: 'start' });
      else window.scrollTo({ top: 0, behavior });
      if (e.detail) try { link.blur(); } catch (_) {}
      else {
        if (dest && dest.tabIndex < 0 && !ha(dest, 'tabindex')) dest.tabIndex = -1;
        try { (dest || link).focus({ preventScroll: true }); } catch (_) {}
      }
      return;
    }
    const pick = closest(e, '[data-hui-theme-pick]');
    if (pick?.closest('[data-hui-theme-picker]')) return applyPageTheme(ga(pick, 'data-hui-theme-pick') || '');
    const opt = closest(e, '[data-hui-theme-option]');
    if (opt) {
      const s = ga(opt, 'data-hui-theme-option');
      if (s === 'light' || s === 'dark' || s === 'auto') applyScheme(s);
      return;
    }
    if (closest(e, '[data-hui-theme-cycle]')) {
      // dark → light → auto, skipping a step that would leave the page
      // looking the same: on a dark OS, auto's next step (dark) shows
      // what auto already shows, so the click goes on to light. Every
      // click changes the scheme the reader sees.
      const order = ['dark', 'light', 'auto'];
      const cur = currentScheme();
      const shown = resolveScheme(cur);
      let i = order.indexOf(cur), next = cur;
      for (let n = 0; n < order.length; n++) {
        i = (i + 1) % order.length;
        next = order[i];
        if (resolveScheme(next) !== shown) break;
      }
      // A forced mode the OS already shows is stored as no choice, so
      // the page keeps following the OS when it changes.
      if (next !== 'auto' && resolveScheme('auto') === next) next = 'auto';
      applyScheme(next);
    }
  });

  // ─── theme ───────────────────────────────────────────────────────

  // markRadios checks the option of one radio group whose attr equals
  // value, or the option whose attr is '' when none does (a stored
  // ThemePicker class that no option names any more draws the app's
  // own theme, so Default is the honest answer). The checked option is
  // the group's one Tab stop; with nothing checked it is the first.
  const RADIO_SEL = { 'data-hui-theme-pick': '[data-hui-theme-pick]', 'data-hui-theme-option': '[data-hui-theme-option]' };
  function markRadios(group, attr, value) {
    const opts = [...group.querySelectorAll(RADIO_SEL[attr])];
    const hit = opts.find((o) => ga(o, attr) === value) || opts.find((o) => ga(o, attr) === '');
    for (const o of opts) {
      sa(o, 'aria-checked', o === hit ? 'true' : 'false');
      sa(o, 'tabindex', o === hit || (!hit && o === opts[0]) ? '0' : '-1');
    }
  }

  function currentScheme() {
    let s = '';
    try { s = localStorage.getItem(THEME_KEY) || ''; } catch (_) {}
    return s === 'light' || s === 'dark' ? s : 'auto';
  }

  function resolveScheme(s) {
    if (s === 'light' || s === 'dark') return s;
    return matchMedia?.('(prefers-color-scheme: dark)')?.matches ? 'dark' : 'light';
  }

  function applyScheme(scheme) {
    const api = window.__gofastr_colorScheme;
    let done = 0;
    if (typeof api?.set === 'function') try { api.set(scheme); done = 1; } catch (_) {}
    if (!done) {
      try { scheme === 'auto' ? localStorage.removeItem(THEME_KEY) : localStorage.setItem(THEME_KEY, scheme); } catch (_) {}
      sa(D.documentElement, 'data-color-scheme', resolveScheme(scheme));
    }
    for (const g of within(D, '[data-hui-theme-toggle]')) markRadios(g, 'data-hui-theme-option', scheme);
  }

  const PAGE_THEME_KEY = 'gofastr.theme';
  const PAGE_THEME_RE = /^cui-theme-[0-9a-f]{1,64}$/;

  function currentPageTheme() {
    const api = window.__gofastr_theme;
    if (typeof api?.get === 'function') try { return api.get(); } catch (_) { return ''; }
    let v = '';
    try { v = localStorage.getItem(PAGE_THEME_KEY) || ''; } catch (_) {}
    return PAGE_THEME_RE.test(v) ? v : '';
  }

  function markPageTheme(scope, cls) {
    for (const g of within(scope, '[data-hui-theme-picker]')) markRadios(g, 'data-hui-theme-pick', cls);
  }

  function applyPageTheme(cls) {
    if (cls && !PAGE_THEME_RE.test(cls)) return;
    const api = window.__gofastr_theme;
    let done = 0;
    if (typeof api?.set === 'function') try { api.set(cls); done = 1; } catch (_) {}
    if (!done) {
      const cl = D.documentElement.classList;
      for (const c of [...cl]) if (c.startsWith('cui-theme-')) cl.remove(c);
      if (cls) cl.add(cls);
      try { cls ? localStorage.setItem(PAGE_THEME_KEY, cls) : localStorage.removeItem(PAGE_THEME_KEY); } catch (_) {}
    }
    markPageTheme(D, cls);
  }

  D.addEventListener('keydown', (e) => {
    if (e.isComposing || e.altKey || e.ctrlKey || e.metaKey) return;
    const opt = closest(e, '[data-hui-theme-pick],[data-hui-theme-option]');
    const group = opt?.closest('[data-hui-theme-picker],[data-hui-theme-toggle][role="radiogroup"]');
    if (!group) return;
    const attr = ha(opt, 'data-hui-theme-pick') ? 'data-hui-theme-pick' : 'data-hui-theme-option';
    const opts = [...group.querySelectorAll(RADIO_SEL[attr])];
    const i = opts.indexOf(opt);
    const rtl = getComputedStyle(group).direction === 'rtl';
    const next = (i + 1) % opts.length, prev = (i - 1 + opts.length) % opts.length;
    const j = ({ ArrowDown: next, ArrowUp: prev, ArrowRight: rtl ? prev : next, ArrowLeft: rtl ? next : prev, Home: 0, End: opts.length - 1 })[e.key];
    if (j === undefined) return;
    e.preventDefault();
    opts[j].focus();
    opts[j].click();
  });

  // ─── shortcuts ───────────────────────────────────────────────────
  //
  // One document-level keydown for every chord on the page, the
  // retired core-ui shortcut module's contract: no per-element
  // listeners (remounted widgets need no rebinding, detached elements
  // can never fire), composing events ignored (an IME confirmation is
  // not a hotkey), and the first CONNECTED match wins so a stale SSR
  // duplicate cannot steal the chord, and an element inside an inert
  // subtree never matches. data-hui-shortcut-target lets a
  // non-focusable wrapper carry the chord while focus lands on (or the
  // click lands in) the element its selector names — the styled search
  // bar wrapping the input is the shape it exists for.
  const ALIAS = { esc: 'escape', return: 'enter', space: ' ' };
  const CODE_RE = /^(?:Key|Digit)(.)$/;

  function parseCombo(combo) {
    let key = '', mod = false, shift = false, alt = false;
    for (const raw of combo.split('+')) {
      const p = raw.trim().toLowerCase();
      if (/^(mod|meta|ctrl|control|cmd)$/.test(p)) mod = true;
      else if (p === 'shift') shift = true;
      else if (/^(alt|option|opt)$/.test(p)) alt = true;
      else if (/^(up|down|left|right)$/.test(p)) key = 'arrow' + p;
      else if (p) key = ALIAS[p] || p;
    }
    return { key, mod, shift, alt };
  }

  function chordMatches(e, combo) {
    const m = parseCombo(combo);
    if (!m.key) return false;
    const cm = m.alt && e.altKey && CODE_RE.exec(e.code || '');
    if ((e.key || '').toLowerCase() !== m.key && !(cm && cm[1].toLowerCase() === m.key)) return false;
    if (m.mod !== !!(e.metaKey || e.ctrlKey) || m.alt !== !!e.altKey) return false;
    if (m.shift && !e.shiftKey) return false;
    // A modifier the chord does not name makes it a different chord:
    // Ctrl+K is the browser's, not "k". Shift is the exception for a
    // non-letter character, because Shift is how "?" is typed at all;
    // on a letter or a named key it still refuses (Shift+K is not "k").
    if (!m.shift && e.shiftKey && (m.key.length > 1 || m.key.toUpperCase() !== m.key)) return false;
    // Don't intercept while typing, except when the chord includes a
    // modifier (then it's an intentional hotkey, not a typed
    // character). Typing covers a rich-text editor too: a
    // contenteditable region or a role="textbox" widget takes "/" as
    // a character the same way an input does.
    if (!m.mod && !m.alt && inTextField(D.activeElement)) return false;
    return true;
  }

  const inTextField = (el) => !!el && (/^(INPUT|TEXTAREA|SELECT)$/.test(el.tagName) || el.isContentEditable || !!el.closest?.('[role="textbox"],[role="searchbox"],[role="combobox"]'));

  function shortcutTarget(el) {
    const sel = ga(el, 'data-hui-shortcut-target');
    if (sel) {
      try {
        const t = el.querySelector(sel) || D.querySelector(sel);
        if (t?.isConnected) return t;
      } catch (_) {}
    }
    return el;
  }

  D.addEventListener('keydown', (e) => {
    if (e.isComposing) return;
    const els = D.querySelectorAll('[data-hui-shortcut-focus],[data-hui-shortcut-click]');
    for (const el of els) {
      // An inert subtree takes no input: a drawer under the top layer
      // keeps its own Save chord, and the top layer's must win.
      if (!el.isConnected || el.closest('[inert]')) continue;
      const focusCombo = ga(el, 'data-hui-shortcut-focus');
      if (focusCombo && chordMatches(e, focusCombo)) {
        e.preventDefault();
        const t = shortcutTarget(el);
        try { t.focus(); t.select?.(); } catch (_) {}
        return;
      }
      const clickCombo = ga(el, 'data-hui-shortcut-click');
      if (clickCombo && chordMatches(e, clickCombo)) {
        e.preventDefault();
        shortcutTarget(el).click();
        return;
      }
    }
  });
  // ─── the arrival pass ────────────────────────────────────────────

  function scan(root) {
    const scope = root?.querySelectorAll ? root : D;
    for (const link of within(scope, '[data-hui-back-to-top]')) armLink(link);
    updateThreshold();
    for (const hint of within(scope, '[data-hui-shortcut-hint]')) void ga(hint, 'data-hui-shortcut-hint');
    for (const group of within(scope, '[data-hui-theme-toggle]')) markRadios(group, 'data-hui-theme-option', currentScheme());
    markPageTheme(scope, currentPageTheme());
  }

  scan(D);
  (NS._moduleScanners ||= {})[NAME] = scan;
})();
