// GoFastr dictate audio capture, live AnalyserNode RMS metering, and 16 kHz mono decoding helper.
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

  const stopMeter = (rec) => {
    const m = rec && rec.meter;
    if (!m) return;
    rec.meter = null;
    m.stopped = true;
    if (m.raf) { cancelAnimationFrame(m.raf); m.raf = 0; }
    try { m.src.disconnect(); } catch (_) {}
    try { Promise.resolve(m.ac.close()).catch(() => {}); } catch (_) {}
  };

  const startMeter = (stream, onLevel) => {
    const Ctx = window.AudioContext || window.webkitAudioContext;
    if (typeof onLevel !== 'function' || !Ctx || typeof requestAnimationFrame !== 'function') return null;
    let ac = null, src = null;
    try {
      ac = new Ctx();
      if (ac.state === 'suspended' && typeof ac.resume === 'function') {
        try { Promise.resolve(ac.resume()).catch(() => {}); } catch (_) {}
      }
      src = ac.createMediaStreamSource(stream);
      const an = ac.createAnalyser();
      an.fftSize = 256;
      an.smoothingTimeConstant = 0.55;
      src.connect(an);
      const buf = new Uint8Array(an.fftSize);
      const m = { ac, src, raf: 0, stopped: false };
      const tick = () => {
        m.raf = 0;
        if (m.stopped) return;
        an.getByteTimeDomainData(buf);
        let sum = 0;
        for (let i = 0; i < buf.length; i++) {
          const v = (buf[i] - 128) / 128;
          sum += v * v;
        }
        onLevel(Math.min(1, Math.sqrt(sum / buf.length) * 4.5));
        if (!m.stopped) m.raf = requestAnimationFrame(tick);
      };
      m.raf = requestAnimationFrame(tick);
      return m;
    } catch (_) {
      try { if (src) src.disconnect(); } catch (_) {}
      try { if (ac) Promise.resolve(ac.close()).catch(() => {}); } catch (_) {}
      return null;
    }
  };

  const stop = (rec) => {
    if (!rec) return;
    stopMeter(rec);
    try {
      rec.recorder.onerror = null;
      if (rec.recorder.state !== 'inactive') rec.recorder.stop();
    } catch (_) {}
    stopStream(rec.stream);
  };

  const start = async (isStale, onAbort, onLevel) => {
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
      const meter = startMeter(stream, onLevel);
      return { stream, recorder, chunks, meter };
    } catch (err) {
      stopStream(stream);
      throw err;
    }
  };

  const finish = (rec) => new Promise((resolve, reject) => {
    stopMeter(rec);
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

  NS._dictateAudio = { start, finish, stop, decode16k, micErr };
})();
