const { chromium } = require('playwright-core');
const assert = require('node:assert/strict');
(async () => {
  let stage = 'launch';
  const b = await chromium.launch({executablePath: process.env.DEMO_CHROME, args: ['--no-sandbox']});
  try {
    const page = await b.newPage({viewport:{width:390,height:844},isMobile:true,hasTouch:true});
    const url = p => new URL(p, process.env.DEMO_URL).href;
    const submit = async (selector, status) => {
      const [response] = await Promise.all([page.waitForNavigation({ timeout: 12000 }), page.locator(selector).evaluate(form => form.requestSubmit())]);
      assert.equal(response.status(), status);

    };
    stage = 'load pairing'; await page.goto(url('/'), { timeout: 15000 });
    stage = 'mobile form layout';
    const metrics = await page.locator('input[name=code]').evaluate(input => ({
      font: parseFloat(getComputedStyle(input).fontSize),
      height: input.getBoundingClientRect().height,
      viewport: document.documentElement.clientWidth,
      width: document.documentElement.scrollWidth
    }));
    assert(metrics.font >= 16 && metrics.height >= 44 && metrics.width <= metrics.viewport);
    stage = 'wrong PIN'; await page.locator('input[name=code]').fill('invalid-preview-code');
    await submit('form',401);
    stage = 'right PIN'; await page.locator('input[name=code]').fill(process.env.DEMO_PIN);
    await submit('form',200);
    stage = 'anonymous app access'; assert.equal((await page.goto(url('/api/posts'))).status(),401);
    stage = 'native register'; await page.goto(url('/register'));
    await page.locator('input[name=email]').fill(process.env.DEMO_EMAIL);
    await page.locator('input[name=password]').fill(process.env.DEMO_PASSWORD);
    await submit('form[action="/auth/register"]',200);
    stage = 'native app login'; await page.goto(url('/login?next=/api/posts'));
    await page.locator('input[name=email]').fill(process.env.DEMO_EMAIL);
    await page.locator('input[name=password]').fill(process.env.DEMO_PASSWORD);
    await submit('form[action="/auth/login"]',200);
    stage = 'authenticated posts'; const r = await page.goto(url('/api/posts'));
    assert.equal(r.status(),200); assert.match(r.headers()['content-type'],/application\/json/);
    console.log('Live Chrome verified both PIN outcomes, app sign-in and protected posts.');
  } catch (e) {
    console.error('Live Chrome did not pass stage:',stage,
      'HTTP status:',typeof e.actual==='number'?e.actual:'not available');
    process.exitCode=['native register','native app login','authenticated posts'].includes(stage)?2:1;
  } finally { await b.close(); }
})().catch(() => { console.error('Could not start Chrome'); process.exitCode=1; });
