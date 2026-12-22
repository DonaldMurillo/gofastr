// Level 6: photos and signed forms on a job, private to the company (and to the job's technician).
const fs = require('fs'), path = require('path');
const { boot, company, member, make, Client, newPage, pick, check } = require('./lib');

const PNG = Buffer.from('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==', 'base64');
const form = (jobId, name, bytes, type, filename) => {
  const f = new FormData();
  f.set('jobId', jobId); f.set('name', name); f.set('file', new Blob([bytes], { type }), filename);
  return f;
};

module.exports = async () => {
  const s = await boot();
  const admin = await company(s.base, 'admin@example.test', 'Alpha');
  const t1 = await member(admin, 't1@example.test', 'technician', 'Tess');
  const t2 = await member(admin, 't2@example.test', 'technician', 'Tom');
  const z = await company(s.base, 'z@example.test', 'Zulu');
  const tess = (await admin.get('/api/technicians')).json.data.find((t) => t.name === 'Tess');
  const cu = await make(admin, 'customers', { name: 'Harbor Bakery' });
  const job = await make(admin, 'jobs', { title: 'Fix oven', customerId: cu.id, technicianId: tess.id });

  const up = await t1.post('/api/job_files', form(job.id, 'Before', PNG, 'image/png', 'before.png'));
  check('a technician attaches a photo to their job', up.status === 201, [up.status, up.text]);
  const key = up.json.data.file, id = up.json.data.id, url = '/files/' + key;
  const own = await t1.get(url), boss = await admin.get(url);
  check('they and the office download the same bytes', own.status === 200 && own.buf.equals(PNG) && boss.buf.equals(PNG), [own.status, boss.status]);
  check('the photo is served as an image, not cached publicly', own.headers.get('content-type') === 'image/png' && /private/.test(own.headers.get('cache-control')), [...own.headers]);
  const pdf = await admin.post('/api/job_files', form(job.id, 'Signed form', Buffer.from('%PDF-1.4\n%%EOF\n'), 'application/pdf', 'form.pdf'));
  check('a signed PDF form uploads', pdf.status === 201, [pdf.status, pdf.text]);

  const xc = await z.get(url), xt = await t2.get(url), an = await new Client(s.base).get(url);
  check("another company gets 404 for the file", xc.status === 404 && !xc.buf.includes(PNG.subarray(0, 8)), xc.status);
  check("another technician gets 404 for the file", xt.status === 404, xt.status);
  check('a logged-out caller is refused', an.status === 401 || an.status === 303, an.status);
  for (const u of [`/${key}`, `/uploads/${key}`, `/static/${key}`, `/files/../test.db`, `/files/%2e%2e%2ftest.db`]) {
    const r = await z.get(u); check(`no way around: ${u.slice(0, 22)}`, r.status >= 300 && !r.buf.includes(PNG.subarray(0, 8)) && !r.text.startsWith('SQLite'), r.status);
  }
  const attach = await z.post('/api/customers', { name: 'z' });
  const zj = await make(z, 'jobs', { title: 'z', customerId: attach.json.data.id });
  const steal = await z.post('/api/job_files', { jobId: zj.id, name: 'steal', file: key });
  check("another company cannot attach A's storage key to its own row", steal.status >= 400 && (await z.get(url)).status === 404, [steal.status, steal.text]);
  const onto = await z.post('/api/job_files', form(job.id, 'x', PNG, 'image/png', 'x.png'));
  const onto2 = await t2.post('/api/job_files', form(job.id, 'x', PNG, 'image/png', 'x.png'));
  check("nobody attaches to a job they cannot see", onto.status === 404 && onto2.status === 404, [onto.status, onto2.status, onto2.text]);
  check('file rows are listed per company', (await z.get('/api/job_files')).json.total === 0 && (await t2.get('/api/job_files')).json.total === 0 && (await admin.get('/api/job_files')).json.total === 2);
  const html = await t1.post('/api/job_files', form(job.id, 'page', Buffer.from('<html><script>alert(1)</script></html>'), 'image/png', 'x.png'));
  if (html.status === 201) {
    const h = await t1.get('/files/' + html.json.data.file);
    check('HTML dressed as an image cannot run on our origin', /attachment/.test(h.headers.get('content-disposition') || ''), [...h.headers]);
  } else check('HTML dressed as an image is refused', html.status === 400, html.status);

  const p = await newPage(s.base, { signIn: 't1@example.test' });
  await p.goto(`${s.base}/jobs/${job.id}?tab=related`);
  check('browser: the job page lists its files', (await p.locator('main').innerText()).includes('Before'), await p.locator('main').innerText());
  await p.goto(`${s.base}/job_files/create?prefill_job_id=${job.id}`);
  const png = path.join(s.dir, 'after.png'); fs.writeFileSync(png, PNG);
  await p.fill('#eui-f-name', 'After photo'); await p.setInputFiles('main input[type=file]', png);
  if (process.env.SHOT) await p.screenshot({ path: process.env.SHOT });
  await p.click('#eui-job_files-save'); await p.waitForURL(s.base + '/job_files');
  const rows = (await admin.get('/api/job_files')).json.data;
  const viaUI = rows.find((r) => r.name === 'After photo');
  check('browser: a photo uploads through the form', viaUI && viaUI.jobId === job.id && (await admin.get('/files/' + viaUI.file)).buf.equals(PNG), rows);

  check('a technician cannot delete a file', (await t1.del('/api/job_files/' + id)).status === 403);
  check('the office can', (await admin.del('/api/job_files/' + id)).status < 300);
  await new Promise((r) => setTimeout(r, 300));
  check('and its bytes are gone', (await admin.get(url)).status === 404 && !fs.existsSync(path.join(s.dir, 'uploads', key)));
  await s.stop();
};
