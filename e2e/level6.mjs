// Level 6 in the browser: upload a photo from a job page, see it, and fail to fetch it as another company.
import { chromium, startApp, signUp, create, pick, check } from './lib.mjs';

const app = await startApp();
const browser = await chromium.launch();
try {
  const page = await (await browser.newContext()).newPage();
  await signUp(page, app.base, 'admin@acme.test', 'Acme');
  await create(page, app.base, '/customers', (p) => p.fill('[name=name]', 'Harbor Cafe'));
  await create(page, app.base, '/jobs', async (p) => { await p.fill('[name=title]', 'Fix freezer'); await pick(p, /Customer/, 'Harbor Cafe'); });
  const photo = await page.screenshot();
  await create(page, app.base, '/files', async (p) => {
    await pick(p, /Job/, 'Fix freezer'); await p.fill('[name=caption]', 'Freezer door');
    await p.setInputFiles('input[type=file]', { name: 'door.png', mimeType: 'image/png', buffer: photo });
  });
  await page.getByRole('link', { name: 'Freezer door' }).first().click();
  await page.waitForURL(/\/files\/[0-9a-f-]{36}/);
  const href = await page.locator('main [href^="/uploads/"], main [src^="/uploads/"]').first().evaluate((e) => e.getAttribute('href') || e.getAttribute('src'));
  const mine = await page.request.get(app.base + href);
  check(mine.status() === 200 && (await mine.body()).equals(photo), 'the uploaded photo downloads unchanged');
  if (process.env.SHOTS) await page.screenshot({ path: process.env.SHOTS + '/file.png' });
  const rival = await (await browser.newContext()).newPage();
  await signUp(rival, app.base, 'b@bolt.test', 'Bolt');
  check((await rival.request.get(app.base + href)).status() === 404, 'another company gets 404 for the same address');
  console.log('level 6 PASS');
} catch (e) {
  console.error(e.message, app.log().slice(-1500)); process.exitCode = 1;
} finally {
  await browser.close(); await app.stop();
}
