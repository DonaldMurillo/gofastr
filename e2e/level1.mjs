// Level 1: logged-out visitors are blocked and CRUD works through the UI.
import { chromium, startApp, signUp, create, pick, check } from './lib.mjs';

const app = await startApp();
const browser = await chromium.launch();
try {
  const page = await browser.newPage();
  for (const path of ['/jobs', '/customers', '/sites', '/technicians', '/notes']) {
    await page.goto(app.base + path);
    check(new URL(page.url()).pathname === '/login', `logged out: ${path} sends you to /login`);
    const api = '/api' + (path === '/notes' ? '/job_notes' : path);
    check((await page.request.get(app.base + api)).status() === 401, `logged out: ${api} answers 401`);
  }

  await signUp(page, app.base, 'owner@acme.test', 'Acme');
  await create(page, app.base, '/customers', (p) => p.fill('[name=name]', 'Harbor Cafe'));
  await create(page, app.base, '/sites', async (p) => {
    await p.fill('[name=name]', 'Pier 4'); await p.fill('[name=address]', '4 Pier Road'); await pick(p, /Customer/, 'Harbor Cafe');
  });
  await create(page, app.base, '/technicians', (p) => p.fill('[name=name]', 'Riley Voss'));
  await create(page, app.base, '/jobs', async (p) => {
    await p.fill('[name=title]', 'Fix walk-in freezer');
    await pick(p, /Customer/, 'Harbor Cafe'); await pick(p, /Site/, 'Pier 4'); await pick(p, /Technician/, 'Riley Voss');
  });
  const row = page.locator('main');
  for (const text of ['Fix walk-in freezer', 'Harbor Cafe', 'Pier 4', 'Riley Voss']) {
    check((await row.innerText()).includes(text), `job list shows ${text}`);
  }

  await page.getByRole('link', { name: 'Fix walk-in freezer' }).first().click();
  await page.waitForURL(/\/jobs\/[0-9a-f-]{36}/);
  const jobURL = page.url();
  await page.fill('[name=title]', 'Replace walk-in freezer');
  await page.click('main button[type=submit][id$="-save"]');
  await page.waitForTimeout(700);
  await page.goto(jobURL);
  check(await page.inputValue('[name=title]') === 'Replace walk-in freezer', 'job edit is saved');

  await page.goto(app.base + '/customers');
  await page.getByRole('link', { name: 'Harbor Cafe' }).first().click();
  await page.waitForURL(/\/customers\/[0-9a-f-]{36}/);
  await page.goto(page.url() + '?tab=related');
  check((await page.locator('main').innerText()).includes('Replace walk-in freezer'), 'customer page lists its related job');

  await page.goto(jobURL);
  await page.locator('main header summary').first().click();
  await page.locator('main header').getByText('Delete', { exact: true }).click();
  await page.locator('dialog[open], [role=dialog], [role=alertdialog]').getByRole('button', { name: /delete/i }).click();
  await page.waitForURL(app.base + '/jobs');
  await page.reload();
  check(!(await page.locator('main').innerText()).includes('Replace walk-in freezer'), 'job delete works');
  console.log('level 1 PASS');
} catch (e) {
  console.error(e.message, app.log().slice(-1500)); process.exitCode = 1;
} finally {
  await browser.close(); await app.stop();
}
