# aimem — User Manual

Daily use of aimem in a project. Setup lives in `ADMIN-MANUAL.md`.
Unsure whether something belongs in the knowledge base, a group, a
shared doc, or the wiki — or starting a big project that uses all of
them? Read `STORAGE-GUIDE.md` first.

## What happens automatically

Once installed, you normally never run aimem by hand:

- **Every Claude Code / OpenCode turn** is checkpointed to the project
  journal (request, reply summary, tools used, outcome) and pushed to the
  hub in real time. No LLM involved, no cost, no latency you'd notice.
- **On session start** (and after every compaction) the canonical handoff
  `docs/SESSION-STATE.md` is re-injected into the agent's context.
- **On compaction** a marker is journaled, so "what got compacted away" is
  recoverable from the journal afterwards.
- **Hourly** the hub distills recent journal events into durable facts
  (curation) and embeds them for semantic search; sync distributes facts
  to all machines. Projects with no new events cost nothing.
- **On every checkpoint** the handoff (`docs/SESSION-STATE.md`) is
  published to the hub as a shared document when its content changed —
  so other machines see the current handoff without a git push.
- **In-session**, agents use the aimem MCP tools (`recall_memory`,
  `remember`, `forget_memory`, `search_journal`, `review_memories` /
  `confirm_memory` for the staleness queue, and `list_docs` /
  `read_doc` / `update_doc` for shared documents) on their own.

## Recovering a broken session

A session crashed, hung, or compacted too aggressively:

1. Start a new session in the project — the handoff is injected
   automatically. Read it critically (claims are leads, not facts).
2. Recent turns: `aimem sessions -p $(aimem project-id .)` to find the
   session, then `aimem timeline -p <project> -s <session-id> -n 20`
   (or `aimem latest -p <project> -s <session-id>` for the newest event).
3. Full-text journal search: `aimem search -p <project> -q "the thing"`.
4. Durable knowledge: ask the agent to recall, or
   `aimem recall -p <project> -q "how do we deploy"`.

See `RECOVERY-RUNBOOK.md` for the step-by-step version.

## Working with memories

```sh
PID=$(aimem project-id .)

# Ask a question — hybrid BM25+semantic when embeddings are configured;
# paraphrases work, exact keywords not required. -n is a token budget:
aimem recall -p "$PID" -q "how do we authenticate to the code host"
                      [-n 500] [--tag storage] [--kind decision]

# Store a durable fact (kind: fact|decision|convention|solution|preference|reference):
aimem remember -p "$PID" --kind decision --tags deploy "we deploy via blue-green"

# List / maintain (-a includes stale/forgotten rows):
aimem memories -p "$PID"
aimem forget -p "$PID" --id <id>                  # refuses if pinned
aimem supersede -p "$PID" --id <id> "new text"    # keeps lineage
aimem pin -p "$PID" --id <id>                     # protect + rank first
aimem link -p "$PID" --id <id1> --to <id2> [--rel related]
```

Facts are never physically deleted — forget marks them expired
(bi-temporal), so history is auditable and sync can't resurrect them.

### Reviewing stale knowledge

Facts nobody contradicts can still quietly rot. The review queue lists
active, unpinned facts that are old, thinly corroborated, and untouched
since — derived from the audit trail, so reviewing is what empties it:

```sh
aimem review [-p "$PID"] [--days 30] [--max-corroboration 2]
aimem review confirm <id>          # verified still true (audited touch)
aimem supersede -p "$PID" --id <id> "updated text"   # state changed
aimem forget -p "$PID" --id <id>                     # obsolete
```

A confirmed fact re-queues after the age window passes again. Agents
see the same queue via the `review_memories` MCP tool.

Secrets are redacted on write; still, don't deliberately paste credentials
into memories.

### Scopes

