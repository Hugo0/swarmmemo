const assert = require('node:assert/strict');
const {readFileSync} = require('node:fs');
const {join} = require('node:path');
const test = require('node:test');
const vm = require('node:vm');

// Run the map's actual search listeners without starting its renderer or worker.
const graph = readFileSync(join(__dirname, 'assets/graph.js'), 'utf8');
const section = graph.match(/^\/\/ ---- search ----\r?\n([\s\S]*?)^\/\/ ---- /m)[1];

class Element extends EventTarget {
  constructor(tag, label = '') { super(); this.tag = tag; this.label = label; this.children = []; }
  append(...nodes) { this.children.push(...nodes); }
  replaceChildren(...nodes) { this.children = nodes; }
  querySelector(tag) {
    for (const child of this.children) {
      const match = child.tag === tag ? child : child.querySelector(tag);
      if (match) return match;
    }
    return null;
  }
  click() { this.dispatchEvent(new Event('click')); }
}

function setup() {
  const input = new Element('input'), form = new Element('form'), results = new Element('ul');
  const byId = {'graph-search-input': input, 'graph-search': form, 'graph-search-results': results};
  let scheduled, resolve, reject, visits = 0;
  results.hidden = true;
  vm.runInNewContext(section, {
    $: id => byId[id], el: (tag, _, label) => new Element(tag, label), gen: 1, datasets: [],
    setTimeout: cb => (scheduled = cb), clearTimeout: () => { scheduled = undefined; },
    fetchJSON: () => new Promise((ok, fail) => { resolve = ok; reject = fail; }),
    goTo: () => { visits++; }, location: {reload: () => { visits++; }},
  });
  function type(value) {
    input.value = value;
    input.dispatchEvent(new Event('input'));
    if (!scheduled) return;
    const done = scheduled(); // The debounce has elapsed; this request is now in flight.
    return {done, resolve, reject};
  }
  return {type, results, enter: () => form.dispatchEvent(new Event('submit')), visits: () => visits};
}

const hit = label => ({results: [{label, id: 1, path: [], dataset: 'test'}]});

test('a slower search cannot replace the current results', async () => {
  const {type, results} = setup();
  const first = type('alpha'), second = type('beta');
  second.resolve(hit('Beta')); await second.done;
  first.resolve(hit('Alpha')); await first.done;
  assert.equal(results.querySelector('button').label, 'Beta');
  assert.equal(results.hidden, false);
});

for (const rebuilt of [false, true]) {
  test(`clearing the query ignores a pending ${rebuilt ? 'reload prompt' : 'hit'}`, async () => {
    const {type, results} = setup();
    const pending = type('alpha');
    type(' ');
    if (rebuilt) pending.reject(new Error('map rebuilt'));
    else pending.resolve(hit('Alpha'));
    await pending.done;
    assert.equal(results.hidden, true);
  });
}

test('Enter selects a visible result only, including a current reload prompt', async () => {
  const {type, results, enter, visits} = setup();
  const first = type('alpha');
  first.resolve(hit('Alpha')); await first.done;
  enter();
  assert.equal(visits(), 1);
  const second = type('beta');
  enter();
  assert.equal(visits(), 1);
  second.reject(new Error('map rebuilt')); await second.done;
  assert.equal(results.hidden, false);
  enter();
  assert.equal(visits(), 2);
  type('x');
  enter();
  assert.equal(visits(), 2);
});
