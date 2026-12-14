#!/usr/bin/env node
// End-to-end check of the OpenCode plugin (.opencode/plugin/aimem.ts)
// against a real OpenCode executable, 1.x or 2.x.
//
// Usage: node scripts/opencode-plugin-e2e/run.cjs /path/to/opencode [scenario...]
// Scenarios: text tool fail subdir subknob wtknob on both generations; warn
// compact queued second on 2.x only (default: all that apply to the detected
// generation). Linux/macOS only: the fake `aimem` that records submits is
// a shell script, put first on PATH.
//
// Each scenario runs in a disposable project and HOME, against a local
// scripted OpenAI-compatible provider (no paid model, no network): most
// run `opencode run` once; `queued` and `second` drive a 2.x
// `opencode serve` over its /api routes, so several turns reach one
// plugin process. The project carries the plugin, and a fake `aimem`
// first on PATH appends every `aimem submit` payload to a log; the scenario
// then asserts on process health, those payloads and what reached the
// model.
'use strict';
const assert = require('node:assert/strict');
const cp = require('node:child_process');
const crypto = require('node:crypto');
const fs = require('node:fs');
const http = require('node:http');
const os = require('node:os');
const path = require('node:path');

const repo = path.resolve(__dirname, '..', '..');
const exe = process.argv[2];
if (!exe || !fs.existsSync(exe)) {
  console.error('usage: node scripts/opencode-plugin-e2e/run.cjs /path/to/opencode [scenario...]');
  process.exit(2);
}
if (process.platform === 'win32') {
  console.error('the fake aimem is a shell script; run this on Linux or macOS');
  process.exit(2);
}
const version = cp.execFileSync(exe, ['--version'], { encoding: 'utf8', env: { ...process.env, HOME: os.tmpdir() } }).trim().replace(/^opencode\s+/i, '');
const major = Number((version.match(/(\d+)\.\d+/) || [])[1]);
// OpenCode resolves opencode.json's `instructions` itself from 2.0.30 on
// (its config/plugin/instruction.ts), and puts the handoff in whole; the
// plugin then adds only the limit note. The runner may tell versions
// apart; the plugin decides from what the request carries.
const [vMaj, vMin, vPatch] = (version.match(/(\d+)\.(\d+)\.(\d+)/) || []).slice(1).map(Number);
const loadsInstructions = vMaj > 2 || (vMaj === 2 && (vMin > 0 || vPatch >= 30));
const v2 = major >= 2;

