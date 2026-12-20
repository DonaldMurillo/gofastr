// GoFastr dictate inline status pill, live voice-level bars, model-loading
// progress bar, cursor insertion, and accessible live announcements.
(() => {
  'use strict';
  const NS = window.__gofastr = window.__gofastr || {};
  if (NS.loadedModules && NS.loadedModules['dictate-ui']) return;
  (NS.loadedModules = NS.loadedModules || {})['dictate-ui'] = true;

  const insertText = (field, text) => {
    const val = field.value || '';
    const start = typeof field.selectionStart === 'number' ? field.selectionStart : val.length;
    const end = typeof field.selectionEnd === 'number' ? field.selectionEnd : start;
    const pre = val.slice(0, start);
    const post = val.slice(end);
    let chunk = (pre && !/\s$/.test(pre) && !/^\s/.test(text) ? ' ' : '') + text;
    if (typeof field.maxLength === 'number' && field.maxLength >= 0) {
      const avail = Math.max(0, field.maxLength - (pre.length + post.length));
      chunk = chunk.slice(0, avail);
    }
    if (!chunk && start === end) return;
    field.value = pre + chunk + post;
    try { field.setSelectionRange(start + chunk.length, start + chunk.length); } catch (_) {}
    field.dispatchEvent(new Event('input', { bubbles: true }));
  };

  let annTimer = 0;
  let annOwner = null;
  const clearStatus = (owner) => {
    if (owner && annOwner && annOwner !== owner) return;
    clearTimeout(annTimer);
    annTimer = 0;
    annOwner = null;
    const region = document.getElementById('cui-dictate-status');
    if (region) region.textContent = '';
  };
  const announce = (text, owner) => {
    let region = document.getElementById('cui-dictate-status');
    if (!region) {
      region = document.createElement('div');
      region.id = 'cui-dictate-status';
      region.className = 'cui-visually-hidden';
      region.setAttribute('role', 'status');
      region.setAttribute('aria-live', 'polite');
      region.setAttribute('aria-atomic', 'true');
      document.body.append(region);
    }
    clearTimeout(annTimer);
    annOwner = owner || null;
    region.textContent = '';
    annTimer = setTimeout(() => { annTimer = 0; region.textContent = text; }, 20);
  };

  const emit = (field, detail, cancelable) => {
    try {
      return field.dispatchEvent(new CustomEvent('gofastr:dictate', { bubbles: true, cancelable: !!cancelable, detail }));
    } catch (_) { return true; }
  };

  const mk = (suffix) => {
    const n = document.createElement('span');
    n.className = 'fui-dictate-status' + suffix;
    return n;
  };
  const uiMap = new WeakMap();
  const ownedEls = new WeakSet();
  const slotOwners = new WeakMap();
  const fmtSec = (ms) => {
    const s = Math.floor(ms / 1000);
    return Math.floor(s / 60) + ':' + String(s % 60).padStart(2, '0');
  };
  const stopClock = (u) => { if (u && u.timer) { clearInterval(u.timer); u.timer = 0; } };
  const startClock = (u) => {
    stopClock(u);
    u.start = Date.now();
    u.clock.textContent = '0:00';
    u.timer = setInterval(() => {
      if (!u.el.isConnected) { stopClock(u); return; }
      u.clock.textContent = fmtSec(Date.now() - u.start);
    }, 250);
  };
  const hidePill = (u) => {
    if (!u) return;
    stopClock(u);
    u.hot = false;
    u.el.hidden = true;
    u.el.removeAttribute('data-state');
    u.el.removeAttribute('data-hot');
    u.bars.forEach((b) => { b.style.transform = ''; });
  };
  const destroy = (btn) => {
    const u = btn ? uiMap.get(btn) : null;
    if (!u) return;
    stopClock(u);
    if (u.slot && slotOwners.get(u.slot) === u) slotOwners.delete(u.slot);
    u.el.remove();
    uiMap.delete(btn);
  };
  const cleanupStale = (field, btn) => {
    const next = btn && btn.nextElementSibling;
    if (next && next.classList.contains('fui-dictate-status') && !ownedEls.has(next)) next.remove();
    const slotId = field.getAttribute('data-cui-dictate-status');
    const slot = slotId && slotId !== 'none' ? document.getElementById(slotId) : null;
    if (slot) {
      slot.querySelectorAll('.fui-dictate-status').forEach((n) => { if (!ownedEls.has(n)) n.remove(); });
    }
  };
  const mountEl = (field, btn, u) => {
    const slotId = field.getAttribute('data-cui-dictate-status');
    if (slotId === 'none') return false;
    if (slotId) {
      const slot = document.getElementById(slotId);
      if (!slot) { hidePill(u); return false; }
      const prev = slotOwners.get(slot);
      if (prev && prev !== u) hidePill(prev);
      if (u.slot && u.slot !== slot && slotOwners.get(u.slot) === u) slotOwners.delete(u.slot);
      u.slot = slot;
      slotOwners.set(slot, u);
      if (u.el.parentNode !== slot) slot.append(u.el);
      return true;
    }
    if (u.slot && slotOwners.get(u.slot) === u) { slotOwners.delete(u.slot); u.slot = null; }
    if (btn && btn.parentNode && u.el.previousElementSibling !== btn) btn.insertAdjacentElement('afterend', u.el);
    return u.el.isConnected;
  };
  const ensureUI = (field, btn) => {
    let u = uiMap.get(btn);
    if (!u) {
      const el = mk('');
      el.setAttribute('aria-hidden', 'true');
      el.hidden = true;
      ownedEls.add(el);
      const barsWrap = mk('__bars');
      const bars = Array.from({ length: 5 }, () => { const b = mk('__bar'); barsWrap.append(b); return b; });
      const text = mk('__text');
      const clock = mk('__clock');
      const track = mk('__track');
      const fill = mk('__fill');
      track.append(fill);
      el.append(mk('__dot'), barsWrap, text, clock, track);
      u = { el, barsWrap, bars, hist: [0, 0, 0, 0, 0], text, clock, track, fill, timer: 0, start: 0, hot: false, slot: null };
      uiMap.set(btn, u);
    }
    return mountEl(field, btn, u) ? u : null;
  };
  const setProp = (field, btn, key, val) => {
    if (val === null) { field.style.removeProperty(key); btn.style.removeProperty(key); }
    else { field.style.setProperty(key, val); btn.style.setProperty(key, val); }
  };

  const sync = (field, btn, state, extra) => {
    if (state !== 'recording') setProp(field, btn, '--fui-dictate-level', null);
    const pct = state === 'loading' && extra && Number.isFinite(extra.progress)
      ? Math.max(0, Math.min(100, Math.round(extra.progress)))
      : null;
    if (state !== 'loading' || pct === null) setProp(field, btn, '--fui-dictate-progress', null);
    else setProp(field, btn, '--fui-dictate-progress', pct + '%');
    if (extra === false) { cleanupStale(field, btn); return true; }

    const slotId = field.getAttribute('data-cui-dictate-status');
    if (slotId === 'none') {
      destroy(btn);
    } else if (state === 'idle') {
      hidePill(uiMap.get(btn));
    } else if (!slotId || document.getElementById(slotId)) {
      const u = ensureUI(field, btn);
      if (u) {
        const prev = u.el.getAttribute('data-state');
        u.el.hidden = false;
        u.el.setAttribute('data-state', state);
        u.barsWrap.hidden = state !== 'recording';
        u.clock.hidden = state !== 'recording' && state !== 'transcribing';
        u.track.hidden = state !== 'loading' && state !== 'transcribing';
        if (state === 'recording') {
          if (prev !== state) {
            u.hot = false;
            u.el.removeAttribute('data-hot');
            u.hist.fill(0);
            u.bars.forEach((b) => { b.style.transform = ''; });
            u.text.textContent = NS.say('ui.dictate.listening', 'Listening…');
            startClock(u);
          }
        } else if (state === 'loading') {
          stopClock(u);
          const name = (extra && extra.file ? String(extra.file).split('/').pop() : '') || 'model';
          const ind = pct === null;
          u.fill.style.width = ind ? '' : Math.max(5, pct) + '%';
          u.track.toggleAttribute('data-indeterminate', ind);
          u.text.textContent = ind
            ? NS.say('ui.dictate.loading', 'Loading {{file}}…', { file: name })
            : NS.say('ui.dictate.loading_pct', 'Loading {{file}} · {{pct}}%', { file: name, pct: String(pct) });
        } else if (state === 'transcribing') {
          if (prev !== state) startClock(u);
          u.fill.style.width = '';
          u.track.setAttribute('data-indeterminate', '');
          u.text.textContent = NS.say('ui.dictate.processing', 'Processing…');
        } else if (state === 'error') {
          stopClock(u);
          u.text.textContent = (extra && extra.error) || NS.say('ui.dictate.error', 'Dictation error');
        }
      }
    } else {
      hidePill(uiMap.get(btn));
    }

    if (extra === 'silent') return true;
    const detail = Object.assign({ state, trigger: btn }, extra && typeof extra === 'object' ? extra : null);
    const cancelable = !!(extra && typeof extra.text === 'string' && extra.text);
    return emit(field, detail, cancelable);
  };

  const level = (field, btn, lvl) => {
    setProp(field, btn, '--fui-dictate-level', lvl.toFixed(3));
    if (field.getAttribute('data-cui-dictate-status') !== 'none') {
      const u = uiMap.get(btn);
      if (u && !u.el.hidden) {
        u.hist.shift();
        u.hist.push(lvl);
        u.bars.forEach((bar, i) => {
          bar.style.transform = 'scaleY(' + Math.max(0.2, Math.min(1, 0.2 + u.hist[i] * 0.8)).toFixed(2) + ')';
        });
        if (lvl > 0.03) {
          u.hot = true;
          u.el.setAttribute('data-hot', '');
          u.text.textContent = NS.say('ui.dictate.receiving', 'Receiving audio');
        } else if (!u.hot) {
          u.el.removeAttribute('data-hot');
          u.text.textContent = NS.say('ui.dictate.listening', 'Listening…');
        }
      }
    }
    emit(field, { state: 'recording', trigger: btn, level: lvl });
  };

  const cfgOf = () => {
    try {
      const el = document.getElementById('gofastr-dictate');
      const parsed = el ? JSON.parse(el.textContent || '{}') : null;
      return parsed && typeof parsed === 'object' ? parsed : {};
    } catch (_) { return {}; }
  };

  const micErr = (err) => {
    const name = (err && err.name) || '';
    if (name === 'NotAllowedError' || name === 'PermissionDeniedError' || name === 'SecurityError') {
      return NS.say('ui.dictate.denied', 'Microphone permission denied.');
    }
    if (name === 'NotFoundError' || name === 'DevicesNotFoundError') {
      return NS.say('ui.dictate.no_mic', 'No microphone found.');
    }
    return NS.say('ui.dictate.mic_error', 'Microphone error: {{error}}', { error: (err && err.message) || name || 'unavailable' });
  };

  const createBtn = (scope) => {
    const loc = scope && scope.querySelectorAll ? scope.querySelectorAll('template[data-cui-dictate-button]') : [];
    const all = loc.length ? loc : document.querySelectorAll('template[data-cui-dictate-button]');
    const tpl = all[all.length - 1];
    let btn = tpl && tpl.content.firstElementChild ? tpl.content.firstElementChild.cloneNode(true) : null;
    if (!btn) {
      btn = document.createElement('button');
      btn.type = 'button';
      const lbl = NS.say('ui.dictate.label', 'Dictate');
      btn.setAttribute('aria-label', lbl);
      btn.textContent = lbl;
    }
    if (typeof NS.loadComponentCSS === 'function') {
      for (const el of [btn, ...btn.querySelectorAll('[data-cui-comp]')]) {
        const comp = el.getAttribute('data-cui-comp');
        if (comp) NS.loadComponentCSS(comp);
      }
    }
    return btn;
  };

  NS._dictateUI = { cfgOf, micErr, insertText, announce, clearStatus, emit, sync, level, destroy, createBtn };
})();
