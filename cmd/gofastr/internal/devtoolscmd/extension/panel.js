// panel.js draws the GoFastr panel from what page.js reports, the requests
// DevTools saw, and the read-only tools of the app's /mcp endpoint. All page
// and server text is written with textContent.
(() => {
  'use strict';
  const PULL_MS = 500, ANSWER_MS = 100, ANSWER_TRIES = 100, MAX_ROWS = 500;
  const inspected = chrome.devtools.inspectedWindow;
  const $ = (id) => document.getElementById(id);

  document.documentElement.dataset.colorScheme = chrome.devtools.panels.themeName === 'dark' ? 'dark' : 'light';

  const evaluate = (code) => new Promise((done) => inspected.eval(code, (value, failed) => done(failed ? undefined : value)));
  const call = (method, ...args) => evaluate(`window.__gofastrDevtools?.${method}(${args.map((a) => JSON.stringify(a)).join(',')})`);

  // === Tables ===========================================================
  // The server-rendered row of each table is its template: a cell's
  // [data-field] slot takes the row value of that name.
  const tables = new Map();
  for (const table of document.querySelectorAll('[data-table]')) {
    const body = table.querySelector('tbody');
    const row = body.rows[0];
    row.remove();
    tables.set(table.dataset.table, { table, body, row, empty: $(table.dataset.table + '-empty'), drawn: '' });
  }

  function badge(tone, label) {
    const node = $('badge-' + tone).cloneNode(true);
    node.removeAttribute('id');
    node.textContent = label;
    return node;
  }

  function fill(slot, value) {
    if (value?.tone) slot.replaceChildren(badge(value.tone, value.label));
    else (slot.firstElementChild || slot).textContent = value ?? '';
  }

  function draw(name, rows) {
    const t = tables.get(name);
    const next = JSON.stringify(rows);
    if (next === t.drawn) return;
    t.drawn = next;
    t.body.replaceChildren(...rows.map((values) => {
      const row = t.row.cloneNode(true);
      if (values.id) row.dataset.element = values.id;
      for (const slot of row.querySelectorAll('[data-field]')) fill(slot, values[slot.dataset.field]);
      return row;
    }));
    t.table.hidden = !rows.length;
    t.empty.hidden = !!rows.length;
  }

  // === Views ============================================================
  const views = [...document.querySelectorAll('[data-view]')];
  const links = [...document.querySelectorAll('nav a[href^="#"]')];
  let shown = '';

  function show() {
    const view = views.find((v) => '#' + v.dataset.view === location.hash) || views[0];
    shown = view.dataset.view;
    for (const v of views) v.hidden = v !== view;
    for (const a of links) {
      if (a.hash === '#' + shown) a.setAttribute('aria-current', 'page');
      else a.removeAttribute('aria-current');
    }
    scrollTo(0, 0);
    if (shown === 'server') askServer();
  }
  window.addEventListener('hashchange', show);

  // === Page, signals and events =========================================
  const TONES = { island: 'info', poll: 'warning', widget: 'success', component: 'neutral' };
  const clock = (at) => new Date(at).toLocaleTimeString([], { hour12: false }) + '.' + String(at % 1000 | 0).padStart(3, '0');
  let events = [], loaded = 0, path = '';

  function say(id, value) {
    $(id).textContent = value;
  }

  function addEvents(state) {
    if (state.loaded !== loaded) {
      loaded = state.loaded;
      events.unshift({ time: clock(loaded), kind: 'page load', detail: state.path });
    }
    if (state.dropped) events.unshift({ time: clock(Date.now()), kind: 'dropped', detail: state.dropped + ' events came too fast to keep' });
    for (const e of state.events) events.unshift({ time: clock(e.at), kind: e.kind, detail: e.detail });
    events.length = Math.min(events.length, MAX_ROWS);
  }

  function report(state) {
    $('absent').hidden = true;
    $('present').hidden = false;
    say('page-path', state.path);
    say('page-stream', state.stream);
    say('page-dev', state.dev ? 'gofastr dev, reloads on save' : 'no live reload');
    say('page-modules', state.modules.join(', ') || 'none');
    draw('regions', state.regions.map((r) => ({ ...r, kind: { tone: TONES[r.kind], label: r.kind } })));
    draw('signals', state.signals.map((s) => ({
      ...s, bound: String(s.bound), trust: s.untrusted ? { tone: 'warning', label: 'untrusted' } : '',
    })));
    addEvents(state);
    draw('events', events);
    const moved = state.path !== path;
    path = state.path;
    if (moved && shown === 'server') askServer();
  }

  async function pull() {
    try {
      let state = await call('pull');
      if (!state) {
        await evaluate(`(${recordPage})()`);
        state = await call('pull');
      }
      if (state) report(state);
      else {
        $('absent').hidden = false;
        $('present').hidden = true;
      }
    } finally {
      setTimeout(pull, PULL_MS);
    }
  }

  // === Elements =========================================================
  const elementOf = (target) => Number(target.closest?.('[data-element]')?.dataset.element) || 0;
  let lit = 0;
  function light(id) {
    if (id === lit) return;
    lit = id;
    if (id) call('highlight', id);
    else call('unhighlight');
  }
  document.addEventListener('pointerover', (e) => light(elementOf(e.target)));
  document.addEventListener('focusin', (e) => light(elementOf(e.target)));
  document.documentElement.addEventListener('pointerleave', () => light(0));

  // === Requests =========================================================
  const KINDS = [
    ['X-Gofastr-Prefetch', 'prefetch'], ['X-Gofastr-Intercept', 'pane'], ['X-Gofastr-Part', 'part'],
    ['X-Gofastr-Navigate', 'navigation'], ['X-Gofastr-Poll', 'poll'], ['X-Gofastr-Widget-Discovery', 'widget'],
  ];
  const header = (list, name) => list.find((h) => h.name.toLowerCase() === name.toLowerCase())?.value;

  function calledBy(stack, script) {
    for (; stack; stack = stack.parent) {
      if (stack.callFrames?.some((f) => script.test(f.url))) return true;
    }
    return false;
  }

  function kindOf(entry) {
    if (entry._resourceType === 'document') return 'page load';
    if (entry._resourceType !== 'fetch' && entry._resourceType !== 'xhr') return '';
    if (header(entry.request.headers, 'X-Gofastr-Devtools')) return '';
    const known = KINDS.find(([name]) => header(entry.request.headers, name));
    if (known) return known[1];
    const stack = entry._initiator?.stack;
    if (calledBy(stack, /\/__livereload\.js/)) return 'live reload';
    if (/\/__gofastr\/[^?]*\.css(\?|$)/.test(entry.request.url)) return 'style';
    return calledBy(stack, /\/__gofastr\/runtime[./]/) ? 'rpc' : 'fetch';
  }

  function statusTone(status) {
    if (status >= 500 || !status) return 'danger';
    return status >= 400 ? 'warning' : 'success';
  }

  let requests = [];
  function addRequest(entry) {
    const kind = kindOf(entry);
    if (!kind) return;
    const { request, response } = entry;
    const url = new URL(request.url);
    const asked = response.headers.filter((h) => /^x-gofastr-/i.test(h.name)).map((h) => h.name.slice(10).toLowerCase() + ': ' + h.value);
    requests.unshift({
      time: clock(Date.parse(entry.startedDateTime)),
      kind,
      call: request.method + ' ' + url.pathname + url.search,
      status: { tone: statusTone(response.status), label: String(response.status || 'failed') },
      took: Math.round(entry.time) + ' ms',
      asked: asked.join(' · '),
    });
    requests.length = Math.min(requests.length, MAX_ROWS);
    draw('requests', requests);
  }
  chrome.devtools.network.getHAR((log) => {
    for (const entry of log.entries) addRequest(entry);
    chrome.devtools.network.onRequestFinished.addListener(addRequest);
  });

  // === Server ===========================================================
  let asks = 0;
  const pause = (ms) => new Promise((done) => setTimeout(done, ms));

  async function ask(tool, args) {
    const id = ++asks;
    await call('ask', id, tool, args);
    for (let i = 0; i < ANSWER_TRIES; i++) {
      const got = await call('answer', id);
      if (got) {
        if (got.error || got.failed) return null;
        try { return JSON.parse(got.text); } catch { return null; }
      }
      await pause(ANSWER_MS);
    }
    return null;
  }

  const LEVELS = { ERROR: 'danger', WARN: 'warning', INFO: 'info' };
  const logLine = (e) => [e.msg, e.method, e.path, e.status, e.error].filter(Boolean).join(' ');

  let round = 0;
  async function askServer() {
    const mine = ++round;
    const [route, pages, logs, dev] = await Promise.all([
      ask('app_find_route', { path: path.split('?')[0] }), ask('app_pages', {}), ask('log_recent', {}), ask('dev_status', {}),
    ]);
    if (mine !== round) return;
    const answered = !!(route || pages);
    $('server-absent').hidden = answered;
    $('server-present').hidden = !answered;
    say('server-screen', route?.type || route?.handler || 'no page answers this path');
    say('server-source', route?.source || '—');
    say('server-build', dev ? dev.phase + ', build ' + dev.build : 'not under gofastr dev');
    draw('pages', (pages?.pages || []).map((p) => ({ path: p.path, type: p.type, source: p.source, policies: p.policies ? String(p.policies) : '' })));
    draw('logs', (logs?.entries || []).toReversed().map((e) => ({
      time: clock(Date.parse(e.time)), level: { tone: LEVELS[e.level] || 'neutral', label: String(e.level) }, line: logLine(e),
    })));
  }

  // === Buttons ==========================================================
  const PRESSES = {
    'clear-requests': () => draw('requests', requests = []),
    'clear-events': () => draw('events', events = []),
    'ask-server': askServer,
  };
  document.addEventListener('click', (e) => {
    const button = e.target.closest('button');
    if (!button) return;
    const id = elementOf(button);
    if (id) evaluate(`inspect(window.__gofastrDevtools?.element(${id}))`);
    else PRESSES[button.id]?.();
  });

  show();
  pull();
})();
