import test from "node:test";
import assert from "node:assert/strict";

function browserCookies() {
  const held = new Map();
  return {held, set: async (c) => void held.set(c.name, c), delete: async ({name}) => void held.delete(name),
    getAll: async () => [...held.values()].map(({name, value}) => ({name, value}))};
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
  const jar = gofastrCookies(undefined, () => {}, undefined);
  await jar.take(["a=1; HttpOnly; Path=/admin", "b=2; HttpOnly"], "/account/settings");
  assert.equal(await jar.header("/admin/x", "none", true), "a=1");
  assert.equal(await jar.header("/administrator", "none", true), "");
  assert.equal(await jar.header("/account/other", "none", true), "b=2");
});

test("SameSite holds for a request another site made", async () => {
  const jar = gofastrCookies(undefined, () => {}, browserCookies());
  await jar.take(["lax=1; HttpOnly; Path=/", "strict=2; HttpOnly; Path=/; SameSite=Strict", "none=3; HttpOnly; Path=/; SameSite=None", "open=4; Path=/"], "/");
  assert.equal(await jar.header("/", "same-origin", false), "lax=1; strict=2; none=3; open=4");
  assert.equal(await jar.header("/", "cross-site", true), "lax=1; none=3; open=4", "a link followed here");
  assert.equal(await jar.header("/", "cross-site", false), "none=3", "a form another site posts here");
});
