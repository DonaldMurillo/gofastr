// Level 4: a status change in one browser shows on another open board without a reload, and never crosses companies.
import { chromium, startApp, signUp, create, pick, check } from './lib.mjs';

const app = await startApp();
const browser = await chromium.launch();
const person = async (email, company) => {
  const page = await (await browser.newContext({ viewport: { width: 1280, height: 800 } })).newPage();
  await signUp(page, app.base, email, company);
  return page;
};
const invite = async (admin, role, email) => {
  await admin.goto(app.base + '/team');
  await admin.selectOption('form[action="/team/invites"] [name=role]', role);
  await admin.getByRole('button', { name: 'Create invite' }).click();
  const link = (await admin.locator('#invite-link').innerText()).trim();
  const page = await person(email);
  await page.goto(link); await page.fill('[name=name]', email); await page.getByRole('button', { name: 'Join' }).click();
  await page.waitForURL(app.base + '/jobs');
  return page;
};
const watch = async (page) => {
  const seen = { loads: 0, frames: '' };
  page.on('framenavigated', (f) => { if (f === page.mainFrame()) seen.loads++; });
  await page.goto(app.base + '/board'); await page.waitForTimeout(800); seen.loads = 0;
  await page.evaluate(() => { window.__sameDocument = true; });
  return seen;
};
try {
  const admin = await person('admin@acme.test', 'Acme');
  const dispatcher = await invite(admin, 'dispatcher', 'dispatch@acme.test');
  const tech = await invite(admin, 'technician', 'tech@acme.test');
  const rival = await person('b@bolt.test', 'Bolt');
  await create(admin, app.base, '/customers', (p) => p.fill('[name=name]', 'Harbor Cafe'));
  await create(admin, app.base, '/jobs', async (p) => { await p.fill('[name=title]', 'Fix freezer'); await pick(p, /Customer/, 'Harbor Cafe'); });

  const [seen, techSeen, rivalSeen] = [await watch(admin), await watch(tech), await watch(rival)];
  await dispatcher.goto(app.base + '/board');
  const card = (page, column) => page.locator(`[data-column=${column}] article`, { hasText: 'Fix freezer' });
  check(await card(admin, 'new').count() === 1, 'the admin sees the job under New');

  const started = Date.now();
  await dispatcher.getByRole('button', { name: 'Schedule: Fix freezer' }).click();
  await card(admin, 'scheduled').waitFor({ timeout: 5000 });
  console.log(`      seen by the other browser after ${Date.now() - started} ms`);
  check(await card(admin, 'new').count() === 0, 'the job moved to Scheduled in the other browser');
  await card(dispatcher, 'scheduled').waitFor({ timeout: 5000 });
  check(true, 'the board that made the change updated too');

  await dispatcher.goto(app.base + '/jobs');
  await dispatcher.getByRole('link', { name: 'Fix freezer' }).first().click();
  await dispatcher.getByRole('button', { name: 'Start', exact: true }).click();
  await card(admin, 'in_progress').waitFor({ timeout: 5000 });
  check(true, 'a change made on the job page reaches the board too');

  await create(dispatcher, app.base, '/jobs', async (p) => {
    await p.fill('[name=title]', 'New boiler'); await pick(p, /Customer/, 'Harbor Cafe'); await pick(p, /Technician/, 'tech@acme.test');
  });
  await admin.locator('[data-column=new] article', { hasText: 'New boiler' }).waitFor({ timeout: 5000 });
  await tech.locator('[data-column=new] article', { hasText: 'New boiler' }).waitFor({ timeout: 5000 });
  check(await card(tech, 'in_progress').count() === 0, 'a technician board gains their own new job and no other');
  check(await rival.locator('article').count() === 0, "another company's board stays empty");
  for (const [page, s, who] of [[admin, seen, 'admin'], [tech, techSeen, 'technician'], [rival, rivalSeen, 'rival']]) {
    check(s.loads === 0 && await page.evaluate(() => window.__sameDocument === true), `the ${who} page never reloaded`);
  }
  if (process.env.SHOTS) {
    await admin.screenshot({ path: process.env.SHOTS + '/board.png' });
    await admin.setViewportSize({ width: 390, height: 844 }); await admin.screenshot({ path: process.env.SHOTS + '/board-phone.png' });
  }
  console.log('level 4 PASS');
} catch (e) {
  console.error(e.message, app.log().slice(-1500)); process.exitCode = 1;
} finally {
  await browser.close(); await app.stop();
}
