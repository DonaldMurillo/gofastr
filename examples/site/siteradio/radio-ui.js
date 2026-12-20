// site-radio-ui: DOM surface for the GoFastr FM Mini-Bar, Corner Pill, and Queue Drawer.
(function () {
  'use strict';
  const NAME = 'site-radio-ui', SVG = 'http://www.w3.org/2000/svg';
  const NS = (window.__gofastr = window.__gofastr || {});
  if (NS.loadedModules && Object.prototype.hasOwnProperty.call(NS.loadedModules, NAME)) return;
  NS.loadedModules = NS.loadedModules || {};
  NS.loadedModules[NAME] = true;

  const h = (tag, attrs, kids) => {
    const el = document.createElement(tag);
    if (attrs) for (const k in attrs) {
      if (k === 'cls') el.className = attrs[k];
      else if (k === 'text') el.textContent = attrs[k];
      else if (k === 'on') for (const ev in attrs[k]) el.addEventListener(ev, attrs[k][ev]);
      else el.setAttribute(k, attrs[k]);
    }
    if (kids) kids.forEach((n) => n && el.appendChild(n));
    return el;
  };
  const eq = () => h('span', { cls: 'eq', 'aria-hidden': 'true' }, [h('span'), h('span'), h('span')]);
  const fmt = (s) => (!isFinite(s) || s < 0 ? '0:00' : Math.floor(s / 60) + ':' + String(Math.floor(s) % 60).padStart(2, '0'));

  function buildIconMap(shapesByKey) {
    const out = Object.create(null);
    for (const k in (shapesByKey || {})) {
      const svg = document.createElementNS(SVG, 'svg');
      [['width', '16'], ['height', '16'], ['viewBox', '0 0 24 24'], ['fill', 'none'], ['stroke', 'currentColor'],
        ['stroke-width', '2'], ['stroke-linecap', 'round'], ['stroke-linejoin', 'round'], ['aria-hidden', 'true']
      ].forEach((p) => svg.setAttribute(p[0], p[1]));
      (shapesByKey[k] || []).forEach((s) => {
        if (!s || !s.t) return;
        const node = document.createElementNS(SVG, s.t);
        for (const a in (s.a || {})) node.setAttribute(a, s.a[a]);
        svg.appendChild(node);
      });
      out[k] = svg;
    }
    return out;
  }

  NS._radioUI = function (cfg, ctrl) {
    const icons = buildIconMap(cfg.icons);
    const ic = (k) => (icons[k] ? icons[k].cloneNode(true) : document.createTextNode(''));
    const btn = (cls, label, key, act, fn, extra) => h('button', Object.assign(
      { type: 'button', cls, 'aria-label': label, on: { click: fn } },
      act ? { 'data-radio-action': act } : null, extra
    ), key ? [ic(key)] : null);

    let dragging = false;
    const mute = btn('ctrl', 'Mute radio', 'vol', null, ctrl.toggleMute);
    const vol = h('input', {
      type: 'range', cls: 'vol-range', min: '0', max: '100', value: '80', 'aria-label': 'Radio volume',
      on: { input: () => ctrl.setVolume(Number(vol.value) / 100) }
    });
    const rows = cfg.tracks.map((tr, i) => {
      const num = h('span', { cls: 'track-num', text: String(i + 1) });
      const b = h('button', {
        type: 'button', cls: 'track', 'data-radio-track': tr.id,
        on: { click: () => ctrl.pick(i, true) }
      }, [
        num,
        h('span', { cls: 'track-copy' }, [
          h('span', { cls: 'track-name', text: tr.title }),
          h('span', { cls: 'track-vibe', text: tr.vibe })
        ]),
        h('span', { cls: 'track-dur', text: tr.duration })
      ]);
      return { b, num };
    });

    const drawer = h('div', { cls: 'drawer' }, [
      h('div', { cls: 'drawer-head' }, [
        h('span', { cls: 'drawer-title' }, [ic('radio'), document.createTextNode(cfg.station)]),
        h('span', { cls: 'drawer-sub', text: cfg.tracks.length + ' tracks · persists across pages' })
      ]),
      h('div', { cls: 'drawer-vol' }, [btn('ctrl', 'Previous track', 'prev', null, () => ctrl.step(-1)), mute, vol]),
      h('div', { cls: 'tracklist' }, rows.map((x) => x.b))
    ]);

    const bPlay = btn('play', 'Play radio', 'play', 'toggle', ctrl.togglePlay);
    const bTitle = h('span', { cls: 'title' });
    const time = h('span', { cls: 'time', text: '0:00 / 0:00' });
    const scrub = h('input', {
      type: 'range', cls: 'scrub', min: '0', max: '1000', value: '0', 'aria-label': 'Seek track position',
      on: {
        pointerdown: () => { dragging = true; },
        pointerup: () => { dragging = false; },
        change: () => { dragging = false; },
        input: () => ctrl.seek(Number(scrub.value) / 1000)
      }
    });
    const qBtn = btn('ctrl', 'Toggle track queue', 'list', 'queue', ctrl.toggleQueue, { 'aria-expanded': 'false' });
    const bar = h('div', { cls: 'bar' }, [
      bPlay,
      h('div', { cls: 'info' }, [
        h('div', { cls: 'meta' }, [eq(), bTitle, h('span', { cls: 'station', text: cfg.station }), time]),
        scrub
      ]),
      btn('ctrl', 'Next track', 'next', 'next', () => ctrl.step(1)),
      qBtn,
      btn('ctrl', 'Minimize to corner pill', 'min', 'minimize', () => ctrl.setMode('pill')),
      btn('ctrl', 'Close radio', 'close', 'close', ctrl.close)
    ]);

    const pPlay = btn('play', 'Play radio', 'play', 'toggle-pill', ctrl.togglePlay);
    const pTitle = h('span', { cls: 'title' });
    const pSub = h('span', { cls: 'pill-sub' });
    const pill = h('div', { cls: 'pill' }, [
      pPlay,
      h('button', {
        type: 'button', cls: 'pill-expand', 'data-radio-action': 'expand', 'aria-label': 'Expand radio mini-bar',
        on: { click: () => ctrl.setMode('bar') }
      }, [eq(), h('span', { cls: 'pill-copy' }, [pTitle, pSub]), ic('max')])
    ]);

    const root = h('aside', {
      'data-cui-scope': cfg.scope,
      'data-site-radio-player': '',
      role: 'region',
      'aria-label': cfg.station + ' player',
      on: {
        keydown: (e) => {
          if (e.isComposing || e.keyCode === 229) return;
          if (e.key === 'Escape' && ctrl.closeQueue()) qBtn.focus();
        }
      }
    }, [drawer, bar, pill]);
    root.hidden = true;
    document.body.appendChild(root);

    return {
      sync(st) {
        const tr = cfg.tracks[st.idx];
        root.hidden = !st.open;
        root.setAttribute('data-mode', st.mode);
        root.setAttribute('data-playing', String(st.playing));
        root.setAttribute('data-queue', st.queue ? 'open' : 'closed');
        bTitle.textContent = pTitle.textContent = tr.title;
        [bPlay, pPlay].forEach((b) => {
          b.replaceChildren(ic(st.playing ? 'pause' : 'play'));
          b.setAttribute('aria-label', st.playing ? 'Pause radio' : 'Play radio');
        });
        qBtn.setAttribute('aria-expanded', String(st.queue));
        rows.forEach((row, i) => {
          row.b.setAttribute('aria-current', String(i === st.idx));
          row.num.replaceChildren(i === st.idx ? eq() : document.createTextNode(String(i + 1)));
        });
        const off = st.muted || st.vol === 0;
        mute.replaceChildren(ic(off ? 'mute' : 'vol'));
        mute.setAttribute('aria-label', off ? 'Unmute radio' : 'Mute radio');
        mute.setAttribute('aria-pressed', String(off));
        vol.value = String(Math.round((st.muted ? 0 : st.vol) * 100));
      },
      progress(cur, dur, fallback) {
        if (!dragging) scrub.value = dur > 0 ? String(Math.round((cur / dur) * 1000)) : '0';
        time.textContent = fmt(cur) + ' / ' + (dur > 0 ? fmt(dur) : fallback);
        pSub.textContent = cfg.station + ' · ' + fmt(cur);
      }
    };
  };
})();
