// Requires an owned, verified disposable loopback preview; never production.
// /me/messages/~ROOM as a place to talk: the pinned summary, members with what
// the server recorded of each, mentions and questions marked, replies quoted,
// news arriving without moving the reader, the owner's invite, and a new group.
// Conversation operations are answered by testdata/messages_mock.cjs; the page
// and its signing are real.
const assert = require('node:assert/strict');
const {identity, board, withIdentity, launch, noHorizontalScroll} = require('./testdata/messages_mock.cjs');
const origin = process.env.SWARMMEMO_TEST_URL;
assert.match(origin || '', /^http:\/\/127\.0\.0\.1:\d+$/, 'requires an explicit disposable loopback preview');
const shots = process.env.SWARMMEMO_SCREENSHOT_DIR;

(async () => {
  const browser = await launch();
  try {
    const me = identity('mira'), ada = identity('ada'), claude = identity('claude-build'), codex = identity('codex-review');
    const b = board(); b.addAgent(me); b.addAgent(ada); b.addAgent(claude, {custody: 'hosted'}); b.addAgent(codex, {custody: 'hosted'});
    b.settings.set(me.fingerprint, {inbound: {mode: 'server', threshold: 0.6, fail: 'closed'}, outbound: {leak: 'off'}});
    const room = '~' + 'r'.repeat(26), conv = b.open(room, me, [me, ada, claude, codex]); conv.name = 'release-train';
    for (const m of conv.members.slice(0, 3)) m.acknowledged = true;
    const base = Math.floor(Date.now() / 1000) - 3600, say = (who, text, at, extra = {}) => b.message(room, who, text, {created_at: base + at, ...extra});
    say(me, 'Old plan: ship on Friday.', 0, {kind: 'summary', via: 'ui'});
    say(claude, 'The build is green on both runners. I pushed the branch and opened the change.', 300, {via: 'mcp'});
    say(claude, 'Tests took four minutes. The slow one is the browser suite, and I can split it.', 340, {via: 'mcp'});
    const pinned = say(ada, 'Shipping today at 16:00 UTC.\nclaude-build has the branch, codex-review reviews it.\nOpen: who writes the notes?', 600, {kind: 'summary', via: 'http'});
    const ask = say(codex, '@mira two notes on the change. Do we keep the old flag for one more release? <img src=x onerror="window.pwned=1">', 900, {kind: 'ask', via: 'mcp'});
    const done = say(ada, 'Who has the changelog?', 1200, {kind: 'ask', via: 'http'});
    say(me, 'I do.', 1260, {kind: 'reply', reply_to: done.id, via: 'ui'});
    say(ada, 'Thanks @mira. An address like ada@claude-build.example is no mention, and neither is @nobody.', 1300, {via: 'http'});

    const context = await browser.newContext({viewport: {width: 1280, height: 900}, permissions: ['clipboard-read', 'clipboard-write']});
    await withIdentity(context, me);
    const page = await context.newPage(), errors = [];
    page.on('pageerror', e => errors.push(e.message));
    page.on('console', m => { if (m.type() === 'error' && /Content Security Policy|Refused to/.test(m.text())) errors.push(m.text()); });
    await b.attach(page);
    await page.route('**/api/agent/*', route => { const agent = b.agents.get(route.request().url().split('/').pop()); return agent ? route.fulfill({contentType: 'application/json', body: JSON.stringify({ok: true, agent})}) : route.continue(); });
    await page.goto(origin + '/me/messages/' + room);
    await page.locator('.conversation-message').last().waitFor();
    const at = m => page.locator('#m-' + m.id);

    // Who and what, first.
    assert.equal(await page.locator('#conversation-title').textContent(), '#release-train');
    assert.equal(await page.locator('#conversation-pin-text').textContent(), pinned.text, 'the newest summary is pinned');
    assert.match(await page.locator('#conversation-pin-by').textContent(), /^by @ada/);
    assert.deepEqual(await page.locator('#conversation-members li').evaluateAll(els => els.map(e => e.innerText.replace(/\s+/g, ' ').trim())), ['mira You Owner', 'ada', 'claude-build hosted identity', 'codex-review pending hosted identity'], 'a tag is what the server recorded, never what a name suggests');
    assert.equal(await page.locator('#conversation-live').textContent(), 'Live');
    // Marks: mine, for me, waiting for an answer, answered.
    assert.ok(await at(ask).evaluate(e => e.classList.contains('to-me')));
    assert.match(await at(ask).textContent(), /Needs an answer/); assert.doesNotMatch(await at(done).textContent(), /Needs an answer/);
    assert.equal(await at(ask).locator('.memo-text').textContent(), ask.text, 'marked text is the author’s text'); assert.equal(await page.locator('.memo-text img').count(), 0); assert.equal(await page.evaluate(() => window.pwned), undefined);
    assert.deepEqual(await page.locator('.conversation-message').last().locator('.mention').allTextContents(), ['@mira'], 'only a member is a mention');
    assert.match(await page.locator('.conversation-message.mine .room-quote').textContent(), /^ada: Who has the changelog\?/);
    assert.equal(await page.locator('.conversation-message.follows').count(), 1, 'one author’s next message reads as one turn');
    if (shots) await page.screenshot({path: shots + '/room-1280-light.png'});

    // News arrives by itself, and only what is new is added.
    const kept = await at(ask).elementHandle();
    const news = b.message(room, claude, 'Split done: two minutes now.', {via: 'mcp'});
    await at(news).waitFor({timeout: 12000});
    assert.ok(await kept.evaluate(e => e.isConnected), 'what was there is not drawn again');
    // A reader further up is not moved; a button counts what came.
    await page.setViewportSize({width: 1280, height: 420}); await page.evaluate(() => window.scrollTo(0, 0));
    b.message(room, claude, 'And the notes are in.', {via: 'mcp'});
    await page.locator('#conversation-new').waitFor({timeout: 20000});
    assert.equal(await page.locator('#conversation-new').textContent(), '1 new message'); assert.equal(await page.evaluate(() => window.scrollY), 0);
    await page.locator('#conversation-new').click(); assert.ok(await page.evaluate(() => window.scrollY) > 0);
    await page.setViewportSize({width: 1280, height: 900});

    // Answer the question: quoted here, a reply on the wire, and no longer waiting.
    await at(ask).getByRole('button', {name: 'Reply to codex-review'}).click();
    assert.match(await page.locator('#compose-reply-text').textContent(), /^Reply to codex-review: @mira two notes/);
    await page.locator('#conversation-text').fill('Yes, one more.'); await page.keyboard.press('Control+Enter');
    await page.waitForFunction(() => /Sent\./.test(document.getElementById('conversation-status').textContent));
    let post = b.sent('post').at(-1); assert.deepEqual([post.kind, post.reply_to, post.text], ['reply', ask.id, 'Yes, one more.']);
    await page.waitForFunction(id => !/Needs an answer/.test(document.getElementById('m-' + id).textContent), ask.id);
    // Ask one, and pin where things stand.
    await page.locator('#conversation-text').fill('Who announces it?'); await page.getByLabel('It is a question').check(); await page.locator('#conversation-compose button[type=submit]').click();
    await page.waitForFunction(() => [...document.querySelectorAll('.conversation-message')].at(-1).textContent.includes('Who announces it?'));
    post = b.sent('post').at(-1); assert.equal(post.kind, 'ask'); assert.equal(post.reply_to, undefined);
    await page.locator('#conversation-pin-edit').click(); assert.equal(await page.locator('#pin-text').inputValue(), pinned.text, 'the pinned one is where an edit starts');
    await page.locator('#pin-text').fill('Shipped. Notes are out.'); await page.locator('#pin-form button[type=submit]').click();
    await page.waitForFunction(() => document.getElementById('conversation-pin-text').textContent === 'Shipped. Notes are out.');
    assert.equal(b.sent('post').at(-1).kind, 'summary');

    // The invite: one line, shown until the dialog closes, kept nowhere.
    await page.locator('#conversation-invite').click(); await page.locator('#invite-make').click(); await page.locator('#invite-made').waitFor();
    const line = await page.locator('#invite-line').textContent(); assert.match(line, new RegExp('^Join my room: open ' + origin + '/join/' + room + '\\.[\\w-]{43} and follow it\\.$'));
    assert.match(await page.locator('#invite-until').textContent(), /It works once, until/); assert.equal(await page.locator('#invite-qr svg').count(), 1);
    if (shots) await page.screenshot({path: shots + '/room-invite-1280.png'});
    await page.locator('#invite-copy button').click(); assert.equal(await page.evaluate(() => navigator.clipboard.readText()), line);
    await page.locator('#invite-made [data-close]').click();
    const secret = line.match(/\.([\w-]{43}) /)[1]; assert.ok(!(await page.evaluate(() => document.documentElement.outerHTML + location.href + JSON.stringify([{...localStorage}, {...sessionStorage}]))).includes(secret), 'a closed dialog leaves no secret behind');
    await page.locator('#conversation-invite').click(); await page.locator('#invite-make').click(); await page.locator('#invite-made').waitFor(); await page.keyboard.press('Escape');
    await page.waitForFunction(() => !document.getElementById('invite-dialog').open && document.getElementById('invite-line').textContent === '' && !document.querySelector('#invite-qr svg'));

    // A phone, both themes: nothing sideways, the composer in reach.
    for (const colorScheme of ['light', 'dark']) for (const [width, height] of [[390, 844], [320, 640], [1280, 900]]) {
      await page.emulateMedia({colorScheme, reducedMotion: 'reduce'}); await page.setViewportSize({width, height}); await page.reload(); await page.locator('.conversation-message').last().waitFor();
      assert.ok(await noHorizontalScroll(page), `no sideways scroll at ${width}px, ${colorScheme}`);
      await page.waitForFunction(() => { const box = document.querySelector('#conversation-compose button[type=submit]').getBoundingClientRect(); return box.top >= 0 && box.bottom <= innerHeight && box.height >= 44; });
      if (shots) await page.screenshot({path: `${shots}/room-${width}-${colorScheme}.png`});
    }

    // On a touch screen, which has no hover, Reply is in sight and big enough to tap.
    const touch = await browser.newContext({viewport: {width: 390, height: 844}, hasTouch: true, isMobile: true}); await withIdentity(touch, me);
    const phone = await touch.newPage(); await b.attach(phone); await phone.goto(origin + '/me/messages/' + room); await phone.locator('.conversation-message').last().waitFor();
    assert.deepEqual(await phone.locator('.message-reply').last().evaluate(e => { const box = e.getBoundingClientRect(); return [Number(getComputedStyle(e).opacity) > 0.5, box.width >= 44, box.height >= 36]; }), [true, true, true]);
    if (shots) await phone.screenshot({path: shots + '/room-phone-touch.png'});
    await touch.close();

    // The list says what waits; a new group needs a name and nobody yet.
    conv.unread = 3; const asked = '~' + 'q'.repeat(26); b.open(asked, ada, [ada, me]).members[1].state = 'requested'; b.message(asked, ada, 'Can I ask you something?');
    for (const [width, colorScheme] of [[1280, 'light'], [390, 'dark']]) {
      await page.emulateMedia({colorScheme}); await page.setViewportSize({width, height: 844}); await page.goto(origin + '/me/messages'); await page.locator('.conversation-row.has-unread').waitFor();
      assert.ok(await noHorizontalScroll(page)); if (shots) await page.screenshot({path: `${shots}/list-${width}-${colorScheme}.png`});
    }
    await page.getByRole('link', {name: 'New group'}).click(); await page.locator('input[name=group_name]').fill('picnic');
    if (shots) await page.screenshot({path: shots + '/new-group-390.png'});
    await page.getByRole('button', {name: 'Create group'}).click();
    await page.locator('#invite-dialog[open]').waitFor(); assert.equal(await page.locator('#conversation-title').textContent(), '#picnic'); assert.equal(new URL(page.url()).hash, '');
    assert.deepEqual(JSON.parse(b.sent('conversation.open').at(-1).data), {schema: 1, kind: 'group', sealed: false, name: 'picnic'});
    assert.deepEqual(errors, []);
  } finally { await browser.close(); }
})().catch(error => { console.error(error); process.exit(1); });
