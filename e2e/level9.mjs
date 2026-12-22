// Level 9, the part that runs without a server: a production start in an empty folder, then a redeploy
// that keeps the session, the data, the files and an email that was still waiting.
import { createServer } from 'node:net';
import { chromium, startApp, signUp, create, pick, check } from './lib.mjs';

const caught = [];
const catcher = createServer((c) => {
  let data = null; let rest = '';
  c.write('220 catcher\r\n');
  c.on('error', () => {});
  c.on('data', (chunk) => {
    rest += chunk;
    for (let i; (i = rest.indexOf('\r\n')) >= 0;) {
      const line = rest.slice(0, i); rest = rest.slice(i + 2);
      if (data !== null) { if (line === '.') { caught.push(data); data = null; c.write('250 stored\r\n'); } else data += line + '\n'; continue; }
      if (/^DATA/i.test(line)) { data = ''; c.write('354 go\r\n'); } else if (/^QUIT/i.test(line)) { c.end('221 bye\r\n'); } else c.write('250 ok\r\n');
    }
  });
});
await new Promise((ok) => catcher.listen(0, '127.0.0.1', ok));

const mode = { GOFASTR_ENV: 'production', GOFASTR_DISK: 'persistent', GOFASTR_REPLICAS: '1', EMAIL_RETRY_DELAY: '1s' };
let app = await startApp(mode);
const browser = await chromium.launch();
try {
  const page = await browser.newPage();
  await signUp(page, app.base, 'admin@acme.test', 'Acme');
  await create(page, app.base, '/customers', async (p) => { await p.fill('[name=name]', 'Harbor Cafe'); await p.fill('[name=email]', 'harbor@customer.test'); });
  await create(page, app.base, '/jobs', async (p) => { await p.fill('[name=title]', 'Fix freezer'); await pick(p, /Customer/, 'Harbor Cafe'); });
  const photo = await page.screenshot();
  await create(page, app.base, '/files', async (p) => {
    await pick(p, /Job/, 'Fix freezer'); await p.fill('[name=caption]', 'Door');
    await p.setInputFiles('input[type=file]', { name: 'door.png', mimeType: 'image/png', buffer: photo });
  });
  const file = (await (await page.request.get(app.base + '/api/attachments')).json()).data[0].file;
  await page.goto(app.base + '/board');
  for (const move of ['Schedule', 'Start', 'Complete']) await page.getByRole('button', { name: `${move}: Fix freezer` }).click();
  await page.locator('[data-column=completed] article').waitFor();
  check(caught.length === 0, 'mail is down, so the completion email waits');

  await app.stop({ keep: true });
  app = await startApp({ ...mode, SMTP_PORT: String(catcher.address().port) }, app);
  await page.goto(app.base + '/jobs');
  check(new URL(page.url()).pathname === '/jobs', 'the session survives the redeploy');
  check((await page.locator('main').innerText()).includes('Fix freezer'), 'the data survives the redeploy');
  check((await (await page.request.get(app.base + '/uploads/' + file)).body()).equals(photo), 'the uploaded file survives the redeploy');
  for (let i = 0; i < 100 && !caught.length; i++) await new Promise((r) => setTimeout(r, 200));
  check(caught.length === 1 && caught[0].includes('Fix freezer is complete'), 'the waiting email is sent by the new release, once');
  console.log('level 9 local part PASS (public HTTPS is blocked: no server or domain here)');
} catch (e) {
  console.error(e.message, app.log().slice(-1500)); process.exitCode = 1;
} finally {
  await browser.close(); await app.stop(); catcher.close();
}