// Scenarios. `v2only` marks behavior that exists only on OpenCode 2 (the
// model-facing context warning) or whose trigger point differs by
// generation (auto-compaction thresholds).
const scenarios = {
  text: { mode: 'text' },
  tool: { mode: 'tool' },
  // A failed turn may end `opencode run` with 0 or 1 depending on the
  // release; either is a normal exit (a timeout or signal is not).
  fail: { mode: 'fail', failExit: [0, 1] },
  // subdir: OpenCode started in a subdirectory still gets the handoff that
  // the project root's opencode.json wires (1.x resolves `instructions`
  // upward; the 2.x plugin walks up to the project root).
  subdir: { mode: 'text', subdir: true },
  warn: { mode: 'tool', limit: 100000, first: 60000, env: { AIMEM_CTX_WARN_FRACTION: '0.5' }, v2only: true },
  // subknob / wtknob: a context knob set only in the project root's
  // .aimem.json takes effect for a session started in a subdirectory, or in
  // a linked worktree of the checkout (which has no copy of the file). The
  // default warn fraction (0.8) would stay silent at 60%.
  subknob: { mode: 'tool', limit: 100000, first: 60000, subdir: true, aimemJson: { ctx_warn_fraction: 0.5 } },
  wtknob: { mode: 'tool', limit: 100000, first: 60000, worktree: true, aimemJson: { ctx_warn_fraction: 0.5 } },
  compact: { mode: 'tool', limit: 100000, first: 90000, v2only: true },
  // Long-lived server scenarios (2.x `opencode serve`, driven over its
  // HTTP API): several turns in one plugin process.
  // queued: B is queued behind a slow A and cancelled before delivery; A
  // must keep its own request and B must not be journaled.
  queued: { mode: 'text', delayFirstMs: 6000, serve: 'queued', v2only: true },
  // second: turn 1 succeeds, turn 2 fails; the failure must be journaled
  // under its own turn, not dropped as a repeat of turn 1.
  second: { mode: 'text', failFrom: 2, serve: 'second', v2only: true },
  // big: a handoff over the 8 KiB session-start limit. Before 2.0.30 the
  // plugin puts it in as its head and the limit note, never whole; from
  // 2.0.30 OpenCode puts it in whole through opencode.json `instructions`
  // and the plugin adds the note alone. 2.x only: 1.x loads it whole and the
  // 1.x plugin adds nothing.
  big: { mode: 'text', handoff: bigHandoff(), v2only: true },
  // recall / norecall: a shell call fails with an SSH error; the plugin runs
  // `aimem failure-recall`, the real binary named by AIMEM_E2E_AIMEM,
  // against a fake store. A matching memory reaches the model; an
  // unrelated one does not.
  recall: { mode: 'shellfail', realAimem: true, memories: [{ id: 'm-pin', kind: 'solution',
    text: 'ssh push refused: agent refused operation at the hardware key PIN prompt; pass -o PKCS11Provider=none so publickey works.' }] },
  norecall: { mode: 'shellfail', realAimem: true, memories: [{ id: 'm-other', kind: 'fact',
    text: 'The release workflow builds from tags reachable from master.' }] },
};

// The failing shell command of `shellfail`.
const SHELL_FAILURE = "echo 'sign_and_send_pubkey: signing failed for ECDSA-SK from agent: agent refused operation' >&2; " +
  "echo 'git@github.com: Permission denied (publickey).' >&2; exit 128";

// fakeStore serves aimem's recall route on a Unix socket, with the same
// canned memories for every scope, for the real `aimem failure-recall`.
function fakeStore(memories) {
  const dir = fs.mkdtempSync('/tmp/afs-');
  const sock = path.join(dir, 's');
  const server = http.createServer((req, res) => {
    res.writeHead(200, { 'content-type': 'application/json' });
    res.end(JSON.stringify({ memories: req.url.includes('/memories/recall') ? memories : [] }));
  });
  return new Promise(resolve => server.listen(sock, () => resolve({
    sock, close: () => { server.close(); fs.rmSync(dir, { recursive: true, force: true }); },
  })));
}

// bigHandoff is a handoff of about 20 KB: a head the model must get, then
// history it must not.
function bigHandoff() {
  let s = '# Handoff\n\nMARKER-HANDOFF\n\n## History\n\n';
  for (let i = 0; i < 400; i++) s += `- item ${i}: an old delivery line kept for the record\n`;
  return s + '\nMARKER-TAIL\n';
}

