// Run with: node scripts/test-opencode-delivery.mjs  (Node 22.13 or later; Go on PATH)
//
// The OpenCode 2.x plugin's message delivery (docs/MESSAGES.md), driven
// through the plugin's own setup with a fake OpenCode context and a fake
// aimem (scripts/testdata/fakeaimem) installed in a directory on PATH.
// Copies of the fake are also planted where the plugin must never run one:
// at the project's root and in a PATH entry inside the project, reached
// also through the relative and empty PATH entries put first. Every call
// the fake records names its executable, and a case fails when a planted
// copy ran.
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
const installed = path.join(tmp, 'bin');
const projectBin = path.join(project, 'bin');
fs.mkdirSync(installed);
fs.mkdirSync(projectBin);
execFileSync('go', ['build', '-o', path.join(installed, 'aimem' + exe), './scripts/testdata/fakeaimem'], {cwd: repo, stdio: 'inherit'});
for (const dir of [project, projectBin]) fs.copyFileSync(path.join(installed, 'aimem' + exe), path.join(dir, 'aimem' + exe));
fs.chmodSync(path.join(projectBin, 'aimem' + exe), 0o755);
fs.chmodSync(path.join(project, 'aimem' + exe), 0o755);
const realInstalled = fs.realpathSync(installed);
const pathWith = (...dirs) => ['.', '', projectBin, ...dirs].join(path.delimiter);
process.env.PATH = pathWith(installed, process.env.PATH ?? '');
// OpenCode runs in the project, so a relative PATH entry names a
// directory of it, here as there.
process.chdir(project);

const source = fs.readFileSync(path.join(repo, '.opencode', 'plugin', 'aimem.ts'), 'utf8');
const pluginFile = path.join(tmp, 'plugin.mjs');
fs.writeFileSync(pluginFile, module.stripTypeScriptTypes(source));
const plugin = (await import(pathToFileURL(pluginFile).href)).default;

// Each case owns its log and its scripts: world gives it a directory of
// its own and points the fake there, so a late child of one case writes
// into that case's log, never into the next one's.
let logFile = path.join(tmp, 'none.jsonl');
process.env.CLAUDE_PROJECT_DIR = path.join(tmp, 'another-checkout');

// A rejection nobody handled is a failure of the plugin, whichever case
// it surfaces in.
const unhandled = [];
process.on('unhandledRejection', (err) => { unhandled.push(err); });

const OPENING = 'aimem: messages from other agents on this machine.';
const delivery = (body) => `${OPENING}\nThey came with the person's new prompt.\n${body}`;
const context = (text) => JSON.stringify({hookSpecificOutput: {hookEventName: 'UserPromptSubmit', additionalContext: text}});
const block = (text) => JSON.stringify({decision: 'block', reason: text});

const callsIn = (file) => fs.existsSync(file)
  ? fs.readFileSync(file, 'utf8').split('\n').filter(Boolean).map((l) => JSON.parse(l)) : [];
const calls = () => callsIn(logFile);
const delivers = () => calls().filter((c) => c.args[0] === 'deliver').map((c) => ({...c, input: JSON.parse(c.stdin)}));
const realNow = performance.now.bind(performance);
const waitFor = async (cond, what, ms = 5000) => {
  const until = realNow() + ms; // a case may set the clocks itself
  while (!cond()) {
    if (realNow() > until) throw new Error(`timed out waiting for ${what}`);
    await new Promise((r) => setTimeout(r, 20));
  }
};

// world starts the plugin with a fake OpenCode 2.x context.
async function world(script, {launch = project, owner = launch, channels = true, reject = false, promptHook = true, recall = {}, waits = [], idle = async () => undefined, onSynthetic = () => {}} = {}) {
  const dir = fs.mkdtempSync(path.join(tmp, 'case-'));
  logFile = path.join(dir, 'calls.jsonl');
  process.env.FAKE_AIMEM_LOG = logFile;
  process.env.FAKE_AIMEM_SCRIPT = path.join(dir, 'script.json');
  process.env.FAKE_AIMEM_RECALL = path.join(dir, 'recall.json');
  process.env.FAKE_AIMEM_WAIT = path.join(dir, 'wait.json');
  fs.writeFileSync(process.env.FAKE_AIMEM_SCRIPT, JSON.stringify(script));
  fs.writeFileSync(process.env.FAKE_AIMEM_RECALL, JSON.stringify(recall));
  fs.writeFileSync(process.env.FAKE_AIMEM_WAIT, JSON.stringify(waits));
  const hooks = {};
  const synthetic = [];
  const prompts = [];
  const queue = [];
  let wake = () => {};
  const session = {
    hook: async (name, fn) => {
      if (name === 'prompt' && !promptHook) throw new Error('no prompt hook');
      hooks[name] = fn;
    },
    get: async () => ({location: {directory: owner}, time: {idle: await idle()}}),
    context: async () => [],
  };
  if (channels) {
    session.synthetic = async (a) => {
      synthetic.push(a);
      await onSynthetic(a);
      if (reject) throw new Error('synthetic refused');
      return {id: `in${synthetic.length}`, ...a};
    };
    session.prompt = async (a) => {
      prompts.push(a);
      if (reject) throw new Error('prompt refused');
    };
  }
  const ctx = {
    location: {directory: launch, project: {id: 'global', directory: launch}},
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
  const abort = await plugin.setup(ctx);
  // stop waits until no call has reached the fake for 400 ms, so an ask
  // this world started (the end of a turn is not awaited) never lands in
  // the next case's log, then ends the plugin's event stream.
  const stop = async () => {
    let seen = -1;
    for (let i = 0; i < 100 && calls().length !== seen; i++) {
      seen = calls().length;
      await new Promise((r) => setTimeout(r, 400));
    }
    abort();
  };
  const emit = (type, data) => { queue.push({type, data}); wake(); };
  const prompt = (sid) => hooks.prompt?.({sessionID: sid, messageID: 'm', prompt: {text: 'hi'}});
  const request = async (sid) => {
    const e = {sessionID: sid, system: [], messages: [], model: undefined};
    await hooks.context(e);
    return e;
  };
  return {hooks, synthetic, prompts, emit, prompt, request, stop, abort};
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
  await w.stop();
});

test('rows 2 and 9: before a request only a delivery goes in; a status line comes only with the first ask or a prompt', async () => {
  const line = 'aimem: this session gets no messages from other agents: the name local:b is held by another session.';
  const w = await world([{out: context(line)}, {out: context(line)}, {out: context(delivery('three'))}, {out: context(line)}]);
  await w.request('s2'); // the first ask: its line goes in
  await w.request('s2'); // a later one: the line does not
  await w.request('s2'); // a delivery does
  await w.prompt('s2'); // at a prompt the line goes in
  assert.deepEqual(w.synthetic.map((s) => s.text), [line, delivery('three'), line]);
  await w.stop();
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
  await w.stop();
});

const notHolderLine = 'aimem: this session gets no messages from other agents: the name local:b is not claimed by this session; a session start claims it or says why.';

test('B1: a prompt that got a line claims again at the next prompt, and no request in between uses it', async () => {
  const w = await world([
    {out: ''}, // P1: the first ask, silent
    {out: context(notHolderLine)}, // P2: a line: the next prompt claims again
    {out: context(notHolderLine)}, // C: asked as an ordinary prompt; its line is not put in
    {out: context(delivery('claimed now'))}, // P3: the start again
    {out: ''}, // C
  ]);
  await w.prompt('s12');
  await w.prompt('s12');
  const afterP2 = w.synthetic.length;
  await w.request('s12');
  assert.equal(w.synthetic.length, afterP2, 'one line for the prompt, not two');
  await w.prompt('s12');
  await w.request('s12');
  assert.deepEqual(delivers().map((c) => c.input.hook_event_name),
    ['SessionStart', 'UserPromptSubmit', 'UserPromptSubmit', 'SessionStart', 'UserPromptSubmit']);
  assert.deepEqual(w.synthetic.map((x) => x.text), [notHolderLine, delivery('claimed now')]);
  await w.stop();
});

test('B2: a stop ask that fails after the next prompt began leaves that turn asking', async () => {
  const w = await world([{out: ''}, {out: '', exit: 1, sleep_ms: 800}, {out: ''}, {out: context(delivery('in time'))}]);
  await w.prompt('s13');
  w.emit('session.execution.succeeded', {sessionID: 's13'});
  await waitFor(() => delivers().length === 2, 'the stop ask');
  await w.prompt('s13'); // the next turn, while the stop ask still runs
  await new Promise((r) => setTimeout(r, 1200)); // the stop ask has failed by now
  await w.request('s13');
  assert.equal(delivers().length, 4, 'the request of the new turn was asked for');
  assert.deepEqual(w.synthetic.map((x) => x.text), [delivery('in time')]);
  await w.stop();
});

