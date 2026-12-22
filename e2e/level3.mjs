// Level 3 in the browser: an admin invites a technician, who sees and updates only their own job.
import { chromium, startApp, signUp, create, pick, check } from './lib.mjs';

const app = await startApp();
const browser = await chromium.launch();
try {
  const admin = await (await browser.newContext()).newPage();
  await signUp(admin, app.base, 'admin@acme.test', 'Acme');
  await admin.goto(app.base + '/team');
  await admin.selectOption('form[action="/team/invites"] [name=role]', 'technician');
  await admin.getByRole('button', { name: 'Create invite' }).click();
  const link = (await admin.locator('#invite-link').innerText()).trim();

  const tech = await (await browser.newContext()).newPage();
  await signUp(tech, app.base, 'riley@acme.test');
  await tech.goto(link);
  await tech.fill('[name=name]', 'Riley Voss');
  await tech.getByRole('button', { name: 'Join' }).click();
  await tech.waitForURL(app.base + '/jobs');

  await create(admin, app.base, '/customers', (p) => p.fill('[name=name]', 'Harbor Cafe'));
  await create(admin, app.base, '/jobs', async (p) => {
    await p.fill('[name=title]', 'Fix freezer'); await pick(p, /Customer/, 'Harbor Cafe'); await pick(p, /Technician/, 'Riley Voss');
  });
  await create(admin, app.base, '/jobs', async (p) => { await p.fill('[name=title]', 'Office only'); await pick(p, /Customer/, 'Harbor Cafe'); });

  await tech.goto(app.base + '/jobs');
  const list = await tech.locator('main').innerText();
  check(list.includes('Fix freezer') && !list.includes('Office only'), 'the technician lists only their own job');
  check(await tech.getByRole('link', { name: 'Team' }).count() === 0, 'the technician has no Team link');
  check(await tech.locator('main a[href="/jobs/create"]').count() === 0, 'the technician has no New job button');
  await tech.getByRole('link', { name: 'Fix freezer' }).first().click();
  await tech.fill('[name=description]', 'Compressor swapped');
  await tech.click('main button[type=submit][id$="-save"]');
  await tech.waitForTimeout(700);
  await tech.reload();
  check(await tech.inputValue('[name=description]') === 'Compressor swapped', 'the technician saves a description');
  check((await tech.locator('main').innerText()).includes('Harbor Cafe'), 'the technician sees whom the job is for');
  if (process.env.SHOTS) {
    await tech.screenshot({ path: process.env.SHOTS + '/tech-job.png' });
    await admin.goto(app.base + '/team'); await admin.screenshot({ path: process.env.SHOTS + '/team.png' });
  }
  console.log('level 3 PASS');
} catch (e) {
  console.error(e.message, app.log().slice(-1500)); process.exitCode = 1;
} finally {
  await browser.close(); await app.stop();
}
