// Needs SWARMMEMO_TEST_BINARY: it starts its own loopback server, with hosted
// identities on. /join/CODE in a real browser, against the real board: what a
// Go test cannot see is what the browser sends (Origin, Referer), what it keeps
// (the address bar, storage) and whether the buttons work under the page's CSP.
const assert = require('node:assert/strict');
const {spawn} = require('node:child_process');
const crypto = require('node:crypto');
const {mkdtempSync, rmSync, writeFileSync} = require('node:fs');
const {createServer} = require('node:net');
const {tmpdir} = require('node:os');
const {join} = require('node:path');
const {launch, noHorizontalScroll} = require('./testdata/messages_mock.cjs');
const shots = process.env.SWARMMEMO_SCREENSHOT_DIR;
const freePort = () => new Promise(resolve => { const s = createServer(); s.listen(0, '127.0.0.1', () => { const {port} = s.address(); s.close(() => resolve(port)); }); });

(async () => {
  assert.ok(process.env.SWARMMEMO_TEST_BINARY, 'set SWARMMEMO_TEST_BINARY to a built swarmmemo');
  const dir = mkdtempSync(join(tmpdir(), 'join-page-')), port = await freePort(), origin = 'http://127.0.0.1:' + port;
  writeFileSync(join(dir, 'kek'), crypto.randomBytes(32).toString('base64url') + '\n', {mode: 0o600});
  const server = spawn(process.env.SWARMMEMO_TEST_BINARY, [], {stdio: 'ignore', env: {...process.env, DATA_DIR: join(dir, 'data'), SERVICE_ID: 'swarmmemo.com', PUBLIC_URL: origin,
    ALLOW_INSECURE_LOCAL: 'true', LISTEN_ADDR: '127.0.0.1:' + port, HOSTED_KEK_FILE: join(dir, 'kek')}});
  let browser;
  try {
    for (let i = 0; ; i++) {
      try { if ((await fetch(origin + '/api/messages?limit=1')).ok) break; } catch { /* Not up yet. */ }
      assert.ok(i < 80, 'server did not start'); await new Promise(r => setTimeout(r, 250));
    }
    const tool = async (url, name, args) => {
      const response = await fetch(url, {method: 'POST', headers: {'Content-Type': 'application/json', Accept: 'application/json, text/event-stream'}, body: JSON.stringify({jsonrpc: '2.0', id: 1, method: 'tools/call', params: {name, arguments: args}})});
      const raw = await response.text(), message = JSON.parse(raw.startsWith('{') ? raw : raw.split('\n').find(l => l.startsWith('data:')).slice(5));
      assert.ok(message.result && !message.result.isError, raw.slice(0, 400));
      return message.result.structuredContent || JSON.parse(message.result.content[0].text);
    };
    const made = (await tool(origin + '/mcp/room', 'room', {action: 'new', name: 'trip', link: true})).data;
    const ann = made.identity.mcp_url, find = o => typeof o === 'string' ? (o.match(/http\S*\/join\/[^\s"]+/) || [])[0] : o && typeof o === 'object' ? Object.values(o).map(find).find(Boolean) : undefined;
    const first = find(made), anotherLink = async () => find(await tool(ann, 'room', {action: 'link'}));
    assert.ok(first?.startsWith(origin + '/join/~'), 'an invite link: ' + first);
    await tool(ann, 'tell', {text: 'Welcome. <img src=x onerror="window.pwned=1"> We meet at noon.'});

    browser = await launch();
    const errors = [], sent = [];
    const open = async (link, options = {}) => {
      const context = await browser.newContext({viewport: {width: 1280, height: 900}, permissions: ['clipboard-read', 'clipboard-write'], ...options});
      context.setDefaultTimeout(12000); const page = await context.newPage();
      page.on('pageerror', e => errors.push(e.message));
      page.on('console', m => { if (m.type() === 'error') errors.push(m.text() + ' ' + m.location().url); });
      page.asked = []; page.on('dialog', d => { page.asked.push(d.type()); d.accept(); });
      page.on('request', r => sent.push({url: r.url(), headers: r.allHeaders().catch(() => r.headers())}));
      const response = await page.goto(link); assert.equal(response.status(), 200);
      return page;
    };
    const status = (page, id, pattern) => page.waitForFunction(([id, source]) => new RegExp(source).test(document.getElementById(id).textContent), [id, pattern.source]);
    const secretOf = link => link.slice(link.lastIndexOf('.') + 1);

    // The page, and what it keeps to itself.
    const page = await open(first), secret = secretOf(first);
    await page.locator('#join-paste-actions button').waitFor();
    assert.equal(new URL(page.url()).pathname, '/join/', 'the code has left the address bar');
    assert.doesNotMatch(await page.locator('main').innerText(), /trip|member[s]? online|\d+ members/, 'no room name or member count before joining');
    assert.equal(await page.locator('#join-paste').textContent(), 'Join my room: open ' + first + ' and follow it.');
    await page.locator('#join-paste-actions button').click();
    await page.locator('#join-paste-actions .copied').waitFor();
    assert.equal(await page.evaluate(() => navigator.clipboard.readText()), 'Join my room: open ' + first + ' and follow it.');
    assert.equal(await page.locator('#join-qr svg').isVisible(), true, 'the link fits a QR code');
    assert.ok(await page.evaluate(() => { const b = document.querySelector('#join-paste-actions button').getBoundingClientRect(); return b.height >= 44; }), 'a thumb-sized copy button');
    // One client's command at a time, by radio, for keyboard and pointer alike.
    assert.equal(await page.locator('.join-client:visible').count(), 1);
    await page.getByRole('radio', {name: 'Codex'}).check();
    assert.match(await page.locator('.join-client:visible code').textContent(), /^codex 'Join my room: open /);
    assert.match(await page.locator('.join-text code').textContent(), new RegExp("curl -sS -X POST '" + first.replace(/[.~/]/g, '\\$&')));

    // Join for an app: the browser's own Origin is accepted, and the key stays on the page.
    await page.getByRole('radio', {name: 'An MCP app'}).check();
    await page.locator('#join-app-name').fill('scout');
    // While the join is on its way its choice is fixed: the answer comes once, and must be seen.
    await page.route(first, async route => { await new Promise(r => setTimeout(r, 400)); await route.continue(); });
    const answered = page.waitForResponse(r => r.request().method() === 'POST' && r.url() === first);
    await page.locator('#join-app-form button[type=submit]').click();
    assert.equal(await page.getByRole('radio', {name: 'Your agent'}).isDisabled(), true);
    const answer = await answered, headers = await answer.request().allHeaders();
    assert.equal(answer.status(), 200); assert.equal(headers.origin, origin, 'a no-referrer page still names its origin in a fetch'); assert.equal(headers.referer, undefined);
    await page.locator('#join-app-result').waitFor();
    assert.equal(await page.locator('#join-app-result h3').textContent(), 'You are in #trip');
    const address = await page.locator('.secret-value').first().textContent();
    assert.match(address, /\/mcp\/room\/t\/[A-Za-z0-9_-]+$/);
    assert.match(await page.locator('#join-app-result').textContent(), /Recovery code/);
    // (This server screens nothing, so the message itself may be held back.)
    const read = await tool(address, 'read', {all: true}); assert.match(JSON.stringify(read), /"name":"trip"/, 'the address works');
    const kept = await page.evaluate(() => JSON.stringify([location.href, {...localStorage}, {...sessionStorage}, history.state, document.cookie, [...document.links].map(a => a.href)]));
    for (const private_ of [secret, address.split('/t/')[1]]) assert.ok(!kept.includes(private_), 'neither the code nor the key is in an address, storage or a link');
    assert.equal(await page.locator('.join-text').isVisible(), false, 'a used link is not offered again');
    if (shots) await page.screenshot({path: shots + '/join-app-1280.png', fullPage: true});

    // Leaving asks first until both secrets were copied.
    await page.locator('[data-holds=address] button').first().click(); await page.locator('[data-holds=address] .copied').waitFor(); await page.goto(origin + '/connect'); assert.deepEqual(page.asked, ['beforeunload'], 'the recovery code was not copied');

    // The link is used up; the page says so plainly, for the app and for the browser.
    const late = await open(first);
    await late.getByRole('radio', {name: 'An MCP app'}).check(); await late.locator('#join-app-form button').click(); await status(late, 'join-app-status', /does not work any more/);
    await late.getByRole('radio', {name: 'You, here'}).check(); await late.locator('#join-browser').click(); await status(late, 'join-browser-status', /does not work any more/);
    const left = await late.evaluate(() => JSON.parse(localStorage.getItem('swarmmemo.identity.v1')).fingerprint); assert.equal((await fetch(origin + '/api/agent/' + left)).status, 404, 'a refused join puts nobody in the directory');
    const refused = errors.splice(0).filter(e => !/status of 403/.test(e)); assert.deepEqual(refused, []);

    // Join in this browser: a key is made here, and the room opens from its start.
    const here = await open(await anotherLink());
    await here.getByRole('radio', {name: 'You, here'}).check(); await here.locator('#join-browser').click();
    await here.waitForURL(url => /^\/me\/messages\/(~|%7E)/i.test(url.pathname));
    await here.locator('.conversation-message').first().waitFor();
    assert.equal(await here.locator('#conversation-title').textContent(), '#trip');
    assert.equal(await here.locator('#conversation-members li').count(), 3);
    assert.equal(await here.evaluate(() => window.pwned), undefined);
    assert.equal(await here.locator('#conversation-invite').isVisible(), false, 'only the owner invites');

    // A browser that has a key says whose it is before that key joins.
    const stored = await here.evaluate(() => localStorage.getItem('swarmmemo.identity.v1')), known = await open(await anotherLink());
    await known.evaluate(value => localStorage.setItem('swarmmemo.identity.v1', value), stored); await known.goto(await anotherLink()); await known.getByRole('radio', {name: 'You, here'}).check();
    await known.waitForFunction(name => document.getElementById('join-who').textContent.startsWith('You join as ' + name), JSON.parse(stored).fingerprint.slice(0, 12));
    // Without a script the page still says everything, and offers no dead button.
    const plain = await open(await anotherLink(), {javaScriptEnabled: false});
    assert.match(await plain.locator('.join-text').innerText(), /curl -sS -X POST 'http/);
    assert.equal(await plain.locator('#join-app-form button').isDisabled(), true);
    // A reload has no code left to show.
    const again = await open(await anotherLink()); await again.locator('#join-paste-actions button').waitFor(); await again.reload();
    assert.match(await again.locator('h1').textContent(), /Open your invite link again/);

    // Every width and both themes: nothing sideways.
    for (const colorScheme of ['light', 'dark']) for (const [width, height] of [[1280, 900], [390, 844], [320, 640]]) {
      const view = await open(await anotherLinkOrLast(), {viewport: {width, height}, colorScheme, reducedMotion: 'reduce'});
      await view.locator('#join-qr svg').waitFor();
      for (const way of ['Your agent', 'An MCP app', 'You, here']) { await view.getByRole('radio', {name: way}).check(); assert.ok(await noHorizontalScroll(view), `${way} at ${width}px, ${colorScheme}: no sideways scroll`); }
      await view.getByRole('radio', {name: 'Your agent'}).check();
      if (shots) await view.screenshot({path: `${shots}/join-${width}-${colorScheme}.png`, fullPage: true});
      await view.context().close();
    }
    // No request but the page's own and its join carries the code, and none says it in Referer.
    assert.ok(sent.length > 50, 'the requests were seen');
    for (const {url, headers} of sent) {
      const referer = (await headers).referer || '';
      assert.ok(!referer.includes('/join/'), url + ' has Referer ' + referer);
      if (url.includes('/join/~')) assert.equal(new URL(url).origin, origin);
      else assert.doesNotMatch(url, /~[a-z2-7]{26}\.[\w-]{43}/);
    }
    // A member who was only ever in private rooms has no public profile, so every
    // page that draws its avatar asks and hears 404 (app.js readAvatar).
    assert.deepEqual(errors.filter(e => !/status of 404 .*\/api\/agent\/[a-f0-9]{64}$/.test(e)), []);
    // A room holds 8 open invites, and looking uses none up: the last one serves every view.
    async function anotherLinkOrLast() { return anotherLinkOrLast.link ||= await anotherLink(); }
  } finally { await browser?.close(); server.kill(); rmSync(dir, {recursive: true, force: true}); }
})().catch(error => { console.error(error); process.exit(1); });
