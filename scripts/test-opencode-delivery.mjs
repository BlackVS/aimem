// Run with: node scripts/test-opencode-delivery.mjs  (Node 22.13 or later; Go on PATH)
//
// The OpenCode 2.x plugin's message delivery (docs/MESSAGES.md), driven
// through the plugin's own setup with a fake OpenCode context and a fake
// aimem (scripts/testdata/fakeaimem) at the plugin's local-binary path.
// The rows are those of the delivery task's table; the service's side of
// each row is tested in Go.
import assert from 'node:assert/strict';
import {execFileSync} from 'node:child_process';
import fs from 'node:fs';
import module from 'node:module';
import os from 'node:os';
import path from 'node:path';
import {fileURLToPath, pathToFileURL} from 'node:url';

if (typeof module.stripTypeScriptTypes !== 'function') {
  throw new Error(`this harness needs Node 22.13 or later (node:module stripTypeScriptTypes); this is ${process.version}`);
}
const repo = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');
const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'aimem-oc-delivery-'));
const project = path.join(tmp, 'project');
fs.mkdirSync(project);
const exe = process.platform === 'win32' ? '.exe' : '';
execFileSync('go', ['build', '-o', path.join(project, 'aimem' + exe), './scripts/testdata/fakeaimem'], {cwd: repo, stdio: 'inherit'});

const source = fs.readFileSync(path.join(repo, '.opencode', 'plugin', 'aimem.ts'), 'utf8');
const pluginFile = path.join(tmp, 'plugin.mjs');
fs.writeFileSync(pluginFile, module.stripTypeScriptTypes(source));
const plugin = (await import(pathToFileURL(pluginFile).href)).default;

const logFile = path.join(tmp, 'calls.jsonl');
const scriptFile = path.join(tmp, 'script.json');
process.env.FAKE_AIMEM_LOG = logFile;
process.env.FAKE_AIMEM_SCRIPT = scriptFile;
process.env.CLAUDE_PROJECT_DIR = path.join(tmp, 'another-checkout');

const OPENING = 'aimem: messages from other agents on this machine.';
const delivery = (body) => `${OPENING}\nThey came with the person's new prompt.\n${body}`;
const context = (text) => JSON.stringify({hookSpecificOutput: {hookEventName: 'UserPromptSubmit', additionalContext: text}});
const block = (text) => JSON.stringify({decision: 'block', reason: text});

const calls = () => fs.existsSync(logFile)
  ? fs.readFileSync(logFile, 'utf8').split('\n').filter(Boolean).map((l) => JSON.parse(l)) : [];
const delivers = () => calls().filter((c) => c.args[0] === 'deliver').map((c) => ({...c, input: JSON.parse(c.stdin)}));
const waitFor = async (cond, what, ms = 5000) => {
  const until = Date.now() + ms;
  while (!cond()) {
    if (Date.now() > until) throw new Error(`timed out waiting for ${what}`);
    await new Promise((r) => setTimeout(r, 20));
  }
};

// world starts the plugin with a fake OpenCode 2.x context.
async function world(script, {owner = project, channels = true} = {}) {
  fs.rmSync(logFile, {force: true});
  fs.writeFileSync(scriptFile, JSON.stringify(script));
  const hooks = {};
  const synthetic = [];
  const prompts = [];
  const queue = [];
  let wake = () => {};
  const session = {
    hook: async (name, fn) => { hooks[name] = fn; },
    get: async () => ({location: {directory: owner}}),
    context: async () => [],
  };
  if (channels) {
    session.synthetic = async (a) => { synthetic.push(a); return {id: `in${synthetic.length}`, ...a}; };
    session.prompt = async (a) => { prompts.push(a); };
  }
  const ctx = {
    location: {directory: project, project: {id: 'global', directory: project}},
    model: {list: async () => []},
    session,
    event: {
      subscribe: ({signal}) => ({
        async *[Symbol.asyncIterator]() {
          while (!signal.aborted) {
            if (queue.length) { yield queue.shift(); continue; }
            await new Promise((r) => { wake = r; signal.addEventListener('abort', r, {once: true}); });
          }
        },
      }),
    },
  };
  const stop = await plugin.setup(ctx);
  const emit = (type, data) => { queue.push({type, data}); wake(); };
  const prompt = (sid) => hooks.prompt?.({sessionID: sid, messageID: 'm', prompt: {text: 'hi'}});
  const request = (sid) => hooks.context({sessionID: sid, system: [], messages: [], model: undefined});
  return {hooks, synthetic, prompts, emit, prompt, request, stop};
}

