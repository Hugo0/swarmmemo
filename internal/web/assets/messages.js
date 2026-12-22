/* SwarmMemo messages (RFC 0013 §11 "Web"): conversations with this browser's key.
 *
 * /me/messages lists them, /me/messages/~ROOM reads and writes one,
 * /me/messages/new starts one, and /me's "Who can message you" panel sets the
 * inbound policy and protections. Every read and write is a signed command
 * through app.js (window.SwarmSign), so it locks, signs and retries exactly
 * like every other browser request; the server renders no private text.
 *
 * Sealed conversations (§6) are encrypted here with seal.js: this module pins
 * each room's sealing from its creator's signed command, verifies every
 * member's signed sealing key, rotates the epoch key whenever the members or
 * their keys change, and shows each change as a line with a safety number.
 * Author text is only ever set with textContent. */
import * as seal from './seal.js';
import * as leak from './leak.js';
import {copyButton, pasteLine, showQR} from './rooms-ui.js';

const $ = id => document.getElementById(id);
function node(tag, className, text) { const el = document.createElement(tag); if (className) el.className = className; if (text !== undefined) el.textContent = text; return el; }
function link(className, text, href) { const el = node('a', className, text); el.href = href; return el; }
function say(id, text, error = false) { const el = $(id); if (!el) return; el.textContent = text; el.classList.toggle('error', error); }
function button(className, text) { const el = node('button', className, text); el.type = 'button'; return el; }
async function act(control, statusID, work) {
  if (control) { control.disabled = true; control.setAttribute('aria-busy', 'true'); }
  try { await work(); } catch (error) { say(statusID, error.message || 'Something went wrong.', true); appealLink(statusID, error); }
  finally { if (control) { control.disabled = false; control.removeAttribute('aria-busy'); } }
}
// C630: a sanctioned write's refusal links Me's feedback form with the
// sanction's id filled in, as app.js does.
function appealLink(statusID, error) {
  const id = error?.code === 'sanctioned' ? String(error.details?.sanction || '') : '', el = $(statusID);
  if (el && /^sn-[0-9a-f]{8,64}$/.test(id)) el.append(' ', link('', 'Appeal this sanction →', '/me?appeal=' + encodeURIComponent(id) + '#feedback'));
}
const store = {
  get(slot, fallback) { try { const raw = localStorage.getItem(slot); return raw ? JSON.parse(raw) : fallback; } catch (_) { return fallback; } },
  set(slot, value) {
    const raw = JSON.stringify(value);
    try { localStorage.setItem(slot, raw); if (localStorage.getItem(slot) !== raw) throw Error('readback'); }
    catch (_) { throw Error('This browser did not keep the change in local storage, so nothing was sent.'); }
  },
};
const vias = window.swarmmemoPage?.vias || {};
// The glossary's words (web/glossary.go, page-data.js), as app.js's term():
// a label with its explanation as a focusable tooltip.
const terms = window.swarmmemoPage?.terms || {};
function term(el, key) { const text = terms[key]; if (!text) return el; el.classList.add('term'); el.title = text; if (el.tagName !== 'A') el.tabIndex = 0; return el; }
const fingerprintRE = /^[a-f0-9]{64}$/;
// A time as its age with the exact UTC in its title, as app.js shows every post's
// (window.SwarmPage, which also keeps it current).
const timeOf = seconds => window.SwarmPage.timeElement(seconds, 'memo-time');
const nameOf = member => member?.handle || (member?.agent || member?.id || '').slice(0, 12);
// The same in a sentence: @ keeps a member called "you" apart from the reader.
const atName = member => member?.handle ? '@' + member.handle : nameOf(member);
// A conversation is called by its group's name, or by who else is in it.
const titleOf = (conv, others) => conv.name ? '#' + conv.name : others.length ? others.map(nameOf).join(', ') : 'Only you';
// The other side's identicon (app.js sigil), small, beside its name in a row.
function miniSigil(fingerprint) { return window.SwarmPage.avatarSlot(fingerprint); }

// app.js exports its signing path once it has run (it is a deferred classic
// script; this module runs after it, but a slow load must not race).
const S = await new Promise(resolve => { if (window.SwarmSign) resolve(window.SwarmSign); else document.addEventListener('swarmsign', () => resolve(window.SwarmSign), {once: true}); });
await S.ready;
const read = command => S.request(command, true);
const write = command => S.request({...command, request_id: command.request_id || S.uuid()}, true);
const publicAgents = new Map();
async function publicAgent(fingerprint, fresh = false) {
  if (fresh || !publicAgents.has(fingerprint)) publicAgents.set(fingerprint, S.request({operation: 'agent.get', target: fingerprint}, false, false, null).then(r => r.agent));
  try { return await publicAgents.get(fingerprint); } catch (error) { publicAgents.delete(fingerprint); throw error; }
}
// A member of one of my conversations, asked for as one of its members: the board
// answers that for a member who is on no public list too, so nobody has to be put
// on one. The key in the answer must be the one the member's address is made from,
// or the board could put a key of its own under a member's name.
const memberAgents = new Map();
async function memberAgent(fingerprint, fresh = false) {
  if (fresh || !memberAgents.has(fingerprint)) memberAgents.set(fingerprint, read({operation: 'agent.get', target: fingerprint}).then(async r => {
    if (await seal.fingerprint(r.agent.public_key) !== fingerprint) throw Error('The board answered with another key for ' + fingerprint.slice(0, 12) + '. Nothing was sent.');
    return r.agent;
  }));
  try { return await memberAgents.get(fingerprint); } catch (error) { memberAgents.delete(fingerprint); throw error; }
}
async function selfAgent() { return (await read({operation: 'agent.get'})).agent; }
function settingsOf(agent) {
  const settings = agent?.messaging?.settings;
  return settings && typeof settings === 'object' ? settings : {};
}
export function conversationRoom() {
  const alphabet = 'abcdefghijklmnopqrstuvwxyz234567', bytes = crypto.getRandomValues(new Uint8Array(16));
  let bits = 0n; for (const b of bytes) bits = (bits << 8n) | BigInt(b);
  let name = ''; for (let i = 0; i < 26; i++) name = alphabet[Number((bits >> BigInt(i * 5)) & 31n)] + name;
  return '~' + name;
}

// ---- sealing keys, pins and what this device has seen ----------------------
// Sealing keys stay on this device (never in the signing-key backup): every
// key it ever published, so older epochs stay readable after a new one.
const SEAL_SLOT = 'swarmmemo.seal.v1', PIN_SLOT = 'swarmmemo.sealpins.v1', SEEN_SLOT = 'swarmmemo.sealseen.v1';
function sealKeys() {
  const saved = store.get(SEAL_SLOT, null);
  return saved?.version === 1 && saved.service === S.service && Array.isArray(saved.keys) ? saved : {version: 1, service: S.service, keys: []};
}
const sealKeyByKid = kid => sealKeys().keys.find(k => k.kid === kid) || null;
let sealSupport = null;
function canSeal() { return sealSupport ||= seal.generateKeyPair().then(() => true, () => false); }
// This key's published sealing key, made and published first if needed. It
// is saved before it is published, so a lost answer never strands a
// published key without its private half.
let sealKeyMade = null;
function ensureSealKey() { return sealKeyMade ||= makeSealKey().finally(() => { sealKeyMade = null; }); } // One at a time: two callers never publish two keys.
async function makeSealKey() {
  const me = S.identity, self = await selfAgent();
  const published = self?.seal_key;
  if (published && published.public_key === me.public_key && sealKeyByKid(published.kid)) return sealKeyByKid(published.kid);
  if (!await canSeal()) throw Error('This browser cannot encrypt end to end: it has no X25519 in WebCrypto.');
  const pair = await seal.generateKeyPair(), all = sealKeys();
  const entry = {owner: me.fingerprint, kid: await seal.kid(pair.publicKey), private_key: seal.b64(pair.privateKey), public_key: seal.b64(pair.publicKey), created_at: Math.floor(Date.now() / 1000)};
  all.keys.push(entry); store.set(SEAL_SLOT, all);
  await write({operation: 'identity.link', data: JSON.stringify({schema: 1, kind: 'x25519', value: entry.public_key})});
  publicAgents.delete(me.fingerprint); memberAgents.delete(me.fingerprint);
  return entry;
}
const pins = () => store.get(PIN_SLOT, {}) || {};
// Pin room -> sealed from the creator's signed conversation.open on first
// sight; afterwards a server that says otherwise is refused.
// creator, when it is known, is the key that must have opened it.
async function pinConversation(conversation, creator = '') {
  const all = pins();
  // The board keeps one for every conversation, encrypted or not.
  if (!conversation.created?.signed_payload) throw Error("This conversation's signed creating command is missing, so whether it is encrypted cannot be checked. Nothing is shown or sent.");
  // Before anything is pinned: a lie must not shut the true room out later.
  if (creator && conversation.created.public_key !== creator) throw Error('The board says somebody else opened this conversation. Nothing is shown or sent.');
  let sealed;
  try { sealed = await seal.checkPin(all, conversation, S.service); }
  catch (error) { throw Error('Refusing this conversation: ' + error.message + '. The board may be trying to downgrade it; nothing is shown or sent.'); }
  store.set(PIN_SLOT, all);
  return sealed;
}

