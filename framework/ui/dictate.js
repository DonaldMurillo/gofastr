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

  const announce = (text, owner) => { if (NS._dictateUI) NS._dictateUI.announce(text, owner); };
  const micErr = (err) => (NS._dictateAudio ? NS._dictateAudio.micErr(err) : String((err && err.message) || err || 'unavailable'));

  const setState = (field, btn, state, busy, pressed, extra) => {
    const b = busy ? 'true' : 'false';
    field.setAttribute('data-state', state);
    btn.setAttribute('data-state', state);
    field.setAttribute('aria-busy', b);
    btn.setAttribute('aria-busy', b);
    btn.setAttribute('aria-pressed', pressed ? 'true' : 'false');
    return NS._dictateUI ? NS._dictateUI.sync(field, btn, state, extra) : true;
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
    const id = field.id, next = field.nextElementSibling;
    const auto = next && next.hasAttribute('data-cui-dictate-auto');
    const owner = auto ? byBtn.get(next)?.entry.field : null;
    const setTarget = (b) => {
      if (id) { b.setAttribute('data-cui-dictate-trigger', id); b.setAttribute('aria-controls', id); }
      else { b.removeAttribute('data-cui-dictate-trigger'); b.removeAttribute('aria-controls'); }
      b.disabled = ownLocked(field);
    };
    if (auto && (!owner || owner === field || !owner.isConnected)) { setTarget(next); return next; }
    let btn = NS._dictateUI ? NS._dictateUI.createBtn(scope) : null;
    if (!btn) {
      btn = document.createElement('button');
      btn.type = 'button';
      btn.textContent = NS.say('ui.dictate.label', 'Dictate');
    }
    btn.setAttribute('data-cui-dictate-auto', '');
    setTarget(btn);
    field.insertAdjacentElement('afterend', btn);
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
  const abortEntry = (entry, silent) => {
    if (!entry) return;
    drop(entry);
    entry.state.gen++;
    const rec = entry.state.rec;
    entry.state.rec = null;
    const tc = entry.state.tc;
    entry.state.tc = null;
    if (tc) tc.abort();
    entry.state.busy = false;
    if (NS._dictateAudio) NS._dictateAudio.stop(rec);
    if (NS._dictateUI) {
      NS._dictateUI.clearStatus(entry);
      if (!entry.field.isConnected || !entry.btn.isConnected) NS._dictateUI.destroy(entry.btn);
    }
    setState(entry.field, entry.btn, 'idle', false, false, silent ? 'silent' : null);
  };
  const prune = () => {
    for (const entry of [...active]) {
      if (!entry.field.isConnected || !entry.btn.isConnected || isLocked(entry.field)) abortEntry(entry);
    }
  };
  const teardown = (binding) => {
    const wasActive = active.has(binding.entry) || binding.entry.field.getAttribute('data-state') !== 'idle';
    binding.ctrl.abort();
    if (binding.sync) binding.sync.disconnect();
    abortEntry(binding.entry, !wasActive);
    if (NS._dictateUI) NS._dictateUI.destroy(binding.entry.btn);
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
    setState(field, btn, 'idle', false, false, false);

    btn.addEventListener('click', async () => {
      const locked = isLocked(field);
      if (locked && state.rec) { abortEntry(entry); return; }
      if (state.busy || locked || !field.isConnected) return;
      const ep = navEpoch;
      const gen = state.rec ? state.gen : ++state.gen;
      const current = () => ep === navEpoch && gen === state.gen;
      const stale = () => !current() || !field.isConnected || !btn.isConnected || isLocked(field);
      const clearBusy = () => { drop(entry); state.tc = null; state.busy = false; };
      const done = (s, extra) => setState(field, btn, s, false, false, extra);
      const live = () => ep === navEpoch && field.isConnected && btn.isConnected && !isLocked(field);
      if (!state.rec) {
        state.busy = true;
        active.add(entry);
        syncObs();
        for (const other of [...active]) { if (other !== entry) abortEntry(other); }
        if (stale()) { if (current()) { clearBusy(); done('idle'); } return; }
        try {
          if (!NS._dictateAudio) await NS.loadModule('dictate-audio');
          if (!NS._dictateUI) await NS.loadModule('dictate-ui');
          if (stale()) { if (current()) { clearBusy(); done('idle'); } return; }
          const rec = await NS._dictateAudio.start(stale, (err) => {
            if (stale() || !state.rec) return;
            abortEntry(entry, true);
            const errGen = state.gen;
            const msg = micErr(err);
            done('error', { error: msg });
            if (live() && state.gen === errGen) announce(msg, entry);
          }, (lvl) => {
            if (!stale() && state.rec && NS._dictateUI) NS._dictateUI.level(field, btn, lvl);
          });
          if (!rec || stale()) {
            NS._dictateAudio.stop(rec);
            if (current()) { clearBusy(); done('idle'); }
            return;
          }
          state.rec = rec;
          state.busy = false;
          setState(field, btn, 'recording', false, true, { level: 0 });
          if (!stale() && state.rec) announce(NS.say('ui.dictate.recording', 'Recording'), entry);
        } catch (err) {
          if (current()) {
            clearBusy();
            const showErr = !stale();
            const msg = showErr ? micErr(err) : '';
            done(showErr ? 'error' : 'idle', showErr ? { error: msg } : null);
            if (showErr && !stale()) announce(msg, entry);
          }
        }
        return;
      }

      const rec = state.rec;
      state.rec = null;
      state.busy = true;
      let settled = false;
      setState(field, btn, 'transcribing', true, false);
      if (!stale()) announce(NS.say('ui.dictate.transcribing', 'Transcribing'), entry);
      try {
        const audio = NS._dictateAudio;
        const blob = await audio.finish(rec);
        if (stale()) return;
        const pcm = await audio.decode16k(blob);
        if (stale()) return;
        if (!pcm.length) {
          settled = true;
          clearBusy();
          done('idle');
          if (!stale()) announce(NS.say('ui.dictate.no_speech', 'No speech detected.'), entry);
          return;
        }
        const cfg = NS._dictateUI ? NS._dictateUI.cfgOf() : {};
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
              setState(field, btn, 'loading', true, false, { progress: ev.progress, file: ev.file || '' });
            } else if (ev.status === 'transcribing' || ev.status === 'ready') {
              setState(field, btn, 'transcribing', true, false);
            }
          },
        });
        if (stale()) return;
        const text = (typeof res === 'string' ? res : (res && typeof res.text === 'string' ? res.text : '')).trim();
        settled = true;
        clearBusy();
        const insert = done('idle', text ? { text } : null);
        if (text) {
          if (insert !== false && live() && NS._dictateUI) {
            const inserted = NS._dictateUI.insertText(field, text);
            if (inserted && live() && current()) announce(NS.say('ui.dictate.dictated', 'Dictated: {{text}}', { text: inserted }), entry);
          }
        } else if (!stale()) {
          announce(NS.say('ui.dictate.no_speech', 'No speech detected.'), entry);
        }
      } catch (err) {
        if (stale()) return;
        settled = true;
        clearBusy();
        const msg = NS.say('ui.dictate.failed', 'Transcription failed: {{error}}', { error: (err && err.message) || 'model failed to load' });
        done('error', { error: msg });
        if (!stale()) announce(msg, entry);
      } finally {
        if (current() && !settled) abortEntry(entry);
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
    if (NS._dictateUI) {
      NS._dictateUI.clearStatus();
      NS._dictateUI.pruneOrphans();
    }
    for (const entry of [...active]) abortEntry(entry);
  };
  window.addEventListener('gofastr:navigate', abortAll);
  window.addEventListener('pagehide', abortAll);
  (NS._moduleScanners = NS._moduleScanners || {}).dictate = scan;
  scan(document);
})();