test('B3: a text the plugin put in is used up by its own item; the same text from the person is journaled', async () => {
  const text = delivery('mail-B3');
  const w = await world([{out: context(text)}]);
  await w.prompt('s14');
  w.emit('session.inbox.enqueued', {sessionID: 's14', inboxID: 'j1', item: {type: 'user', payload: {text}}});
  w.emit('session.inbox.delivered', {sessionID: 's14', inboxID: 'j1'});
  w.emit('session.inbox.enqueued', {sessionID: 's14', inboxID: 'j2', item: {type: 'user', payload: {text}}});
  w.emit('session.inbox.delivered', {sessionID: 's14', inboxID: 'j2'});
  w.emit('session.text.ended', {sessionID: 's14', text: 'ok', assistantMessageID: 'a3'});
  w.emit('session.execution.succeeded', {sessionID: 's14'});
  await waitFor(() => calls().some((c) => c.args[0] === 'submit'), 'the journal submit');
  const payload = JSON.parse(calls().find((c) => c.args[0] === 'submit').stdin);
  assert.equal(payload.event.user_request, text, 'the person\'s item, once');
  await w.stop();
});

test('B3: a text whose put-in threw is not kept, so an item of the person with that text is journaled', async () => {
  const text = delivery('mail-B3b');
  const w = await world([{out: context(text)}], {reject: true});
  await w.prompt('s17');
  w.emit('session.inbox.enqueued', {sessionID: 's17', inboxID: 'k1', item: {type: 'user', payload: {text}}});
  w.emit('session.inbox.delivered', {sessionID: 's17', inboxID: 'k1'});
  w.emit('session.text.ended', {sessionID: 's17', text: 'ok', assistantMessageID: 'a4'});
  w.emit('session.execution.succeeded', {sessionID: 's17'});
  await waitFor(() => calls().some((c) => c.args[0] === 'submit'), 'the journal submit');
  const payload = JSON.parse(calls().find((c) => c.args[0] === 'submit').stdin);
  assert.equal(payload.event.user_request, text);
  await w.stop();
});

test('B3: a steered text whose prompt threw is not kept either', async () => {
  const text = delivery('mail-B3c');
  const w = await world([{out: ''}, {out: block(text)}], {reject: true});
  await w.prompt('s18');
  w.emit('session.execution.succeeded', {sessionID: 's18'});
  await waitFor(() => w.prompts.length === 1, 'the steered prompt');
  w.emit('session.inbox.enqueued', {sessionID: 's18', inboxID: 'm1', item: {type: 'user', payload: {text}}});
  w.emit('session.inbox.delivered', {sessionID: 's18', inboxID: 'm1'});
  w.emit('session.text.ended', {sessionID: 's18', text: 'ok', assistantMessageID: 'a5'});
  w.emit('session.execution.succeeded', {sessionID: 's18'});
  await waitFor(() => calls().some((c) => c.args[0] === 'submit' && JSON.parse(c.stdin).event.user_request === text), 'the journal submit of the item');
  await w.stop();
});

test('B4 and row 11: a channel that throws after deliver answered; the session goes on and later hooks ask', async () => {
  const w = await world([
    {out: context(delivery('p'))}, // P: synthetic throws
    {out: context(delivery('c'))}, // C: synthetic throws
    {out: block(delivery('e'))}, // E: prompt throws
    {out: ''}, // P of the next turn
  ], {reject: true});
  await w.prompt('s15');
  await w.request('s15');
  w.emit('session.execution.succeeded', {sessionID: 's15'});
  await waitFor(() => w.prompts.length === 1, 'the steered prompt');
  await w.prompt('s15');
  assert.equal(delivers().length, 4, 'each later hook asked');
  assert.equal(w.synthetic.length, 2);
  await new Promise((r) => setTimeout(r, 100));
  assert.deepEqual(unhandled, [], 'no unhandled rejection');
  await w.stop();
});

test('B5: a character split between two reads of the answer goes in whole', async () => {
  const text = delivery('café, naïve');
  const out = context(text);
  const at = Buffer.from(out).indexOf(Buffer.from('é')) + 1; // inside the two bytes of é
  const w = await world([{out, split_at: at}]);
  await w.prompt('s16');
  assert.deepEqual(w.synthetic.map((x) => x.text), [text]);
  await w.stop();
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
  await w.stop();
});

test('row 15: an ask that printed nothing after the command gave up counts as failed', async () => {
  const w = await world([{out: '', sleep_ms: 6700}]);
  await w.request('s4');
  await w.request('s4');
  assert.equal(delivers().length, 1, 'no second spawn in the turn');
  await w.prompt('s4');
  assert.equal(delivers().length, 2, 'a prompt asks again');
  await w.stop();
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
  await w.stop();
});

test('row 2 at the end: a delivery that does not refuse the end starts no turn', async () => {
  const w = await world([{out: ''}, {out: context(delivery('fyi'))}]);
  await w.prompt('s6');
  w.emit('session.execution.succeeded', {sessionID: 's6'});
  await waitFor(() => delivers().length === 2, 'the end ask');
  await new Promise((r) => setTimeout(r, 100));
  assert.equal(w.prompts.length, 0);
  await w.stop();
});

test('row 16: a failed or interrupted turn asks nothing at its end', async () => {
  const w = await world([{out: ''}]);
  await w.prompt('s7');
  w.emit('session.execution.failed', {sessionID: 's7'});
  w.emit('session.execution.interrupted', {sessionID: 's7'});
  await new Promise((r) => setTimeout(r, 300));
  assert.equal(delivers().length, 1);
  await w.stop();
});

test('row 12: a session of another directory is not asked for', async () => {
  const w = await world([], {owner: path.join(tmp, 'elsewhere')});
  await w.prompt('s8');
  await w.request('s8');
  w.emit('session.execution.succeeded', {sessionID: 's8'});
  await new Promise((r) => setTimeout(r, 300));
  assert.equal(delivers().length, 0);
  await w.stop();
});

test('a host without the two channels is never asked for, so nothing is marked read', async () => {
  const w = await world([{out: context(delivery('x'))}], {channels: false});
  assert.equal(w.hooks.prompt, undefined);
  await w.request('s9');
  w.emit('session.execution.succeeded', {sessionID: 's9'});
  await new Promise((r) => setTimeout(r, 300));
  assert.equal(delivers().length, 0);
  await w.stop();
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
  await w.stop();
});

// The repeat (task 01a2474c): the plugin labels each ask, so the service
// knows which one is the person's prompt, also the first one, which goes as
// a start.
const repeat = (addr) => `${OPENING}\nat the end of your turn\n\n${addr} from local:a at now\nreply required\nsubject: asks\n` +
  'aimem put this message in whole earlier in this turn, and it has no reply from you yet; its text is above.';

test('repeat: a prompt-hook ask is labelled prompt, also the first one sent as a start; a request\'s ask context; an end none', async () => {
  const w = await world([{out: ''}, {out: ''}, {out: ''}, {out: ''}]);
  await w.prompt('r1');
  await w.request('r1');
  await w.prompt('r1');
  w.emit('session.execution.succeeded', {sessionID: 'r1'});
  await waitFor(() => delivers().length === 4, 'the end ask');
  const d = delivers();
  assert.deepEqual(d.map((c) => [c.input.hook_event_name, c.input.aimem_point]),
    [['SessionStart', 'prompt'], ['UserPromptSubmit', 'context'], ['UserPromptSubmit', 'prompt'], ['Stop', undefined]]);
  await w.stop();
});

test('repeat: without a prompt hook no ask is labelled, so the service marks nothing (no repeat)', async () => {
  const w = await world([{out: ''}, {out: ''}], {promptHook: false});
  await w.request('r2');
  await w.request('r2');
  const d = delivers();
  assert.deepEqual(d.map((c) => [c.input.hook_event_name, c.input.aimem_point]),
    [['SessionStart', undefined], ['UserPromptSubmit', undefined]]);
  await w.stop();
});

test('repeat: a repeat at the end of a turn resumes it steered, and its item is not journaled as the person\'s', async () => {
  const text = repeat('local:c1#3');
  const w = await world([{out: ''}, {out: block(text)}, {out: ''}]);
  await w.prompt('r3');
  w.emit('session.execution.succeeded', {sessionID: 'r3'});
  await waitFor(() => w.prompts.length === 1, 'the resume');
  assert.deepEqual(w.prompts[0], {sessionID: 'r3', text, resume: true, delivery: 'steer'});
  w.emit('session.inbox.enqueued', {sessionID: 'r3', inboxID: 'j1', item: {type: 'user', payload: {text}}});
  w.emit('session.inbox.delivered', {sessionID: 'r3', inboxID: 'j1'});
  w.emit('session.text.ended', {sessionID: 'r3', text: 'replied', assistantMessageID: 'a9'});
  w.emit('session.execution.succeeded', {sessionID: 'r3'});
  await waitFor(() => delivers().length === 3, 'the resumed turn\'s end ask');
  await new Promise((r) => setTimeout(r, 100));
  assert.equal(w.prompts.length, 1, 'the resumed turn ends without another resume');
  const submitted = calls().filter((c) => c.args[0] === 'submit').map((c) => c.stdin).join('\n');
  assert.ok(!submitted.includes('no reply from you yet'), 'the repeat was journaled as the request');
  await w.stop();
});