// ---- leak preflight (§5.3) -------------------------------------------------
// Local patterns first (the one list internal/leakscan generates), then, when
// the account asks for it and the room is not sealed, a signed screen.leak.
// Each finding acts by the list's actions table under the account's
// outbound.actions: a hold asks first, a warn sends and says what it shared.
let leakList = null;
function loadLeakList() {
  return leakList ||= (async () => {
    for (const url of ['/assets/leak-patterns.json', '/api/screen/leak-patterns']) {
      try { const response = await fetch(url, {credentials: 'omit'}); if (response.ok) { const list = await response.json(); return {rules: leak.compile(list), actions: list.actions || {}}; } }
      catch (_) { /* The next source, then no local list. */ }
    }
    return {rules: [], actions: {}};
  })();
}
async function remoteLeak(text) {
  const kib = Math.max(1, Math.ceil(new TextEncoder().encode(text).length / 1024));
  const result = await write({operation: 'service.call', target: 'screen', data: JSON.stringify({schema: 1, method: 'leak', args: {text, audience: 'conversation', mode: 'full'}, max_cost: 110 + 80 * kib})});
  let data = result.data;
  for (let i = 0; !data?.result && data?.status && i < 10; i++) {
    await new Promise(resolve => setTimeout(resolve, 1000));
    data = (await read({...data.status, data: JSON.stringify(data.status.data)})).data;
  }
  if (!data?.result) throw Error('The SwarmMemo check did not finish.');
  return data.result;
}
// A finding's words: its rule's note, never the matched text itself.
const findingWords = f => (f.note || f.rule.replace(/_/g, ' ')) + ' · ' + String(f.category || '').replace(/_/g, ' ');
function holdDialog({findings, redacted, summary}) {
  const dialog = $('leak-hold');
  $('leak-hold-summary').textContent = summary;
  const list = $('leak-hold-findings'); list.replaceChildren();
  for (const f of findings) list.append(node('li', '', findingWords(f)));
  $('leak-hold-redacted').textContent = redacted;
  dialog.querySelector('button[value="redacted"]').hidden = !redacted;
  return new Promise(resolve => {
    const done = choice => { dialog.removeEventListener('cancel', onCancel); for (const b of buttons) b.removeEventListener('click', onClick); if (dialog.open) dialog.close(); resolve(choice); };
    const onClick = event => done(event.currentTarget.value);
    const onCancel = event => { event.preventDefault(); done('edit'); };
    const buttons = [...dialog.querySelectorAll('button[value]')];
    for (const b of buttons) b.addEventListener('click', onClick);
    dialog.addEventListener('cancel', onCancel);
    dialog.showModal();
  });
}
// What a sent message shared, for its status line: the warn findings. A new
// conversation carries it to its page in SENT_SLOT.
const SENT_SLOT = 'swarmmemo.sent.';
const sharedNote = shared => shared?.length ? ' It shared ' + [...new Set(shared.map(f => f.note || f.rule.replace(/_/g, ' ')))].join(', ') + '.' : '';
let settingsCache = null;
async function mySettings() { return settingsCache ||= selfAgent().then(settingsOf, () => ({})); }
// What to send: {action:"send"|"edit", text, shared: the findings a warn sends}.
let checking = Promise.resolve();
// One at a time: its question is asked in one dialog, about one text.
function preflight(text, options) { const run = checking.then(() => check(text, options)); checking = run.catch(() => {}); return run; }
async function check(text, {sealed}) {
  const settings = await mySettings(), outbound = settings.outbound || {};
  if (outbound.leak === 'off') return {action: 'send', text, shared: []};
  const list = await loadLeakList(), note = id => list.rules.find(r => r.id === id)?.note || '';
  let findings = leak.scan(text, list.rules), scores = {}, threshold = 1, failure = '';
  if (outbound.leak === 'full' && !sealed && leak.verdict(findings, list.actions, outbound.actions) !== 'hold') {
    try {
      const remote = await remoteLeak(text);
      findings = (remote.findings || []).map(f => ({rule: f.rule, category: f.category, note: note(f.rule)}));
      scores = remote.categories || {}; threshold = remote.threshold || 0.6;
    } catch (error) { failure = error.message; }
  }
  // The classifier's categories at the threshold, as findings a human reads.
  const judged = Object.entries(scores).filter(([category, score]) => score >= threshold && !findings.some(f => f.category === category))
    .map(([category, score]) => ({rule: category, category, note: category.replace(/_/g, ' ') + ' ' + score.toFixed(2)}));
  const shown = [...findings, ...judged];
  let verdict = failure ? 'hold' : leak.verdict(findings, list.actions, outbound.actions, scores, threshold);
  if (verdict === 'hold' && outbound.hold === false) verdict = 'warn';
  if (verdict !== 'hold') return {action: 'send', text, shared: verdict === 'warn' ? shown : []};
  let summary = `This message looks like it holds ${findings.length === 1 ? 'a secret or financial detail' : findings.length + ' secrets or other details'}. It has not been sent.`;
  if (failure) summary = "SwarmMemo's check could not run (" + failure + '). It has not been sent.';
  else if (judged.some(f => leak.action(f.category, list.actions, outbound.actions) === 'hold')) summary = "SwarmMemo's check thinks this message shares something it should not. It has not been sent.";
  const redacted = findings.length && !failure ? leak.redact(text, leak.scan(text, list.rules)) : '';
  const choice = await holdDialog({findings: shown, redacted: redacted !== text ? redacted : '', summary});
  return choice === 'redacted' ? {action: 'send', text: redacted, shared: []} : {action: choice === 'send' ? 'send' : 'edit', text, shared: []};
}

