// Level 5: completing a job queues an email, which is retried until the mail server takes it.
// The app needs SMTP_HOST=127.0.0.1 SMTP_PORT=2525 SMTP_ALLOW_CLEARTEXT=true.
const { BASE, RUN, check, api, run } = require('./lib');
const { crew } = require('./setup');
const { catcher } = require('./mailcatcher');

run(async (browser) => {
  const tag = `L5${RUN}`;
  const { admin, tess, tessJob, mail } = await crew(browser, tag);
  const emails = async () => (await api(admin, 'GET', '/api/customer_emails')).json.data;
  const move = (key) => api(tess, 'POST', `/api/jobs/${tessJob.id}/transitions/${key}`, {});
  const until = async (want, ms) => {
    for (const end = Date.now() + ms; Date.now() < end;) {
      const [row] = await emails();
      if (row && want(row)) return row;
      await admin.waitForTimeout(200);
    }
    return null;
  };

  await move('start');
  check('no email before the job is completed', (await emails()).length === 0);
  check('technician completes the job', (await move('complete')).status === 200); // the mail server is down
  const [queued] = await emails();
  check('an email is queued with the completion', queued?.status === 'queued', JSON.stringify(queued));
  const tried = await until((r) => r.attempts >= 1, 8000);
  check('the first attempt fails and the email stays queued', tried?.status === 'queued' && !!tried.lastError, JSON.stringify(tried));

  const server = await catcher(Number(process.env.SMTP_PORT || 2525), 1);
  const sent = await until((r) => r.status === 'sent', 25000);
  check('it is sent on a later attempt', !!sent && sent.attempts >= 3, JSON.stringify(sent || (await emails())));
  check('the server refused it once first', server.rejected() === 1, String(server.rejected()));
  check('the catcher holds one copy, addressed to the customer', server.messages.length === 1 && server.messages[0].rcpt[0].includes(mail('Tess-customer')), JSON.stringify(server.messages));
  check('the message names the job', server.messages[0]?.data.includes(tag));
  await server.close();

  await admin.goto(BASE + '/emails');
  check('staff see it as sent in the UI', /Sent/.test(await admin.locator('tbody').innerText()));
  check('technicians cannot read emails', (await api(tess, 'GET', '/api/customer_emails')).status === 403);
  check('nobody can write one over the API', (await api(admin, 'POST', '/api/customer_emails', { jobId: tessJob.id, recipient: 'x@example.com', subject: 'x', body: 'x' })).status === 403);
});
