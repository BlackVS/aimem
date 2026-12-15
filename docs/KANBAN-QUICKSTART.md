# Kanban quickstart

Enable a project's task board, give a person or agent access, connect the
agent's MCP tools, and select the process the agents follow.

The hub needs aimem 0.10.8 or later: step 6 selects the process by its
tag, and `aimem process refresh` in the troubleshooting table arrived in
the same release. Agent machines need 0.6.0 or later, the release that
brought the task credentials of step 4. From 0.10.13 on, a client sends
its task credential only to a hub entry it verifies over https: the
system roots, `--pin` or `--ca-file` (see [client setup](INSTALL-CLIENT.md)).

For a first installation, follow [the general quickstart](QUICKSTART.md)
and [client setup](INSTALL-CLIENT.md).

Examples use `hub.example.com`, local hub name `team`, project `my-project`,
and the installer's default service account `sessiond`. Substitute your
actual values. Keep credentials out of project files and Git.

## 1. Identify the project and open the operator shell

On the agent machine, inside the project directory:

```sh
aimem version
aimem project-id .
```

Use that exact project ID throughout. If it does not exist on the intended
hub yet, the enablement command in step 2 creates it. Do not change an
established project ID just to match this example.

For the following hub-side commands, log in with an authorized SSH key
and switch to the service account:

```sh
ssh root@hub.example.com
su - sessiond
export PATH="$HOME/.local/bin:$PATH"
export XDG_RUNTIME_DIR="/run/user/$(id -u)"
aimem version
aimem health
aimem projects
```

`su - sessiond` above runs from the root SSH shell and needs no `sudo`
package (minimal Debian installations may not include it). The runtime
directory export makes the CLI use the same Unix socket as the systemd
user service: `su` may leave this variable unset, causing the CLI to look
under the state directory instead. Keep these exports in the shell where
you run the remaining hub commands. If you use a
different SSH account, use your configured administrative elevation to
become the service user. SSH keys authorize host login; they are not aimem API tokens.
The local aimem service must be running. Running these commands as root
without switching users can address the wrong state directory or socket.

## 2. Enable Kanban for the project

In the hub-side service-user shell:

```sh
aimem tasks on -p my-project
aimem projects
```

This creates the project's store if absent and enables tasks. There is no
separate `aimem create-project` command. <!-- doc-check: skip -->

Until a process is selected for the project, it is not ready for work: no
member can take a task, workers are announced unavailable and the
coordinator issues no offers. `aimem tasks on` says so at once and prints
the selection command. When the hub already follows a process for another
project, the command carries that process's values, ready to run:

```text
tasks on for project "my-project"
not ready for work: tasks on, process not selected
next step: select the project's process on this hub host; processes this hub already uses:
  as other-project:
    aimem process select https://github.com/BlackVS/aimem.git 0123456789abcdef0123456789abcdef01234567 processes/aimem/manifest.json --ref v0.10.14 -p my-project
  or another process: aimem process select <repo> <tag> [<manifest>] -p my-project
```

Both `tasks on` and `aimem project show -p my-project` end with the
project's readiness checklist: tasks on, the process selected, a user or
group granted, and a live token that can write (its label and expiry).
A project granted only to a team has its writer without a token: the team
writes with its peer credential, and the item names the team.
Each open item carries the command that closes it, with the project filled
in; sections 3 and 6 explain them. The checklist says `ready for work`
when all four are there:

```text
readiness: 2 of 4 open
  [x] tasks on
  [ ] process selected
      aimem process select <repo> <tag> [<manifest>] -p my-project (the next step above names one)
  [x] granted: my-agent
  [ ] a live token that can write
      aimem access token-issue-user --user-name my-agent --label my-agent --expires +90d --output FILE
      or, for this project only: aimem access token-issue --user-name my-agent --label LABEL --project my-project --expires +90d --output FILE
```

The values are the process repository's git URL, a release tag of that
repository (a full 40-hex commit also works), and optionally the
manifest's path in that repository, by default
`processes/aimem/manifest.json`. A process the hub already uses is offered
by its exact commit, with the tag it was selected by as `--ref`, so the
project follows the same version as the others. Turning tasks
on never selects a process; you run the command, and section 6 covers
choosing and verifying one. `aimem project show -p my-project` and
`aimem project list` keep marking the project as not ready, with the same
command, until it has one. Creation through task enablement
is a temporary workaround; explicit CLI and console project creation are
backlogged, with Kanban enablement kept separate. Double-check the ID
first: a typo can create an unintended project.

