// Level 10: an outside agent uses the MCP tools with a person's own permissions.
// The agent holds only a bearer token: no cookie, no browser.
const { BASE, RUN, check, api, run } = require('./lib');
const { crew, founder } = require('./setup');

async function agent(token) {
  let id = 0, session = null;
  const rpc = async (method, params, notify) => {
    const headers = { 'Content-Type': 'application/json', Accept: 'application/json, text/event-stream', 'MCP-Protocol-Version': '2025-11-25' };
    if (token) headers.Authorization = `Bearer ${token}`;
    if (session) headers['Mcp-Session-Id'] = session;
    const res = await fetch(`${BASE}/mcp`, { method: 'POST', headers, body: JSON.stringify({ jsonrpc: '2.0', ...(notify ? {} : { id: ++id }), method, params }) });
    session = res.headers.get('mcp-session-id') || session;
    const text = await res.text();
    const line = text.split('\n').find((l) => l.startsWith('data:'));
    try { return JSON.parse(line ? line.slice(5) : text); } catch { return { status: res.status, text }; }
  };
  await rpc('initialize', { protocolVersion: '2025-11-25', capabilities: {}, clientInfo: { name: 'outside-agent', version: '1' } });
  await rpc('notifications/initialized', {}, true);
  return {
    tools: async () => ((await rpc('tools/list', {})).result?.tools || []).map((t) => t.name),
    call: async (name, args = {}) => JSON.stringify(await rpc('tools/call', { name, arguments: args })),
  };
}

async function token(page, name, access) {
  await page.goto(BASE + '/agents');
  await page.fill('[name=name]', name);
  await page.selectOption('[name=access]', access);
  await page.getByRole('button', { name: 'Create token' }).click();
  await page.getByText('Copy this token now').waitFor();
  return (await page.locator('main').innerText()).match(/gfsk_[0-9a-f]+/)[0];
}

run(async (browser) => {
  const tag = `L10${RUN}`;
  const { admin, dispatcher, tess, tessJob, omarJob, mail } = await crew(browser, tag);
  const other = await founder(browser, `l10x-${RUN}@example.com`, `Other ${tag}`);
  const tessToken = await token(tess, 'Tess agent', 'update');
  if (process.env.TOKEN_FILE) require('fs').writeFileSync(process.env.TOKEN_FILE, JSON.stringify({ token: tessToken, own: tessJob.id, others: omarJob.id }));
  const tech = await agent(tessToken);

  const names = await tech.tools();
  check('the agent sees the job tools', ['jobs_list', 'jobs_get', 'jobs_update'].every((n) => names.includes(n)), names.join());
  check('but no tool its owner may not use', !names.some((n) => ['jobs_create', 'jobs_delete', 'customers_create', 'customer_emails_list'].includes(n)), names.join());
  let out = await tech.call('jobs_list');
  check('jobs_list holds only its own job', out.includes(`Tess job ${tag}`) && !out.includes('Omar'), out.slice(0, 400));
  out = await tech.call('jobs_list', { q: 'Omar' });
  check("searching for another technician's job finds nothing", !out.includes('Omar job'), out.slice(0, 400));
  for (const [name, args] of [['jobs_get', {}], ['jobs_update', { workSummary: 'x' }], ['jobs_transition_start', {}]]) {
    const real = names.find((n) => n === name || (name.includes('transition') && /start/.test(n))) || name;
    out = await tech.call(real, { id: omarJob.id, ...args });
    check(`${real} on another technician's job is not found`, /not.found/i.test(out) && !/tool .{0,60}not found/i.test(out) && !out.includes('Omar'), out.slice(0, 400));
  }
  out = await tech.call('jobs_update', { id: tessJob.id, workSummary: `By agent ${tag}` });
  check('the agent updates its own job', out.includes(`By agent ${tag}`), out.slice(0, 400));
  const start = names.find((n) => /start/.test(n) && /jobs/.test(n));
  out = await tech.call(start, { id: tessJob.id });
  check(`${start} moves its own job`, out.includes('in_progress'), out.slice(0, 400));
  out = await tech.call('jobs_update', { id: tessJob.id, title: 'Renamed' });
  check('the field rule holds for the agent', /can change only/.test(out), out.slice(0, 400));
  out = await tech.call('jobs_delete', { id: tessJob.id });
  check('the agent cannot delete its job', /error|not found/i.test(out) && (await api(admin, 'GET', `/api/jobs/${tessJob.id}`)).status === 200, out.slice(0, 300));
  await admin.goto(BASE + '/admin/audit');
  check('the audit log names the technician for the agent\'s change', (await admin.locator('tbody').innerText()).replace(/\s+/g, ' ').includes(`${mail('tess')}) update Job`), (await admin.locator('tbody').innerText()).slice(0, 400));

  const boss = await agent(await token(dispatcher, 'Dispatch agent', 'read'));
  out = await boss.call('jobs_list');
  check("a dispatcher's agent sees every job", out.includes(`Tess job ${tag}`) && out.includes(`Omar job ${tag}`), out.slice(0, 400));
  out = await boss.call('jobs_update', { id: omarJob.id, title: 'Renamed' });
  check('a read-only token cannot update', !out.includes('"title":"Renamed"') && (await api(admin, 'GET', `/api/jobs/${omarJob.id}`)).text.includes('Omar job'), out.slice(0, 300));
  const rival = await agent(await token(other, 'Rival agent', 'update'));
  out = (await rival.call('jobs_list')) + (await rival.call('jobs_get', { id: tessJob.id })) + (await rival.call('customers_list'));
  check("another company's agent sees nothing", !out.includes(tag), out.slice(0, 400));

  const anon = await agent('');
  check('without a token there are no tools and no data', (await anon.tools()).length === 0 && !(await anon.call('jobs_list')).includes(tag));
  const bearer = { headers: { Authorization: `Bearer ${await token(admin, 'Admin agent', 'update')}` }, redirect: 'manual' };
  for (const path of ['/team', '/admin/audit']) check(`even an admin's token cannot open ${path}`, (await fetch(BASE + path, bearer)).status !== 200);
  const mint = await fetch(BASE + '/actions/tokens', { method: 'POST', redirect: 'manual', headers: { ...bearer.headers, 'Content-Type': 'application/x-www-form-urlencoded' }, body: 'name=more&access=update' });
  check('a token cannot mint another token', !(await mint.text()).includes('gfsk_'), String(mint.status));

  await tess.goto(BASE + '/agents');
  check('the token is shown once', !(await tess.content()).includes(tessToken));
  await tess.getByRole('button', { name: 'Revoke Tess agent' }).click();
  await tess.getByText('No tokens yet').waitFor();
  out = await tech.call('jobs_list');
  check('a revoked token stops working', !out.includes(tag), out.slice(0, 300));
});