test('P1: the plugin runs the installed aimem, never one in the project or a relative or empty PATH entry', async () => {
  const w = await world([{out: context(delivery('one'))}]);
  await w.prompt('p1');
  const c = calls();
  assert.ok(c.length >= 1, 'the installed aimem ran');
  assert.ok(c.every((x) => path.dirname(fs.realpathSync(x.exe)) === realInstalled), 'only the installed aimem ran');
  assert.equal(w.synthetic.length, 1);
  await w.stop();
});

// logged collects what the plugin writes to console.error while fn runs.
async function logged(fn) {
  const lines = [];
  const original = console.error;
  console.error = (...args) => lines.push(args.map(String).join(' '));
  try {
    await fn();
  } finally {
    console.error = original;
  }
  return lines;
}
const NOT_JOURNALED = 'so this session is not journaled and gets no messages from other agents.';
const NONE_LINE = 'aimem: the OpenCode plugin found no usable `aimem` on the PATH OpenCode started with ' +
  `(it uses only absolute PATH entries outside the open checkout), ${NOT_JOURNALED} ` +
  'Install aimem (its client install guide), then restart OpenCode.';
const insideLine = (top, bin) => `aimem: the OpenCode plugin found \`aimem\` only inside the open checkout \`${top}\` ` +
  `(\`${bin}\`), and it never runs one from there, ${NOT_JOURNALED} ` +
  `Put an installed \`aimem\` in a PATH directory outside \`${top}\`, then restart OpenCode.`;
const noticeLines = (lines) => lines.filter((l) => l.startsWith('aimem: the OpenCode plugin found'));

test('P2: with only planted aimem copies the plugin runs none, says why once, and the session goes on', async () => {
  const saved = process.env.PATH;
  process.env.PATH = pathWith();
  try {
    let w, e;
    const lines = await logged(async () => {
      w = await world([{out: context(delivery('one'))}]);
      await w.prompt('p2');
      e = await w.request('p2');
      await w.prompt('p2');
      w.emit('session.tool.input.started', {sessionID: 'p2', id: 't1', name: 'shell'});
      w.emit('session.tool.failed', {sessionID: 'p2', id: 't1', error: {message: 'boom'}});
      w.emit('session.execution.succeeded', {sessionID: 'p2'});
      await new Promise((r) => setTimeout(r, 300));
    });
    const top = fs.realpathSync(project);
    const line = `aimem: the OpenCode plugin found \`aimem\` only inside the open checkout \`${top}\` ` +
      `(\`${path.join(top, 'aimem' + exe)}\`), and it never runs one from there, ${NOT_JOURNALED} ` +
      `Put an installed \`aimem\` in a PATH directory outside \`${top}\`, then restart OpenCode.`;
    assert.deepEqual(calls(), [], 'no aimem ran, a planted one least of all');
    assert.deepEqual(w.synthetic, [{sessionID: 'p2', text: line, resume: false}], 'the one line, once, as an item without a turn');
    assert.deepEqual(lines.filter((l) => l.startsWith('aimem: the OpenCode plugin found')), [line], 'the same line logged once');
    assert.deepEqual(w.prompts, [], 'no turn started');
    assert.deepEqual(e.system, []);
    await w.stop();
  } finally {
    process.env.PATH = saved;
  }
});

test('P5: with no aimem anywhere on PATH the line says so, once per process, also across sessions', async () => {
  const saved = process.env.PATH;
  process.env.PATH = fs.mkdtempSync(path.join(tmp, 'empty-'));
  const line = NONE_LINE;
  try {
    let w;
    const lines = await logged(async () => {
      w = await world([]);
      await w.request('n1');
      await w.prompt('n1');
      await w.prompt('n2');
      await new Promise((r) => setTimeout(r, 100));
    });
    assert.deepEqual(w.synthetic, [{sessionID: 'n1', text: line, resume: false}], 'once, to the session that asked first');
    assert.deepEqual(lines.filter((l) => l.startsWith('aimem: the OpenCode plugin found')), [line]);
    await w.stop();
    // A host without the channels: the log line alone, at the first submit.
    let v;
    const alone = await logged(async () => {
      v = await world([], {channels: false});
      v.emit('session.text.ended', {sessionID: 'n3', text: 'a reply', assistantMessageID: 'a1'});
      v.emit('session.execution.succeeded', {sessionID: 'n3'});
      await new Promise((r) => setTimeout(r, 200));
    });
    assert.deepEqual(v.synthetic, []);
    assert.deepEqual(alone.filter((l) => l.startsWith('aimem: the OpenCode plugin found')), [line]);
    await v.stop();
  } finally {
    process.env.PATH = saved;
  }
});

// The notice's decision: one PATH entry (its kind) by what sits there
// gives a run, wording 1 (none usable) or wording 2 (only inside the open
// checkout). Expectations first; off Windows a file without the execute
// bit is a column of its own (Windows has no such bit).
const RUNS = 'runs';
const NOTICE_TABLE = {
  //                 executable  non-exec  directory  nothing
  'absolute outside': [RUNS, 1, 1, 1],
  'absolute inside': [2, 1, 1, 1],
  'relative inside': [2, 1, 1, 1],
  'relative outside': [1, 1, 1, 1],
  'empty': [2, 1, 1, 1],
};
const CONTENTS = ['executable', 'non-exec', 'directory', 'nothing'];

test('N: the notice table, every PATH entry kind by what sits there', async () => {
  const saved = process.env.PATH;
  let cell = 0;
  try {
    for (const [kind, row] of Object.entries(NOTICE_TABLE)) {
      for (const [i, what] of CONTENTS.entries()) {
        if (what === 'non-exec' && process.platform === 'win32') continue;
        const base = fs.mkdtempSync(path.join(tmp, `notice-${cell++}-`));
        const top = path.join(base, 'checkout');
        const out = path.join(base, 'out');
        fs.mkdirSync(path.join(top, '.git'), {recursive: true});
        fs.mkdirSync(path.join(top, 'bin'));
        fs.mkdirSync(out);
        const [dir, entry] = {
          'absolute outside': [out, out],
          'absolute inside': [path.join(top, 'bin'), path.join(top, 'bin')],
          'relative inside': [path.join(top, 'bin'), 'bin'],
          'relative outside': [out, path.join('..', 'out')],
          'empty': [top, ''],
        }[kind];
        const bin = path.join(dir, 'aimem' + exe);
        if (what === 'executable' || what === 'non-exec') {
          fs.copyFileSync(path.join(installed, 'aimem' + exe), bin);
          fs.chmodSync(bin, what === 'executable' ? 0o755 : 0o644);
        } else if (what === 'directory') {
          fs.mkdirSync(bin);
        }
        process.env.PATH = entry;
        if (row[i] === RUNS) allowedExe.add(fs.realpathSync(dir));
        let w;
        const lines = await logged(async () => {
          w = await world([], {launch: top});
          await w.prompt('n');
          await new Promise((r) => setTimeout(r, 50));
        });
        const want = row[i] === RUNS ? [] : [row[i] === 1 ? NONE_LINE : insideLine(fs.realpathSync(top), path.join(fs.realpathSync(dir), 'aimem' + exe))];
        const where = `${kind} / ${what}`;
        assert.deepEqual(w.synthetic.map((x) => x.text).filter((t) => t.startsWith('aimem: the OpenCode plugin found')), want, `${where}: the item`);
        assert.deepEqual(noticeLines(lines), want, `${where}: the log`);
        assert.equal(calls().length > 0, row[i] === RUNS, `${where}: whether an aimem ran`);
        await w.stop();
      }
    }
  } finally {
    process.env.PATH = saved;
  }
});

test('N: an aimem gone between a turn\'s prompt and its end is said at the end, in the session, not used up by the submit', async () => {
  const saved = process.env.PATH;
  try {
    let w;
    const lines = await logged(async () => {
      w = await world([{out: ''}]);
      await w.prompt('g');
      process.env.PATH = fs.mkdtempSync(path.join(tmp, 'gone-'));
      w.emit('session.text.ended', {sessionID: 'g', text: 'a reply', assistantMessageID: 'a1'});
      w.emit('session.execution.succeeded', {sessionID: 'g'});
      await waitFor(() => w.synthetic.length > 0, 'the notice item');
    });
    assert.deepEqual(w.synthetic, [{sessionID: 'g', text: NONE_LINE, resume: false}]);
    assert.deepEqual(noticeLines(lines), [NONE_LINE]);
    assert.deepEqual(w.prompts, []);
    await w.stop();
  } finally {
    process.env.PATH = saved;
  }
});

