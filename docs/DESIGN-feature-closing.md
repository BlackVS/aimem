# The hub carries a finished task up to its feature and its goal

Status: **proposal**, for the owner's review before any code. Task
01a22ce2-5a6a-7000-92a4-57b14a36b20f. It builds on
[DESIGN-feature-record.md](DESIGN-feature-record.md), the design authority
for the feature record, and on the notice of pull request #426, which tells
a session when a feature is ready to close. That notice leaves the closing
to the session. This design says how far the hub can take the mechanical
part of it.

Three steps hang on an agent's memory today:

1. copying evidence to the feature, because the hub refuses a feature's DONE
   without evidence of its own;
2. setting the feature DONE;
3. bringing the goal to the owner.

One step is a judgment and is never automated: whether a feature's check is
met. A feature whose confirmed tasks are all finished can still be
unfinished ([case 3](#43-case-3-a-feature-ready-to-close-with-only-its-design-done)).
This design therefore closes a feature only when a person has said
beforehand that its task list is all its check needs. That statement is the
mark ([section 6](#6-the-mark-the-task-list-is-complete)).

## Contents

1. [The owner's decisions](#1-the-owners-decisions)
2. [The bounds and the fault model](#2-the-bounds-and-the-fault-model)
3. [What the hub does today](#3-what-the-hub-does-today)
4. [Three cases](#4-three-cases)
5. [Evidence](#5-evidence)
6. [The mark: the task list is complete](#6-the-mark-the-task-list-is-complete)
7. [When the hub closes a feature, and how it is recorded](#7-when-the-hub-closes-a-feature-and-how-it-is-recorded)
8. [After a close: a task reopened or cancelled](#8-after-a-close-a-task-reopened-or-cancelled)
9. [The goal](#9-the-goal)
10. [Across projects](#10-across-projects)
11. [The wire, older clients and the store](#11-the-wire-older-clients-and-the-store)
12. [Increments, and the goal's path](#12-increments-and-the-goals-path)
13. [Left out](#13-left-out)

## 1. The owner's decisions

Each question has a proposal and the alternative the owner may choose
instead. The rest of the document follows the proposals.

- **O1. Automate the close at all.**
  - Proposal: yes, as designed here. The hub closes a feature only when it
    carries the mark ([section 6](#6-the-mark-the-task-list-is-complete)),
    and never sets a goal REACHED.
  - Alternative: no automation. The notice of #426 stays the only help, and
    a session closes every feature by hand.
- **O2. Who may set and clear the mark.**
  - Proposal: whoever holds a write grant on the feature's project, the same
    as for `set_feature`. That the planner sets it (the architect or the
    owner) stays a rule of the process text, as "REACHED is the owner's" is
    today.
  - Alternative: a narrower grant enforced by the hub. That is a change to
    the access rules, which this design does not make.
- **O3. Confirming a task on a feature that carries the mark.**
  - Proposal: the hub refuses the confirmation and names the mark, as it
    refuses any write that changes a marked feature's list, `update_task`
    included, and any reopen of a marked feature (section 6). The planner
    clears the mark first, changes the list, and sets the mark again when
    the list is complete.
  - Alternative: the confirmation clears the mark. That is silent: the
    planner's statement disappears without the planner's word.
- **O4. A confirmed task reopened, or cancelled, after the hub closed its
  feature.**
  - Proposal: the hub does not reopen the feature. The task's write answer,
    and the numbers, carry a notice naming the closed feature. A person or
    the planner reopens it.
  - Alternative: the hub reopens a feature it closed itself, while the goal
    is OPEN and nobody has written the feature since its close. That is a
    second automatic transition with conditions of its own, for a rare case.
- **O5. A close across projects acts under the hub's authority.**
  - Proposal: yes. The mark was set by someone with a write grant on the
    feature's project. A task's DONE in another project then closes the
    feature even when the task's writer has no grant there. The close is
    recorded as the hub's, naming the task by its id only. A consequence
    to weigh: a reader of the feature's project learns from the close's
    evidence which tasks of another project were DONE at the close, since
    a DONE one gets an evidence reference and a CANCELLED one does not.
  - Alternative: the carry needs the task writer's write grant on the
    feature's project, and otherwise leaves the feature to a person.
- **O6. Whether the same-project close gates the goal.**
  - Proposal: no. Feature 2's check does not name it
    ([section 12](#12-increments-and-the-goals-path)).
  - Alternative: the owner changes feature 2's check so that the
    same-project path is on the goal's path. That change is recorded in the
    goal's log.
- **O7. A schema change for the carry across projects.**
  - Proposal: none. The carry and a sweep at the hub's start derive
    everything from the records ([section 10](#10-across-projects)).
  - Alternative: an outbox table and a stored reverse index, in schema 28
    with a one-way migration ([section 11.3](#113-the-store)).

A note, not a question for this design: who may set a goal REACHED is a
write grant today. Making it the owner's alone in the hub would be a
change to the access rules, and it stays outside these bounds.

## 2. The bounds and the fault model

The bounds are the task store's feature record and the routes that write a
task's state. The rules for confirming a task on a feature, and for who may
write a task, do not change.

The fault model covers:

- one hub process;
- writes under revision checks;
- a client that retries a write with its idempotency key;
- an older client that does not know the new field;
- a hub stopped between a task's DONE and the feature's close. The close is
  completed or redone on the next write or start, and never left
  half-recorded.

Two hubs writing one store are outside the model.

## 3. What the hub does today

Every statement here is read from master at 30b076f.

- **A feature is a task row** with `kind = 'feature'` (migration 26,
  `internal/store/store.go`). Its confirmed tasks are its `dependencies`, at
  most 32 (`MaxTaskListEntries`, `internal/store/tasks.go:41`). The schema
  is 27 (`store.go:538`).
- **The feature link is stated whole by every `set_feature` write.**
  `FeatureLink` is in `internal/store/features.go:37-45`, and its
  `validate` takes no field from the stored link.
- **A task write keeps the feature fields.** `Kind` and `Feature` sit beside
  the content, so "a task write replaces the content and keeps them"
  (`tasks.go:150-153`).
- **A feature's DONE needs evidence of its own.** `checkFeatureRules`
  refuses it: "a feature moves to DONE only with evidence that its check
  passes: add an evidence reference" (`features.go:113-118`).
- **The hub computes `ready_to_close`** in the features listing
  (`internal/server/features.go:248-261`):
  - the feature is open;
  - it has at least one confirmed task;
  - every confirmed task is DONE or CANCELLED.
  A confirmed task of another project counts only when the reader may read
  that project (`confirmedFinished`, `features.go:263-291`).
- **There is no link from a task to the features that confirm it.** The
  notice of #426 is composed in the MCP facade. It lists the open features
  of the task's own project and reads each one, and it stops above 30 open
  features (`internal/mcp/featurecheck.go:13`, `withFeatureCheck` at line
  51). A feature of another project is seen only in its goal's numbers.
- **A goal is refused REACHED** while any of its features, optional or
  archived, is not DONE or CANCELLED: "the goal still holds unfinished
  features: … move each to an OPEN goal with set_feature, or finish or
  cancel it, before the goal is REACHED" (`checkGoalFinished`,
  `internal/store/epics.go:180-209`). Any holder of a task-write grant may
  set REACHED.
- **The numbers say "goal ready for the owner"** once no mandatory feature
  is unfinished, and name the unfinished optional ones
  (`internal/procview/procview.go:114`). They are computed by a client
  (`process_numbers`, `aimem process draft`), not by the hub.
- **A history row holds `{task, actor, moved_from}`**, written by
  `writeTask` (`tasks.go:604-645`). `TaskActor.key()` accepts the kinds
  `user` and `admin` as the principal of a retry receipt (`tasks.go:76-91`).
  A third kind already reaches the history: a reservation's recovery writes
  as `{kind: "recovery"}` through `saveReservedTask`
  (`internal/store/task_reservation_recovery.go:134`), with a principal of
  its own (`recoveryPrincipal`, `task_reservations.go:320`).
- **Stores are per project.** A write to two projects is two transactions.
  Within one process, a store's writes are serialized: one connection
  (`store.go:157`) and immediate transactions (`store.go:146-152`).
- **Only the daemon writes tasks.** The store opens so that another process,
  "CLI beside the daemon", may write it (`store.go:149`). But every caller
  of a task-write function is a route handler of the server: `CreateTask`
  and `UpdateTask` in `internal/server/tasks.go:802` and `:851`, and
  `ConfirmFeatureTask` in `internal/server/features.go:145`, and
  `TriageTask` in `internal/server/triage.go:81`. The same holds
  for `SetFeature` and the reservation and team paths, which write through
  `saveTask` or `saveReservedTask`, and those through `writeTask`. The CLI
  commands that open the store themselves (`cmd/aimem/main.go`: meta,
  group, fts-rebuild, drop-project, doc, dedup, the group configuration's
  export and import, budget) write no task. Sync carries no task.
- **The hub runs no reconciliation pass at its start** beyond enabling tasks
  where present.

## 4. Three cases

### 4.1 Case 1: a project on the same hub

This case is narrated, not read from records. It comes from a project of
the same installation whose records this design does not read; the owner
reported it on 2026-11-30.

- A task was closed after its verified result.
- Its feature stayed in BACKLOG, because nothing closes a feature.
- A later attempt to set the feature DONE was refused, because the evidence
  must be in the feature's own `evidence_refs`.
- The goal stayed OPEN until the owner asked.

**Under this design**, the outcome depends on whether the planner had set
the mark.

- *With the mark* (section 6): the task's DONE closes the feature in the same
  write. The feature's evidence is a reference to the task (section 5), so
  the refusal does not arise. If that was the goal's last mandatory feature,
  the goal shows "ready for the owner" in the features listing, the numbers
  and the board's page (section 9). The owner is asked; nothing waits for a
  session to remember.
- *Without the mark*: nothing closes, as today. The #426 notice tells the
  session the feature is ready to close. If the session then sets it DONE
  without evidence, the refusal now names the remedy (section 5).

### 4.2 Case 2: aicrew's feature closed by hand

The record is feature 01a1e56e-4c1f-7000-ba20-f03c0892e060, "[feature] 6.
The cycle is run", mandatory, in goal 01a186a3-12c3-7000-b23d-83d1cad3dad1.

- Its check has two halves: the delivery of one task, and the turn probe's
  record.
- At revision 16 (2026-11-30, 12:13 UTC) its next action named the open
  half: the turn probe of task 01a157ca-8206-7000-9d0d-bb1437b12316.
- That task went DONE the same day.
- At revision 17 (14:05:45 UTC) a user actor set the feature DONE and added
  the evidence by hand in the same write: aicrew pull request 294, the turn
  probe's record.
- With that, every mandatory feature of the goal was DONE. The goal's
  REACHED was then refused while an optional feature was still in it, and
  the architect learned that rule from the refusal (the notice task
  01a22ce0-f051's objective).

**Under this design**, with the mark set when the feature's ten confirmed
tasks were complete:

- The probe task's DONE closes the feature in that write.
- The feature's evidence lists the DONE confirmed tasks, the probe task
  among them.
- The history shows revision 17 written by the actor `hub`, caused by task
  01a157ca at its DONE revision.
- The features listing then says the goal is ready for the owner and names
  the optional features that must be moved, finished or cancelled first.
  The owner learns the rule before trying REACHED, not from its refusal.

One thing would not change. The delivery half of the check was counted by
the owner's decision of that day (comment sequence 862), a judgment that no
task records. Without the mark the hub leaves this feature alone; with it, the
planner has accepted that the task list stands for the check.

### 4.3 Case 3: a feature ready to close with only its design done

The record is feature 01a1e56f-d60f-7000-a643-3b966996ddd0.

- At revision 3 (2026-11-18) it was "[feature] 8. The operator has a seat in
  the product", optional, at position 8 of goal 01a186a3.
- It had one confirmed task, 01a1eefc-02f3-7000-af65-815d15aa2e53: an M
  design, DONE since 2026-11-18 (aicrew pull request 268).
- Its check is a run: "a question raised by a member of a running team
  appears on the board for the operator, and the operator's answer reaches
  that member through the product".
- From 2026-11-18 on it showed `ready_to_close: true`, as it still does
  today, while nothing of the run exists.
- At revision 4 (2026-11-30T14:15:21Z) it was moved to goal
  01a22ccf-3d3b-7000-b9c4-f4ecb31cb54a. Revision 5 made it mandatory, at
  position 4.

**Under this design** the hub does not close it, because nobody would set
the mark on a feature whose list holds only a design. The planner adds the
increments the design names, confirms them, and only then sets the mark.
The design's DONE alone never closes the feature.

**A live instance in this project.** Feature 2 of aimem's goal
(01a1e572-19cf-7000-9037-383ff65323b5) confirms five tasks, and this
document's task is the last of them. Once this document merges, every
confirmed task of the feature is DONE and the feature shows ready to close.
Its check, however, is that two calls equal the architect's hand count
([section 12](#12-increments-and-the-goals-path)), and no task records
that. It is the architect's to run after the merge. This design closes
nothing for it: the feature carries no mark, and the mark does not exist
yet.

## 5. Evidence

**Decision.** At the close, the hub writes the feature's `evidence_refs` in
the same write that sets it DONE:

- It keeps every reference already on the feature.
- It adds one reference of kind `task` for each confirmed task that is DONE,
  with the note "closed by the hub: task DONE at revision N".
- For a confirmed task in another project, the reference names the task by
  its id only, and the note omits the revision: "closed by the hub: task
  DONE". A `task` reference holds a task id and takes no scope
  (`internal/store/taskrefs.go:87-99`), and the hub resolves an id in any
  project. The ground is in section 7.3.
- A confirmed task that is CANCELLED adds nothing.
- Each task carries its own evidence (pull request, CI run), so a reader
  follows the reference to it.

The rule that a feature's DONE needs evidence of its own stays as it is,
for every DONE. The hub's close meets it with the references above.

Two limits:

- **The list holds 32 references.** A feature has at most 32 confirmed
  tasks, so the hub's references fit unless a person has already put many
  references on the feature. If the sum would pass 32, the hub does not
  close. The feature stays as it is, and the task's write answer says the
  feature could not be closed because its evidence list is full.
- **The refusal names the remedy.** A person's DONE without evidence is
  still refused, and the refusal adds: "for a feature whose confirmed tasks
  carry the evidence, set the mark and the hub closes it with references to
  them". The text change belongs to increment I3.

**Rejected: evidence computed when the feature is read.** The feature's
evidence would then change after it closed, whenever a task's evidence
changed. It would also not be in the feature's history, and the delivery
check reads stored records.

**Rejected: copying each task's references onto the feature.** Up to 32
tasks with up to 32 references each cannot fit in one list of 32. A
reference to the task keeps one source for each piece of evidence.

## 6. The mark: the task list is complete

**Decision.** The mark is a field of the feature record:

```json
"tasks_complete": {"by": {"kind": "user", "name": "…"}, "at": "<time>", "revision": 12}
```

`revision` is the feature's revision at which the mark was set. The field
sits beside `feature`, not inside it, for the same reason `Kind` and
`Feature` sit beside a task's content: `set_feature` states the link whole,
and a client that does not know the mark must not drop it. So:

- `update_task` keeps the mark, as it keeps `feature`. The mark is a field
  of `Task` beside `Kind` and `Feature` (`tasks.go:150-155`), and
  `UpdateTask` replaces only the content: `t.TaskContent = content`
  (`tasks.go:579`). A full-replacement write from a client that does not
  know the mark leaves it as it was.
- `set_feature` keeps it. `SetFeature` assigns only the link:
  `t.Kind, t.Feature = KindFeature, link` (`features.go:312`). A
  `set_feature` from a client that does not know the mark leaves it.
- The other path that could strand the mark, `set_feature remove`, is
  refused while the feature has confirmed tasks (`features.go:290-292`).
  The mark needs at least one confirmed task.
- Only the mark's own route sets or clears it.

A client that does not know the mark reads it as an unknown field.
`GET /v1/tasks/{id}` carries `tasks_complete` in the record. The MCP facade
passes the JSON through, so an older facade shows the field as it is, and
an older client's Go types ignore it.

The route and the tool:

- `PUT /v1/tasks/{id}/feature/tasks-complete`, with a body of
  `{"expected_revision": N, "complete": true|false}` and an Idempotency-Key.
- The MCP tool `mark_feature_complete` has the same fields.
- The grants are those of `set_feature`: a read grant to locate the feature,
  and a write grant on its project (O2).

What the mark refuses or changes:

- **A record that is not a feature, or a feature that is DONE or
  CANCELLED:** setting the mark is refused.
- **A feature with no confirmed task:** setting the mark is refused,
  because there is nothing to complete.
- **Clearing the mark** is allowed in every state of the feature, DONE and
  CANCELLED included. Only setting it needs an open feature.
- **Moving a marked feature out of DONE or CANCELLED** (a reopen, by any
  route) is refused, naming the mark: clear the mark first, then reopen.
  Otherwise the reopened feature would still meet the rule, and the next
  carry or the sweep at the hub's next start would close it again, undoing
  the person's reopen. The refusal keeps one rule with no exception: only
  the mark's own route changes the mark. Rejected: the reopen clears the
  mark in the same write and says so in its answer. That works too, but it
  is the silent clearing that O3 rejects, with a second way to lose the
  planner's statement.
- **Any write that changes a marked feature's set of confirmed tasks is
  refused, naming the mark (O3), whichever route writes it.** The list is
  the feature's `dependencies`, which is part of the content
  (`tasks.go:117`), so it is written by `confirm_feature_task` and also by a
  plain `update_task`, which replaces the content whole (`tasks.go:579`).
  The refusal sits where the list is written, in the store's task write: a
  write to a marked feature whose `dependencies`, compared as a set, differ
  from the stored ones is refused. Adding a task and removing one are
  refused alike. A full-replacement `update_task` from a client that does
  not know the mark sends the list back unchanged, so it passes. Either way
  the planner clears the mark, changes the list, and sets the mark again.
- **A write that changes a marked feature's `acceptance_criteria` is
  refused**, naming the mark, in the same place and by the same rule. The
  acceptance criteria are the feature's check
  ([DESIGN-feature-record.md](DESIGN-feature-record.md), section 2), and
  the mark says the list is all that check needs. An unchanged replacement
  passes. Only the list and the check are held: the title, the objective
  and the other fields of a marked feature stay free to write.
- **Moving a marked feature to another goal (`set_feature`):** the mark is
  kept. The list did not change.
- **Removing the feature with `set_feature remove`:** this is already
  refused while it has confirmed tasks (`features.go:290-292`). A record
  without confirmed tasks cannot carry the mark.
- **Setting the mark when the list is already finished:** the hub closes
  the feature. When every confirmed task is in the feature's own project,
  the close is in the mark's own write, and the answer shows the feature
  DONE. When one is in another project, the mark's route calls the function
  of section 7.5 after the mark's commit. Either way the answer is the
  mark's committed receipt, and a retry with the same idempotency key
  returns an equal answer. With a confirmed task in another project, the
  receipt shows the feature as the mark's write left it, open and marked,
  and carries the fixed field `close_decided_after: true`: the hub decides
  the close after the mark, and the caller reads the feature for its state.
  A retry runs the function again, which is idempotent. When the feature
  closed, the history shows two revisions: the mark's, by the person, then
  the close's, by the hub. When the function decided nothing because a
  revision moved between its two reads, the feature stays open and marked,
  and the next trigger or the hub's next start decides.

**Rejected: the mark inside `feature` (the link).** `set_feature` states the
link whole, so an older client's `set_feature` would clear the mark. A
separate route also lets the grants or the process treat the mark apart
from the link later.

**Rejected: inferring completeness without a mark** (for example, closing
any feature that is ready to close). Case 3 is the counterexample.

## 7. When the hub closes a feature, and how it is recorded

### 7.1 The rule

The hub sets a feature DONE when all of the following hold:

1. it carries the mark;
2. it is not DONE or CANCELLED, and not archived;
3. its goal is not REACHED;
4. none of its confirmed tasks is open (each is DONE or CANCELLED);
5. at least one confirmed task is DONE. A feature whose tasks were all
   CANCELLED is never closed by the hub: a person decides what it means;
6. its evidence fits (section 5).

The rule is applied in four places:

- in the write that moves a confirmed task to DONE or CANCELLED, to the
  marked features of the task's own project that confirm it;
- in the mark's own write (section 6);
- to features of other projects (section 10);
- at the hub's start (section 10).

The rule reads only the records. Applying it twice gives the same result,
and once the feature is DONE, condition 2 stops it.

### 7.2 One write, one transaction

For a feature in the task's own project, the close runs inside the task's
own write transaction, after the task's row and history are written. Either
both commit or neither does.

That transaction holds one project's store and cannot read another's. So
the write path decides only a feature whose confirmed tasks are all in its
own project. A feature with a confirmed task in another project is left to
the daemon after the commit (section 10), which reads each confirmed task
in its own store. The write path never reads an id it cannot find as
finished, and never as open: it leaves that feature alone.

A client that retries the task's write with its idempotency key gets the
stored receipt. The receipt is the result of the first commit, which
already holds the close, so nothing is closed twice. The notice of section
8 is not part of the receipt: it is derived again for the one who asks
(section 11.4).

A close that cannot be made (a full evidence list) does not fail the task's
write. The task commits, and the answer carries the reason.

Finding the features is one query in the task's store. It filters on
`kind = 'feature'`, which is indexed since migration 26, and on the
`tasks_complete` field, and reads `json_each(body, '$.dependencies')` for
the task's id. This is how `ReadGoalView` and `rejectFeatureDependents`
already read confirmations.

### 7.3 The history

The close is a revision of the feature like any other. Its history row
holds:

```json
{"task": {…the feature, DONE…},
 "actor": {"kind": "hub", "name": "feature closing"},
 "cause": {"project": "aimem", "task": "<task id>", "revision": 7, "via": "write"}}
```

`cause` is a new, optional field of the history row. It names the task
whose write made the rule hold, at the task's revision, and says by which
path the close was made in `via`:

- `"via": "write"`: in the task's own write transaction (section 7.2);
- `"via": "carry"`: after the commit of a task's write in another project
  (section 10);
- `"via": "mark"`: the mark's write triggered the close, whether in that
  write (a same-project list) or right after its commit (a list with a task
  in another project). `task` names the confirmed task with the latest
  DONE;
- `"via": "sweep"`: by the sweep at the hub's start (section 10). `task`
  names the confirmed task with the latest DONE, read from the task store's
  state feed (`task_state_changes`, the `at` of its last move to DONE).

So a reader can tell a close made in the task's own write from one made
later by the sweep.

For a confirmed task in another project, `cause` names the task by its id
only, with no `project` and no `revision`; `via` stays. The ground: the id is what the feature's `dependencies` already show a reader of
that project, and a reader who holds the grant resolves the id to its
project and revision themselves; the revision and the project's name would
be two facts about a project the reader may not read, written into a record
they do read.
For a task of the feature's own project nothing changes: project, id and
revision, as above.

The actor kind `hub` is new, but it is not the first kind beyond `user` and
`admin`: `recovery` is already written to task history (section 3).
`TaskActor.key()` stays as it is. The hub's close writes no retry receipt
of its own, since it is part of a write that has one, or it is derived
(section 10). So `hub` needs no principal.

What each existing reader of a history actor does with the kind `hub`, read
from the code:

- **The board's page** prints the kind and the name as text:
  `esc(a.kind) <b>esc(a.name)</b>` (`internal/server/tasks.html:1070-1073`).
  A close shows as "hub **feature closing**". Nothing branches on the kind.
- **The numbers' reader** (`internal/procview/procview.go:900`) decodes
  only `task` from each change and never reads the actor.
- **The MCP tool `get_task_history`** passes the hub's JSON through
  (`internal/mcp/tasks.go:804`). An older facade shows the unknown kind and
  the unknown `cause` as they are.
- **The team audit export** reads the team lifecycle records, not task
  history. A feature cannot be team-managed, because `set_feature` refuses
  a team-managed record (`features.go:267-276`).
- **verify-delivery** reads only the forge: pull requests, comments,
  commits and check runs. It never reads the hub's history.
- **An older client's Go types** decode `kind` as a plain string and ignore
  `cause` as an unknown field.

That is the plain path of this change: the new kind is shown as text and
otherwise ignored, as `recovery` is today.

### 7.4 Which process applies the rule

**The same-project close is in the store's write path,** in `writeTask`
(`internal/store/tasks.go:604`). Every task write passes through it:
`saveTask` and `saveReservedTask` call it, and every route and every store
function that writes a task calls one of those two. So any writer that
moves a confirmed task to DONE or CANCELLED applies the rule in its own
transaction, whatever the route. The feature's own write, the close, also
passes through `writeTask`. The rule applies only to a record that is a
task, so the close does not call itself.

**The carry across projects and the sweep run in the daemon,** because they
need the registry of every project's store, which a single store's write
path does not hold. The carry is one function the server calls after the
commit of each task-write route:

- the task's create and update;
- the reservation's finalize and the recovery's;
- the team-managed finalize.

Only the daemon writes tasks (section 3). So a task's DONE written by any
route reaches the carry, and no task write bypasses the daemon.

**If a future route forgets the call,** the close it should have carried is
made at the next mark write or at the next start (section 10). That is a
late close, not a wrong one. Increment I4's check includes a test that
lists the task-write routes and asserts that each calls the carry.

### 7.5 Two writers at once

**Within one store, the writes are serialized** (section 3). Take two DONE
writes of two confirmed tasks of one feature. The first commits, with the
close if the rule held. The second runs after it, finds the feature DONE,
and condition 2 of 7.1 stops it. Nothing is written twice.

**Across stores, the carry and the sweep write the feature under its
revision check,** as every feature write is (`TaskConflict`,
`tasks.go:573-574`). Take a carry and the start sweep meeting the same
feature, or two carries from two projects. Each reads the feature, applies
the rule, and writes with the revision it read. The one that loses gets the
conflict, reads the feature again, and finds it DONE. Condition 2 stops it,
and it has nothing to do. A conflict is never an error the hub reports.

**One function decides a feature across stores.** The carry, the sweep and
the mark's step after its commit all call it; the same-project write path
does not, since it is one transaction. It reads every confirmed task's
state and revision, each in its own store, then reads them all a second
time. It writes the close only if the rule held at the first read and
every revision is unchanged at the second; otherwise it writes nothing and
does not retry, and the next trigger decides again. Take T as the end of
the first pass: each task's two reads bracket T, and an unchanged revision
means no write in between, so at T every confirmed task was finished at
once. A task moved after T is the case of section 8.

Without the second read, the carry could read task X DONE while Y is open,
X could then reopen and Y finish, and the carry would read Y DONE and close
a feature whose tasks were never finished together. That state is the one
section 8 handles and the listing marks, so it fails safe; the second read
makes "all finished at once" true instead of argued, at the cost of one
function.

**Rejected: writing the close as the task writer's actor.** The history
would claim that a person set the feature DONE. For a carry across projects
that person may hold no grant on the feature's project.

**Rejected: an `admin` actor named "hub".** `admin` is a credential's
principal, and a reader could take it for an administrator's act.

## 8. After a close: a task reopened or cancelled

**Decision (O4).** The hub does not reopen a feature.

The hub's rule only ever moves a feature to DONE; nothing in it moves one
back. After a close, a confirmed task may still be moved, since task states
have no forced graph (`tasks.go:60`). The case this section is about is one
condition, the same for the notice and for the listing's field: the
feature is DONE, it carries the mark, and one of its confirmed tasks is
neither DONE nor CANCELLED, or every one of them is CANCELLED. Who closed
the feature is not part of it. The mark stays on a closed feature until a
person clears it, and a reopen is refused while it is set, so the
condition needs no history read and no field kept in step with edits. It
also covers a marked feature that a person set DONE while a confirmed task
was open: for the reader it is the same fact, a closed feature whose stated
list is not finished. The condition is evaluated for the one who asks, the
listing's reader or the task's writer, under the rule of section 11.4. A
task write's answer carries the notice whenever the condition holds now,
for its writer, for a marked DONE feature of the task's project that
confirms this task. Nothing remembers which write brought it about: it is
the same condition as the listing's field, read when the answer is made.
When it holds:

- The task's write answer carries a notice naming the closed feature:
  "feature <id> is DONE and this task is now <state>. If the feature's
  check no longer holds, clear its mark
  (`mark_feature_complete` with `complete: false`), then reopen it."
- The features listing shows `done_with_unfinished_task: true` while the
  condition holds now: a task that finishes again makes the field drop.
  The numbers and the board's page show it. Nothing stores it: the listing
  derives it when read from the feature's state, its mark and its confirmed
  tasks' states. Who closed the feature, and at which revision, is in its
  history.
- Both the notice and the field read only what the one who asks may read
  (section 11.4), so neither changes on a write in a project the asker
  cannot read.
- If the goal is already REACHED, the feature cannot be reopened anyway
  (`checkReachedGoalFeature`, `features.go:148-169`), and the notice says
  so.

The notice reaches only the writer of the task's own project. A feature of
another project shows the field in its listing (section 10).

**Rejected (the owner's alternative): an automatic reopen** of a feature the
hub closed, while the goal is OPEN and nobody has written the feature since.
It is a second automatic transition with conditions of its own, for a rare
case, and the notice reaches the same people.

## 9. The goal

**The hub never sets a goal REACHED.** No rule in this design writes an
epic. When the last mandatory feature is closed, by the hub or by a person,
the question goes to the owner in one field that every reader shares.

**Decision.** The features listing (`GET
/v1/projects/{p}/epics/{e}/features`) gains:

- `goal_ready` (true when the goal is OPEN, has at least one feature, and
  none of its mandatory features is unfinished);
- `unfinished_optional` (the ids and titles of the optional features still
  open, which `checkGoalFinished` requires to be moved, finished or
  cancelled before REACHED).

Each place where the owner sees the question reads that one field:

- **the numbers:** `process_numbers` and `aimem process draft` read the
  field instead of counting by themselves. The `GoalReadyLine` text stays;
- **the board's page:** the features view shows a line above the goal's
  features: "Ready for the owner: every mandatory feature is DONE or CANCELLED. Before
  REACHED: move, finish or cancel …", with the optional features named;
- **aicrew's operator seat**, when it exists, reads the same field over the
  same route. The seat itself is aicrew's.

**Rejected: the hub sets REACHED once every feature is closed.** The goal's
check is the owner's judgment, and the task's bound forbids it.

**Rejected: each reader computes readiness itself**, as the numbers do
today. Three readers would hold three copies of one rule, and `checkGoalFinished`
already holds a fourth.

## 10. Across projects

A feature may confirm a readable task of any project (`confirmableTask`,
`internal/server/features.go:163-205`). A task's DONE in project A then has
to reach a marked feature in project B, whose store is a different
database.

**Decision.** After the task's write in A has committed, the hub looks for
marked, open features that confirm the task and that the write path left
alone: those of other projects, and those of A with a confirmed task in
another project (section 7.2). It runs one
query per project store, the query of section 7.2. It decides each feature it finds with
the function of section 7.5, and a close is a write of B's store with the
actor `hub` and `cause` naming the task in A.

- **Grants (O5):** the close needs no grant of the task's writer on B. The
  mark was set under a write grant on B, so the planner of B consented to
  it.
- **A stop between the two writes:** at its start, the hub decides every
  marked, open feature of every project with the same function. A close missed by a stop
  is made then, from the records alone.
- **A carry that fails while the hub runs** (B's store is busy past its
  timeout, for example) is logged with the feature's and the task's ids. It
  is made at the next DONE of any confirmed task of that feature, at the
  next mark write, or at the next start.
- **A feature closed this way is one write of B's store**, so it is never
  half-recorded.
- **Two orders of commit:** if the task in A is reopened before the carry
  to B runs, the rule no longer holds, and B is not closed. The carry reads
  the task's state at its own time.

The notice of #426 stays as it is. A task's writer in A is told only about
features of A, as today. A feature of B sees its close in its own history.

Costs:

- One query per project store for each DONE or CANCELLED of a task. The
  query reads only marked, open features.
- The sweep at start opens every project's store once. At tens of projects
  this is small.

**Rejected (O7): an outbox table and a stored reverse index.** The outbox
would hold, in A's store and in the task's transaction, a row "close B's
features"; a drain would apply it. The index would map a task to its
confirming features. Both are second records of state the stores already
hold:

- each needs schema 28 and a one-way migration, which ends in-place
  rollback for that release;
- the index is a second copy of what the features' `dependencies` already
  say. It is written in a different store from the feature it describes,
  so after a stop between the two writes it disagrees with them, and it
  needs the same sweep to repair it;
- the outbox gives nothing the start sweep does not, inside this design's
  fault model.

**Rejected: the task's writer carries the close itself** (the facade, as
for #426). A client that stops after the task's write would leave the
feature open with nothing on the hub to finish it. That is the half-done
state the fault model excludes.

## 11. The wire, older clients and the store

### 11.1 Routes and tools

| Surface | Change |
| --- | --- |
| `PUT /v1/tasks/{id}/feature/tasks-complete` | new: set or clear the mark (section 6) |
| `POST /v1/tasks/{id}/feature/tasks` | refuses on a marked feature (O3) |
| `PUT /v1/tasks/{id}` on a marked feature | refuses a change to the set of `dependencies` (O3) or to `acceptance_criteria`, and a move out of DONE or CANCELLED (section 6) |
| `PUT /v1/tasks/{id}`, `POST /v1/projects/{p}/tasks`, reservation and team finalize | a DONE or CANCELLED applies the rule (section 7.1); the answer may carry `feature_closed` and `feature_notice` |
| `GET /v1/tasks/{id}`, the features listing | show `tasks_complete`; the listing adds `goal_ready`, `unfinished_optional`, `done_with_unfinished_task` |
| `GET /v1/tasks/{id}/history` | a change may carry `cause`; the actor may be `hub` |
| MCP | new tool `mark_feature_complete`; `update_task` and `list_features` describe the new answer fields |

The OpenAPI document and its parity test change with the new route, in the
same increment.

### 11.2 What an older client sees and sends

- **An older client's full-replacement `update_task`** cannot clear the
  mark: the mark is beside the content, and a task write keeps it
  (section 6).
- **An older client's `set_feature`** cannot clear it either: it is not in
  the link.
- **An older client reads a feature** with `tasks_complete`, a history with
  `hub` and `cause`, and a listing with `goal_ready`. Unknown fields are
  ignored, and an unknown actor kind is shown as text (section 7.3).
- **A newer client against an older hub** gets 404 from the mark's route.
  The tool says that the hub does not know the mark yet. No other write
  depends on it.

### 11.3 The store

**No schema change.** The mark is a field of the record's JSON body. The
rule's query uses the indexed `kind` column and the JSON body, as the
features listing already does. The carry needs no table (section 10).
`cause` is a field of a history row's JSON body.

**Rollback.** An older hub that opens the store reads a marked feature and
drops the unknown field at its next write of that feature. That is
fail-safe: without the mark nothing closes, and a closed feature stays
closed. So the release that carries the mark can be a patch release in the
changelog's sense, and in-place rollback stays possible.

After the upgrade again, the planner sets the mark again on each feature
whose mark the older hub dropped. They learn which ones from the features
listing: a dropped mark shows as a feature with no `tasks_complete`. Their
plan says the feature should carry one. The upgrade notes of the release
that carries the mark say so in one sentence.

**What is sensitive.** No migration is sensitive here, because there is
none. The sensitive surfaces are:

- the task-write routes, which now write a second record (I3);
- the new route and its grants (I2);
- the carry and the sweep (I4).

The owner's alternative O7, the outbox and the index, would add schema 28
with a one-way migration. That would be the sensitive increment, of size M,
and the release carrying it a minor one.

### 11.4 What an answer shows the one who asks

**The rule.** Everything this design adds to an answer is derived for the
one who asks (a reader of a listing, a writer of a task or of the mark)
only from records that asker may read, by the check `ready_to_close`
already uses (`confirmedFinished`, `internal/server/features.go:263-291`).
A condition that needs every confirmed task ("every one is CANCELLED",
"none is open") applies only when the asker may read every confirmed task;
otherwise that branch is not shown. A condition met by one task ("one is
neither DONE nor CANCELLED") is true only on a task the asker may read. So
an asker's answer to the same request never differs by the state of a
project they cannot read. The other sections point here.

**Stored and derived.** Stored results replay as recorded: the task,
`feature_closed`, the evidence-full message, and the mark's receipt with
`close_decided_after` (section 6). Derived notices, the notice of section
8 and `done_with_unfinished_task`, are derived again for the asker on
every answer, a replay included.

**Each answer field this design adds, and how it meets the rule:**

- `done_with_unfinished_task` (the features listing, section 8): derived
  for the reader by the rule, both branches as above.
- The notice of section 8, in a task write's `feature_notice`: derived
  when the answer is made, on a first answer and on a replay alike, for
  the task's writer by the rule, both branches as above, and only for
  features of the task's own project. It is not stored in the receipt. The
  route composes it beside the receipt, as the store's `Coordination` is a
  current projection never persisted (`internal/store/tasks.go:605`) and
  the notice of #426 is composed outside the receipt. It needs the reads
  the listing's field makes (`confirmedFinished`), no others.
- `feature_closed` in a task write's answer: names only features closed in
  that write's own transaction. The write path decides only a feature whose
  confirmed tasks are all in the task's own project (section 7.2), which
  the writer reads, since it holds a write grant there. A close made later
  by the carry or the sweep is never in the answer.
- The evidence-full message (section 5), stored in the receipt beside
  `feature_closed`, not in `feature_notice`: made on the
  same write path, so it reads the feature and tasks of the writer's own
  project only.
- `goal_ready` and `unfinished_optional` (section 9): read only the goal's
  features. A feature's goal is its own epic (`ownEpicGoal`,
  `internal/store/features.go:221`), so they are records of the goal's
  project, which the listing's reader reads. Nothing in them reads a
  confirmed task.
- `close_decided_after` (the mark's answer, section 6): fixed by the
  feature's own list, whether one of its ids is outside the feature's
  project, and never by any task's state. The decision made after the
  commit is not in the answer.
- The mark's answer otherwise is its receipt: the feature as the mark's
  own write left it, which reads only the feature's project.
- The refusals of sections 5 and 6 (a DONE without evidence, a changed list
  or check under the mark, a reopen under the mark, setting the mark on a
  closed feature or on one with no confirmed task, a confirmation on a
  marked feature): each reads only the feature's own record in its own
  project, and none reads a confirmed task's state.

**The stated exception: the hub's own writes.** The close itself, its
evidence references and its `cause` are records, not a view for one asker.
They are written once under the hub's authority (O5), and every reader of
the feature's project reads the same record. For a task of another project
they name it by its id only (sections 5 and 7.3).

## 12. Increments, and the goal's path

**Feature 2's check**, as its record states it (01a1e572-19cf, revision 8):
"an agent gets the next task for an assignee and a draft of the course
check's lines 2 to 5 from one call each, and the results equal what the
architect counted by hand for the same day".

**No increment of this design is on the goal's path.** The check names
none of them, and its two calls exist (`process_numbers`, `aimem process
draft`, #424). What feature 2 confirms is this document. Whether the
same-project close should gate the goal is the owner's question O6. The
default is that it does not.

The increments, ranked for after the goal. None is finer than S.

| # | Increment | Size | Surface | Check |
| --- | --- | --- | --- | --- |
| I2 | The mark: its field, route, MCP tool and OpenAPI entry; the refusals of section 6; `confirm_feature_task` refuses on a marked feature | S | sensitive: a new write route and its grants | tests: set and clear under a revision check and an idempotency key; an older `update_task` or `set_feature` keeps the mark; a confirmation on a marked feature is refused; an `update_task` on a marked feature that adds or removes a dependency is refused, and one that sends the list back unchanged passes; a reopen of a marked closed feature is refused, and clearing the mark on it is accepted; an `update_task` that changes a marked feature's `acceptance_criteria` is refused, and one that changes only its objective or title passes; each refusal of section 6 reads only the feature's own record, so a writer of the feature's project gets the same refusal whatever another project's state |
| I3 | The same-project close: the rule of 7.1 in the task-write transaction, the evidence references, the history `cause` and the actor `hub`, the notice of section 8, the refusal text of section 5; `done_with_unfinished_task` in the features listing | M | sensitive: the task-write routes | tests for cases 1 to 3 of section 4 as fixtures; a retried DONE replays its receipt and closes nothing twice; two DONE writes of one feature's tasks close it once (7.5); all-CANCELLED does not close; a full evidence list does not close and the task commits; a REACHED goal is never written; a closed feature whose mark is cleared, reopened by a person and the hub restarted, is still open; a closed feature whose title a person edited, then a confirmed task reopened, shows `done_with_unfinished_task`; a marked feature a person set DONE with a confirmed task open shows it too; a marked DONE feature in A confirming tasks in A and B, B's task reopened: a reader of both projects sees the field change, and a reader of A only gets the same listing before and after; a writer of A only who cancels the A task gets the same answer whether B's task is DONE or CANCELLED, and a writer who reads both gets the notice when the last DONE task is cancelled; a write whose reply is lost, retried with its key after the writer's read grant on B is removed, returns the same committed task and carries no notice; for the notice, `feature_closed`, `done_with_unfinished_task` and the evidence-full message, a reader or writer of one project gets the same answer whatever the other project's state |
| I5 | `goal_ready` and `unfinished_optional` in the features listing; the numbers read them; the board's features view shows the line | S | ordinary (read paths and the page) | tests on the listing; the numbers equal before and after on the existing fixtures; the page checked in a browser; `goal_ready` and `unfinished_optional` are the same for a reader of the goal's project whatever another project's state |
| I4 | The carry across projects after commit, and the sweep at the hub's start | M | sensitive: a write to a second project's store under the hub's authority | tests: a DONE in A closes a marked feature in B; a hub stopped after A's commit closes B at its start; a reopen in A before the carry leaves B open; a carry and the sweep on one feature close it once, the loser finding nothing to do (7.5); each task-write route calls the carry (7.4); X read DONE with Y open, X reopened, Y finished, and the carry writes nothing (7.5); the mark is the last write, with a finished task in another project, and its first answer and its replay are equal, both carrying `close_decided_after`, and a read then shows the feature DONE; `close_decided_after` depends only on the feature's list, never on a remote task's state |

I2 comes before I3, because the rule needs the mark. I5 does not depend on
either and may come first. I4 comes last. There is no I1: the number was
held by schema 28 in the bounds, which this design replaces with the
derived rule, and which stays the owner's alternative O7.

## 13. Left out

- Any product code. The increments are listed, not filed; the architect
  files them after the owner's review.
- The #426 notice, which stays as it is.
- A change to how a task is confirmed on a feature, apart from the refusal
  on a marked feature (O3), or to who may write a task.
- Who may set REACHED (the note under section 1).
- The operator's seat itself, which is aicrew's.
- Two hubs writing one store.
