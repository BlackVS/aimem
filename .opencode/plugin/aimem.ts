// OpenCode adapter for aimem: observes the event bus and submits one
// normalized checkpoint per completed turn plus failure markers and
// compaction markers. Persistence goes through `aimem submit`, which
// redacts adapter-side and spools when the service is down.
//
// ONE file serves both OpenCode generations, because a machine may run
// either (the same `opencode` command name, installed exclusively):
//   - OpenCode 1.x calls the V1 plugin function, `server` on the default
//     export, and observes session.idle / session.error /
//     session.compacted. Supported from 1.18.0. (Loaders before 1.14 call
//     every export as a function and fail on the default object, which
//     2.x requires, so no single file could serve those.)
//   - OpenCode 2.x rejects V1 plugins outright and calls `setup(ctx)` on
//     the default export instead (v2 API: ctx.event.subscribe, session
//     hooks). V2 also ignores opencode.json `instructions`, so the
//     handoff file is injected by the context hook — see setupV2.
// OpenCode 1.18.x also calls `setup` from an experimental V2 host with a
// partial context (no location/event/session); setupV2 does nothing
// there, so a 1.x session is never journaled twice.
//
// Submits are a single DETACHED spawn (payload written synchronously,
// binary backgrounded): `opencode run` exits immediately after the turn
// ends, and any awaited subprocess would be killed mid-flight with the
// checkpoint silently lost. Detaching lets the submit outlive the host
// process. Residual risk: teardown can still preempt the spawn itself.
import { spawn } from "node:child_process"
import fs from "node:fs"
import os from "node:os"
import path from "node:path"
import type { Plugin } from "@opencode-ai/plugin"

type TurnState = {
  userMsgID: string
  user: string
  reply: string
  tools: string[]
  lastAssistantID: string
}

