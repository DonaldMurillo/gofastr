// The service worker of an app built with gofastr build --target browser. It
// answers every request of its origin from the app, which keeps its files in
// IndexedDB. The build puts gofastrBuild, the names of the files it wrote and
// the app's environment, ahead of this.
const gofastrCacheName = "gofastr-" + gofastrBuild.id;

function gofastrOpenDB() {
  return new Promise((resolve, reject) => {
    const open = indexedDB.open("gofastr", 1);
    open.onupgradeneeded = () => {
      open.result.createObjectStore("files", {keyPath: "id"});
      open.result.createObjectStore("sectors");
      open.result.createObjectStore("meta");
    };
    open.onsuccess = () => resolve(open.result);
    open.onerror = () => reject(open.error);
  });
}

// gofastrBrowserStore loads the app's files and takes the epoch: a write by
// the worker that held it before is refused from then on, so an old version
// still running cannot overwrite what this one saves.
async function gofastrBrowserStore(db) {
  const every = (id, from) => IDBKeyRange.bound([id, from], [id, Infinity]);
  const begin = () => {
    const tx = db.transaction(["files", "sectors", "meta"], "readwrite", {durability: "strict"});
    return {tx, files: tx.objectStore("files"), sectors: tx.objectStore("sectors"), meta: tx.objectStore("meta")};
  };
  const finished = (tx, why = () => tx.error) => new Promise((resolve, reject) => {
    tx.oncomplete = () => resolve();
    tx.onabort = () => reject(why() || new Error("the browser refused to save"));
  });

  const {tx, files, sectors, meta} = begin();
  const loaded = {files: [], meta: new Map(), sectors: new Map()};
  let epoch = 1;
  meta.openCursor().onsuccess = ({target: {result: cursor}}) => {
    if (cursor) {
      loaded.meta.set(cursor.key, cursor.value);
      cursor.continue();
      return;
    }
    epoch = (loaded.meta.get("epoch") || 0) + 1;
    meta.put(epoch, "epoch");
  };
  files.getAll().onsuccess = ({target}) => (loaded.files = target.result);
  const keys = sectors.getAllKeys(), values = sectors.getAll();
  values.onsuccess = () => keys.result.forEach(([id, i], at) => {
    if (!loaded.sectors.has(id)) loaded.sectors.set(id, new Map());
    loaded.sectors.get(id).set(i, values.result[at]);
  });
  await finished(tx);

  const guarded = (change) => {
    const t = begin();
    let taken = false;
    t.meta.get("epoch").onsuccess = ({target}) => {
      if (target.result === epoch) return;
      taken = true;
      t.tx.abort();
    };
    change(t);
    return finished(t.tx, () => taken ? new Error("another copy of the app took over its files") : t.tx.error);
  };
  return {
    meta: loaded.meta,
    files: loaded.files.map((f) => ({...f, sectors: loaded.sectors.get(f.id)})),
    putMeta: (key, value) => guarded((t) => t.meta.put(value, key)),
    write: (change) => guarded((t) => {
      for (const id of change.dropped) {
        t.files.delete(id);
        t.sectors.delete(every(id, 0));
      }
      for (const {sectors: changed, keep, ...file} of change.files) {
        if (keep !== undefined) t.sectors.delete(every(file.id, keep));
        for (const [i, data] of changed) t.sectors.put(data, [file.id, i]);
        t.files.put(file);
      }
    }),
  };
}

async function gofastrAsset(name) {
  const cache = await caches.open(gofastrCacheName);
  let found = await cache.match(name);
  if (!found) {
    found = await fetch(name);
    if (!found.ok) throw new Error(`${name} answered ${found.status}`);
    await cache.put(name, found.clone());
  }
  return found;
}
const gofastrModule = async (name) => {
  const packed = await gofastrAsset(name);
  const body = packed.body.pipeThrough(new DecompressionStream("gzip"));
  return WebAssembly.compileStreaming(new Response(body, {headers: {"Content-Type": "application/wasm"}}));
};

