// Level 10: an outside MCP client works with a technician's jobs and nobody else's.
const { boot, company, member, make, Client, mcp, tool, toolText, toolFailed, newPage, check } = require('./lib');

// refused is a failure from the app itself, not from arguments this test got wrong.
const refused = (r) => toolFailed(r) && !/arguments:/.test(toolText(r));

const mint = async (c, access) => {
  const r = await c.post('/agents/create', new URLSearchParams({ name: 'agent ' + access, access }));
  const m = r.text.match(/gfsk_[0-9a-f]{40}/);
  if (!m) throw new Error(`token ${r.status} ${r.text.slice(0, 300)}`);
  return m[0];
};

module.exports = async () => {
  const s = await boot();
  const admin = await company(s.base, 'admin@example.test', 'Alpha');
  const t1 = await member(admin, 't1@example.test', 'technician', 'Tess');
  const t2 = await member(admin, 't2@example.test', 'technician', 'Tom');
  const z = await company(s.base, 'z@example.test', 'Zulu');
  const techs = (await admin.get('/api/technicians')).json.data;
  const tess = techs.find((t) => t.name === 'Tess'), tom = techs.find((t) => t.name === 'Tom');
  const cu = await make(admin, 'customers', { name: 'Harbor Bakery' }), cu2 = await make(admin, 'customers', { name: 'Tom only customer' });
  const mine = await make(admin, 'jobs', { title: 'Tess job', customerId: cu.id, technicianId: tess.id });
  const theirs = await make(admin, 'jobs', { title: 'Tom job', customerId: cu2.id, technicianId: tom.id });
  const note = await make(t2, 'job_notes', { jobId: theirs.id, body: 'Tom note' });
  const zc = await make(z, 'customers', { name: 'Zulu customer' }); await make(z, 'jobs', { title: 'Zulu job', customerId: zc.id });

  const nobody = new Client(s.base);
  const closed = await mcp(nobody, 'tools/list');
  check('without a token the MCP server lists no tools', !closed.result, closed.text);
  const fake = await mcp(new Client(s.base, 'gfsk_' + '0'.repeat(40)), 'tools/list');
  check('nor with a made-up token', !fake.result, fake.text);

  const agent = new Client(s.base, await mint(t1, 'update'));
  const init = await mcp(agent, 'initialize', { protocolVersion: '2025-11-25', capabilities: {}, clientInfo: { name: 'outside-agent', version: '1' } });
  check('the client completes the MCP handshake', init.result && init.result.protocolVersion === '2025-11-25', init.text);
  const names = (await mcp(agent, 'tools/list')).result.tools.map((t) => t.name);
  check('it is offered job tools and no office tools', names.includes('jobs_list') && names.includes('jobs_start') && !names.some((n) => /^(jobs_create|jobs_delete|jobs_cancel|customers_(create|update|delete)|technicians_(create|update|delete))$/.test(n)), names);

  const listed = toolText(await tool(agent, 'jobs_list'));
  check("jobs_list has the technician's job and no other", listed.includes('Tess job') && !/Tom job|Zulu/.test(listed), listed);
  const got = await tool(agent, 'jobs_get', { id: theirs.id });
  check("another technician's job is not found", toolFailed(got) && /not found|404/i.test(toolText(got)) && !toolText(got).includes('Tom job'), toolText(got));
  for (const [t, a] of [['jobs_update', { id: theirs.id, description: 'x' }], ['jobs_start', { id: theirs.id }], ['job_notes_create', { job_id: theirs.id, body: 'x' }], ['job_notes_get', { id: note.id }], ['customers_get', { id: cu2.id }]]) {
    const r = await tool(agent, t, a); check(`${t} on another technician's data fails`, refused(r) && !/Tom (job|note|only)/.test(toolText(r)), toolText(r));
  }
  for (const args of [{ technician_id: tom.id }, { title: 'Tom job' }, { q: 'Tom' }]) {
    const r = await tool(agent, 'jobs_list', args); check(`filtering by ${Object.keys(args)[0]} does not reveal it`, !toolText(r).includes('Tom job'), toolText(r));
  }
  for (const [t, a] of [['jobs_create', { title: 'x', customer_id: cu.id }], ['jobs_delete', { id: mine.id }], ['jobs_cancel', { id: mine.id }], ['jobs_update', { id: mine.id, technician_id: tom.id }]]) {
    const r = await tool(agent, t, a); check(`${t} beyond the role is refused`, refused(r), toolText(r));
  }
  const up = await tool(agent, 'jobs_update', { id: mine.id, description: 'Set by the agent' });
  const st = await tool(agent, 'jobs_start', { id: mine.id }), nt = await tool(agent, 'job_notes_create', { job_id: mine.id, body: 'Agent was here' });
  const now = (await admin.get(`/api/jobs/${mine.id}`)).json.data;
  check("it updates, moves and annotates the technician's job", ![up, st, nt].some(toolFailed) && now.description === 'Set by the agent' && now.status === 'in_progress', [up, st, nt].map((r) => toolText(r).slice(-300)));
  check('the audit log names the technician', (await admin.get('/audit?entity=jobs')).text.includes('t1@example.test'));

  const ro = new Client(s.base, await mint(t1, 'read'));
  check('a read-only token reads', toolText(await tool(ro, 'jobs_list')).includes('Tess job'));
  check('and cannot write', toolFailed(await tool(ro, 'jobs_complete', { id: mine.id })) && (await ro.post(`/api/jobs/${mine.id}/transitions/complete`, {})).status === 403);
  check("the REST API gives the token the same view", (await agent.get('/api/jobs')).json.total === 1 && (await agent.get(`/api/jobs/${theirs.id}`)).status === 404);
  const boss = new Client(s.base, await mint(admin, 'update'));
  const all = toolText(await tool(boss, 'jobs_list'));
  check("an admin's agent sees the whole company and no other", all.includes('Tess job') && all.includes('Tom job') && !all.includes('Zulu'), all);
  const more = await agent.post('/agents/create', new URLSearchParams({ name: 'x', access: 'update' }));
  check('a token cannot mint another token', more.status >= 300 && !more.text.includes('gfsk_'), more.status);
  const pages = await Promise.all(['/audit', '/team', '/emails'].map((u) => boss.get(u)));
  check("an admin's token does not open admin pages", pages.every((r) => r.status !== 200), pages.map((r) => r.status));

  const p = await newPage(s.base, { signIn: 't1@example.test' });
  await p.goto(s.base + '/agents');
  await p.getByRole('button', { name: 'Revoke agent update' }).click(); await p.waitForLoadState('networkidle');
  const dead = await tool(agent, 'jobs_list');
  check('a revoked token stops working', toolFailed(dead) || !dead.result, toolText(dead));
  const team = (await admin.get('/team')).text.split('</form>').find((f) => f.includes('Remove t1@'));
  await admin.post('/team/remove', new URLSearchParams({ user: team.slice(team.lastIndexOf('<form')).match(/<input[^>]*name="user"[^>]*>/)[0].match(/value="([^"]+)"/)[1] }));
  const left = await tool(ro, 'jobs_list');
  check("a removed member's token reads nothing", !toolText(left).includes('Tess job'), toolText(left));
  await s.stop();
};