const tests = [];
const test = (name, fn) => tests.push([name, fn]);

test('rows 1-3, B: the first ask claims, later ones ask at a prompt; a delivery goes in as an item without a turn', async () => {
  const w = await world([{out: context(delivery('one'))}, {out: ''}, {out: context(delivery('two'))}]);
  await w.prompt('s1');
  await w.request('s1');
  await w.prompt('s1');
  const d = delivers();
  assert.deepEqual(d.map((c) => c.input.hook_event_name), ['SessionStart', 'UserPromptSubmit', 'UserPromptSubmit']);
  assert.ok(d.every((c) => c.input.session_id === 's1' && c.input.cwd === project));
  assert.ok(d.every((c) => c.claude_project_dir === ''), 'CLAUDE_PROJECT_DIR is not passed on');
  assert.deepEqual(w.synthetic, [
    {sessionID: 's1', text: delivery('one'), resume: false},
    {sessionID: 's1', text: delivery('two'), resume: false},
  ]);
  w.stop();
});

test('rows 2 and 9: before a request only a delivery goes in; a status line comes only with the first ask or a prompt', async () => {
  const line = 'aimem: this session gets no messages from other agents: the name local:b is held by another session.';
  const w = await world([{out: context(line)}, {out: context(line)}, {out: context(delivery('three'))}, {out: context(line)}]);
  await w.request('s2'); // the first ask: its line goes in
  await w.request('s2'); // a later one: the line does not
  await w.request('s2'); // a delivery does
  await w.prompt('s2'); // at a prompt the line goes in
  assert.deepEqual(w.synthetic.map((s) => s.text), [line, delivery('three'), line]);
  w.stop();
});

test('rows 9 and 14 (D3): a line instead of a delivery at a prompt makes the next prompt claim again', async () => {
  const notHolder = 'aimem: this session gets no messages from other agents: the name local:b is not claimed by this session; a session start claims it or says why.';
  const held = 'aimem: this session gets no messages from other agents: the name local:b is held by another session.';
  const w = await world([
    {out: ''}, // 1: the first ask finds the service down: silent, claimed in the plugin's eyes
    {out: context(notHolder)}, // 2: the service is back; the session does not hold the name
    {out: context(delivery('now mine'))}, // 3: asked as the start again: the claim and the delivery
    {out: ''}, // 4: an ordinary prompt
    {out: context(notHolder)}, // 5: taken over by another session
    {out: context(held)}, // 6: the start again: held by another, no take-over
    {out: context(notHolder)}, // 7: the lines alternate, one per prompt
  ]);
  for (let i = 0; i < 7; i++) await w.prompt('s11');
  assert.deepEqual(delivers().map((c) => c.input.hook_event_name), [
    'SessionStart', 'UserPromptSubmit', 'SessionStart', 'UserPromptSubmit', 'UserPromptSubmit', 'SessionStart', 'UserPromptSubmit']);
  assert.deepEqual(w.synthetic.map((s) => s.text), [notHolder, delivery('now mine'), notHolder, held, notHolder]);
  w.stop();
});

test('row 15: after a failed ask nothing more is asked before a request in that turn; a new turn asks again', async () => {
  const w = await world([{out: '', exit: 1}, {out: context(delivery('four'))}, {out: ''}]);
  await w.request('s3'); // fails
  await w.request('s3'); // no spawn
  assert.equal(delivers().length, 1);
  w.emit('session.execution.succeeded', {sessionID: 's3'}); // the turn ends: E asks
  await waitFor(() => delivers().length === 2, 'the ask at the end of the turn');
  await w.request('s3'); // the next turn asks before a request again
  await waitFor(() => delivers().length === 3, 'an ask in the next turn');
  assert.equal(delivers()[0].input.hook_event_name, 'SessionStart');
  assert.equal(delivers()[2].input.hook_event_name, 'SessionStart', 'a failed first ask is asked again as the start');
  w.stop();
});

test('row 15: an ask that printed nothing after the command gave up counts as failed', async () => {
  const w = await world([{out: '', sleep_ms: 6700}]);
  await w.request('s4');
  await w.request('s4');
  assert.equal(delivers().length, 1, 'no second spawn in the turn');
  await w.prompt('s4');
  assert.equal(delivers().length, 2, 'a prompt asks again');
  w.stop();
});

