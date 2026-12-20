// GoFastr dictate audio capture and 16 kHz mono decoding helper.
(() => {
  'use strict';
  const NS = window.__gofastr = window.__gofastr || {};
  if (NS.loadedModules && NS.loadedModules['dictate-audio']) return;
  (NS.loadedModules = NS.loadedModules || {})['dictate-audio'] = true;

  const stopStream = (stream) => {
    if (!stream) return;
    stream.getTracks().forEach((track) => {
      try { track.onended = null; track.stop(); } catch (_) {}
    });
  };

  const stop = (rec) => {
    if (!rec) return;
    try {
      rec.recorder.onerror = null;
      if (rec.recorder.state !== 'inactive') rec.recorder.stop();
    } catch (_) {}
    stopStream(rec.stream);
  };

  const start = async (isStale, onAbort) => {
    if (!navigator.mediaDevices || typeof navigator.mediaDevices.getUserMedia !== 'function') {
      const err = new Error('Microphone unavailable');
      err.name = 'NotFoundError';
      throw err;
    }
    const stream = await navigator.mediaDevices.getUserMedia({ audio: true });
    if (isStale()) { stopStream(stream); return null; }
    try {
      const chunks = [];
      const recorder = new MediaRecorder(stream);
      recorder.ondataavailable = (ev) => { if (ev.data && ev.data.size > 0) chunks.push(ev.data); };
      recorder.onerror = (ev) => onAbort((ev && ev.error) || new Error('audio recording failed'));
      stream.getTracks().forEach((track) => {
        track.onended = () => onAbort(new Error('microphone disconnected'));
      });
      recorder.start();
      return { stream, recorder, chunks };
    } catch (err) {
      stopStream(stream);
      throw err;
    }
  };

  const finish = (rec) => new Promise((resolve, reject) => {
    const cleanup = () => stopStream(rec.stream);
    const makeBlob = () => new Blob(rec.chunks, {
      type: (rec.chunks[0] && rec.chunks[0].type) || rec.recorder.mimeType || '',
    });
    if (rec.recorder.state === 'inactive') { cleanup(); resolve(makeBlob()); return; }
    rec.recorder.onstop = () => { cleanup(); resolve(makeBlob()); };
    rec.recorder.onerror = (ev) => { cleanup(); reject((ev && ev.error) || new Error('audio recording failed')); };
    try { rec.recorder.stop(); } catch (err) { cleanup(); reject(err); }
  });

  const decode16k = async (blob) => {
    const raw = await blob.arrayBuffer();
    if (!raw || !raw.byteLength) return new Float32Array(0);
    const Ctx = window.AudioContext || window.webkitAudioContext;
    const Off = window.OfflineAudioContext || window.webkitOfflineAudioContext;
    if (!Ctx || !Off) throw new Error('Web Audio unavailable');
    const ac = new Ctx();
    try {
      const buf = await ac.decodeAudioData(raw);
      if (!buf.length) return new Float32Array(0);
      const off = new Off(1, Math.max(1, Math.ceil(buf.duration * 16000)), 16000);
      const src = off.createBufferSource();
      src.buffer = buf;
      src.connect(off.destination);
      src.start(0);
      const rendered = await off.startRendering();
      return new Float32Array(rendered.getChannelData(0));
    } finally {
      try { await ac.close(); } catch (_) {}
    }
  };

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

  NS._dictateAudio = { start, finish, stop, decode16k, insertText, announce, clearStatus };
})();
