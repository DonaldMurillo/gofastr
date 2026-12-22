// Shared helpers: boot the built binary on a temp database, drive it over HTTP and Chromium.
const { spawn, execFileSync } = require('child_process');
const fs = require('fs'), os = require('os'), path = require('path'), net = require('net');
const { chromium } = require('playwright');

const root = path.join(__dirname, '..');
const PASSWORD = 'correct-horse-battery';
let failures = 0;

function check(name, ok, detail) {
  if (!ok) failures++;
  console.log(`${ok ? 'PASS' : 'FAIL'}  ${name}${ok || detail === undefined ? '' : '  -> ' + JSON.stringify(detail)}`);
}

const freePort = () => new Promise((res) => {
  const s = net.createServer().listen(0, '127.0.0.1', () => { const p = s.address().port; s.close(() => res(p)); });
});

let binary = process.env.FIELDOPS_BIN;
function build() {
  if (!binary) {
    binary = path.join(fs.mkdtempSync(path.join(os.tmpdir(), 'fieldops-')), 'app');
    execFileSync('go', ['build', '-o', binary, '.'], { cwd: root, stdio: 'inherit' });
  }
  return binary;
}

async function boot(env = {}, dir) {
  const bin = build();
  dir = dir || fs.mkdtempSync(path.join(os.tmpdir(), 'fieldops-run-'));
  const port = env.TEST_PORT || await freePort();
  const base = `http://localhost:${port}`;
  const log = fs.openSync(path.join(dir, 'server.log'), 'a');
  const proc = spawn(bin, [], {
    cwd: dir, stdio: ['ignore', log, log],
    env: { PATH: process.env.PATH, HOME: dir, PORT: `localhost:${port}`, DATABASE_URL: 'file:test.db', JWT_SECRET: 'e2e-only-not-a-secret-e2e-only-not-a-secret', GOFASTR_SECRET: 'e2e-only-not-a-secret-e2e-only-not-a-secret', APP_BASE_URL: base, ...env },
  });
  for (let i = 0; i < 200; i++) {
    if (proc.exitCode !== null) throw new Error('server exited: ' + fs.readFileSync(path.join(dir, 'server.log'), 'utf8'));
    try { if ((await fetch(base + '/healthz')).ok) break; } catch {}
    await new Promise((r) => setTimeout(r, 50));
  }
  return { base, dir, port, log: () => fs.readFileSync(path.join(dir, 'server.log'), 'utf8'),
    stop: () => new Promise((r) => { proc.once('exit', r); proc.kill('SIGTERM'); }) };
}

// Client is an HTTP caller with a cookie jar, or a bearer token.
class Client {
  constructor(base, token) { this.base = base; this.token = token; this.jar = {}; }
  async req(method, url, body, headers = {}) {
    const h = { ...headers };
    const cookies = Object.entries(this.jar).map(([k, v]) => `${k}=${v}`).join('; ');
    if (cookies) h.cookie = cookies;
    if (this.token) h.authorization = `Bearer ${this.token}`;
    const csrf = this.jar['__Host-auth_csrf'] || this.jar.auth_csrf;
    if (csrf && !this.token) h['x-csrf-token'] = decodeURIComponent(csrf);
    if (body !== undefined && !(body instanceof FormData) && !(body instanceof URLSearchParams)) { h['content-type'] ||= 'application/json'; body = JSON.stringify(body); }
    const r = await fetch(this.base + url, { method, body, headers: h, redirect: 'manual' });
    for (const c of r.headers.getSetCookie()) { const [kv] = c.split(';'); const i = kv.indexOf('='); this.jar[kv.slice(0, i)] = kv.slice(i + 1); }
    const buf = Buffer.from(await r.arrayBuffer());
    const text = buf.toString('utf8'); let json; try { json = JSON.parse(text); } catch {}
    return { status: r.status, headers: r.headers, text, json, buf, location: r.headers.get('location') };
  }
  get(u, h) { return this.req('GET', u, undefined, h); }
  post(u, b, h) { return this.req('POST', u, b, h); }
  patch(u, b) { return this.req('PATCH', u, b); }
  del(u) { return this.req('DELETE', u); }
}

async function signUp(base, email) {
  const c = new Client(base);
  await c.get('/login');
  const reg = await c.post('/auth/register', { email, password: PASSWORD });
  if (reg.status >= 300) throw new Error(`register ${reg.status} ${reg.text}`);
  const login = await c.post('/auth/login', { email, password: PASSWORD });
  if (login.status !== 200) throw new Error(`login ${login.status} ${login.text}`);
  c.email = email;
  return c;
}

// company signs up a user and creates their company.
async function company(base, email, name) {
  const c = await signUp(base, email);
  const r = await c.post('/welcome', new URLSearchParams({ company: name, _csrf: '' }));
  if (r.status !== 303) throw new Error(`welcome ${r.status} ${r.text}`);
  return c;
}

