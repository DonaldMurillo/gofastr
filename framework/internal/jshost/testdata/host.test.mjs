import test from "node:test";
import assert from "node:assert/strict";
import {createHash} from "node:crypto";
import {readFileSync} from "node:fs";

const dir = import.meta.dirname;
const app = new WebAssembly.Module(readFileSync(`${dir}/app.wasm`));
const sqliteModule = new WebAssembly.Module(readFileSync(`${dir}/sqlite3.wasm`));
console.error = () => {};

const boot = (store = gofastrMemoryStore(), onStop) =>
  gofastrBoot({host: "test", app, sqliteModule, store, env: {}, address: "app.test:443", onStop});
const get = (running, path, more) => running.handle({method: "GET", url: "https://app.test" + path, headers: [], body: null, ...more});
const text = async (answer) => new Response(answer.body).text();

test("requests and answers", async (t) => {
  const running = await boot();
  await t.test("carry everything over", async () => {
    const answer = await running.handle({
      method: "PUT", url: "https://app.test/echo?q=a%20b&q=%2F", headers: [["x-test", "1"], ["x-test", "2"], ["content-type", "text/plain"]],
      body: new TextEncoder().encode("höla"), remoteAddr: "203.0.113.9",
    });
    assert.equal(answer.status, 200);
    assert.deepEqual(answer.headers.filter(([n]) => n === "set-cookie").map(([, v]) => v), ["a=1; Path=/", "b=2; Expires=Wed, 23 Dec 2026 00:00:00 GMT"]);
    const got = JSON.parse(await text(answer));
    assert.match(got.remote, /^203\.0\.113\.9:\d+$/);
    delete got.remote;
    assert.deepEqual(got, {method: "PUT", uri: "/echo?q=a%20b&q=%2F", host: "app.test", x: ["1", "2"], body: "höla", tls: true, encoding: "", site: "", page: "", answered: "", length: 5, cookie: "", origins: null});
  });
  await t.test("http is not https", async () => {
    assert.equal(JSON.parse(await text(await get(running, "", {url: "http://app.test/echo"}))).tls, false);
  });
  await t.test("a streamed upload arrives whole", async () => {
    const data = new Uint8Array(3 << 20).map((_, i) => i * 31);
    let at = 0;
    const body = new ReadableStream({pull(c) {
      if (at >= data.length) return c.close();
      c.enqueue(data.slice(at, at += 100_003));
    }});
    const got = await text(await get(running, "/sum", {method: "POST", body}));
    assert.equal(got, `${data.length} ${createHash("sha256").update(data).digest("hex")} <nil>`);
  });
  await t.test("a large answer arrives whole", async () => {
    assert.equal(await text(await get(running, "/large")), "0123456789abcdef".repeat(1 << 17));
  });
  await t.test("many at once", async () => {
    const all = await Promise.all(Array.from({length: 40}, (_, i) => get(running, `/echo?${i}`).then(text)));
    all.forEach((body, i) => assert.equal(JSON.parse(body).uri, `/echo?${i}`));
  });
  await t.test("no body where HTTP has none", async () => {
    assert.equal((await get(running, "/large", {method: "HEAD"})).body, null);
    const empty = await get(running, "/empty");
    assert.deepEqual([empty.status, empty.body], [204, null]);
  });
});

test("a stream", async (t) => {
  const running = await boot();
  await t.test("arrives as it is written and ends when the reader leaves", async () => {
    const reader = (await get(running, "/stream")).body.getReader();
    let seen = "";
    while (!seen.includes("tick 2")) seen += new TextDecoder().decode((await reader.read()).value);
    await reader.cancel();
    assert.equal(await text(await get(running, "/ended")), "context canceled");
  });
  await t.test("a request given up on is cancelled in the app", async () => {
    const gone = new AbortController();
    const waiting = get(running, "/slow", {signal: gone.signal});
    setTimeout(() => gone.abort(), 30);
    await assert.rejects(waiting);
    assert.equal(await text(await get(running, "/ended")), "context canceled");
  });
});

test("files are kept from one run to the next", async () => {
  const store = gofastrMemoryStore();
  await text(await get(await boot(store), "/save", {method: "POST", body: new TextEncoder().encode("kept")}));
  assert.equal(await text(await get(await boot(store.reopen()), "/load")), "kept <nil>");
});

test("an app that exits refuses what waits and says why", async () => {
  let why;
  const running = await boot(undefined, (err) => (why = err));
  const waiting = get(running, "/slow");
  await assert.rejects(get(running, "/exit"), /exited with code 3[^]*the last words/);
  await assert.rejects(waiting, /exited with code 3/);
  await assert.rejects(get(running, "/echo"), /exited with code 3/);
  assert.match(why.message, /exited with code 3/);
});

test("a stopped app runs no more of its own work", async (t) => {
  const store = gofastrMemoryStore(), log = t.mock.method(console, "log", () => {});
  const running = await boot(store), ticks = (ms) => new Promise((resolve) => setTimeout(() => resolve(log.mock.callCount()), ms));
  await text(await get(running, "/background"));
  assert.ok(await ticks(200) > 0);
  store.failWrites = new Error("disk full");
  await assert.rejects(get(running, "/save", {method: "POST", body: new Uint8Array(1)}), /disk full/);
  const before = log.mock.callCount();
  assert.equal(await ticks(200), before);
});

test("a stopped app leaves no timer to hold on to it", async (t) => {
  const set = t.mock.method(globalThis, "setTimeout"), cleared = t.mock.method(globalThis, "clearTimeout");
  for (const end of ["/save", "/exit"]) {
    const store = gofastrMemoryStore(), running = await boot(store);
    await text(await get(running, "/later"));
    store.failWrites = new Error("disk full");
    await assert.rejects(get(running, end, {method: "POST", body: new Uint8Array(1)}));
    await new Promise((resolve) => setImmediate(resolve));
    const long = set.mock.calls.filter((c) => c.arguments[1] > 3_000_000).map((c) => c.result);
    assert.ok(long.length > 0);
    assert.ok(long.every((timer) => cleared.mock.calls.some((c) => c.arguments[0] === timer)), end);
    set.mock.resetCalls();
  }
});

test("an app whose store fails stops instead of going on unsaved", async () => {
  const store = gofastrMemoryStore();
  let why;
  const running = await boot(store, (err) => (why = err));
  store.failWrites = new Error("disk full");
  await assert.rejects(get(running, "/save", {method: "POST", body: new Uint8Array(1)}), /disk full/);
  assert.match(why.message, /disk full/);
  await assert.rejects(get(running, "/load"), /disk full/);
});

