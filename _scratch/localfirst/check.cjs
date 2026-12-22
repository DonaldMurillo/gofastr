// Two browsers, one server that dies and comes back. Exits non-zero when a
// step does not hold.
const { chromium } = require('playwright');
const { spawn } = require('child_process');
const fs = require('fs');
const assert = require('assert');

const base = 'http://localhost:8099';
const db = 'tmp/check.db';
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
let srv;

async function up() {
  srv = spawn('bin/server', ['localhost:8099', db], { stdio: 'ignore' });
  for (let i = 0; i < 50; i++) {
    if (srv.exitCode !== null) throw new Error('server exited; is port 8099 taken?');
    try { await fetch(base + '/healthz'); return; } catch { await sleep(100); }
  }
  throw new Error('server did not start');
}
const down = () => new Promise((ok) => { srv.on('exit', ok); srv.kill('SIGKILL'); });

async function device(browser, name) {
  const ctx = await browser.newContext();
  ctx.on('console', (m) => /^(boot|panic)|idb sync/.test(m.text()) && console.log(`  [${name}] ${m.text()}`));
  const page = await ctx.newPage();
  await page.goto(base + '/');
  assert.match(await page.locator('body').innerText(), /Rendered by: the server/);
  await page.evaluate(() => new Promise((ok) => navigator.serviceWorker.controller
    ? ok() : navigator.serviceWorker.addEventListener('controllerchange', ok)));
  await page.goto(base + '/');
  assert.match(await page.locator('body').innerText(), /Rendered by: your browser/);
  const api = (method, path, body) => page.evaluate(async ([m, u, d]) => {
    const r = await fetch(u, { method: m, headers: { 'Content-Type': 'application/json' }, body: d && JSON.stringify(d) });
    if (!r.ok) throw new Error(m + ' ' + u + ' ' + r.status);
    return r.status === 204 ? null : r.json();
  }, [method, path, body]);
  return {
    ctx, page, api,
    sync: () => page.evaluate(() => new Promise((ok) => {
      const c = new MessageChannel();
      c.port1.onmessage = (e) => ok(e.data);
      navigator.serviceWorker.controller.postMessage('sync', [c.port2]);
    })),
    rows: async () => (await api('GET', '/api/notes')).data.map((n) => `${n.title} / ${n.body}`).sort(),
  };
}

(async () => {
  setTimeout(() => { console.error('timed out'); srv?.kill('SIGKILL'); process.exit(2); }, 55000).unref();
  for (const f of [db, db + '-wal', db + '-shm']) fs.rmSync(f, { force: true });
  await up();
  const browser = await chromium.launch();
  const A = await device(browser, 'A'), B = await device(browser, 'B');

  await A.api('POST', '/api/notes', { title: 'Trip', body: 'pack' });
  const id = (await A.api('GET', '/api/notes')).data[0].id;
  await A.sync(); await B.sync();
  assert.deepEqual(await B.rows(), ['Trip / pack']);
  console.log('ok  a note made in one browser reaches the other');

  await down();
  await A.api('PATCH', '/api/notes/' + id, { title: 'Trip to Oslo' });
  await B.api('PATCH', '/api/notes/' + id, { body: 'pack skis' });
  await B.page.goto(base + '/notes/create');
  await B.page.fill('[name=title]', 'Written offline');
  await B.page.click('button[type=submit]');
  await B.page.waitForURL(base + '/notes');
  assert.match(await A.sync(), /^offline/);
  console.log('ok  both keep working with the server process dead');

  const cdp = await B.ctx.newCDPSession(B.page);
  await cdp.send('ServiceWorker.enable');
  await cdp.send('ServiceWorker.stopAllWorkers');
  await sleep(300);
  let t = Date.now();
  await B.page.goto(base + '/', { waitUntil: 'commit' });
  const cold = Date.now() - t;
  assert.match(await B.page.locator('body').innerText(), /Written offline/);
  t = Date.now();
  await B.page.goto(base + '/', { waitUntil: 'commit' });
  console.log(`ok  rows survive a stopped worker (cold page ${cold} ms, warm ${Date.now() - t} ms)`);

  await up();
  await A.sync(); await B.sync(); await A.sync();
  const want = ['Trip to Oslo / pack skis', 'Written offline / '];
  assert.deepEqual((await A.rows()).map((r) => r.replace('null', '')), want);
  assert.deepEqual((await B.rows()).map((r) => r.replace('null', '')), want);
  console.log('ok  edits to different fields of one note merge');

  await down();
  await A.api('DELETE', '/api/notes/' + id);
  await B.api('PATCH', '/api/notes/' + id, { title: 'Edited after the delete' });
  await up();
  await A.sync();
  assert.match(await B.sync(), /rejected map\[.+soft-deleted/);
  assert.equal((await A.rows()).length, 1);
  assert.deepEqual(await A.rows(), await B.rows());
  console.log('ok  a delete beats a late edit, and the editor is told');

  await browser.close();
  await down();
})().catch((e) => { console.error('FAIL', e.message); srv?.kill('SIGKILL'); process.exit(1); });
