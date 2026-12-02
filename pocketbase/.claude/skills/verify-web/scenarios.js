// Scenarios of the web app against the Go server, in a headless browser:
// sign-in, collections, documents, collaborative editing through the Go
// /collaboration proxy, live updates over PocketBase realtime, stars, search,
// comments, uploads, history, public shares, invites, permissions, settings
// and trash. Start the stack with start.sh on an empty DATA directory first.
//
//   NODE_PATH=$(npm root -g) node scenarios.js
//
// DATA is start.sh's directory (its who.json is the fake OIDC user), OUT the
// directory for screenshots. It exits with 1 when a step fails.
const { chromium } = require('playwright');
const fs = require('fs');
const path = require('path');
const zlib = require('zlib');
const B = 'http://localhost:18090';
const DATA = path.resolve(process.env.DATA || 'verify-web-data');
const OUT = path.resolve(process.env.OUT || path.join(DATA, 'screenshots'));
const WHO = path.join(DATA, 'who.json');
fs.mkdirSync(OUT, { recursive: true });

// A small blue PNG to upload.
const IMAGE = path.join(DATA, 'upload.png');
(() => {
  const crc = buf => { let c = ~0; for (const b of buf) { c ^= b; for (let k = 0; k < 8; k++) c = (c >>> 1) ^ (0xedb88320 & -(c & 1)); } return ~c >>> 0; };
  const chunk = (type, data) => {
    const out = Buffer.alloc(12 + data.length);
    out.writeUInt32BE(data.length, 0); out.write(type, 4); data.copy(out, 8);
    out.writeUInt32BE(crc(out.subarray(4, 8 + data.length)), 8 + data.length);
    return out;
  };
  const [w, h] = [64, 40];
  const ihdr = Buffer.alloc(13); ihdr.writeUInt32BE(w, 0); ihdr.writeUInt32BE(h, 4); ihdr.set([8, 2, 0, 0, 0], 8);
  const row = Buffer.concat([Buffer.from([0]), Buffer.alloc(w * 3, Buffer.from([30, 120, 220]))]);
  fs.writeFileSync(IMAGE, Buffer.concat([Buffer.from('89504e470d0a1a0a', 'hex'), chunk('IHDR', ihdr),
    chunk('IDAT', zlib.deflateSync(Buffer.concat(Array(h).fill(row)))), chunk('IEND', Buffer.alloc(0))]));
})();
const fails = [];
let failed = 0;
function watch(page, tag) {
  page.on('response', r => { if (r.status() >= 400) fails.push(`[${tag}] ${r.status()} ${r.request().method()} ${r.url()}`); });
  page.on('console', m => { if (m.type() === 'error') fails.push(`[${tag}] console.error: ` + m.text().slice(0, 200)); });
  page.on('pageerror', e => fails.push(`[${tag}] pageerror: ` + e.message));
}
async function step(name, fn) {
  const n = fails.length;
  try { await fn(); console.log('OK  ', name); } catch (e) { failed++; console.log('FAIL', name, '-', e.message.split('\n')[0]); }
  const extra = fails.slice(n); if (extra.length) console.log('     ' + [...new Set(extra)].join('\n     '));
}
async function signIn(browser, tag, who) {
  fs.writeFileSync(WHO, JSON.stringify(who));
  const ctx = await browser.newContext({ viewport: { width: 1280, height: 800 } });
  ctx.setDefaultTimeout(10000);
  const page = await ctx.newPage(); watch(page, tag);
  await page.goto(B + '/auth/oidc'); await page.waitForURL('**/home');
  return { ctx, page };
}
const shot = (p, name) => p.screenshot({ path: `${OUT}/${name}.png` });
async function command(p, text) {
  await p.keyboard.press('Control+k'); await p.waitForTimeout(600);
  await p.keyboard.type(text); await p.waitForTimeout(600);
  await p.keyboard.press('Enter');
}