- **project** — default, per-repo.
- **user** — your cross-project preferences (project ID `user`).
- **groups** — shared knowledge DBs; a repo opts in via `.aimem.json`:
  `{"groups":["platform"]}`. Recall with scope=both surfaces group facts.
  The installer creates `.aimem.json` with empty groups (isolated) unless
  `AIMEM_GROUPS` was set; edit and commit it to join groups later.
  **The name IS the group's identity** — there is no hub-scoped
  namespace behind it. A group whose members span hubs is ONE logical
  KB with a replica per hub, converged (facts and charter alike) by
  machines that sync both. The flip side: two *unrelated* groups that
  happen to share a name on different hubs will be silently MERGED the
  first time any machine declares member projects on both — so treat
  group names as globally unique across every hub your machines touch,
  and pick distinctive names for scopes that must never join.
- **session facts** — opt-in: `.aimem.json` `{"session_facts": 600}`
  injects up to that many tokens of recalled knowledge at session
  start, matched against the previous session's requests (mechanical,
  local, BM25-only without embeddings — zero egress). The agent is told
  to verify before relying. Absent or 0 = off.
- **context knobs** — optional per-project overrides for the OpenCode
  plugin: `{"auto_compact": 0.3, "ctx_warn_fraction": 0.25}` (and
  `ctx_limit`) for models that degrade mid-context well before the
  window fills. Host-wide defaults live in `~/.config/aimem/env`
  (ADMIN-MANUAL 3b); an explicit env var at launch wins over both.
- **hub binding** — with several hubs configured (e.g. work + home),
  `.aimem.json` `{"hub":"home"}` routes this project's data to that hub
  only; no `hub` key = the machine's default hub (`aimem hub` lists
  them, see ADMIN-MANUAL 3d).
- **where `.aimem.json` is read** — a session started in a subdirectory
  or in a linked git worktree uses the nearest `.aimem.json` up to the
  checkout's top, or else the main checkout's, so its project id, hub
  binding, groups and OpenCode context knobs are the checkout's own
  (`aimem project-id` prints the result); a nested checkout stops the
  search, and outside any
  checkout only the directory's own file counts.
- **a project id made from the path** — without a `project` in
  `.aimem.json`, a directory outside git, or in a repository that has no
  commit and no remote yet, takes its id from its path. On Windows every
  spelling of the path gives the same id: either letter case, a short name
  such as `LONGPR~1`, forward slashes, the `\\?\` prefix. A path through a
  junction, a substituted drive or a share has an id of its own, as a path
  through a symbolic link has on Linux. aimem 0.32.0 and earlier took
  the path as it was typed, so `cd E:\ai\proj` and `cd E:\AI\proj` were
  two projects. What was saved under the other id stays there: aimem
  moves, merges and deletes nothing, on this machine or on a hub. Where
  this machine's store holds such a project, `aimem project-id` and the
  start of a Claude Code or Codex session name it; in OpenCode only
  `aimem project-id` does. `aimem recall -p ID -q TEXT` searches it. To
  choose, pin one of the ids: `aimem wire . -p ID`, run in the directory
  that the line names, writes it into `.aimem.json`. It also wires the
  directory: it adds what is missing of the hooks and the handoff file.
  Pinning the id you keep ends the notice. aimem does not recognise
  every earlier spelling: a short name or a name in upper case is found
  only when the path is typed that way again.

## The handoff file (`docs/SESSION-STATE.md`)

Canonical session state, maintained by the agents per the protocol in
`AGENTS.md`: fixed section order, ~50-line cap, evidence next to every
claim, single writer, ends with a "Pick up here" line. You mostly just
benefit from it; edit it only if you're taking over the driving session.

## What a session receives at its start

Claude Code and Codex run `aimem session-start` when a session starts and
after every compaction, and put the text it prints into the agent's
context. A client puts only a limited amount of such text in as it is.
Claude Code documents 10,000 characters for each hook's text. Above that,
it saves the text to a file and shows only the first 2,000 characters with
the file's path. Codex documents about 2,500 tokens, and above that it
likewise shows a preview. So the text session start prints stays within
one limit for both clients (`sessionStartLimit` in `cmd/aimem/main.go`).

In a project with a selected process, the text has one of two forms. Both
open with a head that names the set and its commit and tells the session
to take no task and change no file before it has read the process:

- **Whole**, when everything fits: the head, the handoff, any notices
  (a newer handoff on the hub, recalled facts, merge previews), the
  process (the handbook and the checklists), and the fixed notices.
- **Pointer**, when it does not: the process is left out, and the head
  says how to read it in full before the first action: the aimem MCP
  server's `process_context` tool, called with no arguments, or
  `aimem process show --full`. The handoff stays in, whole up to its own
  bound of 8 KiB, or cut to the room that remains with a note naming the
  file. It is left out when not even that note fits.

In a checkout that holds an accepted team attempt, the attempt keeps the
process version it was accepted under until it ends, and the MCP tool
returns that version; the head says so, and the command gives the
selection it names, which applies to new work. The head comes first, so
even a client whose limit is lower than expected shows it in its preview.
When the notices alone pass the limit (dozens of unresolved merge
previews), the client saves the text and shows its first 2,000 characters,
which open with the head. Without a selected process there is no head: the
handoff comes first, cut in the same way when the text does not fit,
followed by the notices and a line on the process's state where tasks are
on. A team conversation receives the handoff and one line about the
team.

Among the notices is one line when a newer aimem release is out. It is
news for the person: the agent is asked to pass it on once and not to run
the upgrade. INSTALL-CLIENT, "The notice of a newer release", says where the
version comes from and how to turn the line off.

The session of a project's member ("The members of a project" in
docs/MESSAGES.md) gets one block before all of this, in every form: its name,
its role, its lead or those who report to it, and its role's rule. The block is
at most about 2,000 bytes and is never cut; the handoff gets the room that
remains. A session with a local name whose role cannot be read, for example
because the local service does not answer, gets one line about that in its
place. No other session gets either.

OpenCode does not run this hook: its plugin injects only the handoff, so an
OpenCode session reads the process through the same MCP tool.

## Shared documents

Whole files the project keeps current on every machine — the handoff by
default, plus anything listed in `.aimem.json` `{"docs":[...]}`
(`{"docs":[]}` opts a checkout out entirely). They version on the hub
with compare-and-swap: a conflicting write is refused and names the
other writer, never silently overwritten.

```sh
aimem docs list           # names, revisions, writers, local/hub state
aimem docs sync           # reconcile NOW instead of waiting for the
                          #   periodic sync: fast-forward newer hub revs,
                          #   auto-apply clean merges, push local changes;
                          #   conflicts leave a merge preview under the
                          #   state directory (session start names it)