// A project wired for the handoff (opencode.json names it in
// `instructions`, as aimem's wiring writes), with a handoff of `body`.
function handoffProject(body) {
  const dir = fs.mkdtempSync(path.join(tmp, 'handoff-'));
  fs.mkdirSync(path.join(dir, '.git'));
  fs.mkdirSync(path.join(dir, 'docs'));
  fs.writeFileSync(path.join(dir, 'opencode.json'), JSON.stringify({instructions: ['docs/SESSION-STATE.md']}));
  fs.writeFileSync(path.join(dir, 'docs', 'SESSION-STATE.md'), body);
  return dir;
}
const BIG_HANDOFF = '# Handoff\n\nMARKER-HEAD\n\n' + Array.from({length: 400}, (_, i) => `- item ${i}: an old line kept for the record\n`).join('') + '\nMARKER-TAIL\n';
const OVER_NOTE = (size) => `[aimem: ${path.join('docs', 'SESSION-STATE.md')} is ${size} bytes, over the 8192-byte session-start limit; ` +
  'OpenCode puts it in whole on every request. ' +
  'Run `aimem handoff compact` to move its history to docs/SESSION-STATE-ARCHIVE.md, which is never injected.]';
// openCodeCopy is the system text OpenCode 2.0.30 and later build from
// `instructions` (instruction-discovery.ts render()): the file whole,
// joined with the other instruction files.
const openCodeCopy = (dir, body) => `Instructions from: ${path.join(dir, 'AGENTS.md')}\nbe brief\n\nInstructions from: ${path.join(dir, 'docs', 'SESSION-STATE.md')}\n${body}`;
// The plugin names the handoff by the wired root, which on Windows comes
// case-folded: the first line is compared without case there.
const fold = (t) => (process.platform === 'win32' ? t.replace(/^[^\n]*/, (l) => l.toLowerCase()) : t);
const pluginCopy = (dir, body) => fold(`Instructions from: ${path.join(dir, 'docs', 'SESSION-STATE.md')}\n${body}`);
const requestWith = async (w, sid, system) => {
  const e = {sessionID: sid, system: system.map((text) => ({type: 'text', text})), messages: [], model: undefined};
  await w.hooks.context(e);
  return e.system.map((p) => p.text);
};

test('H1: without OpenCode\'s copy a handoff over the limit goes in as its head and the note, never its tail', async () => {
  // The planted copies lie outside this project: only the installed one on PATH.
  const saved = process.env.PATH;
  process.env.PATH = installed;
  try {
    const dir = handoffProject(BIG_HANDOFF);
    const w = await world([], {launch: dir});
    const sys = await requestWith(w, 'h1', []);
    assert.equal(sys.length, 1);
    assert.ok(fold(sys[0]).startsWith(pluginCopy(dir, '# Handoff')));
    assert.ok(sys[0].includes('MARKER-HEAD') && !sys[0].includes('MARKER-TAIL'));
    assert.ok(sys[0].includes('over the 8192-byte session-start limit; only its first'));
    await w.stop();
  } finally {
    process.env.PATH = saved;
  }
});

test('H2: with OpenCode\'s whole copy over the limit only the note goes in, at each request, and no second copy', async () => {
  // The planted copies lie outside this project: only the installed one on PATH.
  const saved = process.env.PATH;
  process.env.PATH = installed;
  try {
    const dir = handoffProject(BIG_HANDOFF);
    const size = Buffer.byteLength(BIG_HANDOFF);
    const w = await world([], {launch: dir});
    for (const sid of ['h2', 'h2']) {
      const sys = await requestWith(w, sid, [openCodeCopy(dir, BIG_HANDOFF)]);
      assert.deepEqual(sys, [openCodeCopy(dir, BIG_HANDOFF), OVER_NOTE(size)]);
    }
    await w.stop();
  } finally {
    process.env.PATH = saved;
  }
});

test('H3: with OpenCode\'s copy within the limit nothing is added; without it the plugin adds the file whole', async () => {
  // The planted copies lie outside this project: only the installed one on PATH.
  const saved = process.env.PATH;
  process.env.PATH = installed;
  try {
    const small = '# Handoff\n\nMARKER-HEAD\n\nshort.\n';
    const dir = handoffProject(small);
    const w = await world([], {launch: dir});
    assert.deepEqual(await requestWith(w, 'h3', [openCodeCopy(dir, small)]), [openCodeCopy(dir, small)]);
    assert.deepEqual((await requestWith(w, 'h3', [])).map(fold), [pluginCopy(dir, small)]);
    await w.stop();
  } finally {
    process.env.PATH = saved;
  }
});

test('H4: a first paragraph past the limit: OpenCode\'s copy is recognised by the file\'s own start, and the fallback still cuts', async () => {
  // The external review's fixture: the cut falls right after the heading,
  // so the plugin's own copy starts with its note, never in OpenCode's.
  const saved = process.env.PATH;
  process.env.PATH = installed;
  try {
    const long = '# Handoff\n\n' + 'x'.repeat(9000);
    const dir = handoffProject(long);
    const w = await world([], {launch: dir});
    assert.deepEqual(await requestWith(w, 'h4', [openCodeCopy(dir, long)]), [openCodeCopy(dir, long), OVER_NOTE(Buffer.byteLength(long))]);
    const own = await requestWith(w, 'h4', []);
    assert.equal(own.length, 1);
    assert.ok(fold(own[0]).startsWith(pluginCopy(dir, '# Handoff\n\n[aimem: ')), 'the fallback is the cut head and its note');
    assert.ok(!own[0].includes('xxx'));
    await w.stop();
  } finally {
    process.env.PATH = saved;
  }
});

test('H5: a handoff that opens with a kilobyte of blanks is still found by its text, so a request without OpenCode\'s copy gets the plugin\'s', async () => {
  const saved = process.env.PATH;
  process.env.PATH = installed;
  try {
    const blank = ' '.repeat(1100) + '# Handoff\n\n' + 'y'.repeat(9000);
    const dir = handoffProject(blank);
    const w = await world([], {launch: dir});
    const sys = await requestWith(w, 'h5', []);
    assert.equal(sys.length, 1, 'one part: the plugin\'s copy');
    assert.ok(fold(sys[0]).startsWith(pluginCopy(dir, '')), 'the plugin\'s copy, not the note alone');
    await w.stop();
  } finally {
    process.env.PATH = saved;
  }
});

// The probe's table (external review 2, B2): file size by leading blanks
// by what the request carries gives what the hook adds. Expectations first.
// `none`: nothing; `note`: the limit note alone; `copy`: the plugin's copy
// (over the limit: the cut head and its note).
const LEAD = {none: '', some: ' '.repeat(1023), near: ' '.repeat(8100), all: ' '.repeat(8192)};
const PROBE_TABLE = {
  //              present  absent  unrelated
  'within/none': ['none', 'copy', 'copy'],
  'within/some': ['none', 'copy', 'copy'],
  'within/near': ['none', 'copy', 'copy'],
  'within/all': ['none', 'none', 'none'],
  // External review 3, B3: a literal U+FFFD in a file within the limit is
  // its text, matched as the base always did.
  'within/fffd': ['none', 'copy', 'copy'],
  'within/investigate': ['none', 'copy', 'copy'],
  'over/none': ['note', 'copy', 'copy'],
  'over/some': ['note', 'copy', 'copy'],
  'over/near': ['copy', 'copy', 'copy'],
  'over/all': ['copy', 'copy', 'copy'],
};
const UNRELATED = '# Project rules\nbe brief';
// Rows whose file is not a lead of blanks before HANDOFF_TEXT, and rows
// whose unrelated part shares more than a few characters with the file.
const BODY_OF = {'within/fffd': '\uFFFD', 'within/investigate': 'Investigate \uFFFD'};
const UNRELATED_OF = {'within/investigate': 'Investigate the build'};
const HANDOFF_TEXT = '# Handoff\nResume the migration.\n';

test('H6: the probe table, file size by leading blanks by what the request carries', async () => {
  const saved = process.env.PATH;
  process.env.PATH = installed;
  try {
    for (const [cell, row] of Object.entries(PROBE_TABLE)) {
      const [size, lead] = cell.split('/');
      let body = BODY_OF[cell] ?? (lead === 'all' && size === 'within' ? LEAD.all : LEAD[lead] + HANDOFF_TEXT);
      if (size === 'over') body += Array.from({length: 400}, (_, i) => `- item ${i}: an old line kept for the record\n`).join('');
      assert.equal(Buffer.byteLength(body) > 8192, size === 'over', `${cell}: the fixture's size`);
      const dir = handoffProject(body);
      const w = await world([], {launch: dir});
      for (const [i, carries] of ['present', 'absent', 'unrelated'].entries()) {
        const given = carries === 'present' ? [openCodeCopy(dir, body)] : carries === 'unrelated' ? [UNRELATED_OF[cell] ?? UNRELATED] : [];
        const sys = await requestWith(w, 'h6', given);
        const where = `${cell} / ${carries}`;
        const added = sys.slice(given.length);
        assert.deepEqual(sys.slice(0, given.length), given, `${where}: what the request carried is kept`);
        if (row[i] === 'none') assert.deepEqual(added, [], `${where}: nothing added`);
        if (row[i] === 'note') assert.deepEqual(added, [OVER_NOTE(Buffer.byteLength(body))], `${where}: the note alone`);
        if (row[i] === 'copy') {
          assert.equal(added.length, 1, `${where}: one part`);
          assert.ok(fold(added[0]).startsWith(pluginCopy(dir, '')), `${where}: the plugin's copy`);
          if (size === 'within') assert.equal(fold(added[0]), pluginCopy(dir, body), `${where}: the whole file, as the base delivered it`);
          assert.equal(added[0].includes('session-start limit; only its first'), size === 'over', `${where}: cut with the note only over the limit`);
        }
      }
      await w.stop();
    }
  } finally {
    process.env.PATH = saved;
  }
});

