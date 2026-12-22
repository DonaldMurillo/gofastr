importScripts('/local/wasm_exec.js');
// An empty disk: Go sees "no such file" instead of "not implemented".
for (const op of ['open', 'stat', 'lstat', 'readdir', 'readlink', 'unlink'])
  globalThis.fs[op] = (...a) => a.at(-1)(Object.assign(new Error('ENOENT'), { code: 'ENOENT' }));
const CACHE = 'local-app-1';
let booting;
function boot() {
  return booting ??= (async () => {
    const t0 = performance.now();
    const c = await caches.open(CACHE);
    const res = (await c.match('/local/app.wasm')) || await fetch('/local/app.wasm');
    const go = new Go();
    const { instance } = await WebAssembly.instantiateStreaming(res, go.importObject);
    const t1 = performance.now();
    const ready = new Promise((ok) => { self.__localReady = ok; });
    go.run(instance).then(() => { booting = undefined; });
    const serve = await ready;
    self.__boot = { instantiate: Math.round(t1 - t0), app: Math.round(performance.now() - t1) };
    console.log('boot', JSON.stringify(self.__boot));
    console.log('boot memory MB', Math.round(instance.exports.mem.buffer.byteLength / 1048576));
    return serve;
  })();
}
self.addEventListener('install', (e) => e.waitUntil((async () => {
  const c = await caches.open(CACHE);
  await c.addAll(['/local/app.wasm']);
  await self.skipWaiting();
})()));
self.addEventListener('activate', (e) => e.waitUntil(boot().then(() => self.clients.claim())));
self.addEventListener('message', (e) => e.waitUntil(boot().then(() => self.__localSync()).then((r) => e.ports[0].postMessage(r))));
self.addEventListener('fetch', (e) => {
  const u = new URL(e.request.url);
  if (u.origin !== location.origin || u.pathname.startsWith('/local/') || u.pathname === '/local-worker.js') return;
  e.respondWith(boot().then((serve) => serve(e.request)));
});
