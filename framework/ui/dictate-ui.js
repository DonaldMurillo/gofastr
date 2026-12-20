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
  const fmtSec = (ms) => {
    const s = Math.floor(ms / 1000);
    return Math.floor(s / 60) + ':' + String(s % 60).padStart(2, '0');
  };
  const mountEl = (field, btn, el) => {
    const slotId = field.getAttribute('data-cui-dictate-status');
    const slot = slotId && slotId !== 'none' ? document.getElementById(slotId) : null;
    if (slot) {
      if (el.parentNode !== slot) slot.append(el);
    } else if (btn && btn.parentNode && el.previousElementSibling !== btn) {
      btn.insertAdjacentElement('afterend', el);
    }
  };
  const ensureUI = (field, btn) => {
    let u = uiMap.get(btn);
    if (u) { mountEl(field, btn, u.el); return u; }
    const el = mk('');
    el.setAttribute('aria-hidden', 'true');
    el.hidden = true;
    const barsWrap = mk('__bars');
    const bars = Array.from({ length: 5 }, () => { const b = mk('__bar'); barsWrap.append(b); return b; });
    const text = mk('__text');
    const clock = mk('__clock');
    const track = mk('__track');
    const fill = mk('__fill');
    track.append(fill);
    el.append(mk('__dot'), barsWrap, text, clock, track);
    mountEl(field, btn, el);
    u = { el, barsWrap, bars, hist: [0, 0, 0, 0, 0], text, clock, track, fill, timer: 0, start: 0, hot: false };
    uiMap.set(btn, u);
    return u;
  };
  const stopClock = (u) => { if (u && u.timer) { clearInterval(u.timer); u.timer = 0; } };
  const startClock = (u) => {
    stopClock(u);
    u.start = Date.now();
    u.clock.textContent = '0:00';
    u.timer = setInterval(() => { u.clock.textContent = fmtSec(Date.now() - u.start); }, 250);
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
    let allow = true;
    if (extra !== false) {
      const cancelable = !!(extra && typeof extra.text === 'string' && extra.text);
      allow = emit(field, Object.assign({ state, trigger: btn }, extra || null), cancelable);
    }
    if (extra === false) return allow;
    if (field.getAttribute('data-cui-dictate-status') === 'none') {
      const prevUI = uiMap.get(btn);
      if (prevUI) { stopClock(prevUI); prevUI.el.remove(); uiMap.delete(btn); }
      return allow;
    }
    const u = ensureUI(field, btn);
    if (state === 'idle') {
      stopClock(u);
      u.hot = false;
      u.el.hidden = true;
      u.el.removeAttribute('data-state');
      return allow;
    }
    const prev = u.el.getAttribute('data-state');
    u.el.hidden = false;
    u.el.setAttribute('data-state', state);
    u.barsWrap.hidden = state !== 'recording';
    u.clock.hidden = state !== 'recording' && state !== 'transcribing';
    u.track.hidden = state !== 'loading' && state !== 'transcribing';
    if (state === 'recording') {
      if (prev !== state) {
        u.hot = false;
        u.hist.fill(0);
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
    return allow;
  };

  const level = (field, btn, lvl) => {
    setProp(field, btn, '--fui-dictate-level', lvl.toFixed(3));
    emit(field, { state: 'recording', trigger: btn, level: lvl });
    if (field.getAttribute('data-cui-dictate-status') === 'none') return;
    const u = uiMap.get(btn);
    if (!u || u.el.hidden) return;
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

  NS._dictateUI = { cfgOf, micErr, insertText, announce, clearStatus, emit, sync, level };
})();
