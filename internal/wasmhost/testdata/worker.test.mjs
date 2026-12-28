import test from "node:test";
import assert from "node:assert/strict";
import {createServer} from "node:http";
import worker, {GoFastrApp} from "./worker.mjs";
import {namespace, storage} from "./workerd.mjs";

console.error = () => {};
const at = (path) => "https://app.example" + path;
const text = async (path, env, init) => (await worker.fetch(new Request(at(path), init), env)).text();

test("a visitor's request reaches the app as sent", async () => {
  const env = namespace(GoFastrApp);
  const answer = await worker.fetch(new Request(at("/echo?a=1"), {
    method: "POST", body: "hi", headers: {"cf-connecting-ip": "2001:db8::7", "x-test": "1", "accept-encoding": "gzip", "x-gofastr-page": "made up", "x-gofastr-answered": "yes"},
  }), env);
  assert.deepEqual(answer.headers.getSetCookie(), ["a=1; Path=/", "b=2; Expires=Fri, 31 Dec 9999 23:59:59 GMT"]);
  const got = await answer.json();
  assert.match(got.remote, /^\[2001:db8::7\]:\d+$/);
  assert.deepEqual([got.method, got.uri, got.host, got.body, got.tls, got.encoding, got.page, got.answered], ["POST", "/echo?a=1", "app.example", "hi", true, "", "", ""]);
});

test("files and the secret outlive the object", async () => {
  const env = namespace(GoFastrApp);
  await text("/save", env, {method: "POST", body: "x".repeat(20_000)});
  const secret = await text("/env?name=GOFASTR_SECRET", env);
  assert.equal(secret.length, 44);
  env.APP.evict();
  assert.equal(await text("/load", env), "x".repeat(20_000) + " <nil>");
  assert.equal(await text("/env?name=GOFASTR_SECRET", env), secret);
});

test("the app's environment is the Worker's vars and secrets", async () => {
  const env = namespace(GoFastrApp, {GOFASTR_SECRET: "mine", GREETING: "hello", LIMITS: {not: "text"}});
  assert.equal(await text("/env?name=GREETING", env), "hello");
  assert.equal(await text("/env?name=GOFASTR_SECRET", env), "mine");
  assert.equal(await text("/env?name=LIMITS", env), "");
});

test("an app that exits answers 500 and starts again", async () => {
  const env = namespace(GoFastrApp);
  await text("/save", env, {method: "POST", body: "before"});
  const answer = await worker.fetch(new Request(at("/exit")), env);
  assert.equal(answer.status, 500);
  assert.doesNotMatch(await answer.text(), /last words/);
  assert.match(env.APP.aborted[0], /exited with code 3[^]*the last words/);
  assert.equal(await text("/load", env), "before <nil>");
});

test("a log line keeps its level on the console", async (t) => {
  const env = namespace(GoFastrApp), seen = [];
  await text("/env?name=X", env);
  for (const method of ["debug", "log", "info", "warn", "error"]) t.mock.method(console, method, (line) => seen.push(`${method} ${line}`));
  await text("/log", env);
  t.mock.restoreAll();
  for (const name of ["json", "text", "default", "untimed JSON", "untimed text"]) {
    const levels = seen.filter((line) => line.includes("said by " + name)).map((line) => line.split(" ")[0]);
    assert.deepEqual(levels, ["debug", "info", "info", "warn", "error"], name);
  }
  assert.deepEqual(seen.filter((line) => !line.includes("said by")), [
    "error no level=INFO at the start", "error level=WARN: no record", "error level=WARN no record", "error 2026/12/22 18:53:35 INFO: no record",
    "error 2026/12/22 18:53:35 INFORMATION", `error 2026/12/22 18:53:35 WARN",broken`, `error {"level":"INFO"`, `error {"time":"x","level":"WARN failure`,
    "log level=ERROR on stdout",
  ]);
});

test("a start that fails is tried again by the next request", async () => {
  const kept = storage(), {exec} = kept.sql;
  let failures = 1;
  kept.sql.exec = (...args) => {
    if (failures-- > 0) throw new Error("storage is away");
    return exec(...args);
  };
  const object = new GoFastrApp({storage: kept, abort() {}}, {});
  await assert.rejects(object.fetch(new Request(at("/env?name=X"))), /storage is away/);
  assert.equal((await object.fetch(new Request(at("/env?name=X")))).status, 200);
});

test("the app answers for itself, and is told which host it has", async () => {
  const env = namespace(GoFastrApp, {GOFASTR_WASM_HOST: "mine"});
  assert.equal(await text("/env?name=GOFASTR_WASM_HOST", env), "cloudflare");
  const answer = await worker.fetch(new Request(at("/passed?token"), {method: "POST", body: "hi"}), env);
  assert.equal(await answer.text(), `the app's own answer to "hi"`);
  assert.deepEqual([...answer.headers.keys()].filter((name) => name.startsWith("x-gofastr-")), []);
});

test("a WebSocket is refused before the app sees it", async () => {
  const answer = await worker.fetch({url: at("/"), headers: new Headers({upgrade: "websocket"})}, namespace(GoFastrApp));
  assert.equal(answer.status, 501);
});

test("a cron trigger starts the app", async () => {
  const env = namespace(GoFastrApp);
  let made = 0;
  const {get} = env.APP;
  env.APP.get = (id) => (made++, get(id));
  await worker.scheduled({}, env);
  assert.equal(made, 1);
});

test("the app's own requests carry no field Workers refuse", async () => {
  const server = createServer((q, s) => q.pipe(s)).listen(0, "127.0.0.1");
  await new Promise((resolve) => server.once("listening", resolve));
  const real = globalThis.fetch, seen = [];
  globalThis.fetch = (url, init) => (seen.push(Object.keys(init)), real(url, init));
  const url = `http://127.0.0.1:${server.address().port}/`;
  assert.equal(await text("/fetch?url=" + encodeURIComponent(url), namespace(GoFastrApp)), "200 out <nil>");
  globalThis.fetch = real;
  server.close();
  assert.equal(seen.length, 1);
  for (const field of ["credentials", "mode", "cache"]) assert.ok(!seen[0].includes(field), field);
});
