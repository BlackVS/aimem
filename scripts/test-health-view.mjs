// Run with: node scripts/test-health-view.mjs
// The console's Health view and header mark against a stand-in for the hub's
// health answer.
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import vm from 'node:vm';

const page = readFileSync(new URL('../internal/server/admin.html', import.meta.url), 'utf8');
const source = page.match(/<script>([\s\S]*?)<\/script>/)[1];
const elements = new Map();
function element(id) {
  if (!elements.has(id)) {
    const classes = new Set();
    elements.set(id, {hidden: true, innerHTML: '', textContent: '', className: '', value: '', style: {}, dataset: {}, options: [], children: [],
      classList: {add: c => classes.add(c), remove: c => classes.delete(c), toggle() {}, contains: c => classes.has(c)},
      addEventListener() {}, appendChild() {}, insertAdjacentHTML() {}, querySelectorAll: () => []});
  }
  return elements.get(id);
}
const listeners = {}, timers = [];
const document = {getElementById: element, querySelectorAll: () => [], querySelector: () => null, createElement: () => element('new'),
  documentElement: {dataset: {}}, visibilityState: 'visible', title: '', addEventListener(type, fn) { (listeners[type] ||= []).push(fn); }};
const context = vm.createContext({
  document, console, URLSearchParams, URL,
  localStorage: {getItem: () => null, setItem() {}, removeItem() {}},
  window: {addEventListener() {}},
  location: {search: '', hash: '', reload() {}},
  history: {pushState() {}, replaceState() {}},
  setTimeout() {}, clearTimeout() {},
  setInterval(fn, ms) { timers.push({fn, ms}); },
});
vm.runInContext(source, context);
const run = code => vm.runInContext(code, context);

// The stand-in hub: what /v1/health answers now, or an error it throws.
const NOW = Date.parse('2026-12-27T12:00:00Z');
context.nowMs = NOW;
run('Date.now = () => nowMs');
const ago = minutes => new Date(NOW - minutes * 60e3).toISOString();
let answer, asked = 0;
context.fakeApi = async path => {
  if (path === '/v1/overview') return {projects: []};
  assert.equal(path, '/v1/health');
  asked++;
  if (answer instanceof Error || answer.auth) throw answer;
  return JSON.parse(JSON.stringify(answer));
};
run(`api = fakeApi; TOK = "t";`);
const health = (mark, runs, more = {}) => ({status: 'ok', projects: 3, state_root: '/s', resources: {},
  curation: {mark, runs, embeddings: {state: 'off'}, budget: {state: 'no_cap'}, ...more}});
