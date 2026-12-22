// Level 6: files attach to a job, and only the company (and the job's technician) can fetch them.
const { BASE, RUN, check, api, make, login, pick, run } = require('./lib');
const { crew, founder } = require('./setup');

const PNG = Buffer.from('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==', 'base64');
const PDF = Buffer.from('%PDF-1.4\n1 0 obj<</Type/Catalog>>endobj\ntrailer<</Root 1 0 R>>\n%%EOF\n');

run(async (browser) => {
  const tag = `L6${RUN}`;
  const { admin, tess, omar, tessJob, omarJob } = await crew(browser, tag);
  const other = await founder(browser, `l6x-${RUN}@example.com`, `Other ${tag}`);
  const get = (page, path) => page.request.get(BASE + path, { maxRedirects: 0 });

  // Upload through the UI, as the technician on the job.
  await tess.goto(BASE + '/attachments/create');
  await pick(tess, 'Job', `Tess job ${tag}`);
  await tess.fill('[name=caption]', `Boiler ${tag}`);
  await tess.setInputFiles('input[type=file]', { name: 'boiler.png', mimeType: 'image/png', buffer: PNG });
  await tess.getByRole('button', { name: 'Create File' }).click();
  await tess.waitForURL(BASE + '/attachments');
  let rows = (await api(tess, 'GET', '/api/job_files')).json.data;
  check('photo uploaded through the UI', rows.length === 1 && !!rows[0].file, JSON.stringify(rows));
  const photo = rows[0];

  const upload = async (page, name, mimeType, buffer, jobId, kind = 'signed_form') => {
    const csrf = (await page.context().cookies(BASE)).find((c) => /auth_csrf$/.test(c.name)).value;
    return page.request.post(`${BASE}/api/job_files`, { headers: { 'X-CSRF-Token': csrf }, multipart: { jobId, kind, caption: name, file: { name, mimeType, buffer } } });
  };
  const form = await upload(tess, 'signed.pdf', 'application/pdf', PDF, tessJob.id);
  check('signed form uploaded', form.status() === 201, `${form.status()} ${await form.text()}`);
  const evil = await upload(tess, 'evil.html', 'text/html', Buffer.from('<script>alert(1)</script>'), tessJob.id);
  check('an HTML file is refused', evil.status() >= 400, `${evil.status()} ${await evil.text()}`);
  const wrongJob = await upload(tess, 'x.pdf', 'application/pdf', PDF, omarJob.id);
  check("a technician cannot attach to another's job", wrongJob.status() >= 400, String(wrongJob.status()));

  const url = '/files/' + photo.file;
  const mine = await get(tess, url);
  check('the technician downloads the same bytes', mine.status() === 200 && (await mine.body()).equals(PNG), String(mine.status()));
  check('the admin downloads it', (await get(admin, url)).status() === 200);
  check('another technician gets 404', (await get(omar, url)).status() === 404);
  check('another company gets 404', (await get(other, url)).status() === 404);
  const anon = await fetch(BASE + url);
  check('a logged-out visitor gets no file', [401, 404].includes(anon.status), String(anon.status));
  for (const p of [`/api/job_files/${photo.id}`]) check('another company gets 404 for the record', (await api(other, 'GET', p)).status === 404);
  check('another company sees no files listed', (await api(other, 'GET', '/api/job_files')).json.data.length === 0);

  // Try to adopt the storage key from another company's own record.
  const customer = await make(other, 'customers', { name: 'Theirs' });
  const job = await make(other, 'jobs', { title: 'Theirs', customerId: customer });
  const stolen = await api(other, 'POST', '/api/job_files', { jobId: job, kind: 'photo', file: photo.file });
  check('a stolen storage key cannot be attached', stolen.status >= 400, `${stolen.status} ${stolen.text}`);
  check('and still cannot be fetched', (await get(other, url)).status() === 404);

  await tess.goto(BASE + '/attachments');
  check('the UI links the file', (await tess.content()).includes(photo.file));
  if (process.env.SHOT6) await tess.screenshot({ path: process.env.SHOT6 });
  check('deleting the job', [200, 204].includes((await api(admin, 'DELETE', `/api/jobs/${tessJob.id}`)).status));
  await admin.waitForTimeout(500);
  check('removes its files', (await get(admin, url)).status() === 404 && (await api(admin, 'GET', '/api/job_files')).json.data.length === 0);
});
