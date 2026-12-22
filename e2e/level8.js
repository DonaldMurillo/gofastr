// Level 8: search finds jobs, customers and notes, inside the caller's company and own jobs.
const { BASE, RUN, check, make, run } = require('./lib');
const { crew, founder } = require('./setup');

run(async (browser) => {
  const tag = `L8${RUN}`;
  const { admin, tess, omarJob, tessJob } = await crew(browser, tag);
  const other = await founder(browser, `l8x-${RUN}@example.com`, `Other ${tag}`);
  await make(admin, 'job_notes', { body: `The gate code is quokka-${RUN}, ring twice`, jobId: omarJob.id });
  await make(admin, 'job_notes', { body: `100% done, not 1000 ${RUN}`, jobId: tessJob.id });
  const search = async (page, term) => {
    await page.goto(BASE + '/search');
    await page.locator('main input[name=q]').fill(term);
    await page.keyboard.press('Enter');
    await page.waitForURL((u) => u.searchParams.get('q') === term);
    await page.locator('main').getByText(/result|match|nothing|no /i).first().waitFor();
    return page.locator('main').innerText();
  };

  let text = await search(admin, `omar customer ${tag}`.toLowerCase());
  check('finds the customer by name, any case', text.includes(`Omar customer ${tag}`), text);
  check("finds that customer's job by customer name", text.includes(`Omar job ${tag}`), text);
  check('and leaves out the others', !text.includes('Tess'), text);
  text = await search(admin, `quokka-${RUN}`);
  check('finds a note by its text', text.includes('ring twice') && text.includes(`Omar job ${tag}`), text);
  await admin.locator('main').getByRole('link', { name: `Omar job ${tag}` }).first().click();
  await admin.waitForURL('**/notes/*');
  check('the result opens the note', (await admin.locator('main').innerHTML()).includes('ring twice'));
  text = await search(admin, `Tess job ${tag}`);
  check('finds a job by title', text.includes(`Tess job ${tag}`), text);
  text = await search(admin, `100% done`);
  check('a % in the search is not a wildcard failure', text.includes(RUN), text);
  text = await search(admin, `zz-no-such-thing`);
  check('no match says so', !text.includes(tag), text);
  await admin.goto(BASE + '/search?q=' + encodeURIComponent('<b id=xss>x</b>'));
  check('the query is escaped', (await admin.locator('#xss').count()) === 0);

  for (const term of [`quokka-${RUN}`, `Omar customer ${tag}`, `Omar job ${tag}`]) {
    text = (await search(other, term)).replaceAll(term, '');
    check(`another company finds nothing for "${term.split(' ').slice(0, 2).join(' ')}"`, !text.includes(RUN), text);
    const links = await other.locator('main a[href^="/jobs/"], main a[href^="/customers/"], main a[href^="/notes/"]').count();
    check('and gets no links', links === 0, String(links));
    await search(tess, term);
    check('a technician finds nothing on another\'s job', (await tess.locator('main a[href*="/jobs/"], main a[href*="/notes/"], main a[href*="/customers/"]').count()) === 0);
  }
  text = await search(tess, `Tess customer ${tag}`);
  check('a technician finds their own job by customer', text.includes(`Tess job ${tag}`), text);
  check('a logged-out visitor cannot search', new URL((await (await browser.newContext()).request.get(BASE + '/search?q=a')).url()).pathname === '/login');
});
