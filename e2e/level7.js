// Level 7: every change to a job is in the audit log, which only the company's admins can read.
const { boot, company, member, make, tool, Client, newPage, check } = require('./lib');

module.exports = async () => {
  const s = await boot();
  const admin = await company(s.base, 'admin@example.test', 'Alpha');
  const disp = await member(admin, 'disp@example.test', 'dispatcher', 'Dee');
  const t1 = await member(admin, 't1@example.test', 'technician', 'Tess');
  const z = await company(s.base, 'z@example.test', 'Zulu');
  const tess = (await admin.get('/api/technicians')).json.data[0];
  const cu = await make(disp, 'customers', { name: 'Harbor Bakery' });
  const job = await make(disp, 'jobs', { title: 'Fix oven', customerId: cu.id });
  await disp.patch(`/api/jobs/${job.id}`, { technicianId: tess.id });
  await t1.patch(`/api/jobs/${job.id}`, { description: 'Bring ladder' });
  await t1.post(`/api/jobs/${job.id}/transitions/start`, {});
  await tool(disp, 'jobs_update', { id: job.id, title: 'Fix the oven door' });
  await disp.req('PATCH', '/api/jobs/_batch', { items: [{ id: job.id, scheduledFor: '2027-01-04' }] });
  await t1.post(`/api/jobs/${job.id}/transitions/complete`, {});
  await new Promise((r) => setTimeout(r, 800)); // let the completion email row exist first
  const gone = await disp.del(`/api/jobs/${job.id}`);
  check('a completed job with an email can be deleted', gone.status < 300, [gone.status, gone.text]);

  const page = await newPage(s.base, { signIn: 'admin@example.test', viewport: { width: 1280, height: 1400 } });
  const res = await page.goto(s.base + '/audit');
  const text = await page.locator('main').innerText();
  if (process.env.SHOT) await page.screenshot({ path: process.env.SHOT, fullPage: true });
  check('an admin opens the audit log', res.status() === 200, res.status());
  const { DatabaseSync } = require('node:sqlite');
  const db = new DatabaseSync(require('path').join(s.dir, 'test.db'), { readOnly: true });
  const ops = db.prepare("SELECT op, actor_id, tenant_id, created_at FROM audit_log WHERE entity='jobs' AND record_id=? ORDER BY created_at").all(job.id);
  const want = ['create', 'update', 'update', 'transition:start', 'update', 'update', 'transition:complete', 'delete'];
  check('all 8 changes were recorded, with who and when', JSON.stringify(ops.map((o) => o.op).sort()) === JSON.stringify([...want].sort()) && ops.every((o) => o.actor_id && o.tenant_id && o.created_at), ops);
  const jobRows = (await admin.get('/audit?entity=jobs')).text;
  check('the page names each kind of change', ['create', 'update', 'start', 'complete', 'delete'].every((w) => new RegExp(w, 'i').test(jobRows)), text.slice(0, 1500));
  check('the page says who did it', text.includes('disp@example.test') && text.includes('t1@example.test'), text.slice(0, 1500));
  check('the page shows what changed', jobRows.includes('Bring ladder') && jobRows.includes('Fix the oven door'), text.slice(0, 2500));

  for (const [who, c] of [['dispatcher', disp], ['technician', t1]]) {
    for (const u of ['/audit', '/audit?entity=jobs']) { const r = await c.get(u); check(`${who} gets 403 at ${u}`, r.status === 403 && !r.text.includes('Bring ladder'), r.status); }
    check(`${who} is not offered the audit log`, !(await c.get('/')).text.includes('/audit'));
  }
  const anon = await new Client(s.base).get('/audit');
  check('a logged-out visitor cannot open it', anon.status === 401 || anon.status === 303, anon.status);
  const other = await z.get('/audit');
  const dash = await z.get('/audit?entity=jobs');
  check("another company's admin sees none of it", other.status === 200 && ![other, dash].some((r) => /Fix oven|Bring ladder|disp@|t1@/.test(r.text)) && !other.text.includes(job.id), other.status);
  const rec = await make(admin, 'jobs', { title: 'Second', customerId: cu.id });
  const tab = await disp.get(`/jobs/${rec.id}?tab=activity`);
  check('job pages do not show an activity trail to a dispatcher', !/admin@example\.test/.test(tab.text));
  await s.stop();
};
