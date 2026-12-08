// headless-datepicker: the behaviour module for headless.DatePicker —
// a calendar grid beside the native date input(s) it fills. The
// inputs are the value; the module writes a picked day into them and
// keeps the grid's marks in step with whatever they hold (a typed
// date, a restored form). It owns the APG date-grid keyboard: arrows
// move a day or a week (mirrored on a right-to-left page), Home/End
// the week's ends, PageUp/PageDown a month and with Shift a year,
// Enter/Space pick (the day is a button). A move past the month
// clicks the matching nav anchor, whose island the kernel fetches and
// swaps; when the new month lands, focus goes to the day the key
// named, or back to the anchor that was clicked, and the caption is
// said. The month math, refused days and notes are the server's.
(function () {
  'use strict';
  const NAME = 'headless-datepicker';
  const NS = window.__gofastr = window.__gofastr || {};
  if (NS.loadedModules && Object.prototype.hasOwnProperty.call(NS.loadedModules, NAME)) return;
  NS.loadedModules = NS.loadedModules || {};
  NS.loadedModules[NAME] = true;

  const DAY = 864e5;
  // A month request older than this is taken as lost: the kernel says
  // nothing to a module when an anchor's fetch fails (the anchor's
  // error toast tells the reader), so a move waiting on it must not
  // wait forever.
  const STALE = 5000;
  // In-flight navigation keeps the day or anchor to focus on arrival.
  // Key presses during a day move replay against the newly rendered grid.
  const pending = new WeakMap();
  // The start a reader picked, { date, name }, for the range sentence.
  const startName = new WeakMap();
  const watched = new WeakSet();

  function closest(el, sel) {
    return el?.closest?.(sel);
  }

  function parse(s) {
    return Date.parse(s + 'T00:00:00Z');
  }

  function iso(t) {
    return new Date(t).toISOString().slice(0, 10);
  }

  function valid(s) {
    const t = parse(s);
    return Number.isFinite(t) && iso(t) === s ? s : '';
  }

  function dayButton(cal, date) {
    return cal.querySelector('[data-hui-date="' + CSS.escape(date) + '"]');
  }

  function input(root, which) {
    return root.querySelector('[data-hui-datepicker-input="' + CSS.escape(which) + '"]');
  }

  function calOf(root) {
    return root.querySelector('[data-hui-datepicker-calendar]');
  }

  function values(root) {
    const s = input(root, 'start');
    if (s) {
      const e = input(root, 'end');
      return { range: true, start: valid(s.value), end: valid(e && e.value) };
    }
    const i = input(root, 'single');
    return { range: false, value: valid(i && i.value) };
  }

  // Where day d sits in the value: "single", "start", "end", "inside"
  // or "" — the server's DatePickerProps.selected, in the browser.
  function place(v, d) {
    if (!v.range) return v.value && d === v.value ? 'single' : '';
    if (!v.start) return '';
    if (!v.end || v.end < v.start) return d === v.start ? 'start' : '';
    if (d === v.start) return 'start';
    if (d === v.end) return 'end';
    return d > v.start && d < v.end ? 'inside' : '';
  }

  function rove(cal, btn) {
    if (!btn) return;
    for (const b of cal.querySelectorAll('[data-hui-date][tabindex="0"]')) {
      if (b !== btn) b.tabIndex = -1;
    }
    btn.tabIndex = 0;
  }

  // sync marks the grid from the inputs and keeps one day in the tab
  // order: the focused one, else the selected one, else today, else
  // the first that can be picked.
  function sync(root) {
    const cal = calOf(root);
    if (!cal) return;
    const v = values(root);
    const days = cal.querySelectorAll('[data-hui-date]');
    let focused = null, sel = null, today = null, open = null;
    for (const btn of days) {
      const p = place(v, btn.dataset.huiDate);
      const selected = String(Boolean(p));
      btn.setAttribute('aria-pressed', selected);
      const cell = btn.closest('td');
      if (cell) {
        cell.setAttribute('aria-selected', selected);
        if (p && p !== 'single') cell.setAttribute('data-hui-datepicker-range', p);
        else cell.removeAttribute('data-hui-datepicker-range');
      }
      if (btn === document.activeElement) focused = btn;
      if (!sel && (p === 'single' || p === 'start')) sel = btn;
      if (!today && btn.getAttribute('aria-current') === 'date') today = btn;
      if (!open && btn.getAttribute('aria-disabled') !== 'true') open = btn;
    }
    rove(cal, focused || sel || today || open || days[0]);
  }

  // say writes a sentence into the status region, cleared first so a
  // sentence said twice is heard twice.
  function say(root, text) {
    const status = root.querySelector('[data-hui-datepicker-status]');
    if (!status) return;
    status.textContent = '';
    requestAnimationFrame(() => { status.textContent = text || ''; });
  }

  function fill(fmt, pairs) {
    let out = fmt || '';
    for (const [key, value] of Object.entries(pairs)) out = out.replaceAll('{{' + key + '}}', () => value);
    return out;
  }

  // nameOf is a day's full name: its button's, when the day is drawn,
  // else the page language's own long date.
  function nameOf(cal, d) {
    const label = cal && dayButton(cal, d)?.getAttribute('aria-label');
    if (label) return label;
    const grid = cal && cal.querySelector('[data-hui-datepicker-grid]');
    const lang = grid?.lang || document.documentElement.lang;
    const calendar = grid?.getAttribute('data-hui-datepicker-calendar-id');
    if (!lang) return d;
    try {
      const formatter = new Intl.DateTimeFormat(lang, { dateStyle: 'full', timeZone: 'UTC', calendar: calendar || undefined });
      return calendar && formatter.resolvedOptions().calendar !== calendar ? d : formatter.format(new Date(parse(d)));
    } catch (_) {
      return d;
    }
  }

  function setValue(el, v) {
    if (!el || el.value === v) return;
    el.value = v;
    // The host form hears the edit (its leave guard, its watchers).
    el.dispatchEvent(new Event('input', { bubbles: true }));
    el.dispatchEvent(new Event('change', { bubbles: true }));
  }

  function pick(root, btn) {
    const cal = calOf(root);
    const d = btn.dataset.huiDate;
    const name = btn.getAttribute('aria-label') || d;
    if (!root.hasAttribute('data-hui-datepicker-range-mode')) {
      setValue(input(root, 'single'), d);
      say(root, fill(root.getAttribute('data-hui-datepicker-chosen'), { date: name }));
    } else {
      const v = values(root);
      if (!v.start || v.end || d < v.start) {
        setValue(input(root, 'start'), d);
        setValue(input(root, 'end'), '');
        startName.set(root, { date: d, name: name });
        say(root, fill(root.getAttribute('data-hui-datepicker-choose-end'), { date: name }));
      } else {
        setValue(input(root, 'end'), d);
        // The start as the input holds it now: a start typed after the
        // pick is the one the sentence names.
        const s = startName.get(root);
        say(root, fill(root.getAttribute('data-hui-datepicker-ranged'), {
          start: s && s.date === v.start ? s.name : nameOf(cal, v.start), end: name,
        }));
      }
    }
    sync(root);
    if (cal) rove(cal, btn);
  }

  function navLink(cal, which) {
    return cal.querySelector('[data-hui-datepicker-nav="' + CSS.escape(which) + '"][data-hui-datepicker-nav-range]');
  }

  function requestMonth(cal, link, date) {
    if (!link) return;
    link.click();
    pending.set(cal, { date, keys: [], at: Date.now() });
  }

  function moveToDay(cal, target) {
    if (!valid(target)) return;
    const btn = dayButton(cal, target);
    if (btn) {
      rove(cal, btn);
      btn.focus();
      return;
    }
    const first = cal.querySelector('[data-hui-date]');
    if (!first) return;
    const dir = target < first.dataset.huiDate ? 'prev-month' : 'next-month';
    requestMonth(cal, navLink(cal, dir), target);
  }

  function movePage(cal, d, key, shift) {
    const dir = key === 'PageUp' ? 'prev-' : 'next-';
    const a = navLink(cal, dir + (shift ? 'year' : 'month'));
    const first = cal.querySelector('[data-hui-date]');
    if (!a || !first) return;
    const [start, end] = a.getAttribute('data-hui-datepicker-nav-range').split('/');
    const offset = parse(d) - parse(first.dataset.huiDate);
    requestMonth(cal, a, iso(Math.min(parse(start) + offset, parse(end))));
  }

  const arrowDays = new Map([['ArrowLeft', -1], ['ArrowRight', 1], ['ArrowUp', -7], ['ArrowDown', 7]]);
  const otherDayKeys = ['Home', 'End', 'PageUp', 'PageDown'];

  function moveKey(cal, btn, key, shift) {
    const d = btn.dataset.huiDate;
    if (!valid(d)) return;
    if (key === 'PageUp' || key === 'PageDown') {
      movePage(cal, d, key, shift);
      return;
    }
    let days = arrowDays.get(key);
    if (days) {
      if (Math.abs(days) === 1 && getComputedStyle(btn).direction === 'rtl') days = -days;
      moveToDay(cal, iso(parse(d) + days * DAY));
    } else {
      const row = btn.closest('tr')?.querySelectorAll('[data-hui-date]');
      const edge = row && row[key === 'Home' ? 0 : row.length - 1];
      moveToDay(cal, edge?.dataset.huiDate);
    }
  }

  function moveOrQueue(cal, btn, key, shift) {
    const p = pending.get(cal);
    if (p?.date && Date.now() - p.at < STALE) p.keys.push([key, shift]);
    else if (btn && cal.contains(btn)) moveKey(cal, btn, key, shift);
  }

  document.addEventListener('keydown', function (e) {
    const btn = closest(e.target, '[data-hui-date]');
    const cal = closest(btn, '[data-hui-datepicker-calendar]');
    if (!cal || e.altKey || e.ctrlKey || e.metaKey || e.isComposing) return;
    if (!arrowDays.has(e.key) && !otherDayKeys.includes(e.key)) return;
    e.preventDefault();
    moveOrQueue(cal, btn, e.key, e.shiftKey);
  });

  // A nav anchor records itself before the kernel's delegate fetches
  // the month, so the swap can put focus back on it.
  document.addEventListener('click', function (e) {
    const a = closest(e.target, '[data-hui-datepicker-nav]');
    const cal = closest(a, '[data-hui-datepicker-calendar]');
    if (cal && a.getAttribute('aria-disabled') !== 'true') {
      pending.set(cal, { nav: a.getAttribute('data-hui-datepicker-nav'), at: Date.now() });
    }
  }, true);

  document.addEventListener('click', function (e) {
    const btn = closest(e.target, '[data-hui-date]');
    const root = closest(btn, '[data-hui-datepicker]');
    if (!root || btn.getAttribute('aria-disabled') === 'true') return;
    e.preventDefault();
    pick(root, btn);
  });

  // A typed date (or a cleared one) moves the marks with it.
  function edited(e) {
    const root = closest(closest(e.target, '[data-hui-datepicker-input]'), '[data-hui-datepicker]');
    if (root) sync(root);
  }
  document.addEventListener('input', edited);
  document.addEventListener('change', edited);

  // A month arrives by the kernel's html signal swap, which replaces
  // the calendar's children: the arrival pass sees the new header and
  // grid, never the calendar. An observer on the calendar's own
  // children hears each swap, re-marks the grid, says the caption and
  // puts focus where the key or the anchor left it.
  function arrived(cal) {
    const root = closest(cal, '[data-hui-datepicker]');
    if (!root) return;
    const p = pending.get(cal);
    pending.delete(cal);
    sync(root);
    const cap = cal.querySelector('[data-hui-datepicker-caption]');
    if (cap) say(root, cap.textContent);
    if (!p) return;
    // A reader who moved on while the month loaded keeps their place:
    // focus comes back only when it was lost with the old month.
    const active = document.activeElement;
    if (active && active !== document.body && !cal.contains(active)) return;
    let to = p.date ? dayButton(cal, p.date) : navLink(cal, p.nav);
    if (p.date && !to) {
      const days = cal.querySelectorAll('[data-hui-date]');
      to = p.date < days[0]?.dataset.huiDate ? days[0] : days[days.length - 1];
    }
    if (to && p.date) rove(cal, to);
    if (!to) to = cal.querySelector('[data-hui-date][tabindex="0"]');
    if (to) to.focus();
    for (const [key, shift] of p.keys || []) {
      const day = closest(document.activeElement, '[data-hui-date]');
      moveOrQueue(cal, day, key, shift);
    }
  }

  function watch(cal) {
    if (watched.has(cal) || typeof MutationObserver !== 'function') return;
    watched.add(cal);
    new MutationObserver(() => arrived(cal)).observe(cal, { childList: true });
    // A failed month reaches the calendar's signal as an error object,
    // which the html swap ignores; hearing it here ends the wait at
    // once, so the next key moves instead of queueing.
    const name = cal.getAttribute('data-cui-signal');
    const store = NS._signals;
    if (!store || !name || name === '__proto__' || name === 'constructor' || name === 'prototype') return;
    const slot = Object.prototype.hasOwnProperty.call(store, name) ? store[name] : (store[name] = { value: undefined, listeners: [] });
    slot.listeners.push(v => { if (typeof v !== 'string') pending.delete(cal); });
  }

  function scan(scope) {
    const selector = '[data-hui-datepicker]';
    scope = scope?.querySelectorAll ? scope : document;
    const roots = [...scope.querySelectorAll(selector)];
    if (scope.matches?.(selector)) roots.unshift(scope);
    for (const root of roots) {
      const cal = calOf(root);
      if (cal) watch(cal);
      sync(root);
    }
  }

  scan(document);
  NS._moduleScanners = NS._moduleScanners || {};
  NS._moduleScanners[NAME] = scan;
})();
