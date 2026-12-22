// Level 3: roles. The wrong role gets 403; another technician's job is 404.
const { boot, company, member, signUp, make, tool, toolText, toolFailed, listen, newPage, check } = require('./lib');

module.exports = async () => {
  const s = await boot();
  const admin = await company(s.base, 'admin@example.test', 'Alpha');
  const disp = await member(admin, 'disp@example.test', 'dispatcher', 'Dee');
  const t1 = await member(admin, 't1@example.test', 'technician', 'Tess');
  const t2 = await member(admin, 't2@example.test', 'technician', 'Tom');
  const techs = (await disp.get('/api/technicians')).json.data;
  const tess = techs.find((t) => t.name === 'Tess'), tom = techs.find((t) => t.name === 'Tom');
  check('accepting a technician invite creates the technician', tess && tom, techs);
  const c1 = await make(disp, 'customers', { name: 'Tess customer' }), c2 = await make(disp, 'customers', { name: 'Tom customer' });
  const j1 = await make(disp, 'jobs', { title: 'Tess job', customerId: c1.id, technicianId: tess.id });
  const j2 = await make(disp, 'jobs', { title: 'Tom job', customerId: c2.id, technicianId: tom.id });
  const j3 = await make(disp, 'jobs', { title: 'Open job', customerId: c2.id });
  check('a dispatcher sees every job', (await disp.get('/api/jobs')).json.total === 3);

  const mine = await t1.get('/api/jobs');
  check('a technician lists only their own jobs', mine.json.total === 1 && mine.json.data[0].id === j1.id, mine.text);
  for (const [name, id] of [["another technician's", j2.id], ['an unassigned', j3.id]]) {
    const r = await Promise.all([t1.get(`/api/jobs/${id}`), t1.patch(`/api/jobs/${id}`, { description: 'x' }), t1.post(`/api/jobs/${id}/transitions/start`, {})]);
    check(`${name} job is 404 to read, update and move`, r.every((x) => x.status === 404), r.map((x) => x.status));
  }
  const page = await t1.get(`/jobs/${j2.id}`);
  check("another technician's job page shows nothing of it", !page.text.includes('Tom job'), page.status);
  check('own job can be updated', (await t1.patch(`/api/jobs/${j1.id}`, { description: 'Bring ladder' })).status === 200);
  check('own job can be started', (await t1.post(`/api/jobs/${j1.id}/transitions/start`, {})).status === 200);
  const cust = await t1.get('/api/customers');
  check('a technician sees only the customers of their jobs', cust.json.total === 1 && cust.json.data[0].id === c1.id, cust.text);
  check("another job's customer is 404", (await t1.get(`/api/customers/${c2.id}`)).status === 404);

  const wrong = {
    'create a job': t1.post('/api/jobs', { title: 'x', customerId: c1.id }),
    'delete own job': t1.del(`/api/jobs/${j1.id}`),
    'cancel own job': t1.post(`/api/jobs/${j1.id}/transitions/cancel`, {}),
    'reassign own job': t1.patch(`/api/jobs/${j1.id}`, { technicianId: tom.id }),
    'create a customer': t1.post('/api/customers', { name: 'x' }),
    'update a customer': t1.patch(`/api/customers/${c1.id}`, { name: 'x' }),
    'delete a technician': t1.del(`/api/technicians/${tess.id}`),
    'open the team page': t1.get('/team'),
    'open the new-customer page': t1.get('/customers/create'),
    'invite an admin': t1.post('/team/invite', new URLSearchParams({ role: 'admin', name: 'x' })),
    'dispatcher opens the team page': disp.get('/team'),
    'dispatcher invites': disp.post('/team/invite', new URLSearchParams({ role: 'admin', name: 'x' })),
  };
  for (const [k, p] of Object.entries(wrong)) { const r = await p; check(`wrong role, ${k}: 403`, r.status === 403, [r.status, r.text.slice(0, 200)]); }

  const batch = await t1.req('PATCH', '/api/jobs/_batch', { items: [{ id: j1.id, technicianId: tom.id }] });
  const viaMCP = await tool(t1, 'jobs_update', { id: j1.id, technician_id: tom.id });
  const after = (await disp.get(`/api/jobs/${j1.id}`)).json.data;
  check('reassigning through batch or MCP is refused too', batch.status >= 400 && toolFailed(viaMCP) && after.technicianId === tess.id, [batch.status, toolText(viaMCP), after]);
  const via = await t1.get('/api/customers?include=jobs');
  check('includes do not leak other jobs', !via.text.includes('Tom job'), via.text);
  const ev = await listen(t1, '/api/jobs/_events', async () => {
    await disp.patch(`/api/jobs/${j2.id}`, { description: 'TOM ONLY' }); await disp.patch(`/api/jobs/${j1.id}`, { description: 'TESS ONLY' });
  });
  check("a technician's event stream has only their jobs", ev.text.includes('TESS ONLY') && !ev.text.includes('TOM ONLY'), ev.text);
  const mt = await tool(t1, 'jobs_get', { id: j2.id });
  check("MCP: another technician's job is refused", toolFailed(mt) && !toolText(mt).includes('Tom job'), toolText(mt));

  const thief = await signUp(s.base, 'thief@example.test');
  const reuse = await thief.post('/join', new URLSearchParams({ code: t1.code }));
  check('an invitation works once', reuse.location === '/join?error=invite', reuse.location);
  const members = await admin.get('/team');
  const uid = members.text.match(/name="user"[^>]*value="([^"]+)"|value="([^"]+)"[^>]*name="user"/);
  const other = await company(s.base, 'z@example.test', 'Zulu');
  const xrm = await other.post('/team/remove', new URLSearchParams({ user: uid[1] || uid[2] }));
  check("an admin cannot remove another company's member", xrm.status === 404, xrm.status);

  const p = await newPage(s.base, { signIn: 't1@example.test' });
  await p.goto(s.base + '/jobs');
  await p.locator('main a', { hasText: 'Tess job' }).first().click(); await p.waitForURL(/\/jobs\/[0-9a-f-]{36}/);
  await p.fill('#eui-f-description', 'Done via the browser'); await p.click('#eui-jobs-save'); await p.waitForLoadState('networkidle');
  await p.waitForTimeout(500);
  check('browser: a technician updates their job', (await disp.get(`/api/jobs/${j1.id}`)).json.data.description === 'Done via the browser', await p.locator('body').innerText());
  await p.goto(p.url().split('?')[0]);
  await p.getByRole('button', { name: 'Complete' }).click(); await p.waitForTimeout(800);
  check('browser: a technician completes their job', (await disp.get(`/api/jobs/${j1.id}`)).json.data.status === 'completed');
  await s.stop();
};