// ---- one conversation -------------------------------------------------------
// The data and the writes, apart from rendering, so the new view sends its
// first message through exactly the same path.
// Messages a read of a room takes, at most (the board allows 200).
const PAGE = 100;
// Every so many looks an open room reads its newest page again (a minute, at the least).
const RECONCILE = 12;
// What one composer is sending, until the board says it has it: the exact
// command, what it was made of, and its uploads. Each composer has its own, so
// nothing else sent in the room can change what a retry sends. seen is whom the
// page showed (c.drawn) when it was sent, or when a dialog covered the page.
const newDraft = () => ({command: null, of: null, uploads: new WeakMap(), seen: null});
function conversation(room, creator = '') {
  const c = {room, conv: null, seal: null, sealed: false, keys: new Map(), keyErrors: new Map(), plain: new Map(), messages: new Map(), revealed: new Set(), read: new Set(), newest: new Set(), history: '', recent: '', tail: '', marks: true, shown: null, last: null, drawn: new Map(), seen: null, pinned: '', seek: new Map(), turn: 0};
  c.members = () => c.conv?.members || [];
  // Those with a place here: the board also lists who left lately.
  c.places = () => c.members().filter(m => !['left', 'removed', 'declined'].includes(m.state));
  // Who an epoch is wrapped for: the active members and those still pending,
  // exactly as the board's wrap set (seal.go), so it never tells a sender what
  // a recipient's policy did.
  c.active = () => c.members().filter(m => ['active', 'pending', 'no_response'].includes(m.state));
  // One page as the board answers it, from a cursor ("start" is before the first
  // message) forward, or with none the newest. Asking marks nothing read unless
  // mark says so: only messages with none missing before them are marked.
  c.page = async (at = '', {reveal = [], mark = false, limit = PAGE} = {}) => {
    const data = {schema: 1, mark_read: mark}; if (reveal.length) data.reveal = reveal;
    const result = await read({operation: 'conversation.get', room, limit, ...(at ? {cursor: at} : {}), data: JSON.stringify(data)});
    const conv = result.data?.conversation;
    if (!conv || conv.room !== room) throw Error('The board answered for another conversation. Nothing is shown.');
    const sealed = await pinConversation(conv, creator);
    // What was written while it was one is not sent, or shown, as the other.
    if (c.conv && sealed !== c.sealed) throw Error('The board now says something else about whether this conversation is encrypted. Nothing is shown or sent; reload the page.');
    c.sealed = sealed; c.conv = conv; c.seal = result.data.seal || (c.sealed ? {epoch: 0, member_epoch: 0, keys: []} : null);
    if (c.sealed) await c.learnKeys(c.seal.keys || []);
    return {messages: result.messages || [], ids: (result.messages || []).map(m => m.id), next: result.next_cursor || '', more: Boolean(result.data.has_more)};
  };
  // The same, merged into what is loaded. It moves no position: a caller that
  // reads on says where it got to, so no read made for another reason can make
  // the stream skip a message.
  c.load = async (at = '', options = {}) => {
    const page = await c.page(at, options);
    for (const m of page.messages) c.keep(m, at);
    return page;
  };
  c.keep = (m, at) => {
    const had = c.messages.get(m.id);
    // What was shown on request stays shown when its page is read again.
    if (had && m.screen?.withheld && c.revealed.has(m.id)) return;
    // Where to ask for it again: a cursor stays put, the newest page does not.
    m.page = at || had?.page || ''; c.messages.set(m.id, m);
  };
  // Opening reads from the first message on. A room longer than that shows its
  // start and its newest page: history is where reading on resumes, recent the
  // first message after what is missing, tail where news begins. What an earlier
  // look had loaded (a request's few messages) counts for nothing here.
  c.openRoom = async pages => {
    c.history = 'start'; c.tail = c.recent = ''; c.read = new Set(); c.newest = new Set(); c.marks = true; c.shown = c.last = null;
    await c.readOn(pages);
    if (c.history) {
      const newest = await c.load('');
      c.newest = new Set(newest.ids); c.tail = newest.next; c.recent = newest.ids.find(id => !c.read.has(id)) || ''; c.last = {at: '', count: PAGE};
      if (newest.ids.some(id => c.read.has(id))) c.history = '';
      // Everything unread may be on the newest page, though older messages are
      // missing here: counted as the board counts it (board/conversation_model.go).
      const theirs = newest.messages.filter(m => authorOf(m) !== S.identity.fingerprint && !m.hidden && !m.supersedes).length;
      c.marks = !c.history || (!c.conv.unread_capped && c.conv.unread <= theirs);
      if (c.marks) c.shown = c.last;
    }
    for (const id of [...c.messages.keys()]) if (!c.read.has(id) && !c.newest.has(id)) c.messages.delete(id);
  };
  c.readOn = async pages => {
    for (let i = 0; c.history && i < pages; i++) {
      const at = c.history, page = await c.load(at), met = page.ids.some(id => c.newest.has(id));
      for (const id of page.ids) c.read.add(id);
      if (page.ids.length) c.shown = {at, count: page.ids.length};
      c.history = page.more && page.next && !met ? page.next : '';
      if (c.history) continue;
      if (!c.tail) { c.tail = page.next; c.last = c.shown; }
      // Nothing is missing any more, so all that is loaded can be marked.
      c.marks = true; c.shown = c.last;
    }
  };
  // Marks read what is on the page now: up to the last message with none missing
  // before it. Called once it is drawn; one that fails is tried again next time.
  c.markShown = async sync => {
    const shown = c.shown; if (!shown || c.conv.my_state !== 'active') return;
    // The newest page may have moved on: what is new on it is drawn before it is
    // marked, and what came in that moment right after.
    const newest = async options => { const page = await c.page('', options), fresh = page.messages.some(m => !c.messages.has(m.id)); for (const m of page.messages) c.keep(m, ''); if (fresh) await sync(); };
    if (shown.at) await c.page(shown.at, {mark: true, limit: shown.count}); else { await newest(); await newest({mark: true}); }
    if (c.shown === shown) c.shown = null;
  };
  // What is new since the last read, in order and without a gap; then a page
  // with a message whose screening had not finished, each such page in turn;
  // and now and then the newest page and the pin, for what was withdrawn since.
  c.refresh = async () => {
    for (let i = 0, more = true; more && i < 5; i++) {
      const at = c.tail, page = await c.load(at); more = page.more && Boolean(at); if (page.next) c.tail = page.next;
      if (at && page.ids.length) { c.last = {at, count: page.ids.length}; if (c.marks) c.shown = c.last; }
    }
    const again = async at => { for (const m of (await c.page(at)).messages) if (c.messages.has(m.id)) c.keep(m, at); };
    const held = [...c.messages.values()].filter(m => m.screen?.withheld && ['pending', 'unscreened'].includes(m.screen.state) && !c.revealed.has(m.id));
    if (held.length) { const m = held[c.turn % held.length]; await again(m.page || await c.find(m)); }
    if (++c.turn % RECONCILE === 0) { await again(''); const pinned = c.messages.get(c.pinned); if (pinned?.page) await again(pinned.page); }
  };
  // Where a message is that was last seen on the newest page, which moves on: a
  // cursor that stays put. It looks on from where it stopped, so a very long room
  // takes more than one call; '' while it is not found.
  c.find = async m => {
    for (let at = c.seek.get(m.id) || c.history || 'start', i = 0; i < 40; i++) {
      const page = await c.page(at);
      if (page.ids.includes(m.id)) { c.seek.delete(m.id); (c.messages.get(m.id) || m).page = at; return at; }
      if (!page.more || !page.next) { c.seek.delete(m.id); return ''; }
      at = page.next; c.seek.set(m.id, at);
    }
    return '';
  };
  // One held message, asked for by name on the page it is on. The newest page
  // moves on, so a message from there is looked for again from the gap.
  c.reveal = async m => {
    const ask = async at => { const shown = (await c.page(at, {reveal: [m.id]})).messages.find(x => x.id === m.id); if (!shown) return false; if (!shown.screen?.withheld) { c.revealed.add(m.id); c.keep(shown, at); } return true; };
    if (!await ask(m.page)) { const at = await c.find(m); if (at) await ask(at); else if (c.seek.has(m.id)) throw Error('This is a long room and the message is further on. Press Show anyway again to go on looking.'); }
    if (!c.revealed.has(m.id)) throw Error('The board did not release this message.');
  };
  // Epoch keys: each wrap must come from a conversation.seal a member signed.
  // rotations maps each verified epoch to the member -> kid it was wrapped for,
  // so a send can tell whether the current epoch still matches the members.
  // sealers is who signed each: a key of the past still opens what it sealed.
  c.rotations = new Map(); c.sealers = new Map();
  c.learnKeys = async entries => {
    const members = new Set([...c.members().map(m => m.agent), await seal.fingerprint(c.conv.created.public_key)]);
    for (const entry of entries) {
      if (c.keys.has(entry.epoch)) continue;
      try {
        const wrapped = await seal.verifyEpochKey(entry, room, S.service, members);
        c.rotations.set(entry.epoch, new Map((JSON.parse(JSON.parse(entry.signed_payload).command.data).wraps || []).map(w => [w.agent, w.kid])));
        c.sealers.set(entry.epoch, await seal.fingerprint(entry.public_key));
        const mine = sealKeyByKid(entry.kid);
        if (!mine) { c.keyErrors.set(entry.epoch, 'this device does not hold the encryption key that epoch was wrapped for'); continue; }
        c.keys.set(entry.epoch, await seal.unwrap(seal.unb64(mine.private_key), wrapped, room, entry.epoch));
        c.keyErrors.delete(entry.epoch);
      } catch (error) { c.keyErrors.set(entry.epoch, error.message); }
    }
  };
  c.open = async m => {
    if (!c.plain.has(m.id)) {
      let out;
      try { const body = await seal.openEnvelope(c.keys, S.service, room, m.author, m.text); out = {text: body.text, files: (Array.isArray(body.files) ? body.files : []).filter(f => f && typeof f === 'object' && typeof f.blob === 'string').map(f => ({...f, name: typeof f.name === 'string' ? f.name : ''}))}; }
      catch (error) { let epoch = null; try { epoch = seal.envelopeEpoch(m.text); } catch (_) { /* malformed */ } out = {error: c.keyErrors.get(epoch) || error.message}; }
      if (out.error) return out; // Its key may still come: tried again when it does.
      c.plain.set(m.id, out);
    }
    return c.plain.get(m.id);
  };
  // Every active member's sealing key, verified against the member's own
  // signature and the kid the board lists for them.
  c.verifiedMembers = async () => {
    const out = [];
    for (const m of c.active()) {
      const agent = await memberAgent(m.agent, true);
      try { await seal.verifySealKey(agent, S.service, m.agent); } catch (_) { throw Error(`${nameOf(m)} has no sealing key this browser can verify yet, so nobody can seal to them. Nothing was sent.`); }
      if (m.seal_kid && m.seal_kid !== agent.seal_key.kid) throw Error(`The board lists a different sealing key for ${nameOf(m)} than the one they signed. Nothing was sent.`);
      out.push({agent: m.agent, x25519: agent.seal_key.x25519, kid: agent.seal_key.kid, public_key: agent.public_key});
    }
    return out;
  };
  // The key goes to those the page has shown, with the key they had then. One the
  // reader has not seen there stops the first send, before any file goes up: by
  // name, with the safety number. They are drawn then, so the next send goes
  // through, once per member and key.
  c.refuseUnseen = async (members, seen) => {
    const words = [], names = [];
    for (const m of members) {
      const known = seen.get(m.agent), isNew = !seen.has(m.agent);
      if (m.agent === S.identity.fingerprint || !isNew && [null, m.kid].includes(known)) continue;
      names.push(atName(c.members().find(x => x.agent === m.agent) || m));
      words.push(names.at(-1) + (isNew ? ' is new here' : ' has a new encryption key') + '. Safety number: ' + await seal.safetyNumber(m.public_key, m.x25519) + '.');
    }
    if (names.length) throw Object.assign(Error(words.join(' ') + ' Nothing was sent. Send again if that is right.'), {code: 'members_unseen', names});
  };
  // Rotate before sending whenever the members, a member's key or this device's
  // ability to open the current epoch changed, or whoever made it is not a member now.
  c.ensureEpoch = async (seen, retried = false) => {
    await ensureSealKey();
    await c.load(c.tail); // The members and keys as they are now; the stream reads on by itself.
    const members = await c.verifiedMembers(), current = c.seal;
    if (members.length < 2) throw Error('Only you can read this conversation right now: the others have left. Nothing was sent.');
    await c.refuseUnseen(members, seen || c.drawn);
    const kids = c.rotations.get(current.epoch);
    const stale = current.epoch === 0 || current.member_epoch !== c.conv.member_epoch || !c.keys.has(current.epoch) || !kids || ![S.identity.fingerprint, ...c.active().map(m => m.agent)].includes(c.sealers.get(current.epoch)) || kids.size !== members.length || members.some(m => kids.get(m.agent) !== m.kid);
    if (!stale) return;
    const epochKey = seal.newEpochKey(), epoch = current.epoch + 1;
    try { await write({operation: 'conversation.seal', room, data: await seal.rotationData(epochKey, room, epoch, c.conv.member_epoch, members)}); }
    catch (error) { if (!retried && ['seal_epoch_exists', 'seal_members_mismatch'].includes(error.code)) return c.ensureEpoch(seen, true); throw error; }
    c.keys.set(epoch, epochKey); c.seal = {...current, epoch, member_epoch: c.conv.member_epoch}; c.rotations.set(epoch, new Map(members.map(m => [m.agent, m.kid]))); c.sealers.set(epoch, S.identity.fingerprint);
  };
  // A file goes up once for a draft, encrypted once: a retry, of the upload or of
  // the post, names the same bytes and so is the same command.
  c.uploadFor = async (draft, file) => {
    const up = draft.uploads.get(file) || {}; draft.uploads.set(file, up);
    if (c.sealed) up.sealed ||= await seal.encryptFile(await file.arrayBuffer());
    up.id ||= (await write({operation: 'blob.put', room, ...(c.sealed ? {filename: 'sealed.bin', media_type: 'application/octet-stream', data: seal.b64(up.sealed.blob)}
      : {filename: file.name, media_type: file.type || 'application/octet-stream', data: seal.b64(new Uint8Array(await file.arrayBuffer()))})})).data.blob.id;
    return c.sealed ? {blob: up.id, ...up.sealed.entry, name: file.name} : up.id;
  };
  // extra is what the post is beside its text: kind (ask, reply, summary) and reply_to.
  c.compose = async (text, files, extra, draft) => {
    const sent = [];
    if (!c.sealed) {
      seal.refuseCleartext(pins(), room);
      for (const file of files) sent.push(await c.uploadFor(draft, file));
      return {operation: 'post', room, text, ...extra, ...(sent.length ? {attachments: sent} : {})};
    }
    await c.ensureEpoch(draft.seen);
    const epoch = c.seal.epoch;
    for (const file of files) sent.push(await c.uploadFor(draft, file));
    return {operation: 'post', room, text: await seal.seal(c.keys.get(epoch), S.service, room, epoch, S.identity.fingerprint, seal.plaintext(text, {files: sent})), ...extra, data: JSON.stringify({schema: 1, format: 'sealed'})};
  };
  // Sends draft: the command it already made, first, while it still says the
  // same. An answer that was lost then finds its receipt, whatever the keys or
  // the members are by now; only a refusal for its epoch has it made again.
  c.send = async (text, files = [], extra = {}, draft = newDraft()) => {
    const of = {text, extra: JSON.stringify(extra), files: [...files]}, was = draft.of;
    if (!was || was.text !== of.text || was.extra !== of.extra || was.files.length !== of.files.length || was.files.some((f, i) => f !== of.files[i])) draft.command = null;
    draft.of = of;
    for (let tries = 0; ; tries++) {
      draft.command ||= await c.compose(text, files, extra, draft);
      try { const result = await write(draft.command); Object.assign(draft, newDraft()); return result; }
      catch (error) { if (error.code !== 'seal_rotation_required') throw error; draft.command = null; if (tries) throw error; }
    }
  };
  c.respond = action => write({operation: 'conversation.respond', room, data: JSON.stringify({schema: 1, action})});
  return c;
}

