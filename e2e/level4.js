// Level 4: a status change in one browser shows up in another without a reload.
const { chromium } = require('playwright');
const { BASE, RUN, check, api, login, newPage, make, run } = require('./lib');
const { crew, founder } = require('./setup');

run(async (browser) => {
  const tag = `L4${RUN}`;
  const { admin, dispatcher, tess, mail, tessJob, omarJob } = await crew(browser, tag);
  const outsider = await founder(browser, `l4x-${RUN}@example.com`, `Other ${tag}`);
  const second = await chromium.launch(); // a separate browser process, not only a tab
  try {
    const watcher = await newPage(second);
    await login(watcher, mail('dispatcher'));
    for (const p of [watcher, tess, outsider]) {
      await p.goto(BASE + '/board');
      await p.evaluate(() => { window.__sameDocument = true; });
    }
    let outsiderSyncs = 0;
    outsider.on('request', (q) => { if (q.url().endsWith('/__gofastr/live')) outsiderSyncs++; });
    const inLane = (p, status, title) => p.locator(`#lane-${status}`).getByRole('link', { name: title });
    await inLane(watcher, 'scheduled', `Tess job ${tag}`).waitFor();
    check("technician's board holds only own jobs", !(await tess.locator('main').innerText()).includes('Omar'));
    await watcher.waitForTimeout(1000); // let the stream join

    const t0 = Date.now();
    await tess.locator('#lane-scheduled').getByRole('button', { name: 'En route' }).click();
    await inLane(watcher, 'en_route', `Tess job ${tag}`).waitFor({ timeout: 5000 });
    check(`change made in the UI reached the other browser (${Date.now() - t0} ms)`, true);
    check('it left its old lane', (await inLane(watcher, 'scheduled', `Tess job ${tag}`).count()) === 0);
    await inLane(tess, 'en_route', `Tess job ${tag}`).waitFor();

    const r = await api(dispatcher, 'POST', `/api/jobs/${omarJob.id}/transitions/start`, {});
    check('API transition accepted', r.status === 200, r.text);
    await inLane(watcher, 'in_progress', `Omar job ${tag}`).waitFor({ timeout: 5000 });
    check('change made over the API reached the other browser', true);
    await make(admin, 'jobs', { title: `Fresh ${tag}`, customerId: tessJob.customer });
    await inLane(watcher, 'scheduled', `Fresh ${tag}`).waitFor({ timeout: 5000 });
    check('a new job appears', true);
    check('the watcher never reloaded', await watcher.evaluate(() => window.__sameDocument === true));
    await tess.waitForTimeout(500);
    check("technician's live board still holds only own jobs", !/Omar|Fresh/.test(await tess.locator('main').innerText()));
    check('another company got no job and no signal', !(await outsider.locator('main').innerText()).includes(tag) && outsiderSyncs === 0, `syncs ${outsiderSyncs}`);
    if (process.env.SHOT) await watcher.screenshot({ path: process.env.SHOT });
  } finally { await second.close(); }
});
