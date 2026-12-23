// GoFastr runtime module, one SSE stream for all tabs of a viewer
//
// A browser opens six connections to a host over HTTP/1.1 and an open
// stream keeps one, so six live tabs would leave none for pages. sse.js
// asks this module for a stream when its page may share one, and gets a
// stand-in that behaves like an EventSource of its own.
(() => {
  'use strict';
  const NS = window.__gofastr ||= {};

  // share returns a stand-in for an EventSource on url joining j, fed by
  // the one stream the tabs of this session hold between them, or nothing
  // when the browser refuses the channel. share.moved is a URL whose viewer
  // signed in or out since its pages were rendered.
  let hub = null;
  function share(url, j) {
    try {
      const list = j ? JSON.parse(atob(j.replace(/-/g, '+').replace(/_/g, '/'))) : [];
      if (hub?.url != url) hub = tabs(url);
      return hub.add(list);
    } catch { share.moved = url; }
  }

  // tabs is this tab's end of the channel. One tab, the holder, opens a
  // stream joining what every tab follows and posts each frame; the others
  // tell it what they follow. The highest term holds, the lower id on a
  // tie, so two claims settle alike everywhere. A tab whose holder closed,
  // or gives no answer because the browser froze it, claims the next term.
  // A new holder's stream starts with a ready frame, and ready makes every
  // page read its live data again, so a change of holder loses nothing.
  function tabs(url) {
    const bc = new BroadcastChannel('gofastr-sse ' + url), me = Math.random().toString(36).slice(2);
    // vs: this tab's stand-ins, the newest last. wants: what each tab
    // follows. held: the stream passed on; late: the one replacing it.
    const vs = new Map(), wants = new Map();
    let term = 0, lead = '', held = null, late = null, askT = 0, openT = 0, n = 0, shut = false;
    const enc = (a) => btoa(JSON.stringify(a)).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');
    const covers = (s, j) => j.every((a) => s.j.includes(a));

    // A tab hears its own messages too, after the caller is done.
    function send(m) {
      m = { ...m, from: me, term };
      bc.postMessage(m);
      queueMicrotask(() => hear(m));
    }
    function want() {
      const v = [...vs.values()].pop();
      send({ t: 'want', id: v.id, j: v.j });
      ask(lead ? 1500 : 50);
    }
    // nap: a frozen page still hears the channel, but its stream and its
    // timers stop. It gives the stream up before, and asks for one after.
    function nap() {
      if (lead != me) return;
      drop();
      wants.clear();
      lead = '';
      send({ t: 'bye' });
    }
    function ask(ms) {
      clearTimeout(askT);
      if (lead != me) askT = setTimeout(claim, ms);
    }
    function claim() {
      lead = me;
      term++;
      wants.clear();
      send({ t: 'lead' });
      want();
    }
    function drop() {
      clearTimeout(openT);
      openT = 0;
      held?.es.close();
      late?.es.close();
      held = late = null;
    }

    function hear(m) {
      if (shut) return;
      const { t, from } = m, mine = lead == me;
      if (t == 'lead') {
        if (from == me) return;
        if (m.term > term || m.term == term && (!lead || from < lead)) {
          if (mine) drop();
          term = m.term;
          lead = from;
          clearTimeout(askT);
          if (!vs.has(m.got)) want();
        } else if (from == lead) clearTimeout(askT);
        else if (mine) send({ t });
      } else if (t == 'want' && mine) {
        wants.set(from, m);
        if (from != me) send({ t: 'lead', got: m.id });
        serve(m);
      } else if (t == 'ping' && mine) setTimeout(() => { if (!shut && lead == me) send({ t: 'lead' }); });
      else if (t == 'bye') {
        wants.delete(from);
        if (from != lead) return;
        lead = '';
        ask(Math.random() * 50);
      } else if (from == lead && m.term == term) take(m);
    }

    // take gives this tab's stand-ins what the holder passed on.
    function take(m) {
      clearTimeout(askT);
      const { t, to } = m, all = [...vs.values()], at = all.filter((v) => !to || v.id == to);
      if (t == 'err') for (const v of at) if (!m.on || v.on) v.onerror?.();
      if (t == 'alone') {
        if (!to) share.moved = url;
        for (const v of at) v.alone(to);
      }
      if (t == 'open' || t == 'ready') for (const v of at) if (!v.up) { v.up = true; v.onopen?.(); }
      if (t == 'ready') {
        // The newest that this stream carries; it takes over from an older one.
        const v = at.reverse().find((v) => !v.own && covers(m, v.j));
        if (!v) return;
        v.on = true;
        v.fire('live', JSON.stringify({ ready: 1, denied: m.denied.filter((a) => v.j.includes(a)) }), m.id);
      }
      // The page may just have learnt that its viewer is another.
      if (t == 'frame' && document.querySelector('meta[name="gofastr-sse"]')?.content == url) for (const v of all) if (v.on) v.fire(m.type, trim(m.data, v.j), m.id);
    }

    // trim leaves out what a frame says of addresses only other tabs follow.
    function trim(data, j) {
      const m = JSON.parse(data), has = (a) => j.includes(a);
      if (m.b) m.b = m.b.filter((e) => has(e.k));
      if (m.stale) m.stale = m.stale.filter(has);
      if (m.clear && !(m.clear = m.clear.filter(has)).length) delete m.clear;
      return JSON.stringify(m);
    }

    // serve answers a want: from the stream there is, or with a new one.
    // An address it was refused is asked again, and a tab alone gives up
    // what it no longer follows.
    const union = () => [...new Set([...wants.values()].flatMap((w) => w.j))];
    function serve(w) {
      const j = union(), s = late || held;
      if (j.length > 64 || enc(j).length > 4096) {
        wants.delete(w.from);
        return send({ t: 'alone', to: w.id });
      }
      if (!s || !covers(s, w.j) || w.j.some((a) => s.denied.includes(a)) || wants.size == 1 && s.j.length > w.j.length) {
        openT ||= setTimeout(start, 20);
      } else if (s.ready) {
        w.done = true;
        send({ t: 'ready', to: w.id, j: s.j, denied: s.denied, id: s.last });
      }
      else if (s.up) send({ t: 'open', to: w.id });
    }

    // start opens the stream for what the tabs follow now, beside the open
    // one, which keeps delivering until the new one is ready.
    function start() {
      openT = 0;
      if (!wants.size) return;
      late?.es.close();
      const j = union(), es = new EventSource(url + (j.length ? '&j=' + enc(j) : '')), s = { es, j, denied: [] };
      const over = () => {
        if (late != s) return;
        held?.es.close();
        held = s;
        late = null;
      };
      late = s;
      es.onopen = () => {
        s.up = true;
        if (!held?.ready) over();
        if (held == s) send({ t: 'open' });
      };
      es.addEventListener('live', (e) => {
        let m;
        try { m = JSON.parse(e.data); } catch { return; }
        // The browser's sign-in is not the one these tabs were rendered
        // for: each asks for itself.
        if (m.moved) {
          drop();
          wants.clear();
          return send({ t: 'alone' });
        }
        if (m.ready) {
          over();
          s.ready = true;
          for (const w of wants.values()) w.done ||= covers(s, w.j);
          s.denied = m.denied || [];
        }
        if (held != s) return;
        s.last = e.lastEventId;
        if (m.clear) s.denied.push(...m.clear);
        send(m.ready ? { t: 'ready', j, denied: s.denied, id: s.last } : { t: 'frame', type: 'live', data: e.data, id: s.last });
      });
      // Its id counts, so no page takes it for a lost frame; its content is
      // for pages that hold their own stream.
      es.addEventListener('island', (e) => {
        if (held == s) send({ t: 'frame', type: 'island', data: '{}', id: s.last = e.lastEventId });
      });
      es.onerror = () => {
        es.close();
        if (held == s) held = null;
        else if (late == s) late = null;
        else return;
        setTimeout(failed, 100);
      };
    }

    // failed tells the tabs a stream left without one. It runs a moment
    // after the error, since a page being left has its stream cut before
    // its pagehide, and then says bye instead.
    function failed() {
      if (shut || lead != me) return;
      if (!held) {
        if (!late) wants.clear();
        return send({ t: 'err', on: !!late });
      }
      if (!late) for (const [tab, w] of wants) if (!w.done) {
        wants.delete(tab);
        send({ t: 'err', to: w.id });
      }
    }

    // A page in sight makes sure its holder still answers.
    const ping = () => {
      if (document.hidden || !lead || lead == me) return;
      send({ t: 'ping' });
      ask(3000); // a tab out of sight runs its timers once a second
    };
    const pingT = setInterval(ping, 1e4);
    const on = { visibilitychange: ping, freeze: nap, resume: want };
    for (const t in on) document.addEventListener(t, on[t]);
    bc.onmessage = (e) => hear(e.data);

    function end() {
      send({ t: 'bye' });
      shut = true;
      drop();
      clearTimeout(askT);
      clearInterval(pingT);
      for (const t in on) document.removeEventListener(t, on[t]);
      bc.close();
      if (hub == self) hub = null;
    }

    const self = {
      url,
      add(j) {
        const on = new Map();
        let es = null;
        const v = {
          id: me + ++n, j, shared: url,
          addEventListener: (type, fn) => { on.set(type, fn); },
          fire: (type, data, lastEventId) => on.get(type)?.({ type, data, lastEventId }),
          // Too many addresses for one stream, or another viewer.
          alone(full) {
            if (es) return;
            v.on = false;
            v.own = true;
            v.shared = full && url;
            es = new EventSource(url + (j.length ? '&j=' + enc(j) : ''));
            es.onopen = () => v.onopen?.();
            es.onerror = () => v.onerror?.();
            for (const [type, fn] of on) es.addEventListener(type, fn);
          },
          close() {
            es?.close();
            if (vs.delete(v.id) && !vs.size) end();
          },
        };
        vs.set(v.id, v);
        want();
        return v;
      },
    };
    return self;
  }

  NS._tabs = share;
  (NS.loadedModules ||= {})['sse-tabs'] = true;
})();