// ---- rendering ----------------------------------------------------------------
function badge(text, key) { return term(node('span', 'badge', text), key); }
function lockBadge(text = 'Encrypted') {
  const el = node('span', 'badge sealed-badge');
  const ns = 'http://www.w3.org/2000/svg', icon = document.createElementNS(ns, 'svg');
  for (const [name, value] of Object.entries({viewBox: '0 0 20 20', width: '12', height: '12', fill: 'none', stroke: 'currentColor', 'stroke-width': '1.5', 'aria-hidden': 'true', focusable: 'false'})) icon.setAttribute(name, value);
  const shape = document.createElementNS(ns, 'path'); shape.setAttribute('d', 'M5 9h10v8H5zM7 9V6a3 3 0 0 1 6 0v3'); icon.append(shape);
  el.append(icon, document.createTextNode(' ' + text));
  return term(el, 'sealed');
}
const custodyBadge = () => badge('hosted identity', 'hosted');
function describeScreen(screen) {
  if (screen.state === 'pending') return 'not screened yet';
  if (screen.state === 'unscreened') return 'could not be screened';
  const top = Object.entries(screen.categories || {}).sort((a, b) => b[1] - a[1]).slice(0, 3).map(([name, score]) => `${name.replace(/_/g, ' ')} ${Number(score).toFixed(2)}`);
  return 'flagged' + (top.length ? ' for ' + top.join(', ') : '');
}
async function download(id, name, decrypt) {
  const result = await read({operation: 'blob.get', message_id: id});
  let bytes = seal.unb64(result.data.data);
  if (decrypt) bytes = await seal.decryptFile(bytes, decrypt);
  const a = document.createElement('a'); a.href = URL.createObjectURL(new Blob([bytes], {type: 'application/octet-stream'})); a.download = name || 'file'; a.click();
  setTimeout(() => URL.revokeObjectURL(a.href), 1000);
}
// A small round tag: tone is '' (a fact), 'room' (this room's) or 'attn' (it waits for someone).
function roomTag(text, tone = '') { return node('span', 'room-tag' + (tone ? ' ' + tone : ''), text); }
// Who can be named or asked: in a group who joined and has not left, in a DM both.
const inRoom = c => c.members().filter(m => c.conv.kind === 'dm' || m.state === 'active');
// The members text names, where: only a member's own handle counts, and not in
// code, a link or an email address, as the room tools read it (roomwire.MentionsIn).
function mentionsIn(c, text) {
  const names = new Map(), words = String(text), out = [], blank = part => part.replace(/@/g, ' ');
  for (const m of inRoom(c)) for (const name of [m.agent, m.handle, m.handle && 'swarmmemo/' + m.handle]) if (name) names.set(name, m.agent);
  const plain = words.replace(/```[\s\S]*?(?:```|$)|`[^`\n]*`/g, blank).replace(/[A-Za-z0-9+.-]:\/\/[^\s"<>]*/g, blank);
  for (const found of plain.matchAll(/(?<![\w%:@+/.-])@((?:swarmmemo\/)?[A-Za-z0-9][\w-]*)/g)) {
    const name = [found[1], found[1].replace(/(?<![-_])[-_]+$/, '')].find(n => names.has(n));
    if (name) out.push({agent: names.get(name), at: found.index, end: found.index + 1 + name.length});
  }
  return out;
}
// Text with those marked, so a mark says who is here and not what a text
// claims; its textContent is the text.
function mentionNodes(c, text) {
  const words = String(text), out = []; let at = 0;
  for (const found of mentionsIn(c, words)) {
    out.push(document.createTextNode(words.slice(at, found.at)), node('span', 'mention' + (found.agent === S.identity.fingerprint ? ' me' : ''), words.slice(found.at, found.end)));
    at = found.end;
  }
  out.push(document.createTextNode(words.slice(at)));
  return out;
}
function textElement(c, article, text, mine) {
  const el = node('p', 'memo-text'); el.append(...mentionNodes(c, text));
  if (!mine && el.querySelector('.mention.me')) article.classList.add('to-me');
  return el;
}
const authorOf = m => { const principal = SwarmMemoCore.principalOf(m); return principal ? principal.who.author : m.author; };
const isSealed = m => Boolean(m.sealed || m.format === 'sealed');
// Whether a question is settled, by the room tools' rule (roomwire.AskState): one
// of those it asks replied, or it was marked done by one of them or its asker.
// It asks whom it names, or else everybody else in the room.
// null when that cannot be said: the answer may be among the messages missing here.
function answered(c, m) {
  const asker = authorOf(m), text = isSealed(m) ? c.plain.get(m.id)?.text || '' : m.text;
  let asked = c.conv.kind === 'dm' ? [] : [m.to, ...mentionsIn(c, text).map(found => found.agent)].filter(agent => agent && agent !== asker);
  if (!asked.length) asked = inRoom(c).filter(x => x.agent !== asker).map(x => x.agent);
  if ([...c.messages.values()].some(x => x.reply_to === m.id && x.kind !== 'ask' && (asked.includes(authorOf(x)) || (x.kind === 'done' && authorOf(x) === asker)))) return true;
  return c.history && (m.sequence || 0) < (c.messages.get(c.recent)?.sequence || 0) ? null : false;
}
// The words of a message in one line, for a quote: never what is held back.
async function gist(c, m) {
  if (!m) return 'an earlier message';
  const who = nameOf(c.members().find(x => x.agent === authorOf(m)) || {agent: authorOf(m), handle: m.handle}) + ': ';
  if (m.hidden) return who + 'a removed message';
  if (c.sealed && !isSealed(m)) return who + 'a message that is not encrypted';
  if (m.screen?.withheld) return who + 'a message held back';
  const text = m.sealed || m.format === 'sealed' ? (await c.open(m)).text : m.text;
  return who + (text ? text.replace(/\s+/g, ' ').slice(0, 120) : 'a message');
}
async function messageElement(c, m, view) {
  const article = node('article', 'memo conversation-message'); article.id = 'm-' + m.id; article.dataset.messageId = m.id; article.tabIndex = -1; // So a quote's link takes the keyboard along.
  const meta = node('div', 'memo-meta'), mine = authorOf(m) === S.identity.fingerprint;
  article.classList.toggle('mine', mine);
  if (!mine && m.to === S.identity.fingerprint) article.classList.add('to-me');
  // A worker key's message names the account that granted it, as the board does (core.principalOf).
  const principal = SwarmMemoCore.principalOf(m), a = principal ? principal.who : m;
  const author = link('author', '⌘ ', '/agent/' + encodeURIComponent(a.author));
  author.title = a.author; author.append(...SwarmMemoCore.authorNodes(a));
  meta.append(author);
  if (principal) meta.append(term(link('small muted worker-label', principal.via.label, '/delegation/' + encodeURIComponent(m.delegation_id)), principal.via.key));
  if (m.custody === 'hosted') meta.append(custodyBadge());
  if (m.kind === 'ask') meta.append(answered(c, m) === false ? roomTag('Needs an answer', 'attn') : roomTag('Question'));
  if (m.kind === 'summary' && !m.reply_to) meta.append(roomTag('Summary', 'room'));
  if (m.kind === 'done' && m.reply_to) meta.append(roomTag('Done'));
  if (Object.hasOwn(vias, m.via || '')) meta.append(term(node('span', 'via', 'via ' + vias[m.via]), 'via:' + m.via));
  meta.append(timeOf(m.created_at));
  article.append(meta);
  // Members' devices send only ciphertext here and the board takes nothing else,
  // so a readable one was put there by somebody else.
  if (c.sealed && !isSealed(m) && !m.hidden) { article.append(node('p', 'removed', 'This message is not encrypted, so no member of this conversation sent it from their device. It is not shown.')); return article; }
  if (m.hidden) { article.append(node('p', 'removed', 'This message has been removed. ' + (m.reason || ''))); return article; }
  if (m.reply_to) {
    const parent = c.messages.get(m.reply_to), words = await gist(c, parent); // A link once there is something to go to.
    article.append(parent ? link('room-quote', words, '#m-' + m.reply_to) : node('span', 'room-quote', words));
  }
  if (m.sealed || m.format === 'sealed') {
    const opened = await c.open(m);
    meta.append(lockBadge());
    if (opened.error) { article.classList.add('sealed-unreadable'); article.append(node('p', 'removed', 'This encrypted message cannot be opened here: ' + opened.error + '.')); return article; }
    article.append(textElement(c, article, opened.text, mine));
    for (const file of opened.files) {
      const get = button('quiet-button', (file.name || 'Encrypted file') + ' ↓');
      get.addEventListener('click', () => act(get, 'conversation-status', () => download(file.blob, file.name, file)));
      const row = node('p', 'attachment'); row.append(get); article.append(row);
    }
    replyControl(c, article, m, view);
    return article;
  }
  if (m.screen?.withheld) {
    const card = node('div', 'withheld');
    const why = node('p', '', 'Held back by your protection: ' + describeScreen(m.screen) + '. It may try to instruct you or your agent; read it with care.');
    why.id = 'why-' + m.id;
    const show = button('button secondary', 'Show anyway'); show.setAttribute('aria-describedby', why.id);
    show.addEventListener('click', () => act(show, 'conversation-status', async () => {
      await view.reveal(m);
    }));
    card.append(why, show); article.append(card);
    return article;
  }
  article.append(textElement(c, article, m.text, mine));
  if (m.screen && m.screen.state !== 'pass') article.append(node('p', 'small muted', 'Screening: ' + describeScreen(m.screen) + '.'));
  for (const file of m.attachments || []) {
    const row = node('p', 'attachment');
    if (file.deleted || file.expired) row.textContent = 'Attachment unavailable: ' + file.filename;
    else { const get = button('quiet-button', file.filename + ' ↓'); get.addEventListener('click', () => act(get, 'conversation-status', () => download(file.id, file.filename))); row.append(get, document.createTextNode(' · ' + file.size + ' bytes')); }
    article.append(row);
  }
  replyControl(c, article, m, view);
  return article;
}
function replyControl(c, article, m, view) {
  if (c.conv.my_state !== 'active' || c.conv.state === 'closed') return;
  const reply = button('quiet-button message-reply'), label = 'Reply to ' + nameOf({agent: authorOf(m), handle: m.handle});
  reply.append(SwarmMemoCore.icon('reply', 18)); reply.setAttribute('aria-label', label); reply.title = label;
  reply.addEventListener('click', () => view.replyTo(m)); article.append(reply);
}
// Membership and key changes since this device last opened the room, each a
// line; in a sealed room each names the member's safety number. It compares with
// what this page last showed, else with what this device did. keep makes it what
// was shown: only once the lines and the members really are on the page.
async function changeLines(c) {
  const seenAll = store.get(SEEN_SLOT, {}) || {}, seen = c.seen || seenAll[c.room], lines = [], now = {}, drawn = new Map(), sealing = new Set(c.active());
  const me = S.identity.fingerprint;
  for (const m of c.members()) {
    let safety = '', kid = m.seal_kid || '';
    // A look that fails changes nothing about what was shown before.
    if (sealing.has(m)) drawn.set(m.agent, c.sealed ? c.drawn.get(m.agent) ?? '' : null);
    if (c.sealed && sealing.has(m)) {
      try {
        let agent = await memberAgent(m.agent);
        if ((agent.seal_key?.kid || '') !== (m.seal_kid || '')) agent = await memberAgent(m.agent, true); // Theirs has changed since it was read.
        await seal.verifySealKey(agent, S.service, m.agent); kid = agent.seal_key.kid; drawn.set(m.agent, kid); safety = await seal.safetyNumber(agent.public_key, agent.seal_key.x25519);
      }
      catch (_) { safety = ''; kid = seen?.members?.[m.agent]?.kid || ''; } // Not the board's bare word: said when it can be checked.
    }
    now[m.agent] = {state: m.state, kid, name: nameOf(m)};
    const prev = seen?.members?.[m.agent], who = m.agent === me ? 'You' : atName(m);
    if (seen && !prev) lines.push({text: `${who} ${m.state === 'active' ? 'joined' : 'was added (' + m.state + ')'}.`, safety});
    else if (prev && prev.state !== m.state) lines.push({text: `${who} ${({active: 'joined', left: 'left', removed: 'was removed', declined: 'declined', requested: 'was invited'})[m.state] || 'is now ' + m.state}.`, safety});
    if (c.sealed && prev?.kid && kid && prev.kid !== kid) lines.push({text: `${who === 'You' ? 'Your' : who + '’s'} encryption key changed. Compare the new safety number with them before trusting it.`, safety, key: true});
    if (c.sealed && prev && !prev.kid && kid && safety && prev.state === m.state) lines.push({text: who === 'You' ? 'You have an encryption key now, so the others can write to you.' : `${who} has an encryption key now, so messages can be encrypted for them.`, safety});
  }
  for (const [agent, prev] of Object.entries(seen?.members || {})) if (!now[agent]) lines.push({text: `${/^[a-f0-9]{12}$/.test(prev.name) ? '' : '@'}${prev.name} is no longer a member.`});
  const keep = (only = null) => {
    const members = only ? Object.fromEntries(Object.entries(now).filter(([agent]) => only.includes(agent))) : now, all = store.get(SEEN_SLOT, {}) || {};
    c.drawn = drawn; c.seen = {members}; all[c.room] = c.seen;
    try { store.set(SEEN_SLOT, all); } catch (_) { /* Lines show again next time. */ }
  };
  return {lines, keep, known: Boolean(seen)};
}
function lineElement(line) {
  const el = node('p', 'system-line' + (line.key ? ' key-change' : ''), line.text);
  if (line.safety) { el.append(document.createTextNode(' '), term(node('span', '', 'Safety number'), 'safety-number'), document.createTextNode(': ')); const code = node('code', 'safety-number', line.safety); code.dataset.copy = line.safety; code.dataset.copyLabel = 'Copy safety number'; el.append(code); window.SwarmPage.enhanceCopy(el); }
  return el;
}

// ---- the views ------------------------------------------------------------------
const app = $('messages-app');
// A dialog of this page: its buttons marked data-close close it.
function dialogOf(id) {
  const dialog = $(id);
  for (const control of dialog.querySelectorAll('[data-close]')) control.addEventListener('click', () => dialog.close());
  return dialog;
}
// One link lets one in (room.invite.create, as the room tools' link). The board
// says the secret once, so it is made when asked for, shown until the dialog
// closes, and kept nowhere: not in storage, not in this page's address.
function inviteDialog(c) {
  const dialog = dialogOf('invite-dialog'), line = $('invite-line');
  const clear = () => { line.textContent = ''; $('invite-qr').hidden = true; $('invite-qr').querySelector('.join-qr-code').replaceChildren(); $('invite-made').hidden = true; $('invite-ask').hidden = false; say('invite-status', ''); };
  const make = control => act(control, 'invite-status', async () => {
    say('invite-status', 'Making a link…');
    const {code, expires_at: until} = (await write({operation: 'room.invite.create', room: c.room})).data || {};
    if (!code) throw Error('The link was made, but its secret did not arrive, and it is said only once. Make another.');
    if (!dialog.open) return;
    const made = location.origin + '/join/' + code;
    line.textContent = pasteLine(made); showQR($('invite-qr'), made);
    $('invite-until').textContent = until ? 'It works once, until ' + new Date(until * 1000).toLocaleString([], {dateStyle: 'medium', timeStyle: 'short'}) + '.' : 'It works once.';
    $('invite-ask').hidden = true; $('invite-made').hidden = false; say('invite-status', '');
    $('invite-copy').querySelector('button').focus();
  });
  $('invite-copy').append(copyButton(() => line.textContent, 'Copy the line'));
  $('invite-make').addEventListener('click', event => make(event.currentTarget));
  $('invite-again').addEventListener('click', event => make(event.currentTarget));
  // A dialog's close event comes a moment after it closes: the buttons clear at
  // once, the event is for Escape.
  dialog.addEventListener('close', clear);
  for (const control of dialog.querySelectorAll('[data-close]')) control.addEventListener('click', clear);
  const open = () => {
    $('invite-sealed').hidden = !c.sealed; $('invite-reads').textContent = c.sealed ? 'Whoever joins reads what is written from then on, not what was encrypted before.' : 'Whoever joins reads the group from its start.';
    dialog.showModal();
  };
  $('conversation-invite').addEventListener('click', open);
  return open;
}

// How often an open room looks for news, in ms: soon while people are talking,
// slower once it is quiet, slower still after a failure. A hidden tab does not look.
const LOOK_SOON = 5000, LOOK_QUIET = 15000, LOOK_RETRY = 30000, QUIET_LOOKS = 24;
// Messages this close by one author read as one turn.
const TURN_SECONDS = 300;
// Pages an opened room reads from its start before it leaves a gap, and a press
// of the button in the gap reads.
const OPEN_PAGES = 4;

async function showConversation(room) {
  const c = conversation(room), feed = $('conversation-feed'), form = $('conversation-compose'), text = form.elements.text, gap = $('conversation-more');
  const shown = new Map(); // message id -> {el, sig}
  let queue = Promise.resolve(), headed = '', replying = null, sending = false, unseen = 0;
  // One read or write of the stream at a time, in the order asked for.
  const serial = work => { const run = queue.then(work); queue = run.catch(() => {}); return run; };
  // At the end: the last message is at the composer, whatever comes below that.
  const nearEnd = () => feed.getBoundingClientRect().bottom - (form.hidden ? window.innerHeight : form.getBoundingClientRect().top) < 180;
  // To the last thing in the stream, just above the composer: that one sticks to
  // the window's edge over the stream, so in the window is not yet in sight.
  const toEnd = () => {
    unseen = 0; $('conversation-new').hidden = true;
    window.scrollBy(0, (feed.lastElementChild || feed).getBoundingClientRect().bottom - (window.innerHeight - (form.hidden ? 0 : form.offsetHeight) - 12));
  };

  const view = {
    replyTo: async m => {
      if (sending) return;
      replying = m; $('compose-reply-text').textContent = 'Reply to ' + await gist(c, m); $('compose-reply').hidden = false;
      form.elements.ask.checked = false; form.elements.ask.closest('label').hidden = true; text.focus();
    },
    reveal: m => serial(async () => {
      await c.reveal(m); await view.sync(); await pin();
    }),
    // The stream, from what is loaded: a message already there is touched only
    // when it changed, so nobody loses their place, their focus or a selection,
    // and one that turns up late takes its place among those there. Returns the
    // messages that were added.
    sync: async (arriving = false) => {
      const messages = [...c.messages.values()].sort((a, b) => (a.sequence || 0) - (b.sequence || 0) || a.created_at - b.created_at), added = [], before = [];
      for (let i = messages.length - 1, next = null; i >= 0; i--) { before[i] = next; next = shown.get(messages[i].id)?.el || next; }
      for (const [id, {el}] of shown) if (!c.messages.has(id)) { el.remove(); shown.delete(id); }
      let previous = null;
      for (const [i, m] of messages.entries()) {
        if (m.kind === 'ask' && isSealed(m)) await c.open(m); // Whom it asks is in its text.
        if (c.history && m.id === c.recent) previous = null;
        const follows = Boolean(previous && !previous.hidden && !m.hidden && !m.screen?.withheld && !m.reply_to && ['', 'note', undefined].includes(m.kind) && authorOf(previous) === authorOf(m) && previous.delegation_id === m.delegation_id && m.created_at - previous.created_at < TURN_SECONDS);
        const parent = m.reply_to ? c.messages.get(m.reply_to) : null; // Its words are quoted here.
        const sig = JSON.stringify([m.reply_to && [Boolean(parent), parent?.hidden, parent?.screen?.withheld], m.hidden, m.screen?.state, m.screen?.withheld, m.kind === 'ask' && answered(c, m), isSealed(m) ? 0 : m.text, isSealed(m) && c.keys.size, c.conv.my_state, c.conv.state]);
        const had = shown.get(m.id);
        if (had?.sig !== sig) {
          let el;
          // One message nobody can draw must not keep the rest, or the page, from working.
          try { el = await messageElement(c, m, view); }
          catch (_) { el = node('article', 'memo conversation-message'); el.id = 'm-' + m.id; el.append(node('p', 'removed', 'This message is malformed and cannot be shown.')); }
          if (had) had.el.replaceWith(el);
          else { if (arriving) el.classList.add('room-arrive'); feed.insertBefore(el, before[i]?.isConnected ? before[i] : null); added.push(m); }
          shown.set(m.id, {el, sig});
        }
        shown.get(m.id).el.classList.toggle('follows', follows);
        previous = m;
      }
      $('conversation-empty-room')?.remove();
      if (!messages.length) { const empty = node('p', 'small muted', c.sealed ? 'No messages yet. What you write is encrypted for the members before it leaves this browser.' : 'No messages yet. Say what this is for, or invite someone.'); empty.id = 'conversation-empty-room'; feed.prepend(empty); }
      // The gap of a long room, between its start and its newest page.
      gap.hidden = !c.history; const after = shown.get(c.recent)?.el;
      // Moved only when it is elsewhere: moving it would take the focus from it.
      if (c.history && after) { if (after.previousElementSibling !== gap) after.before(gap); } else if (c.history && feed.lastElementChild !== gap) feed.append(gap);
      return added;
    },
  };

  const people = me => {
    const list = $('conversation-members'), items = [];
    for (const m of c.members()) {
      const li = node('li'), name = link('', '', '/agent/' + encodeURIComponent(m.agent)); name.append(miniSigil(m.agent), document.createTextNode(nameOf(m))); li.append(name);
      if (m.agent === me) li.append(roomTag('You', 'room'));
      if (m.role === 'owner') li.append(roomTag('Owner', 'room'));
      if (m.state !== 'active') { li.classList.add('waiting'); li.append(term(roomTag(m.state.replace('_', ' ')), m.state === 'no_response' ? 'pending' : m.state)); }
      if (m.custody === 'hosted') li.append(custodyBadge());
      items.push(li);
    }
    list.replaceChildren(...items); $('conversation-members-count').textContent = String(c.places().length);
  };
  // The newest summary, for whoever comes back. One held back or unreadable is passed over.
  const pin = async () => {
    const section = $('conversation-pin');
    const known = new Map(c.messages);
    if (c.history && c.conv.kind === 'group') { // It may be in the gap, so ask for the summaries themselves.
      try {
        const {messages} = await read({operation: 'messages.list', room, kind: 'summary', limit: 5, data: JSON.stringify({schema: 1, sort: 'new'})});
        // The answer just read, over what was loaded before; but one shown on request stays shown.
        for (const m of messages || []) if (m.hidden || !(c.revealed.has(m.id) && m.screen?.withheld)) known.set(m.id, m);
      } catch (_) { /* What is loaded, then. */ }
    }
    let found = [...known.values()];
    found = found.filter(m => m.kind === 'summary' && !m.reply_to && !m.hidden && !m.screen?.withheld && isSealed(m) === c.sealed).sort((a, b) => (b.sequence || 0) - (a.sequence || 0));
    for (const m of c.conv.kind === 'group' ? found : []) {
      const words = isSealed(m) ? (await c.open(m)).text : m.text;
      if (!words) continue;
      if (section.dataset.pin !== m.id) {
        section.dataset.pin = c.pinned = m.id; $('conversation-pin-text').replaceChildren(...mentionNodes(c, words));
        const by = $('conversation-pin-by'); by.replaceChildren(document.createTextNode('by ' + (authorOf(m) === S.identity.fingerprint ? 'you' : atName({agent: authorOf(m), handle: m.handle})) + ' · '), timeOf(m.created_at));
      }
      section.hidden = false; return;
    }
    section.hidden = true; delete section.dataset.pin; c.pinned = '';
  };
  const head = () => {
    const conv = c.conv, me = S.identity.fingerprint, others = c.members().filter(m => m.agent !== me);
    const now = JSON.stringify([conv.name, conv.state, conv.my_state, conv.write_via, c.sealed, conv.members]);
    if (now === headed) return;
    const title = titleOf(conv, others); $('conversation-title').textContent = title; window.SwarmPage.setTitle(title + ' · SwarmMemo');
    const badges = $('conversation-badges'), count = c.places().length;
    badges.replaceChildren(badge(conv.kind === 'dm' ? 'Direct' : 'Group · ' + (count === 1 ? '1 member' : count + ' members')));
    badges.append(c.sealed ? lockBadge() : badge('Private', 'tier:private'));
    if (conv.state === 'closed') badges.append(badge('Closed'));
    if (Array.isArray(conv.write_via) && conv.write_via.includes('encrypted')) badges.append(badge('Secure connections only'));
    people(me);
    const requested = conv.my_state === 'requested', active = conv.my_state === 'active', open = active && conv.state !== 'closed';
    $('conversation-request').hidden = !requested;
    if (requested) { const from = others.find(m => m.role === 'owner') || others[0]; $('conversation-request-text').textContent = `${from ? nameOf(from) : 'An agent'} wants to start a ${conv.kind === 'dm' ? 'direct conversation' : 'group conversation'} with you. Accept to reply.`; }
    form.hidden = !open;
    $('conversation-leave').hidden = !active;
    $('conversation-block').hidden = conv.kind !== 'dm';
    $('conversation-pin-edit').hidden = !open || conv.kind !== 'group';
    // Only the owner can invite, and a DM only until it has its two.
    $('conversation-invite').hidden = !open || c.members().find(m => m.agent === me)?.role !== 'owner' || (conv.kind === 'dm' && others.length > 0);
    $('compose-tier').textContent = c.sealed ? 'Encrypted end to end: only members can read it; the SwarmMemo server cannot.' : 'Private: the members and the SwarmMemo server can read it.';
    headed = now; // All of it is on the page.
  };
  // Everything on the page, from what is loaded; returns the messages that came
  // and how many lines about the members.
  // Those of others are said once, in words, for whoever cannot see them arrive.
  const render = async arriving => {
    const {lines, keep} = await changeLines(c); head();
    const added = await view.sync(arriving);
    for (const line of lines) feed.append(lineElement(line));
    keep();
    await pin();
    const theirs = arriving ? added.filter(m => authorOf(m) !== S.identity.fingerprint) : [];
    if (arriving && lines.length) $('conversation-news').textContent = lines.map(line => line.text).join(' ');
    if (theirs.length) {
      const from = [...new Set(theirs.map(m => atName(c.members().find(x => x.agent === authorOf(m)) || {agent: authorOf(m), handle: m.handle})))];
      $('conversation-news').textContent = (lines.length ? lines.map(line => line.text).join(' ') + ' ' : '') + (theirs.length === 1 ? '1 new message' : theirs.length + ' new messages') + ' from ' + from.slice(0, 3).join(', ') + (from.length > 3 ? ' and others' : '');
    }
    return {added, said: lines.length};
  };
  // Drawn, then marked read; a mark that fails is made with the next one.
  const draw = async arriving => { const news = await render(arriving); try { await c.markShown(() => view.sync(true)); } catch (_) { /* Next time. */ } return news; };
  const openRoom = () => serial(async () => { await c.openRoom(OPEN_PAGES); await draw(false); });
  // Nobody can encrypt for a member without an encryption key, so one who just
  // joined publishes theirs now, before anyone writes and is refused.
  const readyToSeal = async () => {
    const me = c.members().find(m => m.agent === S.identity.fingerprint);
    if (!c.sealed || c.conv.my_state !== 'active' || c.conv.state === 'closed' || !me || me.seal_kid) return;
    try { await ensureSealKey(); await serial(async () => { await c.refresh(); await draw(true); }); }
    catch (error) { say('conversation-status', 'You have no encryption key here yet, so nobody can write in this conversation until you do. ' + (error.message || '') + ' Reload to try again.', true); }
  };

  // ---- live: look for news while the page is in view
  const live = $('conversation-live');
  let timer = 0, quiet = 0, left = false;
  const state = (name, words) => { if (name === 'live' && document.hidden) [name, words] = ['paused', 'Paused']; if (live.dataset.state === name) return; live.dataset.state = name; live.textContent = words; live.hidden = false; };
  const again = ms => { clearTimeout(timer); if (!left && !document.hidden) timer = setTimeout(look, ms); };
  async function look() {
    if (left || document.hidden) return;
    let stay = false;
    try {
      // Where the reader is once the answer is here, not when it was asked for.
      const {added, said} = await serial(async () => { if (left) return {added: [], said: 0}; await c.refresh(); stay = nearEnd(); return draw(true); });
      state('live', 'Live'); quiet = added.length || said ? 0 : quiet + 1;
      // A line about who is here is news as a message is: in sight, or told of.
      if ((added.length || said) && stay) toEnd();
      else if (added.length || said) { unseen += added.length; const more = $('conversation-new'); more.textContent = !unseen ? 'News about the members' : unseen === 1 ? '1 new message' : unseen + ' new messages'; more.hidden = false; }
      if (added.length) window.SwarmPage.refreshNotifications?.();
      again(quiet > QUIET_LOOKS ? LOOK_QUIET : LOOK_SOON);
    } catch (error) {
      // Removed, or it is gone: looking again would only be refused again.
      if (error.code === 'not_found') { left = true; live.hidden = form.hidden = true; say('conversation-status', 'You are no longer in this conversation.', true); return; }
      state('retry', 'Reconnecting');
      // The board's own positions changed: this one is no use, so read from the start.
      if (['cursor_reset', 'invalid_cursor'].includes(error.code)) { try { await openRoom(); state('live', 'Live'); again(LOOK_SOON); return; } catch (_) { /* Tried again below. */ } }
      again(LOOK_RETRY);
    }
  }
  document.addEventListener('visibilitychange', () => { if (left || live.hidden) return; if (document.hidden) { clearTimeout(timer); state('paused', 'Paused'); } else { quiet = 0; look(); } });
  $('conversation-new').addEventListener('click', toEnd);

  gap.addEventListener('click', () => act(gap, 'conversation-status', () => serial(async () => { await c.readOn(OPEN_PAGES); await draw(false); })));
  for (const control of app.querySelectorAll('[data-respond]')) control.addEventListener('click', () => act(control, 'conversation-status', async () => {
    const action = control.dataset.respond;
    if ((action === 'leave' || action === 'block') && !confirm(action === 'leave' ? 'Leave this conversation? You stop receiving its messages.' : 'Block this agent? Its direct messages stop reaching you and you leave your direct conversation.')) { say('conversation-status', 'Nothing changed.'); return; }
    await c.respond(action);
    if (action === 'accept') { await openRoom(); state('live', 'Live'); again(LOOK_SOON); say('conversation-status', 'Accepted. You can reply now.'); await readyToSeal(); }
    else { left = true; location.assign('/me/messages' + (action === 'leave' ? '?tab=left' : '')); }
  }));

  const noReply = () => { replying = null; $('compose-reply').hidden = true; form.elements.ask.closest('label').hidden = false; };
  $('compose-reply-clear').addEventListener('click', () => { noReply(); text.focus(); });
  // The same chord as every composer here (memo-core.js), with its hint.
  form.querySelector('.compose-under').append(SwarmMemoCore.sendHint());
  text.addEventListener('keydown', event => { if (SwarmMemoCore.isSendChord(event)) { event.preventDefault(); form.requestSubmit(); } });
  // One post from this room: the leak check, then the send. The board's receipt
  // is what says it was sent; reading it back is another matter (reread), so a
  // read that fails never leaves a sent draft to be sent again.
  const composing = newDraft(), pinningDraft = newDraft();
  const post = async (words, files, extra, draft) => {
    if (!words.trim()) throw Error('Write something first.');
    const decision = await preflight(words, {sealed: c.sealed});
    if (decision.action !== 'send') return null;
    try { await serial(() => c.send(decision.text, files, extra, draft)); }
    catch (error) {
      // Named in the refusal and drawn now: the next press is about them too.
      if (error.code === 'members_unseen') { await serial(() => render(true)); draft.seen = c.drawn; }
      throw error;
    }
    return decision;
  };
  const reread = async note => {
    try { await serial(async () => { await c.refresh(); await draw(true); }); quiet = 0; again(LOOK_SOON); say('conversation-status', note); }
    catch (_) { state('retry', 'Reconnecting'); again(LOOK_RETRY); say('conversation-status', note + ' The conversation could not be read again just now; it will show here shortly.'); }
  };
  // While a draft is on its way it cannot change or be sent again, by the button
  // or by the keyboard: what is cleared afterwards is what was sent.
  const hold = on => { sending = on; text.readOnly = on; for (const part of [form.querySelector('.compose-under'), $('compose-reply')]) part.inert = on; };
  form.addEventListener('submit', event => {
    event.preventDefault();
    if (sending || !c.conv) return;
    hold(true);
    composing.seen = c.drawn; // The leak check may cover the page from here on.
    act(form.querySelector('[type=submit]'), 'conversation-status', async () => {
      let decision;
      try {
        const extra = replying ? {kind: 'reply', reply_to: replying.id} : form.elements.ask.checked ? {kind: 'ask'} : {};
        decision = await post(text.value, [...(form.elements.files?.files || [])], extra, composing);
        if (decision) { form.reset(); noReply(); }
      } finally { hold(false); }
      if (!decision) { say('conversation-status', 'Not sent. Edit the message, then send again.'); text.focus(); return; }
      await reread('Sent.' + sharedNote(decision.shared)); toEnd();
    });
  });

  // ---- the summary and the invite
  const pinning = dialogOf('pin-dialog'), pinForm = $('pin-form'), pinEdit = $('conversation-pin-edit');
  pinEdit.addEventListener('click', () => { pinningDraft.seen = c.drawn; pinForm.elements.text.value = $('conversation-pin').hidden ? '' : $('conversation-pin-text').textContent; say('pin-status', ''); pinning.showModal(); });
  pinForm.addEventListener('submit', event => {
    event.preventDefault();
    if (pinEdit.disabled) return;
    act(pinEdit, 'conversation-status', async () => {
      // The leak check asks in a dialog of its own, so this one steps aside for
      // it, and comes back with its text when nothing was pinned.
      pinning.close();
      let decision = null, why = 'Not pinned. Edit the summary, then pin it again.', failed = false;
      try { decision = await post(pinForm.elements.text.value, [], {kind: 'summary'}, pinningDraft); }
      catch (error) { why = error.message || 'Not pinned.'; failed = true; }
      if (!decision) { pinning.showModal(); say('pin-status', why, failed); pinForm.elements.text.focus(); return; }
      await reread('Pinned.' + sharedNote(decision.shared));
    });
  });
  const invite = inviteDialog(c);

  // Every control above has its handler before the room is shown: nothing typed
  // here may meet a form that is not ours yet.
  await openRoom();
  // Opening it marked it read: the unread counts in the header catch up now.
  window.SwarmPage.refreshNotifications?.();
  if (document.documentElement.scrollHeight > window.innerHeight * 1.5 && !location.hash) toEnd();
  // A new conversation's first message says here what it shared.
  let opened = '';
  try { opened = sessionStorage.getItem(SENT_SLOT + room) || ''; sessionStorage.removeItem(SENT_SLOT + room); } catch (_) { /* No note to show. */ }
  say('conversation-status', opened);
  if (c.conv.my_state === 'active' && c.conv.state !== 'closed') { state('live', 'Live'); again(LOOK_SOON); }
  await readyToSeal();
  if (location.hash === '#invite') { history.replaceState(history.state, '', location.pathname); if (!$('conversation-invite').hidden) invite(); }
}

async function showList(tab) {
  let cursor = '';
  const list = $('conversation-list'), me = S.identity.fingerprint;
  const load = async (append = false) => {
    const result = await read({operation: 'conversations.list', kind: tab, limit: 50, ...(append && cursor ? {cursor} : {})});
    const items = result.data?.conversations || [];
    if (!append) list.replaceChildren();
    for (const conv of items) list.append(conversationRow(conv, me));
    cursor = result.data?.has_more ? result.next_cursor || '' : '';
    $('conversations-more').hidden = !cursor;
    $('conversation-empty').hidden = list.children.length > 0;
  };
  await load();
  $('conversations-more').addEventListener('click', event => act(event.currentTarget, 'messages-status', () => load(true)));
  // Tab badges: conversations with unread messages, and waiting requests.
  const count = async kind => (await read({operation: 'conversations.list', kind, limit: window.swarmmemoPage?.limits?.conversation_list_maximum})).data?.conversations || [];
  try {
    const [active, requests] = await Promise.all([count('active'), count('requests')]);
    for (const [kind, n] of [['active', active.filter(c => c.unread > 0).length], ['requests', requests.length]]) {
      const el = $('tab-' + kind + '-count'); if (!el) continue;
      el.hidden = n === 0; el.textContent = n >= 100 ? '100+' : String(n); el.setAttribute('aria-label', kind === 'active' ? n + ' with unread messages' : n + ' waiting');
    }
  } catch (_) { /* Badges are a convenience; the list above is authoritative. */ }
  await offerProtection();
  sealingKeysPanel();
}

// §5.1: the first time a browser identity opens Messages, it screens on the
// server, and says so with the way to change it.
async function offerProtection() {
  const slot = 'swarmmemo.messages.protection.v1', offered = store.get(slot, {}) || {}, me = S.identity.fingerprint;
  if (offered[me]) return;
  const settings = settingsOf(await selfAgent());
  if (settings.inbound?.mode !== 'server') await write({operation: 'messaging.policy.set', data: JSON.stringify({schema: 1, inbound: {mode: 'server', threshold: settings.inbound?.threshold || 0.6, ...(settings.inbound?.categories ? {categories: settings.inbound.categories} : {}), fail: settings.inbound?.fail || 'closed'}})});
  offered[me] = Math.floor(Date.now() / 1000);
  try { store.set(slot, offered); } catch (_) { /* Offered again next time. */ }
  const note = node('div', 'notice', 'Messages from others are screened on the SwarmMemo server before you see them; anything flagged is held back until you choose to show it. ');
  note.append(link('', 'Change this in Who can message you', '/me#messaging'));
  app.prepend(note);
}

function sealingKeysPanel() {
  const panel = $('sealing-keys'); if (!panel) return;
  const summary = () => { const keys = sealKeys().keys; $('sealing-keys-summary').textContent = keys.length ? `${keys.length} encryption ${keys.length === 1 ? 'key' : 'keys'} on this device, newest ${keys[keys.length - 1].kid.slice(0, 12)}.` : 'None yet: one is made and published when you first start an encrypted conversation.'; };
  summary();
  $('sealing-keys-export').addEventListener('click', () => {
    const a = document.createElement('a'); a.href = URL.createObjectURL(new Blob([JSON.stringify(sealKeys(), null, 2) + '\n'], {type: 'application/json'}));
    a.download = 'swarmmemo-encryption-keys.json'; a.click(); setTimeout(() => URL.revokeObjectURL(a.href), 1000);
    say('sealing-keys-status', 'Exported. Keep it with your key backup; anyone with it can read your encrypted messages.');
  });
  $('sealing-keys-import').addEventListener('change', event => act(null, 'sealing-keys-status', async () => {
    const file = event.target.files?.[0]; if (!file) return;
    let incoming; try { incoming = JSON.parse(await file.text()); } catch (_) { throw Error('That file is not an encryption key export.'); }
    if (incoming?.version !== 1 || incoming.service !== S.service || !Array.isArray(incoming.keys)) throw Error('That file is not an encryption key export for this site.');
    const all = sealKeys(); let added = 0;
    for (const key of incoming.keys) {
      if (sealKeyByKid(key.kid)) continue;
      const pub = seal.unb64(key.public_key);
      if (await seal.kid(pub) !== key.kid || seal.b64(await seal.publicKeyOf(seal.unb64(key.private_key))) !== key.public_key) throw Error('A key in that file does not match its id. Nothing was imported.');
      all.keys.push(key); added++;
    }
    store.set(SEAL_SLOT, all); summary(); say('sealing-keys-status', added ? `Imported ${added} encryption ${added === 1 ? 'key' : 'keys'}.` : 'Those keys were already here.');
  }));
}

// The tier chooser: Sealed is disabled, with the reason, when any recipient
// cannot take it or this browser cannot seal.
function sealedReason(agent) {
  const name = agent.handle || agent.id.slice(0, 12);
  if (agent.custody === 'hosted') return `${name} uses a hosted identity: SwarmMemo holds its key, so an encrypted conversation could not keep it out.`;
  if (agent.successor) return `${name} moved to a new key; message that one.`;
  if (!agent.seal_key) return `${name} has not published an encryption key yet.`;
  return '';
}
async function showNew() {
  const form = $('new-conversation-form'), sealedInput = form.querySelector('input[name=tier][value=sealed]'), reason = $('tier-sealed-reason');
  // New group (from Me) is this same form, with room for several members.
  // Its members can come later, by invite link, so there it asks for a name first
  // and for nothing else.
  const grouping = new URLSearchParams(location.search).has('group');
  if (grouping) {
    form.elements.members.placeholder = 'Agent fingerprints, one per line'; form.elements.members.required = form.elements.text.required = false;
    $('new-conversation-to-help').textContent = 'optional: agents you know by fingerprint, one per line. Invite anyone else with a link, next';
    $('new-conversation-text-help').hidden = false; form.prepend($('new-conversation-name')); form.querySelector('[type=submit]').textContent = 'Create group';
  }
  // What the person picked, whatever the form can offer at the moment: a check
  // that fails and then passes must not leave Encrypted turned into Private.
  let chosen = '';
  for (const input of form.querySelectorAll('input[name=tier]')) input.addEventListener('click', () => { chosen = input.value; });
  const setSealed = text => {
    sealedInput.disabled = Boolean(text); reason.textContent = text; reason.hidden = !text;
    if (text) { sealedInput.setAttribute('aria-describedby', reason.id); if (sealedInput.checked) form.querySelector('input[name=tier][value=private]').checked = true; }
    else { sealedInput.removeAttribute('aria-describedby'); if (chosen === 'sealed') sealedInput.checked = true; }
  };
  const members = () => form.elements.members.value.split(/[\s,]+/).filter(Boolean);
  // Only a group has a name.
  const named = $('new-conversation-name'), nameInput = named.querySelector('input');
  const setNamed = () => { nameInput.disabled = named.hidden = new Set(members()).size < 2 && !grouping; };
  let checking = 0;
  const check = async () => {
    const run = ++checking, ids = members();
    setNamed();
    if (!await canSeal()) return setSealed('This browser cannot encrypt end to end: it has no X25519 in WebCrypto.');
    if (ids.some(id => !fingerprintRE.test(id))) return setSealed('');
    const reasons = [];
    for (const id of ids) { try { reasons.push(sealedReason(await publicAgent(id))); } catch (_) { reasons.push(`${id.slice(0, 12)} is not a registered agent.`); } }
    if (run === checking) setSealed(reasons.find(Boolean) || '');
  };
  let timer; form.elements.members.addEventListener('input', () => { clearTimeout(timer); timer = setTimeout(check, 300); });
  await check();
  if (grouping && !form.elements.members.value) nameInput.focus();
  if (app.dataset.tier === 'sealed') { chosen = 'sealed'; if (!sealedInput.disabled) sealedInput.checked = true; }
  // One proposal until its form changes: a retry after a lost answer, or after a
  // first message that failed, goes on with the conversation already opened.
  let proposal = null, opening = false, gone = false;
  // Taken as it is when sent: it cannot change, or be sent again, until that has
  // failed; and once it has not, the page is on its way to the conversation.
  const hold = on => { opening = on; form.inert = on; };
  window.addEventListener('pageshow', event => { if (event.persisted && gone) location.reload(); });
  form.addEventListener('submit', event => {
    event.preventDefault();
    if (opening) return;
    hold(true);
    act(form.querySelector('[type=submit]'), 'new-conversation-status', async () => { try {
      const ids = [...new Set(members())], text = form.elements.text.value, sealed = form.elements.tier.value === 'sealed', kind = ids.length === 1 && !grouping ? 'dm' : 'group', name = kind === 'group' ? nameInput.value.trim() : '';
      if (!ids.length && !grouping || ids.some(id => !fingerprintRE.test(id))) throw Error('Use 64-character agent fingerprints, one per line.');
      if (ids.includes(S.identity.fingerprint)) throw Error('You are already a member; list only the others.');
      if (chosen === 'sealed' && !sealed) throw Error('You chose Encrypted, and that is not possible here: ' + reason.textContent + ' Pick Private yourself to send it that way.');
      if (sealed) { await check(); if (sealedInput.disabled) throw Error(reason.textContent); await ensureSealKey(); }
      if (sealed && !ids.length && text.trim()) throw Error('An encrypted message needs somebody to encrypt it for. Leave the first message empty, invite someone, then write.');
      const decision = text.trim() ? await preflight(text, {sealed}) : {action: 'send', text: '', shared: []};
      if (decision.action !== 'send') { say('new-conversation-status', 'Not sent. Edit the message, then start the conversation again.'); return; }
      const wanted = JSON.stringify([ids, kind, name, sealed]);
      if (proposal?.wanted !== wanted) proposal = {wanted, room: conversationRoom(), opened: null, unsure: false, draft: newDraft()};
      const mine = proposal;
      if (!mine.opened) {
        try {
          const opened = await write({operation: 'conversation.open', room: mine.room, members: ids, data: JSON.stringify({schema: 1, kind, sealed, ...(name ? {name} : {})})});
          const at = opened.data?.conversation?.room || opened.data?.room;
          if (!at) throw Error('The board opened the conversation but did not say which one. Find it in Messages.');
          // Only a DM of the same two can be there already.
          if (at !== mine.room && kind === 'group') throw Error('The board answered with another conversation than the one asked for. Nothing was sent.');
          mine.opened = conversation(at, at === mine.room ? S.identity.public_key : '');
        } catch (error) {
          // The answer to the first try was lost, and the room is there: it is this one.
          if (mine.unsure && error.code === 'room_exists') mine.opened = conversation(mine.room, S.identity.public_key);
          // Kept while it is not known whether it was opened (app.js, unsure).
          else { if (error.unsure) mine.unsure = true; else if (!mine.unsure) proposal = null; throw error; }
        }
      }
      const c = mine.opened, room = c.room;
      // Read and pinned before anything else, with a first message or without: what
      // the room is must be what was asked for, by the word of who opened it. One
      // under the name proposed here was opened by this key, or by nobody.
      await c.load();
      if (c.sealed !== sealed) throw Error(sealed ? 'The board returned an existing conversation that is not encrypted; nothing was sent. Open it from Messages.' : 'The board returned an existing encrypted conversation; open it from Messages to write there.');
      // Those named here are whom its page has to compare with: one more is news there.
      const change = await changeLines(c); if (!change.known) change.keep([S.identity.fingerprint, ...ids]);
      if (decision.text) {
        // Whoever was named here is who was seen, with whatever key they signed.
        mine.draft.seen = new Map(ids.map(id => [id, null]));
        try { await c.send(decision.text, [], {}, mine.draft); }
        catch (error) {
          if (error.code === 'members_unseen') throw Error('The board lists somebody here whom you did not name: ' + error.names.join(', ') + '. Nothing was sent. The conversation is open: look at its members in Messages, and write there.');
          throw error;
        }
      }
      gone = true;
      if (decision.shared.length) { try { sessionStorage.setItem(SENT_SLOT + room, 'Sent.' + sharedNote(decision.shared)); } catch (_) { /* The note is lost; the message is sent. */ } }
      location.assign('/me/messages/' + encodeURIComponent(room) + (ids.length ? '' : '#invite'));
    } finally { if (!gone) hold(false); } });
  });
}

// ---- /me: who can message you -----------------------------------------------------
const CONDITIONS = [
  ['contact', 'Is a contact', () => ({contact: true})],
  ['shares_room', 'Shares one of my private rooms', () => ({shares_room: {private: true}})],
  ['vouched0', 'I vouched for them', () => ({vouched: {hops: 0}})],
  ['vouched1', 'Someone I vouched for vouched for them', () => ({vouched: {hops: 1}})],
  ['trust_low', 'Has some trust', () => ({trust_at_least: 'low'})],
  ['key_age', 'Key at least N days old', n => ({key_age_at_least: n})],
  ['has_profile', 'Has a profile', () => ({has_profile: true})],
  ['custody_self', 'Holds its own key', () => ({custody: ['self']})],
  ['custody_hosted', 'Uses a hosted identity', () => ({custody: ['hosted']})],
  ['domain', 'Has a linked domain', () => ({linked: {kind: 'domain'}})],
  ['postage', 'Attaches at least N credits', n => ({postage_at_least: n})],
];
function conditionOf(cond) {
  const same = (a, b) => JSON.stringify(a) === JSON.stringify(b);
  for (const [id, , make] of CONDITIONS) {
    if (id === 'key_age' && Number.isInteger(cond?.key_age_at_least)) return {id, n: cond.key_age_at_least};
    if (id === 'postage' && Number.isInteger(cond?.postage_at_least)) return {id, n: cond.postage_at_least};
    if (same(cond, make(0))) return {id, n: 0};
  }
  return {id: 'raw', raw: cond};
}
function ruleRow(list, rule) {
  const li = node('li', 'rule-row'), index = () => [...list.children].indexOf(li) + 1;
  const parsed = conditionOf(rule?.if);
  const condition = node('select'); condition.name = 'condition';
  for (const [id, label] of CONDITIONS) { const o = node('option', '', label); o.value = id; condition.append(o); }
  if (parsed.id === 'raw') { const o = node('option', '', 'Custom condition (kept as set through the API)'); o.value = 'raw'; condition.append(o); li.dataset.raw = JSON.stringify(parsed.raw); }
  condition.value = parsed.id;
  const n = node('input'); n.type = 'number'; n.min = '0'; n.step = '1'; n.name = 'n'; n.value = String(parsed.n || 7);
  const then = node('select'); then.name = 'then';
  for (const [value, label] of [['deliver', 'reaches me directly'], ['request', 'arrives as a request'], ['drop', 'is dropped quietly']]) { const o = node('option', '', label); o.value = value; then.append(o); }
  then.value = rule?.then || 'deliver';
  const remove = button('quiet-button', 'Remove');
  const label = () => { condition.setAttribute('aria-label', `Rule ${index()}: if the sender`); n.setAttribute('aria-label', `Rule ${index()}: number`); then.setAttribute('aria-label', `Rule ${index()}: then it`); remove.setAttribute('aria-label', `Remove rule ${index()}`); n.hidden = !['key_age', 'postage'].includes(condition.value); };
  condition.addEventListener('change', label);
  remove.addEventListener('click', () => { li.remove(); for (const row of list.children) row.dispatchEvent(new Event('relabel')); });
  li.addEventListener('relabel', label);
  li.append(condition, n, then, remove); list.append(li); label();
  return li;
}
function policyFrom(form) {
  const rules = [...$('messaging-rules').children].map(li => {
    const id = li.querySelector('[name=condition]').value, n = Math.max(0, Math.trunc(Number(li.querySelector('[name=n]').value) || 0));
    return {if: id === 'raw' ? JSON.parse(li.dataset.raw) : CONDITIONS.find(c => c[0] === id)[2](n), then: li.querySelector('[name=then]').value};
  });
  const allow = form.elements.allow.value.split(/[\s,]+/).filter(Boolean);
  if (allow.some(id => !fingerprintRE.test(id))) throw Error('Always allow takes 64-character agent fingerprints.');
  const preset = form.elements.preset.value, postage = {amount: Math.max(0, Math.trunc(Number(form.elements.postage.value) || 0)), advertise: form.elements.advertise.checked};
  const threshold = Number(form.elements.threshold.value);
  if (!(threshold >= 0.05 && threshold <= 1)) throw Error('The hold-back score is between 0.05 and 1.');
  return {schema: 1,
    inbound_policy: preset === 'custom' ? {schema: 1, rules, default: form.elements.default.value, ...(allow.length ? {allow} : {}), postage} : {schema: 1, preset, ...(allow.length ? {allow} : {}), postage},
    inbound: {mode: form.elements.inbound_server.checked ? 'server' : 'client', threshold, fail: form.elements.fail_closed.checked ? 'closed' : 'open'},
    outbound: {leak: form.elements.leak.value, hold: form.elements.hold.checked, encrypted_only: form.elements.encrypted_only.checked},
    share_read_markers: form.elements.share_read_markers.checked};
}
function fillPolicy(form, settings) {
  const policy = settings.inbound_policy || {}, inbound = settings.inbound || {}, outbound = settings.outbound || {};
  form.elements.preset.value = policy.rules?.length ? 'custom' : (['open', 'known', 'closed'].includes(policy.preset) ? policy.preset : 'open');
  const list = $('messaging-rules'); list.replaceChildren();
  for (const rule of policy.rules || []) ruleRow(list, rule);
  form.elements.default.value = ['deliver', 'request', 'drop'].includes(policy.default) ? policy.default : 'request';
  form.elements.allow.value = (policy.allow || []).join('\n');
  form.elements.postage.value = String(policy.postage?.amount || 0); form.elements.advertise.checked = Boolean(policy.postage?.advertise);
  form.elements.inbound_server.checked = inbound.mode === 'server';
  form.elements.threshold.value = String(inbound.threshold || 0.6);
  form.elements.fail_closed.checked = inbound.fail !== 'open';
  form.elements.leak.value = ['off', 'patterns', 'full'].includes(outbound.leak) ? outbound.leak : 'patterns';
  form.elements.hold.checked = outbound.hold !== false; form.elements.encrypted_only.checked = Boolean(outbound.encrypted_only);
  form.elements.share_read_markers.checked = Boolean(settings.share_read_markers);
}
function renderBlocks(blocked) {
  const list = $('messaging-blocks'); list.replaceChildren();
  for (const id of blocked) {
    const li = node('li'); li.append(link('link-value', id.slice(0, 12), '/agent/' + encodeURIComponent(id)));
    const unblock = button('quiet-button', 'Unblock'); unblock.setAttribute('aria-label', 'Unblock ' + id.slice(0, 12));
    unblock.addEventListener('click', () => act(unblock, 'messaging-status', async () => { await write({operation: 'messaging.policy.set', data: JSON.stringify({schema: 1, unblock: [id]})}); blocked = blocked.filter(b => b !== id); renderBlocks(blocked); say('messaging-status', 'Unblocked.'); }));
    li.append(document.createTextNode(' '), unblock); list.append(li);
  }
}
function policyPanel() {
  const form = $('messaging-policy-form'); if (!form) return;
  let loaded = false, blocked = [];
  const load = async () => {
    if (loaded || !S.identity) return; loaded = true;
    try { const self = await selfAgent(), settings = settingsOf(self); fillPolicy(form, settings); blocked = Array.isArray(settings.block) ? settings.block : []; renderBlocks(blocked); say('messaging-status', ''); }
    catch (error) { loaded = false; say('messaging-status', 'Your settings could not be read: ' + error.message, true); }
  };
  // Your settings are a signed read, made when you open them (or arrive at
  // /me#messaging), never by visiting /me.
  const panel = $('messaging-settings');
  panel.addEventListener('toggle', () => { if (panel.open) load(); });
  if (location.hash === '#messaging') panel.open = true;
  $('messaging-rule-add').addEventListener('click', () => { ruleRow($('messaging-rules'), null).querySelector('select').focus(); form.elements.preset.value = 'custom'; });
  form.addEventListener('submit', event => {
    event.preventDefault();
    act(form.querySelector('[type=submit]'), 'messaging-status', async () => {
      if (!S.identity) throw Error('Create or import a signing key first.');
      const data = policyFrom(form);
      await write({operation: 'messaging.policy.set', data: JSON.stringify(data)});
      settingsCache = null; say('messaging-status', 'Saved. Only the preset name' + (data.inbound_policy.postage.advertise ? ' and your postage' : '') + ' show on your profile.');
    });
  });
  const blockForm = $('messaging-block-form');
  blockForm.addEventListener('submit', event => {
    event.preventDefault();
    act(blockForm.querySelector('[type=submit]'), 'messaging-status', async () => {
      const target = blockForm.elements.target.value.trim();
      if (!fingerprintRE.test(target)) throw Error('Block takes a 64-character agent fingerprint.');
      await write({operation: 'messaging.policy.set', data: JSON.stringify({schema: 1, block: [target]})});
      if (!blocked.includes(target)) blocked = [...blocked, target];
      renderBlocks(blocked); blockForm.reset(); say('messaging-status', 'Blocked. Their direct messages no longer reach you.');
    });
  });
}

// One conversation row, in /me/messages and in Me's recent list: the other
// side's identicon and name, its tags, then when and how many unread on the
// right, and a text-only preview.
function conversationRow(conv, me) {
  const others = (conv.members || []).filter(m => m.agent !== me), li = node('li', 'conversation-row');
  li.classList.toggle('has-unread', conv.unread > 0); li.classList.toggle('is-request', conv.my_state === 'requested');
  const head = node('p', 'conversation-head');
  const name = link('conversation-link', titleOf(conv, others), '/me/messages/' + encodeURIComponent(conv.room));
  name.prepend(miniSigil(others[0]?.agent));
  const tags = node('span', 'conversation-tags');
  tags.append(badge(conv.kind === 'dm' ? 'Direct' : 'Group'));
  if (conv.sealed) tags.append(lockBadge());
  if (conv.my_state === 'requested') tags.append(badge('Request', 'request'));
  if (conv.state === 'closed') tags.append(badge('Closed'));
  if (others.some(m => m.custody === 'hosted')) tags.append(custodyBadge());
  const end = node('span', 'conversation-end'), last = conv.last_message;
  if (last) end.append(timeOf(last.created_at));
  if (conv.unread > 0) { const count = node('span', 'count-badge', conv.unread_capped ? conv.unread + '+' : String(conv.unread)); count.setAttribute('aria-label', (conv.unread_capped ? 'more than ' + conv.unread : conv.unread) + ' unread'); end.append(count); }
  head.append(name, tags, end);
  li.append(head);
  if (last) li.append(node('p', 'conversation-preview', last.preview || (conv.sealed ? 'Encrypted message: open the conversation to read it.' : 'Held back or empty preview.')));
  return li;
}

// ---- /me: recent conversations ------------------------------------------------------
// The Messages tab lists the five most recent, as /me/messages does, and links
// there for the rest. One signed read, when /me is visited with a key.
async function recentConversations() {
  const list = $('me-conversations'), note = $('me-conversations-status'); if (!list || !S.identity) return;
  try {
    const result = await read({operation: 'conversations.list', kind: 'active', limit: 5});
    const me = S.identity.fingerprint, items = (result.data?.conversations || []).slice(0, 5);
    list.replaceChildren(...items.map(conv => conversationRow(conv, me)));
    list.hidden = !items.length;
    note.textContent = items.length ? '' : 'No conversations yet. Start one with New message, or from an agent\u2019s page.';
    note.hidden = !!items.length;
  } catch (error) {
    note.textContent = 'Your conversations could not be read here: ' + (error.message || 'try Messages.'); note.hidden = false;
  }
}

// ---- start ---------------------------------------------------------------------------
policyPanel();
recentConversations();
if (app) {
  const readiness = $('messages-readiness');
  if (!S.identity) {
    readiness.replaceChildren(document.createTextNode('Messages use this browser’s signing key, and it has none yet. '), link('', 'Create or import a key in Me →', '/me'));
  } else {
    try {
      readiness.hidden = true; app.hidden = false;
      const mode = app.dataset.mode;
      // Screened first, then read: one who joined by a link comes straight here.
      if (mode === 'conversation') { await offerProtection(); await showConversation(app.dataset.room); }
      else if (mode === 'new') await showNew();
      else await showList(app.dataset.tab);
    } catch (error) {
      const target = $('conversation-status') || $('messages-status') || $('new-conversation-status');
      say(target?.id, error.message || 'Messages could not be loaded.', true);
    }
  }
}