// A scripted provider: `text` answers, `tool` calls glob once then
// answers, `fail` rejects agent requests. `failFrom` rejects agent
// requests from that one on (1-based); `delayFirstMs` holds the first
// agent answer back. Compaction requests get a summary in OpenCode 2's
// required template.
function provider(mode, firstTokens, opts = {}) {
  const requests = [];
  let primary = 0;
  const server = http.createServer((req, res) => {
    let raw = '';
    req.on('data', c => { raw += c; });
    req.on('end', () => {
      if (req.method === 'GET') {
        res.writeHead(200, { 'content-type': 'application/json' });
        res.end(JSON.stringify({ object: 'list', data: [{ id: 'mock', object: 'model' }] }));
        return;
      }
      const body = JSON.parse(raw || '{}');
      const text = JSON.stringify(body);
      const messages = body.messages || [];
      const compaction = text.includes('You MUST use this format');
      const isPrimary = Array.isArray(body.tools) && body.tools.length > 0 && !compaction;
      if (isPrimary) primary += 1;
      const index = isPrimary ? primary : 0;
      requests.push({
        compaction, primary: isPrimary,
        handoff: text.includes('MARKER-HANDOFF'),
        handoffNote: text.includes('AIMEM HANDOFF'),
        handoffTail: text.includes('MARKER-TAIL'),
        recall: text.includes('aimem recall for this failure'),
        recallHit: text.includes('(memory m-pin)'),
        handoffLimit: text.includes('over the 8192-byte session-start limit') && text.includes('aimem handoff compact'),
        warning: text.includes("aimem: this session's context"),
      });
      if (isPrimary && ((mode === 'fail') || (opts.failFrom && index >= opts.failFrom))) {
        res.writeHead(400, { 'content-type': 'application/json' });
        res.end(JSON.stringify({ error: { message: 'scripted failure', type: 'invalid_request_error' } }));
        return;
      }
      if (!body.stream) {
        res.writeHead(200, { 'content-type': 'application/json' });
        res.end(JSON.stringify({ id: 'c', object: 'chat.completion', created: 0, model: 'mock',
          choices: [{ index: 0, message: { role: 'assistant', content: 'Mock title' }, finish_reason: 'stop' }],
          usage: { prompt_tokens: 1, completion_tokens: 1, total_tokens: 2 } }));
        return;
      }
      let tokens = 100;
      let call = null;
      let reply = 'MOCK-REPLY-OK';
      if (compaction) reply = '## Objective\nScripted objective.\n\n## Next Move\nContinue.';
      else if (isPrimary) {
        if (index === 1) tokens = firstTokens;
        const last = messages[messages.length - 1];
        if (mode === 'tool' && !(last && last.role === 'tool')) call = { name: 'glob', arguments: JSON.stringify({ pattern: '*.md' }) };
        // The shell tool is `shell` in 2.x and `bash` in 1.x.
        if (mode === 'shellfail' && !(last && last.role === 'tool')) {
          call = { name: v2 ? 'shell' : 'bash', arguments: JSON.stringify({ command: SHELL_FAILURE, description: 'push' }) };
        }
      }
      const answer = () => {
      const base = { id: 'c', object: 'chat.completion.chunk', created: Math.floor(Date.now() / 1000), model: 'mock' };
      const usage = { prompt_tokens: tokens, completion_tokens: 10, total_tokens: tokens + 10 };
      const send = d => res.write('data: ' + JSON.stringify(d) + '\n\n');
      res.writeHead(200, { 'content-type': 'text/event-stream' });
      if (call) {
        send({ ...base, choices: [{ index: 0, delta: { role: 'assistant', tool_calls: [{ index: 0, id: 'call_1', type: 'function', function: call }] }, finish_reason: null }] });
        send({ ...base, choices: [{ index: 0, delta: {}, finish_reason: 'tool_calls' }], usage });
      } else {
        send({ ...base, choices: [{ index: 0, delta: { role: 'assistant', content: reply }, finish_reason: null }] });
        send({ ...base, choices: [{ index: 0, delta: {}, finish_reason: 'stop' }], usage });
      }
      res.end('data: [DONE]\n\n');
      };
      if (index === 1 && opts.delayFirstMs) setTimeout(answer, opts.delayFirstMs);
      else answer();
    });
  });
  return new Promise(resolve => server.listen(0, '127.0.0.1', () => resolve({ server, requests, port: server.address().port })));
}