// failed shell call, then the next request: what the recall put in.
async function recalled(w, sid) {
  w.emit('session.tool.input.started', {sessionID: sid, id: 't1', name: 'shell'});
  w.emit('session.tool.failed', {sessionID: sid, id: 't1', error: {message: 'boom'}});
  await waitFor(() => calls().some((c) => c.args[0] === 'failure-recall'), 'the recall');
  return (await w.request(sid)).system.map((x) => x.text);
}

test('R1: a character split between two reads of the recall goes in whole', async () => {
  const text = 'aimem recall: café, naïve';
  const out = JSON.stringify({hookSpecificOutput: {hookEventName: 'PostToolUseFailure', additionalContext: text}});
  const at = Buffer.from(out).indexOf(Buffer.from('é')) + 1; // inside the two bytes of é
  const w = await world([], {recall: {out, split_at: at}});
  await w.prompt('r1');
  assert.ok((await recalled(w, 'r1')).includes(text), 'the recall whole');
  await w.stop();
});

test('R2: a recall past the bound is not used, and a delivery past it puts nothing in', async () => {
  const big = 'x'.repeat(70 * 1024);
  const out = JSON.stringify({hookSpecificOutput: {hookEventName: 'PostToolUseFailure', additionalContext: big}});
  const w = await world([{out: context(delivery(big))}], {recall: {out, split_at: 1000}});
  await w.prompt('r2');
  assert.deepEqual(w.synthetic, [], 'no part of the delivery');
  const texts = await recalled(w, 'r2');
  assert.ok(!texts.some((t) => t.includes('xxxx')), 'no part of the recall');
  await w.stop();
});

// The directories an aimem may run from in the current case: the install
// directory, and in P4 the target of the person's own link.
let allowedExe = new Set([realInstalled]);

test('P3: launched in a subdirectory, an entry inside the checkout is still skipped', async () => {
  const top = fs.mkdtempSync(path.join(tmp, 'checkout-'));
  const sub = path.join(top, 'sub');
  const topBin = path.join(top, 'bin');
  fs.mkdirSync(path.join(top, '.git'));
  fs.mkdirSync(sub);
  fs.mkdirSync(topBin);
  fs.copyFileSync(path.join(installed, 'aimem' + exe), path.join(topBin, 'aimem' + exe));
  fs.chmodSync(path.join(topBin, 'aimem' + exe), 0o755);
  const saved = process.env.PATH;
  process.env.PATH = [topBin, installed].join(path.delimiter);
  try {
    const w = await world([{out: context(delivery('one'))}], {launch: sub});
    await w.prompt('p3');
    assert.ok(calls().length >= 1, 'the installed aimem ran');
    assert.equal(w.synthetic.length, 1);
    await w.stop();
  } finally {
    process.env.PATH = saved;
  }
});

test('P4: a link the person made outside the checkout is followed where it leads', async () => {
  const linkBin = fs.mkdtempSync(path.join(tmp, 'linkbin-'));
  try {
    fs.symlinkSync(path.join(project, 'aimem' + exe), path.join(linkBin, 'aimem' + exe), 'file');
  } catch (err) {
    if (process.platform === 'win32' && err.code === 'EPERM') {
      console.log('note: P4 skipped: this Windows account may not create symlinks');
      return;
    }
    throw err;
  }
  allowedExe.add(fs.realpathSync(project));
  const saved = process.env.PATH;
  process.env.PATH = [linkBin, installed].join(path.delimiter);
  try {
    const w = await world([{out: context(delivery('one'))}]);
    await w.prompt('p4');
    const c = calls();
    assert.ok(c.length >= 1);
    assert.ok(c.every((x) => path.dirname(fs.realpathSync(x.exe)) === fs.realpathSync(project)), 'the link ran');
    assert.equal(w.synthetic.length, 1);
    await w.stop();
  } finally {
    process.env.PATH = saved;
  }
});

test('R3: a whole answer followed by padding past the bound in a later read is not used', async () => {
  const pad = ' '.repeat(70 * 1024);
  const answer = context(delivery('one'));
  const recallAnswer = JSON.stringify({hookSpecificOutput: {hookEventName: 'PostToolUseFailure', additionalContext: 'aimem recall: whole'}});
  const w = await world([{out: answer + pad, split_at: Buffer.byteLength(answer)}],
    {recall: {out: recallAnswer + pad, split_at: Buffer.byteLength(recallAnswer)}});
  await w.prompt('r3');
  assert.deepEqual(w.synthetic, [], 'no delivery from an answer past the bound');
  const texts = await recalled(w, 'r3');
  assert.ok(!texts.some((t) => t.includes('aimem recall: whole')), 'no recall from an answer past the bound');
  await w.stop();
});

test('X3: the 1.x submit passes the binary and the payload as arguments, never in the script', async () => {
  if (process.platform === 'win32') {
    console.log('note: X3 runs off Windows only: the 1.x Windows submit spawns the binary directly');
    return;
  }
  const odd = fs.mkdtempSync(path.join(tmp, 'in$tools-'));
  fs.copyFileSync(path.join(installed, 'aimem'), path.join(odd, 'aimem'));
  fs.chmodSync(path.join(odd, 'aimem'), 0o755);
  allowedExe.add(fs.realpathSync(odd));
  const saved = process.env.PATH;
  process.env.PATH = [odd, installed].join(path.delimiter);
  try {
    await world([]);
    const lines = [];
    const $ = (strings, ...values) => {
      lines.push({strings: [...strings], values});
      return {quiet: async () => {}};
    };
    const hooks = await plugin.server({directory: project, client: {}, $});
    await hooks.event({event: {type: 'session.compacted', properties: {sessionID: 'x3'}}});
    assert.equal(lines.length, 1, 'one submit');
    const {strings, values} = lines[0];
    assert.deepEqual(strings, ['bash -c ', ' ', ' ', ''], 'nothing spliced into the command');
    assert.equal(values[1], path.join(fs.realpathSync(odd), 'aimem'), 'the binary as $0');
    assert.ok(!values[0].includes(values[1]) && !values[0].includes(values[2]), 'the script holds no path');
    // The built line, run as Bun's $ runs it: one argument per value.
    execFileSync('bash', ['-c', values[0], values[1], values[2]], {env: {...process.env, PATH: saved}});
    await waitFor(() => calls().some((c) => c.args[0] === 'submit'), 'the submit through a path with $');
  } finally {
    process.env.PATH = saved;
  }
});

// The waiter (docs/MESSAGES.md, "The waiter in OpenCode"): the rows of the
// waiter task's table 2. The fake answers `aimem waiter --once` from the
// case's `waits` list; past its end a run holds until its stdin ends.
const WAKE_LINE = 'aimem: a message from another agent waits for this session.';
const waiterRuns = () => calls().filter((c) => c.args[0] === 'waiter');
const waiterEnded = () => calls().filter((c) => c.args[0] === 'waiter-stdin-ended');
const wakes = (w) => w.synthetic.filter((s) => s.text === WAKE_LINE);

test('waiter R3: armed at the first ask; waits wakes with the fixed line and resume, then it asks again', async () => {
  const w = await world([{out: ''}], {waits: [{out: 'waits\n'}]});
  await w.prompt('w1');
  await waitFor(() => waiterRuns().length === 2, 'the second request after the wake');
  const runs = waiterRuns();
  assert.deepEqual(runs[0].args, ['waiter', '--once']);
  assert.deepEqual(JSON.parse(runs[0].stdin), {session_id: 'w1', cwd: project});
  assert.equal(runs[0].claude_project_dir, '', 'CLAUDE_PROJECT_DIR is not passed on');
  assert.deepEqual(wakes(w), [{sessionID: 'w1', text: WAKE_LINE, resume: true}]);
  assert.equal(w.prompts.length, 0, 'the wake is never a prompt');
  await w.stop();
  await waitFor(() => waiterEnded().length === 1, 'the held request ended with its stdin');
});

test('waiter: one waiter per session, whatever the number of asks', async () => {
  const w = await world([{out: ''}, {out: ''}, {out: context(delivery('d'))}, {out: ''}]);
  await w.prompt('w2');
  await w.request('w2');
  await w.prompt('w2');
  await w.request('w2');
  await waitFor(() => waiterRuns().length >= 1, 'the waiter');
  await new Promise((r) => setTimeout(r, 300));
  assert.equal(waiterRuns().length, 1);
  await w.prompt('w2b'); // another session has its own
  await waitFor(() => waiterRuns().length === 2, 'the second session\'s waiter');
  assert.deepEqual(waiterRuns().map((c) => JSON.parse(c.stdin).session_id), ['w2', 'w2b']);
  await w.stop();
  await waitFor(() => waiterEnded().length === 2, 'both ended at teardown');
});

