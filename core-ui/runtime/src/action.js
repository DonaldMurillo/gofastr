// action.js: the optimistic mutation machine, written once.
// half they shared: a same-origin mutation request with the CSRF
(() => {
  'use strict';
  const NS = window.__gofastr = window.__gofastr || {};

  // request performs the mutation. It resolves true on a 2xx, false on
  // a non-2xx, a network error, a refused origin or an empty URL, and
  function request(url, method) {
    if (!url) return Promise.resolve(false);
    if (!NS._originOK || !NS._originOK(url)) return Promise.resolve(false);
    // A static export has no server: say so through the page's toast
    // stack (the fallback when it has none) and send no request.
    if (document.documentElement.hasAttribute('data-cui-static')) {
      NS._toastOrFallback?.({ title: NS.say('runtime.needs_server', 'Needs the Go server.') });
      return Promise.resolve(false);
    }
    // CSRF: forward the page's <meta name="csrf-token"> as X-CSRF-Token
    // on every state-changing fetch, the contract hard rule 10 states.
    const headers = { Accept: 'application/json' };
    const meta = document.querySelector('meta[name="csrf-token"]');
    const token = meta && meta.getAttribute('content');
    if (token) headers['X-CSRF-Token'] = token;
    method = (method || 'POST').toUpperCase();
    // The page the action runs on, read before the request (the URL
    // may have moved by the time it answers). No router (an embed), no
    const ranOn = NS.invalidate && NS._unlocalize(location.pathname) + location.search;
    return NS.fetch(NS._lp?.(url) ?? url, {
      method,
      credentials: 'same-origin',
      headers,
    }).then((res) => {
      if (res.redirected) {
        try {
          const to = NS._followed?.(res, '');
          if (to) NS.navigate(to, { force: true });
        } catch (_) {}
        return false;
      }
      if (!res.ok) return false;
      if (NS._inval) NS._inval(res);
      // As src/rpc.js: the write staled the cached copy of the page it
      // ran on, which Back would replay with the pre-action state.
      if (ranOn && method !== 'GET') NS.invalidate(ranOn);
      return true;
    }, () => false);
  }

  // Per-element state. The spec is kept in a WeakMap so a button that
  // leaves the DOM takes its state with it, and binding twice is a
  const specs = new WeakMap();
  const bound = new WeakSet();
  // Group members, keyed by group name. A Map of Sets rather than a
  // document scan on every commit: the registry is the truth about what
  // gofastr:navigate (see the handler below), so a group navigated away
  const groups = new Map();

  // setState paints one state. idle and done are the two label parts
  // (elements, from the spec): done is shown for pending and committed
  function setState(el, spec, state) {
    if (state === 'pending' && !el.style.getPropertyValue('--cui-action-min-w')) {
      const w = el.getBoundingClientRect().width;
      if (w > 0) el.style.setProperty('--cui-action-min-w', w + 'px');
    }
    el.setAttribute('data-state', state);
    if (spec.idle && spec.done) {
      if (state === 'pending' || state === 'committed') {
        spec.idle.setAttribute('hidden', '');
        spec.done.removeAttribute('hidden');
      } else {
        spec.idle.removeAttribute('hidden');
        spec.done.setAttribute('hidden', '');
      }
    }
    if (state === 'idle') el.style.removeProperty('--cui-action-min-w');
    if (state === 'pending') {
      el.setAttribute('aria-busy', 'true');
    } else {
      el.removeAttribute('aria-busy');
    }
    if (spec.pressed) el.setAttribute('aria-pressed', state === 'committed' ? 'true' : 'false');
  }

  // revokeGroupSiblings flips every other committed member of the group
  // back to idle, with no second request: the server stays the source
  function revokeGroupSiblings(group, except) {
    const revoked = [];
    const members = groups.get(group);
    if (!members) return revoked;
    for (const other of members) {
      if (!other.isConnected) {
        members.delete(other);
        continue;
      }
      if (other === except) continue;
      if (other.getAttribute('data-state') === 'committed') {
        setState(other, specs.get(other), 'idle');
        revoked.push(other);
      }
    }
    if (members.size === 0) groups.delete(group);
    return revoked;
  }

  // stillGrouped reports whether el is still a member of its group in
  // the document: a settlement that arrives after an island swap
  function stillGrouped(spec, el) {
    if (!spec.group || !el.isConnected) return false;
    const members = groups.get(spec.group);
    return !!members && members.has(el);
  }

  // bind attaches the lifecycle, once per element.
  function bind(el, spec) {
    if (bound.has(el)) return;
    bound.add(el);
    specs.set(el, spec);
    if (spec.group) {
      let members = groups.get(spec.group);
      if (!members) {
        members = new Set();
        groups.set(spec.group, members);
      }
      members.add(el);
    }
    el.addEventListener('click', (ev) => {
      ev.preventDefault();
      const state = el.getAttribute('data-state') || 'idle';
      if (state === 'pending') return;
      // A new click cancels any rollback timer a previous error
      // scheduled. Without this, error → click again → pending → the
      if (el.__fuiRollbackTimer) {
        clearTimeout(el.__fuiRollbackTimer);
        el.__fuiRollbackTimer = null;
      }
      if (state === 'committed') {
        if (spec.untoggle === undefined) return;
        setState(el, spec, 'pending');
        el.dispatchEvent(new CustomEvent('action:untoggle', { bubbles: true }));
        // No rolled-back event on a failed untoggle: the state simply
        // stays where it was (committed), because the revert was
        const settled = spec.untoggle ? request(spec.untoggle, spec.method) : Promise.resolve(true);
        settled.then((ok) => {
          setState(el, spec, ok ? 'idle' : 'committed');
          // A refused untoggle returns this member to committed, and a
          // sibling may have committed inside the same round trip
          if (!ok && stillGrouped(spec, el)) revokeGroupSiblings(spec.group, el);
        });
        return;
      }
      // idle or error: commit.
      setState(el, spec, 'pending');
      const revoked = spec.group ? revokeGroupSiblings(spec.group, el) : [];
      el.dispatchEvent(new CustomEvent('action:start', { bubbles: true }));
      request(spec.endpoint, spec.method).then((ok) => {
        if (ok) {
          setState(el, spec, 'committed');
          el.dispatchEvent(new CustomEvent('action:committed', { bubbles: true }));
          // Two members of one group clicked inside one round trip both
          // get here: the re-entry guard is per element and the
          if (stillGrouped(spec, el)) revokeGroupSiblings(spec.group, el);
          return;
        }
        // The server refused the new member, so the sibling it
        // displaced is still the committed one: put it back, unless
        const members = groups.get(spec.group);
        if (members) for (const m of members) {
          if (m !== el && m.isConnected && m.getAttribute('data-state') === 'committed') revoked.length = 0;
        }
        for (const other of revoked) {
          if (other.isConnected && other.getAttribute('data-state') === 'idle') {
            setState(other, specs.get(other), 'committed');
          }
        }
        setState(el, spec, 'error');
        el.dispatchEvent(new CustomEvent('action:rolled-back', { bubbles: true }));
        // After the failure settles (~600ms, the length of the shake
        // the stylesheet plays on [data-state="error"]), return to
        el.__fuiRollbackTimer = setTimeout(() => {
          el.__fuiRollbackTimer = null;
          setState(el, spec, 'idle');
        }, 600);
      });
    });
  }

  // A group whose members all left the document is dropped on the
  // kernel's client-navigation event. The revoke pass prunes too, but it
  window.addEventListener('gofastr:navigate', () => {
    for (const [name, members] of groups) {
      for (const el of members) {
        if (!el.isConnected) members.delete(el);
      }
      if (members.size === 0) groups.delete(name);
    }
  });

  // _groupCount is test-only: how many group keys the registry still
  // holds. Nothing in the module or the kernel reads it; the retention
  NS.action = { request, bind, _groupCount: () => groups.size };
  (NS.loadedModules = NS.loadedModules || {}).action = true;
})();
