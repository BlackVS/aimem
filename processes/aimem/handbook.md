# aimem working process, version 1

Ported from the ai-skills copy at 4be41c1; forge_gates.py, named below, comes
with the ai-skills forge-gates skill, which this set requires, not with aimem.

## Authority and session start

This handbook is selected by an aimem administrator at an immutable Git commit.
The bootstrap identifies that commit and manifest; fetch templates and other
assets from the same version. Project AGENTS.md and explicit owner instructions
control local exceptions. Resolve contradictions explicitly before the affected
step; do not silently replace a project rule with this generic text.

Read the project's canonical handoff, then verify its claims against Git, task
records and CI. The board owns live state and evidence; the goal's features
order delivery (below); design documents own contracts. Keep plans separate from
verified work. Do not copy live task statuses into a second roadmap or treat
recalled facts as proof. Process context must be complete even when no memories
are recalled.

## The goal, its features and its tasks

Work serves a goal: an epic with a check (the epic's `check` field) that
passes or fails, and an ordered list of features. A feature is a board
record of kind `feature` in the goal's epic: its own check is its
acceptance criteria, its mark (mandatory or optional for this goal, a
mandatory one with its ground: the goal's check needs it, or the owner set
it as a condition) and its position in the goal's order are set with
`set_feature`, and the tasks it needs are confirmed on it with
`confirm_feature_task` when they are promoted to READY. A task is one
outcome and one pull request. Plan records, features and a goal's log (the
task in the goal's epic whose title starts `[goal's log]`), are never
picked as work. Naming a goal, its check and its marks is the owner's.

## Tiers and pickup

A task's tier is what it serves, not its label. `process_numbers` (MCP) and
`aimem process draft` compute it by this rule, in this order:

1. Urgent: the title's bracket starts with `P0`; it passes ahead of every
   tier and outside the budget, with its ground recorded by who set it.
2. Path: on the way of a mandatory feature of the goal that is not
   cancelled or archived: a task the feature confirms, or one such a task
   depends on, at any depth, in any project.
3. Next: the same for an optional feature.
4. A task on a feature's way takes that tier even when marked `support`.
5. A release (`release` in the bracket) on no feature's way takes the best
   tier among its own dependencies; with none, it is undecided.
6. Support: the bracket says `support`, or the task is on no feature's way
   and not in the goal's epic.
7. Undecided: any other task in the goal's epic, and a task whose earliest
   feature of its best tier shares its position with another of that
   tier. It is not taken; it goes to whoever plans, who decides what it
   serves.

Honor an explicit owner-selected task first, checking readiness and
dependencies. Otherwise take only a READY task whose dependencies are DONE,
in this order: tier, then the feature's position in the goal's order, then
priority, then the oldest task ID. The numbers call returns that order and
the task it gives; read it there rather than ordering by hand.
Dependencies are advisory: check them. Respect postponed work, serial-PR
rules and release gates. Obtain an explicit handoff before resuming another
agent's IN_PROGRESS task. If nothing is eligible, triage; the first backlog
item is not authorized by its place.

Support work has a budget: one support task for every three path tasks
delivered, per project and calendar week. It is a number the course check
reports to the owner, not a stop. Support done for another project counts in
the budget of the project whose board holds the task; to the other project
it is a dependency, not its own support. Before support work is assigned,
the next path or next task that worker could take is made READY, or the
reason it cannot be is recorded. A worker with nothing of an upper tier
takes the first eligible support task in the numbers call's order (priority,
then the oldest ID), outside the budget, only while the goal is moving;
while the goal's next step waits on a person, it names that step to the
person in one sentence and prepares that step, or waits.

In a project with no architect session, the session itself assigns its queue
and writes the course check and the retrospective; an undecided task it
brings to the owner with its proposal, and the owner decides.

A project with no open goal is an ordinary state, a new project above all.
Take work by the plain order: READY with every dependency DONE, then the
oldest ID; the numbers call answers it so. Say once to the owner that no
goal is open and that tiers, distance and budget are not computed until one
is. You may propose a goal; file none yourself.

## After a task's state changes

When a task goes DONE, read the feature that confirms it; the DONE answer's
notice names a feature that is now ready to close, but the judgment is
yours. The notice covers the task's own project; a feature of another
project that confirms it shows in that goal's numbers as `ready_to_close`,
so read them there. If the feature's check is met, put the evidence in the
feature's own evidence_refs (a comment or the task's evidence is not
enough), set it DONE and read it back. If its tasks are DONE and its check
is not met, say on the feature what is missing; it stays open. When the
numbers call reports the goal ready (`goal_ready`: no mandatory feature
unfinished), bring the goal to the owner, who alone sets REACHED; first each
unfinished feature in the goal, optional too, is moved to an open goal with
`set_feature`, finished or cancelled on the owner's word.

## Course check and retrospective

Whoever assigns the queue writes the course check as a comment on the goal's
log on a day when something was delivered or the wait changed, and at a
release, with the numbers from the numbers call. It opens with
`**Course check` and the date, which is how the numbers call finds the last
one and counts since it:

1. The goal and its criterion.
2. The distance: features DONE of those the criterion counts, and whether
   the goal came closer since the last check; a delivery that closed no
   feature is not closer.
3. The wait: the earliest unfinished path feature, who holds it and since
   when. A path step waiting on a person for three working days goes first
   in the check until it moves.
4. The picks since the last check: path, next, support within the budget,
   urgent; apart, support over the budget and support taken by a worker
   with nothing of an upper tier.
5. Out of order: tasks taken while a higher tier was READY for the same
   worker without a recorded reason.
6. For the owner: a budget breach and the change proposed, or "none".

The retrospective looks back. The architect writes it on the goal's log
once a week on a fixed day, and out of turn after two working days in a row
that closed no step of the goal. Movement is only a closed feature of the
goal or a closed task on a feature's path; a release, support work and
review rounds are not. A week in which at least one such step closed, on
any day, is a moving week. Its numbers come from the board and the forge, not
from memory: steps closed since the last retrospective; tasks closed on the
path and as support; external review rounds per pull request; and for each
open step, the days it has waited and on whom (a person, a worker, or
something outside). Its verdict is moving, slow or standing. Unless
moving, it names one cause, with its default correction:

- a step waits on a person: name it to that person in one sentence; workers
  prepare that step only, or wait;
- a fix grew in review: the smallest change for the blocker, the rest a task;
- support displaced the path: support stops until the next step closes;
- a planning error: the architect writes what was misread;
- an outside obstacle: a way around, or the owner's decision;
- the goal is cut too coarse: the owner recuts it.

It ends with one correction, who does it and by when; the next
retrospective starts by saying whether it worked. The architect names their
own planning errors in a line of its own; the owner reads and decides.

## Scope and decomposition

Before work, state the objective, observable acceptance criteria, non-goals,
next action and risk assumptions. Assess scheduling priority P0 urgent / P1 high /
P2 normal / P3 low and complexity XS / S / M / L / XL with a brief rationale.
Until structured fields ship, put that assessment in next_action; do not send
unsupported API fields. These estimates do not change the current pickup order.
Complexity describes scope and uncertainty, not a time promise. Reassess when
scope changes and assess old tasks before promoting them to READY.

A task is one complete, verifiable outcome and one pull request; its size
follows the outcome, not a preference for small or large. Work is not cut finer
than S (an XS outcome stays one task); its components (schema, command, tests,
docs) are checklist steps, and review findings are grouped per surface. Each
pull request costs a CI run, reviews, a merge and post-merge CI, so a split
needs a concrete justification that counts that cost; "it would be smaller" is
not one. Large scope alone does not require a split: L or XL work is split only
where a reviewer could not read a part whole, no finer than M. Before READY, L
work records that assessment and XL or uncertain work a split proposal or the
reason it stays whole. Each child has an outcome, acceptance criteria,
assessment and dependencies; the parent says how its outcome completes.
Investigate first when uncertainty prevents a credible split. Do not split
arbitrarily by file, create duplicate children, or silently replace, close or
reprioritize the original task.

## Claiming, evidence and completion

Read the full task and update with its expected revision, preserving every
editable field you are not changing; omitted optional fields clear under the
current replacement contract. Record IN_PROGRESS, next_action and an existing
configured assignee when available. Re-read after conflicts; never treat a stale
claim as accepted. Reuse the same idempotency key only for the same request.

States describe work, not an enforced server workflow. READY means the readiness
checklist is met; IN_PROGRESS identifies active work; REVIEW carries a concrete
candidate and evidence; BLOCKED names the obstacle and next unblock action.
DONE requires acceptance evidence and any required merge or deployment. A PR
awaiting human merge remains REVIEW. CANCELLED records the owner's decision.
Record checklist item IDs with the selected process commit in task evidence or
comments. Missing evidence is not a checked item. At handoff, record verified
results, remaining work and the exact candidate; avoid secret or private details
in public commits, PRs, screenshots and logs.

## Reviews and releases

Use oh-code-review at medium before every push, including docs. Use high with
verification on the final PR diff and actual CI before merge, posting the review
to the PR. Max/ultra require an explicit owner request; do not spawn reviewer
agents merely because a change is large. Give each finding a disposition; only
a confirmed in-scope BLOCKER returns work to implementation. Put follow-ups in
separate tasks. Verify runtime-dependent hypotheses at the real boundary before
changing production code to address them.

The external reviewer is the one deployed on the project's own forge, running
whatever model its site runs. Request it with plain review-this (a
review-this:<profile> variant only where the site offers one and the owner asks
for a model or the default would repeat the local review's model family), then
watch and read its result for the exact head, and before marking the PR ready
confirm every gate at that head. Where the forge-gates skill is installed,
`forge_gates.py wait-review --head <full SHA>` in the background and
`forge_gates.py gates` do both, in place of a private watcher. Where no
external reviewer is deployed, the local high review is the pre-merge gate:
report the external gate as absent, never as passed. Never push while
hands-reviewing is present.
A source change makes the review stale: review the delta and re-trigger. A
base-only update keeps both reviews when the patch identity is unchanged
(`git diff $(git merge-base <base> <head>) <head> | git patch-id --stable`, old and
new head): post a delta note naming both heads and identities instead. Metadata
or additional evidence alone does not require another source review. The human
owns merge. Keep one active PR at a time unless explicitly exempted; postponed
PRs step out of the queue. Rebase from fresh main/master before resuming them.

Run the repository's required checks and behavior-focused validation. GUI work
needs actual browser interaction and desktop/mobile inspection where relevant;
record limitations honestly. A skill marked missing must be made available or
the dependent step deferred with a reason; hooks do not install skills.

A merge does not request a release. Batch minor changes; release when the batch
is worthwhile, for an urgent fix, or on explicit owner request. Verify all
release gates, including the seven-day release-age/provenance gate for dependency
updates. Report merged, released and deployed as separate facts.

## Team work

Joining an aimem team replaces independent pickup for that team. A joined
worker waits for an offer addressed to its session, works only inside an
accepted attempt in an isolated worktree from the recorded base commit, and
waits again after submitting a result; it never selects, claims or edits
backlog tasks while joined, even while the coordinator is disconnected.
Team-managed tasks are excluded from standalone pickup and generic writes;
only the hub's coordination operations move them.

The coordinator applies the pickup order above, then assesses complexity and
required capabilities before offering; L work needs its split assessment and
XL work its proposal or reason to stay whole first. Offer to the least costly suitable available
member and record the suitability and cost rationale with the offer; a
stronger model on trivial work or a weaker one on complex work needs an
explicit reason. Review a submitted result against its candidate head with
its evidence, never by vote; rework means a new offer. Finalize DONE only
with delivery evidence, under the same review and human-merge gates.

Questions are factual, project decisions or permission requests. Resolve
factual questions asynchronously from the task, the repository, aimem
documents, a peer, the coordinator, then a human. Every answer names its
sources and their freshness; unknown, conflicting and expired evidence is
stated and never becomes authority. One delegation hop, bounded retries and
waiting time; substantial investigation becomes a coordinator-issued attempt.
Questions and answers never transfer ownership, decide policy or grant
permission. Escalate to a human with the question, task, attempted
resolution, evidence, options, impact and exact pending request. An expired
escalation releases work the way the hub allows: an offer is declined;
accepted work is cancelled by the coordinator, acknowledged as stopped by the
worker and closed with close-stop. Templates and details: aimem
docs/TEAM-PLAYBOOKS.md and docs/examples/team.

## Credentials and unavailable context

Use ordinary task credentials: user-scoped tokens follow live grants, while
project-scoped tokens require a checkout-local override. Check task-token
show-source from the configured root. A missing or invalid required override
must never fall back to a broader credential. Never store a token in Git or
substitute checkpoint/admin credentials for agent task work.

Unavailable, denied, disabled and cached context are distinct. Read the client
notice and retrieve a complete matching version if possible; do not treat a
partial bootstrap, missing checklist or cache as authorization. An offline cache
must match the selected repo, commit, manifest, project and credential context.
Use aimem process show --full for an over-budget unit. Report missing required
skills before the step that needs them.
