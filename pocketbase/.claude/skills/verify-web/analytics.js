// Analytics integrations: configure Google Analytics, Matomo and Umami in
// Settings as an admin, then check that window.env carries them and that the
// scripts load under the Go server's Content Security Policy. Matomo and
// Umami load from a local stand-in instance; Google's script is only checked
// to be requested. Run after start.sh, alone or after scenarios.js.
//
//   NODE_PATH=$(npm root -g) node analytics.js
const { chromium } = require('playwright');
const fs = require('fs');
const http = require('http');
const path = require('path');
const B = 'http://localhost:18090', FA = 'http://127.0.0.1:18093/';
const DATA = path.resolve(process.env.DATA || 'verify-web-data');
const OUT = path.resolve(process.env.OUT || path.join(DATA, 'screenshots'));
fs.mkdirSync(OUT, { recursive: true });
let failed = 0;

// The analytics instance: each script records that it ran.
const instance = http.createServer((req, res) => {
  const scripts = {
    '/matomo.js': 'window.__matomo = (window._paq || []).length;',
    '/script.js': 'window.__umami = document.currentScript.getAttribute("data-website-id");',
  };
  res.writeHead(scripts[req.url] ? 200 : 404, { 'Content-Type': 'text/javascript' });
  res.end(scripts[req.url] || '');
}).listen(18093, '127.0.0.1');

(async () => {
  fs.writeFileSync(path.join(DATA, 'who.json'), JSON.stringify({ sub: 'u1', email: 'ana@acme.test', email_verified: true, name: 'Ana' }));
  const browser = await chromium.launch();
  const ctx = await browser.newContext({ viewport: { width: 1280, height: 800 } });
  ctx.setDefaultTimeout(10000);
  const a = await ctx.newPage();
  const scripts = [], csp = [];
  a.on('request', r => { if (r.resourceType() === 'script' && !r.url().startsWith(B)) scripts.push(r.url()); });
  a.on('console', m => { if (/Content Security Policy/i.test(m.text())) csp.push(m.text().slice(0, 200)); });
  const step = async (n, f) => { try { await f(); console.log('OK  ', n); } catch (e) { failed++; console.log('FAIL', n, '-', e.message.split('\n')[0]); } };
  await a.goto(B + '/auth/oidc'); await a.waitForURL('**/home');
  const typeInto = async (l, v) => { await l.click(); await l.press('Control+a'); await a.keyboard.type(v, { delay: 10 }); };
  const save = async () => { await a.getByRole('button', { name: 'Save' }).click(); await a.getByText('Settings saved').waitFor(); };
  await step('Google Analytics settings save', async () => {
    await a.goto(B + '/settings/integrations/google-analytics'); await a.waitForLoadState('networkidle');
    await typeInto(a.getByPlaceholder('G-XXXXXXXXX1'), 'G-TEST12345');
    await save();
    await a.screenshot({ path: OUT + '/20-google-analytics-settings.png' });
  });
  await step('Matomo settings save', async () => {
    await a.goto(B + '/settings/integrations/matomo');
    await typeInto(a.getByPlaceholder('https://instance.matomo.cloud/'), FA);
    await typeInto(a.getByPlaceholder('1', { exact: true }), '7');
    await save();
  });
  await step('Umami settings save', async () => {
    await a.goto(B + '/settings/integrations/umami');
    await typeInto(a.getByPlaceholder('https://cloud.umami.is/'), FA);
    await typeInto(a.getByPlaceholder('script.js'), 'script.js');
    await typeInto(a.getByPlaceholder('xxx-xxx-xxx-xxx'), 'site-123');
    await save();
    await a.screenshot({ path: OUT + '/21-umami-settings.png' });
  });
  await step('after reload, window.env.analytics lists the three services', async () => {
    const resp = await a.goto(B + '/home');
    await a.waitForTimeout(2500);
    const services = await a.evaluate(() => window.env.analytics.map(x => x.service).sort().join(','));
    if (services !== 'google-analytics,matomo,umami') throw new Error('analytics = ' + services);
    const header = resp.headers()['content-security-policy'] || '';
    for (const h of ['www.googletagmanager.com', '127.0.0.1:18093']) if (!header.includes(h)) throw new Error('CSP lacks ' + h + ': ' + header);
  });
  await step('Matomo and Umami scripts load from the instance, gtag is requested', async () => {
    const r = await a.evaluate(() => ({ matomo: window.__matomo, umami: window.__umami, gtag: typeof window.gtag }));
    console.log('     ', JSON.stringify(r), scripts.join(' '));
    if (!(r.matomo > 0) || r.umami !== 'site-123' || r.gtag !== 'function') throw new Error(JSON.stringify(r));
    if (!scripts.some(s => s.startsWith('https://www.googletagmanager.com/gtag/js?id=G-TEST12345'))) throw new Error('gtag script not requested');
    if (csp.length) throw new Error('CSP violations: ' + csp.join(' | '));
  });
  console.log(failed ? `${failed} step(s) failed` : 'all steps passed');
  await browser.close();
  instance.close();
  process.exit(failed ? 1 : 0);
})();
