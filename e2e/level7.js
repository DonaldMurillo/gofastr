// Level 7: every change to a job is in the audit log with who and when, for the company's admins only.
const { BASE, RUN, check, api, run } = require('./lib');
const { crew, founder } = require('./setup');

run(async (browser) => {
  const tag = `L7${RUN}`;
  const { admin, dispatcher, tess, omarJob, tessJob, mail } = await crew(browser, tag);
  const other = await founder(browser, `l7x-${RUN}@example.com`, `Other ${tag}`);
  const ok = (r) => { if (r.status >= 300) throw new Error(r.text); };
  ok(await api(dispatcher, 'PATCH', `/api/jobs/${tessJob.id}`, { title: `Retitled ${tag}` }));
  ok(await api(tess, 'PATCH', `/api/jobs/${tessJob.id}`, { workSummary: `Summary ${tag}` }));
  ok(await api(tess, 'POST', `/api/jobs/${tessJob.id}/transitions/start`, {}));
  ok(await api(admin, 'PATCH', `/api/jobs/_batch`, { items: [{ id: omarJob.id, title: `Batched ${tag}` }] }));
  ok(await api(admin, 'DELETE', `/api/jobs/${omarJob.id}`));
  const refused = await api(tess, 'PATCH', `/api/jobs/${tessJob.id}`, { title: `Refused ${tag}` });
  check('the refused change is refused', refused.status >= 400);

  const res = await admin.goto(BASE + '/admin/audit');
  check('admin opens the audit log', res.status() === 200, String(res.status()));
  const rows = (await admin.locator('main tbody tr').allInnerTexts()).map((t) => t.replace(/\s+/g, ' '));
  const has = (...parts) => rows.some((t) => parts.every((p) => t.includes(p)));
  check('create, by the admin', has('create', 'Job', mail('admin')), rows.join('\n'));
  check('edit, by the dispatcher, old and new title', has('update', mail('dispatcher'), `Tess job ${tag}`, `Retitled ${tag}`), rows.join('\n'));
  check('work summary, by the technician', has('update', mail('tess'), `Summary ${tag}`), rows.join('\n'));
  check('status change, by the technician', has('transition:start', mail('tess'), 'Scheduled', 'In progress'), rows.join('\n'));
  check('batch edit', has('update', mail('admin'), `Batched ${tag}`), rows.join('\n'));
  check('delete', has('delete', 'Job', mail('admin')), rows.join('\n'));
  check('a refused change leaves no row', !has('Refused'), rows.join('\n'));
  check('each row says when', rows.every((t) => /just now|ago|\d{4}/.test(t)), rows.join('\n'));
  await admin.goto(BASE + `/jobs/${tessJob.id}?tab=activity`);
  check('the job page shows its history to admins', (await admin.locator('main').innerText()).includes(mail('dispatcher')));

  for (const [who, page] of [['dispatcher', dispatcher], ['technician', tess]]) {
    for (const path of ['/admin/audit', '/admin', '/admin/entities/jobs']) {
      const r = await page.goto(BASE + path);
      check(`${who} opening ${path} is 403`, r.status() === 403, String(r.status()));
    }
    await page.goto(BASE + `/jobs/${tessJob.id}?tab=activity`);
    check(`${who} sees no history on the job page`, !(await page.locator('main').innerText()).includes('(' + mail('admin')));
  }
  await other.goto(BASE + '/admin/audit');
  check("another company's admin sees none of it", !(await other.content()).includes(tag));
  for (const path of ['/admin', '/admin/entities/jobs', '/admin/search?q=' + tag, `/admin/entities/jobs/${tessJob.id}`, `/admin/audit?record=${tessJob.id}&record_id=${tessJob.id}`]) {
    const r = await other.goto(BASE + path);
    const text = (await other.content()).replaceAll('q=' + tag, '').replaceAll(`value="${tag}"`, '');
    check(`another company's admin finds nothing at ${path.replace(tessJob.id, 'ID').replace(tag, 'x')}`, !new RegExp(`(Retitled|Tess|Omar|Batched|Company).{0,12}${tag}`).test(text), `${r.status()}`);
  }
});
