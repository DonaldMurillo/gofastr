// page.js holds the function panel.js runs in the inspected page. It reads
// the runtime's state and records its events for the panel to pull, and
// takes itself out when the panel stops pulling.
function recordPage() {
  'use strict';
  const KEY = '__gofastrDevtools';
  const G = window.__gofastr;
  if (!G?._signals || window[KEY]) return;

  const MAX_EVENTS = 500, MAX_REGIONS = 500, MAX_TEXT = 2000, MAX_READS = 10000, MAX_ANSWERS = 20;
  const IDLE_MS = 75000, BOX_MS = 3000;
  const BOXED = [String, Number, Boolean];
  const EVENTS = [
    'gofastr:beforenavigate', 'gofastr:requestnavigate', 'gofastr:navigate', 'gofastr:navigateblocked', 'gofastr:transition', 'gofastr:fill',
    'gofastr:widgets-synced', 'gofastr:formresult', 'gofastr:sse-status', 'gofastr:local-saved', 'gofastr:dictate',
    'gofastr:live-status', 'gofastr:localdb',
    'action:start', 'action:committed', 'action:rolled-back', 'action:untoggle',
    'overlay:open', 'overlay:close', 'pane-host:open', 'pane-host:close', 'gofastr:pwa-update', 'selection:change', 'fui:widget-open', 'fui:widget-close',
    'hui:upload-change', 'hui:upload-start', 'hui:upload-progress', 'hui:upload-pause', 'hui:upload-resume', 'hui:upload-cancel', 'hui:upload-complete', 'hui:upload-error',
  ];

  let events = [], dropped = 0, idle = 0, fade = 0, nextId = 1;
  const box = document.createElement('div');
  const ids = new WeakMap(), elements = new Map(), answers = new Map(), seen = new WeakSet();

  const cut = (s) => (s.length > MAX_TEXT ? s.slice(0, MAX_TEXT) + '…' : s);

  function name(el) {
    const tag = el.localName;
    return el.id ? tag + '#' + el.id : tag + (el.classList.length ? '.' + el.classList[0] : '');
  }

  // text writes a value as JSON.stringify would, and stops at MAX_TEXT. It
  // does not throw to stop, or DevTools could pause the app there.
  function text(value) {
    const open = new Set();
    let out = '', reads = 0;
    const full = () => out.length > MAX_TEXT || reads > MAX_READS;
    function put(more) {
      if (!full()) out += more;
    }
    function write(v) {
      if (typeof v === 'string') return put(JSON.stringify(v.slice(0, MAX_TEXT + 1)));
      if (v === null || typeof v !== 'object' || BOXED.some((type) => v instanceof type)) return put(String(JSON.stringify(v)));
      if (open.has(v)) throw open;
      open.add(v);
      const keys = Array.isArray(v) ? null : Object.keys(v);
      put(keys ? '{' : '[');
      for (let i = 0, size = (keys || v).length, comma = ''; i < size && !full(); i++) {
        reads++;
        const member = plain(v, keys ? keys[i] : String(i));
        if (keys && member === undefined) continue;
        put(comma);
        if (keys) {
          write(keys[i]);
          put(':');
        }
        write(member === undefined ? null : member);
        comma = ',';
      }
      put(keys ? '}' : ']');
      open.delete(v);
    }
    try {
      write(plain({ '': value }, ''));
      return full() ? out.slice(0, MAX_TEXT) + '…' : out;
    } catch {
      return '[' + typeof value + ']';
    }
  }

  function plain(holder, key) {
    let v = holder[key];
    const own = Object(v) === v || typeof v === 'bigint' ? v.toJSON : null;
    if (typeof own === 'function') v = own.call(v, key);
    if (v instanceof Node) return v instanceof Element ? '<' + name(v) + '>' : v.nodeName;
    if (typeof v === 'bigint') return String(v) + 'n';
    return typeof v === 'function' || typeof v === 'symbol' ? undefined : v;
  }

  function record(kind, detail) {
    if (events.length === MAX_EVENTS) {
      events.shift();
      dropped++;
    }
    events.push({ at: Date.now(), kind, detail });
  }

  const onEvent = (e) => record(e.type, [
    e.target instanceof Element ? '<' + name(e.target) + '>' : '', e.detail == null ? '' : text(e.detail),
  ].filter(Boolean).join(' '));
  for (const type of EVENTS) window.addEventListener(type, onEvent, true);

  const setSignal = G.setSignal;
  function recordedSetSignal(...args) {
    record('signal', String(args[0]) + ' = ' + text(args[1]));
    return setSignal.apply(this, args);
  }
  G.setSignal = recordedSetSignal;

  // The stream is usually open before the panel is, so its frames are
  // recorded where the runtime reads them. When another tab holds the
  // stream, sse-tabs.js passes them on in {t: 'frame', type, data},
  // an island's without its content.
  const data = Object.getOwnPropertyDescriptor(MessageEvent.prototype, 'data');
  function recordedData() {
    const value = data.get.call(this);
    try {
      const from = this.target;
      const own = from instanceof EventSource && new URL(from.url).pathname.endsWith('/__gofastr/sse');
      const passed = !own && from instanceof BroadcastChannel && from.name.startsWith('gofastr-sse ') && value?.t === 'frame' && value.type !== 'island';
      if ((own || passed) && !seen.has(this)) {
        seen.add(this);
        record('push: ' + (own ? this : value).type, cut(String(own ? value : value.data)));
      }
    } catch { /* the app's read goes on */ }
    return value;
  }
  Object.defineProperty(MessageEvent.prototype, 'data', { ...data, get: recordedData });

  function stop() {
    clearTimeout(idle);
    for (const type of EVENTS) window.removeEventListener(type, onEvent, true);
    if (G.setSignal === recordedSetSignal) G.setSignal = setSignal;
    if (Object.getOwnPropertyDescriptor(MessageEvent.prototype, 'data').get === recordedData) {
      Object.defineProperty(MessageEvent.prototype, 'data', data);
    }
    unhighlight();
    delete window[KEY];
  }

  function idOf(el) {
    let id = ids.get(el);
    if (!id) {
      id = nextId++;
      ids.set(el, id);
      elements.set(id, new WeakRef(el));
    }
    return id;
  }

  function element(id) {
    const el = elements.get(id)?.deref();
    return el?.isConnected ? el : null;
  }

  function forget() {
    for (const [id, ref] of elements) if (!ref.deref()?.isConnected) {
      ids.delete(ref.deref());
      elements.delete(id);
    }
  }

  function regions() {
    const out = [];
    const add = (kind, el, title, detail) => out.push({ kind, id: idOf(el), name: String(title), detail, element: name(el) });
    for (const el of document.querySelectorAll('[data-island]')) {
      add('island', el, el.getAttribute('data-island'), el.hasAttribute('data-cui-push') ? 'takes server pushes' : '');
    }
    for (const el of document.querySelectorAll('[data-cui-poll]')) {
      add('poll', el, el.getAttribute('data-cui-poll-src') || '', 'every ' + el.getAttribute('data-cui-poll'));
    }
    for (const el of document.querySelectorAll('[data-cui-widget]')) {
      add('widget', el, el.getAttribute('data-cui-widget'), el.checkVisibility() ? 'shown' : 'hidden');
    }
    const components = new Map();
    for (const el of document.querySelectorAll('[data-cui-comp]')) {
      const key = el.getAttribute('data-cui-comp');
      const known = components.get(key);
      if (known) known.count++;
      else components.set(key, { el, count: 1 });
    }
    for (const [key, { el, count }] of [...components].sort(([a], [b]) => (a < b ? -1 : 1))) {
      add('component', el, key, count > 1 ? count + ' on the page' : '');
    }
    return out.slice(0, MAX_REGIONS);
  }

  function signals() {
    const bound = new Map();
    for (const el of document.querySelectorAll('[data-cui-signal]')) {
      const key = el.getAttribute('data-cui-signal');
      bound.set(key, (bound.get(key) || 0) + 1);
    }
    return Object.entries(G._signals).sort(([a], [b]) => (a < b ? -1 : 1)).map(([key, slot]) => (
      { name: key, value: text(slot.value), scope: slot.global ? 'app' : 'page', untrusted: !!slot.untrusted, bound: bound.get(key) || 0 }));
  }

  function stream() {
    const s = G.sseStatus;
    if (!s) return 'not used on this page';
    if (s.connected) return 'open';
    return s.retryCount ? 'reconnecting, attempt ' + s.retryCount : 'closed';
  }

  function stopLater() {
    clearTimeout(idle);
    idle = setTimeout(stop, IDLE_MS);
  }

  function pull() {
    stopLater();
    forget();
    if (box.isConnected) {
      if (lit?.isConnected) placeBox();
      else unhighlight();
    }
    const out = {
      loaded: performance.timeOrigin,
      origin: location.origin,
      path: String(G.currentPath || location.pathname + location.search),
      modules: Object.keys(G.loadedModules || {}).sort(),
      stream: stream(),
      dev: !!window.__gofastrLiveReload,
      build: window.__gofastrLiveReload?.build,
      regions: regions(),
      signals: signals(),
      events,
      dropped,
    };
    events = [];
    dropped = 0;
    return out;
  }

  let lit = null;
  function unhighlight() {
    clearTimeout(fade);
    box.remove();
    lit = null;
  }

  // The box goes when the panel stops pulling, as when DevTools closes.
  function keepBox() {
    clearTimeout(fade);
    fade = setTimeout(unhighlight, BOX_MS);
  }

  function placeBox() {
    const r = lit.getBoundingClientRect();
    Object.assign(box.style, {
      left: r.left + 'px', top: r.top + 'px', width: r.width + 'px', height: r.height + 'px',
      visibility: r.width || r.height ? 'visible' : 'hidden',
    });
    keepBox();
  }

  function highlight(id) {
    unhighlight();
    lit = element(id);
    if (!lit) return;
    Object.assign(box.style, {
      position: 'fixed', inset: 'auto',
      margin: '0', padding: '0', border: '0', outline: '2px solid #2563eb', background: 'rgb(37 99 235 / .15)',
      pointerEvents: 'none', transition: 'none', zIndex: '2147483647',
    });
    box.setAttribute('aria-hidden', 'true');
    box.popover = 'manual';
    document.documentElement.append(box);
    box.showPopover();
    placeBox();
  }

  function ask(id, tool, args) {
    const headers = { 'Content-Type': 'application/json', Accept: 'application/json, text/event-stream', 'X-Gofastr-Devtools': '1' };
    const token = document.querySelector('meta[name="csrf-token"]')?.content;
    if (token) headers['X-CSRF-Token'] = token;
    G.fetch(location.origin + '/mcp', {
      method: 'POST',
      redirect: 'error',
      headers,
      body: JSON.stringify({ jsonrpc: '2.0', id, method: 'tools/call', params: { name: tool, arguments: args } }),
    })
      .then((r) => {
        if (r.ok) return r.json();
        // gofastr dev answers 503 while the app builds.
        if (r.status >= 500) throw new Error('the server answered ' + r.status);
        return { error: r.status };
      })
      .then((m) => (m.error || m.result.isError ? { refused: true } : { text: String(m.result.content[0].text) }))
      .catch(() => ({ lost: true }))
      .then((a) => {
        answers.set(id, a);
        if (answers.size > MAX_ANSWERS) answers.delete(answers.keys().next().value);
      });
  }

  function answer(id) {
    const a = answers.get(id) || null;
    answers.delete(id);
    return a;
  }

  Object.defineProperty(window, KEY, {
    configurable: true,
    value: { pull, stop, element, highlight, unhighlight, ask, answer },
  });
  stopLater();
}
