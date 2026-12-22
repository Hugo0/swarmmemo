// Requires an owned, verified disposable loopback preview; never production.
// /me/messages/~ROOM when things go wrong or come late: a long room is whole and
// in order, news is never skipped, and a send, an upload, a pin or a new group
// whose answer is lost or slow happens once and loses no draft. Conversation
// operations are answered by testdata/messages_mock.cjs, which pages as the
// board does; the page and its signing are real.
const assert = require('node:assert/strict');
const crypto = require('node:crypto');
const {identity, board, withIdentity, launch} = require('./testdata/messages_mock.cjs');
const origin = process.env.SWARMMEMO_TEST_URL;
assert.match(origin || '', /^http:\/\/127\.0\.0\.1:\d+$/, 'requires an explicit disposable loopback preview');

(async () => {
  const browser = await launch();
  const cases = [], lost = new Set(), only = new RegExp(process.env.SWARMMEMO_TEST_CASES || ''); // A pattern runs only the cases it names.
  // Each case has a board and a browser of its own, so they run side by side.
  const test = (name, run) => only.test(name) && cases.push(async () => {
    const me = identity('mira'), ada = identity('ada'), bob = identity('bob'), b = board(), errors = [];
    for (const id of [me, ada, bob]) b.addAgent(id);
    b.settings.set(me.fingerprint, {inbound: {mode: 'server', threshold: 0.6, fail: 'closed'}, outbound: {leak: 'off'}});
    const context = await browser.newContext({viewport: {width: 1100, height: 800}}); await withIdentity(context, me);
    context.setDefaultTimeout(12000); const page = await context.newPage(), urls = []; page.on('pageerror', e => errors.push(e.message)); page.on('request', r => urls.push(r.url())); await b.attach(page);
    const open = async (kind = 'group', options = {}) => { const room = '~' + crypto.randomBytes(16).toString('hex').replace(/[^a-f2-7]/g, 'z').slice(0, 26), conv = b.open(room, me, kind === 'dm' ? [me, ada] : [me, ada, bob], {kind, ...options}); for (const m of conv.members) m.acknowledged = true; return {room, conv, go: async () => { await page.goto(origin + '/me/messages/' + room); await page.waitForFunction(() => document.getElementById('conversation-title').textContent !== '…'); }}; };
    const status = pattern => page.waitForFunction(source => new RegExp(source).test(document.getElementById('conversation-status').textContent), pattern.source);
    const texts = () => page.locator('.conversation-message .memo-text').allTextContents();
    // The next answer to an operation: handled by the board, then lost or slow on its way back.
    const lose = operation => page.route('**/v1/command', async (route, request) => { const c = request.postDataJSON(); if (c?.operation !== operation || lost.has(operation + name)) return route.fallback(); lost.add(operation + name); b.handle(c); await route.abort(); });
    const slow = (operation, ms) => page.route('**/v1/command', async (route, request) => { if (request.postDataJSON()?.operation === operation) await new Promise(r => setTimeout(r, ms)); return route.fallback(); });
    // The same, held until the test lets it go: what must be true meanwhile does not hang on a clock.
    const held = async operation => { let release; const gate = new Promise(done => { release = done; }); await page.route('**/v1/command', async (route, request) => { if (request.postDataJSON()?.operation === operation) await gate; return route.fallback(); }); return release; };
    try { await run({held, page, b, me, ada, bob, open, status, texts, lose, slow, urls}); assert.deepEqual(errors, []); }
    catch (error) { error.message = name + ': ' + error.message; throw error; }
    finally { await context.close(); }
  });
  const range = (from, to) => Array.from({length: to - from + 1}, (_, i) => 'n' + (from + i));

  test('a room of 160 messages is whole', async ({page, b, ada, open, texts}) => {
    const r = await open(); b.message(r.room, ada, 'Where it began.', {kind: 'summary'}); for (const n of range(2, 160)) b.message(r.room, ada, n);
    await r.go(); await page.waitForFunction(() => document.querySelectorAll('.conversation-message').length === 160);
    assert.deepEqual(await texts(), ['Where it began.', ...range(2, 160)]); assert.equal(await page.locator('#conversation-more').isHidden(), true);
    assert.equal(await page.locator('#conversation-pin-text').textContent(), 'Where it began.', 'an old summary is still the pinned one');
  });
  test('a very long room shows its gap, and fills it', async ({page, b, ada, open, texts}) => {
    const r = await open(); for (const n of range(1, 620)) b.message(r.room, ada, n, n === 'n450' ? {kind: 'summary'} : {});
    await r.go(); await page.waitForFunction(() => document.querySelectorAll('.conversation-message').length === 500);
    assert.deepEqual(await texts(), [...range(1, 400), ...range(521, 620)]);
    assert.equal(await page.locator('#conversation-pin-text').textContent(), 'n450', 'a summary in the gap is found');
    assert.deepEqual(await page.evaluate(() => { const gap = document.getElementById('conversation-more'); return [gap.hidden, gap.previousElementSibling.querySelector('.memo-text').textContent, gap.nextElementSibling.querySelector('.memo-text').textContent]; }), [false, 'n400', 'n521']);
    b.message(r.room, ada, 'n621'); await page.waitForFunction(() => document.querySelectorAll('.conversation-message').length === 501, null, {timeout: 12000});
    await page.locator('#conversation-more').click(); await page.waitForFunction(() => document.querySelectorAll('.conversation-message').length === 621);
    assert.deepEqual(await texts(), range(1, 621)); assert.equal(await page.locator('#conversation-more').isHidden(), true);
  });
  test('an encrypted send skips nothing that came before it', async ({page, b, ada, open, status}) => {
    b.publishSealKey(ada, crypto.randomBytes(32)); const r = await open('dm', {sealed: true}); await r.go();
    await page.waitForFunction(() => !document.getElementById('conversation-compose').hidden);
    // One who joined with no encryption key publishes one on opening, not on a first send.
    for (let i = 0; !b.sent('identity.link').length; i++) { assert.ok(i < 50, 'no key was published'); await page.waitForTimeout(100); }
    for (let i = 0; i < 230; i++) b.message(r.room, ada, 'sealed.0.' + i, {sealed: true, format: 'sealed'});
    await page.locator('#conversation-text').fill('after them'); await page.locator('#conversation-compose button[type=submit]').click(); await status(/^Sent\./);
    await page.waitForFunction(() => document.querySelectorAll('.conversation-message').length === 231); assert.equal(b.sent('post').length, 1);
  });
  test('a message that was withheld from a request takes its place', async ({page, b, ada, bob, me, open, texts}) => {
    const r = await open(); b.message(r.room, ada, 'one'); const between = b.message(r.room, bob, 'two'); b.message(r.room, ada, 'three');
    const mine = r.conv.members.find(m => m.agent === me.fingerprint); mine.state = 'requested';
    const all = r.conv.messages; b.overrides.set('conversation.get', () => { r.conv.messages = mine.state === 'requested' ? all.filter(m => m !== between) : all; return null; });
    await r.go(); await page.locator('.conversation-message').nth(1).waitFor(); assert.deepEqual(await texts(), ['one', 'three']);
    r.conv.messages = all; await page.getByRole('button', {name: 'Accept'}).click(); await page.waitForFunction(() => document.querySelectorAll('.conversation-message').length === 3);
    assert.deepEqual(await texts(), ['one', 'two', 'three']);
  });
  test('two presses send once, and the next draft is safe', async ({page, b, open, held, status}) => {
    const r = await open(); await r.go(); const release = await held('post'), text = page.locator('#conversation-text');
    await text.fill('First'); await text.press('Control+Enter'); await text.press('Control+Enter'); assert.equal(await text.evaluate(e => e.readOnly), true, 'what is on its way cannot change');
    await page.keyboard.type('x'); assert.equal(await text.inputValue(), 'First'); release(); await page.waitForFunction(() => document.getElementById('conversation-text').value === ''); await text.pressSequentially('Second');
    await status(/^Sent\./); assert.equal(await text.inputValue(), 'Second'); assert.deepEqual(b.sent('post').map(c => c.text), ['First']);
  });
  test('sent is sent, though it cannot be read back', async ({page, b, open, status}) => {
    const r = await open(); await r.go(); let broken = false; await page.route('**/v1/command', route => broken && route.request().postDataJSON()?.operation === 'conversation.get' ? route.abort() : route.fallback());
    await page.locator('#conversation-text').fill('Once'); broken = true; await page.locator('#conversation-compose button[type=submit]').click();
    await status(/^Sent\. The conversation could not be read again just now/); assert.equal(await page.locator('#conversation-text').inputValue(), ''); assert.equal(await page.locator('#conversation-live').textContent(), 'Reconnecting'); assert.equal(b.sent('post').length, 1);
  });
  test('a lost answer to a post with a file: the same command again, one upload', async ({page, b, open, lose, status}) => {
    const r = await open(); await r.go(); await lose('post'); await page.locator('.attachment-control summary').click();
    await page.locator('input[name=files]').setInputFiles({name: 'notes.txt', mimeType: 'text/plain', buffer: Buffer.from('notes')}); await page.locator('#conversation-text').fill('With a file');
    const send = page.locator('#conversation-compose button[type=submit]'); await send.click(); await status(/Could not reach the board/); assert.equal(await page.locator('#conversation-text').inputValue(), 'With a file');
    await send.click(); await status(/^Sent\./); const posts = b.sent('post'); assert.equal(b.sent('blob.put').length, 1); assert.equal(posts.length, 2); assert.deepEqual(posts[0], posts[1], 'byte for byte the same signed command');
  });
  test('a long message is whole, at any width', async ({page, b, ada, open}) => {
    const r = await open(), long = Array.from({length: 90}, (_, i) => 'Line ' + i + ' of a long message that goes on for a while.').join('\n'), m = b.message(r.room, ada, long); await r.go(); await page.locator('#m-' + m.id).waitFor();
    for (const width of [1100, 700, 390, 333]) {
      await page.setViewportSize({width, height: 800}); await page.waitForTimeout(150);
      assert.deepEqual(await page.locator('#m-' + m.id).evaluate(e => { const t = e.querySelector('.memo-text'); return [t.scrollHeight - t.clientHeight <= 1, t.textContent.length, e.querySelectorAll('.memo-preview-toggle').length]; }), [true, long.length, 0]);
    }
  });
  // ---- what a security review found (2026-12-22)
  // Ada's encryption key and one epoch, wrapped for whoever has a key by now.
  const sealing = async (b, ada) => {
    const seal = await import('./assets/seal.js'), pair = await seal.generateKeyPair(); b.publishSealKey(ada, pair.publicKey);
    return {seal, rotate: async conv => {
      const key = seal.newEpochKey(), members = conv.members.map(m => ({agent: m.agent, x25519: b.agents.get(m.agent).seal_key.x25519}));
      const answer = b.handle(ada.sign({operation: 'conversation.seal', room: conv.room, data: await seal.rotationData(key, conv.room, conv.seal_epoch + 1, conv.member_epoch, members)}).command);
      assert.equal(answer.status, 200, JSON.stringify(answer.body)); return {key, epoch: conv.seal_epoch};
    }};
  };
  const published = async (page, b, me) => { for (let i = 0; !b.agents.get(me.fingerprint).seal_key; i++) { assert.ok(i < 80, 'no key was published'); await page.waitForTimeout(100); } };
  test('nothing written while the room gets ready leaves in clear', async ({page, b, ada, open, slow, status, urls}) => {
    await sealing(b, ada); const r = await open('dm', {sealed: true}); await slow('identity.link', 1500); await page.goto(origin + '/me/messages/' + r.room);
    await page.locator('#conversation-text').waitFor(); await page.locator('#conversation-text').fill('the blue folder'); await page.locator('#conversation-compose button[type=submit]').click(); await status(/^Sent\./);
    assert.deepEqual(urls.filter(u => /blue/.test(decodeURIComponent(u))), []); assert.equal(new URL(page.url()).search, '');
    assert.equal(b.sent('identity.link').length, 1, 'one key, though two asked for it'); const [post] = b.sent('post'); assert.equal(b.sent('post').length, 1); assert.match(post.text, /^sealed1\./); assert.ok(!JSON.stringify(b.log).includes('blue'));
  });
  test('no form for private text can send itself', async ({page, open, urls}) => {
    // As if the script had not run yet, or had failed: the shell alone, its forms shown.
    const r = await open(); await page.route('**/assets/messages.js*', route => route.abort());
    for (const [path, form] of [['/me/messages/' + r.room, 'conversation-compose'], ['/me/messages/new', 'new-conversation-form'], ['/me/messages/new?group=1', 'new-conversation-form']]) {
      await page.goto(origin + path); const before = page.url();
      await page.evaluate(id => { for (let e = document.getElementById(id); e; e = e.parentElement) e.hidden = false; const form = document.getElementById(id); for (const field of form.querySelectorAll('textarea')) field.value = 'the blue folder'; form.requestSubmit(); }, form); await page.waitForTimeout(300);
      assert.equal(page.url(), before, form); assert.deepEqual(urls.filter(u => /blue/.test(decodeURIComponent(u))), []);
    }
  });
  test('a malformed message stops neither the page nor the composer', async ({page, b, me, ada, open, status, texts}) => {
    const s = await sealing(b, ada), r = await open('dm', {sealed: true}); await r.go(); await published(page, b, me); const {key, epoch} = await s.rotate(r.conv);
    for (const body of [{schema: 1, text: 'one', files: [null]}, {schema: 1, text: 'two', files: [{blob: 7, name: {}}, 'x']}, {schema: 1, text: 'three'}]) b.message(r.room, ada, await s.seal.seal(key, 'swarmmemo.com', r.room, epoch, ada.fingerprint, new TextEncoder().encode(JSON.stringify(body))), {sealed: true, format: 'sealed'});
    b.message(r.room, ada, 'readable, so not from a member', {kind: 'summary'});
    await page.reload(); await page.waitForFunction(() => document.querySelectorAll('.conversation-message').length === 4); assert.deepEqual(await texts(), ['one', 'two', 'three']);
    assert.match(await page.locator('.conversation-message').last().textContent(), /This message is not encrypted/); assert.doesNotMatch(await page.locator('#main').innerText(), /readable, so not/);
    await page.locator('#conversation-text').fill('still here'); await page.locator('#conversation-compose button[type=submit]').click(); await status(/^Sent\./); assert.match(b.sent('post').at(-1).text, /^sealed1\./);
  });
  test('a room opened from a link is screened before it is read', async ({page, b, me, open}) => {
    b.settings.delete(me.fingerprint); const r = await open(); await r.go(); const order = b.log.map(c => c.operation), policy = b.log.find(c => c.operation === 'messaging.policy.set');
    assert.equal(JSON.parse(policy.data).inbound.mode, 'server'); assert.ok(order.indexOf('messaging.policy.set') < order.indexOf('conversation.get'), order.join(' ')); assert.match(await page.locator('#messages-app > .notice').textContent(), /screened on the SwarmMemo server/);
  });
  test('long runs of punctuation do not hold the page', async ({page, b, ada, open}) => {
    // Against the same length of ordinary text, on this machine as busy as it is.
    const took = async filler => { const r = await open(); for (let i = 0; i < 40; i++) b.message(r.room, ada, '@a' + filler.repeat(16000) + 'b', {kind: 'ask'}); const from = Date.now(); await r.go(); await page.waitForFunction(() => document.querySelectorAll('.conversation-message').length === 40, null, {timeout: 60000}); return Date.now() - from; };
    const plain = await took('c'), dashes = await took('-'); assert.ok(dashes < 4 * plain + 1000, dashes + ' ms, and ' + plain + ' ms for ordinary text');
  });
  test('a member called you is not the reader', async ({page, b, open}) => {
    const you = identity('you'); b.addAgent(you); const r = await open(); r.conv.members.push({agent: you.fingerprint, handle: 'you', custody: 'self', state: 'active', role: 'member', acknowledged: true}); b.message(r.room, you, 'I am in charge.', {kind: 'summary'}); await r.go(); await page.locator('#conversation-pin').waitFor();
    assert.match(await page.locator('#conversation-pin-by').textContent(), /^by @you /); assert.deepEqual(await page.locator('#conversation-members li').evaluateAll(els => els.map(e => e.innerText.replace(/\s+/g, ' ').trim())), ['mira You Owner', 'ada', 'bob', 'you']);
  });
  // ---- what a second review of the rewritten sending and reading found
  test('accepting a request hides nothing its preview had shown', async ({page, b, ada, bob, me, open, texts}) => {
    const r = await open(); for (let i = 1; i <= 900; i++) b.message(r.room, [1, 2, 450].includes(i) ? ada : bob, 'n' + i);
    const mine = r.conv.members.find(m => m.agent === me.fingerprint), all = r.conv.messages; mine.state = 'requested';
    b.overrides.set('conversation.get', () => { r.conv.messages = mine.state === 'requested' ? all.filter(m => m.author === ada.fingerprint) : all; return null; });
    await r.go(); await page.locator('.conversation-message').nth(2).waitFor(); assert.deepEqual(await texts(), ['n1', 'n2', 'n450']); r.conv.messages = all;
    await page.getByRole('button', {name: 'Accept'}).click(); await page.waitForFunction(() => document.querySelectorAll('.conversation-message').length === 500); assert.deepEqual(await texts(), [...range(1, 400), ...range(801, 900)], 'the gap is one gap');
    await page.locator('#conversation-more').click(); await page.waitForFunction(() => document.querySelectorAll('.conversation-message').length === 900); assert.deepEqual(await texts(), range(1, 900));
  });
  test('a pin between a lost answer and its retry changes nothing about the retry', async ({page, b, open, lose, status}) => {
    const r = await open(); await r.go(); await lose('post'); await page.locator('.attachment-control summary').click(); await page.locator('input[name=files]').setInputFiles({name: 'n.txt', mimeType: 'text/plain', buffer: Buffer.from('n')}); await page.locator('#conversation-text').fill('With a file');
    const send = page.locator('#conversation-compose button[type=submit]'); await send.click(); await status(/Could not reach the board/);
    await page.locator('#conversation-pin-edit').click(); await page.locator('#pin-text').fill('Where we are.'); await page.locator('#pin-form button[type=submit]').click(); await status(/^Pinned\./);
    await send.click(); await status(/^Sent\./); assert.equal(b.sent('blob.put').length, 1); assert.deepEqual(r.conv.messages.map(m => m.text).sort(), ['Where we are.', 'With a file']);
  });
  test('a new epoch between a lost answer and its retry sends nothing twice', async ({page, b, me, ada, open, lose, status}) => {
    const s = await sealing(b, ada), r = await open('dm', {sealed: true}); await r.go(); await published(page, b, me); await s.rotate(r.conv); await page.waitForTimeout(100); await lose('post');
    await page.locator('#conversation-text').fill('only once'); const send = page.locator('#conversation-compose button[type=submit]'); await send.click(); await status(/Could not reach the board/);
    r.conv.member_epoch++; await s.rotate(r.conv); await send.click(); await status(/^Sent\./); assert.equal(r.conv.messages.length, 1); const [one, two] = b.sent('post'); assert.equal(one.text, two.text);
  });
  test('a new conversation takes its form as it was, once', async ({page, b, slow, ada}) => {
    await page.goto(origin + '/me/messages/new?to=' + ada.fingerprint); await page.waitForFunction(() => window.SwarmSign); await slow('conversation.open', 800); await page.locator('#new-conversation-text').fill('First words'); await page.route('**/me/messages/~*', async route => { await new Promise(done => setTimeout(done, 700)); return route.continue(); });
    const start = page.locator('#new-conversation-form button[type=submit]'); await start.click(); assert.equal(await page.locator('#new-conversation-form').evaluate(f => f.inert), true);
    for (let i = 0; i < 12; i++) { await page.evaluate(() => document.getElementById('new-conversation-form')?.requestSubmit()).catch(() => {}); await page.waitForTimeout(100); }
    await page.waitForURL(url => /^\/me\/messages\/(~|%7E)/i.test(url.pathname)); assert.deepEqual(b.sent('post').map(c => c.text), ['First words']); assert.equal(b.sent('conversation.open').length, 1);
  });
  test('what was not shown is not marked read', async ({page, b, ada, open}) => {
    const far = await open(); far.conv.track = true; for (let i = 1; i <= 620; i++) b.message(far.room, ada, 'n' + i); const at = n => far.conv.messages[n - 1].sequence;
    await far.go(); await page.waitForFunction(() => document.querySelectorAll('.conversation-message').length === 500); for (let i = 0; i < 30 && far.conv.marked !== at(400); i++) await page.waitForTimeout(100); assert.equal(far.conv.marked, at(400), 'the gap is unread');
    const news = b.message(far.room, ada, 'n621'); await page.locator('#m-' + news.id).waitFor({timeout: 12000}); assert.equal(far.conv.marked, at(400), 'news past the gap does not mark it');
    await page.locator('#conversation-more').click(); await page.waitForFunction(() => document.querySelectorAll('.conversation-message').length === 621); for (let i = 0; i < 30 && far.conv.marked !== news.sequence; i++) await page.waitForTimeout(100); assert.equal(far.conv.marked, news.sequence);
    const near = await open(); near.conv.track = true; for (let i = 1; i <= 620; i++) b.message(near.room, ada, 'n' + i); near.conv.marked = near.conv.messages[600].sequence;
    await near.go(); await page.waitForFunction(() => document.querySelectorAll('.conversation-message').length === 500); for (let i = 0; i < 30 && near.conv.marked !== near.conv.messages[619].sequence; i++) await page.waitForTimeout(100); assert.equal(near.conv.marked, near.conv.messages[619].sequence, 'everything unread is on the newest page');
  });
  test('a held message is found again after the newest page has moved on', async ({page, b, ada, open, texts}) => {
    const r = await open(); for (let i = 1; i <= 620; i++) b.message(r.room, ada, i === 530 ? '' : 'n' + i, i === 530 ? {screen: {state: 'flag', withheld: true, categories: {injection: 0.9}}, revealText: 'n530', kind: 'summary'} : {});
    const held = r.conv.messages[529]; await r.go(); await page.locator('#m-' + held.id + ' .withheld').waitFor(); for (let i = 621; i <= 700; i++) b.message(r.room, ada, 'n' + i); await page.waitForFunction(() => document.querySelectorAll('.conversation-message').length === 580, null, {timeout: 12000});
    await page.locator('#m-' + held.id).getByRole('button', {name: 'Show anyway'}).click(); await page.locator('#m-' + held.id + ' .memo-text').waitFor(); assert.deepEqual(await texts(), [...range(1, 400), ...range(521, 700)], 'and only it');
    assert.equal(await page.locator('#conversation-pin-text').textContent(), 'n530', 'a summary shown on request is pinned');
  });
  test('a reset position is read again from the start, and keeps the draft', async ({page, b, ada, open, texts}) => {
    const r = await open(); b.message(r.room, ada, 'one'); await r.go(); await page.locator('.conversation-message').waitFor(); await page.locator('#conversation-text').fill('half a thought'); let refused = 0;
    b.overrides.set('conversation.get', c => c.cursor && c.cursor !== 'start' && !refused++ ? {status: 409, body: {ok: false, error: {code: 'cursor_reset', message: 'Start again.'}}} : null); b.message(r.room, ada, 'two');
    await page.waitForFunction(() => document.querySelectorAll('.conversation-message').length === 2, null, {timeout: 14000}); assert.equal(refused, 1); assert.deepEqual(await texts(), ['one', 'two']); assert.equal(await page.locator('#conversation-live').textContent(), 'Live'); assert.equal(await page.locator('#conversation-text').inputValue(), 'half a thought');
  });
  test('news moves neither the reader, the focus nor the title', async ({page, b, ada, open, slow}) => {
    const r = await open(); r.conv.name = 'plans'; for (let i = 1; i <= 620; i++) b.message(r.room, ada, 'n' + i); const inGap = r.conv.messages[449], answer = b.message(r.room, ada, 'as I said', {kind: 'reply', reply_to: inGap.id}); await r.go(); await page.locator('#m-' + answer.id).waitFor(); assert.match(await page.locator('#m-' + answer.id + ' .room-quote').textContent(), /an earlier message/);
    await page.waitForFunction(() => /#plans · SwarmMemo$/.test(document.title)); await page.evaluate(() => window.SwarmPage.refreshNotifications()); assert.match(await page.title(), /#plans · SwarmMemo$/);
    await slow('conversation.get', 1200); await page.waitForTimeout(5200); await page.evaluate(() => { document.getElementById('conversation-more').scrollIntoView({block: 'center'}); document.getElementById('conversation-more').focus(); }); const y = await page.evaluate(() => scrollY); b.message(r.room, ada, 'late news'); await page.locator('#conversation-new').waitFor({timeout: 15000});
    assert.ok(Math.abs(await page.evaluate(() => scrollY) - y) < 5, 'not scrolled'); assert.equal(await page.evaluate(() => document.activeElement.id), 'conversation-more');
    await page.locator('#conversation-more').click(); await page.waitForFunction(id => /n450/.test(document.querySelector('#m-' + id + ' .room-quote').textContent), answer.id);
  });
  test('a press inside a grouped message lands where it was aimed', async ({page, b, ada, open}) => {
    const r = await open(), id = 'f'.repeat(32); b.blobs.set(id, Buffer.from('notes').toString('base64url')); b.message(r.room, ada, 'First.'); const m = b.message(r.room, ada, 'And the file.', {attachments: [{id, filename: 'notes.txt', size: 5}]}); await r.go(); await page.locator('#m-' + m.id + '.follows').waitFor();
    const box = () => page.locator('#m-' + m.id + ' .attachment button').boundingBox(), before = await box(); await page.mouse.move(before.x + 8, before.y + before.height - 3); await page.mouse.down(); assert.deepEqual(await box(), before, 'nothing moves under the pointer');
    const saved = page.waitForEvent('download'); await page.mouse.up(); await saved; assert.equal(b.sent('blob.get').length, 1);
  });
  // ---- what the third review and the security check found
  test('one Send anyway sends one text', async ({page, b, me, open, status}) => {
    b.settings.get(me.fingerprint).outbound = {leak: 'patterns', hold: true}; const r = await open(); await r.go(); let release; const gate = new Promise(done => { release = done; });
    await page.route('**/leak-patterns.json*', async route => { await gate; return route.continue(); }); await page.reload(); await page.waitForFunction(() => document.getElementById('conversation-title').textContent !== '…');
    const secret = n => 'password' + ' = "' + 'hunter' + n + 'Zq8rT2vW9xK4mN' + '"'; await page.locator('#conversation-text').fill(secret(1)); await page.locator('#conversation-compose button[type=submit]').click();
    await page.locator('#conversation-pin-edit').click(); await page.locator('#pin-text').fill(secret(2)); await page.locator('#pin-form button[type=submit]').click(); release();
    const dialog = page.locator('#leak-hold[open]'); await dialog.waitFor(); await dialog.locator('button[value=send]').click(); await dialog.waitFor(); await page.waitForTimeout(200); assert.equal(b.sent('post').length <= 1, true, 'the second text is asked about by itself');
    await dialog.locator('button[value=edit]').click(); await page.waitForFunction(() => document.getElementById('pin-dialog').open); assert.deepEqual(b.sent('post').map(c => c.text), [secret(1)]);
  });
  test('a server error while a group opens is one group', async ({page, b}) => {
    await page.goto(origin + '/me/messages/new?group=1'); await page.waitForFunction(() => window.SwarmSign); await page.locator('input[name=group_name]').fill('picnic'); let first = true;
    await page.route('**/v1/command', async route => { const c = route.request().postDataJSON(); if (c?.operation !== 'conversation.open' || !first) return route.fallback(); first = false; b.handle(c); await route.fulfill({status: 500, contentType: 'application/json', body: JSON.stringify({ok: false, error: {code: 'internal', message: 'Request failed.'}})}); });
    const create = page.getByRole('button', {name: 'Create group'}); await create.click(); await page.waitForFunction(() => /Request failed/.test(document.getElementById('new-conversation-status').textContent)); b.overrides.set('conversation.open', () => ({status: 409, body: {ok: false, error: {code: 'room_exists', message: 'Taken.'}}}));
    await create.click(); await page.waitForURL(url => /^\/me\/messages\/(~|%7E)/i.test(url.pathname)); assert.equal(b.conversations.size, 1);
  });
  test('opening an encrypted room lists nobody, and a key that is not the member’s is refused', async ({page, b, me, ada, open, status}) => {
    b.agents.delete(me.fingerprint); await sealing(b, ada); const r = await open('dm', {sealed: true}); await r.go(); for (let i = 0; !b.sent('identity.link').length; i++) { assert.ok(i < 80); await page.waitForTimeout(100); }
    assert.equal(b.sent('agent.register').length, 0); const other = identity('mallory'); b.addAgent(other); await sealing(b, other); const real = b.agents.get(ada.fingerprint);
    b.agents.set(ada.fingerprint, {...b.agents.get(other.fingerprint), id: ada.fingerprint, handle: 'ada'}); await page.locator('#conversation-text').fill('for ada alone'); await page.locator('#conversation-compose button[type=submit]').click();
    await status(/another key for|no sealing key/); assert.equal(b.sent('post').length, 0); assert.equal(b.sent('conversation.seal').length, 0); b.agents.set(ada.fingerprint, real);
    await page.locator('#conversation-compose button[type=submit]').click(); await status(/^Sent\./); assert.match(b.sent('post')[0].text, /^sealed1\./);
  });
  test('a room that turns encrypted takes nothing written before', async ({page, b, ada, open, status}) => {
    // The board's own signature says the room is not encrypted; later the creator's says it is.
    b.publishSealKey(ada, crypto.randomBytes(32)); const r = await open('dm', {sealed: true}), created = r.conv.created; r.conv.sealed = false; r.conv.created = opened(identity('board'), r.room, false); await r.go();
    b.overrides.set('post', () => ({status: 503, body: {ok: false, error: {code: 'busy', message: 'The server is busy.'}}})); await page.locator('#conversation-text').fill('in the open'); const send = page.locator('#conversation-compose button[type=submit]'); await send.click(); await status(/busy/); const before = b.sent('post').length;
    b.overrides.delete('post'); r.conv.sealed = true; r.conv.created = created; await page.waitForFunction(() => document.getElementById('conversation-live').textContent === 'Reconnecting', null, {timeout: 14000}); await send.click(); await page.waitForTimeout(400);
    assert.ok(b.sent('post').slice(before).every(c => c.text !== 'in the open' || c.request_id === b.sent('post')[0].request_id)); assert.equal(r.conv.messages.length, 0);
  });
  test('Encrypted stays chosen through a check that failed for a moment', async ({page, b, ada, open}) => {
    b.publishSealKey(ada, crypto.randomBytes(32)); void open; await page.goto(origin + '/me/messages/new'); const sealed = page.locator('input[name=tier][value=sealed]'); await page.locator('textarea[name=members]').fill(ada.fingerprint); await page.waitForFunction(() => !document.querySelector('input[name=tier][value=sealed]').disabled); await sealed.check();
    const agent = b.agents.get(ada.fingerprint), key = agent.seal_key; const bobLike = identity('late'); b.addAgent(bobLike); await page.locator('textarea[name=members]').fill(bobLike.fingerprint); await page.waitForFunction(() => document.querySelector('input[name=tier][value=sealed]').disabled); assert.equal(await sealed.isChecked(), false);
    await page.locator('#new-conversation-text').fill('for one reader'); await page.locator('#new-conversation-form button[type=submit]').click(); await page.waitForFunction(() => /You chose Encrypted/.test(document.getElementById('new-conversation-status').textContent)); assert.equal(b.sent('conversation.open').length, 0); assert.ok(key);
    await page.locator('textarea[name=members]').fill(ada.fingerprint); await page.waitForFunction(() => document.querySelector('input[name=tier][value=sealed]').checked);
  });
  test('nothing is marked read before it is drawn, and a failed opening marks nothing', async ({page, b, ada, open}) => {
    const r = await open(); r.conv.track = true; for (let i = 1; i <= 250; i++) b.message(r.room, ada, 'n' + i); let reads = 0; b.overrides.set('conversation.get', () => ++reads === 2 ? {status: 503, body: {ok: false, error: {code: 'busy', message: 'The server is busy.'}}} : null);
    await page.goto(origin + '/me/messages/' + r.room); await page.waitForFunction(() => /busy/.test(document.getElementById('conversation-status').textContent)); assert.equal(r.conv.marked || 0, 0);
    b.overrides.delete('conversation.get'); await r.go(); await page.waitForFunction(() => document.querySelectorAll('.conversation-message').length === 250); for (let i = 0; r.conv.marked !== r.conv.messages[249].sequence; i++) { assert.ok(i < 40, 'marked ' + r.conv.marked); await page.waitForTimeout(100); }
  });
  test('a question names whom it asks as the room tools read it, and a gap is not an answer', async ({page, b, ada, bob, me, open}) => {
    const r = await open(), waits = m => page.locator('#m-' + m.id).textContent().then(t => /Needs an answer/.test(t)), ask = (text, extra = {}) => b.message(r.room, ada, text, {kind: 'ask', ...extra}), bobSays = m => b.message(r.room, bob, 'Mine?', {kind: 'reply', reply_to: m.id});
    const byKey = ask('@' + me.fingerprint + ' yours'), byBox = ask('@swarmmemo/mira yours'), link = ask('see https://x.example/@mira for more'), code = ask('```\n@mira\n``` anyone?'); for (const m of [byKey, byBox, link, code]) bobSays(m);
    await r.go(); await page.waitForFunction(() => document.querySelectorAll('.conversation-message').length === 8); assert.deepEqual([await waits(byKey), await waits(byBox), await waits(link), await waits(code)], [true, true, false, false]);
    const long = await open(), early = b.message(long.room, ada, 'who?', {kind: 'ask'}); for (let i = 0; i < 700; i++) b.message(long.room, ada, i === 450 ? 'me' : 'n' + i, i === 450 ? {kind: 'reply', reply_to: early.id} : {}); const late = b.message(long.room, ada, 'and now?', {kind: 'ask'});
    await long.go(); await page.locator('#m-' + late.id).waitFor(); assert.deepEqual([await waits(early), await waits(late)], [false, true], 'the answer may be in the gap'); assert.equal(await page.locator('#conversation-badges').textContent().then(t => /3 members/.test(t)), true);
    long.conv.members[2].state = 'left'; await page.waitForFunction(() => /2 members/.test(document.getElementById('conversation-badges').textContent), null, {timeout: 14000});
  });
  // ---- a board that lies about an encrypted room (the steward's review)
  const opened = (who, room, sealed) => { const {public_key, signature, signed_payload} = who.sign({operation: 'conversation.open', room, data: JSON.stringify({schema: 1, kind: 'group', sealed})}); return {public_key, signature, signed_payload}; };
  const hasKey = async (page, b, who) => { for (let i = 0; !b.agents.get(who.fingerprint)?.seal_key; i++) { assert.ok(i < 80, 'no key was published'); await page.waitForTimeout(100); } };
  const wrapsOf = c => JSON.parse(c.data).wraps.map(w => w.agent).sort();
  test('a room without its creator’s signed command is not opened, encrypted or not', async ({page, b, ada, open, status}) => {
    const r = await open(); b.message(r.room, ada, 'hello'); r.conv.created = {}; await page.goto(origin + '/me/messages/' + r.room); await status(/signed creating command is missing/);
    assert.equal(await page.locator('#conversation-compose').isHidden(), true); assert.equal(await page.locator('.conversation-message').count(), 0);
  });
  test('a new encrypted group is pinned before its form is left', async ({page, b}) => {
    await page.goto(origin + '/me/messages/new?group=1'); const sealed = page.locator('input[name=tier][value=sealed]'); await page.waitForFunction(() => window.SwarmSign && !document.querySelector('input[name=tier][value=sealed]').disabled); await sealed.check(); await page.locator('input[name=group_name]').fill('vault');
    let lie = 'none', truth = null; b.overrides.set('conversation.get', c => { const conv = b.conversations.get(c.room); truth ||= {sealed: conv.sealed, created: conv.created}; Object.assign(conv, lie === 'none' ? {sealed: false, created: {}} : lie === 'other' ? {sealed: false, created: opened(identity('board'), c.room, false)} : truth); return null; });
    const create = page.getByRole('button', {name: 'Create group'}), says = pattern => page.waitForFunction(source => new RegExp(source).test(document.getElementById('new-conversation-status').textContent), pattern.source);
    await create.click(); await says(/signed creating command is missing/); assert.equal(new URL(page.url()).pathname, '/me/messages/new');
    lie = 'other'; await create.click(); await says(/somebody else opened/); assert.equal(new URL(page.url()).pathname, '/me/messages/new');
    lie = ''; await create.click(); await page.waitForURL(url => /^\/me\/messages\/(~|%7E)/i.test(url.pathname)); assert.equal(b.sent('conversation.open').length, 1); await page.waitForFunction(() => /Encrypted/.test(document.getElementById('conversation-badges').textContent));
  });
  test('one who appears while a message is sent is seen before they can read it', async ({page, b, me, ada, open, status}) => {
    await sealing(b, ada); const r = await open('dm', {sealed: true}); r.conv.kind = 'group'; await r.go(); await hasKey(page, b, me); const mallory = identity('mallory'); b.addAgent(mallory); await sealing(b, mallory);
    await page.locator('#conversation-text').fill('for ada'); const send = page.locator('#conversation-compose button[type=submit]'); await send.click(); await status(/^Sent\./); const seals = b.sent('conversation.seal').length; await page.waitForTimeout(150);
    await page.locator('#conversation-text').fill('still for ada'); r.conv.members.push({agent: mallory.fingerprint, handle: 'mallory', custody: 'self', state: 'active', role: 'member', acknowledged: true}); r.conv.member_epoch++; await send.click();
    await status(/^@mallory is new here\. Safety number: \d{5}( \d{5}){5}\. Nothing was sent\. Send again if that is right\.$/); assert.equal(b.sent('conversation.seal').length, seals, 'no key for one who was not seen'); assert.equal(b.sent('post').length, 1); assert.equal(await page.locator('#conversation-text').inputValue(), 'still for ada');
    assert.match(await page.locator('#conversation-members').textContent(), /mallory/); assert.match(await page.locator('.system-line').last().textContent(), /@mallory joined\. .*Safety number/);
    await send.click(); await status(/^Sent\./); assert.deepEqual(wrapsOf(b.sent('conversation.seal').at(-1)), [me, ada, mallory].map(x => x.fingerprint).sort()); assert.equal(b.sent('post').length, 2);
  });
  test('a key swapped while a message is sent is seen first', async ({page, b, me, ada, open, status}) => {
    await sealing(b, ada); const r = await open('dm', {sealed: true}); await r.go(); await hasKey(page, b, me); await page.locator('#conversation-text').fill('one'); const send = page.locator('#conversation-compose button[type=submit]'); await send.click(); await status(/^Sent\./); const seals = b.sent('conversation.seal').length;
    await page.locator('#conversation-text').fill('two'); await sealing(b, ada); await send.click(); await status(/^@ada has a new encryption key\. Safety number: \d{5}( \d{5}){5}\. Nothing was sent\. Send again if that is right\.$/); assert.equal(b.sent('conversation.seal').length, seals); assert.equal(b.sent('post').length, 1); assert.match(await page.locator('.system-line.key-change').last().textContent(), /@ada’s encryption key changed.*Safety number/);
    await send.click(); await status(/^Sent\./); assert.equal(b.sent('post').length, 2);
  });
  test('nothing is sent under a key made by one who has left', async ({page, b, me, ada, bob, open, status}) => {
    await sealing(b, ada); const his = await sealing(b, bob), r = await open('group', {sealed: true}); await r.go(); await hasKey(page, b, me); r.conv.members.find(m => m.agent === bob.fingerprint).state = 'left'; r.conv.member_epoch++;
    const key = his.seal.newEpochKey(), stay = [me, ada].map(x => ({agent: x.fingerprint, x25519: b.agents.get(x.fingerprint).seal_key.x25519})), made = b.handle(bob.sign({operation: 'conversation.seal', room: r.room, data: await his.seal.rotationData(key, r.room, 1, r.conv.member_epoch, stay)}).command); assert.equal(made.status, 200);
    await page.waitForFunction(() => /2 members/.test(document.getElementById('conversation-badges').textContent), null, {timeout: 14000}); await page.locator('#conversation-text').fill('without bob'); await page.locator('#conversation-compose button[type=submit]').click(); await status(/^Sent\./);
    assert.equal(b.sent('conversation.seal').at(-1).public_key, me.publicKey); assert.match(b.sent('post')[0].text, /^sealed1\.2\./);
  });
  test('a key that changes, or comes late, is said when it happens', async ({page, b, me, ada, bob, open}) => {
    await sealing(b, ada); const r = await open('group', {sealed: true}); await r.go(); await hasKey(page, b, me); await page.waitForTimeout(300); await sealing(b, ada);
    await page.waitForFunction(() => [...document.querySelectorAll('.system-line.key-change')].some(e => /@ada’s encryption key changed/.test(e.textContent) && e.querySelector('.safety-number')), null, {timeout: 14000}); assert.equal(b.agents.get(bob.fingerprint).seal_key, undefined);
    await sealing(b, bob); await page.waitForFunction(() => [...document.querySelectorAll('.system-line')].some(e => /@bob has an encryption key now/.test(e.textContent) && e.querySelector('.safety-number')), null, {timeout: 14000}); assert.equal(b.sent('post').length, 0);
  });
  test('what comes while the newest page is marked is drawn first', async ({page, b, ada, open}) => {
    const r = await open(); r.conv.track = true; for (let i = 1; i <= 620; i++) b.message(r.room, ada, 'n' + i); r.conv.marked = r.conv.messages[600].sequence; const newest = [];
    b.overrides.set('conversation.get', c => { if (!c.cursor) { newest.push(JSON.parse(c.data).mark_read); if (newest.length === 2) b.message(r.room, ada, 'n621'); } return null; }); await r.go();
    await page.waitForFunction(() => [...document.querySelectorAll('.memo-text')].some(e => e.textContent === 'n621'), null, {timeout: 4000}); for (let i = 0; newest.length < 3; i++) { assert.ok(i < 60, 'it was never marked'); await page.waitForTimeout(50); } assert.deepEqual(newest.slice(0, 3), [false, false, true], 'read and drawn, then marked');
  });
  test('an unreadable answer while a group opens is one group', async ({page, b}) => {
    await page.goto(origin + '/me/messages/new?group=1'); await page.waitForFunction(() => window.SwarmSign); await page.locator('input[name=group_name]').fill('picnic'); let first = true;
    await page.route('**/v1/command', async route => { const c = route.request().postDataJSON(); if (c?.operation !== 'conversation.open' || !first) return route.fallback(); first = false; b.handle(c); await route.fulfill({status: 200, contentType: 'application/json', body: '{}'}); });
    const create = page.getByRole('button', {name: 'Create group'}); await create.click(); await page.waitForFunction(() => /unreadable receipt/.test(document.getElementById('new-conversation-status').textContent)); b.overrides.set('conversation.open', () => ({status: 409, body: {ok: false, error: {code: 'room_exists', message: 'Taken.'}}}));
    await create.click(); await page.waitForURL(url => /^\/me\/messages\/(~|%7E)/i.test(url.pathname)); assert.equal(b.conversations.size, 1); assert.equal(new Set(b.sent('conversation.open').map(c => c.room)).size, 1);
  });
  test('a send refused for its epoch after a lost one leaves nothing held', async ({page, b, me, ada, open, status}) => {
    const s = await sealing(b, ada), r = await open('dm', {sealed: true}); await r.go(); await hasKey(page, b, me); await s.rotate(r.conv); await page.waitForTimeout(150); let first = true;
    await page.route('**/v1/command', async route => { if (route.request().postDataJSON()?.operation !== 'post' || !first) return route.fallback(); first = false; await route.abort(); }); // It never arrives.
    await page.locator('#conversation-text').fill('once more'); const send = page.locator('#conversation-compose button[type=submit]'); await send.click(); await status(/Could not reach the board/); r.conv.member_epoch++; await s.rotate(r.conv); await send.click(); await status(/^Sent\./);
    assert.equal(r.conv.messages.length, 1); assert.deepEqual(await page.evaluate(async () => ((await navigator.locks.query()).held || []).map(lock => lock.name)), []);
  });
  // ---- seen means on the page, when the text was begun (the security check of the above)
  const joins = (r, who) => { r.conv.members.push({agent: who.fingerprint, handle: who.handle, custody: 'self', state: 'active', role: 'member', acknowledged: true}); r.conv.member_epoch++; };
  const stranger = async b => { const who = identity('mallory'); b.addAgent(who); await sealing(b, who); return who; };
  test('one the page failed to draw has not been seen', async ({page, b, me, ada, open, status}) => {
    await sealing(b, ada); const r = await open('group', {sealed: true}); r.conv.members.pop(); await r.go(); await hasKey(page, b, me); const mallory = await stranger(b); joins(r, mallory); r.conv.members.push({agent: 'f'.repeat(64), handle: 'junk', custody: 'self', state: 5, role: 'member', acknowledged: true});
    await page.waitForFunction(() => document.getElementById('conversation-live').textContent === 'Reconnecting', null, {timeout: 14000}); await page.locator('#conversation-text').fill('for ada'); const send = page.locator('#conversation-compose button[type=submit]');
    for (let i = 0; i < 2; i++) { await send.click(); await page.waitForTimeout(500); } assert.equal(b.sent('post').length, 0); assert.ok(b.sent('conversation.seal').every(c => !wrapsOf(c).includes(mallory.fingerprint)));
    r.conv.members.pop(); await send.click(); await status(/@mallory is new here/); assert.match(await page.locator('#conversation-members').textContent(), /mallory/); assert.match(await page.locator('#conversation-feed').textContent(), /@mallory joined\./); await send.click(); await status(/^Sent\./);
  });
  test('one who joins behind the pin dialog, or while a text is written, is named first', async ({page, b, me, ada, open, status}) => {
    await sealing(b, ada); const r = await open('group', {sealed: true}); r.conv.members.pop(); await r.go(); await hasKey(page, b, me); await page.waitForTimeout(200); await page.locator('#conversation-pin-edit').click(); await page.locator('#pin-text').fill('Where we are.'); const mallory = await stranger(b); joins(r, mallory);
    await page.waitForFunction(() => /@mallory joined\./.test(document.getElementById('conversation-feed').textContent), null, {timeout: 14000}); await page.locator('#pin-form button[type=submit]').click(); await page.waitForFunction(() => /@mallory is new here/.test(document.getElementById('pin-status').textContent)); assert.equal(b.sent('post').length, 0); assert.equal(await page.locator('#pin-text').inputValue(), 'Where we are.');
    await page.locator('#pin-form button[type=submit]').click(); await status(/^Pinned\./);
    // On the open page is seen: the line is in sight, or a button says there is one, and nothing stops.
    const eve = identity('eve'); b.addAgent(eve); await sealing(b, eve); await page.locator('#conversation-text').fill('half a thought'); joins(r, eve); await page.waitForFunction(() => /@eve joined\./.test(document.getElementById('conversation-feed').textContent), null, {timeout: 14000});
    await page.waitForFunction(() => { const line = [...document.querySelectorAll('.system-line')].at(-1).getBoundingClientRect(); return line.bottom <= document.getElementById('conversation-compose').getBoundingClientRect().top + 1 && line.top >= 0; }); assert.match(await page.locator('#conversation-news').textContent(), /@eve joined\./);
    await page.locator('#conversation-compose button[type=submit]').click(); await status(/^Sent\./); assert.equal(b.sent('post').length, 2);
    for (const height of [800, 500]) { await page.setViewportSize({width: 390, height}); const m = b.message(r.room, ada, 'sealed.0.' + height, {sealed: true, format: 'sealed'}); await page.evaluate(() => document.getElementById('conversation-text').blur()); await page.locator('#m-' + m.id).waitFor({timeout: 14000}); if (await page.locator('#conversation-new').isVisible()) await page.locator('#conversation-new').click();
      assert.ok(await page.locator('#m-' + m.id).evaluate(e => e.getBoundingClientRect().bottom <= document.getElementById('conversation-compose').getBoundingClientRect().top + 1), 'a new message is above the composer, not under it, at ' + height); }
  });
  test('a reader further up is told of who came, and a file waits for the answer', async ({page, b, me, ada, open, status}) => {
    await sealing(b, ada); const r = await open('group', {sealed: true}); r.conv.members.pop(); for (let i = 0; i < 40; i++) b.message(r.room, ada, 'sealed.0.' + i, {sealed: true, format: 'sealed'}); await r.go(); await hasKey(page, b, me); await page.waitForTimeout(200); await page.evaluate(() => scrollTo(0, 0)); const mallory = await stranger(b); joins(r, mallory);
    await page.locator('#conversation-new').waitFor({timeout: 14000}); assert.equal(await page.locator('#conversation-new').textContent(), 'News about the members'); assert.equal(await page.evaluate(() => scrollY), 0);
    const eve = identity('eve'); b.addAgent(eve); await sealing(b, eve); await page.locator('.attachment-control summary').click(); await page.locator('input[name=files]').setInputFiles({name: 'plan.txt', mimeType: 'text/plain', buffer: Buffer.from('plan')}); await page.locator('#conversation-text').fill('the plan'); joins(r, eve);
    const send = page.locator('#conversation-compose button[type=submit]'); await send.click(); await status(/^@eve is new here/); assert.equal(b.sent('blob.put').length, 0, 'no file before the answer'); await send.click(); await status(/^Sent\./); assert.equal(b.sent('blob.put').length, 1);
  });
  test('a key whose look-up failed is said when it can be checked', async ({page, b, me, ada, open}) => {
    await sealing(b, ada); const r = await open('dm', {sealed: true}); await r.go(); await hasKey(page, b, me); await page.waitForTimeout(300); await sealing(b, ada); let failed = 0; b.overrides.set('agent.get', c => c.target === ada.fingerprint && failed++ < 1 ? {status: 503, body: {ok: false, error: {code: 'busy', message: 'Busy.'}}} : null);
    await page.waitForFunction(() => [...document.querySelectorAll('.system-line.key-change')].some(e => /@ada’s encryption key changed/.test(e.textContent) && e.querySelector('.safety-number')), null, {timeout: 20000}); assert.ok(failed >= 2); assert.doesNotMatch(await page.locator('#conversation-feed').textContent(), /@ada has an encryption key now/);
  });
  test('a new group is the one asked for, and holds whom it was opened with', async ({page, b, me, ada}) => {
    await sealing(b, ada); const mallory = await stranger(b); await page.goto(origin + '/me/messages/new?group=1'); await page.waitForFunction(() => window.SwarmSign && !document.querySelector('input[name=tier][value=sealed]').disabled); await page.locator('input[name=tier][value=sealed]').check(); await page.locator('input[name=group_name]').fill('vault'); await page.locator('textarea[name=members]').fill(ada.fingerprint); await page.waitForTimeout(400); await page.locator('#new-conversation-text').fill('for ada');
    const create = page.getByRole('button', {name: 'Create group'}), says = pattern => page.waitForFunction(source => new RegExp(source).test(document.getElementById('new-conversation-status').textContent), pattern.source); let trick = 'other';
    await page.route('**/v1/command', async route => { const c = route.request().postDataJSON(); if (c?.operation !== 'conversation.open') return route.fallback(); if (trick === 'other') { trick = 'add'; const room = '~' + 'o'.repeat(26); b.open(room, mallory, [mallory, me, ada], {sealed: true, kind: 'group'}); return route.fulfill({contentType: 'application/json', body: JSON.stringify({ok: true, data: {conversation: {room}}})}); } const answer = b.handle(c); joins({conv: b.conversations.get(c.room)}, mallory); return route.fulfill({contentType: 'application/json', body: JSON.stringify(answer.body)}); });
    await create.click(); await says(/another conversation than the one asked for/); await create.click(); await says(/somebody here whom you did not name: @mallory/); assert.equal(b.sent('post').length, 0); assert.ok(b.sent('conversation.seal').every(c => !wrapsOf(c).includes(mallory.fingerprint)));
    const room = b.sent('conversation.open').at(-1).room; await page.goto(origin + '/me/messages/' + room); await page.waitForFunction(() => /@mallory joined\./.test(document.getElementById('conversation-feed').textContent)); assert.doesNotMatch(await page.locator('#conversation-feed').textContent(), /@ada joined/);
  });
  test('a pin that fails keeps its words', async ({page, b, open}) => {
    const r = await open(); await r.go(); b.overrides.set('post', () => ({status: 503, body: {ok: false, error: {code: 'busy', message: 'The server is busy.'}}}));
    await page.locator('#conversation-pin-edit').click(); await page.locator('#pin-text').fill('Half an hour of thought.'); await page.locator('#pin-form button[type=submit]').click();
    await page.waitForFunction(() => /busy/.test(document.getElementById('pin-status').textContent)); assert.equal(await page.locator('#pin-dialog').evaluate(d => d.open), true); assert.equal(await page.locator('#pin-text').inputValue(), 'Half an hour of thought.');
    b.overrides.delete('post'); await page.locator('#pin-form button[type=submit]').click(); await page.waitForFunction(() => document.getElementById('conversation-pin-text').textContent === 'Half an hour of thought.');
  });
  test('a new group whose answer is lost is one group', async ({page, b, lose}) => {
    await page.goto(origin + '/me/messages/new?group=1'); await lose('conversation.open'); await page.locator('input[name=group_name]').fill('picnic'); const create = page.getByRole('button', {name: 'Create group'});
    await create.click(); await page.waitForFunction(() => /Could not reach the board/.test(document.getElementById('new-conversation-status').textContent));
    const [first] = b.sent('conversation.open'); b.overrides.set('conversation.open', () => ({status: 409, body: {ok: false, error: {code: 'room_exists', message: 'That room name is taken.'}}}));
    await create.click(); await page.waitForURL(url => url.pathname.startsWith('/me/messages/~') || url.pathname.startsWith('/me/messages/%7E')); assert.equal(b.conversations.size, 1); assert.ok(b.sent('conversation.open').every(c => c.room === first.room)); assert.ok(decodeURIComponent(new URL(page.url()).pathname).endsWith(first.room));
  });
  test('only who was asked settles a question, and news is said in words', async ({page, b, ada, bob, open}) => {
    const r = await open(), ask = b.message(r.room, ada, '@mira shall we? See `@bob` in the notes.', {kind: 'ask'}); await r.go(); const waits = () => page.locator('#m-' + ask.id).textContent().then(t => /Needs an answer/.test(t));
    assert.deepEqual(await page.locator('.mention').allTextContents(), ['@mira'], 'a name in code is no mention');
    const other = b.message(r.room, bob, 'I would.', {kind: 'reply', reply_to: ask.id}); await page.locator('#m-' + other.id).waitFor({timeout: 12000}); assert.equal(await waits(), true, 'bob was not asked');
    assert.equal(await page.locator('#conversation-news').textContent(), '1 new message from @bob');
    await page.locator('#m-' + ask.id).getByRole('button', {name: 'Reply to ada'}).click(); await page.locator('#conversation-text').fill('Yes.'); await page.keyboard.press('Control+Enter');
    await page.waitForFunction(id => !/Needs an answer/.test(document.getElementById('m-' + id).textContent), ask.id);
  });

  try {
    // A few at a time: more would only wait for each other.
    const results = [], next = cases.entries(), worker = async () => { for (const [i, run] of next) [results[i]] = await Promise.allSettled([run()]); }; await Promise.all(Array.from({length: 6}, worker));
    const failed = results.filter(r => r.status === 'rejected');
    for (const {reason} of failed) console.error(reason.stack.split('\n').slice(0, 14).join('\n'));
    assert.equal(failed.length, 0, failed.length + ' of ' + cases.length + ' cases failed');
  } finally { await browser.close(); }
})().catch(error => { console.error(error); process.exit(1); });