(async () => {
  const browser = await chromium.launch();
  let A, a, b, bruno;
  await step('Ana signs in (first user creates the workspace)', async () => {
    A = await signIn(browser, 'Ana', { sub: 'u1', email: 'ana@acme.test', email_verified: true, name: 'Ana' });
    a = A.page;
  });
  await shot(a, '01-home');
  b = await A.ctx.newPage(); watch(b, 'Ana-tab2');
  await b.goto(B + '/home'); await b.waitForLoadState('networkidle');

  await step('create a collection from the command bar', async () => {
    await command(a, 'New collection');
    await a.getByText('Create a collection').waitFor();
    await a.waitForTimeout(400);
    await a.keyboard.type('Engineering');
    await a.getByRole('button', { name: /^create$/i }).click();
    await a.getByRole('heading', { name: 'Engineering' }).waitFor();
  });
  await step('the collection appears live in a second tab (PocketBase realtime)', async () => {
    await b.getByRole('link', { name: 'Engineering' }).first().waitFor();
  });
  await shot(a, '02-collection');

  let docUrl;
  await b.goto(a.url()); await b.getByRole('heading', { name: 'Engineering' }).waitFor();
  await step('create a document, type title and body', async () => {
    await a.getByRole('link', { name: 'New doc' }).click();
    await a.waitForURL(/\/doc\//);
    const title = a.getByLabel('Document title');
    await title.waitFor(); await title.click();
    await a.keyboard.type('Release plan', { delay: 50 });
    await a.keyboard.press('Enter');
    await a.keyboard.type('Ship the Go server with PocketBase realtime.', { delay: 20 });
    await a.waitForTimeout(2500);
    docUrl = a.url();
  });
  await shot(a, '03-editing');
  await step('the new document and its title appear live in the other tab', async () => {
    await b.getByRole('link', { name: 'Release plan' }).first().waitFor();
  });
  await shot(b, '03b-new-doc-live-tab2');
  await step('collaborative editing through the Go /collaboration proxy', async () => {
    await b.goto(docUrl); await b.getByText('Ship the Go server').waitFor();
    await a.keyboard.type(' Typed live from tab A.', { delay: 20 });
    await b.getByText('Typed live from tab A.').waitFor();
  });
  await shot(b, '04-collaboration-tab2');
  await step('reload keeps the text (state stored through the sidecar)', async () => {
    await a.waitForTimeout(2500);
    await a.reload();
    await a.getByText('Typed live from tab A.').waitFor();
    docUrl = a.url();
  });
  await step('star the document', async () => {
    await a.getByRole('button', { name: /^star$/i }).first().click();
    await b.goto(B + '/home');
    await b.getByText('Starred').waitFor();
  });
  await step('search finds the document', async () => {
    await a.goto(B + '/search?query=PocketBase');
    await a.getByRole('link', { name: /Release plan/ }).first().waitFor();
  });
  await shot(a, '05-search');
  await step('comment on the document, the other tab sees it live', async () => {
    await a.goto(docUrl); await a.getByText('Ship the Go server').waitFor();
    await b.goto(docUrl); await b.getByText('Ship the Go server').waitFor();
    await b.getByText('Comment', { exact: true }).first().click();
    await a.getByText('Comment', { exact: true }).first().click();
    await a.waitForTimeout(1200);
    await a.mouse.click(1140, 765);
    await a.keyboard.type('Looks good to me', { delay: 30 });
    await a.getByRole('button', { name: 'Post' }).click();
    await b.getByText('Looks good to me').waitFor();
  });
  await shot(b, '06-comment-live');

  await step('upload an image into the document', async () => {
    await a.goto(docUrl); await a.getByText('Ship the Go server').waitFor();
    await a.getByText('Ship the Go server').click();
    await a.keyboard.press('End'); await a.keyboard.press('Enter');
    const chooser = a.waitForEvent('filechooser');
    await a.keyboard.type('/image', { delay: 40 }); await a.waitForTimeout(600);
    await a.keyboard.press('Enter');
    await (await chooser).setFiles(IMAGE);
    await a.waitForResponse(r => r.url().includes('/api/files.create') && r.status() === 200, { timeout: 15000 });
    await a.waitForTimeout(2500);
    await a.reload();
    const img = a.locator('img[src*="attachments.redirect"], img[src*="files.get"]').first();
    await img.waitFor();
    if (!(await img.evaluate(i => i.complete && i.naturalWidth > 0))) throw new Error('image did not load after reload');
  });
  await shot(a, '07-image');

  await step('document history lists revisions', async () => {
    await a.goto(docUrl + '/history');
    await a.getByText(/History/).first().waitFor();
    await a.waitForTimeout(2000);
  });
  await shot(a, '08-history');

  const csrf = async ctx => (await ctx.cookies()).find(c => c.name === 'csrfToken')?.value || '';
  const api = async (ctx, method, data) => {
    const r = await ctx.request.post(B + '/api/' + method, { data, headers: { 'x-csrf-token': await csrf(ctx) } });
    const j = await r.json();
    if (!r.ok()) throw new Error(method + ' ' + r.status() + ' ' + JSON.stringify(j));
    return j;
  };

  await step('publish to the web and open the public link signed out', async () => {
    await a.goto(docUrl); await a.getByText('Ship the Go server').waitFor();
    await a.mouse.move(600, 20);
    await a.getByRole('button', { name: 'Share' }).click();
    await a.getByText('Publish to web').waitFor();
    await shot(a, '09-share-popover');
    await a.getByRole('switch', { name: 'Publish to internet' }).click();
    await a.waitForTimeout(1500);
    const shareUrl = (await api(A.ctx, 'shares.list', {})).data[0].url;
    const anon = await browser.newContext({ viewport: { width: 1280, height: 800 } }); const s = await anon.newPage(); watch(s, 'anon');
    await s.goto(shareUrl); await s.getByText('Typed live from tab A.').waitFor({ timeout: 15000 });
    await shot(s, '10-public-share');
    await anon.close();
  });

  let collectionId;
  await step('invite Bruno, who signs in to the workspace', async () => {
    await api(A.ctx, 'users.invite', { invites: [{ email: 'bruno@acme.test', name: 'Bruno', role: 'member' }] });
    bruno = await signIn(browser, 'Bruno', { sub: 'u2', email: 'bruno@acme.test', email_verified: true, name: 'Bruno' });
    await bruno.page.getByText('Bruno').first().waitFor();
  });
  await shot(bruno.page, '11-bruno-home');
  await step('Ana adds Bruno to the collection, it appears live for Bruno', async () => {
    const cols = await api(A.ctx, 'collections.list', {});
    collectionId = cols.data.find(c => c.name === 'Engineering').id;
    const users = await api(A.ctx, 'users.list', {});
    const brunoId = users.data.find(u => u.name === 'Bruno').id;
    // A new private collection: Bruno does not see it until he is added.
    if (await bruno.page.getByRole('link', { name: 'Engineering' }).count()) throw new Error('Bruno sees the collection before being added');
    await api(A.ctx, 'collections.add_user', { id: collectionId, userId: brunoId, permission: 'read_write' });
    await bruno.page.getByRole('link', { name: 'Engineering' }).first().waitFor({ timeout: 15000 });
  });
  await shot(bruno.page, '12-bruno-live-collection');
  await step('Bruno opens the document and edits it with Ana at the same time', async () => {
    await bruno.page.goto(docUrl); await bruno.page.getByText('Ship the Go server').waitFor();
    await a.goto(docUrl); await a.getByText('Ship the Go server').waitFor();
    await bruno.page.getByText('Ship the Go server').click();
    await bruno.page.keyboard.press('End');
    await bruno.page.keyboard.type(' Bruno was here.', { delay: 30 });
    await a.getByText('Bruno was here.').waitFor();
  });
  await shot(a, '13-two-users');
  await step('rename the workspace in settings, Bruno sees it live', async () => {
    await a.goto(B + '/settings/details');
    const name = a.getByLabel('Name').first();
    await name.waitFor(); await name.fill('Acme');
    await a.keyboard.press('Tab');
    await bruno.page.getByText('Acme').first().waitFor({ timeout: 15000 });
  });
  await shot(bruno.page, '14-bruno-renamed');
  await step('delete the document, it leaves Bruno\'s sidebar live; restore brings it back', async () => {
    const id = docUrl.split('-').pop();
    const cols = await api(A.ctx, 'collections.list', {});
    await bruno.page.goto(B + cols.data.find(c => c.name === 'Engineering').url);
    await bruno.page.getByRole('link', { name: 'Release plan' }).first().waitFor();
    await api(A.ctx, 'documents.delete', { id });
    await bruno.page.getByRole('link', { name: 'Release plan' }).first().waitFor({ state: 'detached', timeout: 15000 });
    await a.goto(B + '/trash');
    await a.getByText('Release plan').first().waitFor();
    await shot(a, '15-trash');
    await api(A.ctx, 'documents.restore', { id });
    await bruno.page.getByRole('link', { name: 'Release plan' }).first().waitFor({ timeout: 15000 });
  });
  await step('settings pages load without errors', async () => {
    for (const p of ['/settings/details', '/settings/members', '/settings/groups', '/settings/integrations', '/settings/notifications', '/settings/api-and-apps', '/settings/export', '/settings/shares', '/settings/security', '/settings/preferences']) {
      await a.goto(B + p); await a.waitForLoadState('networkidle');
    }
  });
  console.log(failed ? `${failed} step(s) failed` : 'all steps passed');
  await browser.close();
  process.exit(failed ? 1 : 0);
})();
