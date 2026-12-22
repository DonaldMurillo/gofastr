// Runs on every page of an app with battery/localfirst. It installs the
// browser copy for someone signed in and has it sync while a page is open; the
// copy only runs while a request is waiting on it.
(() => {
  "use strict";
  const worker = navigator.serviceWorker, path = "/__gofastr/localfirst";
  if (!worker) return;
  let busy = false;
  const sync = () => {
    if (busy || !worker.controller || document.hidden) return;
    busy = true;
    fetch(path + "/sync", {method: "POST"}).catch(() => {}).finally(() => { busy = false; });
  };
  const install = async () => {
    if (await worker.getRegistration()) return;
    const who = await (await fetch(path)).json();
    if (!who.user) return;
    const G = window.__gofastr;
    await worker.register(G && G._scriptURL ? G._scriptURL("/sw.js") : "/sw.js");
  };
  worker.addEventListener("controllerchange", sync);
  document.addEventListener("visibilitychange", sync);
  window.addEventListener("online", sync);
  setInterval(sync, EVERY_MS);
  if (worker.controller) sync();
  else install().catch((err) => console.warn("localfirst: the browser copy was not installed:", err));
})();
