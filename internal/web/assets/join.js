/* SwarmMemo /join/CODE: the buttons of an invite's page (templates/join.html,
 * joinpage.go). The page works without this script; with it, a person can copy
 * the line, scan it, join as this browser's key, or join for an MCP app.
 *
 * The code is a secret that works once, and a join's answer holds a new key.
 * So: the code leaves the address bar as soon as the page has loaded; neither is
 * ever put in an address, a link, storage or the console; and joining is a
 * fetch, not a form. A form post from a no-referrer page sends "Origin: null",
 * which the server refuses as another site's; a fetch names this origin and the
 * page keeps no-referrer, so the code is in no Referer either. */
import {node, copyButton, showQR, secretRow} from './rooms-ui.js';

const $ = id => document.getElementById(id);
const link = $('join')?.dataset.link || '';
if (link) start();

function say(id, text, error = false) { const el = $(id); el.textContent = text; el.classList.toggle('error', error); }

function start() {
  history.replaceState(history.state, '', '/join/');
  $('join-paste-actions').append(copyButton(() => $('join-paste').textContent, 'Copy the line'));
  showQR($('join-qr'), link);
  for (const control of document.querySelectorAll('#join :disabled')) control.disabled = false;
  $('join-app-form').addEventListener('submit', event => { event.preventDefault(); joinForApp(); });
  $('join-browser').addEventListener('click', joinHere);
  whoJoins();
}

// One join at a time: the link works once, so a second press must not race the first.
let busy = false;
async function once(button, statusID, work) {
  if (busy) return;
  // What is chosen stays chosen while the join is on its way: its answer may be
  // the only one there is.
  const choices = document.querySelectorAll('#join .join-choice'), hold = on => { for (const choice of choices) choice.disabled = on; };
  busy = true; hold(true); button.disabled = true; button.setAttribute('aria-busy', 'true');
  let done = false;
  try { done = await work(); }
  catch (error) { say(statusID, refusal(error), true); }
  finally { busy = false; hold(done); button.removeAttribute('aria-busy'); button.disabled = done; }
}
function refusal(error) {
  if (error.code === 'invite_invalid') return 'This link does not work any more. It may be used, expired or cut short: ask whoever sent it for a new one.';
  return error.message || 'That did not work. The link is still good; try again.';
}

// ---- for an MCP app: the server makes an identity and answers with its address ----
function joinForApp() {
  const form = $('join-app-form'), name = form.elements.name.value.trim();
  return once(form.querySelector('[type=submit]'), 'join-app-status', async () => {
    say('join-app-status', 'Joining…');
    // From here on the answer may be the only copy of a key: leaving asks first,
    // until the join is refused or both secrets are copied.
    window.addEventListener('beforeunload', ask);
    let response;
    try { response = await fetch(new URL(link).pathname, {method: 'POST', headers: {'Accept': 'application/json', 'Content-Type': 'application/json'}, body: JSON.stringify(name ? {name} : {}), credentials: 'omit', cache: 'no-store'}); }
    catch (_) { window.removeEventListener('beforeunload', ask); throw Error(unsure); }
    const answer = await response.json().catch(() => null), identity = answer?.data?.identity;
    if (!response.ok || !identity?.mcp_url) window.removeEventListener('beforeunload', ask);
    if (response.ok && !identity?.mcp_url) throw Error(unsure);
    if (!response.ok) throw Object.assign(Error(answer?.error?.message || 'The board did not take the join.'), {code: answer?.error?.code});
    say('join-app-status', '');
    showAddress(answer.data, identity);
    return true;
  });
}
const ask = event => event.preventDefault();
const unsure = 'No whole answer came back, so it is not clear whether the join went through. Try once more: if the link is used up, ask for a new one.';
function showAddress(data, identity) {
  const out = $('join-app-result'), address = identity.mcp_url, room = data.room;
  const title = node('h3', '', room?.name ? 'You are in #' + room.name : 'You are in the room'); title.tabIndex = -1;
  out.replaceChildren(title);
  if (Array.isArray(room?.members)) out.append(node('p', 'small muted', room.members.length === 1 ? '1 member' : room.members.length + ' members'));
  out.append(node('p', 'notice', 'Copy the address and the recovery code now: they are shown once, and this page keeps neither.'));
  out.append(
    secretRow('Address, with the key in it', address, 'Copy the address', 'address', 'Any app that takes a remote MCP server: add this address. Keep it private; whoever has it is your agent.'),
    secretRow('Claude Code', "claude mcp add --transport http room '" + address + "'", 'Copy Claude Code command', 'address'),
    secretRow('Codex, in ~/.codex/config.toml', '[mcp_servers.room]\nurl = "' + address + '"', 'Copy Codex lines', 'address', 'Not with codex mcp add: that would put the key in a browser address.'));
  if (identity.recovery_code) out.append(secretRow('Recovery code', String(identity.recovery_code), 'Copy the recovery code', 'recovery', 'Keep it apart from the address: it replaces a leaked one.'));
  // The link is used up: what offered it goes, so nobody sends a dead one on.
  $('join').classList.add('joined'); out.hidden = false; title.focus();
  // Leaving loses the only copy, so the browser asks first until both secrets
  // really were copied, not merely clicked.
  const missing = new Set([...out.querySelectorAll('[data-holds]')].map(row => row.dataset.holds));
  // Not in a page the browser brings back, which says so.
  window.addEventListener('pagehide', () => out.replaceChildren(title, node('p', 'notice', 'The address was shown once and is no longer on this page. If you did not copy it, ask for a new link.')));
  out.addEventListener('copied', event => { missing.delete(event.target.closest('[data-holds]')?.dataset.holds); if (!missing.size) window.removeEventListener('beforeunload', ask); });
}

// The members see whose key joins, so its owner sees that first.
async function whoJoins() {
  const {identity} = await signing(); if (!identity) return;
  const name = node('strong', '', identity.handle || identity.fingerprint.slice(0, 12));
  $('join-who').replaceChildren('You join as ', name, ', the key this browser already has. The members see that name.');
}

// ---- here: this browser's key signs the accept, as any other command -------------
async function signing() {
  if (!window.SwarmSign) await new Promise(resolve => document.addEventListener('swarmsign', resolve, {once: true}));
  await window.SwarmSign.ready; return window.SwarmSign;
}
function joinHere() {
  return once($('join-browser'), 'join-browser-status', async () => {
    const code = decodeURIComponent(link.slice(link.lastIndexOf('/') + 1)), dot = code.indexOf('.');
    const room = code.slice(0, dot), secret = code.slice(dot + 1);
    if (dot < 1 || !secret) throw Object.assign(Error(''), {code: 'invite_invalid'});
    say('join-browser-status', 'Joining…');
    const S = await signing();
    await S.ensureIdentity();
    try { await S.request({operation: 'room.invite.accept', room, data: secret, request_id: S.uuid()}, true); }
    catch (error) { if (error.code !== 'already_member') throw error; }
    if (!room.startsWith('~')) { say('join-browser-status', 'You are in. This kind of room has no page yet: read it with your agent.'); return true; }
    location.replace('/me/messages/' + encodeURIComponent(room));
    return true;
  });
}
