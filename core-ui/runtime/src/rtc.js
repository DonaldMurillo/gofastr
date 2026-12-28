// GoFastr runtime module, WebRTC rooms
(() => {
  'use strict';
  window.__gofastr = window.__gofastr || {};
  const NS = window.__gofastr;

  // No local cache: the loader keeps a loaded module's promise and drops
  // a failed one, so one transient failure does not stick to the page.
  const wsReady = () => NS.loadModule('ws');

  // connectRoom(url, opts) joins the room at url. The wire is the rtc
  // protocol: snapshot/join/leave/status envelopes reduced through
  NS.connectRoom = (url, opts) => {
    const o = opts || {};
    const status = { generation: 0, phase: 'connecting', peers: 0, refused: 0 };
    const peers = new Map();
    const roster = new Map();
    const nst = new WeakMap();
    const tracks = [];
    const chans = o.channels || [];
    let self = null, iceList = null, ws = null, reduce = null, statusDoc = null, dead = false, reborn = false;

    const hook = (name, a, b, c) => {
      if (Object.prototype.hasOwnProperty.call(o, name) && typeof o[name] === 'function') { try { o[name](a, b, c); } catch (_) {} }
    };
    const phase = (p) => { status.phase = p; hook('onPhase', p); };

    const iceCfg = () => Object.assign({ iceServers: (iceList || []).concat(o.iceServers || []) }, o.rtc);

    // Greater order is polite; equal order breaks on the greater id.
    const remotePolite = (info) => !!self && (info.order > self.order || (info.order === self.order && info.id > self.id));

    const send = (obj) => { if (ws) ws.send(obj); };
    const sig = (peer, type, data) => send({ kind: 'signal', to: peer.id, type: type, data: data });

    // Give the peer a fresh pc in place of the one it has, if any.
    const newPC = (peer, tries = { row: 0 }) => {
      const pc = new RTCPeerConnection(iceCfg()); // may throw: the peer keeps the one it has
      closePC(peer);
      // Unset until needed: offer (making one), ans (applying an answer),
      // remote (got an offer or answer), far (the id of the far pc this
      const st = { win: 0, rechan: 0, sigs: [], tries };
      nst.set(pc, st);
      peer.pc = pc;
      peer.state = pc.connectionState;
      peer.channels = {};
      const offer = () => {
        const now = Date.now();
        if (now - st.win > 5000) { st.win = now; st.n = 0; }
        // Still due while an offer waits: this may have taken its turn.
        if (++st.n > 12) return replacePC(peer, pc, () => st.n > 12 || st.sigs[0]);
        st.offer = true;
        pc.setLocalDescription().then(() => {
          // The far side yields to an offer from the impolite side, and
          // may open a new pc for it. An offer still kept here is over.
          if (peer.polite) st.sigs = [];
          sig(peer, 'offer', { sdp: pc.localDescription });
        }, () => replacePC(peer, pc, () => !st.far)).finally(() => { st.offer = false; });
      };
      pc.onnegotiationneeded = () => {
        // The local side is polite when the remote is not (peer.polite
        // describes the remote). A locally-polite pc that has never
        if (!peer.polite && !pc.remoteDescription) {
          setTimeout(() => { if (!st.remote && pc.signalingState === 'stable') offer(); }, 1500);
          return;
        }
        offer();
      };
      pc.onicecandidate = (ev) => { if (ev.candidate) sig(peer, 'ice', { candidate: ev.candidate.toJSON() }); };
      pc.ontrack = (ev) => hook('onTrack', peer, ev);
      pc.onconnectionstatechange = () => {
        peer.state = pc.connectionState;
        hook('onPeerState', peer, pc.connectionState);
        if (pc.connectionState === 'failed' && !st.ice) { st.ice = true; pc.restartIce(); }
      };
      for (let i = 0; i < tracks.length; i++) { try { pc.addTrack(tracks[i].track, tracks[i].stream); } catch (_) {} }
      for (let i = 0; i < chans.length; i++) mkChan(peer, pc, st, i);
    };

    // One negotiated channel on a pc. A channel dies with its SCTP
    // transport: when the remote rebuilt its pc after our reconnect,
    const mkChan = (peer, pc, st, i) => {
      const spec = typeof chans[i] === 'string' ? { label: chans[i] } : chans[i];
      const ch = pc.createDataChannel(spec.label, Object.assign({}, spec, { negotiated: true, id: i }));
      try { ch.binaryType = 'arraybuffer'; } catch (_) {} // the spec default since 2024; Firefox lagged on blob
      peer.channels[spec.label] = ch;
      ch.onopen = () => hook('onChannel', peer, ch);
      ch.onmessage = (ev) => hook('onMessage', peer, ch, ev);
      ch.onclose = () => {
        if (dead || peer.pc !== pc || pc.connectionState === 'closed' || peer.channels[spec.label] !== ch) return;
        if (++st.rechan > chans.length * 4) return;
        mkChan(peer, pc, st, i);
      };
    };

    // Close one peer's pc, if its constructor did not throw. A fallback
    // timer still running does nothing: a closed pc is not stable. Nor
    const closePC = (peer) => { try { clearTimeout(nst.get(peer.pc).tries.wait); peer.pc.close(); } catch (_) {} };

    // Replace a pc that refused a description (see the header), if due()
    // still says so and the pc is open: a closed one was replaced or
    const replacePC = (peer, pc, due) => {
      const st = nst.get(pc), t = st.tries, now = performance.now();
      if (pc.signalingState === 'closed' || !due() || t.row > 2) return;
      if (!(now - t.win < 5000)) { t.win = now; t.n = 0; }
      clearTimeout(t.wait); // one may wait, with one offer to keep
      if (t.n > 2) { t.wait = setTimeout(replacePC, t.win + 5000 - now, peer, pc, due); return true; }
      try { newPC(peer, t); } catch (_) { return; }
      t.row++;
      t.n++;
      st.sigs.forEach(onSignal);
    };

    // A join for an id already present is a peer that reconnected
    // (a replaced socket, or a leave the lossy lane dropped): its old
    const makePeer = (info) => {
      if (peers.has(info.id)) dropPeer(info.id);
      const peer = {
        id: info.id, role: info.role || '', name: info.name || '', user: info.user || '',
        order: info.order, status: info.status || null, pc: null, polite: false, channels: {}, state: 'new',
      };
      peer.polite = remotePolite(info);
      peers.set(info.id, peer);
      status.peers = peers.size;
      newPC(peer);
      hook('onPeer', peer);
      if (peer.status) hook('onStatus', peer, peer.status);
    };
    const dropPeer = (id) => {
      const peer = peers.get(id);
      if (!peer) return;
      peers.delete(id);
      status.peers = peers.size;
      closePC(peer);
      hook('onPeerLeave', peer);
    };

    // The id of the pc that made a description and the description's own
    // number, from "o=- <id> <number> ...".
    const origin = (d) => String(d.sdp).split(' ').slice(1, 3);

    // One inbound signal frame, already addressed to this peer.
    const onSignal = (p) => {
      const peer = peers.get(p.from);
      if (!peer || !peer.pc || !p.data) return;
      let pc = peer.pc, st = nst.get(pc);
      const polite = !peer.polite;
      const offered = p.type === 'offer';
      if (offered || p.type === 'answer') {
        if (!p.data.sdp) return;
        // Read first: these throw on a malformed frame, which must leave
        // no trace in st.
        const from = origin(p.data.sdp), far = from[0];
        // An answer to another offer (see the header). A page that still
        // runs an older version of this module sends no re.
        if (!offered && p.data.re && String(p.data.re) !== String(origin(pc.localDescription || {}))) return;
        st.remote = true;
        // W3C perfect negotiation: on a colliding offer (this side is
        // mid-offer, or has one out) the impolite side ignores it and
        const ready = !st.offer && (pc.signalingState !== 'have-local-offer' || st.ans);
        if (!polite && offered && !ready) return;
        // The polite side yields by rollback only on a pc that has
        // negotiated before. A first-offer collision discards the pc
        if (offered && !ready && !pc.remoteDescription) {
          newPC(peer, st.tries);
          pc = peer.pc;
          st = nst.get(pc);
          st.remote = true;
        }
        if (!offered) st.ans = true; // until it is applied, however many offers follow
        if (offered) st.sigs = [p];
        let done = pc.setRemoteDescription(p.data.sdp);
        // Only the newest offer is answered (see the header). For an older
        // one no replacement is due below.
        if (offered) done = done.then(() => { if (st.sigs[0] === p) return pc.setLocalDescription(); throw 0; }).then(() => sig(peer, 'answer', { sdp: pc.localDescription, re: from }));
        // Agreed, so too many offers (n) are no reason to replace the pc
        // any more. If one is still due, Chrome asks for it again.
        done.then(() => { st.far = far; st.tries.row = 0; st.n = Math.min(st.n, 12); }, () => replacePC(peer, pc, () => st.sigs[0] === p && st.far !== far)).then((waits) => { st.ans = false; if (!waits && st.sigs[0] === p) st.sigs = []; });
        return;
      }
      if (p.type === 'ice' && p.data.candidate) {
        if (st.sigs[0] && st.sigs.length < 99) st.sigs.push(p);
        pc.addIceCandidate(p.data.candidate).catch(() => {});
      }
    };

    // Reconcile the live peer objects against a fresh snapshot roster:
    // new peers get a pc, gone peers are closed, kept peers keep their
    const reconcile = () => {
      roster.forEach((info, id) => {
        const peer = peers.get(id);
        if (!peer) { makePeer(info); return; }
        peer.role = info.role || '';
        peer.name = info.name || '';
        peer.user = info.user || '';
        peer.order = info.order;
        peer.polite = remotePolite(info);
        if (info.status && JSON.stringify(info.status) !== JSON.stringify(peer.status)) {
          peer.status = info.status;
          hook('onStatus', peer, peer.status);
        }
        const cs = peer.pc && peer.pc.connectionState; // no pc if its constructor threw
        const st = nst.get(peer.pc);
        if (st) { st.ice = false; st.rechan = 0; } // one restartIce and a fresh channel budget per generation
        if (reborn || (cs !== 'connected' && cs !== 'connecting') || peer.pc.signalingState !== 'stable') {
          newPC(peer);
        }
      });
      peers.forEach((peer, id) => { if (!roster.has(id)) dropPeer(id); });
      reborn = false;
    };

    // A refreshed ICE list (every snapshot, and the server's half-TTL
    // TURN credential push) reaches the live connections. A pc reads
    const applyIce = () => {
      const cfg = iceCfg();
      peers.forEach((peer) => {
        const pc = peer.pc;
        if (!pc || pc.signalingState === 'closed' || typeof pc.setConfiguration !== 'function') return;
        try { pc.setConfiguration(cfg); } catch (_) {}
      });
    };

    const apply = (state, env) => {
      const p = env.payload || {};
      if (env.type === 'snapshot') {
        roster.clear();
        const was = self && self.id;
        self = p.self || null;
        // A reconnected socket is a fresh server member with no status;
        // afterHydrate resends ours, and the server never echoes it back.
        if (self && statusDoc) self.status = statusDoc;
        reborn = !!(was && self && self.id !== was);
        iceList = p.iceServers || [];
        applyIce();
        const list = p.peers || [];
        for (let i = 0; i < list.length; i++) roster.set(list[i].id, list[i]);
      } else if (env.type === 'iceServers') {
        iceList = p.iceServers || [];
        applyIce();
      } else if (env.type === 'join') {
        roster.set(p.id, p);
      } else if (env.type === 'leave') {
        roster.delete(p.id);
      } else if (env.type === 'status') {
        const info = roster.get(p.id);
        if (info) info.status = p.status;
      }
      return state;
    };

    const afterHydrate = () => {
      phase('hydrated');
      if (statusDoc) send({ kind: 'status', data: statusDoc });
      ws.resyncComplete();
    };

    const onMessage = (info) => {
      const env = info.data;
      if (dead || !env || typeof env.type !== 'string') return;
      if (env.type === 'signal') { onSignal(env.payload || {}); return; }
      const res = reduce(env, info.generation);
      if (env.type === 'snapshot') {
        if (res.applied) {
          reconcile();
          hook('onSnapshot', { room: (env.payload || {}).room, self: self, peers: peers });
        }
        // A snapshot the reducer refused is one not newer than the
        // state already applied; the transport is still hydrated.
        if (ws.hydrated(env.sequence, info.generation)) afterHydrate();
        return;
      }
      if (!res.applied) return;
      const p = env.payload || {};
      if (env.type === 'join') makePeer(p);
      else if (env.type === 'leave') dropPeer(p.id);
      else if (env.type === 'status') {
        const peer = peers.get(p.id);
        if (peer) { peer.status = p.status; hook('onStatus', peer, p.status); }
      }
    };

    const start = () => {
      reduce = NS.createSequencedReducer(roster, apply);
      ws = NS.connectWebSocket(url, {
        reconnect: o.reconnect,
        onGenerationStart: (i) => { status.generation = i.generation; phase('open'); },
        onMessage: onMessage,
        onGenerationEnd: (i) => {
          status.generation = i.generation;
          if (i.reasonClass === 'refused') status.refused = ws.status.refused;
          phase('closed:' + i.reasonClass);
        },
      });
    };

    const handle = {
      status: status,
      peers: peers,
      get self() { return self; },
      addTrack: (track, stream) => {
        if (!track || tracks.some((t) => t.track === track)) return;
        tracks.push({ track: track, stream: stream });
        peers.forEach((peer) => { if (peer.pc) { try { peer.pc.addTrack(track, stream); } catch (_) {} } });
      },
      removeTrack: (track) => {
        for (let i = tracks.length - 1; i >= 0; i--) if (tracks[i].track === track) tracks.splice(i, 1);
        peers.forEach((peer) => {
          if (!peer.pc) return;
          const senders = peer.pc.getSenders();
          for (let i = 0; i < senders.length; i++) if (senders[i].track === track) peer.pc.removeTrack(senders[i]);
        });
      },
      // A sender swap needs no renegotiation (camera switch, screen
      // share). The list new connections are built from is updated
      replaceTrack: (oldTrack, newTrack) => {
        // replaceTrack(t, null) is the spec's "stop sending on this
        // sender"; a null entry would make the next connection's
        for (let i = tracks.length - 1; i >= 0; i--) {
          if (tracks[i].track !== oldTrack) continue;
          if (newTrack) tracks[i].track = newTrack; else tracks.splice(i, 1);
        }
        const swaps = [];
        peers.forEach((peer) => {
          if (!peer.pc) return;
          const senders = peer.pc.getSenders();
          for (let i = 0; i < senders.length; i++) if (senders[i].track === oldTrack) swaps.push(senders[i].replaceTrack(newTrack));
        });
        return Promise.all(swaps).then(() => undefined);
      },
      send: (label, data) => {
        let n = 0;
        const raw = typeof data === 'string' || data instanceof ArrayBuffer || ArrayBuffer.isView(data) || (typeof Blob !== 'undefined' && data instanceof Blob);
        const body = raw ? data : JSON.stringify(data);
        peers.forEach((peer) => {
          if (!Object.prototype.hasOwnProperty.call(peer.channels, label)) return;
          const ch = peer.channels[label];
          if (ch && ch.readyState === 'open') { try { ch.send(body); n += 1; } catch (_) {} }
        });
        return n;
      },
      setStatus: (obj) => { statusDoc = obj; if (self) self.status = obj; send({ kind: 'status', data: obj }); },
      close: () => {
        if (dead) return;
        dead = true;
        if (ws) ws.close();
        peers.forEach((peer) => dropPeer(peer.id));
      },
    };

    wsReady().then(() => { if (!dead) start(); }, () => phase('closed:error'));
    return handle;
  };

  (NS.loadedModules ||= {}).rtc = true;
})();
