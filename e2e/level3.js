// Level 3: the wrong role gets 403, another technician's records are 404.
const { BASE, RUN, check, api, tool, make, run } = require('./lib');
const { crew } = require('./setup');

run(async (browser) => {
  const tag = `L3${RUN}`;
  const { admin, dispatcher, tess, tessJob, omarJob } = await crew(browser, tag);
  const expect = async (name, page, want, method, path, data) => {
    const r = await api(page, method, path, data);
    check(`${name} is ${want}`, r.status === want, `${r.status} ${r.text.slice(0, 200)}`);
    return r;
  };

  await expect('technician creates a customer', tess, 403, 'POST', '/api/customers', { name: 'no' });
  await expect('technician creates a job', tess, 403, 'POST', '/api/jobs', { title: 'no', customerId: tessJob.customer });
  await expect('technician deletes own job', tess, 403, 'DELETE', `/api/jobs/${tessJob.id}`);
  // The technician may update the job, so this is a field rule in a hook, and hook refusals are always 400.
  await expect('technician retitles own job', tess, 400, 'PATCH', `/api/jobs/${tessJob.id}`, { title: 'no' });
  await expect('technician hands own job over', tess, 400, 'PATCH', `/api/jobs/${tessJob.id}`, { technicianId: omarJob.tech });
  await expect('technician cancels own job', tess, 403, 'POST', `/api/jobs/${tessJob.id}/transitions/cancel`, {});
  await expect('technician edits a site', tess, 403, 'PATCH', `/api/sites/${tessJob.site}`, { name: 'no' });
  await expect('technician edits own technician record', tess, 403, 'PATCH', `/api/technicians/${tessJob.tech}`, { name: 'no' });
  await expect('dispatcher adds a team member', dispatcher, 403, 'POST', '/actions/team/add');
  await expect('technician adds a team member', tess, 403, 'POST', '/actions/team/add');

  for (const [e, id] of [['jobs', omarJob.id], ['job_notes', omarJob.note], ['customers', omarJob.customer], ['sites', omarJob.site], ['technicians', omarJob.tech]]) {
    await expect(`technician reads another's ${e}`, tess, 404, 'GET', `/api/${e}/${id}`);
    const list = await api(tess, 'GET', `/api/${e}?limit=100`);
    check(`technician's ${e} list holds only own rows`, list.status === 200 && list.json.data.length === 1 && !list.text.includes('Omar'), list.text.slice(0, 300));
    const mcpList = JSON.stringify(await tool(tess, `${e}_list`, {}));
    check(`MCP ${e}_list holds only own rows`, mcpList.includes('Tess') && !mcpList.includes('Omar'), mcpList.slice(0, 300));
    const mcpGet = JSON.stringify(await tool(tess, `${e}_get`, { id }));
    check(`MCP ${e}_get of another's is not found`, /not found/i.test(mcpGet) && !mcpGet.includes('Omar'), mcpGet.slice(0, 300));
  }
  await expect("technician updates another's job", tess, 404, 'PATCH', `/api/jobs/${omarJob.id}`, { workSummary: 'no' });
  await expect("technician moves another's job", tess, 404, 'POST', `/api/jobs/${omarJob.id}/transitions/start`, {});
  const planted = await api(tess, 'POST', '/api/job_notes', { body: 'planted', jobId: omarJob.id });
  check("technician cannot note another's job", planted.status >= 400, `${planted.status} ${planted.text}`);

  await expect('technician writes a work summary', tess, 200, 'PATCH', `/api/jobs/${tessJob.id}`, { workSummary: 'Replaced the valve' });
  await expect('technician starts own job', tess, 200, 'POST', `/api/jobs/${tessJob.id}/transitions/start`, {});
  await expect('technician adds a note to own job', tess, 201, 'POST', '/api/job_notes', { body: 'On site', jobId: tessJob.id });
  await expect('dispatcher creates a customer', dispatcher, 201, 'POST', '/api/customers', { name: `Dee made ${tag}` });
  await expect('dispatcher reassigns a job', dispatcher, 200, 'PATCH', `/api/jobs/${omarJob.id}`, { technicianId: tessJob.tech });
  await expect('a reassigned job reaches its new technician', tess, 200, 'GET', `/api/jobs/${omarJob.id}`);
  await expect('dispatcher gives it back', dispatcher, 200, 'PATCH', `/api/jobs/${omarJob.id}`, { technicianId: omarJob.tech });

  for (const [who, page] of [['technician', tess], ['dispatcher', dispatcher]]) {
    const res = await page.goto(BASE + '/team');
    check(`UI: ${who} opening /team is 403`, res.status() === 403, String(res.status()));
  }
  check('UI: technician opening New Job is 403', (await tess.goto(BASE + '/jobs/create')).status() === 403);
  await tess.goto(`${BASE}/jobs/${omarJob.id}`);
  check("UI: another's job page shows nothing", !(await tess.content()).includes('Omar'));
  await tess.goto(`${BASE}/jobs/${tessJob.id}`);
  await tess.fill('[name=workSummary]', 'Bled the radiators');
  await tess.getByRole('button', { name: /^Save/ }).click();
  await tess.waitForTimeout(700);
  const saved = await api(admin, 'GET', `/api/jobs/${tessJob.id}`);
  check('UI: technician saves a work summary', saved.text.includes('Bled the radiators'), saved.text);
});
