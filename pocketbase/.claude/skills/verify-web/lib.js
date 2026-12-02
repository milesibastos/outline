// Shared harness of scenarios.js and analytics.js: sign-in through the fake
// OIDC provider of start.sh, steps that report the failed requests and
// console errors they caused, screenshots and API calls.
const fs = require('fs');
const path = require('path');

const B = 'http://localhost:18090';
const DATA = path.resolve(process.env.DATA || 'verify-web-data');
const OUT = path.resolve(process.env.OUT || path.join(DATA, 'screenshots'));
fs.mkdirSync(OUT, { recursive: true });

const ANA = { sub: 'u1', email: 'ana@acme.test', email_verified: true, name: 'Ana' };
const BRUNO = { sub: 'u2', email: 'bruno@acme.test', email_verified: true, name: 'Bruno' };

const problems = [];
let failed = 0;

/** Records the failed responses, console errors and page errors of page. */
function watch(page, tag) {
  page.on('response', r => { if (r.status() >= 400) problems.push(`[${tag}] ${r.status()} ${r.request().method()} ${r.url()}`); });
  page.on('console', m => { if (m.type() === 'error') problems.push(`[${tag}] console.error: ${m.text().slice(0, 200)}`); });
  page.on('pageerror', e => problems.push(`[${tag}] pageerror: ${e.message}`));
}

/** Runs one step, printing OK or FAIL and the problems it caused. */
async function step(name, fn) {
  const n = problems.length;
  try {
    await fn();
    console.log('OK  ', name);
  } catch (e) {
    failed++;
    console.log('FAIL', name, '-', e.message.split('\n')[0]);
  }
  const extra = [...new Set(problems.slice(n))];
  if (extra.length) console.log('     ' + extra.join('\n     '));
}

/** Signs in as who (the fake OIDC userinfo) in a new browser context. */
async function signIn(browser, tag, who) {
  fs.writeFileSync(path.join(DATA, 'who.json'), JSON.stringify(who));
  const ctx = await browser.newContext({ viewport: { width: 1280, height: 800 } });
  ctx.setDefaultTimeout(10000);
  const page = await ctx.newPage();
  watch(page, tag);
  await page.goto(B + '/auth/oidc');
  await page.waitForURL('**/home');
  return { ctx, page };
}

const shot = (page, name) => page.screenshot({ path: path.join(OUT, `${name}.png`) });

/** Calls an API method with the session of ctx and returns the response body. */
async function api(ctx, method, data) {
  const csrf = (await ctx.cookies()).find(c => c.name === 'csrfToken')?.value || '';
  const r = await ctx.request.post(`${B}/api/${method}`, { data, headers: { 'x-csrf-token': csrf } });
  const body = await r.json();
  if (!r.ok()) throw new Error(`${method} ${r.status()} ${JSON.stringify(body)}`);
  return body;
}

/** Prints the summary and exits with 1 when a step failed. */
function finish() {
  console.log(failed ? `${failed} step(s) failed` : 'all steps passed');
  process.exit(failed ? 1 : 0);
}

module.exports = { B, DATA, OUT, ANA, BRUNO, watch, step, signIn, shot, api, finish };
