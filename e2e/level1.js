// Level 1: accounts, plus CRUD for customers, sites, jobs and technicians through the UI.
const { boot, Client, newPage, pick, check, PASSWORD } = require('./lib');

module.exports = async () => {
  const s = await boot();
  const anon = new Client(s.base);
  for (const e of ['customers', 'sites', 'jobs', 'technicians']) {
    const api = await anon.get('/api/' + e);
    check(`anonymous GET /api/${e} is 401`, api.status === 401, api.status);
    const ui = await anon.get('/' + e);
    check(`anonymous GET /${e} goes to sign-in`, ui.status === 303 && ui.location.startsWith('/login'), ui.status);
  }
  const p = await newPage(s.base);
  await p.goto(s.base + '/register');
  await p.fill('[name=email]', 'owner@example.test'); await p.fill('[name=password]', PASSWORD);
  await p.click('main button[type=submit]'); await p.waitForURL(/\/login/);
  await p.fill('[name=email]', 'owner@example.test'); await p.fill('[name=password]', PASSWORD);
  await p.click('main button[type=submit]'); await p.waitForURL((u) => !u.pathname.startsWith('/login'));
  if (await p.locator('[name=company]').count()) {
    await p.fill('[name=company]', 'Level One Ltd'); await p.click('main button[type=submit]');
    await p.waitForURL((u) => !u.pathname.startsWith('/welcome'));
  }
  const create = async (entity, fields, picks = {}) => {
    await p.goto(`${s.base}/${entity}/create`);
    for (const [k, v] of Object.entries(fields)) await p.fill(`#eui-f-${k}`, v);
    for (const [k, v] of Object.entries(picks)) await pick(p, k, v);
    await p.click(`#eui-${entity}-save`);
    await p.waitForURL(`${s.base}/${entity}`);
    const label = Object.values(fields)[0];
    await p.locator('main', { hasText: label }).waitFor();
    check(`create ${entity} through the UI`, true);
  };
  await create('customers', { name: 'Harbor Bakery', email: 'baker@example.test' });
  await create('sites', { name: 'Main shop', address: '1 Pier Road' }, { customer_id: 'Harbor Bakery' });
  await create('technicians', { name: 'Tess Wrench' });
  await create('jobs', { title: 'Fix oven' }, { customer_id: 'Harbor Bakery', site_id: 'Main shop', technician_id: 'Tess Wrench' });
  const row = await p.locator('main').innerText();
  check('job list shows the related customer and technician', row.includes('Harbor Bakery') && row.includes('Tess Wrench'), row);

  await p.locator('main a', { hasText: 'Fix oven' }).first().click();
  await p.waitForURL(/\/jobs\/[0-9a-f-]{36}/);
  await p.fill('#eui-f-title', 'Fix the big oven'); await p.click('#eui-jobs-save');
  await p.waitForLoadState('networkidle');
  await p.goto(s.base + '/jobs');
  check('update a job through the UI', (await p.locator('main').innerText()).includes('Fix the big oven'));
  await p.goto(s.base + '/customers'); await p.locator('main a', { hasText: 'Harbor Bakery' }).first().click();
  await p.waitForURL(/\/customers\/[0-9a-f-]{36}/);
  await p.goto(p.url() + '?tab=related');
  const rel = await p.locator('main').innerText();
  check('customer record lists its related sites and jobs', rel.includes('Main shop') && rel.includes('Fix the big oven'), rel);

  await p.goto(s.base + '/jobs'); await p.locator('main a', { hasText: 'Fix the big oven' }).first().click();
  await p.waitForURL(/\/jobs\/[0-9a-f-]{36}/); const jobURL = p.url();
  await p.click('#eui-jobs-menu, main [data-cui-comp=ui-menu] summary'); 
  await p.getByRole('menuitem', { name: /delete/i }).click();
  await p.locator('dialog[open] button, [role=alertdialog] button, [role=dialog] button', { hasText: /delete/i }).last().click();
  await p.waitForURL(s.base + '/jobs');
  await p.reload();
  check('delete a job through the UI', !(await p.locator('main').innerText()).includes('Fix the big oven'));
  check('no page errors', p.errors.length === 0, p.errors);
  await s.stop();
};
