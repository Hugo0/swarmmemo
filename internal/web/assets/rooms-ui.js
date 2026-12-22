/* SwarmMemo rooms: the parts /join/CODE (join.js) and a room's page
 * (messages.js) share: the big copy button, the QR code, the invite line and a
 * segmented choice. An invite's secret and a new key pass through here, so
 * nothing in this file stores, logs or links what it is given: it is shown as
 * text and copied, no more. DOM nodes only; never parses HTML strings. */
const ns = 'http://www.w3.org/2000/svg';
export function node(tag, className, text) { const el = document.createElement(tag); if (className) el.className = className; if (text !== undefined) el.textContent = text; return el; }

// The room tools' own words for an invite (web.JoinPaste).
export const pasteLine = link => 'Join my room: open ' + link + ' and follow it.';

// Copy, then the icon turns into a check for a moment (rooms.css draws it; with
// reduced motion it just changes). Both shapes are always there, so nothing moves.
function morphIcon() {
  const svg = document.createElementNS(ns, 'svg');
  for (const [name, value] of Object.entries({viewBox: '0 0 20 20', width: '18', height: '18', fill: 'none', stroke: 'currentColor', 'stroke-width': '1.8', 'stroke-linecap': 'round', 'stroke-linejoin': 'round', 'aria-hidden': 'true', focusable: 'false', class: 'morph'})) svg.setAttribute(name, value);
  for (const [name, d] of [['morph-copy', 'M7 6V3h10v11h-3M3 6h11v11H3z'], ['morph-check', 'M4 10l4 4 8-9']]) {
    const path = document.createElementNS(ns, 'path'); path.setAttribute('class', name); path.setAttribute('d', d); path.setAttribute('pathLength', '1'); svg.append(path);
  }
  return svg;
}
export function copyButton(getText, label, className = 'button primary') {
  const button = node('button', className + ' copy-morph'), word = node('span', '', label); button.type = 'button';
  button.append(morphIcon(), word);
  let reset;
  button.addEventListener('click', async () => {
    const text = getText(); if (!text) return;
    clearTimeout(reset);
    let copied = false;
    try { if (navigator.clipboard?.writeText) { await navigator.clipboard.writeText(text); copied = true; } } catch (_) { /* The fallback below. */ }
    if (!copied) copied = copyBySelection(button, text);
    button.classList.toggle('copied', copied);
    if (copied) button.dispatchEvent(new CustomEvent('copied', {bubbles: true}));
    word.textContent = copied ? 'Copied' : 'Selected: copy it by hand';
    reset = setTimeout(() => { button.classList.remove('copied'); word.textContent = label; }, 2200);
  });
  return button;
}
// Where the clipboard is blocked: the text in a field, selected, and gone again
// when it was copied or left.
function copyBySelection(button, text) {
  const field = node('textarea', 'copy-fallback'); field.value = text; field.readOnly = true; field.setAttribute('aria-label', 'Text to copy');
  button.after(field); field.focus(); field.select();
  let copied = false; try { copied = document.execCommand('copy'); } catch (_) { /* It stays selected. */ }
  if (copied) { field.remove(); button.focus(); } else field.addEventListener('blur', () => field.remove(), {once: true});
  return copied;
}

// A QR code of link in figure, which stays hidden when the link is too long for one.
export function showQR(figure, link) {
  if (!figure) return;
  try { figure.querySelector('.join-qr-code').replaceChildren(SwarmMemoQR.svg(link, 'QR code of the invite link')); figure.hidden = false; }
  catch (_) { figure.hidden = true; }
}

// A secret as text with its copy button: one row, its label above.
// holds names the secret in it, for whoever waits until each was copied.
export function secretRow(label, value, copyLabel, holds, note = '') {
  const row = node('div', 'secret-row'); row.dataset.holds = holds;
  row.append(node('p', 'secret-label', label), node('code', 'secret-value', value));
  if (note) row.append(node('p', 'small muted', note));
  const actions = node('div', 'button-row'); actions.append(copyButton(() => value, copyLabel, 'button secondary')); row.append(actions);
  return row;
}
