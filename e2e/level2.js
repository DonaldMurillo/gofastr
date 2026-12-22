// Level 2: company A can never see or change company B's data through the UI, the API or MCP.
const { boot, company, signUp, make, mcp, tool, toolText, toolFailed, listen, newPage, check } = require('./lib');

module.exports = async () => {
  const s = await boot();
  const a = await company(s.base, 'a@example.test', 'Alpha');
  const b = await company(s.base, 'b@example.test', 'Bravo');
  const seed = async (c, tag) => {
    const cu = await make(c, 'customers', { name: tag + ' customer' });
    const si = await make(c, 'sites', { name: tag + ' site', address: 'x', customerId: cu.id });
    const te = await make(c, 'technicians', { name: tag + ' tech' });
    const jo = await make(c, 'jobs', { title: tag + ' job', customerId: cu.id, siteId: si.id, technicianId: te.id });
    return { customers: cu, sites: si, technicians: te, jobs: jo };
  };
  const A = await seed(a, 'ALPHA'), B = await seed(b, 'BRAVO');
  const leaks = (t) => t.includes('BRAVO');

  for (const e of Object.keys(B)) {
    const id = B[e].id, u = `/api/${e}`;
    const list = await a.get(u);
    check(`API ${e} list shows only A's row`, list.json.total === 1 && !leaks(list.text), list.text);
    const got = await a.get(`${u}/${id}`);
    const patched = await a.patch(`${u}/${id}`, e === 'jobs' ? { title: 'pwned' } : { name: 'pwned' });
    const deleted = await a.del(`${u}/${id}`);
    const batchP = await a.req('PATCH', `${u}/_batch`, { items: [{ id, [e === 'jobs' ? 'title' : 'name']: 'pwned' }] });
    const batchD = await a.req('DELETE', `${u}/_batch`, { ids: [id] });
    check(`API ${e} get/patch/delete of B's row are 404`, [got, patched, deleted].every((r) => r.status === 404), [got.status, patched.status, deleted.status]);
    check(`API ${e} batch writes to B's row are refused`, [batchP, batchD].every((r) => r.status >= 400 && r.text.includes('not_found')) && !leaks(batchP.text + batchD.text), [batchP.status, batchP.text, batchD.status, batchD.text]);
    const csv = await a.get(`${u}/_export.csv`);
    check(`API ${e} CSV export has only A's rows`, csv.status === 200 && csv.text.includes('ALPHA') && !leaks(csv.text), [csv.status, csv.text.slice(0, 200)]);
    const page = await a.get(`/${e}/${id}`), listPage = await a.get(`/${e}`);
    check(`UI ${e} pages do not show B's data`, !leaks(page.text) && !leaks(listPage.text) && listPage.text.includes('ALPHA'));
    const l = await tool(a, `${e}_list`), g = await tool(a, `${e}_get`, { id });
    const up = await tool(a, `${e}_update`, { id, [e === 'jobs' ? 'title' : 'name']: 'pwned' }), del = await tool(a, `${e}_delete`, { id });
    check(`MCP ${e} list shows only A's row`, toolText(l).includes('ALPHA') && !leaks(toolText(l)), toolText(l));
    check(`MCP ${e} get/update/delete of B's row fail`, [g, up, del].every((r) => toolFailed(r) && !/arguments:/.test(toolText(r)) && !leaks(toolText(r))), [g, up, del].map(toolText));
  }
  const move = await a.post(`/api/jobs/${B.jobs.id}/transitions/start`, {});
  check("API transition on B's job is 404", move.status === 404, move.status);
  const mt = await tool(a, 'jobs_start', { id: B.jobs.id });
  check("MCP transition on B's job fails", toolFailed(mt), toolText(mt));

  for (const [k, v] of [['customerId', B.customers.id], ['siteId', B.sites.id], ['technicianId', B.technicians.id]]) {
    const r = await a.patch(`/api/jobs/${A.jobs.id}`, { [k]: v });
    check(`A's job cannot point at B's ${k}`, r.status >= 400 && r.status < 500 && !leaks(r.text), [r.status, r.text]);
  }
  for (const key of ['tenantId', 'tenant_id']) {
    const forged = await a.post('/api/customers', { name: 'forged', [key]: 'x' });
    const seenByB = await b.get('/api/customers');
    check(`a client-sent ${key} cannot place a row in B`, seenByB.json.total === 1, [forged.status, seenByB.text]);
  }
  const hdr = await a.get('/api/jobs', { 'x-tenant-id': 'anything' });
  check('an X-Tenant-ID header changes nothing', hdr.json.total === 1 && !leaks(hdr.text), hdr.text);
  const pick = await a.post('/api/jobs/_pick?field=customer_id', { q: 'BRAVO' });
  check("the relation picker does not find B's customers", !leaks(pick.text.replace(/value="BRAVO"/g, '')), pick.text);

  const own = await a.req('PATCH', '/api/customers/_batch', { items: [{ id: A.customers.id, phone: '555-0100' }] });
  check("control: the same batch call works on A's own row", own.status === 200, [own.status, own.text]);
  const ev = await listen(a, '/api/jobs/_events', async () => {
    await b.patch(`/api/jobs/${B.jobs.id}`, { description: 'BRAVO secret' });
    await a.patch(`/api/jobs/${A.jobs.id}`, { description: 'ALPHA note' });
  });
  check("A's event stream carries A's change and not B's", ev.text.includes('ALPHA note') && !leaks(ev.text), ev.text);

  const lone = await signUp(s.base, 'lone@example.test');
  const none = await lone.get('/api/jobs');
  check('a user with no company reads nothing', none.status >= 400 || none.json.total === 0, [none.status, none.text]);
  const mk = await lone.post('/api/customers', { name: 'orphan' });
  check('a user with no company writes nothing', mk.status >= 400, [mk.status, mk.text]);

  const p = await newPage(s.base, { signIn: 'a@example.test' });
  await p.goto(s.base + '/jobs');
  const text = await p.locator('main').innerText();
  check("browser: A's job list shows ALPHA and not BRAVO", text.includes('ALPHA job') && !text.includes('BRAVO'));
  await p.goto(`${s.base}/jobs/${B.jobs.id}`);
  check("browser: B's job page is not found", /not found|does not exist|no .*record/i.test(await p.locator('body').innerText()), await p.locator('body').innerText());
  const still = await b.get(`/api/jobs/${B.jobs.id}`);
  check("B's job is untouched", still.json.data.title === 'BRAVO job' && still.json.data.status === 'scheduled', still.text);
  await s.stop();
};
