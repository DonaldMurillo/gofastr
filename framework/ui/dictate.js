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
  let obs = null;

  const cfgOf = () => {
    try {
      const el = document.getElementById('gofastr-dictate');
      const parsed = el ? JSON.parse(el.textContent || '{}') : null;
      return parsed && typeof parsed === 'object' ? parsed : {};
    } catch (_) { return {}; }
  };
  const announce = (text, owner) => { if (NS._dictateAudio) NS._dictateAudio.announce(text, owner); };

  const setState = (field, btn, state, busy, pressed) => {
    const busyStr = busy ? 'true' : 'false';
    field.setAttribute('data-state', state);
    btn.setAttribute('data-state', state);
    field.setAttribute('aria-busy', busyStr);
    btn.setAttribute('aria-busy', busyStr);
    btn.setAttribute('aria-pressed', pressed ? 'true' : 'false');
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

  const ownLocked = (field) => !!(field.disabled || field.readOnly);
  const isLocked = (field) => !!(ownLocked(field) || (field.matches && field.matches(':disabled')));

  const findExplicit = (field, scope) => {
    const id = field.id;
    if (!id) return null;
    const roots = scope && scope !== document && scope.querySelectorAll ? [scope, document] : [document];
    for (const root of roots) {
      for (const b of root.querySelectorAll('[data-cui-dictate-trigger]')) {
        if (!b.hasAttribute('data-cui-dictate-auto') && b.getAttribute('data-cui-dictate-trigger') === id) return b;
      }
    }
    return null;
  };

  const findTrigger = (field, scope) => {
    const exp = findExplicit(field, scope);
    if (exp) return exp;
    const id = field.id;
    const next = field.nextElementSibling;
    const owner = next && next.hasAttribute('data-cui-dictate-auto') ? byBtn.get(next)?.entry.field : null;
    if (next && next.hasAttribute('data-cui-dictate-auto') && (!owner || owner === field || !owner.isConnected)) {
      if (id) {
        next.setAttribute('data-cui-dictate-trigger', id);
        next.setAttribute('aria-controls', id);
      } else {
        next.removeAttribute('data-cui-dictate-trigger');
        next.removeAttribute('aria-controls');
      }
      next.disabled = ownLocked(field);
      return next;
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
    btn.disabled = ownLocked(field);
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
      obs.observe(document.body, { childList: true, subtree: true, attributes: true, attributeFilter: ['disabled', 'readonly'] });
    }
  };
  const drop = (entry) => { active.delete(entry); syncObs(); };
  const abortEntry = (entry) => {
    if (!entry) return;
    drop(entry);
    entry.state.gen++;
    const rec = entry.state.rec;
    entry.state.rec = null;
    const tc = entry.state.tc;
    entry.state.tc = null;
    if (tc) tc.abort();
    entry.state.busy = false;
    if (NS._dictateAudio) {
      NS._dictateAudio.stop(rec);
      NS._dictateAudio.clearStatus(entry);
    }
    setState(entry.field, entry.btn, 'idle', false, false);
  };
  const prune = () => {
    for (const entry of [...active]) {
      if (!entry.field.isConnected || !entry.btn.isConnected || isLocked(entry.field)) abortEntry(entry);
    }
  };
  const teardown = (binding) => {
    binding.ctrl.abort();
    if (binding.sync) binding.sync.disconnect();
    abortEntry(binding.entry);
    if (byBtn.get(binding.entry.btn)?.entry === binding.entry) byBtn.delete(binding.entry.btn);
    if (wired.get(binding.entry.field) === binding) wired.delete(binding.entry.field);
  };

  const wire = (field, scope) => {
    if (!field || (field.tagName !== 'INPUT' && field.tagName !== 'TEXTAREA')) return;
    const existing = wired.get(field);
    if (existing) {
      const exp = findExplicit(field, scope);
      const cur = existing.entry.btn;
      if (cur && cur.isConnected && (!exp || exp === cur)) {
        if (cur.hasAttribute('data-cui-dictate-auto')) cur.disabled = ownLocked(field);
        return;
      }
      teardown(existing);
      if (cur && cur.hasAttribute('data-cui-dictate-auto') && cur.isConnected) cur.remove();
    }
    const btn = findTrigger(field, scope);
    const prev = byBtn.get(btn);
    if (prev) teardown(prev);
    const ctrl = new AbortController();
    const state = { btn, rec: null, tc: null, busy: false, gen: 0 };
    const entry = { field, btn, state };
    let sync = null;
    if (btn.hasAttribute('data-cui-dictate-auto') && typeof MutationObserver === 'function') {
      sync = new MutationObserver(() => {
        if (!field.isConnected) return;
        btn.disabled = ownLocked(field);
        if (isLocked(field) && active.has(entry)) abortEntry(entry);
      });
      sync.observe(field, { attributes: true, attributeFilter: ['disabled', 'readonly'] });
    }
    const binding = { ctrl, entry, sync };
    wired.set(field, binding);
    byBtn.set(btn, binding);
    setState(field, btn, 'idle', false, false);

    btn.addEventListener('click', async () => {
      const locked = isLocked(field);
      if (locked && state.rec) { abortEntry(entry); return; }
      if (state.busy || locked || !field.isConnected) return;
      const ep = navEpoch;
      const gen = state.rec ? state.gen : ++state.gen;
      const current = () => ep === navEpoch && gen === state.gen;
      const stale = () => !current() || !field.isConnected || !btn.isConnected || isLocked(field);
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
            announce(micErr(err), entry);
          });
          if (!rec || stale()) {
            NS._dictateAudio.stop(rec);
            if (current()) { drop(entry); state.busy = false; setState(field, btn, 'idle', false, false); }
            return;
          }
          state.rec = rec;
          state.busy = false;
          setState(field, btn, 'recording', false, true);
          announce(NS.say('ui.dictate.recording', 'Recording'), entry);
        } catch (err) {
          if (current()) {
            drop(entry);
            state.busy = false;
            const showErr = !stale();
            setState(field, btn, showErr ? 'error' : 'idle', false, false);
            if (showErr) announce(micErr(err), entry);
          }
        }
        return;
      }

      const rec = state.rec;
      state.rec = null;
      state.busy = true;
      setState(field, btn, 'transcribing', true, false);
      announce(NS.say('ui.dictate.transcribing', 'Transcribing'), entry);
      try {
        const audio = NS._dictateAudio;
        const pcm = await audio.decode16k(await audio.finish(rec));
        if (stale()) return;
        if (!pcm.length) {
          setState(field, btn, 'idle', false, false);
          announce(NS.say('ui.dictate.no_speech', 'No speech detected.'), entry);
          return;
        }
        const cfg = cfgOf();
        const worker = field.getAttribute('data-cui-dictate-worker') || cfg.worker || '';
        if (!worker) throw new Error('no speech worker configured');
        await NS.loadModule('compute');
        if (stale()) return;
        const tc = new AbortController();
        state.tc = tc;
        const res = await NS.compute.task(worker, 'transcribe', {
          audio: pcm.buffer,
          model: field.getAttribute('data-cui-dictate') || cfg.model || '',
          language: field.getAttribute('data-cui-dictate-lang') || '',
          config: cfg.config || null,
        }, {
          signal: tc.signal,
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
        const text = (typeof res === 'string' ? res : (res && typeof res.text === 'string' ? res.text : '')).trim();
        setState(field, btn, 'idle', false, false);
        if (text) {
          audio.insertText(field, text);
          announce(NS.say('ui.dictate.dictated', 'Dictated: {{text}}', { text }), entry);
        } else {
          announce(NS.say('ui.dictate.no_speech', 'No speech detected.'), entry);
        }
      } catch (err) {
        if (stale()) return;
        setState(field, btn, 'error', false, false);
        announce(NS.say('ui.dictate.failed', 'Transcription failed: {{error}}', { error: (err && err.message) || 'model failed to load' }), entry);
      } finally {
        if (current()) {
          drop(entry);
          state.tc = null;
          state.busy = false;
          if (stale()) setState(field, btn, 'idle', false, false);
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
    const tsel = '[data-cui-dictate-trigger]:not([data-cui-dictate-auto])';
    const rewire = (b) => {
      const id = b.getAttribute('data-cui-dictate-trigger');
      const f = id ? document.getElementById(id) : null;
      if (f && f.hasAttribute('data-cui-dictate')) wire(f, document);
    };
    if (sc.matches && sc.matches(tsel)) rewire(sc);
    sc.querySelectorAll(tsel).forEach(rewire);
  };

  const abortAll = () => {
    navEpoch++;
    if (NS._dictateAudio) NS._dictateAudio.clearStatus();
    for (const entry of [...active]) abortEntry(entry);
  };
  window.addEventListener('gofastr:navigate', abortAll);
  window.addEventListener('pagehide', abortAll);
  (NS._moduleScanners = NS._moduleScanners || {}).dictate = scan;
  scan(document);
})();
