// Level 2: company A can never see or change company B's data over the UI, the API or MCP.
const { BASE, RUN, check, api, run } = require('./lib');
const { founder } = require('./setup');

let rpcId = 0;
async function mcp(page, method, params) {
  const r = await api(page, 'POST', '/mcp', { jsonrpc: '2.0', id: ++rpcId, method, params });
  return r.json || { raw: r.text, status: r.status };
}
const tool = (page, name, args) => mcp(page, 'tools/call', { name, arguments: args });

run(async (browser) => {
  const a = await founder(browser, `l2a-${RUN}@example.com`, `Alpha ${RUN}`);
  const b = await founder(browser, `l2b-${RUN}@example.com`, `Beta ${RUN}`);
  const make = async (page, tag) => {
    const post = async (path, data) => {
      const r = await api(page, 'POST', path, data);
      if (r.status !== 201) throw new Error(`${path} ${r.status} ${r.text}`);
      return r.json.data?.id || r.json.id;
    };
    const customers = await post('/api/customers', { name: `${tag} customer` });
    const sites = await post('/api/sites', { name: `${tag} site`, address: '1 Example Way', customerId: customers });
    const technicians = await post('/api/technicians', { name: `${tag} tech` });
    const jobs = await post('/api/jobs', { title: `${tag} job`, customerId: customers, siteId: sites, technicianId: technicians });
    const job_notes = await post('/api/job_notes', { body: `${tag} note`, jobId: jobs });
    return { customers, sites, technicians, jobs, job_notes };
  };
  const secret = `SecretB${RUN}`;
  const idsB = await make(b, secret);
  const idsA = await make(a, `OwnA${RUN}`);
  const uiPath = { customers: 'customers', sites: 'sites', technicians: 'technicians', jobs: 'jobs', job_notes: 'notes' };
  const field = { customers: 'name', sites: 'name', technicians: 'name', jobs: 'title', job_notes: 'body' };

  for (const [e, id] of Object.entries(idsB)) {
    const patch = { [field[e]]: 'hijacked' };
    const tries = {
      get: ['GET', `/api/${e}/${id}`], patch: ['PATCH', `/api/${e}/${id}`, patch], delete: ['DELETE', `/api/${e}/${id}`],
    };
    for (const [verb, args] of Object.entries(tries)) {
      const r = await api(a, ...args);
      check(`API ${verb} ${e} of the other company is 404`, r.status === 404, `${r.status} ${r.text}`);
    }
    for (const q of ['', `?q=${secret}`, `?id=${id}`, '?stream=true', '?limit=100']) {
      const r = await api(a, 'GET', `/api/${e}${q}`);
      check(`API list ${e}${q.replace(id, 'ID').replace(secret, 'x')} hides it`, r.status === 200 && !r.text.includes(secret), `${r.status} ${r.text.slice(0, 200)}`);
    }
    let r = await api(a, 'PATCH', `/api/${e}/_batch`, { items: [{ id, ...patch }] });
    check(`API batch update ${e} refused`, r.status >= 400, `${r.status} ${r.text}`);
    r = await api(a, 'DELETE', `/api/${e}/_batch`, { ids: [id] });
    check(`API batch delete ${e} refused`, r.status >= 400, `${r.status} ${r.text}`);
    r = await api(a, 'GET', `/api/${e}/_export.csv`);
    check(`CSV export ${e} hides it`, r.status === 200 && !r.text.includes(secret), `${r.status}`);

    await a.goto(`${BASE}/${uiPath[e]}/${id}`);
    check(`UI record ${e} hides it`, !(await a.content()).includes(secret));
    await a.goto(`${BASE}/${uiPath[e]}`);
    check(`UI list ${e} hides it`, !(await a.content()).includes(secret));

    const list = JSON.stringify(await tool(a, `${e}_list`, {}));
    check(`MCP ${e}_list shows own rows only`, list.includes(`OwnA${RUN}`) && !list.includes(secret), list.slice(0, 300));
    for (const [verb, args] of [['get', { id }], ['update', { id, ...patch }], ['delete', { id }]]) {
      const out = await tool(a, `${e}_${verb}`, args);
      const text = JSON.stringify(out);
      check(`MCP ${e}_${verb} is refused as not found`, !text.includes(secret) && /not found/i.test(text) && !/tool .*not found/i.test(text), text.slice(0, 300));
    }
  }

  let r = await api(a, 'POST', `/api/jobs/${idsB.jobs}/transitions/start`, {});
  check('API transition of their job is 404', r.status === 404, `${r.status} ${r.text}`);
  r = await api(a, 'POST', '/api/jobs', { title: 'steal', customerId: idsB.customers });
  check('cannot attach a job to their customer', r.status >= 400, `${r.status} ${r.text}`);
  r = await api(a, 'PATCH', `/api/jobs/${idsA.jobs}`, { technicianId: idsB.technicians });
  check('cannot assign their technician', r.status >= 400, `${r.status} ${r.text}`);
  r = await api(a, 'GET', `/api/jobs?include=customer,site,technician&customer.name=${encodeURIComponent(secret + ' customer')}`);
  check('relation filter finds nothing of theirs', !r.text.includes(secret), r.text.slice(0, 200));

  const bCompany = (await api(b, 'GET', `/api/customers/${idsB.customers}`)).json;
  const tenantB = (bCompany.data || bCompany).tenantId;
  r = await api(a, 'POST', '/api/customers', { name: `Planted ${RUN}`, tenantId: tenantB, tenant_id: tenantB });
  const listB = await api(b, 'GET', '/api/customers?limit=100');
  check('a client-sent tenant id is ignored', !listB.text.includes('Planted'), `${r.status} ${listB.text}`);
  const cookies = (await a.context().cookies(BASE)).map((c) => `${c.name}=${c.value}`).join('; ');
  const spoof = await fetch(`${BASE}/api/customers?limit=100`, { headers: { cookie: cookies, 'X-Tenant-ID': tenantB || 'x' } });
  check('X-Tenant-ID header is ignored', !(await spoof.text()).includes(secret));

  for (const [e, id] of Object.entries(idsB)) {
    const r = await api(b, 'GET', `/api/${e}/${id}`);
    check(`B still has its ${e} unchanged`, r.status === 200 && r.text.includes(secret), `${r.status} ${r.text}`);
  }
});
