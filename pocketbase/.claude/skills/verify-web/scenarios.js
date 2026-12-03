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
const path = require('path');
const { B, ANA, BRUNO, problems, watch, step, signIn, shot, api, finish } = require('./lib');

// A small PNG from the repository to upload.
const IMAGE = path.join(__dirname, '../../../../public/images/abstract.png');

/** The document the scenarios create. */
let docUrl;

/** Opens the document of the scenarios and waits for its text. */
async function openDoc(page) {
  await page.goto(docUrl);
  await page.getByText('Ship the Go server').first().waitFor();
}

/** Runs the command bar's command named text. */
async function command(p, text) {
  // Fixed pauses: the bar opens and filters asynchronously, and pressing
  // Enter early runs the wrong command.
  await p.keyboard.press('Control+k');
  await p.waitForTimeout(600);
  await p.keyboard.type(text);
  await p.waitForTimeout(600);
  await p.keyboard.press('Enter');
}

(async () => {
  const browser = await chromium.launch();
  let A, a, b, bruno;
  await step('Ana signs in (first user creates the workspace)', async () => {
    A = await signIn(browser, 'Ana', ANA);
    a = A.page;
  });

  // Every later step needs Ana's session.
  if (!a) {
    await browser.close();
    finish();
  }
  await step('Ana lands on the welcome collection\'s recent documents, as on the Node server', async () => {
    if (!/^\/collection\/welcome-[^/]+\/recent$/.test(new URL(a.url()).pathname)) throw new Error(`landed on ${a.url()}`);
  });
  await a.goto(B + '/home');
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

  await b.goto(a.url()); await b.getByRole('heading', { name: 'Engineering' }).waitFor();
  await step('create a document, type title and body', async () => {
    await a.getByRole('link', { name: 'New doc' }).click();
    await a.waitForURL(/\/doc\//);
    const title = a.getByLabel('Document title');
    await title.waitFor(); await title.click();

    // The first character saves the document and its URL changes from the
    // untitled slug, which remounts the editor: type the rest after that.
    await a.keyboard.type('R');
    await a.waitForURL(/\/doc\/r-/);
    await title.click(); await a.keyboard.press('End');
    await a.keyboard.type('elease plan', { delay: 50 });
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
    await openDoc(b);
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
    await Promise.all([openDoc(a), openDoc(b)]);
    await b.getByText('Comment', { exact: true }).first().click();
    await a.getByText('Comment', { exact: true }).first().click();
    await a.locator('form [contenteditable=true]').last().click();
    await a.keyboard.type('Looks good to me', { delay: 30 });
    await a.getByRole('button', { name: 'Post' }).click();
    await b.getByText('Looks good to me').waitFor();
  });
  await shot(b, '06-comment-live');

  await step('upload an image into the document', async () => {
    await openDoc(a);
    await a.getByText('Ship the Go server').first().click();
    await a.keyboard.press('End'); await a.keyboard.press('Enter');

    // Wait for the chooser and the upload together, listening before each
    // action, so that a failed action does not leave a rejection unhandled.
    const [chooser] = await Promise.all([
      a.waitForEvent('filechooser'),
      (async () => {
        await a.keyboard.type('/image', { delay: 40 });
        await a.waitForTimeout(600); // the block menu filters as it is typed
        await a.keyboard.press('Enter');
      })(),
    ]);
    await Promise.all([
      a.waitForResponse(r => r.url().includes('/api/files.create') && r.status() === 200, { timeout: 15000 }),
      chooser.setFiles(IMAGE),
    ]);
    await a.waitForTimeout(2500);
    await a.reload();
    const img = a.locator('img[src*="attachments.redirect"], img[src*="files.get"]').first();
    await img.waitFor();
    if (!(await img.evaluate(i => i.complete && i.naturalWidth > 0))) throw new Error('image did not load after reload');
  });
  await shot(a, '07-image');

  await step('document history lists revisions', async () => {
    await Promise.all([
      a.waitForResponse(r => r.url().endsWith('/api/revisions.list') && r.ok()),
      a.goto(docUrl + '/history'),
    ]);
    await a.getByText(/History/).first().waitFor();
  });
  await shot(a, '08-history');

  await step('publish to the web and open the public link signed out', async () => {
    await openDoc(a);
    await a.mouse.move(600, 20);
    await a.getByRole('button', { name: 'Share' }).click();
    await a.getByText('Publish to web').waitFor();
    await shot(a, '09-share-popover');
    await a.getByRole('switch', { name: 'Publish to internet' }).click();

    // shares.list answers published shares only: wait for the share.
    let share;
    for (let i = 0; i < 50 && !share; i++) {
      share = (await api(A.ctx, 'shares.list', {})).data[0];
      if (!share) await a.waitForTimeout(200);
    }
    if (!share) throw new Error('the document was not published');
    const shareUrl = share.url;
    const anon = await browser.newContext({ viewport: { width: 1280, height: 800 } }); const s = await anon.newPage(); watch(s, 'anon');
    await s.goto(shareUrl); await s.getByText('Typed live from tab A.').waitFor({ timeout: 15000 });
    await shot(s, '10-public-share');
    await anon.close();
  });

  let engineering;
  await step('invite Bruno, who signs in to the workspace', async () => {
    await api(A.ctx, 'users.invite', { invites: [{ email: 'bruno@acme.test', name: 'Bruno', role: 'member' }] });
    bruno = await signIn(browser, 'Bruno', BRUNO);
    await bruno.page.getByText('Bruno').first().waitFor();
  });
  await shot(bruno.page, '11-bruno-signed-in');
  await step('Ana adds Bruno to the collection, it appears live for Bruno', async () => {
    const [cols, users] = await Promise.all([api(A.ctx, 'collections.list', {}), api(A.ctx, 'users.list', {})]);
    engineering = cols.data.find(c => c.name === 'Engineering');
    const brunoId = users.data.find(u => u.name === 'Bruno').id;

    // A new private collection: Bruno does not see it until he is added. Ask
    // the API, as his sidebar may not have loaded its collections yet.
    if ((await api(bruno.ctx, 'collections.list', {})).data.some(c => c.id === engineering.id)) throw new Error('Bruno sees the collection before being added');
    await api(A.ctx, 'collections.add_user', { id: engineering.id, userId: brunoId, permission: 'read_write' });
    await bruno.page.getByRole('link', { name: 'Engineering' }).first().waitFor({ timeout: 15000 });
  });
  await shot(bruno.page, '12-bruno-live-collection');
  await step('Bruno opens the document and edits it with Ana at the same time', async () => {
    await Promise.all([openDoc(bruno.page), openDoc(a)]);
    await bruno.page.getByText('Ship the Go server').first().click();
    await bruno.page.keyboard.press('End');
    await bruno.page.keyboard.type(' Bruno was here.', { delay: 30 });
    await a.getByText('Bruno was here.').waitFor();
  });
  await shot(a, '13-two-users');
  await step('rename the workspace in settings, Bruno sees it live', async () => {
    await a.goto(B + '/settings/details');
    const name = a.getByLabel('Name').first();
    await name.waitFor(); await name.click(); await name.press('Control+a');
    await a.keyboard.type('Acme', { delay: 20 });
    await a.keyboard.press('Tab');

    // Exact, as the emails of the workspace contain "acme" too.
    await bruno.page.getByText('Acme', { exact: true }).first().waitFor({ timeout: 15000 });
  });
  await shot(bruno.page, '14-bruno-renamed');
  await step('delete the document, it leaves Bruno\'s sidebar live; restore brings it back', async () => {
    const id = docUrl.split('-').pop();
    await bruno.page.goto(B + engineering.url);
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
      const n = problems.length;
      await a.goto(B + p); await a.waitForLoadState('networkidle');

      // Only this tab's problems: the others may still log the deleted document.
      const errors = problems.slice(n).filter(x => x.startsWith('[Ana] '));
      if (errors.length) throw new Error(`${p}: ${errors.join(' | ')}`);
    }
  });
  await browser.close();
  finish();
})();
