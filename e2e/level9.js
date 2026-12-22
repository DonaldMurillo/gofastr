// Level 9, the part that needs no server: a production build serving HTTPS that survives a redeploy.
// A public URL, a real domain and a publicly trusted certificate are not checked here.
const fs = require('fs'), os = require('os'), path = require('path'), https = require('https'), http = require('http'), tls = require('tls');
const { spawn, execFileSync } = require('child_process');
const { build, PASSWORD, check } = require('./lib');
const HOST = 'ops.fieldops.test';

module.exports = async () => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'fieldops-prod-'));
  const ssl = (...a) => execFileSync('openssl', a, { cwd: dir, stdio: 'pipe' });
  ssl('req', '-x509', '-newkey', 'rsa:2048', '-nodes', '-keyout', 'ca.key', '-out', 'ca.pem', '-days', '2', '-subj', '/CN=fieldops test CA');
  ssl('req', '-newkey', 'rsa:2048', '-nodes', '-keyout', 'site.key', '-out', 'site.csr', '-subj', `/CN=${HOST}`);
  fs.writeFileSync(path.join(dir, 'ext'), `subjectAltName=DNS:${HOST}`);
  ssl('x509', '-req', '-in', 'site.csr', '-CA', 'ca.pem', '-CAkey', 'ca.key', '-CAcreateserial', '-out', 'site.pem', '-days', '2', '-extfile', 'ext');
  const ca = fs.readFileSync(path.join(dir, 'ca.pem'));
  const port = await new Promise((r) => { const s = require('net').createServer().listen(0, '127.0.0.1', () => { const p = s.address().port; s.close(() => r(p)); }); });

  const jar = {};
  const call = (method, url, { body, type, trust = ca } = {}) => new Promise((resolve, reject) => {
    const headers = { cookie: Object.entries(jar).map(([k, v]) => `${k}=${v}`).join('; '), 'x-csrf-token': jar['__Host-auth_csrf'] || '' };
    if (body) { headers['content-type'] = type || 'application/json'; headers['content-length'] = Buffer.byteLength(body); }
    const req = https.request({ host: HOST, port, path: url, method, ca: trust, headers, servername: HOST, lookup: (h, o, cb) => (o.all ? cb(null, [{ address: '127.0.0.1', family: 4 }]) : cb(null, '127.0.0.1', 4)) }, (res) => {
      for (const c of res.headers['set-cookie'] || []) { const [kv] = c.split(';'); const i = kv.indexOf('='); jar[kv.slice(0, i)] = kv.slice(i + 1); }
      const parts = []; res.on('data', (d) => parts.push(d)).on('end', () => { const text = Buffer.concat(parts).toString(); let json; try { json = JSON.parse(text); } catch {} resolve({ status: res.statusCode, headers: res.headers, text, json }); });
    });
    req.on('error', reject); if (body) req.write(body); req.end();
  });
  const start = async (bin) => {
    const log = fs.openSync(path.join(dir, 'server.log'), 'a');
    const p = spawn(bin, [], { cwd: dir, stdio: ['ignore', log, log], env: { PATH: process.env.PATH, HOME: dir, GOFASTR_ENV: 'production', GOFASTR_REPLICAS: '1', GOFASTR_DISK: 'persistent',
      PORT: `127.0.0.1:${port}`, DATABASE_URL: 'file:fieldops.db', TLS_CERT_FILE: 'site.pem', TLS_KEY_FILE: 'site.key', APP_BASE_URL: `https://${HOST}`,
      JWT_SECRET: 'local-test-value-local-test-value-00', GOFASTR_SECRET: 'local-test-value-local-test-value-01' } });
    for (let i = 0; i < 200; i++) { try { if ((await call('GET', '/healthz')).status === 200) return p; } catch {} await new Promise((r) => setTimeout(r, 50)); }
    throw new Error('no healthy server: ' + fs.readFileSync(path.join(dir, 'server.log'), 'utf8').slice(-800));
  };
  const stop = (p) => new Promise((r) => { p.once('exit', r); p.kill('SIGTERM'); });
  const cert = () => new Promise((res, rej) => { const s = tls.connect({ host: '127.0.0.1', port, servername: HOST, ca }, () => { const c = s.getPeerCertificate(); const v = s.getProtocol(); const ok = s.authorized; s.end(); res({ ok, san: c.subjectaltname, proto: v }); }); s.on('error', rej); });

  let p = await start(build());
  const c1 = await cert();
  check('HTTPS serves a certificate that validates for the host name', c1.ok && c1.san.includes(HOST), c1);
  check('a client that does not trust the issuer refuses it', await call('GET', '/', { trust: [] }).then(() => false, () => true));
  const plain = await new Promise((r) => http.get({ host: '127.0.0.1', port, path: '/' }, (x) => { x.resume(); r(x.statusCode); }).on('error', () => r(0)));
  check('plain HTTP on that port is refused', plain === 400 || plain === 0, plain);

  await call('GET', '/login');
  await call('POST', '/auth/register', { body: JSON.stringify({ email: 'owner@example.test', password: PASSWORD }) });
  const login = await call('POST', '/auth/login', { body: JSON.stringify({ email: 'owner@example.test', password: PASSWORD }) });
  const cookie = (login.headers['set-cookie'] || []).find((c) => c.startsWith('__Host-session'));
  check('the session cookie is Secure, HttpOnly and host-only', !!cookie && /Secure/i.test(cookie) && /HttpOnly/i.test(cookie), login.headers['set-cookie'] && login.headers['set-cookie'].map((c) => c.replace(/=[^;]*/, '=...')));
  await call('POST', '/welcome', { body: 'company=Prod+Ltd', type: 'application/x-www-form-urlencoded' });
  const cu = await call('POST', '/api/customers', { body: JSON.stringify({ name: 'Kept customer' }) });
  const list = await call('POST', '/mcp', { body: JSON.stringify({ jsonrpc: '2.0', id: 1, method: 'tools/list' }) });
  check('no development tools are served', list.status === 200 && !/app_module|contracts_|framework_docs/.test(list.text), list.text.slice(0, 300));

  await stop(p);
  const next = path.join(dir, 'next-release');
  execFileSync('go', ['build', '-trimpath', '-ldflags=-s -w', '-o', next, '.'], { cwd: path.join(__dirname, '..'), env: { ...process.env, CGO_ENABLED: '0' } });
  p = await start(next);
  const after = await call('GET', '/api/customers');
  check('after a redeploy the data and the session are still there', cu.status === 201 && after.status === 200 && after.json.data[0].name === 'Kept customer', [cu.status, after.status, after.text]);
  check('and the certificate still validates', (await cert()).ok);
  await stop(p);
};
