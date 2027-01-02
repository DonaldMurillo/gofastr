// headless-sortablelist: the behaviour module for this package's
// sortable lists: the keyboard model, on the row or, in a list with
// interactive items, on the row's grip button (Space grabs, as Enter
// does on the grip, which says aria-pressed while it holds the row; Arrow Up/Down
// moves within the column, Arrow Left/Right crosses to an adjacent
// column of the same group, the one on screen to that side in RTL,
// Space drops, Enter too on the grip, Escape or focus leaving the row cancels, a new grab
// cancels the old) and the optional server round trip after a move, the
// pointer drag's too (headless-sortabledrag), with the server
// authoritative: non-2xx reverts the DOM to the last order the server
// confirmed, unless a newer commit on the list has gone out since.
//
// The commit contract:
//   - a same-container reorder POSTs order=<comma-separated keys>,
//     plus container=<id> when the list carries one and
//     version=<token> when versioned;
//   - a cross-container drop POSTs the destination order plus
//     moved=<key> and always carries container=;
//   - when the list is versioned, a response carrying
//     X-Gofastr-Sortable-Version (percent-encoded) renews the token:
//     a 2xx move renews every list of the group still holding the
//     token the move sent, and the conflict refresh renews the list
//     whose rows it replaced, so the next move sends the version its
//     rows reflect;
//   - when the list is versioned, a 409 fires the conflict path
//     (GET the conflict endpoint, replace the list's rows with the
//     fresh server-rendered ones) instead of a blanket rollback; the
//     409 body is read under hard bounds first (JSON content-type,
//     ~4 KB, {"error":string}, capped ~300 chars) so a
//     hostile body cannot buffer or inject. A real message is
//     announced AND shown as an error toast (the live region is
//     visually hidden), and it replaces the generic conflict copy;
//     the generic copy never toasts.
//
// Every sentence the module says arrived as a data-hui-sortable-s-*
// attribute the component rendered from its Strings, so a translated
// page announces in its own language; the {{label}}/{{list}}/{{position}}
// tokens are written in when the move has happened. No inline style
// is ever written; the grabbed, dragging and drop states are classes.
(function () {
  'use strict';
  /* gofastr:json-response-check */
  const NAME = 'headless-sortablelist';
  const NS = window.__gofastr ||= {};
  NS.loadedModules ||= {};
  if (Object.hasOwn(NS.loadedModules, NAME)) return;
  NS.loadedModules[NAME] = true;

  const doc = document;
  const listOf = item => item?.closest?.('[data-hui-sortable]');

  const rowsOf = list => [...list.querySelectorAll(':scope > [data-hui-sortable-item]')];

  const attr = (el, name) => el?.getAttribute?.(name) || '';

  const VERSION = 'data-hui-sortable-version';
  const FIELD = 'data-hui-sortable-name';
  const RPC = 'data-hui-sortable-rpc';

  const scope = list => attr(list, RPC) ? RPC : attr(list, FIELD) && (list.closest('form') || FIELD);

  // peers: lists of the same group, excluding lists inside the moving row.
  function peers(list, item) {
    const group = attr(list, 'data-hui-sortable-group');
    if (!group) return [list];
    const owner = scope(list);
    return [...doc.querySelectorAll('[data-hui-sortable-group]')].filter(peer =>
      attr(peer, 'data-hui-sortable-group') === group && !item?.contains(peer) && scope(peer) === owner);
  }

  // renewed: the version a response says the server holds now, '' when
  // it names none or the value does not decode.
  function renewed(res) {
    try { return decodeURIComponent(res.headers.get('X-Gofastr-Sortable-Version') || ''); } catch { return ''; }
  }

  // post sends the list's order, plus version=<token> when versioned
  // (version, the token the list held when the move settled).
  // A same-container reorder adds container=<id> when the list carries
  // one, so the server can route the write without inferring the
  // column from the keys; a crossing (moved set) adds moved=<key> and
  // ALWAYS carries container= (empty when the list has no configured
  // id).
  async function post(list, moved, version) {
    const rpc = attr(list, RPC);
    if (!NS._originOK?.(rpc)) return;
    const container = attr(list, 'data-hui-sortable-container');
    const token = doc.querySelector('meta[name="csrf-token"]')?.content;
    const key = row => attr(row, 'data-hui-sort-key');
    const fields = {order: rowsOf(list).map(key).join(',')};
    if (version) fields.version = version;
    if (moved) fields.moved = key(moved);
    if (container || moved) fields.container = container;
    return NS.fetch(rpc, { method: 'POST', headers: token ? {'X-CSRF-Token': token} : {}, body: new URLSearchParams(fields) });
  }

  // ── aria-live announcements ────────────────────────────────────────
  // Mirrors the feedback module's copy path: blank then set text after
  // ~30ms so AT re-reads. raw is a server-provided message (the bounded
  // 409 detail), said as it is; every other sentence is the list's own.
  function announce(list, key, seq, raw, map) {
    let live = doc.getElementById('hui-sortable-live');
    if (!live) {
      live = doc.createElement('div');
      live.id = 'hui-sortable-live';
      live.setAttribute('role', 'status');
      live.setAttribute('data-hui-sortable-live', '');
      doc.body.append(live);
    }
    const msg = raw || attr(list, key).replace(/\{\{(label|list|position)\}\}/g, (_, token) => map?.[token] ?? '');
    live.textContent = '';
    setTimeout(() => { if (!seq || seq === list.__huiSeq) live.textContent = msg; }, 30);
  }

  // conflictMessage: safely extract the "error" message from a 409 in
  // the one error envelope every route answers ({error: "...", code,
  // reason}). JSON content-type only, ~4 KB max, string message capped
  // ~300 chars; malformed/oversized/empty → '' so the caller falls
  // back to the generic copy.
  async function conflictMessage(res) {
    if (!isJSON(res)) return '';
    try {
      const reader = res.body.getReader(), decoder = new TextDecoder();
      let size = 0, text = '';
      for (;;) {
        const {value, done} = await reader.read();
        if (done) break;
        size += value.length;
        if (size > 4096) { reader.cancel(); return ''; }
        text += decoder.decode(value, {stream: true});
      }
      const message = JSON.parse(text + decoder.decode())?.error;
      return typeof message === 'string' ? message.slice(0, 300) : '';
    } catch { return ''; }
  }

  function position(item, moved) {
    const list = listOf(item);
    announce(list, moved ? 'data-hui-sortable-s-moved' : 'data-hui-sortable-s-position', 0, '',
      { position: rowsOf(list).indexOf(item) + 1, list: attr(list, 'aria-label') });
  }

  // ── Commit + rollback ──────────────────────────────────────────────
  // Drops in quick succession are commits in flight together, settling
  // in any order, and each one sends its list's whole order. So a
  // rollback never goes back to the order its own move started from
  // (that order can hold an earlier move the server never saved): each
  // list keeps the last order the server confirmed, __huiAck, taken
  // from the screen when a move starts with nothing in flight and
  // replaced by every success newer than the one it holds. Whenever
  // the newest commit on a list has failed, the list shows that order:
  // a failure superseded by a newer commit changes nothing, and an
  // older commit that succeeds after the newest failed moves the list
  // to the order it saved. putBack restores one list; in a cross-list
  // move the destination goes first, so the source can take its row
  // back.

  // commit sends a finished move: prev is the rows the moved row's list
  // held before it; src and moved are set for a crossing.
  function commit(dest, prev, src, moved) {
    const lists = src ? [dest, src] : [dest];
    const pres = src ? [rowsOf(dest).filter(r => r !== moved), prev] : [prev];
    lists.forEach((l, i) => { if (!l.__huiN) l.__huiAck = pres[i]; l.__huiN = (l.__huiN || 0) + 1; });
    const sent = lists.map(rowsOf), mine = lists.map(l => (l.__huiSeq = (l.__huiSeq || 0) + 1)), was = attr(dest, VERSION), p = post(dest, moved, was);
    // record notes the outcome on every list the commit sent and
    // reports whether it was the newest on all of them, the one whose
    // outcome is announced.
    const record = ok => lists.map((l, i) => {
      l.__huiN--;
      const latest = mine[i] === l.__huiSeq;
      if (ok && mine[i] > (l.__huiOk || 0)) {
        l.__huiAck = sent[i];
        l.__huiOk = mine[i];
        if (l.__huiRefresh?.seq < mine[i]) delete l.__huiRefresh;
      }
      if (!ok && latest) l.__huiBad = mine[i];
      if (l.__huiBad === l.__huiSeq) {
        const r = l.__huiRefresh;
        if (r) {
          if (kbSrc === l || l.contains(kbGrab)) kbEnd();
          if (i) putBack(l, l.__huiAck);
          delete l.__huiRefresh;
          l.innerHTML = NS._html?.(r.html) ?? r.html;
          if (r.next) l.setAttribute(VERSION, r.next);
          l.__huiAck = rowsOf(l);
          l.__huiOk = r.seq;
          if (!r.msg || r.seq !== l.__huiSeq) announce(l, 'data-hui-sortable-s-conflict-refreshed', l.__huiSeq);
          return false;
        }
        if (ok || latest) putBack(l, l.__huiAck);
      }
      return latest;
    }).every(Boolean);
    const fail = key => { if (record(false) && key) announce(dest, key, mine[0]); };
    p.then(res => {
      // A followed 3xx (an expired session sent the commit to the
      // sign-in page) is another URL's 200, not this commit's: the
      // order was not saved, so it reverts like any failed commit. No
      // navigator hand-off here: the module sits on the shared 3 KB
      // line, and the reverted announcement already says the save
      // failed; the reader's next navigation meets the same redirect.
      if (res?.ok && !res.redirected) {
        const next = was && renewed(res);
        if (next) peers(dest).forEach(peer => { if (attr(peer, VERSION) === was) peer.setAttribute(VERSION, next); });
        record(true);
        NS._inval?.(res);
        announce(dest, 'data-hui-sortable-s-saved');
        return;
      }
      if (res?.status !== 409) return fail('data-hui-sortable-s-reverted');
      if (!was) return fail('data-hui-sortable-s-conflict-reverted');
      const ownsDest = () => mine[0] === dest.__huiSeq, newerAck = () => dest.__huiOk > mine[0];
      conflictMessage(res).then(msg => {
        if (newerAck()) return record(false);
        const crpc = attr(dest, 'data-hui-sortable-conflict');
        // A real server message is the announcement AND an error
        // toast — the live region is visually hidden, so without the
        // toast a sighted reader learns nothing of the conflict. The
        // generic copies never toast, and a message replaces them the
        // way the retired module's finishConflict did.
        // The toast goes through the framework's toast surface: NS.toast
        // once the feedback module is loaded, else the kernel's
        // loadModule('headless-feedback') first, whose promise is cached,
        // so the loaded case costs no round trip. The optional chains
        // short-circuit on a page with no kernel (a bare test page),
        // where the live region stays the always-on surface.
        if (msg && ownsDest()) {
          announce(dest, '', mine[0], msg);
          NS.loadModule?.('headless-feedback').then(() => {
            if (ownsDest()) NS.toast?.({ variant: 'danger', title: msg, ttl: 6000 });
          }, () => {});
        }
        const reverted = !msg && 'data-hui-sortable-s-conflict-reverted';
        if (!crpc || !NS._originOK?.(crpc)) return fail(reverted);
        let next = '';
        NS.fetch(crpc, { credentials: 'same-origin' })
          .then(r => {
            // Same convention as poll.js/rpc.js: an HTTP error must
            // reach the rejection, never the innerHTML mount — an error
            // body reflects the request URL and would replace live page
            // markup with reflected output. A followed 3xx is another
            // URL's markup (a sign-in page), never the rows.
            if (!r.ok || r.redirected) throw 0;
            next = renewed(r);
            return r.text();
          })
          .then(html => {
            if (!newerAck() && !(dest.__huiRefresh?.seq > mine[0])) dest.__huiRefresh = { seq: mine[0], html, next, msg };
            record(false);
          }, () => fail(reverted));
      });
    }, () => fail('data-hui-sortable-s-reverted'));
  }

  // settle commits a finished move when it changed anything: item is
  // the moved row, src the list it left, prev that list's rows before.
  function settle(item, src, prev) {
    const dest = listOf(item);
    if (!dest) return;
    const crossed = dest !== src;
    const changed = crossed || prev.indexOf(item) !== rowsOf(dest).indexOf(item);
    if (!attr(dest, RPC)) {
      if (changed && attr(dest, FIELD)) {
        src.__huiInitial ??= prev;
        const input = item.lastElementChild;
        if (crossed) {
          dest.__huiInitial ??= rowsOf(dest).filter(row => row !== item);
          input.name = attr(dest, FIELD);
        }
        for (const type of ['input', 'change']) input.dispatchEvent(new Event(type, { bubbles: true }));
      }
      position(item, crossed);
    } else if (crossed) commit(dest, prev, src, item);
    else if (changed) commit(dest, prev);
  }

  doc.addEventListener('reset', ev => queueMicrotask(() => {
    if (ev.defaultPrevented) return;
    if (kbGrab && scope(kbSrc) === ev.target) kbEnd();
    for (const list of ev.target.querySelectorAll('[data-hui-sortable-name]')) putBack(list, list.__huiInitial);
  }));

  // putBack undoes a live move: every row of the source list returns
  // to its old place, the moved row included wherever it went. A row
  // the keyboard holds stays held and focused, and its grab now
  // cancels to this order, not to one the server has refused since.
  function putBack(src, prev) {
    const k = doc.activeElement;
    if (src === kbSrc) kbPrev = prev;
    for (const row of prev || []) {
      if (attr(src, FIELD)) row.lastElementChild.name = attr(src, FIELD);
      src.append(row);
    }
    if (doc.activeElement !== k) k.focus();
  }

  // ── Keyboard ───────────────────────────────────────────────────────
  // kbKey: the focused control, the row or an interactive list's grip button.
  let kbGrab, kbKey, kbPrev, kbSrc; // kbPrev: the source list's rows at grab

  // kbEnd ends the grab: keep commits the move, else it reverts and
  // says so.
  function kbEnd(keep) {
    const t = kbGrab, k = kbKey;
    t.classList.remove('is-grabbed');
    // An interactive list's grip says with aria-pressed that it holds the row.
    if (k !== t) k.ariaPressed = false;
    if (keep) settle(t, kbSrc, kbPrev);
    else putBack(kbSrc, kbPrev), announce(listOf(t), 'data-hui-sortable-s-cancelled');
    kbGrab = kbKey = kbPrev = kbSrc = null;
  }

  // A grabbed row whose control loses focus (Tab away, a click
  // elsewhere) is cancelled the way Escape cancels it. The check waits
  // a microtask: an arrow move re-inserts the row, which can blur its
  // control, and the handler focuses it again straight after.
  doc.addEventListener('focusout', ev => {
    if (ev.target === kbKey) queueMicrotask(() => {
      if (kbGrab && doc.activeElement !== kbKey) kbEnd();
    });
  });

  doc.addEventListener('keydown', ev => {
    if (ev.isComposing || ev.keyCode === 229 || NS._modKey?.(ev)) return;
    // The control is the row itself, or in an interactive list the
    // row's grip button (only that grip can take focus); keys on
    // anything else in the row are that element's own.
    const k = ev.target, t = k.closest?.('[data-hui-sortable-item]'), key = ev.key;
    if (!t || (k !== t && !k.hasAttribute('data-hui-sortable-grip'))) return;

    // Enter is the grip button's key too; on a listbox row it is not.
    if (key === ' ' || (key === 'Enter' && k !== t)) {
      ev.preventDefault();
      // No grab starts under a held pointer drag: it would outlive the
      // drop and its Escape would revert the committed move.
      if (NS._sortable.dragging) return;
      if (kbGrab === t) { kbEnd(true); return; }
      // A grab still held on another row is cancelled first, so the
      // next drop commits only its own move.
      if (kbGrab) kbEnd();
      kbGrab = t;
      kbKey = k;
      kbSrc = listOf(t);
      kbPrev = rowsOf(kbSrc);
      t.classList.add('is-grabbed');
      if (k !== t) k.ariaPressed = true;
      announce(kbSrc, 'data-hui-sortable-s-grabbed', 0, '', { label: attr(k, 'aria-label') });
      return;
    }

    if (key === 'Escape' && kbGrab === t) {
      ev.preventDefault();
      kbEnd();
      return;
    }

    if (kbGrab !== t) return;

    if (key === 'ArrowUp' || key === 'ArrowDown') {
      ev.preventDefault();
      const sib = key === 'ArrowUp' ? t.previousElementSibling : t.nextElementSibling;
      if (!sib?.hasAttribute('data-hui-sortable-item')) return;
      sib[key === 'ArrowUp' ? 'before' : 'after'](t);
      k.focus();
      position(t);
      return;
    }

    if (key === 'ArrowLeft' || key === 'ArrowRight') {
      ev.preventDefault();
      const list = listOf(t), cols = peers(list, t), idx = cols.indexOf(list);
      // The columns run in document order along the inline axis: in a
      // right-to-left board the next column sits on the left, so the
      // arrows follow the screen, as the tabs and the carousel do.
      const target = cols[idx + ((key === 'ArrowRight') === (getComputedStyle(list).direction !== 'rtl') ? 1 : -1)];
      if (!target) return;
      target.append(t);
      k.focus();
      position(t, true);
      return;
    }
  });

  // The listeners are document-level and delegated, so markup that
  // arrives after load (a conflict refresh, an island swap) needs no
  // per-root pass; the scanner exists because the kernel's contract
  // hands every inserted subtree to the module.
  // The pointer drag (headless-sortabledrag, which requires this
  // module) ends its drags through the same commit and announcements.
  NS._sortable = { settle, announce, listOf, rowsOf, peers, cancelGrab: () => kbGrab && kbEnd() };
  NS._moduleScanners ||= {};
  NS._moduleScanners[NAME] = () => {};
})();
