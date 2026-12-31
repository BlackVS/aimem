# 09. A simple team: an architect and a worker on one host

This card is the path of [the simple-team quickstart](../QUICKSTART-SIMPLE-TEAM.md):
one command on the hub host records the project, and one command on the
workstation sets up an architect session in Claude Code and a worker
session in Codex, each in its own folder. Both commands run a second time
and change nothing. The card then reads what each session is told at its
start, wires the members' folders again as after an upgrade of aimem, and
takes the worker out and back. The suite starts no client, so the exchange
of messages between the two sessions is not in this card.

Tier: on demand.

## Preconditions

- The hub, the workstation, `<token-file>`, `<skills-archive>` and the
  process repository as in [card 01](01-new-project.md). The process set at
  `<tag>` has the roles `architect` and `worker`.
- Two empty folders on the workstation, `<arch-dir>` and `<work-dir>`. In
  the quickstart they are two clones of the project's repository; the
  commands do not depend on Git, so the card uses plain folders.
- Codex knows aimem's MCP server: `~/.codex/config.toml` has the table
  `[mcp_servers.aimem]`. The client install of aimem writes it; by hand it is
  `codex mcp add aimem -- aimem mcp`. Without it step 9 is refused before it
  writes anything.
- `<task-token-file>` does not exist yet: step 3 writes it.
- Your own terminal for the workstation steps. Step 9 is the operator's
  command, and the local service refuses it to an agent's session.

## Steps

### 1. The skills release is imported (hub)

The process requires skills, and members install them only from the hub.

```sh
aimem skills import --from-archive <skills-archive>
```

```text
"imported":true,"source":"release"
```

### 2. The user is added (hub)

Both sessions reach the task board as this user.

```sh
aimem access user-add --user-name <user>
```

```text
"name": "<user>"
```

### 3. The user task token is issued into a private file (hub)

The workstation stores it once for both sessions.

```sh
aimem access token-issue-user --user-name <user> --label <machine> \
  --expires <expires> --output <task-token-file>
```

```text
"scope": "user"
```

### 4. The project is onboarded with its records (hub)

This is the first of the two commands: tasks, process and grant, then the repository, the review gates and the scope owners.

```sh
aimem project onboard <project> --user <user> \
  --process https://github.com/BlackVS/aimem.git <tag> \
  --repo-kind github --repo-url <repo-url> \
  --external required --reviewer review-bot \
  --scope-owner my-account --scope-owner architect-bot
```

```text
tasks: turned on
process: selected
grant: granted user <user>
token: none issued; user <user> already has one that can write: <machine> (user, expires
repository: recorded, github <repo-url> (host github.com, access write)
review gates: recorded, external review: required, posted from the forge account review-bot
scope owners: recorded, my-account, architect-bot
readiness: ready for work
```

### 5. The same command runs again (hub)

A second run reports what is there and changes nothing.

```sh
aimem project onboard <project> --user <user> \
  --process https://github.com/BlackVS/aimem.git <tag> \
  --repo-kind github --repo-url <repo-url> \
  --external required --reviewer review-bot \
  --scope-owner my-account --scope-owner architect-bot
```

```text
tasks: already on
grant: user <user> already granted
token: none issued; user <user> already has one that can write: <machine> (user, expires
repository: already recorded, github <repo-url> (host github.com, access write)
review gates: already recorded, external review: required, posted from the forge account review-bot
scope owners: already recorded, my-account, architect-bot
readiness: ready for work
```

### 6. A project on Gitea is onboarded (hub)

On another forge only the kind and the URL differ, and the accounts are that forge's.

```sh
aimem project onboard <project-2> --user <user> \
  --process https://github.com/BlackVS/aimem.git <tag> \
  --repo-kind gitea --repo-url https://gitea.example.com/you/my-project.git \
  --external required --reviewer review-bot \
  --scope-owner my-account --scope-owner architect-bot
```

