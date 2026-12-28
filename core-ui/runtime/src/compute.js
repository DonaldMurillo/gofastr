// GoFastr runtime module, Web Worker + WebAssembly compute assets.
(() => {
  'use strict';

  const NS = window.__gofastr = window.__gofastr || {};
  const manifest = (() => {
    try {
      const el = document.getElementById('gofastr-compute-assets');
      const parsed = el ? JSON.parse(el.textContent || '{}') : null;
      return parsed && typeof parsed === 'object' ? parsed : {};
    } catch (_) {
      return {};
    }
  })();
  const workers = Object.create(null);
  const listeners = Object.create(null);
  let nextID = 0;
  const TIMEOUT_MS = 30000;
  const MAX_TIMEOUT_MS = 2147483647;

  const entryFor = (name, kind) => {
    if (typeof name !== 'string' ||
        !Object.prototype.hasOwnProperty.call(manifest, name) ||
        !manifest[name] || !manifest[name][kind]) {
      const label = kind === 'js' ? 'worker' : (kind === 'wasm' ? 'WASM asset' : 'asset filesystem');
      throw new Error('unknown compute ' + label + ': ' + name);
    }
    return manifest[name];
  };

  const assetURL = (name, extension, hash) =>
    '/__gofastr/compute/' + encodeURIComponent(name) + '.' + extension + '?v=' + encodeURIComponent(hash);

  const cleanupPending = (pending) => {
    if (pending.timer) {
      clearTimeout(pending.timer);
      pending.timer = 0;
    }
    if (pending.offAbort) {
      pending.offAbort();
      pending.offAbort = null;
    }
  };

  const failWorker = (name, error, expected) => {
    const record = workers[name];
    if (!record || (expected && record !== expected)) return;
    delete workers[name];
    record.worker.onmessage = null;
    record.worker.onerror = null;
    record.worker.onmessageerror = null;
    record.worker.terminate();
    record.pending.forEach((pending) => {
      cleanupPending(pending);
      pending.reject(error);
    });
    record.pending.clear();
  };

  const emitEvent = (name, eventName, data) => {
    const set = listeners[name];
    if (!set || !set.size) return;
    for (const fn of Array.from(set)) {
      try {
        fn(eventName, data);
      } catch (_) {}
    }
  };

  const workerFor = (name) => {
    if (workers[name]) return workers[name];
    const entry = entryFor(name, 'js');
    const url = assetURL(name, 'js', entry.js);
    const worker = entry.module
      ? new Worker(NS._scriptURL?.(url) ?? url, { type: 'module' })
      : new Worker(NS._scriptURL?.(url) ?? url);
    const record = { worker: worker, entry: entry, pending: new Map() };
    workers[name] = record;

    worker.onmessage = (event) => {
      if (workers[name] !== record) return;
      const message = event.data;
      if (!message || typeof message !== 'object') return;
      if (Object.prototype.hasOwnProperty.call(message, 'id') && record.pending.has(message.id)) {
        const pending = record.pending.get(message.id);
        if (Object.prototype.hasOwnProperty.call(message, 'ok')) {
          record.pending.delete(message.id);
          cleanupPending(pending);
          if (message.ok) {
            pending.resolve(message.result);
          } else {
            pending.reject(new Error(typeof message.error === 'string' ? message.error : 'compute task failed'));
          }
          return;
        }
        if (Object.prototype.hasOwnProperty.call(message, 'progress') && typeof pending.onProgress === 'function') {
          try {
            pending.onProgress(message.progress);
          } catch (_) {}
        }
        return;
      }
      if (typeof message.event === 'string') {
        emitEvent(name, message.event, message.data);
      }
    };
    const onWorkerError = (event) => {
      if (event && event.preventDefault) event.preventDefault();
      const detail = event && event.message ? ': ' + event.message : '';
      failWorker(name, new Error('compute worker failed: ' + name + detail), record);
    };
    worker.onerror = onWorkerError;
    worker.onmessageerror = onWorkerError;
    return record;
  };

  const resolveTimeout = (entry, opts) => {
    if (opts.timeoutMs !== undefined) {
      if (typeof opts.timeoutMs !== 'number' || !Number.isFinite(opts.timeoutMs) || opts.timeoutMs < 0 || opts.timeoutMs > MAX_TIMEOUT_MS) {
        throw new Error('compute task timeoutMs must be a finite number between 0 and ' + MAX_TIMEOUT_MS);
      }
      return opts.timeoutMs;
    }
    if (typeof entry.timeoutMs === 'number' && Number.isFinite(entry.timeoutMs) && entry.timeoutMs >= 0) {
      return Math.min(entry.timeoutMs, MAX_TIMEOUT_MS);
    }
    return TIMEOUT_MS;
  };

  NS.compute = {
    task(workerName, fn, payload, opts) {
      return new Promise((resolve, reject) => {
        const options = opts && typeof opts === 'object' ? opts : {};
        const signal = options.signal || null;
        if (signal && signal.aborted) {
          reject(new Error('compute task aborted: ' + workerName));
          return;
        }
        let record;
        let timeoutMs;
        try {
          const entry = entryFor(workerName, 'js');
          timeoutMs = resolveTimeout(entry, options);
          if (options.transfer !== undefined && !Array.isArray(options.transfer)) {
            throw new Error('compute task transfer must be an array');
          }
          record = workerFor(workerName);
        } catch (error) {
          reject(error);
          return;
        }
        const id = ++nextID;
        const onProgress = typeof options.onProgress === 'function' ? options.onProgress : null;
        const pending = { resolve: resolve, reject: reject, timer: 0, onProgress: onProgress, offAbort: null };
        record.pending.set(id, pending);
        if (signal && typeof signal.addEventListener === 'function') {
          const onAbort = () => {
            if (!record.pending.delete(id)) return;
            cleanupPending(pending);
            reject(new Error('compute task aborted: ' + workerName));
          };
          signal.addEventListener('abort', onAbort, { once: true });
          pending.offAbort = () => signal.removeEventListener('abort', onAbort);
        }
        if (timeoutMs > 0) {
          pending.timer = setTimeout(() => {
            failWorker(workerName, new Error('compute task timed out: ' + workerName), record);
          }, timeoutMs);
        }
        try {
          const msg = { id: id, fn: fn, payload: payload };
          if (options.transfer && options.transfer.length > 0) {
            record.worker.postMessage(msg, options.transfer);
          } else {
            record.worker.postMessage(msg);
          }
        } catch (error) {
          record.pending.delete(id);
          cleanupPending(pending);
          reject(error);
        }
      });
    },

    on(workerName, handler) {
      if (typeof workerName !== 'string' || typeof handler !== 'function') {
        throw new TypeError('compute.on requires a worker name and listener function');
      }
      const set = listeners[workerName] || (listeners[workerName] = new Set());
      set.add(handler);
      return () => {
        const cur = listeners[workerName];
        if (!cur) return;
        cur.delete(handler);
        if (cur.size === 0) delete listeners[workerName];
      };
    },

    workerURL(name) {
      const entry = entryFor(name, 'js');
      return assetURL(name, 'js', entry.js);
    },

    wasmURL(name) {
      const entry = entryFor(name, 'wasm');
      return assetURL(name, 'wasm', entry.wasm);
    },

    assetBase(name) {
      entryFor(name, 'fs');
      return '/__gofastr/compute/' + encodeURIComponent(name) + '/';
    },

    dispose(workerName) {
      failWorker(workerName, new Error('compute worker disposed: ' + workerName));
    },
  };

  (NS.loadedModules = NS.loadedModules || {}).compute = true;
})();