// A line says that the session does not act as one of its names. It may hold
// the other one, a hub name beside a local name that another session holds,
// so a prompt asks once; the requests of its turn do not.
test('waiter: a prompt that got a line arms, and the requests after it do not; a hub message wakes that session', async () => {
  const held = 'aimem: this session gets no messages from other agents: the name local:b is held by another session.';
  const errors = [];
  const saved = console.error;
  console.error = (...a) => errors.push(a.join(' '));
  try {
    const w = await world([{out: context(held)}, {out: context(notHolderLine)}, {out: context(notHolderLine)}, {out: context(held)}],
      {waits: [{out: 'refused\n'}, {out: 'waits\n'}]});
    await w.prompt('w3'); // neither name is the session's: refused
    await waitFor(() => waiterRuns().length === 1, 'the request after a line at a prompt');
    await new Promise((r) => setTimeout(r, 300));
    await w.request('w3');
    await w.request('w3');
    await new Promise((r) => setTimeout(r, 300));
    assert.equal(waiterRuns().length, 1, 'one short run for one prompt');
    assert.equal(wakes(w).length, 0);
    await w.prompt('w3'); // the hub name is the session's now, the local one is not
    await waitFor(() => wakes(w).length === 1, 'the wake for the hub name');
    await w.stop();
  } finally {
    console.error = saved;
  }
  assert.deepEqual(errors, [], 'a refused run logs nothing');
});

test('waiter: refused ends it; the next ask answered as the name arms it again (disable and enable, a take-over that came back)', async () => {
  const w = await world([{out: ''}, {out: ''}], {waits: [{out: 'refused\n'}]});
  await w.prompt('w4');
  await waitFor(() => waiterRuns().length === 1, 'the first request');
  await new Promise((r) => setTimeout(r, 300));
  assert.equal(waiterRuns().length, 1, 'refused: no second request by itself');
  await w.request('w4'); // an ordinary ask, answered as the name
  await waitFor(() => waiterRuns().length === 2, 'armed again');
  await w.stop();
});

test('waiter: a wake call that throws ends it; the next ask arms it again', async () => {
  const w = await world([{out: ''}, {out: ''}], {waits: [{out: 'waits\n'}], reject: true});
  await w.prompt('w5');
  await waitFor(() => wakes(w).length === 1, 'the wake call');
  await new Promise((r) => setTimeout(r, 300));
  assert.equal(waiterRuns().length, 1, 'no request after the failed call');
  await w.request('w5');
  await waitFor(() => waiterRuns().length === 2, 'armed again');
  await w.stop();
});

test('waiter: unsupported, or an aimem without the mode, ends it for the instance', async () => {
  for (const [i, answer] of [{out: 'unsupported\n'}, {out: 'waiter takes no arguments\n', exit: 1}].entries()) {
    const sid = `w6${i}`;
    const w = await world([{out: ''}, {out: ''}, {out: ''}], {waits: [answer]});
    await w.prompt(sid);
    await waitFor(() => waiterRuns().length === 1, 'the request');
    await new Promise((r) => setTimeout(r, 200));
    await w.request(sid);
    await w.prompt(`${sid}b`);
    await new Promise((r) => setTimeout(r, 300));
    assert.equal(waiterRuns().length, 1, `${JSON.stringify(answer)}: no request after it`);
    await w.stop();
  }
});

// An upgrade replaces the executable; on Windows the old one is moved aside
// before the new one is copied in, so for a moment there is none. The
// waiter asks again after the pause and wakes the same session, with no
// new prompt.
test('waiter: no aimem for a moment (an upgrade) is asked again after the pause, not the end', async () => {
  const bin = path.join(installed, 'aimem' + exe);
  const parked = bin + '.old';
  // Only the harness's own directories: with the fake moved aside, an aimem
  // elsewhere on the machine's PATH must not be found and run instead.
  const saved = process.env.PATH;
  process.env.PATH = pathWith(installed);
  try {
    const w = await world([{out: ''}], {waits: [{out: 'none\n'}, {out: 'waits\n'}]});
    await w.prompt('w11');
    await waitFor(() => waiterRuns().length === 1, 'the first request');
    fs.renameSync(bin, parked); // the quick none's pause of 2 s ends with no aimem in place
    try {
      await new Promise((r) => setTimeout(r, 3000));
    } finally {
      fs.renameSync(parked, bin);
    }
    assert.equal(waiterRuns().length, 1, 'nothing ran while the executable was missing');
    await waitFor(() => wakes(w).length === 1, 'the wake after the executable came back', 10000);
    assert.equal(w.prompts.length, 0, 'no prompt was needed');
    await w.stop();
  } finally {
    process.env.PATH = saved;
  }
});

test('waiter: a quick none, and a run without a word, are asked again only after a backoff', async () => {
  const w = await world([{out: ''}], {waits: [{out: 'none\n'}, {out: ''}, {out: 'none\n'}]});
  await w.prompt('w7');
  await waitFor(() => waiterRuns().length === 1, 'the first request');
  await new Promise((r) => setTimeout(r, 1500));
  assert.equal(waiterRuns().length, 1, 'no second request within the first backoff of 2 s');
  await waitFor(() => waiterRuns().length === 2, 'the second request after 2 s', 4000);
  await waitFor(() => waiterRuns().length === 3, 'the third after 4 s', 6000);
  assert.equal(wakes(w).length, 0);
  await w.stop();
});

test('waiter R7: teardown (a reload, the host\'s end) ends the open request; the new instance arms only at an ask', async () => {
  const w = await world([{out: ''}]);
  await w.prompt('w8');
  await waitFor(() => waiterRuns().length === 1, 'the request');
  w.abort();
  await waitFor(() => waiterEnded().length === 1, 'the request ended with its stdin');
  await new Promise((r) => setTimeout(r, 300));
  assert.equal(waiterRuns().length, 1, 'no request after the teardown');
  const v = await world([{out: ''}]);
  await new Promise((r) => setTimeout(r, 300));
  assert.equal(waiterRuns().length, 0, 'the new instance waits for an ask');
  await v.prompt('w8');
  await waitFor(() => waiterRuns().length === 1, 'armed at the ask');
  await v.stop();
});

test('waiter: two wakes queued before either is delivered are both the plugin\'s, never the person\'s request', async () => {
  const w = await world([{out: ''}], {waits: [{out: 'waits\n'}, {out: 'waits\n'}]});
  await w.prompt('w9');
  await waitFor(() => wakes(w).length === 2, 'two wakes');
  for (const id of ['x1', 'x2']) w.emit('session.inbox.enqueued', {sessionID: 'w9', inboxID: id, item: {type: 'user', payload: {text: WAKE_LINE}}});
  for (const id of ['x1', 'x2']) w.emit('session.inbox.delivered', {sessionID: 'w9', inboxID: id});
  w.emit('session.text.ended', {sessionID: 'w9', text: 'read the mail', assistantMessageID: 'a9'});
  w.emit('session.execution.succeeded', {sessionID: 'w9'});
  await waitFor(() => calls().some((c) => c.args[0] === 'submit'), 'the journal submit');
  const payload = JSON.parse(calls().find((c) => c.args[0] === 'submit').stdin);
  assert.equal(payload.event.user_request, '', 'the line is not the person\'s request');
  await w.stop();
});

// What each request of the waiter says of the session's turn. The person's
// prompt comes first; then step n runs just before request n reads the
// session, and sets what OpenCode gives as its idle time from there on. A
// step may make the asks of a turn, move the monotonic clock (`mono`) and
// the machine's clock (`wall`), which stand still otherwise, so no row
// depends on the machine's speed. `atWake` runs as the plugin reads the
// session for its own wake, and `inWake` during the wake call. `said` is
// the turn of each request in order.
const FAILS = Symbol('the read of the session fails');
const turnRow = async ({steps, waits, said, woken = 1, promptHook = true, firstAsk = promptHook ? 'prompt' : 'request', atWake, inWake, ...rest}) => {
  const real = {date: Date.now, mono: performance.now};
  let wall = 5_000_000, mono = 1_000, idle = 'first' in rest ? rest.first : 1_000, ran = 0, wakeRead = 0, busy = false, owned = false, held;
  Date.now = () => wall;
  performance.now = () => mono;
  let w;
  const api = {
    mono: (ms) => { mono = 1_000 + ms; },
    wall: (ms) => { wall = 5_000_000 + ms; },
    set: (v) => { idle = v; },
    // hold keeps the reads made from here on without an answer until the
    // function it returns is called; they then give the value of that time.
    hold: () => { let go; held = new Promise((r) => { go = r; }); return () => { held = undefined; go(); }; },
    emit: (type) => w.emit(type, {sessionID: 'wt'}),
    prompt: () => w.prompt('wt'),
    ask: () => w.request('wt'),
  };
  const run = async (f) => {
    busy = true;
    try { await f?.(api); } finally { busy = false; }
  };
  try {
    w = await world([], {
      promptHook,
      waits,
      onSynthetic: (a) => (a.resume && inWake ? run(inWake) : undefined),
      idle: async () => {
        if (!owned) { owned = true; return idle === FAILS ? undefined : idle; } // whose session it is
        const n = waiterRuns().length;
        if (!busy && delivers().some((c) => c.input.hook_event_name !== 'Stop')) {
          if (n > 0 && waits[n - 1]?.out === 'waits\n' && wakeRead < n) {
            wakeRead = n;
            await run(atWake);
          } else if (ran === n) {
            ran++;
            await run(steps[n]);
          }
        }
        await held;
        if (idle === FAILS) throw new Error('no session');
        return idle;
      },
    });
    await w[firstAsk]('wt');
    await waitFor(() => waiterRuns().length === said.length, 'the last request', 20_000);
    assert.deepEqual(waiterRuns().map((c) => JSON.parse(c.stdin).turn), said);
    assert.equal(wakes(w).length, woken);
  } finally {
    await w?.stop();
    Date.now = real.date;
    performance.now = real.mono;
  }
};
const none = {out: 'none\n'};
const waitsNow = {out: 'waits\n'};
const HOUR = 3_600_000;
const ended = (v) => ({set}) => set(v); // the turn ends: another idle time
const stays = () => {};