// member has an admin invite email into their company with a role.
async function member(admin, email, role, name) {
  const inv = await admin.post('/team/invite', new URLSearchParams({ role, name }));
  const code = (inv.text.match(/join\?code=([A-Z0-9]+)/) || [])[1];
  if (!code) throw new Error(`invite ${inv.status} ${inv.text.slice(0, 300)}`);
  const c = await signUp(admin.base, email);
  const r = await c.post('/join', new URLSearchParams({ code }));
  if (r.status !== 303 || r.location !== '/jobs') throw new Error(`join ${r.status} ${r.location} ${r.text}`);
  c.code = code;
  return c;
}

async function make(c, entity, body) {
  const r = await c.post('/api/' + entity, body);
  if (r.status !== 201) throw new Error(`create ${entity}: ${r.status} ${r.text}`);
  return r.json.data || r.json;
}

// mcp sends one JSON-RPC request and returns {status, result, error}.
let rpcID = 0;
async function mcp(c, method, params = {}) {
  const r = await c.post('/mcp', { jsonrpc: '2.0', id: ++rpcID, method, params }, { accept: 'application/json, text/event-stream' });
  return { status: r.status, text: r.text, ...(r.json || {}) };
}
const tool = (c, name, args = {}) => mcp(c, 'tools/call', { name, arguments: args });
const toolText = (r) => JSON.stringify(r.result || r.error || r.text);
const toolFailed = (r) => !!(r.error || (r.result && r.result.isError));

// listen collects everything an SSE route sends for ms while during() runs.
async function listen(c, url, during, ms = 1200) {
  const ac = new AbortController();
  const cookie = Object.entries(c.jar).map(([k, v]) => `${k}=${v}`).join('; ');
  const r = await fetch(c.base + url, { headers: { cookie, accept: 'text/event-stream' }, signal: ac.signal });
  let text = '';
  const pump = (async () => { try { for await (const chunk of r.body) text += Buffer.from(chunk).toString(); } catch {} })();
  await during();
  await new Promise((res) => setTimeout(res, ms));
  ac.abort(); await pump;
  return { status: r.status, text };
}

// mailCatcher is a local SMTP server. It answers 451 to the first failFirst messages.
async function mailCatcher(failFirst = 0) {
  const mail = [], log = { refused: 0 };
  const srv = net.createServer((c) => {
    let buf = '', data = null, to = [];
    c.write('220 catcher\r\n'); c.on('error', () => {});
    c.on('data', (d) => {
      buf += d;
      for (let i; (i = buf.indexOf('\r\n')) >= 0;) {
        const line = buf.slice(0, i); buf = buf.slice(i + 2);
        if (data !== null) {
          if (line !== '.') { data += line + '\n'; continue; }
          if (log.refused < failFirst) { log.refused++; c.write('451 try later\r\n'); } else { mail.push({ to, data }); c.write('250 ok\r\n'); }
          data = null; to = [];
        } else if (/^EHLO/i.test(line)) c.write('250-catcher\r\n250 8BITMIME\r\n');
        else if (/^RCPT TO:/i.test(line)) { to.push(line.slice(8)); c.write('250 ok\r\n'); }
        else if (/^DATA/i.test(line)) { data = ''; c.write('354 go\r\n'); }
        else if (/^QUIT/i.test(line)) { c.end('221 bye\r\n'); }
        else c.write('250 ok\r\n');
      }
    });
  });
  await new Promise((r) => srv.listen(0, '127.0.0.1', r));
  return { mail, log, port: srv.address().port, close: () => new Promise((r) => srv.close(r)) };
}

async function eventually(fn, ms = 10000) {
  for (const end = Date.now() + ms; ;) {
    const v = await fn();
    if (v || Date.now() > end) return v;
    await new Promise((r) => setTimeout(r, 50));
  }
}

let browser;
async function newPage(base, { signIn, viewport } = {}) {
  browser ||= await chromium.launch();
  const ctx = await browser.newContext({ viewport: viewport || { width: 1280, height: 860 } });
  const page = await ctx.newPage();
  page.setDefaultTimeout(10000);
  page.errors = [];
  page.on('pageerror', (e) => page.errors.push(e.message));
  if (signIn) {
    await page.goto(base + '/login');
    await page.fill('[name=email]', signIn); await page.fill('[name=password]', PASSWORD);
    await page.click('main button[type=submit]');
    await page.waitForURL((u) => !u.pathname.startsWith('/login'));
  }
  return page;
}

// pick chooses an option in an entityui relation picker.
async function pick(page, id, label) {
  await page.click(`#eui-f-${id}`);
  await page.fill(`#eui-f-${id}`, label);
  await page.locator(`#eui-f-${id}-listbox [role=option]`, { hasText: label }).first().click();
}

async function finish() {
  if (browser) await browser.close();
  console.log(failures ? `\n${failures} check(s) FAILED` : '\nall checks passed');
  process.exit(failures ? 1 : 0);
}

module.exports = { boot, build, Client, signUp, company, member, make, mcp, tool, toolText, toolFailed, listen, mailCatcher, eventually, newPage, pick, check, finish, PASSWORD };
