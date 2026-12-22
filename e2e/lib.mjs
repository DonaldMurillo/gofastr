// Shared helpers: start the built binary on its own port and database, and drive it with Playwright.
import { spawn } from 'node:child_process';
import { mkdtempSync, rmSync } from 'node:fs';
import { createServer } from 'node:net';
import { tmpdir } from 'node:os';
import { join, resolve } from 'node:path';
import { createRequire } from 'node:module';
import { randomBytes } from 'node:crypto';

const require = createRequire(import.meta.url);
export const { chromium } = require('playwright');

const freePort = () => new Promise((ok) => {
  const s = createServer().listen(0, '127.0.0.1', () => { const { port } = s.address(); s.close(() => ok(port)); });
});

// A release option keeps the data folder and secrets of an earlier start, as a redeploy does.
export async function startApp(extraEnv = {}, release = {}) {
  const dir = release.dir ?? mkdtempSync(join(tmpdir(), 'fieldops-e2e-'));
  const port = release.port ?? await freePort();
  const env = {
    ...process.env, GOFASTR_DEV: '', GOFASTR_DOTENV: 'off', PORT: `localhost:${port}`,
    DATABASE_URL: `file:${join(dir, 'app.db')}`, DATA_DIR: dir, SMTP_HOST: '127.0.0.1', SMTP_PORT: '9',
    JWT_SECRET: randomBytes(32).toString('hex'), GOFASTR_SECRET: randomBytes(32).toString('hex'), ...release.secrets, ...extraEnv,
  };
  const secrets = { JWT_SECRET: env.JWT_SECRET, GOFASTR_SECRET: env.GOFASTR_SECRET };
  const proc = spawn(resolve('bin/fieldops'), [], { env, cwd: dir });
  let log = '';
  proc.stdout.on('data', (d) => { log += d; });
  proc.stderr.on('data', (d) => { log += d; });
  const base = `http://localhost:${port}`;
  for (let i = 0; ; i++) {
    try { if ((await fetch(base + '/healthz')).ok) break; } catch { /* not up yet */ }
    if (i > 100 || proc.exitCode !== null) throw new Error('app did not start\n' + log);
    await new Promise((r) => setTimeout(r, 100));
  }
  return {
    base, dir, port, secrets, log: () => log,
    async stop({ keep = false } = {}) {
      proc.kill('SIGTERM');
      await new Promise((r) => (proc.exitCode === null ? proc.on('exit', r) : r()));
      if (!keep) rmSync(dir, { recursive: true, force: true });
    },
  };
}

export function check(ok, what) {
  if (!ok) throw new Error('FAIL ' + what);
  console.log('  ok  ' + what);
}

export const PASSWORD = 'correct-horse-battery';

export async function signUp(page, base, email, company) {
  page.setDefaultTimeout(8000);
  await page.goto(base + '/register');
  await page.fill('[name=email]', email);
  await page.fill('[name=password]', PASSWORD);
  await page.click('main button[type=submit]');
  await page.waitForURL(/\/login/);
  await page.fill('[name=email]', email);
  await page.fill('[name=password]', PASSWORD);
  await page.click('main button[type=submit]');
  await page.waitForURL((u) => u.pathname !== '/login');
  if (!company) return;
  await page.goto(base + '/welcome');
  await page.fill('[name=name]', company);
  await page.click('main button[type=submit]');
  await page.waitForURL(base + '/jobs');
}

// pick chooses a relation in the entity form's search box.
export async function pick(page, label, text) {
  const box = page.getByRole('combobox', { name: label });
  await box.fill(text);
  await page.getByRole('option', { name: text }).first().click();
}

export async function create(page, base, path, fill) {
  await page.goto(base + path + '/create');
  await fill(page);
  await page.click('main button[type=submit][id$="-save"]');
  await page.waitForURL(base + path);
  await page.goto(base + path);
}