```text
repository: recorded, gitea https://gitea.example.com/you/my-project.git (host gitea.example.com, access write)
review gates: recorded, external review: required, posted from the forge account review-bot
scope owners: recorded, my-account, architect-bot
readiness: ready for work
```

### 7. The workstation adds the hub (workstation)

The next command reads the roles of the project's process from the hub.

```sh
aimem hub add <hub-name> <hub-url> --token-file <token-file> --ca-file <ca-file>
```

```text
hub "<hub-name>" configured
```

### 8. The task tools get their credential (workstation)

The hub gives a project's process only to a credential that may read the project.

```sh
aimem hub task-token <hub-name> --token-file <task-token-file>
```

```text
task credential stored for hub "<hub-name>"
```

### 9. The two members are set up (workstation)

This is the second of the two commands: names, roles, folders, wiring, waking and the permission to write to each other.

```sh
aimem wire -p <project> --hub <hub-name> \
  --member architect:arch:claude-code:<arch-dir> \
  --member worker:work:codex:<work-dir>
```

```text
architect local:arch (claude-code) in
the name is registered: project <project> on the hub <hub-name>, role architect, answers to the person
worker local:work (codex) in
the name is registered: project <project> on the hub <hub-name>, role worker, reports to local:arch
turned on, at most 20 wakes in an hour
acts under local:arch
acts under local:work
permission, written for the whole account. Claude Code: a session may call aimem's send and find without asking
permission, written for the whole account. Codex: a session may call aimem's send and find without asking
Left for you:
- start claude in
when it asks "Hooks need review", choose "Trust all and continue"
- type one line, "check your messages", in that session: a message wakes it only after its first turn
Then check: aimem names list
```

### 10. The same command runs again (workstation)

A second run finds each record as it is and registers nothing.

```sh
aimem wire -p <project> --hub <hub-name> \
  --member architect:arch:claude-code:<arch-dir> \
  --member worker:work:codex:<work-dir>
```

```text
present: project <project> on the hub <hub-name>, role architect, answers to the person
present: project <project> on the hub <hub-name>, role worker, reports to local:arch
on as it was, at most 20 wakes in an hour
permission, present. Claude Code: a session may call aimem's send and find without asking
permission, present. Codex: a session may call aimem's send and find without asking
```

### 11. The names are listed (workstation)

This is the check that the command before asks for; no client has started yet.

```sh
aimem names list
```

```text
the architect of project <project>
the worker of project <project>
No session holds local:arch, local:work.
```

### 12. The architect's session is told its role (workstation)

A client's start hook runs this in the session's folder, and its output opens the session's context.

In `<arch-dir>`:

```sh
aimem session-start
```

```text
aimem: you are local:arch, the architect of project <project>. Reporting to you: local:work.
- You plan with the person, write and assign tasks and review the results. You write no code.
```

### 13. The worker's session is told its role and its lead (workstation)

The same hook in the other folder gives the other role.

In `<work-dir>`:

```sh
aimem session-start
```

```text
aimem: you are local:work, the worker of project <project>. Your lead is local:arch.
- Your lead assigns your work. Start none on your own.
```

### 14. The members' folders are wired again (workstation)

A person runs this after an upgrade of aimem; the installer does not.

```sh
aimem wire --members
```

```text
local:arch (architect of project <project>, active)
local:work (worker of project <project>, active)
A session that is running keeps its old hooks until it is restarted.
```

### 15. The worker is taken out (workstation)

This ends the membership of a worker that moves to a team run by aicrew.

```sh
aimem names disable work
```

```text
local:work is disabled; its claim ended and its history stays
```

### 16. The architect is told that no worker is left (workstation)

A disabled member leaves its lead's start text.

In `<arch-dir>`:

```sh
aimem session-start
```

```text
aimem: you are local:arch, the architect of project <project>. No active name reports to you.
```

### 17. The worker comes back (workstation)

Its name, role, lead and folder are as they were.

```sh
aimem names enable work
```

```text
local:work is active; a session claims it anew
```