test('rows 3 and 10: the end of a turn resumes only for a refused end, steered', async () => {
  const w = await world([{out: ''}, {out: block(delivery('reply please'))}, {out: ''}]);
  await w.prompt('s5');
  w.emit('session.execution.succeeded', {sessionID: 's5'});
  await waitFor(() => w.prompts.length === 1, 'the resume');
  assert.deepEqual(w.prompts[0], {sessionID: 's5', text: delivery('reply please'), resume: true, delivery: 'steer'});
  assert.equal(delivers()[1].input.hook_event_name, 'Stop');
  w.emit('session.execution.succeeded', {sessionID: 's5'}); // the resumed turn ends with nothing new
  await waitFor(() => delivers().length === 3, 'the second end ask');
  await new Promise((r) => setTimeout(r, 100));
  assert.equal(w.prompts.length, 1, 'no further turn without a new message');
  w.stop();
});

test('row 2 at the end: a delivery that does not refuse the end starts no turn', async () => {
  const w = await world([{out: ''}, {out: context(delivery('fyi'))}]);
  await w.prompt('s6');
  w.emit('session.execution.succeeded', {sessionID: 's6'});
  await waitFor(() => delivers().length === 2, 'the end ask');
  await new Promise((r) => setTimeout(r, 100));
  assert.equal(w.prompts.length, 0);
  w.stop();
});

test('row 16: a failed or interrupted turn asks nothing at its end', async () => {
  const w = await world([{out: ''}]);
  await w.prompt('s7');
  w.emit('session.execution.failed', {sessionID: 's7'});
  w.emit('session.execution.interrupted', {sessionID: 's7'});
  await new Promise((r) => setTimeout(r, 300));
  assert.equal(delivers().length, 1);
  w.stop();
});

test('row 12: a session of another directory is not asked for', async () => {
  const w = await world([], {owner: path.join(tmp, 'elsewhere')});
  await w.prompt('s8');
  await w.request('s8');
  w.emit('session.execution.succeeded', {sessionID: 's8'});
  await new Promise((r) => setTimeout(r, 300));
  assert.equal(delivers().length, 0);
  w.stop();
});

test('a host without the two channels is never asked for, so nothing is marked read', async () => {
  const w = await world([{out: context(delivery('x'))}], {channels: false});
  assert.equal(w.hooks.prompt, undefined);
  await w.request('s9');
  w.emit('session.execution.succeeded', {sessionID: 's9'});
  await new Promise((r) => setTimeout(r, 300));
  assert.equal(delivers().length, 0);
  w.stop();
});

test('row 18: an item the plugin put in is not journaled as the person\'s request', async () => {
  const w = await world([{out: context(delivery('mail'))}]);
  await w.prompt('s10');
  w.emit('session.inbox.enqueued', {sessionID: 's10', inboxID: 'i1', item: {type: 'user', payload: {text: delivery('mail')}}});
  w.emit('session.inbox.delivered', {sessionID: 's10', inboxID: 'i1'});
  w.emit('session.inbox.enqueued', {sessionID: 's10', inboxID: 'i2', item: {type: 'user', payload: {text: 'the person asks'}}});
  w.emit('session.inbox.delivered', {sessionID: 's10', inboxID: 'i2'});
  w.emit('session.text.ended', {sessionID: 's10', text: 'done', assistantMessageID: 'a1'});
  w.emit('session.execution.succeeded', {sessionID: 's10'});
  await waitFor(() => calls().some((c) => c.args[0] === 'submit'), 'the journal submit');
  const submitted = calls().filter((c) => c.args[0] === 'submit').map((c) => c.stdin).join('\n');
  assert.ok(submitted.includes('the person asks'), submitted);
  assert.ok(!submitted.includes('mail'), 'the delivery was journaled as the request');
  w.stop();
});

let failed = 0;
for (const [name, fn] of tests) {
  try {
    await fn();
    console.log(`ok   ${name}`);
  } catch (err) {
    failed++;
    console.log(`FAIL ${name}\n${err?.stack ?? err}`);
  }
}
// The plugin's journal submits are detached spawns of the fake, which may
// still hold a file here on Windows: the cleanup never fails the run.
try {
  fs.rmSync(tmp, {recursive: true, force: true, maxRetries: 10, retryDelay: 200});
} catch (err) {
  console.log(`note: ${tmp} was not removed: ${err.code ?? err}`);
}
if (failed) process.exit(1);
console.log(`${tests.length} passed`);