// Relative context warnings: first at AIMEM_CTX_WARN_FRACTION (default
// 0.8), then ESCALATING every 5% — one missed toast must not be the
// only chance before the hard context error (observed live: a session
// sailed past its single warning and stuck). The limit comes from the
// model's own context limit (fetched from OpenCode's provider config,
// cached); AIMEM_CTX_LIMIT overrides. Models with no known limit (e.g.
// custom providers report 0) get NO warning — a guessed denominator is
// worse than silence — so declare limits in opencode.jsonc (ADMIN-
// MANUAL 3b) or set AIMEM_CTX_LIMIT for these features to see anything.
//
// AIMEM_AUTO_COMPACT=<fraction> (e.g. 0.9; unset/0 = off) additionally
// TRIGGERS compaction at that fraction, so long tasks survive without a
// human catching the moment: the journal already holds every turn, the
// compacting hook injects the handoff instruction, and the marker is
// written — the "prepare" half is automatic by construction.
// Knob resolution, most-specific-intent first:
//   process env  >  governing .aimem.json  >  ~/.config/aimem/env  >  default
// The governing .aimem.json is the one that names the project (configDir),
// so a session started in a subdirectory or a linked worktree gets the
// checkout's overrides.
// The env file is folded with the CLI's exact semantics (AIMEM_* lines,
// quotes stripped) so the machine's ONE aimem config tunes the plugin;
// the PROJECT override exists because these are model-behavior knobs in
// disguise — a project on a model that degrades mid-context ("lost in
// the middle") wants auto_compact at 0.2-0.4 while the host default
// stays lax. An explicit env var at launch still wins, so a one-off
// `AIMEM_AUTO_COMPACT=0 opencode` run can disable anything. Values >1
// are read as percent (30 == 0.3). Read at plugin load.
function envFileVal(name: string): string | undefined {
  try {
    const p = path.join(os.homedir(), ".config", "aimem", "env")
    for (const line of fs.readFileSync(p, "utf8").split("\n")) {
      const t = line.trim()
      if (!t || t.startsWith("#")) continue
      const i = t.indexOf("=")
      if (i <= 0 || t.slice(0, i) !== name) continue
      return t.slice(i + 1).replace(/^["']|["']$/g, "")
    }
  } catch {
    // No env file is the common workstation case; env-only still works.
  }
  return undefined
}

// configDir returns the directory whose .aimem.json governs dir, by the
// rule of ident.ConfigDir (internal/ident/root.go), which the service
// applies to the project_dir of every submit: the nearest .aimem.json up to
// the checkout's top (the first directory holding a .git entry), else a
// linked worktree's main checkout's, else dir itself.
function configDir(dir: string): string {
  const has = (d: string) => {
    try {
      return fs.statSync(path.join(d, ".aimem.json")).isFile()
    } catch {
      return false
    }
  }
  const isTop = (d: string) => {
    try {
      fs.lstatSync(path.join(d, ".git"))
      return true
    } catch {
      return false
    }
  }
  if (has(dir)) return dir
  let nearest = ""
  for (let d = path.resolve(dir); ; ) {
    if (!nearest && has(d)) nearest = d
    if (isTop(d)) {
      if (nearest) return nearest
      const main = mainCheckout(d)
      return main && has(main) ? main : dir
    }
    const up = path.dirname(d)
    if (up === d) return dir
    d = up
  }
}

// mainCheckout returns the main working tree of the linked worktree whose
// top is top, or "" when top is not one (ident.mainCheckout): its .git file
// names its git dir, whose commondir file names the shared .git.
function mainCheckout(top: string): string {
  try {
    const raw = fs.readFileSync(path.join(top, ".git"), "utf8").trim()
    if (!raw.startsWith("gitdir:")) return ""
    const gitDir = path.resolve(top, raw.slice("gitdir:".length).trim())
    const common = path.resolve(gitDir, fs.readFileSync(path.join(gitDir, "commondir"), "utf8").trim())
    if (path.basename(common) !== ".git") return ""
    const main = path.dirname(common)
    return main !== top ? main : ""
  } catch {
    return "" // a directory (an ordinary checkout) or unreadable
  }
}

function knob(dir: string, envName: string, projKey: string, dflt: number, fraction: boolean): number {
  // Fractions accept percent style too (30 == 0.3); token counts
  // (ctx_limit) pass through untouched.
  const norm = (v: number) => (fraction && v > 1 ? v / 100 : v)
  const pe = process.env[envName]
  if (pe !== undefined && pe !== "" && Number.isFinite(Number(pe))) return norm(Number(pe))
  try {
    const raw = fs.readFileSync(path.join(dir, ".aimem.json"), "utf8").replace(/^﻿/, "")
    const v = (JSON.parse(raw) as Record<string, unknown>)[projKey]
    if (typeof v === "number" && Number.isFinite(v)) return norm(v)
  } catch {}
  const fv = envFileVal(envName)
  if (fv !== undefined && Number.isFinite(Number(fv))) return norm(Number(fv))
  return dflt
}

const HANDOFF_NOTE =
  "\n\nIMPORTANT (aimem): end the summary with exactly this line so it " +
  "survives into the compacted context:\n" +
  "AIMEM HANDOFF: re-read docs/SESSION-STATE.md (canonical handoff) before " +
  "continuing; verify volatile state against git/tests; recent completed " +
  "turns are recoverable from the aimem journal."

// aimemBin is the `aimem` the person's PATH names, as an absolute path:
// the first `aimem` (`aimem.exe` on Windows) in an absolute PATH entry
// outside the open checkout, or "" when there is none, and the plugin then
// says so once (noAimemLine). A checkout is not trusted more than the
// person who opened it, so the plugin never takes an `aimem` because it
// lies in the open checkout: an empty or relative entry (which would resolve against the
// launch directory, the working directory of every command it runs) and
// an entry inside the checkout are skipped. The checkout is its top, the
// first directory up from the launch directory that holds a .git entry,
// else the launch directory itself. A link the person made outside the
// checkout is followed where it leads. The path is resolved here, never by
// the runtime's lookup of a bare name. Claude Code's and Codex's hooks run
// the `aimem` on PATH too.
function checkoutTop(directory: string): string {
  for (let d = path.resolve(directory); ; ) {
    try {
      fs.lstatSync(path.join(d, ".git"))
      return d
    } catch {}
    const up = path.dirname(d)
    if (up === d) return path.resolve(directory)
    d = up
  }
}

// usable reports a file the plugin would run: a regular file, and off
// Windows one it may execute.
function usable(bin: string): boolean {
  try {
    if (!fs.statSync(bin).isFile()) return false
    if (process.platform !== "win32") fs.accessSync(bin, fs.constants.X_OK)
    return true
  } catch {
    return false
  }
}

// findAimem is aimemBin's lookup with what it passed over: skipped is the
// first usable `aimem` in a directory it skipped as the open checkout or
// inside it, reached through an entry inside it or through an empty or
// relative one (resolved against the launch directory), for the one line
// that says why none is run. A relative entry that resolves outside the
// checkout is skipped too, and is not noted.
function findAimem(directory: string): { bin: string; top: string; skipped: string } {
  const name = process.platform === "win32" ? "aimem.exe" : "aimem"
  let root = checkoutTop(directory)
  try {
    root = fs.realpathSync(root)
  } catch {}
  const inside = (dir: string) => {
    const rel = path.relative(root, dir)
    return rel !== ".." && !rel.startsWith(".." + path.sep) && !path.isAbsolute(rel)
  }
  let skipped = ""
  for (const entry of (process.env.PATH ?? "").split(path.delimiter)) {
    let dir: string
    try {
      dir = fs.realpathSync(path.isAbsolute(entry) ? entry : path.resolve(directory, entry))
    } catch {
      continue
    }
    const bin = path.join(dir, name)
    if (!entry || !path.isAbsolute(entry) || inside(dir)) {
      if (!skipped && inside(dir) && usable(bin)) skipped = bin
      continue
    }
    if (usable(bin)) return { bin, top: root, skipped }
  }
  return { bin: "", top: root, skipped }
}

function aimemBin(directory: string): string {
  return findAimem(directory).bin
}

// noAimemLine is the one line a process says when it found no `aimem` to
// run, with the reason: none on PATH, or only ones in the open checkout.
function noAimemLine(directory: string): string {
  const f = findAimem(directory)
  const cost = "so this session is not journaled and gets no messages from other agents."
  if (f.skipped) {
    return (
      `aimem: the OpenCode plugin found \`aimem\` only inside the open checkout \`${f.top}\` (\`${f.skipped}\`), ` +
      `and it never runs one from there, ${cost} Put an installed \`aimem\` in a PATH directory outside \`${f.top}\`, then restart OpenCode.`
    )
  }
  return (
    "aimem: the OpenCode plugin found no usable `aimem` on the PATH OpenCode started with " +
    `(it uses only absolute PATH entries outside the open checkout), ${cost} Install aimem (its client install guide), then restart OpenCode.`
  )
}

// OUTPUT_MAX bounds what the plugin reads of a command's answer. An answer
// past it is not used at all, never cut: a cut JSON answer, or a cut
// character, would put in a text the command did not write.
const OUTPUT_MAX = 64 * 1024

// readOutput collects a child's stdout within OUTPUT_MAX. It decodes the
// bytes once, at the end, so a character split between two reads stays
// whole; it returns undefined when the answer passed the bound.
function readOutput(child: any): () => string | undefined {
  const chunks: Buffer[] = []
  let size = 0
  child.stdout.on("data", (c: Buffer) => {
    size += c.length
    if (size <= OUTPUT_MAX) chunks.push(c)
  })
  return () => (size > OUTPUT_MAX ? undefined : Buffer.concat(chunks).toString("utf8"))
}

// makePoster returns postDetached for one project: it hands one payload
// to `aimem submit` in a way that survives host-process teardown (see
// header comment). `$` is the V1 Bun shell helper; V2 has none, so without
// it the spawn goes through node:child_process with the same detach
// semantics.
// V1_SUBMIT is the 1.x Bun-shell submit's script, with the binary as $0
// and the payload file as $1.
const V1_SUBMIT = 'nohup "$0" submit < "$1" >/dev/null 2>&1 && rm -f "$1" &'

function makePoster(directory: string, $?: any, onMissing?: () => void) {
  return async (payload: unknown) => {
    try {
      const bin = aimemBin(directory)
      if (!bin) {
        onMissing?.()
        return false
      }
      const tmp = path.join(os.tmpdir(), `aimem-oc-${Date.now()}-${Math.random().toString(36).slice(2)}.json`)
      fs.writeFileSync(tmp, JSON.stringify(payload), { mode: 0o600 })
      if (process.platform === "win32") {
        // No nohup on Windows: detached spawn with stdin redirected from the
        // already-written temp file (payload safe even if the host dies).
        // The temp file is left behind — tiny, and the OS temp dir rotates.
        const fd = fs.openSync(tmp, "r")
        // An 'error' listener is required: a failed spawn (ENOENT when aimem
        // is not on PATH) is emitted asynchronously, past this try/catch,
        // and an unhandled 'error' event would take the OpenCode host down.
        spawn(bin, ["submit"], { stdio: [fd, "ignore", "ignore"], detached: true, windowsHide: true })
          .on("error", (e) => console.error("aimem submit failed:", e))
          .unref()
        fs.closeSync(fd)
        return true
      }
      if (typeof $ === "function") {
        // Paths travel as positional parameters, never spliced into the
        // script: Bun's `$` passes each interpolation as one argument.
        await $`bash -c ${V1_SUBMIT} ${bin} ${tmp}`.quiet()
        return true
      }
      // Paths travel as positional parameters, never spliced into the
      // script, so no quoting of bin or tmp is needed.
      spawn("/bin/sh", ["-c", '"$0" submit < "$1" >/dev/null 2>&1 && rm -f "$1"', bin, tmp], {
        stdio: "ignore",
        detached: true,
      })
        .on("error", (e) => console.error("aimem submit failed:", e))
        .unref()
      return true
    } catch (e) {
      // Fail-open: checkpointing must never break the session.
      console.error("aimem submit failed:", e)
      return false
    }
  }
}

// SHELL_TOOLS are the shell tools whose failures are recalled: `bash` in
// OpenCode 1.x, `shell` in 2.x (observed on 1.18.32 and 2.0.18).
const SHELL_TOOLS = new Set(["bash", "shell"])
// FAILURE_RECALL_TIMEOUT_MS bounds one recall; the command bounds its own
// lookup at 2 s, so this only guards a stuck process.
const FAILURE_RECALL_TIMEOUT_MS = 5000
// FAILURE_TEXT_MAX bounds the error text sent to the command, whose input
// limit is 1 MiB. A longer failure is not recalled at all: the plugin
// never cuts the text itself, because a cut can separate a secret from the
// context the redactor recognises it by (`password=` from its value). The
// command redacts the whole text first and caps it after.
const FAILURE_TEXT_MAX = 512 * 1024

// DELIVER_TIMEOUT_MS bounds one `aimem deliver` run: the 10 s the
// installers register for Claude Code's hooks. The command stops waiting
// for the service on its own after 7 s (adapter.HookBudget).
const DELIVER_TIMEOUT_MS = 10_000
// DELIVER_GAVE_UP_MS: `aimem deliver` prints nothing once its 7 s budget,
// less the 500 ms it keeps for the service's commit, is spent. A run that
// printed nothing after this long gave up; it did not find an empty inbox.
const DELIVER_GAVE_UP_MS = 6_500
// DELIVERY_OPENING is the first line of every delivery from this machine
// (msgstore.DeliveryOpening), HUB_DELIVERY_OPENING of one from the hub
// (msgstore.HubDeliveryOpening), which comes first when this machine has
// none to give.
const DELIVERY_OPENING = "aimem: messages from other agents on this machine."
const HUB_DELIVERY_OPENING = "aimem: messages from other agents through the hub."

type DeliverAnswer = { ok: boolean; text: string; refuse: boolean; missing?: boolean }

// isDelivery reports a text that carries messages, as opposed to the one
// line saying why a session gets none.
function isDelivery(text: string): boolean {
  return [DELIVERY_OPENING, HUB_DELIVERY_OPENING].some((o) => text === o || text.startsWith(o + "\n"))
}

// carriesDelivery reports a text with a delivery anywhere in it: an
// opening that starts the text, or stands as a whole line after a blank
// line, as the hub's does behind the local channel's line. A message's own
// text cannot imitate one: each of its lines begins with "| ". Only the
// context hook asks this; the prompt hook (reclaim) and the waiter (arm)
// keep isDelivery's meaning, that the session acted as its name.
function carriesDelivery(text: string): boolean {
  return isDelivery(text) || [DELIVERY_OPENING, HUB_DELIVERY_OPENING].some((o) => text.includes("\n\n" + o + "\n") || text.endsWith("\n\n" + o))
}

// askDeliver runs `aimem deliver`, the Claude Code hook, with that hook's
// input for one event of one session, and returns what it would put in.
// The frame, the bounds and the delivery record are the command's and the
// service's; the plugin only carries the text. ok is false when the run
// failed or timed out, which never fails the session.
function askDeliver(directory: string, event: string, sessionID: string, label?: "prompt" | "context"): Promise<DeliverAnswer> {
  const failed: DeliverAnswer = { ok: false, text: "", refuse: false }
  // aimem_point labels the ask: "prompt" at the person's prompt, also when
  // it is asked as a start, and "context" before a model request of a turn
  // already begun. An older aimem ignores it.
  const input = JSON.stringify({ hook_event_name: event, session_id: sessionID, cwd: directory, ...(label ? { aimem_point: label } : {}) })
  return new Promise((resolve) => {
    let done = false
    const started = Date.now()
    const finish = (a: DeliverAnswer) => {
      if (!done) {
        done = true
        resolve(a)
      }
    }
    try {
      // CLAUDE_PROJECT_DIR is Claude Code's own; inherited from a shell
      // that Claude Code started, it would name another checkout.
      const env: NodeJS.ProcessEnv = { ...process.env }
      delete env.CLAUDE_PROJECT_DIR
      const bin = aimemBin(directory)
      if (!bin) return finish({ ...failed, missing: true })
      const child = spawn(bin, ["deliver"], {
        stdio: ["pipe", "pipe", "ignore"],
        windowsHide: true,
        cwd: directory,
        env,
      })
      const timer = setTimeout(() => {
        child.kill()
        finish(failed)
      }, DELIVER_TIMEOUT_MS)
      child.on("error", () => {
        clearTimeout(timer)
        finish(failed)
      })
      const output = readOutput(child)
      child.on("close", (code: number | null) => {
        clearTimeout(timer)
        const out = output()
        if (code !== 0 || out === undefined) return finish(failed)
        const text = out.trim()
        if (!text) return finish({ ok: Date.now() - started < DELIVER_GAVE_UP_MS, text: "", refuse: false })
        try {
          const j = JSON.parse(text)
          if (j?.decision === "block" && typeof j?.reason === "string") return finish({ ok: true, text: j.reason, refuse: true })
          const c = j?.hookSpecificOutput?.additionalContext
          finish({ ok: true, text: typeof c === "string" ? c : "", refuse: false })
        } catch {
          finish(failed)
        }
      })
      child.stdin.on("error", () => {})
      child.stdin.end(input)
    } catch {
      finish(failed)
    }
  })
}

// The waiter (docs/MESSAGES.md, "The waiter in OpenCode"). WAKE_LINE is
// the service's fixed line (cmd/aimem waiterLine): it carries nothing of a
// message and asks the model for nothing. A run of `aimem waiter --once`
// asks the service for at most 60 s; WAIT_RUN_MS kills one that runs on.
// An answer of `none` sooner than WAIT_FAST_MS counts as `unavailable`, so
// a service that answers false at once (the claim lost while a request was
// open, the service stopping) is asked after a backoff, never in a loop.
const WAKE_LINE = "aimem: a message from another agent waits for this session."
const WAIT_RUN_MS = 75_000
const WAIT_FAST_MS = 3_000
const WAIT_KILL_MS = 2_000
const WAIT_BACKOFF_MIN_MS = 2_000
const WAIT_BACKOFF_MAX_MS = 30_000
const WAIT_WORDS = new Set(["waits", "none", "refused", "unsupported", "unavailable"])

type WaitWord = "waits" | "none" | "refused" | "unsupported" | "unavailable"

// askWait runs `aimem waiter --once` for one session and gives its word
// and how long it ran, or undefined when signal stopped it. stdin stays
// open while the request runs: the child ends its request when stdin
// ends, which is how a stop, the plugin's teardown or the host's death
// reach it. A run that exits non-zero without a word is an aimem without
// this mode (unsupported); any other run without one of the words, one
// past WAIT_RUN_MS, and no aimem found at all (an upgrade replaces the
// file, and Windows has none in place for a moment) are unavailable.
function askWait(directory: string, sessionID: string, signal: AbortSignal, turn?: "running" | "idle"): Promise<{ word: WaitWord; ms: number } | undefined> {
  return new Promise((resolve) => {
    const started = Date.now()
    let done = false
    let child: any
    // Ending stdin lets the child cancel its request and exit by itself; a
    // child still running WAIT_KILL_MS later is killed.
    const finish = (word: WaitWord | undefined) => {
      if (done) return
      done = true
      clearTimeout(timer)
      signal.removeEventListener("abort", onAbort)
      try {
        child?.stdin?.end()
        if (child && child.exitCode === null && child.signalCode === null) {
          const t = setTimeout(() => {
            try {
              if (child.exitCode === null && child.signalCode === null) child.kill()
            } catch {}
          }, WAIT_KILL_MS) as any
          t.unref?.()
        }
      } catch {}
      resolve(word === undefined || signal.aborted ? undefined : { word, ms: Date.now() - started })
    }
    const onAbort = () => finish(undefined)
    const timer = setTimeout(() => finish("unavailable"), WAIT_RUN_MS)
    if (signal.aborted) return finish(undefined)
    signal.addEventListener("abort", onAbort, { once: true })
    try {
      const env: NodeJS.ProcessEnv = { ...process.env }
      delete env.CLAUDE_PROJECT_DIR
      const bin = aimemBin(directory)
      if (!bin) return finish("unavailable")
      child = spawn(bin, ["waiter", "--once"], { stdio: ["pipe", "pipe", "ignore"], windowsHide: true, cwd: directory, env })
      child.on("error", () => finish("unavailable"))
      const output = readOutput(child)
      child.on("close", (code: number | null) => {
        const word = (output() ?? "").trim()
        if (WAIT_WORDS.has(word)) return finish(word as WaitWord)
        finish(code !== 0 && code !== null ? "unsupported" : "unavailable")
      })
      child.stdin.on("error", () => {})
      child.stdin.write(JSON.stringify({ session_id: sessionID, cwd: directory, ...(turn ? { turn } : {}) }) + "\n")
    } catch {
      finish("unavailable")
    }
  })
}

// recallFailure runs `aimem failure-recall`, the Claude Code hook (#219),
// with the failure as that hook's payload, and returns the context it
// prints, or "" when it prints nothing, fails or times out. The query,
// redaction, matching and bounds all live in the Go command, so the plugin
// carries no copy of them; it never fails the session.
function recallFailure(directory: string, errorText: string): Promise<string> {
  if (Buffer.byteLength(errorText) > FAILURE_TEXT_MAX) return Promise.resolve("")
  return new Promise((resolve) => {
    let done = false
    const finish = (v: string) => {
      if (!done) {
        done = true
        resolve(v)
      }
    }
    try {
      const bin = aimemBin(directory)
      if (!bin) return finish("")
      const child = spawn(bin, ["failure-recall"], { stdio: ["pipe", "pipe", "ignore"], windowsHide: true })
      const timer = setTimeout(() => {
        child.kill()
        finish("")
      }, FAILURE_RECALL_TIMEOUT_MS)
      child.on("error", () => {
        clearTimeout(timer)
        finish("")
      })
      const output = readOutput(child)
      child.on("close", () => {
        clearTimeout(timer)
        const out = output()
        if (out === undefined) return finish("")
        try {
          const ctx = JSON.parse(out)?.hookSpecificOutput?.additionalContext
          finish(typeof ctx === "string" ? ctx : "")
        } catch {
          finish("")
        }
      })
      child.stdin.on("error", () => {})
      child.stdin.end(
        JSON.stringify({
          hook_event_name: "PostToolUseFailure",
          tool_name: "Bash",
          error: errorText,
          is_interrupt: false,
          cwd: directory,
        }),
      )
    } catch {
      finish("")
    }
  })
}

// turnPayload and markerPayload are the two journal events both plugin
// generations submit; the idempotency key shape is shared so a turn keeps
// one journal row whichever path reported it.
function turnPayload(
  directory: string,
  sid: string,
  turnID: string,
  outcome: "ok" | "failed",
  t: { user: string; reply: string; tools: string[] },
) {
  return {
    project_dir: directory,
    event: {
      schema_version: 1,
      idempotency_key: `opencode:${sid}:${turnID}`,
      client: "opencode",
      session_id: sid,
      turn_id: turnID,
      kind: outcome === "ok" ? "turn" : "failure",
      outcome,
      ts: new Date().toISOString(),
      user_request: t.user,
      assistant_response: t.reply,
      tool_summary: t.tools.slice(0, 50),
    },
  }
}

function markerPayload(directory: string, sid: string, anchor: string) {
  return {
    project_dir: directory,
    event: {
      schema_version: 1,
      idempotency_key: `opencode:${sid}:${anchor}-compacted`,
      client: "opencode",
      session_id: sid,
      turn_id: `${anchor}-compacted`,
      kind: "compaction-marker",
      outcome: "pre-compaction",
      ts: new Date().toISOString(),
      user_request: "session compacted",
    },
  }
}

const AimemPlugin: Plugin = async ({ directory, client, $ }) => {
  const cfg = configDir(directory)
  const CTX_LIMIT = knob(cfg, "AIMEM_CTX_LIMIT", "ctx_limit", 0, false)
  const CTX_WARN_FRACTION = knob(cfg, "AIMEM_CTX_WARN_FRACTION", "ctx_warn_fraction", 0.8, true)
  const AUTO_COMPACT = knob(cfg, "AIMEM_AUTO_COMPACT", "auto_compact", 0, true)
  const roles = new Map<string, string>() // messageID -> role
  const turns = new Map<string, TurnState>() // sessionID -> current turn
  const submitted = new Map<string, string>() // sessionID -> last submitted turn id
  const ctxWarnedStep = new Map<string, number>() // sessionID -> last warned 5%-step
  const autoCompacted = new Set<string>() // sessions where auto-compact fired (cleared on compaction)
  const postDetached = makePoster(directory, $)

  const turn = (sid: string): TurnState => {
    let t = turns.get(sid)
    if (!t) {
      t = { userMsgID: "", user: "", reply: "", tools: [], lastAssistantID: "" }
      turns.set(sid, t)
    }
    return t
  }

  const submit = async (sid: string, outcome: "ok" | "failed") => {
    const t = turns.get(sid)
    if (!t) return
    const turnID = t.lastAssistantID || `no-assistant-${Date.now()}`
    if (submitted.get(sid) === turnID && outcome === "ok") return // idle re-fires
    // Deliberate: a turn that errors and then idles submits both outcomes
    // under ONE idempotency key — the journal keeps one event per turn,
    // whichever landed first; the service drops the other.
    const ok = await postDetached(turnPayload(directory, sid, turnID, outcome, t))
    if (ok && outcome === "ok") submitted.set(sid, turnID)
  }

  const submitCompactionMarker = async (sid: string) => {
    const anchor = turns.get(sid)?.lastAssistantID || `t${Date.now()}`
    await postDetached(markerPayload(directory, sid, anchor))
  }

  // providerID/modelID -> context limit, from OpenCode's provider config.
  let modelLimits: Map<string, number> | null = null
  const contextLimit = async (info: any): Promise<number> => {
    if (CTX_LIMIT > 0) return CTX_LIMIT
    if (!modelLimits) {
      modelLimits = new Map()
      try {
        const res: any = await (client as any)?.config?.providers?.()
        const provs = res?.data?.providers ?? res?.providers ?? []
        for (const pr of provs) {
          for (const [mid, m] of Object.entries<any>(pr?.models ?? {})) {
            const lim = Number(m?.limit?.context ?? 0)
            if (lim > 0) modelLimits.set(`${pr.id}/${mid}`, lim)
          }
        }
      } catch {
        // Fall through to the fallback limit below.
      }
    }
    return modelLimits.get(`${info?.providerID}/${info?.modelID}`) ?? 0
  }

  const maybeWarnContext = async (sid: string, info: any) => {
    const tokens = info?.tokens
    if (!tokens) return
    const used =
      (tokens.input ?? 0) +
      (tokens.output ?? 0) +
      (tokens.reasoning ?? 0) +
      (tokens.cache?.read ?? 0)
    const limit = await contextLimit(info)
    if (limit <= 0) return
    const frac = used / limit
    const pct = Math.round(100 * frac)

    // Opt-in auto-compaction: past the fraction, trigger the summarize
    // OpenCode would eventually need anyway - while there is still room
    // for the summarizer to run. Once per window; the session.compacted
    // event re-arms it for the next fill.
    if (AUTO_COMPACT > 0 && frac >= AUTO_COMPACT && !autoCompacted.has(sid)) {
      autoCompacted.add(sid)
      const msg = `aimem: context ~${pct}% - auto-compacting (AIMEM_AUTO_COMPACT=${AUTO_COMPACT}); the journal holds every turn`
      console.error(msg)
      try {
        await (client as any)?.tui?.showToast({ body: { message: msg, variant: "warning" } })
      } catch {}
      try {
        const s: any = (client as any)?.session
        // SDK surface has varied; try the known shapes, fail open.
        if (s?.summarize) await s.summarize({ path: { id: sid } })
        else if (s?.compact) await s.compact({ path: { id: sid } })
        else console.error("aimem: auto-compact unavailable in this OpenCode build - compact manually")
      } catch (e) {
        console.error("aimem auto-compact failed:", e)
      }
      return
    }

    // Escalating warnings: first past the fraction, again every 5% -
    // one missed toast must not be the last word before the hard error.
    if (frac < CTX_WARN_FRACTION) return
    const step = Math.floor(frac * 20)
    if (step <= (ctxWarnedStep.get(sid) ?? -1)) return
    ctxWarnedStep.set(sid, step)
    const msg =
      `aimem: context ~${pct}% of ` +
      `${limit} tokens (${info?.modelID ?? "model"}) - finish the smallest ` +
      `safe unit and update docs/SESSION-STATE.md before compaction`
    console.error(msg)
    try {
      await (client as any)?.tui?.showToast({
        body: { message: msg, variant: "warning" },
      })
    } catch {
      // Toast API is best-effort; the log line above always happens.
    }
  }

  return {
    // A failed shell call: the recall goes into the tool's own output,
    // which is what 1.x hands the model next.
    "tool.execute.after": async (input: any, output: any) => {
      try {
        const exit = output?.metadata?.exit
        if (!SHELL_TOOLS.has(input?.tool) || typeof exit !== "number" || exit === 0) return
        if (typeof output.output !== "string") return
        const ctx = await recallFailure(directory, `Exit code ${exit}\n${output.output}`)
        if (ctx) output.output += `\n\n${ctx}`
      } catch (e) {
        console.error("aimem failure recall:", e)
      }
    },

    // Deterministic pointer injection at compaction time (Phase 4). Only
    // ever APPEND to an existing prompt or context list — replacing
    // output.prompt wholesale would clobber the default compaction prompt.
    "experimental.session.compacting": async (_input: any, output: any) => {
      try {
        if (!output || typeof output !== "object") return
        if (typeof output.prompt === "string" && output.prompt.length > 0) {
          output.prompt += HANDOFF_NOTE
        } else if (Array.isArray(output.context)) {
          output.context.push(HANDOFF_NOTE)
        }
      } catch (e) {
        console.error("aimem compacting hook:", e)
      }
    },

    event: async (input: any) => {
      const event: any = input?.event ?? input
      const p: any = event?.properties
      switch (event?.type) {
        case "message.updated": {
          const info = p?.info
          if (info?.id && info?.role) {
            roles.set(info.id, info.role)
            if (info.role === "assistant" && info.sessionID) {
              turn(info.sessionID).lastAssistantID = info.id
              await maybeWarnContext(info.sessionID, info)
            }
            // Turn reset happens on a NEW user text part (see below), not
            // here: message.updated re-fires for the same user message at
            // end of turn and would wipe the state just before idle.
          }
          break
        }
        case "message.part.updated": {
          const part = p?.part
          if (!part?.sessionID || !part?.messageID) break
          const t = turn(part.sessionID)
          const role = roles.get(part.messageID)
          if (part.type === "text" && typeof part.text === "string") {
            if (role === "user") {
              if (t.userMsgID !== part.messageID) {
                // Genuinely new user message: start a fresh turn.
                turns.set(part.sessionID, {
                  userMsgID: part.messageID,
                  user: part.text,
                  reply: "",
                  tools: [],
                  lastAssistantID: t.lastAssistantID,
                })
              } else {
                t.user = part.text
              }
            } else if (role === "assistant") t.reply = part.text
          } else if (part.type === "tool" && part.tool) {
            if (!t.tools.includes(part.tool)) t.tools.push(part.tool)
          }
          break
        }
        case "session.idle":
          if (p?.sessionID) await submit(p.sessionID, "ok")
          break
        case "session.error":
          if (p?.sessionID) await submit(p.sessionID, "failed")
          break
        case "session.compacted":
          if (p?.sessionID) {
            await submitCompactionMarker(p.sessionID)
            // Fresh context window: re-arm the escalating warnings and
            // the auto-compact trigger for the next fill.
            ctxWarnedStep.delete(p.sessionID)
            autoCompacted.delete(p.sessionID)
          }
          break
      }
    },
  }
}

// ---------------------------------------------------------------------------
// OpenCode 2.x
// ---------------------------------------------------------------------------

const HANDOFF_REL = path.join("docs", "SESSION-STATE.md")
// HANDOFF_INJECT_LIMIT is the session-start limit of `aimem session-start`
// (handoffInjectLimit in cmd/aimem/main.go; a Go test keeps the two equal).
// The context hook runs on every model call, so a handoff that grows over
// sessions would cost that much context each time.
const HANDOFF_INJECT_LIMIT = 8 * 1024

// handoffText is what the context hook injects for a handoff of `size`
// bytes: the whole file within HANDOFF_INJECT_LIMIT; otherwise its head, cut
// at the last line break within the limit, and the same one-line note
// `aimem session-start` adds. Only the head is read from disk.
function handoffText(file: string, size: number): string {
  if (size <= HANDOFF_INJECT_LIMIT) return fs.readFileSync(file, "utf8").replace(/^\uFEFF/, "")
  const buf = Buffer.alloc(HANDOFF_INJECT_LIMIT)
  const fd = fs.openSync(file, "r")
  let n = 0
  try {
    n = fs.readSync(fd, buf, 0, HANDOFF_INJECT_LIMIT, 0)
  } finally {
    fs.closeSync(fd)
  }
  let head = buf.subarray(0, n)
  const nl = head.lastIndexOf(0x0a)
  if (nl >= 0) head = head.subarray(0, nl + 1)
  // Without a line break, drop a rune the cut split.
  const text = head.toString("utf8").replace(/\uFFFD+$/, "")
  const shown = Buffer.byteLength(text)
  return text.replace(/^\uFEFF/, "").replace(/[\r\n]+$/, "") +
    `\n\n[aimem: ${HANDOFF_REL} is ${size} bytes, over the ${HANDOFF_INJECT_LIMIT}-byte session-start limit; ` +
    `only its first ${shown} bytes are shown. ` +
    "Read the file for the rest, and run `aimem handoff compact` to move its history to docs/SESSION-STATE-ARCHIVE.md, which is never injected.]"
}

// handoffProbe is how the context hook recognises the handoff in a
// request: the file's own first 200 characters, trimmed, read from its
// first HANDOFF_INJECT_LIMIT bytes. For a file within the limit that is
// the whole file, so the probe is the one the hook always used. It is
// taken from the file, never from handoffText's output, whose cut and note
// are the plugin's and never in OpenCode's copy.
function handoffProbe(file: string): string {
  const buf = Buffer.alloc(HANDOFF_INJECT_LIMIT)
  const fd = fs.openSync(file, "r")
  let n = 0
  try {
    n = fs.readSync(fd, buf, 0, buf.length, 0)
  } finally {
    fs.closeSync(fd)
  }
  return buf.subarray(0, n).toString("utf8").replace(/^\uFEFF/, "").replace(/\uFFFD+$/, "").trim().slice(0, 200)
}

// handoffOverNote is the one line the context hook adds instead of its own
// copy when the handoff is over HANDOFF_INJECT_LIMIT and the request already
// carries it: OpenCode 1.x and 2.0.30 and later resolve opencode.json's
// `instructions` themselves and put the file in whole, so the limit does
// not hold there, and the line tells the session how to make it small.
function handoffOverNote(size: number): string {
  return (
    `[aimem: ${HANDOFF_REL} is ${size} bytes, over the ${HANDOFF_INJECT_LIMIT}-byte session-start limit; ` +
    "OpenCode puts it in whole on every request. " +
    "Run `aimem handoff compact` to move its history to docs/SESSION-STATE-ARCHIVE.md, which is never injected.]"
  )
}

// handoffRoot finds the project directory that opted into loading the
// handoff through opencode.json(c) `instructions` (what `aimem doctor` and
// install.sh wire): the nearest of `dir` and its parents, up to `stop`
// (the project root), whose config mentions docs/SESSION-STATE.md. The
// handoff file is resolved against that directory, as 1.x resolves
// `instructions` upward, so OpenCode started in a subdirectory still gets
// it. V1 resolves that entry itself; V2 accepts the field but ignores it,
// so the plugin injects the file for projects that asked.
function handoffRoot(dir: string, stop: string): string | undefined {
  const start = canonical(dir)
  const top = canonical(stop)
  if (!within(start, top)) return undefined
  for (let d = start; ; ) {
    for (const rel of ["opencode.json", "opencode.jsonc", ".opencode/opencode.json", ".opencode/opencode.jsonc"]) {
      try {
        if (fs.readFileSync(path.join(d, rel), "utf8").includes("docs/SESSION-STATE.md")) return d
      } catch {}
    }
    if (d === top) return undefined
    const up = path.dirname(d)
    if (up === d || !within(up, top)) return undefined
    d = up
  }
}

// handoffBound is the highest directory handoffRoot may reach: the
// project root 2.x reports (the VCS worktree). Without a VCS, 2.x reports
// the launch directory under the project id "global"; 1.x then still
// resolves upward, so the bound becomes the home directory, but only for
// a launch inside it (never shared parents such as /tmp or /).
function handoffBound(dir: string, project: { id?: string; directory?: string } | undefined): string {
  if (project?.directory && project.id && project.id !== "global") {
    // A launch outside the reported root (e.g. a linked git worktree
    // reported as its main checkout) still checks its own directory.
    return within(canonical(dir), canonical(project.directory)) ? project.directory : dir
  }
  const home = os.homedir()
  return within(canonical(dir), canonical(home)) ? home : dir
}

// canonical resolves symlinks (macOS /tmp -> /private/tmp) and, on Windows,
// folds case, so paths OpenCode reports compare equal to what they name.
function canonical(p: string): string {
  let r = path.resolve(p)
  try {
    r = fs.realpathSync.native(r)
  } catch {}
  return process.platform === "win32" ? r.toLowerCase() : r
}

// within reports whether child is parent or inside it, on path-segment
// boundaries (so /a/proj2 is not inside /a/proj).
function within(child: string, parent: string): boolean {
  const rel = path.relative(parent, child)
  return rel === "" || (rel !== ".." && !rel.startsWith(".." + path.sep) && !path.isAbsolute(rel))
}

// The 2.x events setupV2 acts on; anything else is skipped before the
// per-session ownership lookup.
const HANDLED = new Set([
  "session.inbox.enqueued",
  "session.inbox.cancelled",
  "session.inbox.delivered",
  "session.text.ended",
  "session.tool.input.started",
  "session.tool.success",
  "session.tool.failed",
  "session.step.ended",
  "session.execution.succeeded",
  "session.execution.failed",
  "session.execution.interrupted",
  "session.compaction.started",
  "session.compaction.ended",
])

// Model-activity events: seeing one proves a turn is still running.
const ACTIVITY = new Set(["session.text.ended", "session.tool.input.started", "session.step.ended"])

// setupV2 is the OpenCode 2.x entrypoint. It rebuilds the V1 plugin's
// behavior from V2 primitives:
//   turn journal     session.inbox.* (user text, taken on delivery) +
//                    session.text.ended (reply) + session.tool.input.started
//                    (tools), submitted on session.execution.succeeded /
//                    failed / interrupted
//   compaction       compaction hook appends HANDOFF_NOTE; a marker is
//                    journaled on session.compaction.ended
//   handoff          context hook injects docs/SESSION-STATE.md (V2
//                    ignores opencode.json `instructions`)
//   context warning  V2 has no toast API: past the warn fraction the
//                    context hook tells the MODEL instead, escalating
//                    by 5% step
//   messages         `aimem deliver` asked at a new prompt (prompt hook),
//                    before each model request (context hook) and after
//                    a successful turn; the text goes in as an inbox item
//                    without a new turn, or as a steered prompt that
//                    resumes the session, both kept in the conversation
// AIMEM_AUTO_COMPACT has no V2 equivalent — the plugin API cannot request
// compaction — so it is logged once and left to OpenCode's own
// `compaction` settings.
async function setupV2(ctx: any) {
  const directory: string | undefined = ctx?.location?.directory
  // OpenCode 1.18.x calls setup from an experimental host with a partial
  // context; only a full V2 context proceeds (see header comment).
  if (!directory || typeof ctx?.event?.subscribe !== "function" || typeof ctx?.session?.hook !== "function") return

  const cfg = configDir(directory)
  const CTX_LIMIT = knob(cfg, "AIMEM_CTX_LIMIT", "ctx_limit", 0, false)
  const CTX_WARN_FRACTION = knob(cfg, "AIMEM_CTX_WARN_FRACTION", "ctx_warn_fraction", 0.8, true)
  const AUTO_COMPACT = knob(cfg, "AIMEM_AUTO_COMPACT", "auto_compact", 0, true)
  if (AUTO_COMPACT > 0) {
    console.error(
      "aimem: AIMEM_AUTO_COMPACT is not supported on OpenCode 2 (plugins cannot request compaction); " +
        "tune opencode.json `compaction` instead",
    )
  }
  // noAimem says once per setup (one per project directory an OpenCode
  // server opens) that no `aimem` is run, and why: to OpenCode's log, and
  // where the host has the channels, as an item of the session whose ask
  // found none, which starts no turn. A submit says it only on a host
  // without them: there an ask always follows. Nothing else changes.
  let noticed = false
  const noAimem = async (sid?: string) => {
    if (noticed) return
    noticed = true
    const line = noAimemLine(directory)
    console.error(line)
    if (sid && canDeliver) await putIn(sid, line)
  }
  const postDetached = makePoster(directory, undefined, () => {
    if (!canDeliver) void noAimem()
  })
  // fallbackID names a turn that ends before any model step (it is fixed
  // when the turn starts); a turn is dropped once submitted.
  const turns = new Map<
    string,
    {
      user: string
      reply: string
      tools: string[]
      lastAssistantID: string
      fallbackID: string
      started: number
      stale?: boolean
    }
  >()
  const submitted = new Map<string, string>() // sessionID -> last submitted turn id
  const pending = new Map<string, string>() // inboxID -> user text, enqueued but not yet delivered
  const anchors = new Map<string, string>() // sessionID -> latest assistant message id, for markers
  const used = new Map<string, number>() // sessionID -> context tokens of the last model step
  const ctxWarnedStep = new Map<string, number>() // sessionID -> last logged 5%-step
  const toolNames = new Map<string, string>() // sessionID + call id -> tool name (call ids repeat across sessions)
  const recalls = new Map<string, Promise<string>[]>() // sessionID -> failure recalls not yet injected

  // Messages from other agents (docs/MESSAGES.md). The two channels that
  // keep a text in the conversation are required (lab probe, OpenCode
  // 2.4.2): without them nothing is asked, since the service records what
  // it answers as put in.
  const canDeliver = typeof ctx.session.synthetic === "function" && typeof ctx.session.prompt === "function"
  // Aborted at teardown (the host's end, or a reload of this file): it ends
  // the event stream and every waiter, whose child sees its stdin end.
  const controller = new AbortController()
  const claimed = new Set<string>() // sessions whose first ask (a start) completed in this process
  const reclaim = new Set<string>() // sessions whose next prompt asks as the start again
  const quiet = new Set<string>() // sessions whose ask failed in the running turn: no more asks before a request
  // Per session, the texts this plugin put in and not yet seen enqueued,
  // with their counts: each is used up by its first matching item, so a
  // later item with the same text is the person's.
  const putTexts = new Map<string, Map<string, number>>()
  const bounded = <K, V>(m: Set<K> | Map<K, V>, max = 1000) => {
    while (m.size > max) m.delete(m.keys().next().value as K)
  }
  // ask asks `aimem deliver` at a point. A session's first completed ask in
  // this process is a start (SessionStart), which claims the name; a prompt
  // after one that got a line instead of a delivery is a start again, and
  // only a prompt uses that. The end of a turn is always Stop, and its
  // failure, which may come after the next turn began, touches no state.
  // Set once the prompt hook is in: only then do the asks say which one is
  // the person's prompt, so they are labelled. Without it no ask is
  // labelled, and the service marks nothing for the repeat.
  let promptHooked = false
  // What is known of a session's turn, in two records with one writer each,
  // so neither can undo the other; turnNow reads both. Each holds the idle
  // time (idleOf) from when a turn was known to run or to begin: while
  // OpenCode still gives that value, no turn has ended since. The values are
  // compared, never with a clock. A value that could not be read stands as
  // undefined. The event of a failed or interrupted turn removes both.
  // askTurns: read while a prompt or context ask, labelled or not, was open.
  const askTurns = new Map<string, { idle?: number }>()
  // wakeTurns: read before the waiter's own wake. A wake may start no turn,
  // so it holds only until `until` (performance.now, which nothing sets back).
  const wakeTurns = new Map<string, { idle?: number; until: number }>()
  // idleOf is when the session last went idle, as OpenCode itself says. It
  // is the field the journal reads after a stream gap (time.idle of
  // ctx.session.get, observed on OpenCode 2.4.2 and 2.6.7; OpenCode's plugin
  // documentation does not describe it). A failed read, a missing field or
  // one of another shape gives undefined.
  const idleOf = async (sid: string): Promise<number | undefined> => {
    try {
      const res: any = await ctx.session.get({ sessionID: sid })
      const idle = (res?.data ?? res)?.time?.idle
      return typeof idle === "number" && Number.isFinite(idle) ? idle : undefined
    } catch {
      return undefined
    }
  }
  const ask = async (sid: string, point: "prompt" | "context" | "stop") => {
    // The turn waits for the hook, so a value read before the ask is
    // answered is from before the turn's end. A later one could be that end
    // and is not taken. A turn that fails or is interrupted waits for no
    // hook: its event drops the record, and with it what is still read.
    let open = point !== "stop"
    if (open) {
      const t = askTurns.get(sid) ?? {}
      askTurns.set(sid, t)
      bounded(askTurns)
      void idleOf(sid).then((idle) => {
        if (open) t.idle = idle
      })
    }
    const start = point === "prompt" ? !claimed.has(sid) || reclaim.has(sid) : point === "context" && !claimed.has(sid)
    const event = point === "stop" ? "Stop" : start ? "SessionStart" : "UserPromptSubmit"
    const a = await askDeliver(directory, event, sid, promptHooked && point !== "stop" ? point : undefined)
    open = false
    if (a.missing) await noAimem(sid)
    if (point !== "stop") {
      if (!a.ok) {
        quiet.add(sid)
        bounded(quiet)
      } else if (start) {
        claimed.add(sid)
        bounded(claimed)
        if (point === "prompt") reclaim.delete(sid)
      }
    }
    // An ask the service answered as the session's name (nothing, or a
    // delivery) arms the session's waiter when it has none: at the start,
    // and again after a waiter ended (a refusal, a failed wake) at any later
    // point. A line says that the session does not act as one of its names;
    // it may hold the other one (a local and a hub name), so a prompt that
    // got a line arms too, and `aimem waiter --once` refuses a session that
    // holds neither.
    if (a.ok && claimed.has(sid) && (!a.text || isDelivery(a.text) || point === "prompt")) arm(sid)
    return { ...a, start }
  }
  const remember = (sid: string, text: string) => {
    let texts = putTexts.get(sid)
    if (!texts) {
      texts = new Map()
      putTexts.set(sid, texts)
      bounded(putTexts)
    }
    texts.set(text, (texts.get(text) ?? 0) + 1)
    bounded(texts, 100)
  }
  // usedUp reports an item of the session whose text the plugin put in,
  // and uses that text up.
  const usedUp = (sid: string, text: string): boolean => {
    const texts = putTexts.get(sid)
    const n = texts?.get(text)
    if (!texts || !n) return false
    if (n > 1) texts.set(text, n - 1)
    else texts.delete(text)
    return true
  }
  // putIn queues the text for the session without starting a turn: it is
  // delivered before a later model request, as a user message that stays.
  const putIn = async (sid: string, text: string) => {
    remember(sid, text) // before the call: its item may be enqueued before it returns
    try {
      await ctx.session.synthetic({ sessionID: sid, text, resume: false })
    } catch (err) {
      usedUp(sid, text) // nothing was queued, so a later item with this text is the person's
      console.error("aimem delivery:", err)
    }
  }
  // The waiter: one per session, a loop of `aimem waiter --once` runs. On
  // `waits` the session is woken with WAKE_LINE by the synthetic call with
  // resume: an idle session starts one turn, and a running turn takes the
  // line in at its step's end and starts no second one (OpenCode 2.4.2,
  // lab). A wake fires no prompt hook, so the context hook is the first
  // ask, and the step's items are taken before it runs: the first request
  // sees only the line, the delivery goes in as an item at that step's
  // end, and the next step has the message (the lab, 2.4.2; pinned by the
  // harness). The waiter ends on `refused` or a wake call that failed (the
  // next prompt, or the next ask answered as the name, arms it again), and
  // on `unsupported`, after which this instance arms none. Teardown stops every waiter.
  const waiters = new Map<string, AbortController>()
  let waitUnsupported = false
  const pause = (ms: number, signal: AbortSignal) =>
    new Promise<void>((r) => {
      const t = setTimeout(done, ms) as any
      t.unref?.()
      signal.addEventListener("abort", done, { once: true })
      function done() {
        clearTimeout(t)
        signal.removeEventListener("abort", done)
        r()
      }
    })
  // turnNow is what an asking of the wait says of the session's turn:
  // running while its idle time is the one of its last ask, or of its last
  // wake within that wake's time; idle otherwise, for the turn has ended
  // then, a failed or an interrupted one included. Without a value now, or
  // when neither record has one, it says nothing: `aimem waiter --once` then
  // asks with idle, so the service never reads it running.
  // After the waiter's own wake this says running before the woken turn's
  // first ask, which brings what waits under both of the checkout's names:
  // an idle said there would wake the session a second time for the other
  // name. A wake that started no turn says it for WAIT_BACKOFF_MAX_MS from
  // just before the wake call, and no longer.
  const turnNow = async (sid: string): Promise<"running" | "idle" | undefined> => {
    const idle = await idleOf(sid)
    const asked = askTurns.get(sid)
    const woken = wakeTurns.get(sid)
    if (idle === undefined || (asked?.idle === undefined && woken?.idle === undefined)) return undefined
    if (idle === asked?.idle) return "running"
    return woken && idle === woken.idle && performance.now() < woken.until ? "running" : "idle"
  }
  const wake = async (sid: string): Promise<boolean> => {
    remember(sid, WAKE_LINE) // before the call: its item may be enqueued before it returns
    // Both before the call too: the woken turn may end before it returns.
    // The limit counts from the call, so the read's own time is not in it.
    const idle = await idleOf(sid)
    const until = performance.now() + WAIT_BACKOFF_MAX_MS
    try {
      await ctx.session.synthetic({ sessionID: sid, text: WAKE_LINE, resume: true })
      wakeTurns.set(sid, { idle, until })
      bounded(wakeTurns)
      return true
    } catch (err) {
      usedUp(sid, WAKE_LINE)
      console.error("aimem waiter:", err)
      return false
    }
  }
  const arm = (sid: string) => {
    if (!canDeliver || waitUnsupported || controller.signal.aborted || waiters.has(sid)) return
    const stop = new AbortController()
    const onTeardown = () => stop.abort()
    controller.signal.addEventListener("abort", onTeardown, { once: true })
    waiters.set(sid, stop)
    void (async () => {
      let backoff = 0
      try {
        while (!stop.signal.aborted) {
          if (backoff) await pause(backoff, stop.signal)
          if (stop.signal.aborted) return
          const r = await askWait(directory, sid, stop.signal, await turnNow(sid))
          if (!r) return
          if (r.word === "refused") return
          if (r.word === "unsupported") {
            waitUnsupported = true
            return
          }
          if (r.word === "waits") {
            backoff = 0
            if (!(await wake(sid))) return
            continue
          }
          if (r.word === "none" && r.ms >= WAIT_FAST_MS) {
            backoff = 0
            continue
          }
          backoff = Math.min(Math.max(backoff * 2, WAIT_BACKOFF_MIN_MS), WAIT_BACKOFF_MAX_MS)
        }
      } catch (err) {
        console.error("aimem waiter:", err)
      } finally {
        controller.signal.removeEventListener("abort", onTeardown)
        if (waiters.get(sid) === stop) waiters.delete(sid)
      }
    })()
  }

  // atTurnEnd asks at the end of a successful turn. Only a message that
  // refuses the end (one asking for a reply, or important) resumes the
  // session; that turn's own end asks again, and only a new such message
  // resumes it once more. The service's bounds are the stop.
  const atTurnEnd = async (sid: string) => {
    try {
      const a = await ask(sid, "stop")
      if (!a.refuse || !a.text) return
      const text = a.text
      remember(sid, text)
      await ctx.session.prompt({ sessionID: sid, text, resume: true, delivery: "steer" }).catch((err: unknown) => {
        usedUp(sid, text)
        throw err
      })
    } catch (err) {
      console.error("aimem delivery:", err)
    }
  }

  // The wiring changes rarely; re-check it at most every 30 s rather than
  // reading up to four config files per level on every model request.
  let wired: { root: string | undefined; at: number } | undefined
  const wiredRoot = (): string | undefined => {
    if (!wired || Date.now() - wired.at > 30_000) {
      wired = { root: handoffRoot(directory, handoffBound(directory, ctx.location?.project)), at: Date.now() }
    }
    return wired.root
  }

  // One V2 server can host several projects, and the event stream is not
  // guaranteed to be scoped to this plugin's location: journal only the
  // sessions that live here, resolved once per session.
  // Only definitive answers are cached; a failed or empty lookup (a
  // transient error, a session not yet readable) is retried next time.
  const owner = new Map<string, boolean>()
  // A failed lookup (thrown, or an answer without a location, which is how
  // the SDK reports errors) is retried briefly: an event whose lookup
  // fails is dropped for good (the stream does not replay), so one
  // transient error must not cost a turn its request or its end event.
  // Concurrent callers share one lookup per session. A session that fails
  // every retry is skipped for 2 s, so a broken one cannot stall the
  // (sequential) event loop on each of its events; the window is kept short
  // because events it covers are lost.
  const self = canonical(directory)
  const inflight = new Map<string, Promise<boolean>>()
  const failedUntil = new Map<string, number>()
  const mine = (sid: string): Promise<boolean> => {
    const known = owner.get(sid)
    if (known !== undefined) return Promise.resolve(known)
    if ((failedUntil.get(sid) ?? 0) > Date.now()) return Promise.resolve(false)
    let p = inflight.get(sid)
    if (!p) {
      p = (async () => {
        for (let attempt = 0; attempt < 3; attempt++) {
          if (attempt > 0) await new Promise((r) => setTimeout(r, 100 * attempt))
          let res: any
          try {
            res = await ctx.session.get({ sessionID: sid })
          } catch {
            continue
          }
          const dir = res?.location?.directory ?? res?.data?.location?.directory
          if (typeof dir !== "string") continue
          const same = canonical(dir) === self
          owner.set(sid, same)
          failedUntil.delete(sid)
          // Bounded: a long-lived server sees sessions come and go.
          while (owner.size > 1000) owner.delete(owner.keys().next().value as string)
          return same
        }
        failedUntil.set(sid, Date.now() + 2_000)
        while (failedUntil.size > 1000) failedUntil.delete(failedUntil.keys().next().value as string)
        return false
      })().finally(() => inflight.delete(sid))
      inflight.set(sid, p)
    }
    return p
  }

  const turn = (sid: string) => {
    let t = turns.get(sid)
    if (!t) {
      t = { user: "", reply: "", tools: [], lastAssistantID: "", fallbackID: `no-assistant-${Date.now()}`, started: Date.now() }
      turns.set(sid, t)
    }
    return t
  }

  const submit = async (sid: string, outcome: "ok" | "failed") => {
    const t = turns.get(sid)
    if (!t) return
    const turnID = t.lastAssistantID || t.fallbackID
    // The execution is over either way: the next delivered prompt starts a
    // clean turn, and a second end event for this one finds nothing.
    turns.delete(sid)
    if (submitted.get(sid) === turnID) return
    const ok = await postDetached(turnPayload(directory, sid, turnID, outcome, t))
    if (ok) submitted.set(sid, turnID)
  }

  // A known limit is cached for the plugin's life. "No limit" (a model
  // without one, a failed or not-yet-loaded catalog) is re-checked after a
  // minute: never permanently, but not on every model request either.
  const limitCache = new Map<string, { value: Promise<number>; until: number }>()
  const contextLimit = (model: { providerID: string; id: string } | undefined): Promise<number> => {
    if (CTX_LIMIT > 0) return Promise.resolve(CTX_LIMIT)
    if (!model) return Promise.resolve(0)
    const key = `${model.providerID}/${model.id}`
    const hit = limitCache.get(key)
    if (hit && Date.now() < hit.until) return hit.value
    const entry = { value: Promise.resolve(0), until: Infinity }
    entry.value = (async () => {
      try {
        const res: any = await ctx.model?.list?.()
        const list: any[] = res?.data ?? (Array.isArray(res) ? res : [])
        const m = list.find((x) => x?.providerID === model.providerID && (x?.id === model.id || x?.modelID === model.id))
        const lim = Number(m?.limit?.context ?? 0)
        if (lim > 0) return lim
      } catch {}
      entry.until = Date.now() + 60_000
      return 0
    })()
    limitCache.set(key, entry)
    return entry.value
  }

  const tokensOf = (k: any): number =>
    k ? (k.input ?? 0) + (k.output ?? 0) + (k.reasoning ?? 0) + (k.cache?.read ?? 0) : 0

  // contextTokens is the usage of the latest model step still in context.
  // The session's own message list is read first: the step.ended event can
  // arrive after the next request's context hook has already run, which
  // would put every warning one request late. A compaction entry newer than
  // any measured step means the old usage no longer applies.
  const contextTokens = async (sid: string): Promise<number> => {
    try {
      const res: any = await ctx.session.context?.({ sessionID: sid })
      const msgs: any[] = Array.isArray(res) ? res : Array.isArray(res?.data) ? res.data : []
      for (let i = msgs.length - 1; i >= 0; i--) {
        if (msgs[i]?.type === "compaction") return 0
        if (msgs[i]?.type === "assistant" && msgs[i]?.tokens) return tokensOf(msgs[i].tokens)
      }
    } catch {
      // Fall back to the event-stream figure below.
    }
    return used.get(sid) ?? 0
  }

  if (canDeliver) {
    try {
      await ctx.session.hook("prompt", async (e: any) => {
        try {
          const sid: string | undefined = e?.sessionID
          if (!sid || !(await mine(sid))) return
          quiet.delete(sid) // a new turn asks again
          const a = await ask(sid, "prompt")
          if (a.text) await putIn(sid, a.text)
          // A line instead of a delivery says this session does not act as
          // its name (a claim made while the service was down, a take-over,
          // a name enabled again): the next prompt claims again.
          if (!a.start && a.text && !isDelivery(a.text)) {
            reclaim.add(sid)
            bounded(reclaim)
          }
        } catch (err) {
          console.error("aimem prompt hook:", err)
        }
      })
      promptHooked = true
    } catch (err) {
      console.error("aimem: no prompt hook, messages come before a model request:", err)
    }
  }

  await ctx.session.hook("compaction", async (e: any) => {
    // Only ever APPEND: the default compaction instructions stay intact.
    try {
      if (!e?.sessionID || !(await mine(e.sessionID))) return
      if (Array.isArray(e?.system)) e.system.push({ type: "text", text: HANDOFF_NOTE.trim() })
    } catch (err) {
      console.error("aimem compaction hook:", err)
    }
  })

  await ctx.session.hook("context", async (e: any) => {
    try {
      const sid: string | undefined = e?.sessionID
      if (!sid || !Array.isArray(e?.system) || !(await mine(sid))) return

      // A delivery before this request: only a delivery, or the one line
      // of a session's first ask; the line of a session without its name
      // comes with a new prompt, not before every request. After a failed
      // ask nothing more is asked in this turn.
      if (canDeliver && !quiet.has(sid)) {
        const a = await ask(sid, "context")
        if (a.text && (a.start || carriesDelivery(a.text))) {
          await putIn(sid, a.text)
        }
      }

      const existing = e.system.map((p: any) => (typeof p?.text === "string" ? p.text : "")).join("\n")

      // Failure recalls started since the last request go in once.
      const pendingRecalls = recalls.get(sid)
      if (pendingRecalls) {
        recalls.delete(sid)
        for (const text of await Promise.all(pendingRecalls)) {
          if (text) e.system.push({ type: "text", text })
        }
      }

      const root = wiredRoot()
      if (root) {
        try {
          const file = path.join(root, HANDOFF_REL)
          const st = fs.statSync(file)
          if (st.isFile() && st.size > 0) {
            const body = handoffText(file, st.size)
            if (st.size > HANDOFF_INJECT_LIMIT) {
              // Over the limit what the request shows decides, never a
              // version: when it already carries the handoff (OpenCode
              // resolved `instructions` itself, as 2.0.30 and later do), the
              // plugin adds only the note, else its cut copy. The system
              // prompt is built anew for each request, so the note goes into
              // each, as the copy does. A probe shorter than 200 characters
              // (a file that opens with nearly 8 KiB of blanks) is too weak
              // to say OpenCode carries it, and the note would then be false.
              const probe = handoffProbe(file)
              if (probe.length >= 200 && existing.includes(probe)) {
                e.system.push({ type: "text", text: handoffOverNote(st.size) })
              } else if (body.trim()) {
                e.system.push({ type: "text", text: `Instructions from: ${file}\n${body}` })
              }
            } else
            // Skip when the handoff is already present, e.g. once OpenCode
            // starts honoring `instructions` itself.
            if (body.trim() && !existing.includes(body.trim().slice(0, 200))) {
              e.system.push({ type: "text", text: `Instructions from: ${file}\n${body}` })
            }
          }
        } catch {
          // No handoff yet is normal for a fresh project.
        }
      }

      // Limit first: without one no warning can fire, so the session's
      // message list is never fetched for nothing.
      const limit = await contextLimit(e.model)
      if (limit <= 0) return
      const tokens = await contextTokens(sid)
      if (tokens <= 0) return
      const frac = tokens / limit
      if (frac < CTX_WARN_FRACTION) return
      const pct = Math.round(100 * frac)
      const step = Math.floor(frac * 20)
      if (step > (ctxWarnedStep.get(sid) ?? -1)) {
        ctxWarnedStep.set(sid, step)
        console.error(`aimem: context ~${pct}% of ${limit} tokens (${e.model?.id ?? "model"})`)
      }
      // Worded by 5% step, not the live percentage: the system prompt then
      // changes at most once per step, so provider prompt caches survive.
      e.system.push({
        type: "text",
        text:
          `aimem: this session's context is over ${step * 5}% of the model's ${limit}-token window. ` +
          "Finish the smallest safe unit of work and update docs/SESSION-STATE.md before compaction.",
      })
    } catch (err) {
      console.error("aimem context hook:", err)
    }
  })

  const handle = async (ev: any) => {
    const d: any = ev?.data
    const sid: string | undefined = d?.sessionID
    if (!sid) return
    const type: string = ev?.type ?? ""
    if (!HANDLED.has(type) || !(await mine(sid))) return
    // Model activity (text, tool, step) of a stale turn shows it is still
    // running after the stream gap. Inbox events do not: a new prompt's
    // enqueue always precedes its delivery.
    if (ACTIVITY.has(type) && turns.get(sid)?.stale) turns.get(sid)!.stale = false
    switch (type) {
      // The user request is taken at DELIVERY, not when the prompt is
      // submitted: a prompt queued behind a running turn (and maybe
      // cancelled) must not replace that turn's request. A steer
      // delivered into a running turn joins its request.
      case "session.inbox.enqueued":
        // A text this plugin put in is another agent's message, never the
        // person's request.
        if (typeof d.item?.payload?.text === "string" && usedUp(sid, d.item.payload.text)) break
        if (d.item?.type === "user" && typeof d.item?.payload?.text === "string" && d.inboxID) {
          pending.set(d.inboxID, d.item.payload.text)
          // Bounded: an item whose delivery never reaches this plugin
          // must not be kept for the server's life (oldest go first).
          while (pending.size > 200) pending.delete(pending.keys().next().value as string)
        }
        break
      case "session.inbox.cancelled":
        if (d.inboxID) pending.delete(d.inboxID)
        break
      case "session.inbox.delivered": {
        const text = d.inboxID ? pending.get(d.inboxID) : undefined
        if (text === undefined) break
        pending.delete(d.inboxID)
        // A turn still stale here (nothing of it seen since a stream gap)
        // may have ended in the gap. The session says: if it went idle
        // after the turn started, the turn is over; journal it with its
        // recorded outcome and start fresh. Otherwise it is still running
        // and this delivery (a steer) joins it. Unknown: treat as ended.
        const open = turns.get(sid)
        if (open?.stale) {
          let ended = true
          let outcome: "ok" | "failed" = "failed"
          try {
            const res: any = await ctx.session.get({ sessionID: sid })
            const info = res?.data ?? res
            const idle = info?.time?.idle
            if (typeof idle === "number") {
              ended = idle >= open.started
              if (info?.outcome === "succeeded") outcome = "ok"
            }
          } catch {}
          if (ended) await submit(sid, outcome)
          else open.stale = false
        }
        const t = turn(sid)
        t.user = t.user ? `${t.user}\n\n${text}` : text
        break
      }
      case "session.text.ended":
        if (typeof d.text === "string") turn(sid).reply = d.text
        if (d.assistantMessageID) {
          turn(sid).lastAssistantID = d.assistantMessageID
          anchors.set(sid, d.assistantMessageID)
        }
        break
      case "session.tool.input.started": {
        const t = turn(sid)
        if (typeof d.name === "string" && !t.tools.includes(d.name)) t.tools.push(d.name)
        if (typeof d.id === "string" && typeof d.name === "string") toolNames.set(`${sid}/${d.id}`, d.name)
        break
      }
      case "session.tool.success":
      case "session.tool.failed": {
        // A shell call that exited non-zero (2.x reports it as a success
        // with metadata.exit) or failed outright: recall aimem with it, for
        // the context hook to inject before the next model request.
        const name = toolNames.get(`${sid}/${d.id}`)
        toolNames.delete(`${sid}/${d.id}`)
        if (!name || !SHELL_TOOLS.has(name)) break
        let text = ""
        if (type === "session.tool.failed") {
          text = String(d.error?.message ?? "")
        } else {
          const exit = d.metadata?.exit
          if (typeof exit !== "number" || exit === 0) break
          const output = (Array.isArray(d.content) ? d.content : [])
            .map((c: any) => (typeof c?.text === "string" ? c.text : ""))
            .filter((t: string) => !/^Exited with code -?\d+$/.test(t.trim()))
            .join("\n")
          text = `Exit code ${exit}\n${output}`
        }
        if (!text.trim()) break
        const list = recalls.get(sid) ?? []
        list.push(recallFailure(directory, text))
        recalls.set(sid, list)
        break
      }
      case "session.step.ended": {
        if (d.assistantMessageID) {
          turn(sid).lastAssistantID = d.assistantMessageID
          anchors.set(sid, d.assistantMessageID)
        }
        if (d.tokens) used.set(sid, tokensOf(d.tokens))
        break
      }
      case "session.execution.succeeded":
        recalls.delete(sid) // never carried into the next turn
        quiet.delete(sid)
        await submit(sid, "ok")
        // Not awaited: the event loop is sequential.
        if (canDeliver) void atTurnEnd(sid)
        break
      case "session.execution.failed":
      case "session.execution.interrupted":
        // No ask: the unread wait for the next prompt.
        askTurns.delete(sid)
        wakeTurns.delete(sid)
        recalls.delete(sid)
        quiet.delete(sid)
        await submit(sid, "failed")
        break
      case "session.compaction.started":
        // The pre-compaction usage no longer describes the window the
        // next request will see; drop it before the summary lands.
        used.delete(sid)
        break
      case "session.compaction.ended": {
        const anchor = turns.get(sid)?.lastAssistantID || anchors.get(sid) || `t${Date.now()}`
        await postDetached(markerPayload(directory, sid, anchor))
        // Fresh context window: re-arm the escalating warnings.
        used.delete(sid)
        ctxWarnedStep.delete(sid)
        break
      }
    }
  }
  // Re-subscribe whenever the stream ends or fails: a long-lived V2 server
  // must not stop journaling after one stream reset. The stream does not
  // replay, so a turn open at the gap is marked stale until more of it is
  // seen: if its end event still arrives it is journaled complete, and if
  // the gap swallowed it, the next delivered prompt journals it (with the
  // outcome the session recorded) and starts fresh. The backoff resets after a stream that lived 10 s,
  // grows to at most 5 s (prompts sent during a gap are lost), and its
  // timer is unref'd so a host that ends without cleanup can still exit.
  void (async () => {
    let backoff = 1000
    while (!controller.signal.aborted) {
      let seen = false
      const opened = Date.now()
      try {
        for await (const ev of ctx.event.subscribe({ signal: controller.signal })) {
          seen = true
          await handle(ev)
        }
      } catch (err) {
        if (!controller.signal.aborted) console.error("aimem event stream:", err)
      }
      if (controller.signal.aborted) break
      for (const t of turns.values()) t.stale = true
      backoff = seen || Date.now() - opened >= 10_000 ? 1000 : Math.min(backoff * 2, 5_000)
      await new Promise((r) => (setTimeout(r, backoff) as any).unref?.())
    }
  })()
  return () => controller.abort()
}

// Default export: `id` + `setup` for OpenCode 2.x, `server` for OpenCode
// 1.x (1.14+ loaders take `server` from a default object; 1.18.0+ is
// supported).
export default { id: "aimem", setup: setupV2, server: AimemPlugin }
