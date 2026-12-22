// What a Worker built by wasmhost.Cloudflare imports, enough of it to run in
// Node: a Durable Object whose storage is a SQLite database.
import {DatabaseSync} from "node:sqlite";
import {readFileSync} from "node:fs";

const module = (name) => new WebAssembly.Module(readFileSync(`${import.meta.dirname}/${name}`));
export const app = module("app.wasm"), sqlite = module("sqlite3.wasm");

export class DurableObject {
  constructor(ctx, env) {
    Object.assign(this, {ctx, env});
  }
}

export function storage() {
  const db = new DatabaseSync(":memory:");
  const plain = (v) => v instanceof Uint8Array ? v.slice().buffer : v;
  return {
    sql: {
      exec(query, ...args) {
        const statement = db.prepare(query);
        const rows = /^SELECT/.test(query) ? statement.all(...args) : (statement.run(...args), []);
        return {toArray: () => rows.map((row) => Object.fromEntries(Object.entries(row).map(([k, v]) => [k, plain(v)])))};
      },
    },
    transactionSync(change) {
      db.exec("BEGIN");
      try {
        change();
        db.exec("COMMIT");
      } catch (err) {
        db.exec("ROLLBACK");
        throw err;
      }
    },
  };
}

// namespace is a binding to Class. evict drops the running object, as the
// platform does to an idle one; its storage stays.
export function namespace(Class, vars = {}) {
  const kept = storage();
  const env = {...vars};
  let object = null;
  env.APP = {
    aborted: [],
    evict: () => (object = null),
    idFromName: (name) => name,
    get: () => ({
      fetch(input, init) {
        object ||= new Class({storage: kept, abort: (why) => {
          env.APP.aborted.push(why);
          object = null;
        }}, env);
        return object.fetch(new Request(input, init));
      },
    }),
  };
  return env;
}
