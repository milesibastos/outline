// Shared harness of scenarios.js and analytics.js: sign-in through the fake
// OIDC provider of start.sh, steps that report the failed requests and
// console errors they caused, screenshots and API calls.
const fs = require('fs');
const os = require('os');
const path = require('path');

const B = 'http://localhost:18090';

// The same default as start.sh, outside the checkout.
const DATA = path.resolve(process.env.DATA || path.join(os.tmpdir(), 'verify-web-data'));
const OUT = path.resolve(process.env.OUT || path.join(DATA, 'screenshots'));
fs.mkdirSync(OUT, { recursive: true });

const ANA = { sub: 'u1', email: 'ana@acme.test', email_verified: true, name: 'Ana' };
const BRUNO = { sub: 'u2', email: 'bruno@acme.test', email_verified: true, name: 'Bruno' };

/** The failed requests and errors of every watched page, each tagged with its page. */
const problems = [];
let failed = 0;

/**
 * Records the failed responses, console errors and page errors of page.
 *
 * @param page the page to watch.
 * @param tag the name its problems are tagged with.
 */
function watch(page, tag) {
  page.on('response', r => { if (r.status() >= 400) problems.push(`[${tag}] ${r.status()} ${r.request().method()} ${r.url()}`); });
  page.on('console', m => { if (m.type() === 'error') problems.push(`[${tag}] console.error: ${m.text().slice(0, 200)}`); });
  page.on('pageerror', e => problems.push(`[${tag}] pageerror: ${e.message}`));
}

/**
 * Runs one step, printing OK or FAIL and the problems it caused.
 *
 * @param name the step's name.
 * @param fn the step, which fails by throwing.
 * @returns a promise that settles when the step has run.
 */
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

/** The pages a sign-in lands on. */
const LANDING = url => url.origin === new URL(B).origin && /^\/(home|collection\/[^/]+(\/recent)?)$/.test(url.pathname);

/**
 * Signs in as who (the fake OIDC userinfo) in a new browser context.
 *
 * @param browser the browser to open the context in.
 * @param tag the name the page's problems are tagged with.
 * @param who the userinfo the fake OIDC provider returns.
 * @returns the signed-in context and its page, on the page the sign-in
 *   landed on: /home, the team's default collection, or the first
 *   collection's /recent for a user who never viewed a document.
 */
async function signIn(browser, tag, who) {
  fs.writeFileSync(path.join(DATA, 'who.json'), JSON.stringify(who));
  const ctx = await browser.newContext({ viewport: { width: 1280, height: 800 } });
  ctx.setDefaultTimeout(10000);
  const page = await ctx.newPage();
  watch(page, tag);
  await page.goto(B + '/auth/oidc');
  await page.waitForURL(LANDING);
  return { ctx, page };
}

/**
 * Saves a screenshot of page in OUT.
 *
 * @param page the page to capture.
 * @param name the file name, without its extension.
 * @returns a promise that settles when the file is written.
 */
const shot = (page, name) => page.screenshot({ path: path.join(OUT, `${name}.png`) });

/**
 * Calls an API method with the session of ctx.
 *
 * @param ctx the browser context whose session cookies are sent.
 * @param method the API method, eg "shares.list".
 * @param data the request body.
 * @returns the response body.
 * @throws {Error} when the response is not a success.
 */
async function api(ctx, method, data) {
  const csrf = (await ctx.cookies()).find(c => c.name === 'csrfToken')?.value || '';
  const r = await ctx.request.post(`${B}/api/${method}`, { data, headers: { 'x-csrf-token': csrf } });
  const text = await r.text();
  if (!r.ok()) throw new Error(`${method} ${r.status()} ${text.slice(0, 500)}`);
  return JSON.parse(text);
}

/** Prints the summary and exits with 1 when a step failed. */
function finish() {
  console.log(failed ? `${failed} step(s) failed` : 'all steps passed');
  process.exit(failed ? 1 : 0);
}

module.exports = { B, DATA, OUT, ANA, BRUNO, problems, watch, step, signIn, shot, api, finish };