test('turn: a prompt or context ask says running without a limit of time, and idle once the turn ended', async () => {
  await turnRow({
    steps: [stays, ({mono}) => mono(10 * HOUR), async ({ask}) => { await ask(); }, ended(2_000)],
    waits: [none, none, none],
    said: ['running', 'running', 'running', 'idle'],
    woken: 0,
  });
});

test('turn: the ask at the end of a turn begins no turn', () => turnRow({
  steps: [stays, async ({set, emit}) => {
    const ends = () => delivers().filter((c) => c.input.hook_event_name === 'Stop').length;
    set(2_000);
    emit('session.execution.succeeded');
    await waitFor(() => ends() === 1, 'the ask at the end');
    await new Promise((r) => setTimeout(r, 50));
  }],
  waits: [none],
  said: ['running', 'idle'],
  woken: 0,
}));

test('turn: until the woken turn asks, the next request says running; after its ask, without a limit of time, until it ends', () => turnRow({
  steps: [
    ended(2_000),
    stays,
    async ({ask, mono}) => { mono(1_000); await ask(); mono(HOUR); },
    ended(3_000),
  ],
  waits: [waitsNow, none, none],
  said: ['idle', 'running', 'running', 'idle'],
}));

test('turn: a wake that started no turn says running for 30 seconds, then idle; each wake begins its own 30 seconds', () => turnRow({
  steps: [
    ended(2_000),
    ({mono}) => mono(29_999),
    ({mono}) => mono(30_000), // answered by a second wake, at this time
    ({mono}) => mono(59_999),
    ({mono}) => mono(60_000),
  ],
  waits: [waitsNow, none, waitsNow, none],
  said: ['idle', 'running', 'idle', 'running', 'idle'],
  woken: 2,
}));

test('turn: a second wake after another turn ended goes by the idle time read before it', () => turnRow({
  steps: [ended(2_000), ended(3_000), stays, ended(4_000)],
  waits: [waitsNow, waitsNow, none],
  said: ['idle', 'idle', 'running', 'idle'],
  woken: 2,
}));

test('turn: the 30 seconds count from just before the wake call: neither the read before it nor the call itself moves them', () => turnRow({
  steps: [ended(2_000), ({mono}) => mono(30_009), ({mono}) => mono(30_010)],
  atWake: ({mono}) => mono(10), // the read takes 10 ms
  inWake: ({mono}) => mono(5_000), // the call returns at 5 seconds
  waits: [waitsNow, none],
  said: ['idle', 'running', 'idle'],
}));

test('turn: a woken turn that failed before its first ask, or after it, says idle at the next request', async () => {
  await turnRow({steps: [ended(2_000), stays, ended(3_000)], waits: [waitsNow, none], said: ['idle', 'running', 'idle']});
  await turnRow({
    steps: [ended(2_000), async ({ask}) => { await ask(); }, ended(3_000)],
    waits: [waitsNow, none],
    said: ['idle', 'running', 'idle'],
  });
});

// The idle time that OpenCode writes after its clock was set back is
// earlier than the one before.
for (const [name, back] of [['an hour', HOUR], ['5 seconds', 5_000]]) {
  test(`turn: the clock set back by ${name}, before the woken turn's ask and after it, changes nothing`, async () => {
    await turnRow({
      first: 5_000_000 - 2,
      steps: [
        ended(5_000_000 - 1),
        ({wall}) => wall(-back),
        async ({ask}) => { await ask(); },
        ended(5_000_000 - back + 1_000),
        ({wall}) => wall(HOUR), // it has caught up
      ],
      waits: [waitsNow, none, none, none],
      said: ['idle', 'running', 'running', 'idle', 'idle'],
    });
    await turnRow({
      first: 5_000_000 - 2,
      steps: [
        ended(5_000_000 - 1),
        async ({ask, wall}) => { await ask(); wall(-back); },
        ended(5_000_000 - back + 1_000),
        ({wall}) => wall(HOUR),
      ],
      waits: [waitsNow, none, none],
      said: ['idle', 'running', 'idle', 'idle'],
    });
    await turnRow({ // no turn started: the 30 seconds are not lengthened
      steps: [ended(2_000), ({wall, mono}) => { wall(-back); mono(29_999); }, ({mono}) => mono(30_000)],
      waits: [waitsNow, none],
      said: ['idle', 'running', 'idle'],
    });
  });
}

test('turn: the clock set forward does not shorten the 30 seconds', () => turnRow({
  steps: [ended(2_000), ({wall, mono}) => { wall(HOUR); mono(29_999); }, ({mono}) => mono(30_000)],
  waits: [waitsNow, none],
  said: ['idle', 'running', 'idle'],
}));

test('turn: without the prompt hook a woken turn that asked says running until it ends', () => turnRow({
  steps: [ended(2_000), async ({ask, mono}) => { await ask(); mono(50_000); }, ended(3_000)],
  waits: [waitsNow, none],
  said: ['idle', 'running', 'idle'],
  promptHook: false,
}));

test('turn: a read of the session that fails or gives no number, at an ask or at a request, says nothing', async () => {
  for (const bad of [FAILS, undefined, null, '1000', NaN]) {
    await turnRow({first: bad, steps: [ended(1_000), ended(bad)], waits: [none], said: [undefined, undefined], woken: 0});
    await turnRow({steps: [ended(bad), ended(1_000), ended(2_000)], waits: [none, none], said: [undefined, 'running', 'idle'], woken: 0});
  }
  await turnRow({ // at a later ask of a turn that an earlier ask knew
    steps: [stays, async ({ask, set}) => { set(FAILS); await ask(); set(1_000); }],
    waits: [none],
    said: ['running', undefined],
    woken: 0,
  });
  await turnRow({ // at a request while the ask's record and the wake's both stand
    steps: [ended(2_000), async ({ask, set}) => { await ask(); set(FAILS); }, ended(2_000)],
    waits: [waitsNow, none],
    said: ['idle', undefined, 'running'],
  });
});

// The ask's record and the wake's have one writer each: what one of them
// reads, or fails to read, changes nothing in the other.
test('turn: the read before the wake call fails and the woken turn asks before the call returns: running, without a limit of time, until it ends', async () => {
  await turnRow({
    steps: [ended(2_000), ({mono}) => mono(HOUR), ended(3_000)],
    atWake: ({set}) => set(FAILS),
    inWake: async ({ask, set}) => { set(2_000); await ask(); },
    waits: [waitsNow, none],
    said: ['idle', 'running', 'idle'],
  });
});

test('turn: the read before the wake call fails: the ask\'s record alone answers', async () => {
  await turnRow({ // of a turn that ended: idle, then the woken turn's own ask
    steps: [ended(2_000), ended(2_000), async ({ask}) => { await ask(); }],
    atWake: ({set}) => set(FAILS),
    waits: [waitsNow, none],
    said: ['idle', 'idle', 'running'],
  });
  await turnRow({ // of the turn that still runs, which the line joined
    steps: [ended(2_000), ({set, mono}) => { set(2_000); mono(HOUR); }, ended(3_000)],
    atWake: async ({prompt, set}) => { await prompt(); set(FAILS); },
    waits: [waitsNow, none],
    said: ['idle', 'running', 'idle'],
  });
  await turnRow({ // no ask's record stands: nothing is known
    first: FAILS,
    steps: [stays, ended(2_000)],
    waits: [waitsNow],
    said: [undefined, undefined],
  });
});

test('turn: the woken turn\'s ask cannot read the session: the wake\'s record alone answers, for its 30 seconds', async () => {
  const asks = async ({ask, set, mono}) => { set(FAILS); await ask(); set(2_000); mono(29_999); };
  await turnRow({
    steps: [ended(2_000), asks, ({mono}) => mono(30_000)],
    waits: [waitsNow, none],
    said: ['idle', 'running', 'idle'],
  });
  await turnRow({steps: [ended(2_000), asks, ended(3_000)], waits: [waitsNow, none], said: ['idle', 'running', 'idle']});
});

