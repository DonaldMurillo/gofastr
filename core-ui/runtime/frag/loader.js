  function _runScanners(root) {
    for (const name in _G._moduleScanners) {
      if (_isModuleLoaded(name)) try { _G._moduleScanners[name](root); } catch (_) {}
    }
  }

  // Module loader: caches Promise per name, loads declared requirements first,
  // resolves only on registration (loadedModules[name] own truthy).
  const _moduleManifest = _manifest('runtime-modules') || {};
  const _modulePromises = new Map();
  function _isModuleLoaded(name) {
    const lm = _G.loadedModules;
    return lm && own(lm, name) && lm[name];
  }
  function loadModule(name) {
    if (_isModuleLoaded(name)) return Promise.resolve();
    const cached = _modulePromises.get(name);
    if (cached) return cached;
    const modPromise = new Promise((resolve, reject) => {
      if (!/^[\w-]+$/.test(name)) return reject(new Error('module failed'));
      const v = _moduleManifest[name] || '';
      const url = '/__gofastr/runtime/' + name + '.js' + (v ? '?v=' + v : '');
      const reqs = _registered.find((m) => m.name === name)?.requires || [];
      let pl;
      if (reqs.length) {
        pl = document.createElement('link');
        pl.rel = 'preload';
        pl.as = 'script';
        pl.href = url;
        document.head.appendChild(pl);
      }
      const failed = () => {
        pl?.remove();
        _modulePromises.delete(name);
        reject(new Error('module failed'));
      };
      Promise.all(reqs.map(loadModule)).then(() => {
        const s = document.createElement('script');
        s.src = _scriptURL(url);
        s.onload = () => {
          pl?.remove();
          if (_isModuleLoaded(name)) return resolve();
          _modulePromises.delete(name);
          reject(new Error('module failed to register'));
        };
        s.onerror = failed;
        document.head.appendChild(s);
      }, failed);
    });
    _modulePromises.set(name, modPromise);
    return modPromise;
  }

  const _E = (m, el, a, b) => (typeof Element === 'function' ? (el instanceof Element ? Element.prototype[m] : null) : el?.[m])?.call(el, a, b);
  // Registered behaviour descriptors from /__gofastr/manifest.js or inline #gofastr-behaviors.
  const _registered = (() => {
    try {
      const o = _manifest('behaviors') || {};
      return Object.entries(o).map(([n, v]) => ({
        name: n,
        selector: v.s.join(','),
        idle: !!v.i,
        requires: v.r || [],
        interactions: (v.x || []).filter((y) => y?.event),
      }));
    } catch (_) {
      return [];
    }
  })();

  function _scanForModules(root) {
    const scope = root?.querySelectorAll ? root : D;
    for (const { name, selector, idle } of _moduleMarkers.concat(_registered)) {
      if (name === 'rpc' && document.__fuiStaticDispatch) continue;
      if (_isModuleLoaded(name)) continue;
      if (!(scope.matches?.(selector) || scope.querySelector(selector))) continue;
      const load = () => loadModule(name).catch(() => {});
      idle ? (window.requestIdleCallback || setTimeout)(load) : load();
    }
  }
