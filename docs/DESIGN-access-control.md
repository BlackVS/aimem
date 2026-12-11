# Users, Groups, Project Access, And Tokens

**Historical versions.** The releases this document names are the baseline it
was written against, not the current minimum, which
[client setup](INSTALL-CLIENT.md) and the quickstarts state.

Status: **access foundation and task integration released; console access
management pending (stage 4)**. Foundation: PR #35; task service and page:
PR #39-41, released in v0.4.0; identity directory: PR #52, released in
v0.5.0. Companion to
[Kanban](AIMEM-KANBAN-PROPOSAL.md). Keep the first version small.

The token-model amendments below are merged in PR #56 and #57 and targeted
for v0.6.0; deployment verification remains a separate rollout gate before
further project onboarding. Stage 4 is still pending.
Reuse aimem's built-in HTTPS
listener and bearer-token validation. No authentication proxy, OAuth server,
or separate login service is required. A reverse proxy is optional; if used,
it must preserve each client's Authorization header rather than substitute a
shared admin token. This describes the intended contract, not a verified live
proxy configuration.

## Model

### Token-model amendment (2026-09-21, hub implementation merged in PR #56)

This amendment supersedes the original project-only write-token contract
below. Ordinary tokens have an explicit `scope`: `user`, `project`, or
`read-only`. User-scoped tokens follow the user's current direct/group
grants on each write; adding a grant requires no token reissue. Project
tokens additionally restrict writes to one project instance. Read-only
tokens never write. All modes retain expiry/revocation, enabled-user and
task-enablement checks; task-read visibility is unchanged.

Access schema 2 adds token scope. Existing nonempty project tokens migrate
to `project`; empty-project tokens migrate to `read-only`, never `user`.
Project databases and legacy writer/admin tokens are unchanged. Older
binaries refuse access schema 2; back up the state root before upgrading.

HTTP issuance accepts optional `scope`; when omitted, the old project-or-
read-only interpretation remains. Explicit `user` and `read-only` require
an empty project, and `project` requires a project. Old hubs reject the new
field, so clients cannot accidentally obtain a broader/different token.
`aimem access token-issue-user <user-id> <label> <expiry>` issues a user token;
the existing `token-issue <user-id> <label> <project|-> <expiry>` is unchanged.
Issuance and identity/snapshot responses expose the scope, never secrets
except the one-time issuance response. Identity and task/epic/comment writes
share the same fresh token/grant authorization check, including MCP dispatch.

User-scoped tokens may be issued before any grants exist; they gain no
write authority until granted. Project tokens still require a current grant
at issuance. Renaming preserves project-instance grants; deletion/recreation
does not inherit them. Existing clients can use user tokens through their
per-hub task credential setting. Repository-local project-token overrides
are implemented in PR #57; no secret belongs in tracked `.aimem.json`.

### Repository credential amendment (merged in PR #57)

Run `aimem task-token set` from the configured project root, supplying the
project-scoped token on stdin. The command verifies identity and current
write eligibility before storing it. `.aimem.json` receives only
`"task_credential":"local"`; unknown configuration fields are preserved.
The secret lives under the OS user's aimem state directory, keyed by the
canonical checkout path and bound to project ID, hub name and exact hub URL.
Unix files/directories require owner-only permissions; Windows secrets use
current-user DPAPI encryption. Replacements use a temporary file and atomic
rename. No secret is written into the checkout.

`aimem task-token show-source` reports the selected source and binding without
printing a secret, with the token's label and expiry (live from the identity
answer, which reports them for the caller's own token, or as recorded when
the hub refuses it). `aimem task-token clear` removes the local requirement
and credential, explicitly restoring the existing per-hub task credential.
Without the marker, existing per-hub credentials retain their behavior.
With the marker, missing, unreadable, malformed, mismatched or rejected
credentials are errors; there is never fallback to another credential.
Before using a local override, the client verifies `scope=project` and
`task_write=true` for the configured project. Missing scope on an older hub
is a refusal. Revoked/expired tokens and removed grants therefore fail closed.
Project task enablement remains independently enforced by the hub.