// serveRun drives a 2.x `opencode serve` over its HTTP API, so several
// turns reach one plugin process. It returns the same shape as a CLI run:
// status 0 when every step completed and the server stayed up until told
// to stop.
async function serveRun(proj, env, script) {
  const port = await new Promise(resolve => {
    const l = http.createServer().listen(0, '127.0.0.1', () => { const n = l.address().port; l.close(() => resolve(n)); });
  });
  const password = crypto.randomBytes(12).toString('hex');
  const child = cp.spawn(exe, ['serve', '--hostname', '127.0.0.1', '--port', String(port)],
    { cwd: proj, env: { ...env, OPENCODE_PASSWORD: password }, stdio: ['ignore', 'ignore', 'pipe'] });
  let stderr = '';
  let exited = null;
  child.stderr.on('data', c => { stderr = (stderr + c).slice(-4000); });
  const closed = new Promise(resolve => child.on('close', (status, signal) => { exited = { status, signal }; resolve(); }));
  const auth = 'Basic ' + Buffer.from('opencode:' + password).toString('base64');
  const timeout = Number(process.env.AIMEM_E2E_TIMEOUT_MS) || 150000;
  const deadline = Date.now() + timeout;
  const api = async (method, route, body) => {
    const res = await fetch(`http://127.0.0.1:${port}${route}`, {
      method, headers: { authorization: auth, 'content-type': 'application/json' },
      body: body === undefined ? undefined : JSON.stringify(body),
      signal: AbortSignal.timeout(Math.max(1000, deadline - Date.now())),
    });
    if (!res.ok) throw new Error(`${method} ${route}: HTTP ${res.status}`);
    if (res.status === 204) return null;
    const json = await res.json();
    return json && json.data !== undefined ? json.data : json;
  };
  const sleep = ms => new Promise(resolve => setTimeout(resolve, ms));
  let failure = null;
  try {
    for (;;) {
      if (exited) throw new Error('opencode serve exited before it was ready');
      if (Date.now() > deadline) throw new Error('opencode serve never became ready');
      try { await api('GET', '/api/session'); break; } catch { await sleep(500); }
    }
    const session = await api('POST', '/api/session', { location: { directory: proj } });
    const sid = session.id;
    const prompt = (text, delivery) => api('POST', `/api/session/${sid}/prompt`, { text, ...(delivery ? { delivery } : {}) });
    const wait = () => api('POST', `/api/experimental/session/${sid}/wait`);
    if (script === 'queued') {
      await prompt('REQUEST-A');
      await sleep(1500); // A is now held by the provider
      const b = await prompt('REQUEST-B', 'queue');
      await api('DELETE', `/api/session/${sid}/inbox/${b.id}`);
      await wait();
    } else if (script === 'second') {
      await prompt('REQUEST-1');
      await wait();
      await prompt('REQUEST-2');
      await wait();
    }
    if (exited) throw new Error(`opencode serve exited early (${exited.status ?? exited.signal})`);
  } catch (error) {
    failure = error;
  }
  const timedOut = Date.now() > deadline;
  child.kill('SIGTERM');
  const killer = setTimeout(() => child.kill('SIGKILL'), 10000);
  await closed;
  clearTimeout(killer);
  return { status: failure ? 1 : 0, signal: null, timedOut, stderr, error: failure && failure.message };
}

function readSubmits(file) {
  if (!fs.existsSync(file)) return [];
  // Concurrent submits may land on one line; split on record boundaries.
  return fs.readFileSync(file, 'utf8').split(/\n|(?<=\})(?=\{"project_dir")/)
    .filter(l => l.startsWith('{')).map(l => JSON.parse(l));
}

