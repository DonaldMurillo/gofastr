// Level 4: a job status change shows up on another open browser without a reload.
const { boot, company, member, make, newPage, check } = require('./lib');

module.exports = async () => {
  const s = await boot();
  const admin = await company(s.base, 'admin@example.test', 'Alpha');
  const t1 = await member(admin, 't1@example.test', 'technician', 'Tess');
  await member(admin, 't2@example.test', 'technician', 'Tom');
  const other = await company(s.base, 'z@example.test', 'Zulu');
  const techs = (await admin.get('/api/technicians')).json.data;
  const tess = techs.find((t) => t.name === 'Tess');
  const cu = await make(admin, 'customers', { name: 'Harbor Bakery' });
  const job = await make(admin, 'jobs', { title: 'Fix oven', customerId: cu.id, technicianId: tess.id });

  const open = async (who) => {
    const p = await newPage(s.base, { signIn: who });
    await p.goto(s.base + '/board'); await p.waitForTimeout(700);
    await p.evaluate(() => { window.__sameDocument = true; });
    p.frames_seen = []; return p;
  };
  const status = (p) => p.locator(`[data-job="${job.id}"]`).getAttribute('data-status');
  const until = async (p, want) => {
    const t = Date.now();
    try { await p.locator(`[data-job="${job.id}"][data-status="${want}"]`).waitFor({ timeout: 6000 }); return Date.now() - t; } catch { return -1; }
  };
  const [desk, field, stranger, elsewhere] = await Promise.all(['admin@example.test', 't1@example.test', 't2@example.test', 'z@example.test'].map(open));
  check('both boards start on scheduled', (await status(desk)) === 'scheduled' && (await status(field)) === 'scheduled');

  await field.locator(`[data-job="${job.id}"]`).getByRole('button', { name: 'Start work' }).click();
  let ms = await until(desk, 'in_progress');
  check(`technician clicks Start work: the dispatcher's browser updates (${ms} ms)`, ms >= 0 && ms < 3000);
  check('the browser that clicked updates too', (await until(field, 'in_progress')) >= 0);

  await admin.post(`/api/jobs/${job.id}/transitions/complete`, {});
  const [d, f] = await Promise.all([until(desk, 'completed'), until(field, 'completed')]);
  check(`an API change reaches both browsers (${d} ms, ${f} ms)`, d >= 0 && f >= 0);

  const fresh = await make(admin, 'jobs', { title: 'New leak', customerId: cu.id, technicianId: tess.id });
  await field.locator(`[data-job="${fresh.id}"]`).waitFor();
  check('a newly assigned job appears on the technician board', true);
  const tom = techs.find((t) => t.name === 'Tom');
  await admin.patch(`/api/jobs/${fresh.id}`, { technicianId: tom.id });
  await stranger.locator(`[data-job="${fresh.id}"]`).waitFor();
  await field.locator(`[data-job="${fresh.id}"]`).waitFor({ state: 'detached' });
  check('reassigning moves the job between the two technician boards', true);

  check("another technician's board never shows the job", (await stranger.locator(`[data-job="${job.id}"]`).count()) === 0);
  check("another company's board shows nothing", (await elsewhere.locator('[data-job]').count()) === 0);
  const pages = [desk, field, stranger, elsewhere];
  check('no page was reloaded', (await Promise.all(pages.map((p) => p.evaluate(() => window.__sameDocument === true)))).every(Boolean));

  const team = await admin.get('/team');
  const form = team.text.split('</form>').find((f) => f.includes('Remove t1@'));
  const t1id = form.slice(form.lastIndexOf('<form')).match(/<input[^>]*name="user"[^>]*>/)[0].match(/value="([^"]+)"/)[1];
  await admin.post('/team/remove', new URLSearchParams({ user: t1id }));
  await field.locator('[data-job]').first().waitFor({ state: 'detached' });
  check("removing a member empties their open board", (await field.locator('[data-job]').count()) === 0);
  const cut = await t1.get('/api/jobs');
  check('their API access is gone', cut.status === 401 || cut.status === 403, [cut.status, cut.text]);
  check('no page errors', pages.every((p) => p.errors.length === 0), pages.map((p) => p.errors));
  await desk.screenshot({ path: process.env.SHOT || require('path').join(s.dir, 'board.png'), fullPage: true });
  await s.stop();
};
