// Level 8: search across jobs, customers and notes, scoped to the company and to the caller.
const { boot, company, member, make, tool, toolText, Client, newPage, check } = require('./lib');

module.exports = async () => {
  const s = await boot();
  const admin = await company(s.base, 'admin@example.test', 'Alpha');
  const t1 = await member(admin, 't1@example.test', 'technician', 'Tess');
  const t2 = await member(admin, 't2@example.test', 'technician', 'Tom');
  const z = await company(s.base, 'z@example.test', 'Zulu');
  const tess = (await admin.get('/api/technicians')).json.data.find((t) => t.name === 'Tess');
  const cu = await make(admin, 'customers', { name: 'Harbor Bakery' });
  const job = await make(admin, 'jobs', { title: 'Fix oven', customerId: cu.id, technicianId: tess.id });
  await make(t1, 'job_notes', { jobId: job.id, body: 'The thermocouple is corroded' });
  const zc = await make(z, 'customers', { name: 'Harbor Fishmonger' });
  const zj = await make(z, 'jobs', { title: 'Harbor freezer', customerId: zc.id });
  await make(z, 'job_notes', { jobId: zj.id, body: 'Zulu thermocouple secret' });

  const find = async (c, q) => { const r = await c.get('/search?q=' + encodeURIComponent(q)); return r.text.slice(r.text.indexOf('<main')); };
  const byName = await find(admin, 'harbor bak');
  check('a customer name finds the customer and their job', byName.includes('/customers/' + cu.id) && byName.includes('/jobs/' + job.id));
  const byNote = await find(admin, 'THERMOCOUPLE');
  check('note text finds the note and links its job', byNote.includes('corroded') && byNote.includes('/jobs/' + job.id));
  check('a job title finds the job', (await find(admin, 'oven')).includes('/jobs/' + job.id));
  const broad = await find(admin, 'harbor');
  check("a shared word finds nothing of another company", !/Fishmonger|freezer/.test(broad) && !byNote.includes('Zulu'));
  const theirs = await find(z, 'thermocouple');
  check('and the other company sees only its own', theirs.includes('Zulu thermocouple') && !theirs.includes('corroded'));
  check('the technician on the job finds it', (await find(t1, 'thermocouple')).includes('corroded'));
  const no = (await find(t2, 'thermocouple')) + (await find(t2, 'harbor')) + (await find(t2, 'oven'));
  check('another technician finds nothing', !/corroded|Fix oven|Harbor Bakery/.test(no));
  for (const q of ['%', '_', "' OR 1=1 --", '<script>alert(1)</script>', '%00', 'x'.repeat(5000)]) {
    const r = await admin.get('/search?q=' + encodeURIComponent(q));
    check(`odd input ${JSON.stringify(q.slice(0, 26))} is safe`, r.status < 500 && !/Fishmonger|Zulu/.test(r.text) && !r.text.includes('<script>alert(1)'), r.status);
  }
  const api = await admin.get('/api/job_notes?q=thermocouple');
  check('the API search is scoped too', api.json.total === 1 && api.text.includes('corroded'), api.text);
  const m = await tool(t2, 'job_notes_list', { q: 'thermocouple' });
  check("MCP search does not show another technician's note", !toolText(m).includes('corroded'), toolText(m));
  const anon = await new Client(s.base).get('/search?q=oven');
  check('search needs a session', anon.status === 303 && !anon.text.includes('Fix oven'), anon.status);

  const p = await newPage(s.base, { signIn: 't1@example.test' });
  await p.goto(s.base + '/search'); await p.fill('main [name=q]', 'corroded'); await p.click('main button[type=submit]');
  await p.locator('main a', { hasText: 'Note on Fix oven' }).click(); await p.waitForURL(/\/jobs\//);
  await p.locator('main', { hasText: 'corroded' }).waitFor();
  check('browser: searching a note opens its job with the note on it', true);
  if (process.env.SHOT) { await p.goto(s.base + '/search?q=harbor'); await p.screenshot({ path: process.env.SHOT }); }
  await s.stop();
};
