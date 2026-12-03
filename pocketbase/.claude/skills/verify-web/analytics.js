// Analytics integrations: configure Google Analytics, Matomo and Umami in
// Settings as an admin, then check that window.env carries them and that the
// scripts load under the Go server's Content Security Policy. Matomo and
// Umami load from a local stand-in instance; Google's script is only checked
// to be requested. Run after start.sh, alone or after scenarios.js.
//
//   NODE_PATH=$(npm root -g) node analytics.js
const { chromium } = require('playwright');
const http = require('http');
const { B, ANA, step, signIn, shot, finish } = require('./lib');

// The analytics instance: each script records that it ran.
const INSTANCE = 'http://127.0.0.1:18093/';
const SCRIPTS = {
  '/matomo.js': 'window.__matomo = (window._paq || []).length;',
  '/script.js': 'window.__umami = document.currentScript.getAttribute("data-website-id");',
};
const instance = http.createServer((req, res) => {
  res.writeHead(SCRIPTS[req.url] ? 200 : 404, { 'Content-Type': 'text/javascript' });
  res.end(SCRIPTS[req.url] || '');
}).listen(18093, '127.0.0.1');

(async () => {
  const browser = await chromium.launch();
  let a;
  await step('Ana signs in', async () => {
    a = (await signIn(browser, 'Ana', ANA)).page;
  });
  if (!a) {
    await browser.close();
    instance.close();
    finish();
  }
  const external = [], csp = [];
  a.on('request', r => { if (r.resourceType() === 'script' && !r.url().startsWith(B)) external.push(r.url()); });
  a.on('console', m => { if (/Content Security Policy/i.test(m.text())) csp.push(m.text().slice(0, 200)); });

  // The settings forms read typed input, not fill().
  const typeInto = async (input, value) => {
    await input.click();
    await input.press('Control+a');
    await a.keyboard.type(value, { delay: 10 });
  };
  const save = async () => {
    await a.getByRole('button', { name: 'Save' }).click();
    await a.getByText('Settings saved').waitFor();
  };

  await step('save Google Analytics settings', async () => {
    await a.goto(B + '/settings/integrations/google-analytics');
    await typeInto(a.getByPlaceholder('G-XXXXXXXXX1'), 'G-TEST12345');
    await save();
  });
  await shot(a, '20-google-analytics-settings');
  await step('save Matomo settings', async () => {
    await a.goto(B + '/settings/integrations/matomo');
    await typeInto(a.getByPlaceholder('https://instance.matomo.cloud/'), INSTANCE);
    await typeInto(a.getByPlaceholder('1', { exact: true }), '7');
    await save();
  });
  await step('save Umami settings', async () => {
    await a.goto(B + '/settings/integrations/umami');
    await typeInto(a.getByPlaceholder('https://cloud.umami.is/'), INSTANCE);
    await typeInto(a.getByPlaceholder('script.js'), 'script.js');
    await typeInto(a.getByPlaceholder('xxx-xxx-xxx-xxx'), 'site-123');
    await save();
  });
  await shot(a, '21-umami-settings');

  await step('after a reload, window.env.analytics and the policy have the three services', async () => {
    const resp = await a.goto(B + '/home');
    const services = await a.evaluate(() => window.env.analytics.map(x => x.service).sort().join(','));
    if (services !== 'google-analytics,matomo,umami') throw new Error(`analytics = ${services}`);
    const header = resp.headers()['content-security-policy'] || '';
    for (const host of ['www.googletagmanager.com', '127.0.0.1:18093']) {
      if (!header.includes(host)) throw new Error(`the policy lacks ${host}: ${header}`);
    }
  });
  await step('Matomo and Umami scripts run, the Google tag is requested', async () => {
    await a.waitForFunction(() => window.__matomo > 0 && window.__umami && typeof window.gtag === 'function');
    if (await a.evaluate(() => window.__umami) !== 'site-123') throw new Error('Umami got another site id');
    if (!external.some(u => u.startsWith('https://www.googletagmanager.com/gtag/js?id=G-TEST12345'))) throw new Error('the Google tag was not requested');
    if (csp.length) throw new Error(`policy violations: ${csp.join(' | ')}`);
  });

  await browser.close();
  instance.close();
  finish();
})();