aimem docs push <name>    # publish the local file (refuses on conflict;
                          #   --force publishes over the hub's revision)
aimem docs push --all     # publish every changed bound file; without a
                          #   name or --all, push lists and exits 2
aimem docs pull [name]    # fetch the hub copy (refuses to clobber local edits)
aimem docs diff [name]    # local vs hub
aimem docs merge <name>   # three-way merge vs the last-synced revision:
                          #   clean parts apply, overlaps become <<<<<<<
                          #   markers to resolve, then push
aimem docs log  <name>    # every revision the hub kept, newest first;
                          #   -n N shows the N newest. Each names its
                          #   writer: host/client, @ the checkout's key,
                          #   s: the session where there is one
aimem docs rm   <name>    # retire (tombstone; --force required)
```

The handoff publishes automatically after any checkpoint that changed
it, and session start warns when the hub holds a newer revision than
this machine last saw. The periodic sync (~10 min) reconciles bound
files git-style — `aimem docs sync` runs the same reconcile on demand.
The console's Docs tab does the same over the web, including revision
history and restore.

**Which checkout publishes.** A bound document that git tracks (a design
document committed to the repository) moves between the hub and a
checkout automatically only while that checkout has the documents branch
checked out: the `"docs_branch"` field of `.aimem.json`, or else the
branch `origin/HEAD` names. On any other branch, and on a detached HEAD,
a checkpoint, the periodic sync and `aimem docs sync` neither publish the
file nor update it from the hub, and say so in one line naming the
document, the branch and the documents branch: a draft on a feature
branch stays the branch's. The checkpoint and the periodic sync say it
once for each text or hub revision; `aimem docs sync`, run by a person,
lists every document it holds back, in either direction, on every run,
and never reports the documents in sync while it holds one. Where the documents branch cannot be told (no
`"docs_branch"` and no `origin/HEAD`), a tracked document is not moved
automatically either. The handoff, tracked or not, and any untracked
bound file move as before, on any branch, and so does every document in
a checkout outside git. The handoff is the bound document named
`SESSION-STATE`, however its file is bound: it is session state, which
sessions on feature branches hand over between them. In a project that
commits its handoff, the periodic sync therefore writes the hub's text
into the tracked file on any branch, and git shows the file as modified
there, as before. The hand commands are never held back: `aimem docs
push <name>` publishes and `aimem docs pull <name>` takes the hub's text
on any branch.

An automatic writer also does not publish a text equal to an older
revision the hub kept (a checkout that went back to an earlier text):
it says so once, and `aimem docs push <name>` publishes it if that is
meant.

`"docs_auto": false` in `.aimem.json` turns automatic publishing off for
the checkout: no checkpoint, sync or session start publishes, updates or
creates its bound documents, and the hand commands still work. The file
is per checkout (`.aimem.json` is usually not committed), so set the
switch in every checkout that should not publish.

**Where a session creates a missing handoff.** Session start creates a
missing handoff from the hub's, unless another binding of the same
project governs the checkout: the main checkout of the linked worktree
the session runs in, or a directory above the checkout (or above its
main checkout) whose `.aimem.json` names the same project. Then it
creates nothing and names the path where the project's handoff lives.

**Without git.** Where the `git` program cannot be run, or git gives no
answer it can read (a damaged index, a repository it refuses for its
owner, no answer within two seconds), a tracked file cannot be told from
an untracked one. The documents then move on any branch as in v0.22.0,
a draft on a feature branch included, and one line says so and names
what git answered: once per session at a checkpoint, once a day from
the periodic sync.

A binding may name a document in another letter case than git tracks
it; on a filesystem that ignores case (`core.ignorecase`, as git sets it
on Windows and macOS) it is still the tracked file.

## Structured collections

For big structured artifacts many writers edit at once — an API
surface, a config matrix — whole files are the wrong granularity:
every pair of simultaneous edits collides even when they touch
different entries. A **collection** is a live tree of small JSON
records on the hub; the compare-and-swap unit is the record, so
concurrent writers conflict only on the same entry. Record ids are
slash paths (`api/messages/create`), which IS the tree.

```sh
aimem col list                    # collections (project + bound groups)
aimem col list api                # records of one collection, tree order
aimem col get api messages/create # one record's JSON (note the rev)
aimem col put api messages/create body.json --base-rev 3   # CAS write
aimem col log api messages/create # recent revisions of one record
aimem col render api              # GENERATED markdown (--out file.md or dir/)
aimem col import api openapi.json # seed from an OpenAPI spec
```

Declare bindings in `.aimem.json` — scope `group:<name>` shares a
collection across every project that declared the group:

```json
{"collections": [{"name": "api", "scope": "group:framework", "render": "docs/api/"}]}
```

Agents use the MCP tools (`list_records`, `get_record`, `put_record`);
the console's Docs tab has a table editor. The rendered markdown is a
build artifact ("GENERATED — do not edit"): commit it to git when a
release snapshot matters, regenerate it otherwise, never hand-edit or
merge it. Distinct from the knowledge base: the KB is distilled by the
curator; collections are authored by you and your agents.

## Compaction

- `/compact` (Claude Code) and OpenCode's summarize both leave a journal
  marker and re-inject the handoff afterwards; OpenCode summaries end with
  a verbatim `AIMEM HANDOFF:` reminder line.
- After any compaction, expect the agent to re-read the handoff and verify
  volatile claims against git/tests before continuing.
- Context lost to an aggressive compaction is not gone: recent turns are
  in the journal, durable facts in the knowledge DB.

## Dashboard

`aimem tui` opens a live read-only dashboard (refreshes every 2s) with
four tabs — `1:Projects` (stats table with each project's hub binding,
pending doc-merge conflicts flagged at the top, selected project
detail, live event tail), `2:Groups` (shared scopes, declarers,
newest facts), `3:AI` (per-project, per-group, and per-model token usage
for today/7d/30d from the synced run history, plus budget state), and
`4:Hub` (every configured hub's health with CPU/memory/disk gauges and
load, queued events per spool destination, timers).
Layout adapts to terminal size (compact mode under 80 columns). Keys:
`tab`/`1`-`4` switch view, `j`/`k` select project, `r` refresh, `q`
quit.

## Journal queries

```sh
aimem sessions -p "$PID"                       # sessions seen
aimem timeline -p "$PID" -s <session> -n 10    # events of one session
aimem latest  -p "$PID" -s <session>           # most recent event
aimem search  -p "$PID" -q "migration failed"  # journal FTS + shared docs
                                               # + wiki records (hits show
                                               #  name+snippet; fetch with
                                               #  docs pull / col get)
