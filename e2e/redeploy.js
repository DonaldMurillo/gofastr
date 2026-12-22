// Used by level9.sh: leaves data behind before a redeploy and looks for it after.
const fs = require('fs');
const { BASE, RUN, check, api, make, newPage, run } = require('./lib');
const { founder } = require('./setup');

run(async (browser) => {
  if (process.argv[2] === 'before') {
    const page = await founder(browser, `l9-${RUN}@example.com`, 'Company L9');
    const cookies = await page.context().cookies();
    const session = cookies.find((c) => c.name === '__Host-session');
    check('the session cookie is Secure and HttpOnly', !!session && session.secure && session.httpOnly, JSON.stringify(cookies.map((c) => c.name)));
    const customer = await make(page, 'customers', { name: 'Kept customer' });
    const job = await make(page, 'jobs', { title: 'Kept job', customerId: customer });
    const csrf = cookies.find((c) => c.name === '__Host-auth_csrf').value;
    const file = await page.request.post(`${BASE}/api/job_files`, { headers: { 'X-CSRF-Token': csrf }, multipart: { jobId: job, file: { name: 'form.pdf', mimeType: 'application/pdf', buffer: Buffer.from('%PDF-1.4\n%%EOF\n') } } });
    check('a file uploads', file.status() === 201, await file.text());
    await page.goto(BASE + '/agents');
    await page.fill('[name=name]', 'Kept agent');
    await page.getByRole('button', { name: 'Create token' }).click();
    await page.getByText('Copy this token now').waitFor();
    const token = (await page.locator('main').innerText()).match(/gfsk_[0-9a-f]+/)[0];
    fs.writeFileSync(process.env.STATE, JSON.stringify({ storage: await page.context().storageState(), key: (await file.json()).data?.file || (await file.json()).file, token }));
    return;
  }
  const state = JSON.parse(fs.readFileSync(process.env.STATE));
  const page = await newPage(browser, { storageState: state.storage });
  await page.goto(BASE + '/jobs');
  check('after the redeploy the session still works and the job is there', (await page.locator('main').innerText()).includes('Kept job'), page.url());
  check('the uploaded file is there', (await page.request.get(`${BASE}/files/${state.key}`)).status() === 200);
  const rpc = async (method, params) => (await page.request.post(BASE + '/mcp', { headers: { Authorization: `Bearer ${state.token}`, Accept: 'application/json, text/event-stream' }, data: { jsonrpc: '2.0', id: 1, method, params } })).text();
  check('the agent token still works', (await rpc('tools/call', { name: 'jobs_list', arguments: {} })).includes('Kept job'));
  const tools = await rpc('tools/list', {});
  check('no framework or dev tools are exposed in production', !/"name":"(app_|framework_|contracts_)/.test(tools), tools.slice(0, 500));
});
