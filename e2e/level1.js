// Level 1: a logged-out visitor is blocked, and CRUD works through the UI.
const { BASE, RUN, check, register, login, pick, newPage, run } = require('./lib');
const { company } = require('./setup');

run(async (browser) => {
  const anon = await newPage(browser);
  for (const path of ['/jobs', '/customers', '/sites', '/technicians', '/notes', '/jobs/create']) {
    await anon.goto(BASE + path);
    check(`logged-out ${path} goes to login`, new URL(anon.url()).pathname === '/login', anon.url());
  }
  for (const e of ['jobs', 'customers', 'sites', 'technicians', 'job_notes']) {
    const r = await anon.request.get(`${BASE}/api/${e}`);
    check(`logged-out GET /api/${e} is 401`, r.status() === 401, String(r.status()));
  }

  const page = await newPage(browser);
  await register(page, `l1-${RUN}@example.com`);
  await login(page, `l1-${RUN}@example.com`);
  await company(page, `L1 ${RUN}`);

  const create = async (base, singular, fill) => {
    await page.goto(`${BASE}${base}/create`);
    await fill();
    await page.getByRole('button', { name: `Create ${singular}` }).click();
    await page.waitForURL(`${BASE}${base}`);
  };
  const customer = `Birch ${RUN}`, site = `Mill ${RUN}`, tech = `Tess ${RUN}`, job = `Boiler ${RUN}`;
  await create('/customers', 'Customer', () => page.fill('[name=name]', customer));
  await page.getByRole('link', { name: customer }).first().waitFor();
  check('created customer is listed', true);
  await create('/sites', 'Site', async () => {
    await page.fill('[name=name]', site);
    await page.fill('[name=address]', '1 Example Way');
    await pick(page, 'Customer', customer);
  });
  await create('/technicians', 'Technician', () => page.fill('[name=name]', tech));
  await create('/jobs', 'Job', async () => {
    await page.fill('[name=title]', job);
    await pick(page, 'Customer', customer);
    await pick(page, 'Site', site);
    await pick(page, 'Technician', tech);
  });
  const row = page.getByRole('row', { name: new RegExp(job) });
  check('job row shows its related customer and technician', (await row.innerText()).includes(customer) && (await row.innerText()).includes(tech), await row.innerText());

  await page.getByRole('link', { name: job }).first().click();
  await page.waitForURL('**/jobs/*-*');
  await page.fill('[name=title]', job + ' edited');
  await page.getByRole('button', { name: /^Save/ }).click();
  await page.goto(BASE + '/jobs');
  check('edited title is stored', await page.getByRole('link', { name: job + ' edited' }).first().isVisible());

  await page.goto(BASE + '/customers');
  await page.getByRole('link', { name: customer }).first().click();
  await page.waitForURL('**/customers/*-*');
  await page.getByRole('tab', { name: /Related/ }).or(page.getByRole('link', { name: /Related/ })).first().click();
  await page.waitForTimeout(500);
  const related = await page.locator('main').innerText();
  check('customer page lists its site and job', related.includes(site) && related.includes(job), related);

  await page.goto(BASE + '/jobs');
  await page.getByRole('row', { name: new RegExp(job) }).locator('summary').click();
  await page.getByRole('menuitem', { name: 'Delete' }).click();
  await page.locator('[role=alertdialog], dialog[open]').getByRole('button', { name: 'Delete' }).click();
  await page.getByText('Job deleted').waitFor();
  await page.goto(BASE + '/jobs');
  check('deleted job is gone', (await page.getByRole('link', { name: job + ' edited' }).count()) === 0);
});