let gofastrRunning = null;
function gofastrStart() {
  gofastrRunning ||= (async () => {
    const [app, sqliteModule, db] = await Promise.all([gofastrModule(gofastrBuild.app), gofastrModule(gofastrBuild.sqlite), gofastrOpenDB()]);
    const store = await gofastrBrowserStore(db);
    let made = null;
    const secret = gofastrSecret(store.meta.get("secret"), (s) => (made = store.putMeta("secret", s)));
    await made;
    const port = location.port || (location.protocol === "https:" ? "443" : "80");
    const running = await gofastrBoot({
      host: "browser", app, sqliteModule, store,
      env: {GOFASTR_SECRET: secret, ...gofastrBuild.env},
      address: `${location.hostname}:${port}`,
      onStop: () => {
        gofastrRunning = null;
        db.close();
      },
    });
    running.cookies = gofastrCookies(store.meta.get("cookies"), (jar) => store.putMeta("cookies", jar), self.cookieStore);
    return running;
  })().catch((err) => {
    gofastrRunning = null;
    throw err;
  });
  return gofastrRunning;
}

// gofastrOnward holds where the pages just answered send the visitor by
// themselves, with a Refresh header.
const gofastrOnward = new Set();
const gofastrAddress = (url) => url.origin + url.pathname + url.search;

// gofastrSite is the Sec-Fetch-Site the browser would send. It adds that
// header after this worker, so the app would otherwise not see one. Only a
// page of this origin sends anything but a navigation here, and a navigation
// is told apart by its referrer, which gofastrAnswer has the app's pages send.
// One without a referrer is the visitor's own unless its policy says that a
// page left it out. That page is taken for the app's if the tab showed one of
// the app's, but not for a form, as another site can hold the tab.
async function gofastrSite(request, shown) {
  if (request.mode !== "navigate") return "same-origin";
  const from = request.referrer && request.referrer !== "about:client" ? new URL(request.referrer).origin : "";
  if (from === location.origin) return "same-origin";
  if (from || request.method !== "GET") return "cross-site";
  if (request.referrerPolicy !== "no-referrer" && request.referrerPolicy !== "same-origin") return "none";
  const sentOn = gofastrOnward.delete(gofastrAddress(new URL(request.url)));
  return sentOn || shown && await self.clients.get(shown) ? "same-origin" : "cross-site";
}

// gofastrPage has a page name itself as the referrer to its own origin, which
// gofastrSite needs. same-origin tells other sites no more than no-referrer does.
function gofastrPage(body, status, headers) {
  if (headers.get("referrer-policy") === "no-referrer") headers.set("referrer-policy", "same-origin");
  return new Response(body, {status, headers});
}

// gofastrWithoutOurs is request as the server gets it, without the headers only
// this worker may set. Only a script can have sent one, and a script does not
// send a navigation.
function gofastrWithoutOurs(request) {
  const ours = ["x-gofastr-page", "x-gofastr-answered"].filter((name) => request.headers.has(name));
  if (!ours.length) return request;
  return gofastrWithHeaders(request, (headers) => ours.forEach((name) => headers.delete(name)));
}

function gofastrWithHeaders(request, change) {
  const headers = new Headers(request.headers), {referrer, referrerPolicy} = request;
  change(headers);
  const init = {headers, referrer, referrerPolicy};
  // A beacon's mode allows few headers. Every address here is of this origin.
  if (request.mode === "no-cors") init.mode = "same-origin";
  return new Request(request, init);
}

// gofastrTell posts to the app's path to whether a request it passed on may
// have changed this browser's cookies. One that failed did not if it follows no
// redirect, as a visit does not, and nobody stopped it.
async function gofastrTell(to, request, sent) {
  const answered = sent || request.redirect !== "manual" || request.signal.aborted;
  const running = await gofastrStart(); // the app that asked can have stopped since
  const heard = await running.handle({
    method: "POST", url: new URL(to, location.origin).href, headers: [["x-gofastr-answered", answered ? "yes" : "no"]], body: null,
  });
  await heard.body?.cancel();
}

