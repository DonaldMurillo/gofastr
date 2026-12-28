// GoFastr runtime module, sequenced WebSocket client
(() => {
  'use strict';
  window.__gofastr = window.__gofastr || {};
  const NS = window.__gofastr;

  // createSequencedReducer(initialState, apply) returns reduce(envelope)
  // that applies ONLY envelopes whose `sequence` is strictly greater
  NS.createSequencedReducer = (initialState, apply) => {
    let state = initialState;
    let appliedSequence = -1;
    let hydratedGeneration;
    return (envelope, generation) => {
      const seq = envelope ? Number(envelope.sequence) : NaN;
      const stale = generation !== undefined && hydratedGeneration !== undefined && generation < hydratedGeneration;
      const fresh = generation !== undefined && generation !== hydratedGeneration && !!envelope && envelope.type === 'snapshot';
      if (stale || !Number.isFinite(seq) || (seq <= appliedSequence && !fresh)) {
        return { applied: false, state, appliedSequence };
      }
      if (fresh) hydratedGeneration = generation;
      appliedSequence = seq;
      state = apply(state, envelope, seq);
      return { applied: true, state, appliedSequence };
    };
  };

  // connectWebSocket(url, opts) manages ONE WebSocket with reconnect
  // and per-reconnect GENERATIONS. A socket that reconnects is a new
  NS.connectWebSocket = (url, opts) => {
    const o = opts || {};
    const status = { generation: 0, phase: 'connecting', reasonClass: '', attempts: 0, lastSequence: 0, refused: 0 };
    let generation = 0;
    let socket = null;
    let retryTimer = 0;
    // A socket counts as recovered once it has stayed open this long. A
    // server that accepts and closes at once (a 4503 "not now") used to
    let stableTimer = 0;
    let userClosed = false;
    let endedGeneration = 0;
    let hydratedGeneration = 0;
    let resyncGeneration = 0;

    const hook = (name, info) => {
      if (Object.prototype.hasOwnProperty.call(o, name) && typeof o[name] === 'function') { try { o[name](info); } catch (_) {} }
    };

    const endGeneration = (reasonClass) => {
      if (endedGeneration === generation) return;
      endedGeneration = generation;
      clearTimeout(stableTimer);
      status.phase = 'closed';
      status.reasonClass = reasonClass;
      hook('onGenerationEnd', { generation, reasonClass });
      if (!userClosed && o.reconnect !== false && reasonClass !== 'refused') {
        status.attempts += 1;
        retryTimer = setTimeout(open, Math.min(1000 * 2 ** (status.attempts - 1), 30000));
      }
    };

    const open = () => {
      if (userClosed) return;
      generation += 1;
      status.generation = generation;
      status.phase = 'connecting';
      status.reasonClass = '';
      let ws = null;
      try { ws = new WebSocket(url); } catch (_) { endGeneration('error'); return; }
      socket = ws;
      ws.onopen = () => {
        stableTimer = setTimeout(() => { status.attempts = 0; }, 10000);
        status.phase = 'open';
        hook('onGenerationStart', { generation, resumedAfterSequence: status.lastSequence });
      };
      ws.onmessage = (ev) => {
        let data = null;
        try { data = JSON.parse(ev.data); } catch (_) { data = null; }
        const seq = data ? Number(data.sequence) : NaN;
        if (Number.isFinite(seq) && seq > status.lastSequence) status.lastSequence = seq;
        hook('onMessage', { data, raw: ev.data, generation });
      };
      ws.onerror = () => { /* classified by the onclose that follows */ };
      ws.onclose = (ev) => {
        if (socket !== ws) return;
        socket = null;
        const code = ev ? Number(ev.code) : 0;
        if (code >= 4400 && code <= 4499) { status.refused = code - 4000; endGeneration('refused'); return; }
        endGeneration(ev && ev.wasClean && !(code >= 4500 && code <= 4599) ? 'closed' : 'error');
      };
    };

    const handle = {
      // Live status object, mutated in place (same shape as sseStatus).
      status,
      send: (data) => {
        if (!socket || socket.readyState !== 1) return false;
        socket.send(typeof data === 'string' ? data : JSON.stringify(data));
        return true;
      },
      // The application applied the reconnect snapshot; snapshotSequence
      // defaults to the highest sequence observed. Once per generation,
      hydrated: (snapshotSequence, forGeneration) => {
        if (forGeneration !== undefined && forGeneration !== generation) return false;
        if (status.phase !== 'open') return false;
        if (hydratedGeneration === generation) return false;
        hydratedGeneration = generation;
        const seq = Number.isFinite(Number(snapshotSequence)) ? Number(snapshotSequence) : status.lastSequence;
        if (seq > status.lastSequence) status.lastSequence = seq;
        status.phase = 'hydrated';
        hook('onHydrated', { generation, snapshotSequence: seq });
        return true;
      },
      // The application finished resynchronizing its protocol (media,
      // presence, whatever) on this generation. Once per generation,
      resyncComplete: (forGeneration) => {
        if (forGeneration !== undefined && forGeneration !== generation) return false;
        if (status.phase !== 'hydrated') return false;
        if (resyncGeneration === generation) return false;
        resyncGeneration = generation;
        status.phase = 'resynced';
        return true;
      },
      close: () => {
        if (userClosed) return;
        userClosed = true;
        clearTimeout(retryTimer);
        const s = socket;
        socket = null;
        endGeneration('stop');
        status.phase = 'stopped';
        if (s) { try { s.close(); } catch (_) {} }
      },
    };

    open();
    return handle;
  };

  (NS.loadedModules ||= {}).ws = true;
})();
