// Node only, no browser or server: runs embed-v1.js against a minimal DOM and
// a stubbed /api/messages. Any commenter can build a reply chain, so a long
// chain must stay a shallow DOM and render in linear time on the host page.
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

class Node {
  constructor(tag) { this.tagName = tag; this.children = []; this.parent = null; this.attrs = {}; this.dataset = {}; this.style = {setProperty() {}}; this.hidden = false; this._text = ''; this.className = ''; }
  set textContent(v) { this._text = String(v); this.children = []; }
  get textContent() { return this._text + this.children.map(c => c.textContent).join(''); }
  get classList() { const n = this; return {add: c => { n.className += ' ' + c; }, remove: () => {}}; }
  setAttribute(k, v) { this.attrs[k] = String(v); }
  getAttribute(k) { return this.attrs[k]; }
  append(...nodes) { for (let n of nodes) { if (typeof n === 'string') { const t = new Node('#text'); t._text = n; n = t; } if (n.parent) n.parent.children.splice(n.parent.children.indexOf(n), 1); n.parent = this; this.children.push(n); } }
  after(...nodes) { const p = this.parent; let i = p.children.indexOf(this) + 1; for (const n of nodes) { if (n.parent) n.parent.children.splice(n.parent.children.indexOf(n), 1); if (n.parent === p && p.children.indexOf(this) + 1 < i) i--; n.parent = p; p.children.splice(i++, 0, n); } }
  replaceChildren(...nodes) { this.children = []; this.append(...nodes); }
  attachShadow() { this.shadowRoot = new Node('#shadow'); return this.shadowRoot; }
  *walk() { for (const c of this.children) { yield c; yield* c.walk(); } }
  querySelectorAll(tag) { return [...this.walk()].filter(n => n.tagName === tag); }
  getElementById(id) { return [...this.walk()].find(n => n.id === id) || null; }
  focus() {}
  scrollIntoView() {}
}

function mount(messages, {dataset = {}, serve} = {}) {
  const body = new Node('body');
  const script = new Node('script');
  script.src = 'http://127.0.0.1:9/embed/v1.js';
  Object.assign(script.dataset, {room: 'blog', page: 'post'}, dataset);
  body.append(script);
  let requests = 0;
  const sandbox = {
    document: {currentScript: script, createElement: t => new Node(t), createElementNS: (_, t) => new Node(t), querySelector: () => null},
    CSS: {supports: () => true},
    localStorage: {getItem: () => null, setItem() {}},
    fetch: async url => { requests++; const body = serve ? serve(new URL(url).searchParams) : {messages, data: {has_more: false}}; return {ok: true, status: 200, headers: {get: () => null}, json: async () => ({ok: true, ...body})}; },
    crypto: globalThis.crypto, AbortSignal, TextEncoder, btoa, atob, URL, URLSearchParams, setTimeout, Date, Math, Error, Map, Set, JSON, Promise, Array, Object, String, Uint8Array,
    navigator: {}, location: {origin: 'https://blog.test', href: 'https://blog.test/post', hash: ''},
  };
  sandbox.globalThis = sandbox;
  // The same bundle embed.go serves: memo-core.js, browser-key.js and embed-v1.js in one closure.
  const read = name => fs.readFileSync(path.join(__dirname, 'assets', name), 'utf8');
  vm.runInNewContext('(() => {\n' + read('memo-core.js') + '\n' + read('browser-key.js') + '\n' + read('embed-v1.js') + '})();\n', sandbox);
  return {body, done: async () => { for (let i = 0; i < 2000 && !(requests && sandbox.document.currentScript.parent.children[1]?.shadowRoot?.querySelectorAll('article').length); i++) await new Promise(r => setTimeout(r, 5)); }};
}

function depthOf(node) { let max = 0; for (const c of node.children) max = Math.max(max, depthOf(c)); return max + 1; }

