// Runs on every page of an app with battery/localfirst. It installs the
// browser copy for someone signed in and has it sync while a page is open; the
// copy only runs while a request is waiting on it.
(() => {
  "use strict";
  const worker = navigator.serviceWorker, path = "/__gofastr/localfirst", script = "/sw.js";
  if (!worker) return;
  const hostFetch = (u, i) => ((window.__gofastr && window.__gofastr.fetch) || fetch)(u, i);
  // An app can have had another service worker before, such as WithPWA's.
  const isCopy = (w) => !!w && new URL(w.scriptURL).pathname === script;
  let busy = false;
  const sync = () => {
    if (busy || !isCopy(worker.controller) || document.hidden) return;
    busy = true;
    hostFetch(path + "/sync", {method: "POST"}).catch(() => {}).finally(() => { busy = false; });
  };
  const install = async () => {
    const has = await worker.getRegistration();
    if (has && [has.installing, has.waiting, has.active].some(isCopy)) return;
    const who = await (await hostFetch(path)).json();
    if (!who.user) return;
    const G = window.__gofastr;
    await worker.register(G && G._scriptURL ? G._scriptURL(script) : script);
  };
  const begin = () => {
    if (!isCopy(worker.controller)) install().catch((err) => console.warn("localfirst: the browser copy was not installed:", err));
  };
  worker.addEventListener("controllerchange", sync);
  document.addEventListener("visibilitychange", sync);
  window.addEventListener("online", sync);
  window.addEventListener("gofastr:navigate", begin); // somebody can have signed in
  setInterval(sync, EVERY_MS);
  begin();
  sync();
})();