test('turn: a woken turn\'s ask leaves the wake\'s record, and a later wake leaves the ask\'s', async () => {
  await turnRow({ // the ask, then a failed ask of the same turn: the wake's record still stands
    steps: [ended(2_000), async ({ask, set, mono}) => { await ask(); set(FAILS); await ask(); set(2_000); mono(29_999); }, ({mono}) => mono(30_000)],
    waits: [waitsNow, none],
    said: ['idle', 'running', 'idle'],
  });
  let wakeReads = 0;
  await turnRow({ // a second wake, whose read fails, joins the turn that the ask knows, and its 30 seconds pass
    steps: [ended(2_000), async ({ask}) => { await ask(); }, ({set, mono}) => { set(2_000); mono(HOUR); }, ended(3_000)],
    atWake: ({set}) => { if (++wakeReads === 2) set(FAILS); },
    waits: [waitsNow, waitsNow, none],
    said: ['idle', 'running', 'running', 'idle'],
    woken: 2,
  });
});

// The event comes with the idle time unchanged, so only the removal of the
// records can change the word.
for (const type of ['session.execution.failed', 'session.execution.interrupted']) {
  test(`turn: ${type} removes the ask's record and the wake's`, async () => {
    const event = async ({emit}) => { emit(type); await new Promise((r) => setTimeout(r, 200)); };
    await turnRow({steps: [stays, event], waits: [none], said: ['running', undefined], woken: 0});
    await turnRow({steps: [ended(2_000), event], waits: [waitsNow], said: ['idle', undefined]});
    await turnRow({
      steps: [ended(2_000), async (api) => { await api.ask(); await event(api); }],
      waits: [waitsNow],
      said: ['idle', undefined],
    });
  });
}

// Known: with no fault, a message for the other name can then spend a wake
// in the running turn.
test('turn: a turn that ends inside the wake call: the turn that the line starts says idle until its first ask', () => turnRow({
  steps: [ended(2_000), stays, async ({ask}) => { await ask(); }, ended(4_000)],
  atWake: async ({prompt}) => { await prompt(); },
  inWake: ({set}) => set(3_000),
  waits: [waitsNow, none, none],
  said: ['idle', 'idle', 'running', 'idle'],
}));

test('turn: a woken turn that ended before the wake call returned says idle', () => turnRow({
  steps: [ended(2_000)],
  inWake: ({set}) => set(3_000),
  waits: [waitsNow],
  said: ['idle', 'idle'],
}));

test('turn: a woken turn that asked, or was interrupted, before the wake call returned keeps what is known of it', async () => {
  await turnRow({
    steps: [ended(2_000), ({mono}) => mono(HOUR), ended(3_000)],
    inWake: ({ask}) => ask(),
    waits: [waitsNow, none],
    said: ['idle', 'running', 'idle'],
  });
  await turnRow({
    steps: [ended(2_000)],
    inWake: async ({ask, set, emit}) => {
      await ask();
      set(3_000);
      emit('session.execution.interrupted');
      await new Promise((r) => setTimeout(r, 200));
    },
    waits: [waitsNow],
    said: ['idle', 'idle'],
  });
});

test('turn: an interruption handled only after the next turn\'s first ask says nothing until that turn\'s next ask', () => turnRow({
  steps: [ended(2_000), async ({ask, emit}) => {
    await ask();
    emit('session.execution.interrupted'); // of the turn before
    await new Promise((r) => setTimeout(r, 200));
  }, async ({ask}) => { await ask(); }, ended(3_000)],
  waits: [waitsNow, none, none],
  said: ['idle', undefined, 'running', 'idle'],
}));

// Known, with no fault, as the row before and "a turn that ends inside the
// wake call": the event removes the record of the newer wake.
test('turn: an interruption handled only after a later wake returned says nothing until the woken turn\'s first ask', () => turnRow({
  steps: [ended(2_000), async ({emit}) => {
    emit('session.execution.interrupted'); // of the turn that ended at 2_000
    await new Promise((r) => setTimeout(r, 200));
  }, async ({ask}) => { await ask(); }, ended(3_000)],
  waits: [waitsNow, none, none],
  said: ['idle', undefined, 'running', 'idle'],
}));

test('turn: a wake whose line joins the person\'s running turn puts no limit of time on it', () => turnRow({
  steps: [ended(2_000), ({mono}) => mono(HOUR), ended(3_000)],
  atWake: async ({prompt}) => { await prompt(); },
  waits: [waitsNow, none],
  said: ['idle', 'running', 'idle'],
}));

// The interrupted turn's end can fall between the ask and its read of the
// session, so the value remembered would be that end itself.
for (const type of ['session.execution.failed', 'session.execution.interrupted']) {
  test(`turn: ${type} while the ask runs leaves no session running`, () => turnRow({
    steps: [ended(2_000), async ({ask, set, emit}) => {
      set(3_000); // the end, before the ask's read
      await ask();
      emit(type);
      await new Promise((r) => setTimeout(r, 200));
    }],
    waits: [waitsNow],
    said: ['idle', undefined],
  }));
}

test('turn: a read answered only after the ask is not taken: it may be the end of that turn', () => turnRow({
  steps: [ended(2_000), async ({ask, set, hold}) => {
    const go = hold();
    await ask();
    set(3_000);
    go();
    await new Promise((r) => setTimeout(r, 50));
  }],
  waits: [waitsNow],
  said: ['idle', 'idle'],
}));

test('turn: a read answered after the turn was interrupted is not taken, while the ask still runs', () => turnRow({
  steps: [ended(2_000), async ({ask, set, hold, emit}) => {
    const go = hold();
    const asked = ask();
    emit('session.execution.interrupted');
    await new Promise((r) => setTimeout(r, 0));
    set(3_000);
    go();
    await asked;
  }],
  waits: [waitsNow],
  said: ['idle', undefined],
}));

test('turn: the first ask of a plugin loaded in the middle of a turn says running until that turn ends', () => turnRow({
  firstAsk: 'request',
  steps: [stays, ended(2_000)],
  waits: [none],
  said: ['running', 'idle'],
  woken: 0,
}));

// A known limit: after a clock set back a turn can end in the very
// millisecond in which the one before it ended. The session then reads
// running without a turn.
test('turn: two turns with one idle time read as one until the next turn ends or fails', async () => {
  await turnRow({
    steps: [ended(1_000), async ({prompt, set}) => { await prompt(); set(2_000); }],
    waits: [none],
    said: ['running', 'idle'],
    woken: 0,
  });
  await turnRow({
    steps: [ended(1_000), async ({emit}) => {
      emit('session.execution.failed');
      await new Promise((r) => setTimeout(r, 200));
    }],
    waits: [none],
    said: ['running', undefined],
    woken: 0,
  });
});

// The order in a woken turn as it is (the lab, OpenCode 2.4.2): a wake
// fires no prompt hook, so the context hook is the first ask, and its
// delivery goes in as an item without a turn, for the step after. Nothing
// goes into the request itself. A change of this order is a decision of
// the owner (section 6a's threat model), not an accident of a refactor.
test('waiter: in a woken turn the delivery goes in as an item, never into the request\'s system parts', async () => {
  const w = await world([{out: ''}, {out: context(delivery('mail'))}], {waits: [{out: 'waits\n'}]});
  await w.prompt('w10');
  await waitFor(() => wakes(w).length === 1, 'the wake');
  const e = await w.request('w10'); // the woken turn's first model request
  assert.deepEqual(w.synthetic, [
    {sessionID: 'w10', text: WAKE_LINE, resume: true},
    {sessionID: 'w10', text: delivery('mail'), resume: false},
  ], 'the wake, then the delivery as an item');
  assert.ok(!e.system.some((p) => p.text.includes('mail')), 'nothing of the delivery in the request');
  assert.equal(w.prompts.length, 0, 'no prompt');
  await w.stop();
});

let failed = 0;
for (const [name, fn] of tests) {
  unhandled.length = 0;
  allowedExe = new Set([realInstalled]);
  try {
    await fn();
    // Checked for every case: a rejection nobody handled, and a run of a
    // planted aimem, fail the case they happen in.
    await new Promise((r) => setTimeout(r, 50));
    assert.deepEqual(unhandled, [], 'no unhandled rejection');
    for (const c of calls()) {
      assert.ok(allowedExe.has(path.dirname(fs.realpathSync(c.exe))), `the installed aimem ran, not ${c.exe}`);
    }
    console.log(`ok   ${name}`);
  } catch (err) {
    failed++;
    console.log(`FAIL ${name}\n${err?.stack ?? err}`);
  }
}
// The plugin's journal submits are detached spawns of the fake, which may
// still hold a file here on Windows: the cleanup never fails the run.
process.chdir(repo);
try {
  fs.rmSync(tmp, {recursive: true, force: true, maxRetries: 10, retryDelay: 200});
} catch (err) {
  console.log(`note: ${tmp} was not removed: ${err.code ?? err}`);
}
if (failed) process.exit(1);
console.log(`${tests.length} passed`);
