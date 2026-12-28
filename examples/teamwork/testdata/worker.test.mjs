import test from "node:test";
import assert from "node:assert/strict";
import worker, {GoFastrApp} from "./worker.mjs";
import {namespace} from "./workerd.mjs";

console.error = () => {};
const site = "https://teamwork.example";

function visitor(env) {
  const jar = new Map();
  return async (path, init = {}) => {
    const headers = {cookie: [...jar].map((c) => c.join("=")).join("; "), "sec-fetch-site": "same-origin", origin: site, ...init.headers};
    const answer = await worker.fetch(new Request(site + path, {...init, headers}), env);
    for (const line of answer.headers.getSetCookie()) {
      const [, name, value] = /^([^=]+)=([^;]*)/.exec(line);
      jar.set(name, value);
    }
    return {status: answer.status, to: answer.headers.get("location"), body: await answer.text()};
  };
}

test("a person signs in, changes an issue, and finds both in the next object", async () => {
  const env = namespace(GoFastrApp);
  const ana = visitor(env);
  const signIn = await ana("/sign-in");
  const token = /name="_csrf"[^>]*value="([^"]+)"/.exec(signIn.body)[1];
  const form = new URLSearchParams({_csrf: token, email: "ana@teamwork.test", password: "teamwork-demo"}); // not-a-secret: demo login fixture for local wasm test
  assert.deepEqual((({status, to}) => [status, to])(await ana("/auth/login", {method: "POST", body: form})), [303, "/"]);

  const [project] = /\/projects\/[0-9a-f-]{36}/.exec((await ana("/")).body);
  const [issue] = /\/projects\/[0-9a-f-]{36}\/issues\/[0-9a-f-]{36}/.exec((await ana(project)).body);
  const page = (await ana(issue)).body;
  const id = issue.split("/").pop();
  const csrf = /name="csrf-token" content="([^"]+)"/.exec(page)[1];
  const version = /data-cui-live-version="([^"]+)"/.exec(page);
  const change = await ana("/__gofastr/live/m/issue-priority", {
    method: "POST", headers: {"content-type": "application/json", "x-csrf-token": csrf},
    body: JSON.stringify({e: "issues", id, field: "priority", value: "low", v: version[1]}),
  });
  assert.equal(change.status, 200, change.body);

  env.APP.evict();
  const again = await ana(issue);
  assert.equal(again.status, 200, "still signed in");
  assert.match(again.body.slice(again.body.indexOf('data-cui-live-field="issues.priority"')).slice(0, 600), /Low/);
});
