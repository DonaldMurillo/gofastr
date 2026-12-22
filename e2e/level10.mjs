// Level 10: an outside MCP client (the official SDK) signs in with a technician's token.
// Needs @modelcontextprotocol/sdk on NODE_PATH, like playwright.
import { createRequire } from 'node:module';
import { chromium, startApp, signUp, create, pick, check } from './lib.mjs';

const require = createRequire(import.meta.url);
const { Client } = require('@modelcontextprotocol/sdk/client/index.js');
const { StreamableHTTPClientTransport } = require('@modelcontextprotocol/sdk/client/streamableHttp.js');

const app = await startApp();
const browser = await chromium.launch();
const person = async (email, company) => {
  const page = await (await browser.newContext()).newPage();
  await signUp(page, app.base, email, company);
  return page;
};
const technician = async (admin, name) => {
  await admin.goto(app.base + '/team');
  await admin.getByRole('button', { name: 'Create invite' }).click();
  const link = (await admin.locator('#invite-link').innerText()).trim();
  const page = await person(`${name}@acme.test`);
  await page.goto(link); await page.fill('[name=name]', name); await page.getByRole('button', { name: 'Join' }).click();
  await page.waitForURL(app.base + '/jobs');
  return page;
};
const agent = async (page) => {
  await page.goto(app.base + '/agents');
  await page.fill('main [name=name]', 'assistant');
  await page.getByRole('button', { name: 'Create token' }).click();
  const token = (await page.locator('#agent-token').innerText()).trim();
  const client = new Client({ name: 'outside-agent', version: '1.0.0' });
  await client.connect(new StreamableHTTPClientTransport(new URL(app.base + '/mcp'), { requestInit: { headers: { Authorization: `Bearer ${token}` } } }));
  return client;
};
const call = async (client, name, args = {}) => {
  try { return JSON.stringify(await client.callTool({ name, arguments: args })); } catch (e) { return 'refused: ' + e.message; }
};
try {
  const admin = await person('admin@acme.test', 'Acme');
  const riley = await technician(admin, 'riley');
  await technician(admin, 'sam');
  await create(admin, app.base, '/customers', (p) => p.fill('[name=name]', 'Harbor Cafe'));
  for (const [title, who] of [['Riley job', 'riley'], ['Sam job', 'sam']]) {
    await create(admin, app.base, '/jobs', async (p) => { await p.fill('[name=title]', title); await pick(p, /Customer/, 'Harbor Cafe'); await pick(p, /Technician/, who); });
  }
  const rows = (await (await admin.request.get(app.base + '/api/jobs')).json()).data;
  const id = (title) => rows.find((j) => j.title === title).id;

  const [office, tech] = [await agent(admin), await agent(riley)];
  const all = await call(office, 'jobs_list');
  check(all.includes('Riley job') && all.includes('Sam job'), "the admin's agent lists every job");
  const mine = await call(tech, 'jobs_list');
  check(mine.includes('Riley job') && !mine.includes('Sam job'), "the technician's agent lists only their job");
  check((await call(tech, 'jobs_get', { id: id('Sam job') })).includes('404'), "another technician's job answers 404");
  check((await call(tech, 'jobs_update', { id: id('Sam job'), description: 'pwned' })).includes('404'), "updating another technician's job answers 404");
  check((await call(office, 'jobs_schedule', { id: id('Riley job') })).includes('scheduled'), "the admin's agent schedules a job");
  await riley.goto(app.base + '/board'); await riley.waitForTimeout(500);
  check((await call(tech, 'jobs_start', { id: id('Riley job') })).includes('in_progress'), "the technician's agent starts their job");
  await riley.locator('[data-column=in_progress] article', { hasText: 'Riley job' }).waitFor();
  check(true, "the agent's change shows on the open board");
  const tools = (await tech.listTools()).tools.map((t) => t.name);
  check(tools.includes('jobs_update') && !tools.includes('jobs_delete') && !tools.includes('jobs_create'), 'the technician agent is offered only tools it may use');

  await riley.goto(app.base + '/agents');
  await riley.getByRole('button', { name: 'Revoke assistant' }).click();
  await riley.waitForLoadState();
  check(!(await call(tech, 'jobs_list')).includes('Riley job'), 'a revoked token stops working');
  console.log('level 10 PASS');
} catch (e) {
  console.error(e.message, app.log().slice(-1500)); process.exitCode = 1;
} finally {
  await browser.close(); await app.stop();
}