const settle = async () => { for (let i = 0; i < 6; i++) await new Promise(r => setImmediate(r)); };
const text = () => element('healthBody').innerHTML.replace(/<[^>]*>/g, ' ').replace(/&#39;/g, "'").replace(/&quot;/g, '"').replace(/\s+/g, ' ');
const dot = () => element('healthDot').className + ' ' + element('healthDot').textContent;
const show = async a => { answer = a; element('t-health').hidden = false; await run('loadHealth()'); await settle(); return text(); };
const has = (t, ...parts) => { for (const p of parts) assert.ok(t.includes(p), `${JSON.stringify(p)} is not in: ${t}`); };
const hasNot = (t, ...parts) => { for (const p of parts) assert.ok(!t.includes(p), `${JSON.stringify(p)} is in: ${t}`); };

const refused = {state: 'failed', class: 'key_refused', call: 'completions', http_status: 401, projects: 5, failed: 1, waiting: 1720,
  ended_at: ago(20), failing_since: ago(180), last_success: ago(240)};
const good = {state: 'ok', projects: 5, read: 5, ended_at: ago(5), last_success: ago(5)};

// The page opens with a refused key: the header says so with nothing pressed.
answer = health('failed', refused);
run('boot()');
await settle();
assert.equal(dot(), 'bad ● hub ok · curation failing');
let t = await show(answer);
has(t, 'failing: the provider refused the key (HTTP 401), completions', 'the failure began 3h ago', 'last run ended 20m ago', 'last success 4h ago',
  'projects tried: 5, failed: 1', 'events waiting unread: 1,720');

// The key works again. The page left open sees it on its own timer, which
// the test fires; there is one, of five minutes.
assert.deepEqual(timers.map(x => x.ms), [5 * 60 * 1000]);
answer = health('ok', good);
timers[0].fn();
await settle();
assert.equal(dot(), 'ok ● hub ok');
has(text(), 'curation ok', 'last run ended 5m ago');
hasNot(text(), 'failing', 'refused');

// Another tab is shown: the timer still moves the header's mark.
element('t-health').hidden = true;
answer = health('failed', refused);
timers[0].fn();
await settle();
assert.equal(dot(), 'bad ● hub ok · curation failing');
// A hidden page asks nothing, and asks at once when it is shown again.
document.visibilityState = 'hidden';
let before = asked;
timers[0].fn();
await settle();
assert.equal(asked, before);
document.visibilityState = 'visible';
listeners.visibilitychange.forEach(f => f());
await settle();
assert.equal(asked, before + 1);
// A hub that does not answer does not keep its last "ok".
answer = health('ok', good);
timers[0].fn();
await settle();
answer = new Error('gone');
timers[0].fn();
await settle();
assert.equal(dot(), 'bad ● hub does not answer');
answer = {auth: true};
timers[0].fn();
await settle();
assert.equal(dot(), 'bad ● token rejected');

// Each state of the runs.
t = await show(health('ok', {state: 'no_run'}));
has(t, 'curation no run recorded yet'); hasNot(t, 'failing');
assert.equal(dot(), 'ok ● hub ok');
t = await show(health('ok', {state: 'off', ended_at: ago(3)}));
has(t, 'curation not configured'); hasNot(t, 'failing');
t = await show(health('ok', {state: 'idle', ended_at: ago(3), last_success: ago(600)}));
has(t, 'ok, there was nothing to do', 'last success 10h ago');
t = await show(health('failed', {...good, ended_at: ago(200), overdue: true}));
has(t, 'failing: no run has ended for more than three intervals', 'last run ended 3h ago, with: ok');
assert.equal(dot(), 'bad ● hub ok · curation failing');
t = await show(health('failed', {...refused, no_call_since: true}));
has(t, 'no run has called the provider since');
t = await show(health('partly', {state: 'partly', class: 'project_budget', window: 'monthly', projects: 3, failed: 1, ended_at: ago(3)}));
has(t, "partly failing: a project's own cap stopped it (monthly)", 'projects tried: 3, failed: 1', 'no success recorded');
assert.equal(dot(), 'warn ● hub ok · curation partly failing');
t = await show(health('partly', {state: 'unreadable', newer_version: true}));
has(t, 'the record of the runs cannot be read', 'a newer version of aimem wrote it');
t = await show(health('ok', {...good, clock_ahead: true}));
has(t, "ahead of the hub's clock");
for (const [cls, words] of Object.entries({not_configured: 'no provider is configured', no_credit: 'no credit or quota left', unreachable: 'is unreachable',
  provider_error: 'answers with an error', budget_unpriced: 'no price is set', other: 'another error', '<img src=x>': 'another error',
  constructor: 'another error', __proto__x: 'another error'})) {
  t = await show(health('failed', {state: 'failed', class: cls, call: '<b>x', window: '<b>y', ended_at: ago(1)}));
  has(t, 'failing: ', words);
  hasNot(element('healthBody').innerHTML, '<img', '<b>x', '<b>y');
}
// Embeddings fail alone.
t = await show(health('failed', good, {embeddings: {...refused, call: 'embeddings'}}));
assert.equal(dot(), 'bad ● hub ok · embeddings failing');
has(t, 'curation ok', 'embeddings failing: the provider refused the key (HTTP 401), embeddings');

// The budget. The window's numbers and its command come from the hub.
const month = (percent, more = {}) => ({state: 'ok', windows: [{window: 'monthly', percent, next_at: '2027-01-01T00:00:00Z',
  limits: [{unit: 'tokens', used: percent * 50000, cap: 5000000}], ...more}]});
const command = 'aimem budget --monthly N';
t = await show(health('ok', good));
has(t, 'budget no monthly cap');
t = await show(health('ok', good, {budget: month(79)}));
has(t, 'monthly cap: 3,950,000 of 5,000,000 tokens used (79%)'); hasNot(t, 'near', command);
t = await show(health('ok', good, {budget: month(80, {near: true, command})}));
has(t, '(80%); the use is near the cap', "to change the cap, run on the hub host as the service's user: " + command);
assert.equal(dot(), 'ok ● hub ok', 'a use near the cap is no failure');
const stopped = {state: 'failed', class: 'budget', window: 'monthly', ended_at: ago(10), failing_since: ago(2880), waiting: 1720};
t = await show(health('failed', stopped, {budget: month(99, {near: true, spent: true, command})}));
has(t, "failing: the hub's own budget is spent (monthly)", 'the failure began 2d ago', 'events waiting unread: 1,720',
  'the budget starts again at 2027-01-01 00:00 UTC', 'the next run does not fit', "service's user: " + command);
// "Room again" needs a budget computed after the run that was refused.
for (const budget of [month(62), {state: 'no_cap'}]) {
  for (const [computed, room] of [[ago(9), true], [new Date(NOW - 10 * 60e3 + 1000).toISOString(), true], [ago(10), false], [ago(11), false], [undefined, false]]) {
    t = await show(health('failed', stopped, {budget: {...budget, computed_at: computed}}));
    assert.equal(t.includes('the budget has room again; the next run can read'), room, `${budget.state} computed at ${computed}`);
    hasNot(t, command);
  }
}
t = await show(health('failed', stopped, {budget: {state: 'not_computed'}}));
has(t, 'not computed: the stores did not answer in time'); hasNot(t, 'has room again');
t = await show(health('failed', {...stopped, class: 'budget_unpriced'}, {budget: {state: 'ok', windows: [{window: 'monthly', percent: 90, near: true, spent: true,
  unpriced: true, limits: [{unit: 'usd', used: 9, cap: 10}]}]}}));
has(t, "failing: the budget's cap is in USD and no price is set (monthly)", '$9.00 of $10.00 used (90%); the cap is in USD and no price is set, so no run can start',
  'set AIMEM_PRICE_IN and AIMEM_PRICE_OUT in the env file on the hub host and restart the service, or set a cap in tokens');
hasNot(t, 'aimem budget', 'near the cap', 'does not fit');
t = await show(health('ok', good, {budget: {state: 'unreadable'}}));
has(t, 'the budget setting cannot be read');
t = await show(health('ok', good, {budget: {state: 'ok', stores_unread: 2, windows: [{window: 'daily', percent: 90, limits: [{unit: 'usd', used: 1.8, cap: 2}]}]}}));
has(t, 'no monthly cap', 'daily cap: $1.80 of $2.00 used (90%)', 'stores that could not be read: 2'); hasNot(t, 'near', 'aimem budget');

t = await show(health('ok', good, {budget: {...month(79), computed_at: ago(2)}}));
hasNot(t, 'computed');
for (const state of ['no_cap', 'unreadable']) {
  t = await show(health('ok', good, {budget: {state, computed_at: ago(30)}}));
  has(t, 'this was computed 30m ago');
}
t = await show(health('ok', good, {budget: {...month(79), computed_at: ago(30)}}));
has(t, 'this was computed 30m ago');

// A hub's answer without the part (an older service behind this page).
t = await show({status: 'ok', projects: 1, resources: {}});
hasNot(t, 'curation', 'budget');
assert.equal(dot(), 'ok ● hub ok');
console.log('health view: ok');
