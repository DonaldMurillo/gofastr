// Level 5: completing a job queues an email to the customer; failures are retried.
const { boot, company, member, make, mailCatcher, eventually, newPage, check } = require('./lib');

module.exports = async () => {
  const smtp = await mailCatcher(2);
  const env = { SMTP_HOST: '127.0.0.1', SMTP_PORT: String(smtp.port), SMTP_ALLOW_CLEARTEXT: 'true', MAIL_RETRY_DELAY: '1s' };
  let s = await boot(env);
  const admin = await company(s.base, 'admin@example.test', 'Alpha');
  const tech = await member(admin, 't1@example.test', 'technician', 'Tess');
  const tess = (await admin.get('/api/technicians')).json.data[0];
  const cu = await make(admin, 'customers', { name: 'Harbor Bakery', email: 'baker@example.test' });
  const job = await make(admin, 'jobs', { title: 'Fix oven', customerId: cu.id, technicianId: tess.id });
  await tech.post(`/api/jobs/${job.id}/transitions/start`, {});
  await new Promise((r) => setTimeout(r, 800));
  check('nothing is queued before completion', (await admin.get('/api/emails')).json.total === 0);

  const t = Date.now();
  const done = await tech.post(`/api/jobs/${job.id}/transitions/complete`, {});
  check('completing does not wait for the mail server', done.status === 200 && Date.now() - t < 500, [done.status, Date.now() - t]);
  const row = async () => (await admin.get('/api/emails')).json.data[0];
  const queued = await eventually(async () => { const r = await row(); return r && r.status === 'queued' && r; });
  check('the email is recorded as queued', !!queued, await row());
  await eventually(() => smtp.log.refused >= 1);
  check('the first attempt was refused by the mail server', smtp.log.refused >= 1 && smtp.mail.length === 0, smtp.log);
  const sent = await eventually(async () => { const r = await row(); return r.status === 'sent' && r; }, 15000);
  check('after 2 failures the retry sends it', sent && sent.attempts === 3 && smtp.log.refused === 2, [sent, smtp.log]);
  check('the catcher got one email to the customer', smtp.mail.length === 1 && smtp.mail[0].to.join().includes('baker@example.test') && smtp.mail[0].data.includes('Fix oven'), smtp.mail);

  await admin.patch(`/api/jobs/${job.id}`, { description: 'edited later' });
  await new Promise((r) => setTimeout(r, 1500));
  check('editing a completed job sends nothing more', smtp.mail.length === 1, smtp.mail.length);

  const quiet = await make(admin, 'customers', { name: 'No email' });
  const j2 = await make(admin, 'jobs', { title: 'Quiet job', customerId: quiet.id });
  for (const k of ['start', 'complete']) await admin.post(`/api/jobs/${j2.id}/transitions/${k}`, {});
  check('a customer without an address is skipped', !!(await eventually(async () => (await admin.get('/api/emails?status=skipped')).json.total === 1)));

  check('technicians cannot read emails', (await tech.get('/api/emails')).status === 403);
  check('nobody can forge an email row', (await admin.post('/api/emails', { jobId: job.id, subject: 'x' })).status === 403);
  const z = await company(s.base, 'z@example.test', 'Zulu');
  check('another company sees no emails', (await z.get('/api/emails')).json.total === 0);
  const p = await newPage(s.base, { signIn: 'admin@example.test' });
  await p.goto(s.base + '/emails');
  check('the emails page shows it', (await p.locator('main').innerText()).includes('baker@example.test'));

  const port = smtp.port; await smtp.close();
  const j3 = await make(admin, 'jobs', { title: 'Restart job', customerId: cu.id });
  for (const k of ['start', 'complete']) await admin.post(`/api/jobs/${j3.id}/transitions/${k}`, {});
  await s.stop();
  const again = await mailCatcher(0);
  s = await boot({ ...env, SMTP_PORT: String(again.port) }, s.dir);
  check('an email queued before a restart is sent after it', !!(await eventually(() => again.mail.length === 1, 15000)), [port, again.mail.length, s.log().slice(-1500)]);
  await again.close(); await s.stop();
};