Configure each clone/worktree separately. Moving a checkout, changing its
project or hub binding, or copying the marker to another machine requires
setting a credential there; the marker intentionally prevents fallback.
Correction (project identity from a worktree or subdirectory): a session
in a subdirectory or a linked worktree now takes its project from the
`.aimem.json` that governs it. A subdirectory binds its checkout's
credential. A linked worktree that inherits the main checkout's
configuration is still a separate checkout: when that configuration
carries the marker, task tools in the worktree refuse instead of using
the main checkout's local credential or the per-hub one, and
`aimem task-token set` there asks for the worktree's own copy of
`.aimem.json` first, since a marker-only file would drop the inherited
project pin.
Use these commands and start agent sessions at the configured project root,
as with existing project configuration. Running processes resolve task
credentials on each call; restart the session to refresh its tool listing.
This protects against accidental credential routing, not a hostile process
running as the same OS user. User-scoped tokens remain in the per-hub user
configuration and should have a deliberate expiry appropriate to their
access to all currently granted projects.
Older clients ignore the new marker, so the rollout must upgrade every
participating agent before relying on local selection. The marker is not
an access-control boundary against older or hostile clients; hub token
scope remains the server-enforced boundary.

- **Users** identify people or the owners of agent credentials.
- **Access groups** contain users and simplify assigning several users to projects.
- **Project assignments** allow a user or access group to work on an existing
  aimem project. No new project registry.
- **Tokens** authenticate a user or their agent. Ordinary agent tokens restrict
  writes to one working project; they do not grant more access than their user has.
- **Admin** uses the existing full-access admin token, obtained only directly
  from the aimem host console.

Access groups are separate from existing **knowledge groups**, which organize
shared knowledge. Editing `.aimem.json` or joining a knowledge group cannot grant
permissions. Access-group membership and project assignments are managed by admin.
No nested groups or custom role language in v1.

## Permissions

| Caller | Read tasks | Change tasks |
| --- | --- | --- |
| Admin token, local socket | All projects | All projects; full access to other aimem administration/data too |
| Legacy writer token | All projects | No: task changes need an ordinary or admin token |
| User/agent with project assignment and matching project token | Projects its user holds a grant of either kind on, that the token's scope reaches | Assigned working project, under a write grant only |
| Read-only token | Projects its user holds a grant of either kind on | No |
| Ordinary token whose user holds no grant on the project | No: the project and its tasks answer as not found | No |
| Unauthenticated caller | No | No |

**Task reads follow the project grant** (security audit 2026-10, finding
A-10). An ordinary token reads the tasks, comments, history and epics of a
project only while its user holds a current grant on it, directly or
through an access group, and while the token's scope reaches the project: a
user-scoped or read-only token reaches every project, a project-scoped token
its own. Knowledge reads (recall, the document list, a document), the
project's repository reference, its process reference and process set, and
its skills index and skills set use the same predicate (`CanReadToken`); it
is re-read on every request, so a removed grant refuses the next read. The
admin token, a legacy writer token and the local socket read every
project.

- **Refusals.** A project without a grant answers 404 with the same body as a
  project that does not exist, and a task id in such a project the same as
  a task id that does not exist. The message names both causes and the
  remedy (`aimem access grant`). An id prefix resolves among the tasks the
  caller may read; an ambiguous one names only those.
- **Where they show.** The project list shows only the granted projects. The
  hub's log records each refused task read with the token's user and the
  project, never task content, so an admin sees who needs a grant. The line
  is not rate-bounded. About ten hours after the hubs' upgrade to v0.10.23
  there was one such line in total, on one hub, from a single command, and
  none on the other. A bound per token and project would add state for no
  observed noise.
