// Company set-up through the UI, shared by every level's check.
const { BASE, PASSWORD, register, login, newPage, api, make } = require('./lib');

async function company(page, name, person = 'Ada Admin') {
  await page.goto(BASE + '/onboarding');
  await page.fill('[name=company]', name);
  await page.fill('[name=name]', person);
  await page.getByRole('button', { name: 'Create company' }).click();
  await page.waitForURL(BASE + '/');
}

// founder registers a user, signs in and creates a company.
async function founder(browser, email, name) {
  const page = await newPage(browser);
  await register(page, email);
  await login(page, email);
  await company(page, name);
  return page;
}

// addMember adds a person on the Team screen, then signs them in on a new page.
async function addMember(browser, admin, email, name, role) {
  await admin.goto(BASE + '/team');
  await admin.fill('[name=name]', name);
  await admin.fill('[name=email]', email);
  await admin.fill('[name=password]', PASSWORD);
  await admin.selectOption('[name=role]', role);
  await admin.getByRole('button', { name: 'Add person' }).click();
  await admin.getByRole('cell', { name: email }).first().waitFor();
  const page = await newPage(browser);
  await login(page, email);
  return page;
}

// crew builds a company with a dispatcher, two technicians and one job each.
async function crew(browser, tag) {
  const mail = (who) => `${tag}-${who}@example.com`.toLowerCase();
  const admin = await founder(browser, mail('admin'), `Company ${tag}`);
  const dispatcher = await addMember(browser, admin, mail('dispatcher'), `Dee ${tag}`, 'dispatcher');
  const tess = await addMember(browser, admin, mail('tess'), `Tess ${tag}`, 'technician');
  const omar = await addMember(browser, admin, mail('omar'), `Omar ${tag}`, 'technician');
  const techs = (await api(admin, 'GET', '/api/technicians?limit=100')).json.data;
  const techId = (who) => techs.find((t) => t.name === `${who} ${tag}`).id;
  const job = async (who) => {
    const customer = await make(admin, 'customers', { name: `${who} customer ${tag}`, email: mail(who + '-customer') });
    const site = await make(admin, 'sites', { name: `${who} site ${tag}`, address: '1 Example Way', customerId: customer });
    const id = await make(admin, 'jobs', { title: `${who} job ${tag}`, customerId: customer, siteId: site, technicianId: techId(who) });
    const note = await make(admin, 'job_notes', { body: `${who} note ${tag}`, jobId: id });
    return { id, customer, site, note, tech: techId(who) };
  };
  return { admin, dispatcher, tess, omar, mail, tessJob: await job('Tess'), omarJob: await job('Omar') };
}

module.exports = { addMember, crew, company, founder };
