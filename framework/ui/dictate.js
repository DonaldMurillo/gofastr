// GoFastr dictate behaviour, on-device speech-to-text over core-ui/compute.
(() => {
  'use strict';

  const NS = window.__gofastr = window.__gofastr || {};
  if (NS.loadedModules && NS.loadedModules.dictate) return;
  (NS.loadedModules = NS.loadedModules || {}).dictate = true;

  const TARGET_RATE = 16000;
  const wired = new WeakMap();
  const active = new Set();

  const readConfig = () => {
    try {
      const el = document.getElementById('gofastr-dictate');
      return el ? JSON.parse(el.textContent || '{}') : {};
    } catch (_) {
      return {};
    }
  };

  const announce = (text) => {
    let region = document.getElementById('cui-dictate-status');
    if (!region) {
      region = document.createElement('div');
      region.id = 'cui-dictate-status';
      region.setAttribute('role', 'status');
      region.setAttribute('aria-live', 'polite');
      region.setAttribute('aria-atomic', 'true');
      region.className = 'cui-visually-hidden';
      document.body.append(region);
    }
    region.textContent = '';
    setTimeout(() => { region.textContent = text; }, 20);
  };

  const setState = (field, btn, state, busy, pressed) => {
    field.setAttribute('data-state', state);
    btn.setAttribute('data-state', state);
    field.setAttribute('aria-busy', busy ? 'true' : 'false');
    btn.setAttribute('aria-busy', busy ? 'true' : 'false');
    btn.setAttribute('aria-pressed', pressed ? 'true' : 'false');
  };

  const insertAtCursor = (field, text) => {
    if (!text) return;
    const val = field.value || '';
    const start = typeof field.selectionStart === 'number' ? field.selectionStart : val.length;
    const end = typeof field.selectionEnd === 'number' ? field.selectionEnd : start;
    const before = val.slice(0, start);
    const after = val.slice(end);
    const sep = before.length > 0 && !/\s$/.test(before) && !/^\s/.test(text) ? ' ' : '';
    const chunk = sep + text;
    field.value = before + chunk + after;
    const caret = start + chunk.length;
    try {
      field.setSelectionRange(caret, caret);
    } catch (_) {}
    field.dispatchEvent(new Event('input', { bubbles: true }));
  };

  const resampleMono = (mono, srcRate) => {
    const totalLen = mono.length;
    if (!srcRate || srcRate === TARGET_RATE || totalLen === 0) return mono;
    const ratio = srcRate / TARGET_RATE;
    const outLen = Math.max(1, Math.round(totalLen / ratio));
    const out = new Float32Array(outLen);
    if (ratio > 1) {
      for (let i = 0; i < outLen; i++) {
        const s0 = Math.floor(i * ratio);
        const s1 = Math.min(totalLen, Math.max(s0 + 1, Math.floor((i + 1) * ratio)));
        let sum = 0;
        for (let j = s0; j < s1; j++) sum += mono[j];
        out[i] = sum / (s1 - s0);
      }
    } else {
      for (let i = 0; i < outLen; i++) {
        const pos = i * ratio;
        const i0 = Math.floor(pos);
        const i1 = Math.min(totalLen - 1, i0 + 1);
        const frac = pos - i0;
        out[i] = mono[i0] * (1 - frac) + mono[i1] * frac;
      }
    }
    return out;
  };

  const decodeTo16kMono = async (blob) => {
    const raw = await blob.arrayBuffer();
    if (!raw || raw.byteLength === 0) return new Float32Array(0);
    const AudioCtx = window.AudioContext || window.webkitAudioContext;
    const ctx = new AudioCtx();
    try {
      const audioBuf = await ctx.decodeAudioData(raw);
      const channels = audioBuf.numberOfChannels || 1;
      const len = audioBuf.length;
      const mono = new Float32Array(len);
      if (channels === 1) {
        mono.set(audioBuf.getChannelData(0));
      } else {
        for (let c = 0; c < channels; c++) {
          const ch = audioBuf.getChannelData(c);
          for (let i = 0; i < len; i++) mono[i] += ch[i] / channels;
        }
      }
      return resampleMono(mono, audioBuf.sampleRate);
    } finally {
      try { await ctx.close(); } catch (_) {}
    }
  };

  const describeMicError = (err) => {
    const name = err && err.name ? err.name : '';
    if (name === 'NotAllowedError' || name === 'PermissionDeniedError' || name === 'SecurityError') {
      return 'Microphone permission denied.';
    }
    if (name === 'NotFoundError' || name === 'DevicesNotFoundError' || name === 'OverconstrainedError') {
      return 'No microphone found.';
    }
    return 'Microphone error: ' + (err && err.message ? err.message : name || 'unavailable');
  };

  const findTrigger = (field) => {
    const id = field.id;
    if (id) {
      const buttons = document.querySelectorAll('[data-cui-dictate-trigger]');
      for (let i = 0; i < buttons.length; i++) {
        if (buttons[i].getAttribute('data-cui-dictate-trigger') === id) {
          return buttons[i];
        }
      }
    }
    const tpl = document.querySelector('template[data-cui-dictate-button]');
    let btn = tpl && tpl.content.firstElementChild ? tpl.content.firstElementChild.cloneNode(true) : null;
    if (!btn) {
      btn = document.createElement('button');
      btn.type = 'button';
      const label = NS.say('ui.dictate.label', 'Dictate');
      btn.setAttribute('aria-label', label);
      btn.textContent = label;
    }
    if (id) btn.setAttribute('data-cui-dictate-trigger', id);
    field.insertAdjacentElement('afterend', btn);
    if (typeof NS.loadComponentCSS === 'function') {
      const comp = btn.getAttribute('data-cui-comp');
      if (comp) NS.loadComponentCSS(comp);
      btn.querySelectorAll('[data-cui-comp]').forEach((el) => {
        const name = el.getAttribute('data-cui-comp');
        if (name) NS.loadComponentCSS(name);
      });
    }
    return btn;
  };

  const abortCapture = (rec) => {
    if (!rec) return;
    active.delete(rec);
    try {
      if (rec.recorder.state !== 'inactive') rec.recorder.stop();
    } catch (_) {}
    rec.stream.getTracks().forEach((t) => { try { t.stop(); } catch (_) {} });
  };

  const finishCapture = (rec) => new Promise((resolve, reject) => {
    active.delete(rec);
    const stopTracks = () => {
      rec.stream.getTracks().forEach((t) => { try { t.stop(); } catch (_) {} });
    };
    if (rec.recorder.state === 'inactive') {
      stopTracks();
      resolve(new Blob(rec.chunks, { type: rec.mimeType }));
      return;
    }
    rec.recorder.onstop = () => {
      stopTracks();
      resolve(new Blob(rec.chunks, { type: rec.mimeType }));
    };
    rec.recorder.onerror = (ev) => {
      stopTracks();
      reject(ev && ev.error ? ev.error : new Error('audio recording failed'));
    };
    rec.recorder.stop();
  });

  const startCapture = async () => {
    if (!navigator.mediaDevices || typeof navigator.mediaDevices.getUserMedia !== 'function') {
      const err = new Error('Microphone unavailable');
      err.name = 'NotFoundError';
      throw err;
    }
    const stream = await navigator.mediaDevices.getUserMedia({ audio: true });
    const chunks = [];
    const recorder = new MediaRecorder(stream);
    recorder.ondataavailable = (ev) => {
      if (ev.data && ev.data.size > 0) chunks.push(ev.data);
    };
    recorder.start();
    const rec = { stream, recorder, chunks, mimeType: recorder.mimeType || 'audio/webm' };
    active.add(rec);
    return rec;
  };

  const wire = (field) => {
    if (!field || wired.has(field)) return;
    if (field.tagName !== 'INPUT' && field.tagName !== 'TEXTAREA') return;
    const btn = findTrigger(field);
    const state = { btn, rec: null, busy: false };
    wired.set(field, state);
    setState(field, btn, 'idle', false, false);

    btn.addEventListener('click', async () => {
      if (state.busy || field.disabled || field.readOnly) return;
      if (!state.rec) {
        try {
          state.rec = await startCapture();
          setState(field, btn, 'recording', false, true);
          announce('Recording');
        } catch (err) {
          setState(field, btn, 'error', false, false);
          announce(describeMicError(err));
        }
        return;
      }

      const rec = state.rec;
      state.rec = null;
      state.busy = true;
      setState(field, btn, 'transcribing', true, false);
      announce('Transcribing');

      try {
        const blob = await finishCapture(rec);
        const pcm = await decodeTo16kMono(blob);
        const cfg = readConfig();
        const worker = field.getAttribute('data-cui-dictate-worker') || cfg.worker || '';
        if (!worker) {
          throw new Error('no speech worker configured');
        }
        const model = field.getAttribute('data-cui-dictate') || cfg.model || '';
        const language = field.getAttribute('data-cui-dictate-lang') || '';
        await NS.loadModule('compute');
        const res = await NS.compute.task(worker, 'transcribe', {
          audio: pcm.buffer,
          model,
          language,
          config: cfg.config || null,
        }, {
          transfer: [pcm.buffer],
          timeoutMs: 0,
          onProgress: (ev) => {
            if (!field.isConnected || !ev) return;
            if (ev.status === 'download' || ev.status === 'progress' || ev.status === 'initiate') {
              setState(field, btn, 'loading', true, false);
            } else if (ev.status === 'transcribing' || ev.status === 'ready') {
              setState(field, btn, 'transcribing', true, false);
            }
          },
        });
        if (!field.isConnected) return;
        const text = typeof res === 'string' ? res.trim() : (res && typeof res.text === 'string' ? res.text.trim() : '');
        setState(field, btn, 'idle', false, false);
        if (text) {
          insertAtCursor(field, text);
          announce('Dictated: ' + text);
        } else {
          announce('No speech detected.');
        }
      } catch (err) {
        if (!field.isConnected) return;
        setState(field, btn, 'error', false, false);
        announce('Transcription failed: ' + (err && err.message ? err.message : 'model failed to load'));
      } finally {
        state.busy = false;
      }
    });
  };

  const scan = (root) => {
    const scope = root && root.querySelectorAll ? root : document;
    const sel = 'input[data-cui-dictate],textarea[data-cui-dictate]';
    if (scope.matches && scope.matches(sel)) wire(scope);
    scope.querySelectorAll(sel).forEach(wire);
  };

  window.addEventListener('gofastr:navigate', () => {
    for (const rec of Array.from(active)) abortCapture(rec);
  });

  (NS._moduleScanners = NS._moduleScanners || {}).dictate = scan;
  scan(document);
})();
