// panel.js draws the GoFastr panel from what page.js reports, the requests
// DevTools saw, and the read-only tools of the app's /mcp endpoint. All page
// and server text is written with textContent.
(() => {
  'use strict';
  const PULL_MS = 500, HIDDEN_PULL_MS = 5000, ANSWER_MS = 100, ANSWER_TRIES = 100, MAX_ROWS = 500;
  const LOG_MS = 1000, LOG_RETRY_MS = 3000, LOG_OVERLAP_MS = 2000;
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
    tables.set(table.dataset.table, { table, body, row, empty: $(table.dataset.table + '-empty'), rows: [] });
  }

  function badge(tone, label) {
    const node = $('badge-' + tone).cloneNode(true);
    node.removeAttribute('id');
    node.dataset.badge = '';
    node.textContent = label;
    return node;
  }

  function fill(slot, value) {
    if (value?.tone) slot.replaceChildren(badge(value.tone, value.label));
    else (slot.querySelector(':scope > :not([data-badge])') || slot).textContent = value ?? '';
  }

  // draw keeps the row elements that stay, so a selection, the focus and the
  // reader's place outlast a new line. A row is known by its id, its key or
  // else its whole content.
  function draw(name, rows) {
    const t = tables.get(name), kept = new Map();
    for (const r of t.rows) {
      if (kept.has(r.key)) kept.get(r.key).push(r);
      else kept.set(r.key, [r]);
    }
    t.rows = rows.map((values) => {
      const content = JSON.stringify(values), key = values.id || values.key || content;
      const r = kept.get(key)?.shift() || { key, node: t.row.cloneNode(true) };
      if (r.content !== content) {
        r.content = content;
        if (values.id) r.node.dataset.element = values.id;
        const button = r.node.querySelector('button');
        button?.setAttribute('aria-label', button.textContent + ' ' + values.name);
        for (const slot of r.node.querySelectorAll('[data-field]')) fill(slot, values[slot.dataset.field]);
      }
      return r;
    });
    for (const gone of kept.values()) for (const r of gone) r.node.remove();
    let at = t.body.firstElementChild;
    for (const { node } of t.rows) {
      if (node === at) at = at.nextElementSibling;
      else t.body.insertBefore(node, at);
    }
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
    if (shown === 'logs') followLogs();
  }
  window.addEventListener('hashchange', show);

  // === Page, signals and events =========================================
  const TONES = { island: 'info', poll: 'warning', widget: 'success', component: 'neutral' };
  const clock = (at) => new Date(at).toLocaleTimeString([], { hour12: false }) + '.' + String(at % 1000 | 0).padStart(3, '0');
  let events = [], loaded = 0, path = '', origin = '', served = '', live = false;

  const count = (n, one, many = one + 's') => n + ' ' + (n === 1 ? one : many);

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
      ...s, key: s.name, bound: count(s.bound, 'element'), trust: s.untrusted ? { tone: 'warning', label: 'untrusted' } : '',
    })));
    addEvents(state);
    draw('events', events);
    if (state.origin !== origin) {
      origin = state.origin;
      drawRequests();
      forgetLogs();
      forgetServer();
    }
    live = state.dev;
    // A reload, a hot swap and another app at the same path change what the
    // server answers too.
    const now = JSON.stringify([state.origin, state.loaded, state.build]);
    const renewed = now !== served, moved = state.path !== path;
    served = now;
    path = state.path;
    if ((renewed || moved) && shown === 'server') askServer();
    if (renewed && shown === 'logs') followLogs();
  }

  let next = 0;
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
      clearTimeout(next);
      next = setTimeout(pull, hidden ? HIDDEN_PULL_MS : PULL_MS);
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
  document.addEventListener('focusout', () => light(0));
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
      method: request.method,
      url,
      status: { tone: statusTone(response.status), label: String(response.status || 'failed') },
      took: Math.round(entry.time) + ' ms',
      asked: asked.join(' · '),
    });
    requests.length = Math.min(requests.length, MAX_ROWS);
  }
  function drawRequests() {
    draw('requests', requests.map(({ url, method, ...row }) => (
      { ...row, call: method + ' ' + (url.origin === origin ? '' : url.origin) + url.pathname + url.search })));
  }
  chrome.devtools.network.getHAR((log) => {
    log.entries.forEach(addRequest);
    drawRequests();
    chrome.devtools.network.onRequestFinished.addListener((entry) => {
      addRequest(entry);
      drawRequests();
    });
  });

  // === Server ===========================================================
  // Another copy of the extension on this page must not get this one's answers.
  let asks = Math.floor(Math.random() * 2 ** 40);
  const pause = (ms) => new Promise((done) => setTimeout(done, ms));

  // ask resolves to the tool's answer, null when the server refuses it, and
  // undefined when no server answers.
  async function ask(tool, args) {
    const id = ++asks;
    await call('ask', id, tool, args);
    for (let i = 0; i < ANSWER_TRIES; i++) {
      const got = await call('answer', id);
      if (got) {
        if (got.lost) return undefined;
        if (got.refused) return null;
        try { return JSON.parse(got.text); } catch { return null; }
      }
      await pause(ANSWER_MS);
    }
    return undefined;
  }

  let round = 0;
  function forgetServer() {
    round++;
    $('server-absent').hidden = $('server-present').hidden = true;
  }

  async function askServer() {
    const mine = ++round;
    const [route, pages, dev] = await Promise.all([
      ask('app_find_route', { path: path.split('?')[0] }), ask('app_pages', {}), ask('dev_status', {}),
    ]);
    if (mine !== round) return;
    const answered = !!(route || pages);
    $('server-absent').hidden = answered;
    $('server-present').hidden = !answered;
    say('server-screen', route?.type || route?.handler || 'no page answers this path');
    say('server-source', route?.source || '—');
    say('server-build', dev ? dev.phase + ', build ' + dev.build : 'not under gofastr dev');
    draw('pages', (pages?.pages || []).map((p) => ({
      key: p.path, path: p.path, type: p.type, source: p.source, policies: p.policies ? count(p.policies, 'policy', 'policies') : '',
    })));
  }

  // === Logs =============================================================
  const LEVELS = { ERROR: 'danger', WARN: 'warning', INFO: 'info' };
  let lines = [], newest = 0, last = new Set(), turn = 0, hidden = false;

  function forgetLogs() {
    lines = [];
    newest = 0;
    last = new Set();
    draw('logs', lines);
  }

  function logValue(value) {
    if (typeof value === 'string' && /^[^\s"=]+$/.test(value)) return value;
    return JSON.stringify(value);
  }

  function logLine({ time, level, msg, stack, ...rest }) {
    if (msg === 'http.access') return [msg, rest.method, rest.path, rest.status, rest.dur_ms + ' ms'].join(' ');
    return [msg, ...Object.entries(rest).map(([key, value]) => key + '=' + logValue(value))].join(' ');
  }

  // Lines can reach the log a little out of order, so each question goes
  // back over the last moments and the lines of the last answer are skipped.
  function addLogs(entries) {
    const answer = new Set();
    for (const e of entries) {
      const key = JSON.stringify(e);
      answer.add(key);
      if (last.has(key)) continue;
      // An older server gives a line's own time attribute in place of the
      // log's, and one that is no date or lies ahead must not hide what follows.
      const at = Date.parse(e.time) || 0;
      newest = Math.max(newest, Math.min(at, Date.now()));
      lines.unshift({ time: at ? clock(at) : String(e.time), level: { tone: LEVELS[e.level] || 'neutral', label: String(e.level) }, line: logLine(e) });
    }
    last = answer;
    lines.length = Math.min(lines.length, MAX_ROWS);
    draw('logs', lines);
  }

  function showLogState(answer) {
    const waiting = answer === undefined && live;
    $('logs-absent').hidden = !!answer || waiting;
    $('logs-present').hidden = !answer && !waiting;
    if (waiting) fill($('logs-state'), { tone: 'warning', label: 'waiting for the server' });
    else if (!answer) $('logs-state').replaceChildren();
    else fill($('logs-state'), live ? { tone: 'success', label: 'live' } : { tone: 'neutral', label: 'not live' });
  }

  // followLogs asks once, and under gofastr dev goes on asking while the
  // Logs tab is in view.
  async function followLogs() {
    const mine = ++turn;
    while (mine === turn && shown === 'logs' && !hidden) {
      const since = newest ? { since_ts: new Date(newest - LOG_OVERLAP_MS).toISOString() } : {};
      const answer = await ask('log_filter', { limit: MAX_ROWS, ...since });
      if (mine !== turn) return;
      if (answer) addLogs(answer.entries);
      showLogState(answer);
      if (!live || answer === null) return;
      await pause(answer ? LOG_MS : LOG_RETRY_MS);
    }
  }
  window.addEventListener('panelhidden', () => {
    hidden = true;
    light(0);
  });
  window.addEventListener('panelshown', () => {
    hidden = false;
    pull();
    if (shown === 'logs') followLogs();
  });

  // === Buttons ==========================================================
  const PRESSES = {
    'clear-requests': () => draw('requests', requests = []),
    'clear-events': () => draw('events', events = []),
    'clear-logs': () => draw('logs', lines = []),
    'ask-logs': followLogs,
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