async function run(name, sc) {
  const work = fs.mkdtempSync(path.join(os.tmpdir(), 'aimem-oc-e2e-'));
  const home = path.join(work, 'home');
  const proj = path.join(work, 'proj');
  const log = path.join(work, 'submits.log');
  fs.mkdirSync(path.join(proj, '.opencode', 'plugin'), { recursive: true });
  fs.mkdirSync(path.join(proj, 'docs'), { recursive: true });
  fs.mkdirSync(home, { recursive: true });
  fs.copyFileSync(path.join(repo, '.opencode', 'plugin', 'aimem.ts'), path.join(proj, '.opencode', 'plugin', 'aimem.ts'));
  // The fake aimem goes on PATH, in a directory outside the project, as a
  // user-level install puts the real one: the plugin runs only the aimem
  // the PATH names, never one in the open checkout (docs/INSTALL-CLIENT.md).
  const bin = path.join(work, 'bin');
  fs.mkdirSync(bin);
  // `failure-recall` goes to the real binary when the scenario asks for it.
  const fakeAimem = '#!/bin/sh\n[ "$1" = submit ] && { cat; echo; } >> "$AIMEM_E2E_LOG"\n' +
    '[ "$1" = failure-recall ] && [ -n "$AIMEM_E2E_AIMEM" ] && exec "$AIMEM_E2E_AIMEM" failure-recall\nexit 0\n';
  const store = sc.memories ? await fakeStore(sc.memories) : null;
  fs.writeFileSync(path.join(proj, 'docs', 'SESSION-STATE.md'), sc.handoff || '# Handoff\n\nMARKER-HANDOFF\n');
  const p = await provider(sc.mode, sc.first || 100, { delayFirstMs: sc.delayFirstMs, failFrom: sc.failFrom });
  fs.writeFileSync(path.join(proj, 'opencode.json'), JSON.stringify({
    $schema: 'https://opencode.ai/config.json',
    instructions: ['docs/SESSION-STATE.md'],
    model: 'mock/mock', small_model: 'mock/mock',
    provider: { mock: { npm: '@ai-sdk/openai-compatible', name: 'Mock',
      options: { baseURL: `http://127.0.0.1:${p.port}/v1`, apiKey: 'disposable-not-a-secret' },
      models: { mock: { name: 'mock', limit: { context: sc.limit || 200000, output: 1000 } } } } },
  }, null, 2));
  // A real repository (with a root commit): 2.x derives the project id and
  // root from it, which bounds the plugin's handoff lookup.
  cp.execFileSync('git', ['init', '-q', proj]);
  cp.execFileSync('git', ['-C', proj, '-c', 'user.name=e2e', '-c', 'user.email=e2e@example.invalid',
    '-c', 'commit.gpgsign=false', '-c', 'core.hooksPath=/dev/null',
    'commit', '-q', '--allow-empty', '--no-verify', '-m', 'init']);
  // A linked worktree gets the committed project files, but not the
  // root's .aimem.json, written after the worktree is added.
  if (sc.worktree) {
    cp.execFileSync('git', ['-C', proj, 'add', '-A']);
    cp.execFileSync('git', ['-C', proj, '-c', 'user.name=e2e', '-c', 'user.email=e2e@example.invalid',
      '-c', 'commit.gpgsign=false', '-c', 'core.hooksPath=/dev/null', 'commit', '-q', '--no-verify', '-m', 'project']);
    cp.execFileSync('git', ['-C', proj, 'worktree', 'add', '-q', path.join(work, 'wt')]);
  }
  if (sc.aimemJson) fs.writeFileSync(path.join(proj, '.aimem.json'), JSON.stringify(sc.aimemJson));
  const cwd = sc.subdir ? path.join(proj, 'sub') : sc.worktree ? path.join(work, 'wt') : proj;
  fs.mkdirSync(cwd, { recursive: true });
  fs.writeFileSync(path.join(bin, 'aimem'), fakeAimem, { mode: 0o755 });
  const env = {
    PATH: `${bin}${path.delimiter}${process.env.PATH}`, HOME: home, TERM: 'dumb',
    XDG_CONFIG_HOME: path.join(home, '.config'), XDG_DATA_HOME: path.join(home, '.local', 'share'),
    XDG_CACHE_HOME: path.join(home, '.cache'), XDG_STATE_HOME: path.join(home, '.local', 'state'),
    OPENCODE_DISABLE_AUTOUPDATE: '1', NO_PROXY: '127.0.0.1,localhost', AIMEM_E2E_LOG: log,
    ...(process.env.HTTPS_PROXY ? { HTTPS_PROXY: process.env.HTTPS_PROXY } : {}),
    ...(process.env.NODE_EXTRA_CA_CERTS ? { NODE_EXTRA_CA_CERTS: process.env.NODE_EXTRA_CA_CERTS } : {}),
    ...(sc.env || {}),
    ...(store ? { AIMEM_SOCKET: store.sock, AIMEM_E2E_AIMEM: process.env.AIMEM_E2E_AIMEM } : {}),
  };
  const args = ['run', ...(v2 ? ['--standalone', '--auto'] : []), 'say hi please'];
  // Async on purpose: the scripted provider runs in this process, so a
  // blocking spawn would starve it.
  const r = sc.serve ? await serveRun(proj, env, sc.serve) : await new Promise(resolve => {
    const child = cp.spawn(exe, args, { cwd, env, stdio: ['ignore', 'ignore', 'pipe'] });
    let stderr = '';
    // Kept long enough to find the plugin's own lines (the 1.x warning).
    child.stderr.on('data', c => { stderr = (stderr + c).slice(-262144); });
    let timedOut = false;
    const timer = setTimeout(() => { timedOut = true; child.kill('SIGKILL'); }, Number(process.env.AIMEM_E2E_TIMEOUT_MS) || 150000);
    child.on('close', (status, signal) => { clearTimeout(timer); resolve({ status, signal, timedOut, stderr }); });
  });
  // Submits are detached; give the last one a moment to land.
  await new Promise(resolve => setTimeout(resolve, 1500));
  p.server.close();
  if (store) store.close();
  const records = readSubmits(log);
  const submits = records.map(r => r.event);
  const turns = submits.filter(e => e.kind === 'turn');
  const failures = submits.filter(e => e.kind === 'failure');
  const markers = submits.filter(e => e.kind === 'compaction-marker');
  const primaries = p.requests.filter(x => x.primary);
  try {
    // Process health first: correct payloads from a run that then hung or
    // crashed must not pass.
    assert.ok(!r.timedOut, 'opencode run timed out');
    if (r.error) assert.fail(`opencode serve: ${r.error}`);
    assert.equal(r.signal, null, `opencode run was killed by ${r.signal}`);
    if (name === 'fail') assert.ok(sc.failExit.includes(r.status), `unexpected exit ${r.status} for a failed turn`);
    else assert.equal(r.status, 0, `opencode run exited ${r.status}`);
    assert.ok(p.requests.length > 0, 'the provider was never called');
    assert.ok(primaries.some(x => x.handoff), 'docs/SESSION-STATE.md never reached the model');
    if (!sc.handoff) assert.ok(!p.requests.some(x => x.handoffLimit), 'a handoff within the limit got the limit note');
    for (const rec of records) {
      // Both generations name the LAUNCH directory as project_dir, also from
      // a subdirectory; the service resolves it to the directory whose
      // .aimem.json governs it (docs/DESIGN-opencode-v2.md section 7).
      assert.equal(fs.realpathSync(rec.project_dir), fs.realpathSync(cwd), 'submit names the wrong project');
      assert.equal(rec.event.client, 'opencode');
      assert.ok(rec.event.idempotency_key.startsWith(`opencode:${rec.event.session_id}:`));
    }
    switch (name) {
      case 'text':
      case 'subdir':
        assert.equal(turns.length, 1, 'expected exactly one journaled turn');
        assert.equal(turns[0].assistant_response, 'MOCK-REPLY-OK');
        assert.match(turns[0].user_request, /say hi please/);
        break;
      case 'tool':
        assert.equal(turns.length, 1, 'expected exactly one journaled turn');
        assert.deepEqual(turns[0].tool_summary, ['glob']);
        break;
      case 'fail':
        assert.ok(failures.length >= 1, 'expected a failure event');
        // 1.x may also report the same turn as ok; one idempotency key.
        assert.equal(new Set(submits.map(e => e.idempotency_key)).size, 1);
        break;
      case 'warn':
        assert.ok(primaries.some(x => x.warning), 'the context warning never reached the model');
        break;
      case 'subknob':
      case 'wtknob':
        // 2.x tells the model; 1.x logs the warning (and shows a toast).
        if (v2) assert.ok(primaries.some(x => x.warning), 'the root .aimem.json warn fraction did not apply');
        else assert.match(r.stderr || '', /aimem: context ~\d+%/, 'the root .aimem.json warn fraction did not apply');
        assert.equal(turns.length, 1, 'expected exactly one journaled turn');
        break;
      case 'queued':
        assert.equal(turns.length, 1, 'expected exactly one journaled turn');
        assert.equal(turns[0].user_request, 'REQUEST-A', 'the running turn lost its own request');
        assert.equal(turns[0].assistant_response, 'MOCK-REPLY-OK');
        assert.ok(!JSON.stringify(submits).includes('REQUEST-B'), 'the cancelled prompt was journaled');
        break;
      case 'second':
        assert.equal(turns.length, 1, 'expected one successful turn');
        assert.equal(turns[0].user_request, 'REQUEST-1');
        assert.equal(failures.length, 1, 'the second turn\'s failure was not journaled');
        assert.equal(failures[0].user_request, 'REQUEST-2');
        assert.notEqual(failures[0].idempotency_key, turns[0].idempotency_key);
        break;
      case 'recall':
        assert.ok(primaries.some(x => x.recall && x.recallHit), 'the failure recall never reached the model');
        assert.equal(turns.length, 1, 'expected exactly one journaled turn');
        break;
      case 'norecall':
        assert.ok(!p.requests.some(x => x.recall), 'an unrelated memory reached the model as a failure recall');
        assert.equal(turns.length, 1, 'expected exactly one journaled turn');
        break;
      case 'big':
        assert.ok(primaries.some(x => x.handoffLimit), 'the session-start limit note never reached the model');
        if (loadsInstructions) {
          assert.ok(primaries.some(x => x.handoffTail), 'OpenCode 2.0.30 or later did not put the handoff in whole');
        } else {
          assert.ok(!p.requests.some(x => x.handoffTail), 'the handoff past the limit reached the model');
        }
        break;
      case 'compact':
        assert.ok(p.requests.some(x => x.compaction && x.handoffNote), 'compaction request lacks the AIMEM HANDOFF note');
        assert.equal(markers.length, 1, 'expected one compaction marker');
        break;
    }
    fs.rmSync(work, { recursive: true, force: true });
    return { name, ok: true, exit: r.status, submits: submits.map(e => `${e.kind}/${e.outcome}`) };
  } catch (error) {
    return { name, ok: false, error: error.message, exit: r.status, work, stderr: (r.stderr || '').slice(-2000) };
  }
}

(async () => {
  const wanted = process.argv.slice(3);
  const names = (wanted.length ? wanted : Object.keys(scenarios)).filter(n => {
    if (!scenarios[n]) throw new Error('unknown scenario ' + n);
    if (scenarios[n].realAimem && !process.env.AIMEM_E2E_AIMEM) {
      console.log(`  skip  ${n}  (set AIMEM_E2E_AIMEM to a real aimem binary for this platform)`);
      return false;
    }
    return v2 || !scenarios[n].v2only || wanted.includes(n);
  });
  console.log(`OpenCode ${version} (${v2 ? '2.x plugin path' : '1.x plugin path'})`);
  let failed = 0;
  for (const n of names) {
    const res = await run(n, scenarios[n]);
    if (res.ok) console.log(`  ok    ${n}  exit=${res.exit}  ${res.submits.join(' ')}`);
    else {
      failed += 1;
      console.log(`  FAIL  ${n}  ${res.error} (exit ${res.exit}; kept ${res.work})`);
      if (process.env.AIMEM_E2E_VERBOSE) console.log(res.stderr);
    }
  }
  process.exit(failed ? 1 : 0);
})().catch(error => { console.error(error); process.exit(1); });
