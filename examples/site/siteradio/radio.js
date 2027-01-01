// site-radio: GoFastr FM singleton audio controller (persists across SPA swaps).
(function () {
  'use strict';
  const NAME = 'site-radio', KEY = 'gofastr:radio:v1';
  const NS = (window.__gofastr = window.__gofastr || {});
  if (NS.loadedModules && Object.prototype.hasOwnProperty.call(NS.loadedModules, NAME)) return;
  NS.loadedModules = NS.loadedModules || {};
  NS.loadedModules[NAME] = true;

  let cfg = null, audio = null, view = null, openSeq = 0;
  const st = { open: false, mode: 'bar', queue: false, idx: 0, playing: false, vol: 0.8, muted: false };

  function loadPrefs() {
    try {
      const p = JSON.parse(localStorage.getItem(KEY) || 'null');
      if (!p) return;
      if (p.mode === 'bar' || p.mode === 'pill') st.mode = p.mode;
      if (typeof p.volume === 'number' && p.volume >= 0 && p.volume <= 1) st.vol = p.volume;
      if (typeof p.muted === 'boolean') st.muted = p.muted;
      if (p.trackId && cfg) {
        const i = cfg.tracks.findIndex((t) => t.id === p.trackId);
        if (i >= 0) st.idx = i;
      }
    } catch (_) {}
  }

  function savePrefs() {
    try {
      const tr = cfg && cfg.tracks[st.idx];
      localStorage.setItem(KEY, JSON.stringify({
        mode: st.mode, volume: st.vol, muted: st.muted, trackId: tr ? tr.id : ''
      }));
    } catch (_) {}
  }

  function loadConfig() {
    if (cfg) return Promise.resolve(cfg);
    const tpl = document.querySelector('template[data-site-radio-src]');
    const srcEl = tpl && tpl.content && tpl.content.querySelector('source[src]');
    const url = new URL((srcEl && srcEl.getAttribute('src')) || '/radio/manifest.json', location.href).href;
    return fetch(url).then((res) => (res.ok ? res.json() : null)).then((d) => {
      if (!d || !Array.isArray(d.tracks) || !d.tracks.length) return null;
      cfg = {
        station: d.station || 'GoFastr FM',
        scope: d.scope || 'docsite-radio',
        icons: d.icons || {},
        tracks: d.tracks.map((t, i) => ({
          id: t.id || String(i), title: t.title || 'Untitled',
          vibe: t.vibe || '', duration: t.duration || '0:00', src: new URL(t.src, url).href
        }))
      };
      loadPrefs();
      return cfg;
    }).catch(() => null);
  }

  function waitCSS(scope) {
    if (typeof NS.loadComponentCSS === 'function') NS.loadComponentCSS(scope);
    const link = document.querySelector('link[data-cui-style="' + CSS.escape(scope) + '"]');
    if (!link || link.sheet) return Promise.resolve();
    return new Promise((done) => {
      link.addEventListener('load', done, { once: true });
      link.addEventListener('error', done, { once: true });
      setTimeout(done, 2500);
    });
  }

  function syncTriggers() {
    document.querySelectorAll('[data-site-radio]').forEach((b) => {
      b.setAttribute('aria-pressed', st.open ? 'true' : 'false');
    });
  }

  function syncProgress() {
    if (!view || !cfg) return;
    const cur = audio && isFinite(audio.currentTime) ? audio.currentTime : 0;
    const dur = audio && isFinite(audio.duration) && audio.duration > 0 ? audio.duration : 0;
    view.progress(cur, dur, cfg.tracks[st.idx].duration);
  }

  function sync() {
    syncTriggers();
    if (view && cfg) view.sync(st);
    if ('mediaSession' in navigator && cfg) {
      const tr = cfg.tracks[st.idx];
      try {
        navigator.mediaSession.metadata = new MediaMetadata({ title: tr.title, artist: cfg.station, album: tr.vibe });
        navigator.mediaSession.playbackState = st.playing ? 'playing' : 'paused';
        navigator.mediaSession.setActionHandler('play', playNow);
        navigator.mediaSession.setActionHandler('pause', () => audio && audio.pause());
        navigator.mediaSession.setActionHandler('previoustrack', () => pick(st.idx - 1, true));
        navigator.mediaSession.setActionHandler('nexttrack', () => pick(st.idx + 1, true));
      } catch (_) {}
    }
  }

  function ensureAudio() {
    if (audio) return audio;
    audio = new Audio();
    audio.preload = 'none';
    audio.volume = st.vol;
    audio.muted = st.muted;
    audio.addEventListener('play', () => { st.playing = true; sync(); });
    audio.addEventListener('pause', () => { st.playing = false; sync(); });
    audio.addEventListener('ended', () => pick(st.idx + 1, true));
    audio.addEventListener('timeupdate', syncProgress);
    audio.addEventListener('loadedmetadata', syncProgress);
    audio.addEventListener('volumechange', () => {
      st.vol = audio.volume; st.muted = audio.muted; savePrefs(); sync();
    });
    return audio;
  }

  function playNow() {
    const a = ensureAudio();
    if (!a.src && cfg) a.src = cfg.tracks[st.idx].src;
    const p = a.play();
    if (p && p.catch) p.catch(() => { st.playing = false; sync(); });
  }

  function pick(n, auto) {
    if (!cfg) return;
    st.idx = ((n % cfg.tracks.length) + cfg.tracks.length) % cfg.tracks.length;
    const tr = cfg.tracks[st.idx], a = ensureAudio();
    if (a.src !== tr.src) { a.src = tr.src; a.currentTime = 0; }
    savePrefs(); sync(); syncProgress();
    if (auto) playNow();
  }

  function closeRadio() {
    openSeq++;
    st.open = false; st.queue = false;
    if (audio) audio.pause();
    sync();
  }

  const ctrl = {
    pick,
    step: (d) => pick(st.idx + d, true),
    togglePlay: () => { const a = ensureAudio(); a.paused ? playNow() : a.pause(); },
    toggleMute: () => { const a = ensureAudio(); a.muted = !a.muted; if (!a.muted && !a.volume) a.volume = 0.7; },
    setVolume: (v) => { const a = ensureAudio(); a.volume = v; a.muted = v === 0; },
    seek: (frac) => { if (audio && isFinite(audio.duration) && audio.duration > 0) audio.currentTime = frac * audio.duration; },
    toggleQueue: () => { st.queue = !st.queue; sync(); },
    closeQueue: () => { if (!st.queue) return false; st.queue = false; sync(); return true; },
    setMode: (m) => { st.mode = m; if (m === 'pill') st.queue = false; savePrefs(); sync(); },
    close: closeRadio
  };

  function openRadio() {
    const seq = ++openSeq;
    st.open = true;
    syncTriggers();
    loadConfig().then((c) => {
      if (seq !== openSeq || !st.open) return;
      if (!c) { st.open = false; syncTriggers(); return; }
      return waitCSS(c.scope).then(() => {
        if (seq !== openSeq || !st.open) return;
        if (!view && typeof NS._radioUI === 'function') view = NS._radioUI(c, ctrl);
        pick(st.idx, true);
      });
    });
  }

  function wire(btn) {
    if (btn.getAttribute('data-site-radio-wired')) return;
    btn.setAttribute('data-site-radio-wired', '1');
    btn.addEventListener('click', () => (st.open ? closeRadio() : openRadio()));
  }

  function scan(root) {
    const scope = root && root.querySelectorAll ? root : document;
    if (scope.matches && scope.matches('[data-site-radio]')) wire(scope);
    scope.querySelectorAll('[data-site-radio]').forEach(wire);
    syncTriggers();
  }

  scan(document);
  NS._moduleScanners = NS._moduleScanners || {};
  NS._moduleScanners[NAME] = scan;
})();