For a project already listed on the hub, alternatively open
`https://hub.example.com:8440/admin` with an admin
credential, open the project's menu, and select **tasks (Kanban): switch
on**. Enablement is per project; upgrading the hub does not enable new
projects automatically. Existing task-bearing projects are enabled by the
upgrade migration where no explicit setting exists.

The task-page project picker shows Kanban-enabled projects, including empty
boards. Disabling a board removes it from that picker; a direct task/project
link can still read existing tasks.

## 3. Create a user, grant access, and issue a task token

Still on the hub as the service user:

```sh
aimem access list
aimem access user-add --user-name my-agent
```

`access list` prints, per project, who is granted and which live tokens
can write to it, then the users with their groups and tokens.
`--project` and `--user` narrow it, `--all` adds disabled users and revoked
or expired tokens, and `--json` prints the hub's whole document for
scripts. The administration audit is `aimem access audit` (`--since 7d`,
`--actor`, `--action token.issue`).

If the intended user already exists, reuse it instead of creating
another. A user is named by `--user-name` or by `--user-id`:

```sh
aimem access grant add --project my-project --user-name my-agent
aimem access token-issue-user --user-name my-agent --label token-my-agent-laptop --expires EXPIRY_RFC3339 --output my-agent.token
```

Replace `EXPIRY_RFC3339` with a future UTC timestamp such as
`2027-01-01T00:00:00Z`, a date such as `2027-01-01` (midnight UTC) or a
number of days from now such as `+90d`, choosing a lifetime appropriate to
your access policy.
This user-scoped token can write to every currently granted project, including
projects granted later; a long lifetime keeps that evolving authority usable
longer. The `token-` label identifies the credential, not a second user.
A name that matches no user, or more than one, is refused with the names
or IDs that exist. The secret is written **once** to `--output`, a new file
only you can read (or `-` for standard output into a pipe); the printed
result holds the token ID without the secret. Keep the file private and
retain the ID for revocation. If the secret is lost,
revoke that token and issue another; `access list` cannot recover it.

A write needs all of these: tasks enabled, an enabled user, a current
user or group write grant for the current project instance, and a valid unrevoked
token whose scope permits the write. A token alone does not grant write access.
Adding another project grant works with the same user token; no reissue is
needed. Removing access takes effect on subsequent writes.

For an agent that must write only to this project, issue a project token
instead and configure the checkout-local override in step 4:

```sh
aimem access token-issue --user-name my-agent --label token-my-project-laptop --project my-project --expires EXPIRY_RFC3339 --output my-project.token
```

To grant through a group instead:

```sh
aimem access group-add --group-name developers
aimem access member add --group-name developers --user-name my-agent
aimem access grant add --project my-project --group-name developers
```

Tokens are still issued to users, not groups. Use `--read-only` instead of
`--project` in `token-issue` to issue a read-only ordinary token. An ordinary
token reads the tasks, knowledge, repository reference, process and skills
of the projects its user holds a grant on, and no others; a project-scoped token reads and
writes only its own project.