- **Identity and tools.** The identity route says `task_read:
  granted-projects`, and the MCP task and epic read tools say so in their
  descriptions.
- **Claims.** A personal claim proves a dependency in another project only
  under the same grant on that project.
- **Team mode.** Unchanged: a team conversation reads only the projects the
  team profile is granted, and personal grants never count there. aicrewd's
  peer reads are scoped to the instances a peer is granted.

**A grant is read or write** (access schema 10). A read grant lets every
token of its user (or of its group's members) read the project's tasks,
knowledge, repository reference, process reference and set, and skills index
and set, and write nothing. A write grant also
lets the user- and project-scoped tokens write. A project-scoped token may
be issued under a grant of either kind; whether it writes is decided at each
write by the grant's kind (`DecideWrite`), so raising or lowering a grant
takes effect on the next request without reissuing tokens. Grants made
before schema 10 migrated as write grants. `aimem access grant add --read`
(`PUT /v1/projects/{p}/access/{kind}/{id}?access=read`) makes a read grant;
granting a subject already granted sets the access the request names.

**Team roles** (access schema 11, task 01a263ce-90bf). A user holds the
role architect or reviewer in an aicrew team profile, assigned by the hub
administrator (`team_roles`) or taken for at most 24 hours from the user's
own session (`team_role_takings`). A role grants no read or write: it names
who reviews and who decides in that team, for the team service and for the
hub's later review records. Only the administrator assigns; no peer
operation does. A user takes a role only when the administrator marked it
(`users.may_take_roles`), only with its own live user-scoped token, and only
in an enabled team whose profile grants a live project (one the hub holds
now) the user holds a grant on; any other team answers `team_not_found`,
the same as an unknown one. A team conversation never takes a role. Every
assignment, taking and ending is audited in the existing audit table, and
so is a refused taking (not marked, no such team) and a refused ending (not
the caller's taking); a usage error, such as an unknown role or minutes out
of range, is answered and not audited.

A write requires both a current write grant (directly or through an access
group) and the token's write-project restriction to match the task's actual
project.

**One write decision** (task 01a1dd8c-4919). Every write by an ordinary
token asks `access.Store.DecideWrite(user, token, project instance)`, which
answers one of three:

- **Allowed:** a live user- or project-scoped token of an enabled user whose
  scope reaches the project, and a current write grant.
- **Read-only:** not allowed, but the token reads the project
  (`CanReadToken`): a read grant, or a read-only-scope token with a grant.
- **Hidden:** the token may not read the project, or the project has no
  access instance.

The task, epic, comment and triage writes, the team-session routes, the
reservation owner check, the team-assignment authority and the identity
route's `?project=` all come here; nothing else decides a write.
`Store.Authorize`, which had no caller left outside tests, is removed. Grant
issuance alone asks whether the user holds a grant of either kind.

**An unreadable project answers as unknown.** Outside team mode, every
ordinary route answers a project the caller cannot read exactly as it
answers a project that does not exist, and a task in such a project exactly
as a task that does not exist:

- A Hidden write answers 404 with the unknown project's body; the
  reservation routes answer 404 `task_unavailable`. In personal mode they
  decide the grant and the project before the body and the role, so a bad
  body sent to an unreadable project gets `task_unavailable` too; the
  version check stays first.
- A Read-only write answers 403. The task routes' message names the write
  grant and the writing token it needs; the reservation routes answer
  `grant_denied`.
- `GET /v1/access/identity?project=` answers 404 "unknown project" for a
  Hidden project and `task_write` for the others.
- A task id prefix resolves among the tasks the caller reads, on writes as
  on reads.

`TestUngrantedAnswersAsUnknownOnEveryRoute` walks every pattern in the
ordinary route table with a token that holds no grant and compares the
existing project's answer with an unknown project's. A route that tells
them apart fails the walk unless it is listed here as an exception, with
its reason. There are none.

Two rules sit beside this one and are not exceptions to it:

- **Team mode is unchanged.** A team conversation is refused a project its
  profile is not granted with `grant_denied`, and an ambiguous prefix there
  counts the ids it may not name. aicrew's peer contract depends on these
  answers; `TestTeamModeUngrantedAnswersUnchanged` pins them.
- **The team-session reads need a write grant.** `GET
  /v1/projects/{p}/teams/mine`, the members list and the assignment reads
  serve team members, who act on the project, so they ask `DecideWrite`
  like the writes: a read-grant holder gets 403, and a caller with no
  grant the unknown project's answer.
A user assigned to several projects can have a separate agent token for each.
Removing the user's last assignment to a project removes write access there.
Disabled users and expired/revoked tokens cannot access tasks.

Task comments use the same permissions: all authenticated task readers may read
them; appending requires project write access. Comment authorship comes from the
authenticated caller, using stable user/token IDs for ordinary credentials.
Comments are append-only: no agent and no ordinary role has a comment edit or
delete operation. A person who administers the hub has one exception, the
redaction below, because text that must not be there can be written at any
moment and the operator has to be able to clean it up.

The hub enforces this for HTTP and MCP alike. Request parameters, current
working directory, and task assignment are not authorization. Admin has full
access but still uses normal data-integrity checks such as revision matching.
Task ownership does not grant permissions or lock other same-project agents out.

### Redacting a comment (task 01a22d54-ee2e)

The principle, the owner's of 2026-11-30: the rule that records are only
added to is a rule for agents and for every ordinary role. The person who
administers the hub can remove text that was written by mistake, such as one
project's private data in another project's task comments. The mechanism is
one write with two forms:

- **Redacted:** the body becomes one line, `[redacted by a hub administrator
  (<name>) on <time>; reason: <reason>]`, without the reason when none was
  given.
- **Edited:** the body becomes the line `[edited by a hub administrator
  (<name>) on <time>; reason: <reason>]`, a blank line, and the text the
  person wrote. An edit that leaves no text is refused in favour of the
  redaction.

The comment keeps its id, sequence, author and time, so later comments and
references to its number stay true. The author stays the author of what is
left; the administrator is named in the line, never as the author. The line
is written into the stored body, so every reader sees it: the HTTP API, both
MCP facades, the board's page, the search, and an older client that knows
nothing of the change. Every read also carries `changed` (`form`, `at`, `by`,
`reason`) as a field of its own. The length of what was removed is neither
stored nor shown. The reason is one line of at most 256 bytes; the person is
asked not to repeat what was removed, and can correct the reason with the
same operation.

The same change again writes nothing (same form, same reason, same text).
Each comment is changed in one transaction, so a reader sees the old body or
the new one, never part of either.

**The copies the hub holds, and what the change does to each** (each
project has its own store, so this holds per project):

| Copy | Where | What the change does |
| --- | --- | --- |
| The comment's row | `task_comments.body` | Rewritten in place; `changed` is set (schema v27). |
| The task search index | `task_fts`, row kind `comment`, which keeps its own copy of the text and no comment id | The v27 trigger `task_comments_fts_au` removes the task's index rows whose text is the old body, adds the new body, and puts back any other comment of the task with the same body. An FTS5 `optimize` follows, because a delete leaves the term in the index's segments until they are merged. |
| The comment's retry receipt | `task_requests`, operation `comment`: its result is the whole comment, and its digest is a SHA-256 over the canonical input, the old body included | The result becomes the comment as it now is, and the digest becomes the digest of the body as it now is. A retry with the original key and text then conflicts and inserts nothing; a retry with the body as it now is replays the changed comment. Deleting the receipt instead would let the first retry write the text again. |
| Freed space in the store's file, and the WAL | the SQLite pages: those the change frees, and those earlier deletes and index merges freed, which still hold old text on any store that has lived for a while | After the write, the store's file is rewritten (`VACUUM`) from its live content only, and `wal_checkpoint(TRUNCATE)` copies that into the file and empties the WAL. |

The hub's log carries a comment's id, never its body; the board feed, the
peer reads and the task and epic history hold no comment text.

**The rewrite and its failure.** The index merge, the rewrite and the
checkpoint run after the write has committed, to a bound of their own
(eight minutes) even if the caller goes away, and they run again when the
change is already in place: the same change repeated writes nothing and
completes a removal that was interrupted. When one of them does not finish
(another writer holds the store past its busy wait, the disk has no room,
readers hold the WAL past ten seconds of tries), the change stands and the
answer says that the removed text may remain in the store's file and that
the same change again completes it; it never says that nothing remains.

`VACUUM` may renumber the implicit rowids of `events` and `memories`, which
their external-content search indexes are keyed on, so both indexes are
rebuilt after every rewrite and before the checkpoint, as compaction does
after its own `VACUUM` (architecture review C5). The rewrite and the
rebuild need free disk space of up to twice the size of the project's
store (SQLite's own figure for `VACUUM`). They run on the project store's
only connection (`SetMaxOpenConns(1)`), so every read and write of the
project on the hub waits for their whole time. Measured on a development machine, on a 998 MB store that
is mostly journal (31,400 events): the rewrite alone took 10.9 s, the index
rebuild 73.5 s, and the whole change 85 s, so about 85 s per GB; a hub's
disk decides. The eight-minute bound covers a store of about 5 GB at that
rate, and the command waits ten minutes for each comment. Past the bound,
the answer is the residue answer above.

**What the operation does not reach**, said to the operator in the manual:

- the session journal: a session that wrote or read the comment through MCP
  pushed its tool calls to the hub's `events`, and curation can carry the text
  into memories. No tool removes one journal entry today; memories are
  removed with `forget_memory`;
- the clients' local queues and transcripts;
- the hub's backups, and a second hub the data was copied to. These include
  the copies the product's own upgrade leaves beside the state root
  (`<state root>.backup-<UTC time>`, and `.failed-<UTC time>` after a
  rollback; ADMIN-MANUAL.md, "Upgrades"): the installer keeps the newest
  two, so a copy taken before the redaction holds the text until the
  operator removes it or two later upgrades rotate it out.

**Who may change a comment** (the owner's choice of 2026-12-01). The
operation is a route that takes only the hub administrator's token, the
admin token minted on the hub's host with `aimem token add --role admin`.
The `aimem admin comments` command calls it over HTTP, and the board's page
offers it when the pasted token is that token. The local socket's caller
is the hub administrator for this operation too, as for every other
administrator route (the permissions table above): it is the service's own
user, who can read and write the store's files directly, and a change made
over the socket names "the hub host" as who made it. An ordinary token, a peer's
credential and a team conversation are refused as on every other
administrator route, and no MCP tool offers it, so no agent reaches it
through either facade. The product cannot tell a person from an agent that
holds the admin token: the hub has no person session, and the board's page
takes a pasted token. The boundary is that credential, which stays on the
hub's host and with the person who administers it.

A hub administrator also finds a comment by its id alone: project, task,
sequence, author, time, the body's length and `changed`, never the body. An
ordinary reader does not get this lookup: the reader who may read the comment
already reads it through its task.

**The other kinds of record that can hold such text**, as increments of the
same mechanism:

| Kind | Removable by a person today | Increment |
| --- | --- | --- |
| A task comment | No | This section |
| A task's review record | No | Done with the records (task 01a263fc): the body only, below |
| A task's fields | The fields, with `update_task`; every revision stays in `task_history` | M: a history revision and the task's index row |
| An epic | The fields; `epic_history` keeps revisions | S |
| A document | `update_doc`; `doc_revisions` keeps revisions | S |
| A memory | `forget_memory`; its audit, sources and embeddings are to be checked | S |
| A journal entry | No; only pruning by age and size | M: one entry and its index row |
| A collection record | `col_revisions` keeps revisions | S |
| A team message | No | S |
| A new comment whose body begins like a change line | Not a change: only the `changed` field tells it apart, so a reader of the body alone can take it for one | S: when a comment is added, refuse or mark a body that begins like a change line |

### Review records (task 01a263fc)

A task's review record is the typed record of one review of a pull request:
the pull request's URL, the full commit SHA reviewed, the verdict, the
level, an optional owner-risk line and the body. It is appended only, like a
comment. The hub stamps the writer (user and token), the aicrew team and the
context; any writer field in the request is refused.

| Caller | Writes a record | Reads a task's records |
| --- | --- | --- |
| A member in a team conversation, any role | Yes, for its own verified team, on a task of a project granted to it, also under another's reservation | Yes, under the team's grant |
| A user with a role in the team, personal session, ordinary token | Yes, with a grant on the project, read or write; the project must be granted to the team | Yes, with a grant on the project |
| A user without a role in the team | No: 403 `not_a_team_member`, audited; the row names a `service_id` or `team_id` of the body only when it is registered on the hub, else `unregistered` | Yes, with a grant on the project |
| A user without a grant on the project | No: 404, as the task answers that user | No: 404 |
| A token whose own scope is read-only | No: 403, not audited | Yes, under its user's grant |
| A token scoped to another project | No: 404 | No: 404 |
| The hub administrator | Through `POST /v1/admin/reviews/{rid}/change` only: the body, redacted or edited as a comment's, with the same steps; every call that reaches the record is audited as `task_review.change` with `written=true` or `false`, so a repeat records a change whose first audit was lost, and a failed audit answers 500. `GET /v1/admin/reviews/{rid}` finds a record without its body | Yes |
| The team service, `review.read` | No | Its team's granted projects, with each writer's roles in the team as of the read (docs/DESIGN-AIFORGE-IDENTITY-WIRE.md) |

No route changes or deletes a record for anyone else. A role grants no access
of its own: a personal-session writer needs both the role and the grant.

## Token Management

Preserve the current opaque bearer-token approach: generate a random secret,
show it once, store only its digest. Ordinary token metadata needs a user ID,
label, optional write-project, expiry, and revocation state. Read-only tokens
have no write-project. Never put tokens in task URLs or documents.

Admin manages users, groups, project assignments, and ordinary tokens through
simple admin pages and corresponding HTTP/CLI operations. Issue, list metadata,
and revoke are enough initially; rotation means issuing a replacement and
revoking the old token. No self-service issuance or delegated administration.

**Admin tokens can only be obtained at the aimem host console.** Web/API/MCP
cannot issue, reveal, or promote a token to admin. Existing environment/local
admin-token mechanisms retain their full-access meaning. Admin is not a role
that can be granted through ordinary user/group editing.

Keep the existing token login flow for the UI. User records do not require
passwords, email invitations, SSO, or a new login system in v1.

The normal setup is: admin creates a user, assigns that user or their access
group to an existing project, and issues an ordinary token for that project.
The operator configures the token in the agent's MCP connection or local secure
credential settings. An HTTP-only client uses the same token in its Authorization
header. aimem validates the token and current project access on each request;
the model does not send secrets as tool arguments or choose its own permissions.

## Implementation Boundaries

Baseline v0.3.31 has named writer/admin tokens, but not users, access groups,
project assignments, or expiring project-scoped tokens; see
[tokens.go](../internal/server/tokens.go). The first increment adds those through
[the access store](../internal/access/store.go) and
[admin endpoints](../internal/server/access.go).

Current MCP has two paths: local `aimem mcp` uses stdio and trusts the local
process/socket, with no separate agent login; remote `/mcp` authenticates the
connection with a bearer token. The remote MCP handler also needs to carry
authenticated caller identity into task operations instead of relying on its
shared local API client; see [MCP handler](../internal/mcp/mcp.go). New task
tools use the user's project token behind the scenes; the model does not need to
put secrets in tool arguments.

### Stdio document and collection tools (audit A-9)

The stdio `list_docs`, `read_doc`, `update_doc`, `list_records`, `get_record`
and `put_record` reach the hub named by the checkout's `.aimem.json`, for the
project and groups it declares. Most of their calls go out with the hub entry's
checkpoint token, a legacy writer credential for which the hub checks no project
grant (see Permissions). The repository file alone would therefore choose where
the machine's broad credential is used. Before that credential is used, the
client confirms the pinned project
([docscope.go](../internal/mcp/docscope.go)):

- **With a task credential** (the one the task tools select, see
  [TASK-CREDENTIALS.md](TASK-CREDENTIALS.md)), it asks
  `GET /v1/access/identity?project=<pinned>` with that credential. Only a
  readable answer that names a user confirms the project, and `update_doc` and
  `put_record` also need its `task_write`. A 404 refuses. Any other answer
  refuses too: a refused credential, a server error, a timeout, or a body that
  cannot be read. A project-local requirement in `.aimem.json` does not stand
  for a missing credential when the hub entry holds one.
- **Without a task credential** on the hub entry, the call proceeds, and its
  result says the scope is not confirmed. A machine that keeps only
  project-local task credentials has none on the hub entry, so a checkout
  without the local marker proceeds unconfirmed there, as on a writer-only
  machine. A checkout with the marker whose local credential cannot be used
  (bound to another project, or unreadable) is refused.
- **A group space** carries no grant, so no answer confirms it. A group call
  proceeds when the pinned project was not refused, and its result names the
  group as declared by the repository. So does a project call that also reads
  the declared groups (the default `list_docs`).
- **Every result** names the hub, its URL and the credential used. The first
  use of a hub, project and groups from a checkout is announced, and so is a
  later change of any of them for the same checkout (`doc-scope-seen.json` in
  the state root). Without a task credential that line is the only signal a
  person gets.
- **`list_docs` and `read_doc`** of the confirmed project go out with the task
  credential, through the routes on which the hub checks its grant (the
  knowledge pilot). Group reads, `update_doc` and the records tools keep the
  checkpoint token. The task credential travels only over the strict client
  (https with the entry's pin or CA, no proxy, no redirect followed): the copy
  of the hub entry that carries it is marked `Strict`, and
  `HubConfig.HTTPClient` then hands out that client or, when it cannot be built,
  one that sends nothing.

**Next step.** The hub exposes no route on which an ordinary token writes a
document, or reads or writes a record. Once it does, these tools move to the
task credential entirely, and the checkpoint token is left to the journal push
and the sync it was made for. The first increment is the document write; the
records routes follow. The same client-side scoping still governs the
checkpoint push, the meta writes and the sync pulls, which this guard does not
cover.

Store identity, memberships, and ordinary-token metadata in one hub-local store;
use one authorization function for all task surfaces. Record who changed access
and who changed tasks. Keep IDs stable through display-name changes; project
rename must preserve grants, and delete/recreate must not inherit stale grants.
Admin credentials retain their current host-managed path; do not create a second
writable copy of their secrets in the user store. A lookup failure must reject an
ordinary credential rather than retry it with admin or legacy-writer authority.

Do not sync credentials or access grants through knowledge-group/journal sync.
Do not let a limited token fall through into the existing global writer role on
other API routes. Existing broad credentials need an explicit compatibility path;
this proposal does not claim all legacy aimem data already has project isolation.
Task calls through a trusted local socket must not bypass agent project checks.

## First Delivery

1. Users, access groups, existing-project assignments, and ordinary token issuance
   and revocation, preserving host-console admin access.
2. Shared authorization for task HTTP/MCP operations and small admin management UI.
3. Tests for own-project writes, other-project reads, rejected cross-project
   writes, membership removal, disabled users, expired/revoked tokens, full admin
   access, and refusal to issue admin tokens remotely.

No custom permissions engine, group nesting, separate service-account hierarchy,
federation, or cross-hub identity sync. Auth/storage changes use the repository's
sensitive-surface review gate. This document creates no live users or tokens.

The first implementation increment is the identity/access store, admin-only
management operations, and permission tests. It does not yet add the task board.
Pass criteria: a host-admin credential retains full access; an ordinary token
resolves to its user/project; disabled/revoked/expired access is rejected; and
remote requests cannot obtain an admin token or escalate an ordinary credential.

## First Increment: Implemented Scope And Use

The access store is `access.db` in the hub state root (its own schema version 1).
Existing project database schema and legacy `tokens.json` stay unchanged. An
ordinary token has an `aimem_user_` prefix, an expiry at most 366 days away, and
only its digest is stored. Authentication checks revocation/expiry/user state on
each request. Administration changes and audit records commit together.

The server lazily opens one access-store handle shared by authentication and
management routes and closes it at shutdown. Failed opens are retryable; ordinary
authentication does not create a missing store. Opening an already current schema
does not take a migration write lock. Identity and permission results are not
cached, so revocation and membership changes remain effective on subsequent calls.
Stop the service before replacing or restoring its access database file.

Project grants bind to a generated, host-local `access-id` file in the existing
project directory. It moves on rename and disappears on drop; a newly created
project receives a new identity. This deliberately avoids writable/synced meta
keys. Keep the file with the project when backing up/restoring. A merge does not
transfer the removed source project's grants to its destination; the administrator
must deliberately grant destination access. Access state is not ordinary sync data.

With the updated local service running, use `aimem access` on its host:

```text
aimem access user-add Alice
aimem access group-add Developers
aimem access member add <group-id> <user-id>
aimem access grant add <project> group <group-id>
aimem access token-issue <user-id> agent <project> <expiry-RFC3339>
aimem access list
aimem access token-revoke <token-id>
aimem access user-set <user-id> Alice disabled
```

Use `-` instead of the project to issue a read-only token. `list --json` (the
hub's `GET /v1/access`) returns IDs, membership/grants, token metadata, a
project-instance/name map, and the last 100 audit entries; no secrets or
digests. Without `--json`, `list` prints the same state as tables: per project,
the granted users and groups and the live tokens that can write to it, then the
users with their groups and tokens; disabled users and revoked or expired
tokens appear with `--all`. `access audit` reads the audit through
`GET /v1/access/audit`, filtered by time, actor and action. The project map includes only readable,
existing access identities; unrelated damaged or uninitialized project directories
do not prevent listing users or tokens, and listing does not create identities.
The token issue response displays the secret
once. For direct assignment use `grant add <project> user <user-id>`; `member rm`
and `grant rm` remove the corresponding access path.

After project deletion or merge, use the stored `project_instance` from `list`
with `aimem access grant-rm-instance <project-instance> <user|group> <subject-id>`.
Its admin-only HTTP route is `DELETE /v1/access/grants/{instance}/{kind}/{id}`.
Removal is audited and can be retried. It only removes the specified grant and
does not resolve a project name, so recreating that name cannot target the new
project accidentally. Revoke obsolete project tokens separately by token ID with
`token-revoke`; their metadata and past audit records are retained. Cleanup is
explicit administration, not an automatic cross-database project-delete operation.

Admin HTTP clients use `/v1/access`, `/v1/access/users`, `/v1/access/groups`,
`/v1/projects/{p}/access/{kind}/{id}` and `/v1/access/tokens`; exact bodies and
member/revocation routes are in OpenAPI. `GET /v1/access/identity?project=<id>`
accepts ordinary tokens and reports identity and current task-write eligibility.

This increment does not expose task CRUD, task MCP or a management dashboard.
Ordinary tokens are denied all existing non-public endpoints except identity
inspection, so they cannot use a legacy route or remote MCP as an unrestricted
writer. The next task increment must add explicit route/tool authorization;
eligibility here is not a claim that task operations already exist.
