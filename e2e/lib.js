// Shared helpers for the browser checks. Run: BASE=http://localhost:8080 node e2e/levelN.js
const { chromium } = require('playwright');
const BASE = process.env.BASE || 'http://localhost:8080';
const RUN = Date.now().toString(36);
const PASSWORD = 'made-up-pass-123';
let failed = 0;

function check(name, ok, detail = '') {
  if (!ok) failed++;
  console.log(`${ok ? 'PASS' : 'FAIL'}  ${name}${ok ? '' : '  ' + detail}`);
}

async function register(page, email) {
  await page.goto(BASE + '/register');
  await page.fill('[name=email]', email);
  await page.fill('[name=password]', PASSWORD);
  await page.locator('main').getByRole('button', { name: 'Create account' }).click();
  await page.waitForURL('**/login?registered=1');
}

async function login(page, email, password = PASSWORD) {
  await page.goto(BASE + '/login');
  await page.fill('[name=email]', email);
  await page.fill('[name=password]', password);
  await page.locator('main').getByRole('button', { name: 'Sign in' }).click();
  await page.waitForURL((u) => !u.pathname.startsWith('/login'));
}

async function pick(page, label, text) {
  const box = page.getByRole('combobox', { name: label });
  await box.click();
  await box.fill(text);
  await page.getByRole('option', { name: text }).first().click();
}

// api sends JSON with the page's own session cookie and CSRF header.
async function api(page, method, path, data) {
  const cookies = await page.context().cookies(BASE);
  const csrf = cookies.find((c) => c.name === '__Host-auth_csrf' || c.name === 'auth_csrf');
  const res = await page.request.fetch(BASE + path, {
    method, data, maxRedirects: 0,
    headers: { 'X-CSRF-Token': csrf ? csrf.value : '', Accept: 'application/json' },
  });
  const text = await res.text();
  let json = null;
  try { json = JSON.parse(text); } catch {}
  return { status: res.status(), json, text };
}

async function newPage(browser, options = {}) {
  const ctx = await browser.newContext({ viewport: { width: 1200, height: 900 }, ignoreHTTPSErrors: !!process.env.INSECURE, ...options });
  const page = await ctx.newPage();
  page.setDefaultTimeout(8000);
  return page;
}

async function run(fn) {
  const browser = await chromium.launch();
  try { await fn(browser); } catch (e) { check('run finishes', false, e.stack); }
  await browser.close();
  console.log(failed ? `${failed} FAILED` : 'ALL PASSED');
  process.exit(failed ? 1 : 0);
}

// mcp calls one MCP method as the page's session.
let rpcId = 0;
async function mcp(page, method, params) {
  const r = await api(page, 'POST', '/mcp', { jsonrpc: '2.0', id: ++rpcId, method, params });
  return r.json || { raw: r.text, status: r.status };
}
const tool = (page, name, args) => mcp(page, 'tools/call', { name, arguments: args });

// make creates one record over the API and returns its id.
async function make(page, entity, data) {
  const r = await api(page, 'POST', `/api/${entity}`, data);
  if (r.status !== 201) throw new Error(`create ${entity}: ${r.status} ${r.text}`);
  return r.json.data?.id || r.json.id;
}

module.exports = { mcp, tool, make, BASE, RUN, PASSWORD, check, register, login, pick, api, newPage, run };
