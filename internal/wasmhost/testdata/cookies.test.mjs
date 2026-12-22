import test from "node:test";
import assert from "node:assert/strict";

function browserCookies() {
  const held = new Map(), key = (c) => `${c.name};${c.path}`;
  return {held, set: async (c) => void held.set(key(c), c), delete: async (c) => void held.delete(key(c)),
    getAll: async () => [...held.values()].filter((c) => c.path === "/" || c.path === "/sw.js")
      .map(({name, value, path, sameSite}) => ({name, value, path, sameSite}))};
}

test("HttpOnly cookies stay out of the page's reach and the others go to it", async () => {
  const store = browserCookies();
  let saved;
  const jar = gofastrCookies(undefined, (all) => (saved = all), store, () => 1000);
  await jar.take(["session=s; Path=/; HttpOnly; Secure; SameSite=Lax", "csrf=c; Path=/; Max-Age=60", "nonsense"], "/sign-in");
  assert.deepEqual([...store.held.values()], [{name: "csrf", value: "c", path: "/", expires: 61_000, sameSite: "lax"}]);
  assert.equal(await jar.header("/a", "same-origin", false), "session=s; csrf=c");
  const next = gofastrCookies(saved, () => {}, store);
  assert.equal(await next.header("/a", "same-origin", false), "session=s; csrf=c");
});

test("a cookie ends when the app deletes it or its time comes", async () => {
  let clock = 0;
  const jar = gofastrCookies(undefined, () => {}, undefined, () => clock);
  await jar.take(["a=1; HttpOnly; Path=/; Max-Age=10", "b=2; HttpOnly; Path=/", "c=3; HttpOnly; Path=/; Max-Age=0"], "/");
  assert.equal(await jar.header("/", "none", true), "a=1; b=2");
  clock = 10_000;
  assert.equal(await jar.header("/", "none", true), "b=2");
  await jar.take(["b=; HttpOnly; Path=/; Expires=Thu, 01 Jan 1970 00:00:00 GMT"], "/");
  assert.equal(await jar.header("/", "none", true), "");
});

test("a cookie goes only to its path", async () => {
  const jar = gofastrCookies(undefined, () => {}, browserCookies());
  await jar.take(["a=1; HttpOnly; Path=/admin", "b=2; HttpOnly", "open=3; Path=/admin/x"], "/account/settings");
  assert.equal(await jar.header("/admin/x", "none", true), "open=3; a=1");
  assert.equal(await jar.header("/admin/y", "none", true), "a=1");
  assert.equal(await jar.header("/administrator", "none", true), "");
  assert.equal(await jar.header("/account/other", "none", true), "b=2");
});

test("cookies of one name for two paths both go along, the nearer first", async () => {
  const jar = gofastrCookies(undefined, () => {}, browserCookies());
  await jar.take(["a=root; Path=/", "a=admin; HttpOnly; Path=/admin"], "/");
  assert.equal(await jar.header("/admin", "none", true), "a=admin; a=root");
});

test("a response's cookies are all kept or none is", async () => {
  const store = browserCookies();
  let refuse = false;
  const jar = gofastrCookies(undefined, async () => {
    if (refuse) throw new Error("full");
  }, store);
  await jar.take(["session=old; HttpOnly; Path=/", "csrf=old; Path=/"], "/");
  refuse = true;
  await assert.rejects(jar.take(["csrf=new; Path=/", "session=new; HttpOnly; Path=/"], "/"), /full/);
  assert.equal(await jar.header("/", "none", true), "session=old; csrf=old");
  refuse = false;
  await Promise.all([jar.take(["b=1; HttpOnly; Path=/"], "/"), jar.take(["c=2; HttpOnly; Path=/"], "/")]);
  assert.equal(await jar.header("/", "none", true), "session=old; b=1; c=2; csrf=old");
});

test("the last of two lines for one cookie counts, and one the browser refuses is kept here", async () => {
  const store = browserCookies(), jar = gofastrCookies(undefined, () => {}, store);
  await jar.take(["a=1; HttpOnly; Path=/", "a=; HttpOnly; Path=/; Max-Age=0", "b=1; Path=/; Max-Age=0", "b=2; Path=/"], "/");
  assert.equal(await jar.header("/", "none", true), "b=2");
  store.set = async () => {
    throw new TypeError("not this one");
  };
  await jar.take(["odd=3; Path=/"], "/");
  assert.equal(await jar.header("/", "none", true), "odd=3; b=2");
});

test("SameSite holds for a request another site made", async () => {
  const jar = gofastrCookies(undefined, () => {}, browserCookies());
  await jar.take(["lax=1; HttpOnly; Path=/", "strict=2; HttpOnly; Path=/; SameSite=Strict", "none=3; HttpOnly; Path=/; SameSite=None", "open=4; Path=/", "shut=5; Path=/; SameSite=Strict", "all=6; Path=/; SameSite=None; Secure"], "/");
  assert.equal(await jar.header("/", "same-origin", false), "lax=1; strict=2; none=3; open=4; shut=5; all=6");
  assert.equal(await jar.header("/", "cross-site", true), "lax=1; none=3; open=4; all=6", "a link followed here");
  assert.equal(await jar.header("/", "cross-site", false), "none=3; all=6", "a form another site posts here");
});

test("a cookie a script set for the worker's own path goes nowhere else", async () => {
  const store = browserCookies(), jar = gofastrCookies(undefined, () => {}, store);
  await store.set({name: "worker", value: "1", path: "/sw.js", sameSite: "lax"});
  assert.equal(await jar.header("/account", "same-origin", false), "");
});

test("an HttpOnly cookie replaces and deletes the one scripts can read", async () => {
  const store = browserCookies(), jar = gofastrCookies(undefined, () => {}, store);
  await jar.take(["a=old; Path=/", "b=old; Path=/", "c=kept; Path=/"], "/");
  await jar.take(["a=new; HttpOnly; Path=/", "b=; HttpOnly; Path=/; Max-Age=0"], "/");
  assert.deepEqual([...store.held.values()].map(({name}) => name), ["c"]);
  assert.equal(await jar.header("/", "none", true), "a=new; c=kept");
  await jar.take(["a=; HttpOnly; Path=/; Max-Age=0"], "/");
  assert.equal(await jar.header("/", "none", true), "c=kept");
});