A grant is a write grant unless `--read` makes it a read grant. A read grant
lets every token of the user (or of the group's members) read the project
and write nothing; granting again without `--read` raises it to write, and
with `--read` lowers it, both effective on the next request:

```sh
aimem access grant add --project my-project --user-name auditor --read
```

| Credential | Purpose |
|---|---|
| SSH key | Host administration; not an API credential |
| Admin token | Hub administration and project enablement |
| Writer/checkpoint token (`aimem token add`) | Agent journaling, sync and memory access; cannot write tasks |
| User-scoped ordinary token (`token-issue-user`) | Writes follow the user's live grants; normally configured per OS user and hub |
| Project-scoped ordinary token (`token-issue`) | Writes restricted to one project instance plus live grants; use a checkout-local override |
| Read-only ordinary token (`token-issue` with `--read-only`) | Reads only; never task writes |

Create users, grants and ordinary tokens through this CLI or
the admin API. The access-management console is still planned; the
console's legacy token controls do not replace these commands.

## 4. Connect the agent machine

Return to the agent machine. If the hub is not already configured, first
register it with its separate writer/checkpoint credential:

```sh
aimem hub add team https://hub.example.com:8440 "<writer-token>"
```

Merge the binding into the project's existing `.aimem.json`, preserving
its actual identity, groups and other settings:

```json
{"project": "my-project", "hub": "team"}
```

For the user-scoped token, configure the OS user's credential for this hub:

```sh
aimem hub task-token team "<user-scoped-token>"
```

Paste the real token locally, not into a chat or committed script. The
task credential is separate from the writer credential. It is stored
**per local hub name**, not per project: replacing it changes the token
used by projects bound to that name unless they require a local override.
Two projects can use this same user-scoped token concurrently. Enable tasks
and grant the user access to each; there is no token switching between them.

For a project-scoped token, run from the configured project root:

```sh
printf '%s' "$PROJECT_TOKEN" | aimem task-token set
aimem task-token show-source
```

Here `PROJECT_TOKEN` holds the secret issued for this project. In PowerShell,
use `$ProjectToken | aimem task-token set`. `set` reads the secret from stdin
and validates its project scope with the hub. Only a nonsecret
`"task_credential":"local"` marker enters `.aimem.json`; the secret stays
outside the checkout in protected per-user storage. `show-source` prints
safe metadata and should report `project-local` for this checkout and
`user-hub` in one using the user-level credential.

A missing, expired, revoked or mismatched local credential fails closed;
it never falls back to the broader user token. Configure each clone and
worktree separately. Committing the marker makes setup a requirement for
teammates too. To deliberately restore per-hub selection in a checkout:

```sh
aimem task-token clear
```

Clearing does not revoke the token on the hub. A project-scoped token stays
restricted when its user gains access to more projects; user-scoped tokens
follow those grants automatically. See [Task credentials](TASK-CREDENTIALS.md)
for storage, binding and compatibility details. Upgrade every participating
client before relying on overrides: older clients ignore the marker.

Restart Claude Code, Codex or OpenCode so its MCP process refreshes the
credential and available tools. Ensure aimem's project integration is
installed; merely editing `.aimem.json` does not register an MCP server.

## 5. Verify browser and agent access

Open `https://hub.example.com:8440/tasks`, enter the ordinary token, and
select the project. Ask the agent to list tasks for the same project.
Selecting an epic filters the tasks. Expand **View epic** above the list or
board to read its objective, status and release/milestone target, even when
the epic has no tasks. State and archive filters still apply to its tasks.
The tools include `list_tasks`, `search_tasks` (find tasks by words in
their content or comments), `get_task`, `create_task`, `update_task`,
comments/history and epic tools. `list_tasks` answers "what changed since
my last look" in one call with `updated_since` and `order: updated_desc`,
and `mine: true` lists the tasks assigned to the caller's own user identity.
Its first page also carries `counts`, the number of active tasks in each
state plus the archived and the total, so the board's shape needs no full
listing (`GET /v1/projects/{p}/tasks/counts` over HTTP).
A task or comment id may be given in the short form people write, the
first two groups such as `01a17718-4ca9` (at least 13 characters,
lowercase as written), wherever a tool takes one. The hub resolves it to
the one id it starts on the hub, or, on the reservation tools, in the
project. A prefix that starts two tasks is refused with the matching ids,
so give more of the id. With an explicitly agreed test task,
verify creation and read-back through the agent before assigning real work.

Enabling tools does not install a scheduler. Your process must say which
READY task to pick, how to check advisory dependencies, who claims it,
and what evidence is required for DONE. Updates replace the full task
content and require the revision just read; agents must preserve fields
they are not changing and re-read after conflicts.

## 6. Select process instructions for agents

A project with tasks on needs a selected process before it is ready for
work (section 2). The process injects your handbook, readiness and
completion checklists, templates and required-skill names. The habits
that keep the agents' token use down, starting with English for
everything agents read, are in
[Saving tokens](QUICKSTART-NEW-PROJECT.md#45-saving-tokens).

The process lives in a Git repository, which is separate from the hub:
the hub stores the selection and a copy of the files at the selected
commit, and serves them to members. aimem's own repository carries the
reference set at `processes/aimem/`, the default manifest path. A project
with other rules starts its own repository from a copy of
`processes/aimem` and selects that instead. The hub host must be able to
read the repository, or the set is exported as an archive from a machine
that can (see the manual).

On the hub as the service user, select the reference set at a release
tag of aimem:

```sh
aimem process select https://github.com/BlackVS/aimem.git v0.10.14 -p my-project
```

or your own repository, here with its manifest at another path:

```sh
aimem process select https://example.com/team/process.git v1.4.0 process/manifest.json -p my-project
```

The tag is resolved to the commit it holds now, and the selection is
pinned to that commit; a full 40-character commit works in its place.

Use a release tag of the process repository; without a manifest path the
default `processes/aimem/manifest.json` is used. To replace an existing
selection, also pass `--expect` with the current selection's tag or
commit (`aimem process show -p my-project` names both); re-selecting the
same commit and manifest needs no `--expect`.

On the agent machine, inside the project:

```sh
aimem process show -p my-project
```

Verify the source commit, complete handbook/checklists and required-skill
availability, then restart the session. The hub stores the selection
and the files of that version and serves them to each member under its
grant; the agent machine needs neither Git nor access to the repository.
See the [manifest and cache
contract](ADMIN-MANUAL.md#selecting-a-projects-process-documents).

## Redact or edit a comment

Comments are append-only for every agent and ordinary user. When one
holds text that must not be there (another project's data, a secret, a
personal detail), the hub administrator can redact it, or edit it to
keep the rest. Either way the comment keeps its id, sequence, author and
time, and its body starts with a line every reader sees, for example
`[redacted by a hub administrator (alice) on 2026-12-01T10:38:23Z; reason: another project's data]`.
The reason is optional and shown to everyone: do not repeat what you
remove.

From any machine that reaches the hub's TLS listener, with the admin
token in a file only you can read:

```sh
HUB=https://hub.example:8443
TOKEN="$HOME/.aimem-admin.token"
aimem admin comments find COMMENT_ID... --hub "$HUB" --admin-token-file "$TOKEN"
aimem admin comments redact --reason "another project's data" COMMENT_ID... --hub "$HUB" --admin-token-file "$TOKEN"
aimem admin comments edit --text-file keep.md COMMENT_ID --hub "$HUB" --admin-token-file "$TOKEN"
```

Add `--hub-ca-file PATH` or `--hub-pin sha256-…` when the hub's
certificate is not signed by a CA the machine trusts.

`find` shows where each comment is and its length, never its text.
`redact` and `edit` show the same list and ask for `yes` (or take
`--yes`); without a terminal and without `--yes` nothing changes. Many
ids may be given, or one per line with `--ids-file`. The same command
again writes nothing and completes what a stopped run left, so a batch
that stopped can simply be run again: its report lists the ids changed,
those already so, and those not confirmed.
On the task page, the admin token sees `redact` and `edit` next to each
comment, with the same note; other tokens do not.

The hub removes the text from the comment, its search index and the
stored answer of the request that added it, then rewrites the project's
store file from its live content, rebuilds the project's journal and
memory search indexes, and checkpoints the file, so no copy is left in
the project's database files, including pages that earlier deletes
freed. This:

- needs free disk space of up to twice the size of the project's store
  (`journal.db` under the project's directory in the state root);
- makes every read and write of that project on the hub wait for the
  whole time (the project's store has one connection), the task page and
  the agents' calls included;
- took, on a development machine, 11 seconds for the rewrite alone and
  85 seconds in all on a 1 GB store that is mostly journal; a hub's disk
  decides. The command waits up to 10 minutes for each comment, which
  covers a store of about 5 GB at that rate.

Run a change when no other maintenance of the hub is running (an upgrade,
a backup, a compaction, or any other process that opens the project's
store): a second process with the store open can leave the rewrite or the
checkpoint unfinished.

When a removal step cannot finish (no disk space, the store busy, readers
holding it), the comment is still changed, and the command says that the
removed text may remain in the store file. Fix the cause first (free the
disk space, or wait for the other process to end), because a run again
needs the same space and starts its own wait. Then run the same command
again, which completes it, and check that it ends without that warning. It does not reach the
session journal or memories of sessions that read the text, clients'
local queues and transcripts, the hub's backups, or another hub the
data was copied to; clean those separately. The hub's backups include
the copies its own upgrade leaves beside the state root
(`aimem.backup-<time>`, and `aimem.failed-<time>` after a rollback; see
[Upgrades](ADMIN-MANUAL.md#upgrades)): one taken before the redaction
still holds the text, so remove it once the hub runs well on the
current release. Agents have no tool for
this, and an ordinary token is refused. The hub cannot tell a person
from an agent holding the admin token: keep that token for people.

## Review records

A review of a pull request can be kept on the task it delivers, as a typed
record: the pull request's URL, the full commit SHA reviewed, the verdict
(`READY_FOR_HUMAN_MERGE`, `RETURN_TO_IMPLEMENTATION` or
`REVIEW_COULD_NOT_RUN`), the level (`low`, `medium`, `high`, `max` or
`ultra`), an optional line beginning `OWNER-RISK:`, and the review in
Markdown (at most 64 KiB). The hub stamps who wrote it (the user and the
token), the aicrew team it is for, and whether it was written in a team
conversation (with the member's role there) or in a personal session. aimem
keeps the records and counts nothing: which review a merge needs is the
team service's decision.

Who writes one:

- **In a team conversation**, every member, for the conversation's own team,
  on a task of a project the team is granted. A task another member has
  reserved takes a record: the author holds the task while a reviewer
  writes.
- **In a personal session**, a user who holds the architect or reviewer
  role in the team (`aimem roles` lists them) and a grant on the task's
  project. A read grant is enough: a reviewer needs no write grant. A token
  whose own scope is read-only does not write a record, whatever its user's
  grant.

```sh
aimem task review add --task TASK_ID --pr https://forge.example/owner/repo/pull/42 \
  --head 0123456789abcdef0123456789abcdef01234567 --verdict READY_FOR_HUMAN_MERGE \
  --level high --body-file review.md --key review-42-0123456
aimem task review list --task TASK_ID
```

`--service` and `--team` name the team when you hold roles in more than
one. `--key` makes a retry safe: the same key and record again answer the
first write. Without it every run writes a new record. The MCP tools are
`add_task_review` and `list_task_reviews`. A personal session lists them
when its user holds a team role at the session's start, so a role given or
taken later shows them from the next session. Called by name, they work in
any session, and the hub decides. A team conversation and the hub's `/mcp`
always list them.

Records are never changed or deleted by their writer or by any agent. The
hub administrator can redact or edit a record's body, as for a comment
(above): `aimem admin reviews find|redact|edit RECORD_ID ...` with the same
hub flags. Only the body changes. The pull request, head, verdict, level,
owner risk, writer, team and context stay.

A task holds at most 200 records, and nothing removes one, the hub
administrator included. Past that the task takes no further review (409),
so a merge that needs a new record on it stops; nothing counts falsely.
Continue the work on a new task.

A hub older than review records answers "the hub does not support review
records: upgrade the hub to a release with review records".

## Task sizes

A task can carry a typed size: `XS`, `S`, `M`, `L` or `XL`, or not set. It
is the only size the hub knows. A size written in a title, such as
`[P1/M]`, stays free text and is never read. A task without a typed size
reads as not set, and the upgrade gives no task one.

Triage sets the size, with triage's right. In a personal session that is
a write grant on the project, or the hub administrator's token. In a team
conversation only the coordinator may set it. Triage is refused while a
team manages or reserves the task, so the size is set before a team takes
the task. While the task is held nobody can change the size, a person
included, and that covers raising it too.

```sh
aimem task size --task TASK_ID --size M --revision 3
```

`--revision` is the revision you read (`get_task` shows it). `--size
clear` takes the size away. The MCP tool is `triage_task` with `size`.
`update_task` and `create_task` refuse a size, and an update keeps the
task's size. Each change is a revision in the task's history, with who made
it and when. A hub older than typed sizes refuses the field, and the
command then says that the hub predates typed task sizes.

## Disable, revoke, and troubleshoot

Run these on the hub as the service user when needed:

```sh
aimem tasks off -p my-project
aimem access token-revoke --token-id TOKEN_ID
aimem access grant rm --project my-project --user-name my-agent
```

These are independent actions: disabling tasks stops every task write
while retaining reads; revocation invalidates that token; removing a
direct grant removes that grant, but a group grant may still allow writes.

| Symptom | Check |
|---|---|
| Task tools absent | Enablement on the bound hub, client version, MCP registration; restart the session |
| Task credential missing | Use `task-token show-source` from the configured root; configure the per-hub user token or run local `task-token set` as selected |
| Required local credential fails | Check project/hub binding, expiry, revocation and grant; run `set` with a valid project token, or deliberately `clear` to restore per-hub selection |
| Token rejected | Correct hub, ordinary token, expiry, revocation and enabled user |
| Reads work, writes fail | Tasks enabled, enabled user, current user/group grant and token scope; a recreated project needs a new grant and, for project-scoped tokens, a new token |
| Process context unavailable | Selected manifest/commit, the member's grant on the project (denied) and hub reachability, required files and bootstrap budget; a hub that stores no set for the selection needs `aimem process refresh` on the hub host |
| CLI cannot reach service | Run as the configured service user; export `XDG_RUNTIME_DIR="/run/user/$(id -u)"` and check `aimem health`. If that runtime directory/socket is absent too, inspect `systemctl --user status aimem` |

To plan a goal as features with confirmed tasks, see [Features of a goal](FEATURES.md).

For deployment and API details, see [the administrator manual](ADMIN-MANUAL.md)
and [the access model](DESIGN-access-control.md). Operators upgrading from
v0.5.0 should follow the [token-model rollout checklist](archive/TOKEN-MODEL-ROLLOUT.md)
before enabling more projects.
