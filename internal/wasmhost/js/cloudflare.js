// The Worker of an app built with gofastr build --target cloudflare. One
// Durable Object runs the app and keeps its files in the object's storage.
function gofastrObjectStore(storage) {
  const {sql} = storage;
  sql.exec(`CREATE TABLE IF NOT EXISTS gofastr_files (id INTEGER PRIMARY KEY, path TEXT NOT NULL, dir INTEGER NOT NULL,
    size INTEGER NOT NULL, mode INTEGER NOT NULL, mtime REAL NOT NULL)`);
  sql.exec("CREATE TABLE IF NOT EXISTS gofastr_sectors (file INTEGER, idx INTEGER, data BLOB NOT NULL, PRIMARY KEY (file, idx)) WITHOUT ROWID");
  sql.exec("CREATE TABLE IF NOT EXISTS gofastr_meta (key TEXT PRIMARY KEY, value TEXT NOT NULL)");
  return {
    files: sql.exec("SELECT id, path, dir, size, mode, mtime FROM gofastr_files").toArray(),
    getMeta: (key) => sql.exec("SELECT value FROM gofastr_meta WHERE key = ?", key).toArray()[0]?.value,
    putMeta: (key, value) => void sql.exec("INSERT OR REPLACE INTO gofastr_meta VALUES (?, ?)", key, value),
    sectorSync(id, i) {
      const [row] = sql.exec("SELECT data FROM gofastr_sectors WHERE file = ? AND idx = ?", id, i).toArray();
      return row && new Uint8Array(row.data);
    },
    write(change) {
      storage.transactionSync(() => {
        for (const id of change.dropped) {
          sql.exec("DELETE FROM gofastr_files WHERE id = ?", id);
          sql.exec("DELETE FROM gofastr_sectors WHERE file = ?", id);
        }
        for (const f of change.files) {
          if (f.keep !== undefined) sql.exec("DELETE FROM gofastr_sectors WHERE file = ? AND idx >= ?", f.id, f.keep);
          for (const [i, data] of f.sectors) sql.exec("INSERT OR REPLACE INTO gofastr_sectors VALUES (?, ?, ?)", f.id, i, data);
          sql.exec("INSERT OR REPLACE INTO gofastr_files VALUES (?, ?, ?, ?, ?, ?)", f.id, f.path, Number(f.dir), f.size, f.mode, f.mtime);
        }
      });
    },
  };
}

// Workers refuse these three fields of a request, which Go's client sets.
const gofastrFetch = (url, {credentials, mode, cache, ...init} = {}) => fetch(url, init);

export class GoFastrApp extends DurableObject {
  #running = null;

  start(address) {
    this.#running ||= (async () => {
      const store = gofastrObjectStore(this.ctx.storage);
      const vars = Object.fromEntries(Object.entries(this.env).filter(([, value]) => typeof value === "string"));
      vars.GOFASTR_SECRET ||= gofastrSecret(store.getMeta("secret"), (s) => store.putMeta("secret", s));
      return gofastrBoot({
        host: "cloudflare", app: gofastrApp, sqliteModule: gofastrSQLiteModule, store, env: vars, address,
        overrides: {fetch: gofastrFetch},
        onStop: (err) => {
          console.error(err);
          this.ctx.abort(err.message);
        },
      });
    })().catch((err) => {
      this.#running = null;
      throw err;
    });
    return this.#running;
  }

  async fetch(request) {
    const url = new URL(request.url);
    const running = await this.start(`${url.hostname}:${url.port || (url.protocol === "https:" ? 443 : 80)}`);
    // Cloudflare compresses what it sends to the visitor itself, and only a
    // browser build tells its app the other two.
    const headers = [...request.headers].filter(([name]) => !["accept-encoding", "x-gofastr-page", "x-gofastr-answered"].includes(name));
    const answer = await running.handle({
      method: request.method, url: request.url, headers, body: request.body, signal: request.signal,
      remoteAddr: request.headers.get("cf-connecting-ip") || undefined,
    });
    const out = new Headers();
    for (const [name, value] of answer.headers) out.append(name, value);
    return new Response(answer.body, {status: answer.status, headers: out});
  }
}

const gofastrObject = (env) => env.APP.get(env.APP.idFromName("app"));

export default {
  async fetch(request, env) {
    if (request.headers.get("upgrade") === "websocket") return new Response("WebSockets are not supported by this build.\n", {status: 501});
    try {
      return await gofastrObject(env).fetch(request);
    } catch (err) {
      console.error(err);
      return new Response("The app stopped. Its Worker's log says why.\n", {status: 500});
    }
  },
  // A cron trigger in wrangler.jsonc keeps the app awake for its own jobs.
  async scheduled(event, env) {
    const answer = await gofastrObject(env).fetch("https://app.internal/healthz");
    await answer.body?.cancel();
  },
};
