// Company set-up through the UI, shared by every level's check.
const { BASE, register, login, newPage } = require('./lib');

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

module.exports = { company, founder };