// page is the id the browser gives the page a request comes from, or the one a
// navigation makes, and shown the one it replaces. The app can only trust what
// is added here because a sent one is dropped.
async function gofastrAnswer(request, page, shown) {
  const url = new URL(request.url);
  // The app's own worker for offline pages would replace this one.
  if (url.pathname === "/__gofastr/pwa/register.js") return new Response("", {headers: {"Content-Type": "text/javascript"}});
  const site = await gofastrSite(request, shown);
  const running = await gofastrStart();
  const reads = request.method === "GET" || request.method === "HEAD";
  let asked = gofastrWithoutOurs(reads ? request : request.clone());
  const added = {
    "x-gofastr-page": page,
    "x-gofastr-answered": "",
    cookie: await running.cookies.header(url.pathname, site, request.method === "GET" && request.destination === "document"),
    "sec-fetch-site": site,
    "sec-fetch-mode": request.mode,
    "sec-fetch-dest": request.destination || "empty",
    referer: request.referrer === "about:client" ? "" : request.referrer,
    origin: reads ? "" : request.headers.get("origin") || (site === "same-origin" ? location.origin : "null"),
  };
  const headers = [...request.headers].filter(([name]) => !(name in added)).concat(Object.entries(added).filter(([, value]) => value));
  const answer = await running.handle({
    method: request.method, url: request.url, headers, signal: request.signal,
    body: reads ? null : new Uint8Array(await request.arrayBuffer()),
  });
  if (answer.passOn && answer.csrf) asked = gofastrWithHeaders(asked, (headers) => headers.set("x-csrf-token", answer.csrf));
  // A failed fetch means there is no connection, which the app's own answer is for.
  const sent = answer.passOn && await fetch(asked).catch(() => null);
  // The app hears of it before the page can act on the answer, which the page
  // gets even if the app has stopped.
  if (answer.passOn && answer.tell) await gofastrTell(answer.tell, request, sent).catch(console.error);
  if (sent) {
    await answer.body?.cancel();
    return request.mode === "navigate" && sent.type === "basic" ? gofastrPage(sent.body, sent.status, new Headers(sent.headers)) : sent;
  }
  const cookies = answer.headers.filter(([name]) => name === "set-cookie").map(([, value]) => value);
  if (cookies.length) await running.cookies.take(cookies, url.pathname);
  const kept = new Headers(answer.headers.filter(([name]) => name !== "set-cookie"));
  const onward = request.mode === "navigate" && /^0;\s*url=(.+)$/i.exec(kept.get("refresh"));
  if (onward) gofastrOnward.add(gofastrAddress(new URL(onward[1], url)));
  return gofastrPage(answer.body, answer.status, kept);
}

function gofastrFailure(err) {
  console.error(err);
  const text = String(err && err.message || err).replace(/[&<>]/g, (c) => `&#${c.charCodeAt(0)};`);
  return new Response(`<!doctype html><html lang="en"><meta charset="utf-8"><meta name="viewport" content="width=device-width">
<title>The app stopped</title><h1>The app stopped</h1><p>Reload the page to start it again. What it saved is kept.</p><pre>${text}</pre>`,
    {status: 500, headers: {"Content-Type": "text/html; charset=utf-8"}});
}

self.addEventListener("install", (event) => {
  event.waitUntil(Promise.all([gofastrAsset(gofastrBuild.app), gofastrAsset(gofastrBuild.sqlite)]));
});
self.addEventListener("activate", (event) => {
  event.waitUntil((async () => {
    for (const name of await caches.keys()) {
      if (name.startsWith("gofastr-") && name !== gofastrCacheName) await caches.delete(name);
    }
    await self.clients.claim();
  })());
});
// boot.html asks for this after a hard reload, which a running worker does not
// answer and does not take over by itself.
self.addEventListener("message", (event) => {
  if (event.data === "claim") event.waitUntil(self.clients.claim());
});
self.addEventListener("fetch", (event) => {
  if (new URL(event.request.url).origin !== location.origin) return;
  const page = event.request.mode === "navigate" ? event.resultingClientId : event.clientId;
  event.respondWith(gofastrAnswer(event.request, page, event.clientId).catch(gofastrFailure));
});
