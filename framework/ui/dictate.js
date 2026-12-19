// GoFastr dictate behaviour, on-device speech-to-text over core-ui/compute.
(() => {
  'use strict';
  const NS = window.__gofastr = window.__gofastr || {};
  if (NS.loadedModules && NS.loadedModules.dictate) return;
  (NS.loadedModules = NS.loadedModules || {}).dictate = true;

  const wired = new WeakMap();
  const byBtn = new WeakMap();
  const active = new Set();
  let navEpoch = 0;
  let annTimer = 0;
  let obs = null;

  const cfgOf = () => {
    try {
      const el = document.getElementById('gofastr-dictate');
      const parsed = el ? JSON.parse(el.textContent || '{}') : null;
      return parsed && typeof parsed === 'object' ? parsed : {};
    } catch (_) { return {}; }
  };
  const clearStatus = () => {
    clearTimeout(annTimer);
    annTimer = 0;
    const region = document.getElementById('cui-dictate-status');
    if (region) region.textContent = '';
  };
  const announce = (text) => {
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
    region.textContent = '';
    annTimer = setTimeout(() => { annTimer = 0; region.textContent = text; }, 20);
  };

  const setState = (field, btn, state, busy, pressed) => {
    const busyStr = busy ? 'true' : 'false';
    field.setAttribute('data-state', state);
    btn.setAttribute('data-state', state);
    field.setAttribute('aria-busy', busyStr);
    btn.setAttribute('aria-busy', busyStr);
    btn.setAttribute('aria-pressed', pressed ? 'true' : 'false');
  };

  const insertText = (field, text) => {
    const val = field.value || '';
    const start = typeof field.selectionStart === 'number' ? field.selectionStart : val.length;
    const end = typeof field.selectionEnd === 'number' ? field.selectionEnd : start;
    const pre = val.slice(0, start);
    const chunk = (pre && !/\s$/.test(pre) && !/^\s/.test(text) ? ' ' : '') + text;
    field.value = pre + chunk + val.slice(end);
    try { field.setSelectionRange(start + chunk.length, start + chunk.length); } catch (_) {}
    field.dispatchEvent(new Event('input', { bubbles: true }));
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

  const isLocked = (field) => !!(field.disabled || field.readOnly || (field.matches && field.matches(':disabled')));

  const findTrigger = (field, scope) => {
    const next = field.nextElementSibling;
    if (next && next.hasAttribute('data-cui-dictate-auto')) {
      next.disabled = isLocked(field);
      return next;
    }
    const id = field.id;
    if (id) {
      const roots = scope && scope !== document && scope.querySelectorAll ? [scope, document] : [document];
      for (const root of roots) {
        for (const b of root.querySelectorAll('[data-cui-dictate-trigger]')) {
          if (!b.hasAttribute('data-cui-dictate-auto') && b.getAttribute('data-cui-dictate-trigger') === id) return b;
        }
      }
    }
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
    btn.setAttribute('data-cui-dictate-auto', '');
    if (id) {
      btn.setAttribute('data-cui-dictate-trigger', id);
      btn.setAttribute('aria-controls', id);
    }
    btn.disabled = isLocked(field);
    field.insertAdjacentElement('afterend', btn);
    if (typeof NS.loadComponentCSS === 'function') {
      for (const el of [btn, ...btn.querySelectorAll('[data-cui-comp]')]) {
        const comp = el.getAttribute('data-cui-comp');
        if (comp) NS.loadComponentCSS(comp);
      }
    }
    return btn;
  };

  const syncObs = () => {
    if (!active.size) { if (obs) { obs.disconnect(); obs = null; } return; }
    if (!obs && typeof MutationObserver === 'function' && document.body) {
      obs = new MutationObserver(prune);
      obs.observe(document.body, { childList: true, subtree: true });
    }
  };
  const drop = (entry) => { active.delete(entry); syncObs(); };
  const abortEntry = (entry) => {
    if (!entry) return;
    drop(entry);
    entry.state.gen++;
    const rec = entry.state.rec;
    entry.state.rec = null;
    entry.state.busy = false;
    if (NS._dictateAudio) NS._dictateAudio.stop(rec);
    setState(entry.field, entry.btn, 'idle', false, false);
  };
  const prune = () => {
    for (const entry of [...active]) {
      if (!entry.field.isConnected) abortEntry(entry);
    }
  };

  const wire = (field, scope) => {
    if (!field || (field.tagName !== 'INPUT' && field.tagName !== 'TEXTAREA')) return;
    const existing = wired.get(field);
    if (existing) {
      if (existing.btn && existing.btn.hasAttribute('data-cui-dictate-auto')) {
        existing.btn.disabled = isLocked(field);
      }
      return;
    }
    const btn = findTrigger(field, scope);
    const prev = byBtn.get(btn);
    if (prev) {
      prev.ctrl.abort();
      if (prev.entry.field !== field) abortEntry(prev.entry);
    }
    const ctrl = new AbortController();
    const state = { btn, rec: null, busy: false, gen: 0 };
    const entry = { field, btn, state };
    wired.set(field, state);
    byBtn.set(btn, { ctrl, entry });
    setState(field, btn, 'idle', false, false);
    if (btn.hasAttribute('data-cui-dictate-auto') && typeof MutationObserver === 'function') {
      const syncDisabled = new MutationObserver(() => {
        if (!field.isConnected) { syncDisabled.disconnect(); return; }
        btn.disabled = isLocked(field);
      });
      syncDisabled.observe(field, { attributes: true, attributeFilter: ['disabled', 'readonly'] });
    }

    btn.addEventListener('click', async () => {
      const locked = isLocked(field);
      if (locked && state.rec) { abortEntry(entry); return; }
      if (state.busy || locked || !field.isConnected) return;
      const ep = navEpoch;
      const gen = state.rec ? state.gen : ++state.gen;
      const current = () => ep === navEpoch && gen === state.gen;
      const stale = () => !current() || !field.isConnected;
      if (!state.rec) {
        for (const other of [...active]) { if (other !== entry) abortEntry(other); }
        state.busy = true;
        active.add(entry);
        syncObs();
        try {
          if (!NS._dictateAudio) await NS.loadModule('dictate-audio');
          if (stale()) { if (current()) { drop(entry); state.busy = false; setState(field, btn, 'idle', false, false); } return; }
          const rec = await NS._dictateAudio.start(stale, (err) => {
            if (stale() || !state.rec) return;
            abortEntry(entry);
            setState(field, btn, 'error', false, false);
            announce(micErr(err));
          });
          if (!rec || stale()) {
            NS._dictateAudio.stop(rec);
            if (current()) { drop(entry); state.busy = false; setState(field, btn, 'idle', false, false); }
            return;
          }
          state.rec = rec;
          state.busy = false;
          setState(field, btn, 'recording', false, true);
          announce(NS.say('ui.dictate.recording', 'Recording'));
        } catch (err) {
          if (current()) {
            drop(entry);
            state.busy = false;
            setState(field, btn, field.isConnected ? 'error' : 'idle', false, false);
            if (field.isConnected) announce(micErr(err));
          }
        }
        return;
      }

      const rec = state.rec;
      state.rec = null;
      state.busy = true;
      setState(field, btn, 'transcribing', true, false);
      announce(NS.say('ui.dictate.transcribing', 'Transcribing'));
      try {
        const audio = NS._dictateAudio;
        const pcm = await audio.decode16k(await audio.finish(rec));
        if (stale()) return;
        if (!pcm.length) {
          setState(field, btn, 'idle', false, false);
          announce(NS.say('ui.dictate.no_speech', 'No speech detected.'));
          return;
        }
        const cfg = cfgOf();
        const worker = field.getAttribute('data-cui-dictate-worker') || cfg.worker || '';
        if (!worker) throw new Error('no speech worker configured');
        await NS.loadModule('compute');
        if (stale()) return;
        const res = await NS.compute.task(worker, 'transcribe', {
          audio: pcm.buffer,
          model: field.getAttribute('data-cui-dictate') || cfg.model || '',
          language: field.getAttribute('data-cui-dictate-lang') || '',
          config: cfg.config || null,
        }, {
          transfer: [pcm.buffer],
          onProgress: (ev) => {
            if (stale() || !ev) return;
            if (ev.status === 'download' || ev.status === 'progress' || ev.status === 'initiate') {
              setState(field, btn, 'loading', true, false);
            } else if (ev.status === 'transcribing' || ev.status === 'ready') {
              setState(field, btn, 'transcribing', true, false);
            }
          },
        });
        if (stale()) return;
        if (isLocked(field)) { setState(field, btn, 'idle', false, false); return; }
        const text = (typeof res === 'string' ? res : (res && typeof res.text === 'string' ? res.text : '')).trim();
        setState(field, btn, 'idle', false, false);
        if (text) {
          insertText(field, text);
          announce(NS.say('ui.dictate.dictated', 'Dictated: {{text}}', { text }));
        } else {
          announce(NS.say('ui.dictate.no_speech', 'No speech detected.'));
        }
      } catch (err) {
        if (stale()) return;
        setState(field, btn, 'error', false, false);
        announce(NS.say('ui.dictate.failed', 'Transcription failed: {{error}}', { error: (err && err.message) || 'model failed to load' }));
      } finally {
        if (current()) {
          drop(entry);
          state.busy = false;
          if (!field.isConnected) setState(field, btn, 'idle', false, false);
        }
      }
    }, { signal: ctrl.signal });
  };

  const scan = (root) => {
    prune();
    const sc = root && root.querySelectorAll ? root : document;
    const sel = 'input[data-cui-dictate],textarea[data-cui-dictate]';
    if (sc.matches && sc.matches(sel)) wire(sc, sc);
    sc.querySelectorAll(sel).forEach((el) => wire(el, sc));
  };

  const abortAll = () => {
    navEpoch++;
    clearStatus();
    for (const entry of [...active]) abortEntry(entry);
  };
  window.addEventListener('gofastr:navigate', abortAll);
  window.addEventListener('pagehide', abortAll);
  (NS._moduleScanners = NS._moduleScanners || {}).dictate = scan;
  scan(document);
})();