```

## Curation (manual runs)

Normally the hub does this hourly. To distill fresh session events into
facts right now (needs LiteLLM key in env, see ADMIN-MANUAL):

```sh
aimem curate --backend openai --model gpt-4o-mini    # current project
aimem embed                                          # embed new facts
```

`--dry-run` previews proposals without writing. Each report prints token
usage. The claude backend (`--backend claude`) uses your headless `claude`
subscription instead of an API key. Spend limits: `aimem budget` (see
ADMIN-MANUAL 3c) — runs are refused before exceeding a cap; `--force`
bypasses.

## In-agent usage (MCP)

In Claude Code / OpenCode the same operations are exposed as MCP tools —
just ask in natural language: "recall what we decided about TLS",
"remember that X", "search the journal for the sync error". The project
and groups are derived from the working directory automatically.

## A goal's process numbers

A session that keeps a goal, and writes its course check, reads the
numbers of that check from the board in one call. The call reads with the
checkout's own task credential, through routes that already check it, and
changes nothing.

- **From the agent:** the MCP tool `process_numbers`, on the checkout-bound
  server (`aimem mcp`, started by the client in the checkout).
- **From a shell:** `aimem process draft` prints a draft of the course
  check, with the numbers filled in and a gap marked `[architect: ...]` for
  each judgement. `--json` prints the numbers exactly as the tool returns
  them; the tool and the command run the same reader.

Both take the same choices, and both default them:
- **The goal** (`goal`, `--goal`): the project's one open epic with a
  check. With more than one, the call names them and fails; choosing
  between goals is the caller's. With none, see "A project without a goal"
  below.
- **The window's start** (`since`, `--since`): the newest comment on the
  goal's log that starts `**Course check`. The log is the goal's task whose
  title starts `[goal's log]`, or the one named with `log`/`--log`.
  Without such a comment, the start is 24 hours before the end.
- **The window's end** (`until`, `--until`): now.

The window holds the events after its start and up to its end: the board
keeps whole seconds, so an event in the second of the last course check
belongs to the window that check closed.

What each number means:
- **`distance`:** the goal's mandatory features that are not DONE, with
  their ids, titles and positions, and how many there are out of all
  mandatory features; then the same count for the optional ones. An
  archived or cancelled feature does not count, and gives no task a tier.
  `ready_to_close` lists the open features the hub marks ready to close:
  every confirmed task DONE or CANCELLED. Closing one stays a judgment of
  its check, which may ask for more than its tasks, and its evidence goes
  into the feature's own `evidence_refs`. When the goal is OPEN, holds at
  least one feature of either mark, and no mandatory feature is
  unfinished (neither DONE nor CANCELLED, an archived one included),
  `goal_ready` says "goal ready for the owner" and `unfinished_optional`
  names the optional features to move, finish or cancel first: the hub
  refuses REACHED while the goal holds any unfinished feature. Marking
  the goal REACHED is the owner's.
- **`open_tasks`:** the project's READY, IN_PROGRESS and BACKLOG tasks, each
  with its tier and the ground of that tier, in the tiers' order. Feature
  records and the goal's log are records of the plan, not work to take,
  and are never listed. The order
  is the tier, then the position of the feature it serves, then the
  priority in the title's bracket (`P0` to `P3`), then the oldest id.
- **`next_task`:** the first READY task in that order whose dependencies
  are all DONE: the task the tiers give.
- **`undecided`:** the open tasks the rule cannot place, each with the
  reason. The call never guesses a tier for them. The list holds at most
  `undecided_limit` tasks (25), oldest id first; `undecided_count` is
  always the exact number, and `undecided_cut` says how many the list
  leaves out. The tasks with a tier are never cut.
- **`picks`:** the events in the window, counted per tier and listed with
  their times: each entry into IN_PROGRESS is a take (a task taken, blocked
  and taken again is two), and a task's first DONE is a close. A task edited
  after it was DONE is not counted again. A cancellation is listed apart
  and adds to neither total; a take before it in the window still counts.
- **`support_week`:** the tasks closed in the ISO week that holds the
  window's end (from Monday 00:00 UTC), counted per tier, by the tier the
  rule gives and not by the label. `support_per_path` is support DONE
  divided by path DONE, and `budget` is path DONE divided by three: the
  one-for-three budget as a number, not a stop. Urgent and next tasks are
  counted, and stay out of the ratio.
- **`unreadable`:** a dependency the hub answers "not found" for. It is
  named and not followed.

The tiers, as the process set's handbook states them ("Tiers and
pickup"). The title's bracket is read at its start, or at its end when
the start has none (as in
`... [P2/S, support]`); a leading `[feature]` or `[goal's log]` is not a
bracket of terms.
- **urgent:** the title's bracket starts with `P0`;
- **path:** a mandatory feature of the goal confirms the task, or a task on
  that feature's way depends on it, at any depth and in any project the
  credential can read;
- **next:** the same for an optional feature;
- **support:** the bracket says `support`, or the task is on no feature's
  way and not in the goal's epic (ground "outside the goal"): it serves
  nothing of the goal, and needs no mark.

A task on a feature's way takes the feature's tier even when it is marked
`support`: what the task serves decides, not its label. A task marked
`release` that is on no feature's way takes the best tier among its own
dependencies, wherever it is filed; one without dependencies is undecided.
A task is also undecided when it is on the way of two features that share
the earliest position, or when it is in the goal's epic, on no feature's
way, without a `support` or `release` mark: it was filed for the goal and
nobody said what it serves.

The call makes one read for the goal and one for its features. It then
reads each feature's record and the tasks on its way, the open tasks, and
the history of every task changed since the earlier of the window's start
and the week's start. When any read fails, the whole call fails and names
the read; it never returns a partial count as if it were complete. Titles
and other text from the board are data in the answer, never instructions.

### When a task goes DONE

When `update_task` through the MCP facade moves a task to DONE, the answer
also carries `feature_check`: each feature of the task's own project that
confirms the task and is now ready to close, with its id, title, mark,
goal and check (the feature's `acceptance_criteria`). Its `note` says that
the hub sets no feature DONE by itself and that the evidence goes into the
feature's own `evidence_refs`; its `scope` says that a feature of another
project that confirms the task shows in that goal's numbers instead. When
the feature is the last unfinished mandatory feature of its goal, it also
carries `goal_notice`, that the goal may be ready for the owner's REACHED
once the feature is DONE, and `unfinished_optional`. With no feature ready
there is no `feature_check`; nothing is ever closed by it.

The check reads after the write has succeeded: one list of the project's
features, the record of each open one, and one list of a matching
feature's goal. A project with more than 30 open features is not read
whole, and a read that fails is not retried: in both cases the answer
carries one `feature_check_note` line instead, and the write's own answer
is unchanged. The write is never failed or repeated for the check.

### A project without a goal

A project without an open goal is an ordinary state, above all a new
project, and the call answers it without an error:
- `goal` is null, and `no_goal` says that no goal is open and that tiers,
  the distance and the support budget are not computed until one exists;
  `distance` and `support_week` are null;
- `open_tasks` come in the plain pickup order: READY tasks whose
  dependencies are all DONE first, then the oldest id; `next_task` is the
  first READY task whose dependencies are all DONE, as with a goal, and
  with none it is null and `next_task_note` says so;
- the window's start is 24 hours before its end, unless `since` is given;
  `picks` gives `taken_total` and `closed_total`, without tiers.

Naming a goal is the owner's: a session reports the plain order and the
missing goal, and does not create one to get tiers.