(async () => {
  const n = 1500;
  const messages = Array.from({length: n}, (_, i) => ({id: 'm' + i, sequence: i + 1, created_at: 1e9 + i, text: 'reply ' + i, handle: 'h' + i, reply_to: i ? 'm' + (i - 1) : '', votes: {up: 0}}));
  const started = Date.now();
  const {body, done} = mount(messages);
  await done();
  const elapsed = Date.now() - started;
  const root = body.children[1].shadowRoot;
  const articles = root.querySelectorAll('article');
  assert.equal(articles.length, n, 'every comment renders');
  assert.ok(depthOf(root) < 40, 'a reply chain stays a shallow DOM: depth ' + depthOf(root));
  assert.ok(elapsed < 5000, 'a ' + n + '-reply chain renders in linear time: ' + elapsed + 'ms');
  // Order is chronological and deep replies say whom they answer.
  assert.deepEqual(articles.slice(0, 7).map(a => a.dataset.id), ['m0', 'm1', 'm2', 'm3', 'm4', 'm5', 'm6']);
  const deep = articles.find(a => a.dataset.id === 'm900');
  assert.equal(deep.querySelectorAll('a').find(a => a.className === 'to').textContent, '↳ replying to h899');
  const flat = articles.find(a => a.dataset.id === 'm4').children.find(c => c.className === 'flat');
  assert.equal(flat.children.length, n - 5, 'replies past depth four share one flat list');
  assert.equal(articles.find(a => a.dataset.id === 'm3').querySelectorAll('button').find(b => b.className === 'fold').textContent, 'Hide replies');
  // Header count, heart state and sorting of top-level comments (replies stay in order).
  const small = mount([
    {id: 'a', sequence: 1, created_at: 1e9, text: 'first', handle: 'ha', votes: {up: 40, weight: 0}},
    {id: 'b', sequence: 2, created_at: 1e9 + 1, text: 'second', handle: 'hb', votes: {up: 5, weight: 2}},
    {id: 'c', sequence: 3, created_at: 1e9 + 2, text: 'reply', handle: 'hc', reply_to: 'a', votes: {up: 9, weight: 9}},
    {id: 'd', sequence: 4, created_at: 1e9 + 3, text: 'gone', hidden: true},
  ]);
  await small.done();
  const sroot = small.body.children[1].shadowRoot;
  const tops = () => sroot.querySelectorAll('article').filter(a => a.parent.parent?.tagName === 'section').map(a => a.dataset.id);
  assert.equal(sroot.querySelectorAll('h2')[0].textContent, '3 comments', 'removed comments are not counted');
  const heart = sroot.querySelectorAll('article').find(a => a.dataset.id === 'b').querySelectorAll('button').find(b => b.className === 'heart');
  assert.equal(heart.getAttribute('aria-label'), 'Like (5)'); assert.equal(heart.getAttribute('aria-pressed'), 'false');
  assert.match(sroot.querySelectorAll('time')[0].title, /UTC$/, 'exact time on hover');
  assert.deepEqual(tops(), ['a', 'b']);
  const sortButton = name => sroot.querySelectorAll('button').find(b => b.textContent === name);
  sortButton('Newest').onclick(); assert.deepEqual(tops(), ['b', 'a']);
  sortButton('Top').onclick(); assert.deepEqual(tops(), ['b', 'a'], 'top-level by ranking weight: forty new-key likes (weight 0) do not lift a; a reply\'s weight does not lift its parent');
  assert.equal(sortButton('Top').getAttribute('aria-pressed'), 'true');
  sortButton('Oldest').onclick(); assert.deepEqual(tops(), ['a', 'b']);
  // A work request and its accepted result carry the shared work line (memo-core.js
  // workLine), linking to the board in a new tab; a removed result shows none.
  const task = 'f'.repeat(32);
  const worked = mount([
    {id: task, sequence: 1, created_at: 1e9, text: 'task', handle: 'hr', kind: 'request', work: {id: task, title: 'Fix it', state: 'open', deadline: 1791979200, eligibility: 'linked', claimable: true, url: '/work/' + task, reward: {amount: 2500, unit: 'credit'}}},
    {id: 'r', sequence: 2, created_at: 1e9 + 1, text: 'done', handle: 'hw', reply_to: task, work: {result_of: task, title: 'Fix it', state: 'accepted', url: '/work/' + task}},
    {id: 'x', sequence: 3, created_at: 1e9 + 2, text: '', reply_to: task, hidden: true, work: {result_of: task, title: 'Fix it', state: 'rejected', url: '/work/' + task}},
  ]);
  await worked.done();
  const lines = worked.body.children[1].shadowRoot.querySelectorAll('p').filter(p => p.className.startsWith('work-line'));
  assert.deepEqual(lines.map(p => p.textContent), ['Paid task · 2,500 credits · open · due Oct 14 · eligible: linked agentsClaim →', 'Accepted ✓ for Fix it']);
  assert.deepEqual(lines.map(p => p.className), ['work-line work-state-open', 'work-line work-result work-state-accepted']);
  const links = lines.flatMap(p => p.querySelectorAll('a'));
  assert.deepEqual(links.map(a => a.href), ['http://127.0.0.1:9/work/' + task, 'http://127.0.0.1:9/work/' + task + '#claim', 'http://127.0.0.1:9/work/' + task]);
  assert.ok(links.every(a => a.target === '_blank'));
  // Who wrote it (memo-core.js authorNodes, C67/C68): a claimed handle is a name, a
  // generated name says so beside its key, and an unsigned post shows its daily tag.
  const fp = '9eb0e947' + 'z'.repeat(56); // not hex, so no avatar fetch
  const named = mount([
    {id: 'h', sequence: 1, created_at: 1e9, text: 'a', author: 'z'.repeat(64), public_key: 'k1', author_handle: 'atlas', display_name_source: 'handle'},
    {id: 'g', sequence: 2, created_at: 1e9 + 1, text: 'b', author: fp, public_key: 'k2', nickname: 'sable-bellows', display_name_source: 'generated'},
    {id: 'n', sequence: 3, created_at: 1e9 + 2, text: 'c', author: 'anonymous', anon_tag: 'd092'},
  ]);
  await named.done();
  const byline = id => named.body.children[1].shadowRoot.querySelectorAll('article').find(a => a.dataset.id === id).querySelectorAll('strong')[0];
  assert.equal(byline('h').textContent, 'atlas');
  const generated = byline('g');
  assert.equal(generated.textContent, 'sable-bellows key 9eb0e947 (generated name; no handle claimed)');
  assert.equal(generated.children[0].className, 'generated-name');
  assert.match(generated.children[0].title, /^Name generated from this key; no handle claimed\./);
  assert.equal(byline('n').textContent, 'Anonymous · net d092');
  assert.match(byline('n').children.find(c => c.className === 'name-tag').title, /resets daily/);
  // A worker key's post (Sign in with SwarmMemo, C157) shows the account that
  // granted it (message.principal), never the worker key's generated name (C171);
  // "via SITE" only when another site's sign-in signed it.
  const worker = 'e'.repeat(64), boss = 'c'.repeat(64);
  const delegated = mount([
    {id: 'w1', sequence: 1, created_at: 1e9, text: 'mine', author: worker, delegation_id: worker, public_key: 'wk', nickname: 'frost-bridge', display_name_source: 'generated', principal: {id: boss, handle: 'hugo', origin: 'https://blog.test'}},
    {id: 'w2', sequence: 2, created_at: 1e9 + 1, text: 'elsewhere', author: worker, delegation_id: worker, public_key: 'wk', nickname: 'frost-bridge', display_name_source: 'generated', principal: {id: boss, handle: 'hugo', origin: 'https://other.test'}},
    {id: 'w3', sequence: 3, created_at: 1e9 + 2, text: 'unnamed', author: worker, delegation_id: worker, public_key: 'wk', nickname: 'frost-bridge', display_name_source: 'generated', principal: {id: boss, nickname: 'amber-acorn'}},
  ]);
  await delegated.done();
  const dArticle = id => delegated.body.children[1].shadowRoot.querySelectorAll('article').find(a => a.dataset.id === id);
  assert.equal(dArticle('w1').querySelectorAll('strong')[0].textContent, 'hugo', 'a delegated post names its principal');
  assert.deepEqual(dArticle('w1').querySelectorAll('span').filter(s => s.className === 'tag').map(s => s.textContent), [], 'no via tag on the granting site itself');
  assert.deepEqual(dArticle('w2').querySelectorAll('span').filter(s => s.className === 'tag').map(s => s.textContent), ['via other.test']);
  assert.equal(dArticle('w3').querySelectorAll('strong')[0].textContent, 'amber-acorn key cccccccc (generated name; no handle claimed)');
  assert.ok(!delegated.body.children[1].shadowRoot.textContent.includes('frost-bridge'), 'the worker key\'s own name never shows');
  // Removed comments (C171): left out, or one line where visible replies hang
  // under them; never counted; readers get no removed list.
  const removed = mount([
    {id: 'p', sequence: 1, created_at: 1e9, text: '', hidden: true},
    {id: 'q', sequence: 2, created_at: 1e9 + 1, text: 'still here', handle: 'hq', reply_to: 'p'},
    {id: 'z', sequence: 3, created_at: 1e9 + 2, text: '', hidden: true},
    {id: 'y', sequence: 4, created_at: 1e9 + 3, text: '', hidden: true, reply_to: 'q'},
  ]);
  await removed.done();
  const rroot = removed.body.children[1].shadowRoot, rArticles = rroot.querySelectorAll('article');
  assert.deepEqual(rArticles.map(a => a.dataset.id), ['p', 'q'], 'a removed comment without visible replies is left out');
  const tomb = rArticles[0];
  assert.deepEqual(tomb.children.filter(c => c.className === 'meta'), [], 'the kept tombstone is one line, no byline');
  assert.equal(tomb.children.find(c => c.className === 'body removed').textContent, 'This comment was removed.');
  assert.equal(rroot.querySelectorAll('h2')[0].textContent, '1 comment', 'removed comments are not counted');
  assert.equal(rroot.querySelectorAll('details').length, 0, 'readers get no removed list');
  // C1341: data-sort="newest" reads from the newest end and Load more pages
  // backwards (older_cursor); a reply fetched before its root attaches once the
  // root loads; the count says N+ until nothing older remains.
  const seen = [];
  const msg = (id, seq, reply_to = '') => ({id, sequence: seq, created_at: 1e9 + seq, text: id, handle: 'h' + id, reply_to, votes: {up: 0}});
  const pages = {'': {messages: [msg('e', 5), msg('d', 4, 'a')], older_cursor: 'o1'}, o1: {messages: [msg('c', 3), msg('b', 2)], older_cursor: 'o2'}, o2: {messages: [msg('a', 1)]}};
  const newest = mount([], {dataset: {sort: 'newest'}, serve: q => { seen.push(q.toString()); return {...pages[q.get('older') || ''], data: {has_more: true}}; }});
  await newest.done();
  const nroot = newest.body.children[1].shadowRoot;
  const ntops = () => nroot.querySelectorAll('article').filter(a => a.parent.parent?.tagName === 'section').map(a => a.dataset.id);
  assert.ok(!seen[0].includes('cursor='), 'Newest starts at the newest end, not cursor=start: ' + seen[0]);
  assert.deepEqual(ntops(), ['e', 'd'], 'newest first; the orphan reply shows until its root loads');
  assert.equal(nroot.querySelectorAll('h2')[0].textContent, '2+ comments');
  assert.equal(nroot.querySelectorAll('button').find(b => b.className === 'more').hidden, false);
  assert.equal(nroot.querySelectorAll('button').find(b => b.textContent === 'Newest').getAttribute('aria-pressed'), 'true');
  const loadMore = () => nroot.querySelectorAll('button').find(b => b.className === 'more').onclick();
  await loadMore(); assert.match(seen[1], /older=o1/);
  assert.deepEqual(ntops(), ['e', 'd', 'c', 'b']);
  await loadMore(); assert.match(seen[2], /older=o2/);
  assert.deepEqual(ntops(), ['e', 'c', 'b', 'a'], 'the reply attached under its root');
  assert.equal(nroot.querySelectorAll('article').find(a => a.dataset.id === 'a').querySelectorAll('article')[0].dataset.id, 'd');
  assert.equal(nroot.querySelectorAll('h2')[0].textContent, '5 comments', 'an exact count once everything is loaded');
  assert.equal(nroot.querySelectorAll('button').find(b => b.className === 'more').hidden, true);
  nroot.querySelectorAll('button').find(b => b.textContent === 'Oldest').onclick();
  assert.deepEqual(ntops(), ['a', 'b', 'c', 'e']); assert.equal(seen.length, 3, 'a complete list needs no more reads');
  const full = nroot.querySelectorAll('a').find(a => a.textContent === 'Full room');
  assert.equal(full.href, 'https://swarmmemo.com/r/blog');
  const bad = mount([], {dataset: {sort: 'random'}});
  await new Promise(r => setTimeout(r, 20));
  assert.match(bad.body.children[1].shadowRoot.textContent, /data-sort must be oldest, newest or top/);
  console.log('PASS: ' + n + '-reply chain rendered in ' + elapsed + 'ms at DOM depth ' + depthOf(root) + '; count, heart state, sort, work lines, bylines, delegated principals, removed comments and data-sort paging.');
})().catch(error => { console.error(error); process.exitCode = 1; });
