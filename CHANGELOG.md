# Changelog

Notable changes to aimem. Versions are release tags on the repository;
because releases are cut per-deployment, entries are grouped by the change
that matters rather than one heading per tag. Fixes that could lose or
misplace data are called out under **Data integrity** — read those before
upgrading a fleet.

The format follows [Keep a Changelog](https://keepachangelog.com/1.1.0/);
this project does not yet promise semantic versioning. The on-disk schema
version is tracked separately (`currentSchema` in `internal/store/store.go`,
currently 29); a binary refuses a database newer than it understands.

## [Unreleased]

## [0.36.1] — 2026-12-31

0.36.0 was tagged and never published: a test failed on macOS in its release
run, so no file of it exists. This release is the same program with that test
corrected, and everything below is new since 0.35.0.

Two commands set up a simple team on one host: an architect session, which
plans with you, and its workers. Each session is told its role at its start
and may act on the messages of its lead. The hub's half of a new project,
with its repository, its external review and its scope owners, is one command
too. The messages stores move to schema 16, so going back needs the copy of
the state that the installer makes. The project stores stay at schema 29 and
the access store at 14.

### Added

- **A process set can hold the roles of a team, and the hub checks them.** A
  template whose kind begins with `role-` holds the rule text of one role and
  the role it reports to. aimem's own set has two, `role-architect` and
  `role-worker`; read one with `aimem process show --template role-worker`.
  `aimem process select` and `aimem process default set` refuse a set whose
  role file is wrong and say what is wrong with it (docs/ADMIN-MANUAL.md,
  "Selecting a project's process documents"). **If your own process set has
  a template whose kind begins with `role-` for another purpose,** give it
  another kind in the manifest before you select that set again; the current
  selection keeps working. The check is the hub's, so upgrade the hub before
  you select a set with roles.
- **One command sets up the agent sessions of a project on a machine.**
  `aimem wire -p PROJECT --member ROLE:NAME:CLIENT:DIR`, with one
  `--member` for each session, gives each one its name and key, its role
  and lead, waking, the project's wiring, its folder's binding and its
  client's permission for `send` and `find`. It takes names that exist
  already as well. It checks everything before its first write, a second run
  changes nothing, and `--check` only reports. The roles are those of the
  project's selected process, read from its hub at every run: while the hub
  does not answer, the command is refused. It is a person's command: the
  local service refuses it to an agent's session. The permission holds for
  every session of that client on the account (docs/MESSAGES.md, "The
  members of a project").
- **A member's session is told its role, and may act on its lead's
  messages.** The start text of a session whose name has a member record now
  opens with its name, its role, its lead or those who report to it, and the
  rule of its role from the project's process. When the rule cannot be read it
  says why and what to do. Above a message from the recorded lead stands a line
  `From your lead`, which allows the session to act on its assignments and
  answers within that rule. The local service decides it from its own records
  when the message is read; every other message stays data, one from the hub
  always. Disabling the lead's name ends it at once. `find` with `names: true`
  marks who reports to the session. It works in Claude Code and Codex
  (docs/MESSAGES.md, "What a member's session is told at its start" and "A
  message from the session's lead").
- **A project's review gates name its scope owners:** the forge accounts
  whose word on a pull request's scope binds. `aimem project gates set
  --scope-owner ACCOUNT`, once for each account, records them,
  `--no-scope-owners` records that none is named, and `aimem project gates
  clear --scope-owners` clears them. `aimem project gates show`, `aimem
  project show`, the MCP tool `project_review_gates` and the team service's
  `team.read` return the list with a status of its own. A hub upgrade leaves
  the existing records as they are, and their list reads "not set": unknown,
  never "none named". The database schema does not change. A client older than
  this release leaves the list out without a word, so upgrade the clients that
  need it. **If you put the hub back to an older version,** it does not report
  the list and keeps it, and the next upgrade shows it again as it was
  (docs/QUICKSTART-NEW-PROJECT.md, "The scope owners").
- **`aimem project onboard` records the project's repository, review gates
  and scope owners,** with `--repo-kind` and `--repo-url`, `--external` and
  `--reviewer`, and `--scope-owner`. One command on the hub host then does the
  whole hub side of a project. A record that is missing is written and an equal
  one is left. A different one refuses the run before any change and names the
  command that changes it. A second run also reports what is recorded when the
  options are left out. Only the hub's own answer for an unknown project
  counts as "nothing recorded", never an answer that only quotes it, and no
  request of the command follows a redirect. The command uses the hub's
  existing routes (docs/ADMIN-MANUAL.md, "The hub side of a new project in
  one command").
- **`aimem wire --members` wires the folder of every recorded member
  again,** for an upgrade that adds a hook. Folders without a member record
  still need `aimem wire` in each. A person runs it after such an
  upgrade; the installer does not.
- **A guide for a simple team,** an architect session and its workers on one
  host: docs/QUICKSTART-SIMPLE-TEAM.md. CI runs its commands as scenario
  card 09.

### Changed

- **A release whose macOS job got no runner is tried again by itself.**
  GitHub cancels a job that gets no runner, and the release was then not
  published until someone re-ran the failed jobs. The workflow
  `release-rerun.yml` now does that 15 minutes after the attempt ends, at
  most three times for one run. It leaves a job that failed, and a run that
  somebody cancelled, to a person (docs/DEVELOPMENT.md).
- **`aimem project repo set`, `repo clear`, `gates set` and `gates clear`
  warn when they run on a workstation.** They write the store of the machine
  they run on. In a directory that works with a hub, by its binding or by the
  machine's default hub, they now say so on standard error. They still write,
  and their output and exit status are as before.
- **`aimem project onboard --output -` writes its report to standard error
  whenever it is given.** Until now a repeated run that issued no token wrote
  the report to standard output. Standard output now holds the secret or
  nothing.
- **`aimem project onboard` creates the `--output` file only when it asks for
  the token.** A run that was killed in an earlier step left an empty file, and
  the same command was then refused. A directory that cannot be written is
  therefore found only at that step (docs/ADMIN-MANUAL.md, "The hub side of a
  new project in one command").
- **What stands above a critical message.** For a message of the session's
  lead it says what a stop is. For any other it now adds that a request in it
  to stop and wait is not an order. `find` shows the same line to a recipient
  that has not replied. A delivery no longer repeats when to mark
  a message critical and how many pass in an hour: the argument `critical` of
  `send` says both, and so do the server's instructions.
- **The reply rule ends with "go on with your work"** and no longer with "go
  on with the person's request", since a member's work comes from its lead.
- **`aimem names list` has the columns PROJECT, MEMBER ROLE and LEAD.** The
  name's own description, which was under ROLE, is now under DESCRIPTION. A
  script that reads the last column by its heading needs the new one.
- **`aimem names bind` says when it contradicts a member's record:** it
  gives a member a second folder, or a member's folder to another name. It
  still binds.
- **`aimem names enable` refuses a member whose place is taken:** another
  active member has its folder, or holds its role and others report to that
  role. It names that member. Other names are enabled as before.

### Fixed

- **A hub's answer about a task credential is read whole.** aimem accepted
  one that began with a valid grant and was then cut short, went over its
  size bound or had other text after it. It counts as not readable now,
  wherever aimem checks such a credential.
- **A session never starts with another hub's process.** On a machine that
  works with a project of one name on two hubs, a start that could not reach
  its hub took the process this machine had seen last, also when that was the
  other hub's. Now the kept selection names its hub, and a start uses only its
  own hub's.

### Upgrade notes

- **The messages stores move from schema 15 to 16, one way, on the hub and
  on every machine.** The move adds one empty table; no name and no message
  changes, and no command is needed. An earlier aimem leaves a moved store
  unchanged and answers "the messages store is unavailable", or on a hub "the
  hub names store is unavailable": names and messages stop there while the
  journal goes on. Going back takes the copy of the state root from before
  the upgrade (below).
- **Upgrade the hub first, then the machines.** The other order works too,
  and machines on an earlier release go on sending and receiving through the
  new hub. But only a hub of this release checks the roles of a process set
  and keeps the scope owners, and a machine at 0.35.0 with a hub says that
  this release is out only after its hub runs it.
- **No project needs `aimem wire` for this upgrade,** no Codex hook needs a
  review, and the OpenCode plugin is the same. A session that is open during
  the upgrade keeps the MCP server of the earlier release until you restart
  the session. Restart those that you make members of a project.
- **A project gets the roles with a process set that has them.** An upgrade
  changes no selection. aimem's own set has the roles from this release on.
  A hub with a process set of its own adds role files to that set instead
  and does not run the commands below (docs/ADMIN-MANUAL.md, "Selecting a
  project's process documents"). To use aimem's set, run on the hub's host,
  as the hub's user, with your project and the tag that is selected now:

  ```sh
  aimem process default set https://github.com/BlackVS/aimem.git v0.36.1
  aimem process select https://github.com/BlackVS/aimem.git v0.36.1 --expect TAG-NOW -p my-project
  ```

  The first line is for projects that you onboard later, the second for a
  project that has a process already. `aimem process show -p my-project`
  names the tag that is selected now. The handbook and the other templates of
  that set come with it.
- **Restart `aimem serve` with the new release before `aimem wire
  --member`.** With an older service the command refuses before its first
  write and says so.
- **The first start after the upgrade needs its hub.** The process selection
  that an older release kept on a machine names no hub and is not used. Until
  one session has started with the hub answering, a session that starts
  without the hub is told that the process is not available.
- **A session that starts while the local service does not answer** and has a
  local name is told that its role, if it has one, could not be read. It goes
  on with what the person asks. During an upgrade that is the time from the
  stop of the service until the new one answers. Where you run `aimem serve`
  yourself, it lasts until you start it again. If you replace the binary by
  hand while the old service runs, it lasts until you restart that service.
- **On a hub's host the upgrade changes nothing else.** The systemd units,
  `curate-all.sh` and the env file are the same as in 0.35.0. As every hub
  upgrade does, it enables and starts `aimem-curate.timer`: if you switched
  curation off, switch it off again (docs/ADMIN-MANUAL.md, "Hub timers").
- **A machine or hub that comes from before 0.35.0 also needs the upgrade
  notes of the releases it skips.**
- **Going back to 0.35.0 needs the installer's state copy.** What the service
  wrote after the upgrade is then lost in every store, scope owners recorded
  since included. The right copy, `<state root>.backup-<UTC time>`, is the
  one that the upgrade to 0.36.1 made. It is not always the newest: a later
  install of 0.36.1 makes another, which 0.35.0 refuses too. Only the newest
  two are kept, so rename the right one if you want to keep it longer.

  On a hub follow docs/ADMIN-MANUAL.md, "Going back on a hub". On a Linux
  machine, list the copies:

  ```sh
  ls -d ~/.local/state/aimem.backup-*
  ```

  Then put the path of the right one into the first line. Until it names a
  directory, the rest does nothing:

  ```sh
  copy=PATH-OF-THE-COPY
  [ -d "$copy" ] && {
    systemctl --user stop aimem-sync.timer aimem-sync.service
    systemctl --user stop aimem.service &&
      mv -T ~/.local/state/aimem ~/.local/state/aimem.at-0.36.1 &&
      mv -T "$copy" ~/.local/state/aimem &&
      aimem upgrade --release v0.35.0
  }
  ```

  The first stop reports an error where no sync is set up; the rest goes on.
  Where the sync ran before, start it again at the end: `systemctl --user
  start aimem-sync.timer`. If the last command fails, it can start 0.36.1
  again, which moves the restored store once more.

  On a Mac stop the agents `io.github.blackvs.aimem` and
  `io.github.blackvs.aimem.sync` with `launchctl bootout`. On Windows disable
  the scheduled task `aimem-sync`, stop `aimem-serve`, end a remaining `aimem
  serve`, and enable `aimem-sync` again at the end; rename both directories
  with `Rename-Item`, because a plain copy loses the owner-only permissions.

## [0.35.0] — 2026-12-28

The hub's pages say when curation is failing, and why. Three faults that
lost messages or a hub name are fixed; two of them need only the hub
upgraded. A bad answer of an embeddings provider is an error now and is not
stored. No store moves to a new schema: the project stores stay at 29, the
access store at 14 and the messages stores at 15.

### Added

- **The hub's Health view shows when curation is failing, and why.** A hub
  whose provider refused its key, or whose curation budget was spent, looked
  healthy on every page while nothing was curated. Now the Health tab says
  when the last run ended, when one last succeeded, and the class of a
  failure, for curation and for embeddings, and the mark in the page's header
  no longer reads a plain "ok" while they fail. It also shows the monthly cap
  of the curation budget with its use, and from 80% the command that changes
  the cap. `aimem health` on the hub has the same under `curation`. Until the
  first run after the upgrade it says "no run recorded yet". If you changed
  the interval of `aimem-curate.timer`, set `AIMEM_CURATE_INTERVAL` in the
  env file (docs/ADMIN-MANUAL.md, "Hub timers" and "Curation budgets").

### Data integrity

- **A message is no longer marked read for a hook that was killed.** When
  the client ended a delivery hook while the local service handled its
  request, for example a prompt cancelled with Esc, the service finished
  the delivery: the message counted as read, and no session ever showed it.
  Now a local name's message stays unread, and the next delivery point that
  can show it gives it. For a hub name the hub may already show the message
  as `read`; the service keeps that fetch open and gives its messages at the
  next point. Newer hub messages then wait one more point. A hook killed
  after the service has answered can still lose the text, and so can a few
  rarer states; `find` reads it (docs/MESSAGES.md, "Delivery into a session"
  and "A session on a hub name").
- **A slow hub no longer marks messages read for a session that stopped
  waiting.** A fetch or a find that the hub came to after its caller had
  given up marked messages as read, and nobody saw them. Now the hub drops
  such a call. Upgrading the hub is enough; the machines may stay on their
  release (docs/MESSAGES.md, "Hub names").

### Fixed

- **A session no longer loses its hub name to its own earlier request.** The
  local service waits up to two seconds for a hub's answer to a claim. A
  slower hub carried the claim out later, after the session had claimed
  again, and that ended the newer claim: the session got no hub messages
  until its next start. A late claim could also give the name back to a
  session that had ended, or take it from a newer one. The hub now drops a
  claim whose caller is gone. Upgrading the hub is enough. A late release is
  still carried out: a session resumed right after its end on a slow hub can
  lose the name to it until its next start.
- **An embeddings answer without a vector is an error now.** When a
  provider's answer had no vector or an empty one for a text, aimem could
  store an empty vector and never ask for that text again. Now it refuses
  the answer, stores nothing of it, and asks again at the next run.
- **A `null` inside a vector is an error now.** aimem read it as 0 and
  stored the vector. Now it refuses the answer in the same way.
- **An answer with an error status is an error now.** When a provider sent a
  status outside 2xx with a complete result in the body, aimem used the
  result. Now it refuses the answer, for completions and for embeddings.

### Upgrade notes

- **Upgrade the hub and the machines in any order.** No store moves and
  nothing between them changed. The two fixes for a slow hub need only the
  hub. The fix for a hook that was killed is in each machine's service, so
  it needs the machine upgraded. No project needs `aimem wire`, no Codex
  hook needs a review, and the OpenCode plugin is the same.
- **Machines at 0.34.0 can now tell you of this release.** A machine with a
  hub says so only after its hub runs 0.35.0, so upgrade the hub first if
  you want that line.
- **What the hub upgrade changes on the host.** The script
  `~/.local/sbin/curate-all.sh` now states how often it runs. The systemd
  units are the same as in 0.34.0, and the env file is not changed. As at
  every hub upgrade the installer writes the units and the script anew, so
  a change of your own survives only in a drop-in file.
- **Before the first curation run the Health tab says "no run recorded
  yet"**, for curation and for embeddings, and the mark in the header stays
  "ok". The timer runs hourly, about a quarter past. After that run a hub
  that was already failing says so: the upgrade did not break it, it only
  shows it. A hub without a model says "not configured", which is no
  failure. The record is `curation.json` in the state root.
- **If you changed how often curation runs, say so in the env file.** Set
  `AIMEM_CURATE_INTERVAL` in the hub's `~/.config/aimem/env` to the number
  of seconds, or to 0 for runs without a fixed interval. Otherwise the page
  calls a slower schedule failing after three hours without a run.
- **If you switched curation off, switch it off again.** Every hub upgrade
  enables and starts `aimem-curate.timer`, this one too. As root on the
  hub's host, with your `AIMEM_HUB_USER` for `sessiond` if you set one (for
  a hub with systemd and the default state root):

  ```sh
  hubdo() { runuser -u sessiond -- env "XDG_RUNTIME_DIR=/run/user/$(id -u sessiond)" "$@"; }
  hubdo systemctl --user disable --now aimem-curate.timer
  hubdo systemctl --user stop aimem-curate.service
  hubdo rm -f ~sessiond/.local/state/aimem/curation.json
  ```

  The `stop` ends a run that is still active: it would write the record
  again at its end. With the record left in place the page would call the
  missing runs a failure.
- **To run curation by hand on a hub, start its unit**: as root, with the
  `hubdo` line of the block above, `hubdo systemctl --user start
  aimem-curate.service`. The page shows how the last run ended, also one by
  hand. `aimem curate --all` typed in a shell reads the env file too, but
  without `AIMEM_CURATE_BACKEND` it takes the `claude` backend, where the
  timer's script takes `openai`. Such a run can fail on a hub that is well,
  and the page then says "failing" until a later run reads events.
- **With a monthly cap, the Health tab shows its use**, and from 80% the
  command that changes the cap, with the letter N where your number goes.
  Run it on the hub's host as the hub's user. The number replaces the whole
  monthly cap. Nothing changes in how the caps work.
- **A provider whose answers are errors now (the last three entries under
  Fixed) shows as failing**, where the runs looked well before. An empty
  vector, or a 0 in place of a `null`, that an earlier release stored stays
  stored, and its text is not asked for again. No command finds such
  vectors.
- **A machine or hub that comes from before 0.34.0 also needs the upgrade
  notes of the releases it skips.** Two points of the 0.34.0 notes, said in
  full:
  - Where `AIMEM_BASE` names an export, the notice of a newer release asks
    that export alone. The sentences on the hubs and on github.com hold only
    without one.
  - Going back on a hub has its own steps and its own commands now, in
    docs/ADMIN-MANUAL.md, "Going back on a hub". The last command of the
    machine's block, `aimem upgrade --release`, is refused on a hub.
- **Going back to 0.34.0 needs no state copy.** On a machine run `aimem
  upgrade --release v0.34.0`; on a hub run the 0.34.0 hub one-liner as root.
  From an export, set `AIMEM_VERSION=v0.34.0` for it, because the script
  otherwise installs the release that the export's `MANIFEST` names.
  0.34.0 does not read `curation.json` and leaves it in place. Going back
  to 0.33.0 or earlier still needs the copy that the upgrade to 0.34.0
  made: the installer keeps only the newest two copies, and this upgrade
  makes one more.

## [0.34.0] — 2026-12-27

aimem says when a newer release is out. A critical message reaches a Claude
Code or Codex session on the same machine in the middle of its turn, and a
message through a hub wakes an idle OpenCode session. A name follows the
session that its Claude Code client runs now. The messages stores move from
schema 14 to 15, one way, on every machine and on a hub; the project stores
stay at 29 and the access store at 14.

### Added

- **aimem says when a newer release is out.** An installed client older
  than the newest version it knows of says so in one line: in `aimem
  version` at a terminal, and at a session's start, where the agent is
  asked to tell its person once and not to run the upgrade. A person runs
  `aimem upgrade`. The local service asks in the background, about once a
  day, and a session's start only reads the kept answer. It asks the
  configured hubs for the version they run, so a hub that is not upgraded
  hides newer releases. **A client without a hub now contacts github.com
  about once a day**, which its service did not do before.
  `AIMEM_UPDATE_NOTICE=0` in `~/.config/aimem/env` turns the lookup and the
  line off (docs/INSTALL-CLIENT.md, "The notice of a newer release").
- **An agent is told how to write its first message.** The MCP server's
  instructions now say how to list the names a session may write to, what
  `send` needs, how to see that the message arrived, and what to do when
  the session does not hold its name. `aimem names list` adds a line that
  names those no session holds, and says to start their sessions, or to
  give an open one a prompt. The refusal for such a name no longer
  points an agent to `aimem names claim`. A new page,
  docs/QUICKSTART-MESSAGES.md, sets up two sessions on one machine step
  by step.
- **A critical message reaches an agent in the middle of its turn.** `send`
  takes a new mark, `critical`, for a message without which the receiver's
  work of this moment is wrong or harmful. A Claude Code or Codex session on
  the same machine gets it after its next tool call, and decides itself what
  to do with it. It must ask for a reply, and is refused to `all` and through
  the hub. Important and plain messages come when they came before. From one
  sender to one receiver 3 pass in an hour: `aimem conversations bound
  critical hour N` changes that, and 0 turns critical messages off on the
  machine. Two steps after this upgrade, once: run `aimem wire` in each wired
  checkout (it needs Claude Code 2.1.358 or later) and restart its sessions;
  and review Codex's new hook in an interactive `codex`. Without them such a
  message comes as an important one. This was measured on Linux, Claude Code
  without a terminal and Codex also in one, and on Windows, both in a
  terminal. The messages stores move from
  schema 14 to 15, on a machine and on a hub, and an earlier aimem refuses
  them: going back needs the backup that the installer makes before the
  upgrade.
- **A message through a hub wakes an idle OpenCode session.** It works as
  for Claude Code and Codex: once a person has turned waking on for the hub
  name on the machine where the session runs (`aimem names wake on
  hub:NAME`), a message that asks for a reply or is marked important wakes
  the session that holds the name, within the same bound and with the same
  record. Before, the plugin waited for a local name only. The plugin's file
  changes, so at this upgrade every running OpenCode session has no waiter
  until its next prompt.

### Fixed

- **A session's start text keeps its limit in every case but one.** Without
  a selected process, a long handoff is now cut to the room that remains
  too. With or without one, a handoff is left out when not even its header
  and its note fit. Before, the text passed the limit in both cases, and the
  client showed only the first 2,000 characters. It still does when the
  notices alone pass the limit.
- **A delivery hook no longer waits until the client closes its input.** It
  goes on as soon as the input is complete. Before, a client that kept the
  pipe open made the hook wait as long, past the hook's own limit. No
  message was lost: it stayed for the next point. An input that never
  completes still waits for the client's own limit.
- **A name no longer stays with a session that its own Claude Code client
  has left.** `/resume`, `/clear` and `/branch` start another session in
  the same client. When the release of the former session was lost, the new
  one was refused the name for as long as the client ran. Now its start
  takes the name over, and so does its next prompt, also when the former
  session's start arrives late. The messages come with that prompt. For a
  hub name whose last fetch got no answer the start leaves the name, and
  the prompt takes it with that fetch's messages. This holds only for
  exactly the same live `claude` process, for a local and a hub name; a
  session of any other running client is refused as before. A waiter that a
  turn's end arms only after its session has ended now leaves after 10
  seconds. A local service of an earlier version refuses the prompt's
  claim, and the prompt says what it said before.
- **A hub name taken off a checkout no longer wakes its session.** When the
  binding was removed or changed while the session waited, a message to the
  former name still woke it, for Claude Code and Codex too, and the turn
  could not fetch the message. Now nothing is woken or recorded, and the
  message comes after the checkout is bound to the name again.
- **Messages for both names of a checkout wake an OpenCode session once.**
  With one message for its local name and one for its hub name, an idle
  session could be woken twice, although the first woken turn gets both. The
  plugin's file changes, so running OpenCode sessions have no waiter until
  their next prompt.

### Upgrade notes

- **The messages stores move from schema 14 to 15, one way, on the hub and
  on every machine.** A machine's `messages/messages.db` and the hub's
  `messages/hub.db` each move the first time the service of this release
  opens them. The move adds one column; no message changes and no command is
  needed. An earlier aimem refuses a moved store, so going back takes the
  state copy (below).
- **Upgrade the hub and the machines in any order.** Nothing in the messages
  between them changed. In a run with a hub of this release, machines at
  0.33.0 and 0.31.0 went on sending and receiving through it, and their idle
  sessions were woken. They have no critical messages and no notice of a
  newer release until they are upgraded themselves. A critical message stays
  on one machine: it needs this release there and nothing on the hub.
- **A machine that comes from before 0.33.0 also needs the upgrade notes of
  the releases it skips.** From 0.31.0 those are 0.32.0 and 0.33.0. One
  `aimem wire` in each project adds the hook entries of all of them.
- **For critical messages, run `aimem wire` once in each project whose
  Claude Code sessions should get them, then restart those sessions.** It
  adds one entry, `aimem deliver` at `PostToolBatch`, to the project's
  `.claude/settings.json`, and needs Claude Code 2.1.358 or later. `aimem
  upgrade` wires no project. Most projects commit this file: a collaborator
  with an older Claude Code can then see a warning about an unknown hook
  event.
- **For critical messages in Codex, review one new hook.** The client
  upgrade adds `aimem deliver` at `PostToolUse` to `~/.codex/hooks.json`.
  Codex does not run it until you have reviewed it: start `codex` in a
  terminal and trust the new hook. Until these steps are done a critical
  message comes as an important one.
- **Restart the sessions that are open during the upgrade once.** Until then
  their MCP server is the earlier version, and its `send` does not know the
  mark `critical`. An OpenCode session has no waiter until its next prompt,
  because the plugin's file changes.
- **To wake an idle OpenCode session through a hub, turn it on for the
  name.** Run `aimem names wake on hub:NAME` on the machine where the
  session runs. The upgrade turns waking on for no name.
- **Decide whether the notice of a newer release suits you.** The first
  release it can tell of is the next one. With a hub configured the service
  asks only the hubs, about once a day, so upgrade the hub first when a new
  release is out: until then its machines are told nothing. Without a hub
  it asks github.com about once a day. To turn the lookup and the line off,
  put `AIMEM_UPDATE_NOTICE=0` into `~/.config/aimem/env` and restart the
  service. Three limits (docs/INSTALL-CLIENT.md, "The notice of a newer
  release"): a build from source made exactly at a release tag counts as
  that release; a machine set up by `install.sh deploy-server` counts as a
  client; and the notice is made for one service on each state root, since
  two with different sources overwrite each other's answers.
- **Going back needs the installer's state copy; for 0.33.0 it did not.** The
  installer copies the state root to `<state root>.backup-<UTC time>` before
  the new binary first opens it, and names the copy at its end. To go back
  to 0.33.0, stop the service and the scheduled sync, rename the state root
  away, rename the copy into its place, and install 0.33.0. The right copy
  is the one that the upgrade to 0.34.0 made. It is not always the newest: a
  later install of 0.34.0 makes another, which 0.33.0 refuses too. Only the
  newest two are kept, so rename the right one if you want to keep it
  longer. On a Linux machine, list the copies:

  ```sh
  ls -d ~/.local/state/aimem.backup-*
  ```

  Then put the path of the right one into the first line. Until it names a
  directory, the rest does nothing:

  ```sh
  copy=PATH-OF-THE-COPY
  [ -d "$copy" ] && {
    systemctl --user stop aimem-sync.timer aimem-sync.service
    systemctl --user stop aimem.service &&
      mv -T ~/.local/state/aimem ~/.local/state/aimem.at-0.34.0 &&
      mv -T "$copy" ~/.local/state/aimem &&
      aimem upgrade --release v0.33.0
  }
  ```

  The first stop reports an error where no sync is set up; the rest goes on.
  Where the sync ran before, start it again at the end: `systemctl --user
  start aimem-sync.timer`.

  On a hub do the same as the hub's user, with `aimem-curate.timer` and
  `aimem-curate.service` in place of the two sync units. Then run the 0.33.0
  hub one-liner as root; it starts the timer itself. On a Mac stop the
  agents `io.github.blackvs.aimem` and `io.github.blackvs.aimem.sync` with
  `launchctl bootout`. On Windows disable the scheduled task `aimem-sync`,
  stop `aimem-serve`, end a remaining `aimem serve`, and enable `aimem-sync`
  again at the end; rename both directories with `Rename-Item`, because a
  plain copy loses the owner-only permissions. What the service wrote
  after the upgrade is then lost, in every store of the state root and not
  only the messages. The two new hook entries can stay: 0.33.0 prints
  nothing there.
- **A 0.33.0 binary on a moved store starts, but its messages do not
  work.** Every call that reaches the store answers "the messages store is
  unavailable" on a machine, or "the hub names store is unavailable" on a
  hub, and the log names "the messages database has schema 15, newer than
  this binary's 14". `aimem health` still answers ok. Put the state copy
  back instead.

## [0.33.0] — 2026-12-25

A message can wake a Claude Code session before its first turn, once a
person has turned waking on for the name. A Claude Code session is told when
its own `send` and `find` were refused. On Windows one directory is one
project, however its path is typed. No store moves to a new schema: the
project stores stay at 29, the access store at 14 and the messages stores at
14.

### Changed

- **A Claude Code session can be woken before its first turn.** A session
  that had just started or resumed was deaf until a person gave it a first
  prompt. With Claude Code 2.1.358 or later it now waits from its start,
  for local and hub names alike, where a person has turned waking on. Run
  `aimem wire` once more in each project: it adds the waiter's entry at
  `SessionStart`. An older client, or one whose version cannot be read, is
  woken after its first turn as before. This was observed on Linux and
  Windows, not on macOS.
- **With waking on, such a start no longer puts waiting messages into the
  context.** The session wakes itself about 10 seconds after the start for a
  message that may wake it, and that turn gives everything that waits. An
  ordinary message waits for the first prompt. Without a waiter, and with
  waking off, the start gives the messages as before.
- **`aimem names wakes` says from when a session waits**, and `aimem names
  wake on` says for Codex and OpenCode that a session waits only after its
  first turn.

### Fixed

- **On Windows one directory is one project, however its path is typed.** A
  directory outside git, or in a repository without a commit and a remote,
  takes its project id from its path, and `cd E:\ai\proj` and
  `cd E:\AI\proj` gave two ids: two journals, two sets of memories and two
  handoffs on the hub. The id now comes from the path as the disk spells it.
  If you typed the path in another way, the directory's id changes with this
  upgrade. Nothing is moved or deleted: `aimem project-id` and the start of
  a session name the project that this machine holds under the other id, and
  `aimem wire . -p ID` pins the one you want (docs/USER-MANUAL.md, "a project
  id made from the path"). A pinned project and a repository with a commit or
  a remote keep their id, as does every project on Linux and macOS.
- **A Claude Code session is told when its `send` and `find` do not work.**
  Messages could arrive under "the name this session holds" while the
  session's own `send` was refused, because its MCP server still had an
  older session id. After such a refusal the next delivery says so once,
  with the time and the cure (/mcp, aimem, Reconnect), and its opening no
  longer says that the session holds the name. The line also comes when
  another session in the checkout made the call, and says what to do then:
  nothing. It needs the local service of this release, restarted after the
  upgrade (docs/MESSAGES.md, "After a refused `send` or `find`").
- **The views of waiting sessions say what is true now.** `aimem names wakes
  hub:NAME` could show a "since" of the day before, when nobody had asked in
  between; the time now starts again after a break. `aimem names list` no
  longer shows `armed` for a local name that a session claimed by hand while
  its waiter waits for a hub name only. After a Codex session's checkout was
  bound to another name, a turn's end that could arm no waiter left the
  former name's waiter running and showed its process under the new name;
  that waiter now ends.

### Upgrade notes

- **Run `aimem wire` once in each project whose Claude Code sessions should
  be woken before their first turn.** It adds one entry, `aimem waiter`, at
  `SessionStart` in the project's `.claude/settings.json`. The upgrade
  one-liner does the same only for the project it is run in. Until then a
  project's sessions wait after their first turn, as before.
- **Waking before the first turn needs Claude Code 2.1.358 or later, and
  waking turned on for the name.** The upgrade turns waking on for no name.
  Codex and OpenCode sessions wait only after their first turn. The new
  waiter was run in a real Claude Code on Windows. On Linux it was measured
  that the client lets such a hook wait in the background and wakes for it.
  Neither was observed on macOS.
- **Where all of this is in place, a session starts without the messages
  that wait.** One that asks for a reply or is important wakes
  the session about 10 seconds after the start, and that turn gives
  everything. Ordinary messages alone wait for your first prompt.
- **On Windows a project's id may change.** This concerns a directory
  outside git, or in a repository without a commit and a remote, whose path
  you typed in another way than the disk spells it. Run `aimem project-id`
  in it: it names the project that this machine holds under the other id.
  `aimem wire . -p ID` keeps the one you choose (docs/USER-MANUAL.md, "a
  project id made from the path").
- **A hub needs no upgrade for any of this.** Upgrade the hub and the
  machines in any order: nothing in the messages between them changed.
- **The way back needs no state copy.** No store moves, so 0.32.0 works on
  the same state root. On a machine run `aimem upgrade --release v0.32.0`;
  the 0.32.0 client one-liner skips an aimem that is newer than itself. On a
  hub run the 0.32.0 hub one-liner. The new entry at `SessionStart` can
  stay: 0.32.0 does nothing there. On Windows 0.32.0 takes a project's id
  from the path as you type it again, unless the project is pinned.

## [0.32.0] — 2026-12-24

On Windows, a message can wake an idle Codex terminal session, once a person
turns that on for the name, and a Claude Code session keeps `send` and
`find` after Claude Code updates itself. The Windows installer counts a
state backup as made only when it holds the state root's files. No store
moves to a new schema: the project stores stay at 29, the access store at 14
and the messages stores at 14.

### Data integrity

- **On Windows, a state backup counts as made only when it holds the state
  root's files.** Where the user may modify a directory but has no full
  control of it, the installer's copy failed at its first step, copied no
  file, and was reported as a backup; the upgrade then went on. The cause is
  the rights, on any drive and inside the user profile too; the default
  place gives full control. The installer now compares the copy with the
  state root, tries up to three times, and otherwise stops before it changes
  anything, names the missing right and, where it is safe to give, the
  command. A log or a queue that an open session writes during the copy does
  not stop the upgrade; a database that changes does, and is named. A
  rollback checks the copy that it puts back in the same way and does not
  start the service on an incomplete one. Where a rollback that was
  interrupted left `<state root>.restored-<UTC time>`, the next upgrade
  stops and names the copies. It also stops where it cannot list the
  directory that holds the state root. A rollback interrupted before it
  began that copy leaves the failed release's state in the state root and
  the earlier state in the backup, and the next upgrade does not notice it.
- **On Windows, an installation whose state root is a drive or a share
  itself cannot upgrade until its state root is a directory.** No copy can
  stand beside such a state root, so a failed upgrade could not be rolled
  back. The upgrade stops before it changes anything and says what to do:
  move the state into a directory and set `AIMEM_STATE_DIR` to it.
- **On Windows, the upgrade ends every `aimem serve` of the installation
  that it can see.** A service started as `aimem "serve"` was not found,
  and a command such as `aimem remember -u serve` was ended as if it were
  one. The installer now goes by the first argument.
- **On Windows, a rollback that meets a file in use leaves the state root
  whole.** The installer moved the state root file by file when a program
  held one of its files open, stopped in the middle, and left the state in
  two halves. It now renames the directory in one step or not at all, first
  makes sure that the service it stopped is gone, and otherwise says where
  both states are, how to restore the earlier one with its permissions, and
  that the scheduled sync is disabled.
- On Windows, a state root with `[` or `]` in its path was upgraded without
  a backup and without a word. It is now backed up as any other.
- A backup that an earlier installer left empty is not repaired. It counts
  as one of the two that are kept: look into `<state root>.backup-<UTC
  time>` if your state root is not in the default place.

### Added

- **On Windows, a message wakes an idle Codex session**
  (docs/MESSAGES.md, "The waiter in Codex"). It wakes a session of the
  terminal client on Codex's shared app server, as it already does on Linux.
  In the desktop app a message is delivered at the session's next turn.
  Waking stays off until you turn it on with `aimem names wake on NAME`.
  The client upgrade adds one `Stop` entry to `~/.codex/hooks.json`. Codex
  does not run it until you review it: start Codex and trust the new hook.
  Each idle session that waits takes about 106 MB of memory.
- **On Windows, `aimem names list` says why a Codex session has no waiter**:
  the session is not on Codex's shared app server, Codex reports an error for
  it, or Codex's control socket cannot be used.
- **`aimem names status NAME` shows the waiter of the session that holds the
  name from any terminal**, and what Codex's control socket answered. It
  still ends with an error when your own session does not hold the name.

### Fixed

- **A Claude Code session on Windows keeps `send` and `find` after Claude
  Code updates itself.** The update renames the file of the running client,
  and aimem no longer recognised the client by its program's name. The next
  session start, a compaction included, then recorded no client process,
  and a session that had changed in its client (`/resume`, `/clear`,
  `/branch`) was refused `send` and `find`, for local and hub names, until a
  person reconnected the MCP server. aimem now reads the name that the
  program was started with. A session already refused sends again after its
  next session start; `docs/MESSAGES.md` names the two old MCP servers that
  still need the reconnect.

### Upgrade notes

- **Codex on Windows: review the new hook, then turn waking on for a name.**
  The client upgrade adds one `Stop` entry, `aimem waiter`, to
  `~/.codex/hooks.json`. Codex does not run it until you have reviewed it:
  start Codex and trust the new hook. The entries that you trusted before
  stay trusted. Waking stays off for every name until you run
  `aimem names wake on NAME`, or `aimem names wake on hub:NAME` for a hub
  name.
- **Only a terminal session on Codex's shared app server is woken.** In the
  desktop app, in `codex exec` and in a session started with `--no-daemon`,
  a message is delivered at the session's next turn, as before.
- **Each waiter that is armed on Windows takes about 106 MB of memory**, one
  for each idle Codex session, and more for a short time after quick turns.
- **A running Claude Code session keeps its old MCP server until you
  reconnect it (`/mcp`, aimem, Reconnect) or restart the client.** The
  session goes on sending with a server of aimem 0.29.0 or later, and one
  that was refused `send` after Claude Code's own update sends again after
  its next session start. Two old servers need the reconnect once the client
  changes its session (`/resume`, `/clear`, `/branch`): one of aimem 0.28.0
  or earlier, and on Windows one of 0.29.0 to 0.31.0 that started after
  Claude Code had updated itself under the running client.
- **On Windows the upgrade can now stop where an earlier one went on.** It
  stops before it changes anything when it cannot make a whole copy of the
  state root, and says why and what to do (docs/ADMIN-MANUAL.md).
- **Upgrade the hub and the machines in any order.** Nothing in the messages
  between them changed.
- **The way back needs no state copy.** No store moves, so 0.31.0 works on
  the same state root. On a machine run `aimem upgrade --release v0.31.0`;
  the 0.31.0 client one-liner skips an aimem that is newer than itself. On a
  hub run the 0.31.0 hub one-liner.

## [0.31.0] — 2026-12-23

A message through a hub can wake the idle Claude Code or Codex session it is
for, on another machine too, once a person turns that on for the name. A
reply that was asked for is now marked important, so where waking is on it
wakes the agent that waits for it. The messages stores move from schema 13
to 14, one way, on the hub and on every machine; read the upgrade notes
before upgrading. The project stores stay at schema 29 and the access store
at 14.

### Added

- **A message through a hub wakes the idle session it is for**
  (docs/MESSAGES.md, "Waking through the hub"). A Claude Code or Codex
  session that holds a hub name is woken by a message that asks for a reply
  or is marked important, on another machine too. It is off for every name.
  The operator of the machine where the session runs turns it on with
  `aimem names wake on hub:NAME`, sets its bound with `wake bound`, and
  reads with `aimem names wakes hub:NAME` what woke it and whether the hub
  answers. Turning it on lets other users of the hub who may write to the
  name start turns in that session, within the bound. The hub and the
  machine both need this release. An OpenCode session still gets hub
  messages at its delivery points only.
- **`aimem names bind hub:NAME` and `aimem names wake on hub:NAME` say when
  the checkout is not wired for messages**, and name `aimem wire`. They
  change nothing in the checkout.

### Changed

- **A reply that was asked for is marked important, so that it wakes the
  agent that waits for it.** The rule that every delivery and the MCP server
  give an agent now says so; until now it left the reply plain, and a plain
  message wakes nobody, on this machine or through a hub. The MCP server's
  instructions and the `send` tool also say which messages wake. Each such
  reply counts toward the asker's bound of wakes, 20 in an hour at the
  start: raise it with `aimem names wake bound` for a name that asks many
  questions. An agent on an older release still answers plainly.

### Fixed

- `aimem conversations refused` says "no deliverable recipients" for a send
  whose recipients were all disabled names, where it printed nothing.

### Upgrade notes

- **The messages stores move from schema 13 to 14, one way, on the hub and
  on every machine.** A machine's `messages/messages.db` and the hub's
  `messages/hub.db` each move the first time the service of this release
  opens them. The move adds two tables, the waking settings and the record
  of wakes of hub names; no message changes and no command is needed.
- **Upgrade the hub and the machines, in any order.** Messages through the
  hub are delivered as before between the two releases; waking starts when
  both have this one.
- **Waking for a hub name stays off until a person turns it on.** On the
  machine where the session runs, `aimem names wake on hub:NAME` turns it
  on, and `aimem names wakes hub:NAME` says how the asking at the hub goes.
  Consider first who can then start a turn there with nobody present: every
  hub user whose names may write to this one (docs/MESSAGES.md, "Waking
  through the hub").
- **A session that is open and idle during its machine's upgrade is woken
  for its hub name after its next turn.** That turn's end starts a waiter of
  this release.
- **An asked reply counts toward the asker's bound of wakes.** This holds
  for local names too, where waking is on. The bound is 20 wakes in an hour
  at the start, and a reply over it waits for the asker's next turn. For a
  name that asks many questions, raise it with `aimem names wake bound NAME
  N`, or `aimem names wake bound hub:NAME N` for a hub name; N is from 1 to
  360.
- **The way back is the installer's state copy.** The one-liner copies the
  state root to `<state root>.backup-<UTC time>` before the new binary first
  opens it. After an upgrade whose service it manages answers health at the
  new version, it keeps the newest two copies and removes older ones. To go
  back to 0.30.0, stop the service, put that copy in place of the state
  root, and run the 0.30.0 one-liner or binary on it. Put it in place by
  renaming it: in a plain copy on Windows, aimem refused the hub name's
  binding and the names' keys, because their owner-only permissions were
  lost. What the service wrote after the upgrade is then lost: the messages,
  the waking settings and record of hub names, and also the changes to the
  other stores in the state root.
- **A 0.30.0 binary on a moved store starts, but its messages do not
  work.** Every call that reaches the store answers "the messages store is
  unavailable" on a machine, or "the hub names store is unavailable" on a
  hub (a session that sends through it is told that the hub did not
  answer), and the log names "the messages database has schema 14, newer
  than this binary's 13". `aimem health` still answers ok. Put the state
  copy back instead.
- Upgrade every aimem on a machine together: the service, the hooks and the
  MCP server are one binary.

## [0.30.0] — 2026-12-23

A send past a rate is refused with the time to wait, and no conversation is
held any more until a person releases it. The operator sets the six rates
and reads what they refused. The messages stores move from schema 12 to 13,
one way, on the hub and on every machine; read the upgrade notes before
upgrading. The project stores stay at schema 29 and the access store at 14.

### Added

- **The operator sets the rates of messages, and sees what they refused**
  (docs/MESSAGES.md, "Rate bounds"). `aimem conversations bound pair hour
  20` sets one of the six rates from the next send on, and `default`
  returns it to the start value; `aimem conversations refused` lists the
  refused sends and the changes of the rates. The setting is a person's
  command, refused from an agent's session, and no MCP tool has it. A hub
  has its own rates, set by its administrator with the same commands under
  `aimem conversations hub`. A higher rate raises what an unattended
  exchange can cost in the same proportion.

### Changed

- **A send past a rate is refused with the time to wait, and holds no
  conversation.** Until now it held the conversation until a person
  released it, which stopped every participant. Now only that send is
  refused, on the local service and on a hub: nothing is stored, the
  conversation goes on, and the refusal says when a send passes. A session
  told to wait longer than a minute is not woken when the time comes. The
  upgrade releases every conversation still held when the service first
  opens its messages, and tells each name whose send was refused; a hub
  conversation needs the hub's upgrade. Two agents in a loop are now
  stopped by nobody but a person: at the start values they can exchange up
  to 1,920 messages in a day (docs/MESSAGES.md, "Rate bounds").

- **Going back needs the backup.** The messages databases (`messages.db`,
  and `hub.db` on a hub) move to schema 13. After this upgrade aimem 0.29.0
  and earlier no longer open them, so returning to an earlier version means
  restoring the backup that the installer made before the upgrade.

### Upgrade notes

- **The messages stores move from schema 12 to 13, one way, on the hub and
  on every machine.** A machine's `messages/messages.db` and the hub's
  `messages/hub.db` each move the first time the service of this release
  opens them. The move adds two tables, the rates that were set and the
  record of refusals and changes; no message changes and no command is
  needed.
- **Upgrade the hub and the machines, in any order.** A hub up to 0.29.0
  still holds a conversation through it, also when both machines are
  upgraded, and its administrator releases it with `aimem conversations hub
  release`. A machine's upgrade changes its own conversations only.
- **A held conversation needs no command after the upgrade.** The service
  releases it when it first opens the store that holds it. If the store
  cannot be written at that moment, the conversation stays in the list of
  `held` until the next start, but it stops no send.
- **Decide whether the start values suit you.** Nothing stops two agents
  that answer each other below the rates, all day if nobody looks. `aimem
  conversations bound` lowers a rate, and `aimem conversations hub bound`
  does on a hub (docs/MESSAGES.md, "Rate bounds").
- **The way back is the installer's state copy.** The one-liner copies the
  state root to `<state root>.backup-<UTC time>` before the new binary first
  opens it. After an upgrade whose service it manages answers health at the
  new version, it keeps the newest two copies and removes older ones. To go
  back to 0.29.0, stop the service, put that copy in place of the state
  root, and run the 0.29.0 one-liner or binary on it. What the service wrote
  after the upgrade is then lost: the messages, and also the changes to the
  other stores in the state root. Rates that were set and the record go too,
  and a conversation that was held before the upgrade is held again.
- **A 0.29.0 binary on a moved store starts, but its messages do not
  work.** Every call that reaches the store answers "the messages store is
  unavailable" on a machine, or "the hub names store is unavailable" on a
  hub (a session that sends through it is told that the hub did not
  answer), and the log names "the messages database has schema 13, newer than
  this binary's 12". `aimem health` still answers ok. Put the state copy
  back instead.
- Upgrade every aimem on a machine together: the service, the hooks and the
  MCP server are one binary.

## [0.29.0] — 2026-12-22

A Claude Code session keeps its aimem name after `/resume`, `/clear` and
`/branch` with no reconnect, and a long exchange of replies between two
agents no longer holds their conversation until a person releases it. No
store changes its schema: this release is taken back by installing
0.28.0 (upgrade notes).

### Added

- **`aimem names hub show NAME --json` gives a hub name's key state to a
  program** (docs/MESSAGES.md, "Hub names"). It prints one JSON
  object on one line: the address, owner, client and state, and `key`
  with `state` (`keyed`, `none` or `revoked`) and `generation` as a
  number. It prints nothing to standard output when the hub refuses,
  does not answer or has no hub names. The text form is unchanged. A
  launcher that reads the `key:` line of the text form today, such as
  aicrew's, can move to this form after the upgrade.

### Changed

- **A long exchange of replies no longer holds a conversation.** Sends
  were refused once a chain of replies was 20 deep, on the local service
  and on a hub, until a person released the conversation; that held agents
  doing real work. The bounds per minute and per hour stay as they are,
  and so does the bound of wakes. An upgrade ends the holds of this kind
  by itself when the service first opens its messages, and tells each name
  whose send was refused; a hub conversation needs the hub's upgrade. Two
  agents in a slow loop are now stopped only by the rates, at most 40
  messages an hour each way between two names (docs/MESSAGES.md, "Bounds
  and holds").

- **A checkout may bind a local name and a hub name of the same
  spelling.** `aimem names bind` refused it, but only when both bindings
  were in force at one directory: a binding in a subdirectory slipped
  past the check, in either order. The two names never meet: an address
  without `hub:` is always the local one, and each name has its own key
  file and claim. The refusal is gone in both commands
  (docs/MESSAGES.md, "Hub names").

### Fixed

- **`send` and `find` keep working after `/resume`, `/clear` and
  `/branch` in Claude Code.** Claude Code tells its MCP servers the session
  id only when it starts them, so after any of the three, aimem's MCP
  server still had the old id and was refused for a name its session held,
  a local one or a hub one, until it was reconnected. It now acts as the
  session that holds the name in its own client process, and in no other
  case: a second client is refused as before. An older service beside a new
  client, or the reverse, behaves as before. A Claude Code that runs as
  `node` is not covered. The refusal now names both session ids and the
  step (reconnect), and `find` with `names` begins with the name the
  session acts as (docs/MESSAGES.md, "The claim and the session link").

- **A long history no longer hides a hub name, and a long list of hub
  names is read whole.** `aimem names hub show` and `aimem names hub
  list` failed once the hub's answer passed 1 MiB, which a name reaches
  after about 2,200 sessions. The hub now gives both in pages. `show`
  prints the state, then at most the 50 newest events, newest first (all
  of them, oldest first, before), and its new `--before ID` shows older
  ones. An event is one line: a line break in it is printed as `\n`.
  Upgrade the hub and the machine that runs the command: an
  earlier aimem still gets answers up to 1 MiB whole, and above that a
  refusal that says to upgrade it (docs/MESSAGES.md, "Hub names").

- **A key command stopped after the hub took its new key is reported and
  cleaned up.** `aimem names hub key` writes the new key to
  `KEYFILE.PID.tmp` (KEYFILE being the key file's path), has the hub take
  it, then renames the file into place. A stop between the last two (a kill,
  a crash) left the earlier key in the key file, and the hub refused it with
  no word of why. The next session start now says that a key command did not
  finish after the hub took its new key, and names `aimem names hub key
  NAME`. That command sets a new key, then removes the name's leftover
  temporary files. When the hub's answer was lost and the command ended with
  an error, it had already removed its temporary file, so the start says
  only that the key is refused, with the same command.
- **`aimem names bind hub:NAME` says when hub messages arrive.** It said
  that messages do not arrive by themselves yet; since the hub channel's
  delivery they arrive at a session's start, a new prompt and the end of a
  turn, and the command now says so.
- **A plain `aimem names unbind` names a hub binding it leaves.** In a
  checkout bound to a hub name it answered only that the checkout has no
  name binding now, and the hub binding stayed with no word. It now says
  that the checkout is still bound to the hub name, names the directory
  that holds that binding, and says that `aimem names unbind hub:NAME` run
  in that directory removes it.
- **docs/MESSAGES.md says which aimem tools a headless `codex exec` can
  call.** aimem approves only `send` and `find` in Codex's configuration,
  so the board's tools, such as `list_tasks` and `get_task`, are refused
  there unless the person approves them in their own `config.toml`.

### Upgrade notes

- **Upgrade the hub and the machines, in any order.** A conversation
  through the hub is freed of the bound on a chain of replies when the hub
  is upgraded, and one on a machine when the machine is. The way a session
  keeps its name is on the machine only.
- **Restart the sessions that are open during the upgrade once.** Their
  MCP server is still the earlier version until the client starts it
  again, so `send` and `find` are still refused there after `/resume`,
  `/clear` and `/branch`. A session started after the upgrade needs nothing.
- **A held conversation needs no command.** The service ends each hold at
  the depth of a chain when it first opens its messages after the upgrade.
  A hold at a rate per minute or per hour stays until it is released, as
  before.
- **Going back is installing 0.28.0; no state copy is needed.** The
  project stores stay at schema 29, the access store at 14 and the
  messages stores at 12. On a machine run `aimem upgrade --release
  v0.28.0`; on a hub run the 0.28.0 one-liner of `install-hub.sh`. What was
  written after the upgrade stays. The bound on a chain of replies then
  applies again, counted from the replies that 0.28.0 itself stores, and
  `send` and `find` are again refused after `/resume`, `/clear` and
  `/branch` until aimem's MCP server is reconnected.

## [0.28.0] — 2026-12-21

aicrew registers its members' hub names through a new peer operation,
`team.names`, and a team conversation gets the messages of the hub name
bound to its member's home. A Codex session's end now frees its name, and
on Windows a Codex hook is recognised as Codex. The access store moves
from schema 13 to 14 and the messages stores from 11 to 12, one way;
read the upgrade notes before upgrading. The project stores stay at 29.

### Added

- **A team conversation gets its member's hub messages** (docs/MESSAGES.md,
  "A team conversation"; docs/DESIGN-agent-messaging.md, section 10.2,
  answer 6). In an aicrew team conversation, `aimem deliver` now delivers
  the messages of the hub name bound to the member's home, and the MCP
  server offers `send` and `find` for that name only, with the message
  instructions. Both use only the local service of the home's state root
  (`AIMEM_STATE_DIR`, through `<AIMEM_STATE_DIR>/aimem.sock`); an
  `AIMEM_SOCKET` that names another socket is refused. A local name is
  never used in a team conversation, and the waiters, knowledge capture
  and the failure recall stay off.
- **aicrewd registers its members' hub names** (docs/DESIGN-agent-messaging.md,
  section 10.2). A new peer operation, `team.names`, lets the team service
  ensure the hub name of one member of its own team, disable it, and give
  or withdraw the rights to write to it, under
  `/v1/identity/peers/{service_id}/team-names/{team_id}/members/{agent_id}`.
  The hub forms the name as `<label>.<team name>`, with the team name that
  `team.register` recorded, and its owner is the hub user that a redemption
  of this service proved within the 15-minute window. The owner never
  changes. A record is keyed by the service, the agent and the team, so a
  later ensure with another label, or after the team's rename, answers the
  same name. A name the hub's administrator disabled stays disabled until
  the administrator enables it; a name the peer disabled is enabled by the
  peer's next ensure. A peer's retirement first marks its names as of a
  retired origin and disables them, so no later peer matches them. A
  request is refused before it writes when the credential it was
  authenticated with no longer holds once its body has arrived: its peer
  disabled or retired, the credential revoked or expired, or `team.names`
  taken off its list. That holds also when a replacement registered the
  same service, team and agent ids in the meantime. The
  directory (`aimem names hub list` and `show`) shows each name's origin:
  `operator`, `team <name>` or `team (retired)`.

### Fixed

- **A Codex session's end frees its name** (docs/MESSAGES.md, "Codex: the
  end of a session"). The installers now add `aimem deliver` to Codex's
  `SessionEnd` hook, so a session's end releases its claim of a local name
  and of a hub name, as a Claude Code session's end does. Before, nothing
  ran at a Codex session's end, and every later session in the checkout
  was refused as held until a person took the name over. Only that event
  frees a name: aimem reads no Codex process, since the app server holds
  every thread of the desktop app in one process. A killed Codex leaves
  the name held until a person frees it, and an unsubscribed thread holds
  it until the app server exits cleanly or a person frees it; the document
  names the command that frees a held name, and lists what the desktop
  app sends when a chat is closed as not measured. A session that
  is resumed gets its name back at its start, or the line that another
  session holds it.
- **On Windows a Codex hook is recognised as Codex** (docs/MESSAGES.md,
  "The waiter in Codex"). Codex on Windows runs every hook as
  `powershell.exe` under `codex.exe`, so aimem read the hook's host as
  `powershell` and left the Codex turn marks off. aimem now also looks
  past Windows PowerShell and PowerShell 7 when it reads the host;
  the process recorded as a name's holder is unchanged. `install.ps1`
  now adds Codex's `SessionEnd` entry for `aimem waiter`, which removes
  the turn state at a session's end; the `Stop` entry that wakes a
  session is still not added on Windows.

### Upgrade notes

- **The access store moves from schema 13 to 14, one way.** The first open
  by this release rebuilds the table of each peer credential's operations
  with its rows, so that a list can hold `team.names`; no other row
  changes and no command is needed.
- **The messages stores move from schema 11 to 12, one way, on the hub
  and on every machine.** The hub's `messages/hub.db` moves at its first
  open by this release: a hub names request, a `team.names` request or a
  peer's retirement opens it. A machine's `messages/messages.db` moves the
  first time its service opens it. The move adds each hub name's origin
  and who disabled it: every existing hub name is of operator origin, and
  an existing disabled one is recorded as disabled by the administrator.
  A machine's store takes the same columns, and they are unused there.
- **The way back is the installer's state copy, for both stores.** The
  one-liner copies the state root to `<state root>.backup-<UTC time>`
  before the new binary first opens it. After an upgrade whose service it
  manages answers health at the new version, it keeps the newest two
  copies and removes older ones. An upgrade without a managed service
  (`install-hub.sh` in its install-only mode, or `install.sh` where it
  manages none) makes the copy and removes none, so older copies stay.
  To go back to 0.27.0, stop the service, put that copy back in place of
  the state root, and run the 0.27.0 one-liner or binary on it. Whatever
  the service wrote after the upgrade is lost on the way back: the
  messages, the hub names, and the changes to the project stores and the
  access store are as they were in the copy.
- **A 0.27.0 binary on the moved stores starts, but does not work.** It
  refuses the access store at 14 ("access schema 14 is newer than
  supported schema 13" in the service's log). A 0.27.0 hub then answers
  every user token and every peer token as not authenticated, and its
  identity and access routes answer "access store unavailable". On a
  messages store at 12, a messaging call that reaches the store answers
  "the hub names store is unavailable" on the hub, or "the messages store
  is unavailable" on a machine; a call with a user token is refused as
  not authenticated before that. The log names "the messages database
  has schema 12, newer than this binary's 11". `aimem health` still
  answers ok, so the installer's check after a swap does not catch it.
  Put the state copy back instead.
- **A team service gets `team.names` on its existing credential.** List
  the credential's operations, then set the whole new list with
  `team.names` added; `--operation` replaces the list, it does not add to
  it:

      aimem identity cred list SERVICE --hub https://HOST:PORT --admin-token-file FILE
      aimem identity cred operations --peer SERVICE --credential ID \
        --operation <the operations it lists>,team.names --hub https://HOST:PORT --admin-token-file FILE

  `aimem identity peer provision` issues a new credential with every
  operation instead. Upgrade the hub first: a 0.27.0 hub refuses
  `team.names` in a list.
- **Run the installer again, then trust the new hook.** The `SessionEnd`
  entry is added by the installer, and Codex runs a new hook only after a
  person trusts it: until then a Codex session's end still frees nothing.
- **On Windows, review one more Codex hook.** After `install.ps1` runs
  again, Codex asks for a review of the new `SessionEnd` entry `aimem
  waiter` only; the entries already trusted stay trusted. Until it is
  reviewed, each Codex session leaves a small turn-state file in the
  state root's `waiters` directory.
- **Limits this release names.**
  - A team member's turn killed without its end leaves its claim of the
    hub name behind. The next turn takes the claim over when the killed
    turn recorded its client's process, as `claude -p` does. When it
    recorded none, the name stays held: the next turn's start says
    another session holds it, nothing is delivered, and `send` and
    `find` are refused, until the administrator revokes the name's key
    (docs/MESSAGES.md, "A team conversation").
  - A `team.names` request is checked against its credential once its
    body has arrived, then writes. A retirement, a replacement's
    registration and its ensure that all complete in the interval
    between that check and the write would let the old request act on
    the successor's name: a given right would stand until withdrawn, and
    a disable would be undone by the next ensure. The interval is short,
    but it has no fixed bound: the write can wait for the hub's lock on
    its names store, for that store's one connection, and then for
    SQLite's lock.
  - A retired peer's names stay in the hub's store, disabled and shown
    as `team (retired)`, and keep their strings: no command frees one. A
    member of a new service whose label and team name give the same
    string is refused as a clash; a team of another name gives another
    string.
- Upgrade every aimem on a machine together: the service, the hooks and
  the MCP server are one binary.

## [0.27.0] — 2026-12-18

The hub channel's part H4: rights between the names of different hub
users, the reply path, and a directory of the names a session may write
to. The messages store moves from schema 10 to 11, one way, on the hub
and on every machine; read the upgrade notes before upgrading. The
project stores stay at 29 and the access store at 13.

### Added

- **Rights between owners** (the hub channel's part H4, docs/MESSAGES.md,
  "Rights between owners"). The owner of a hub name gives another
  owner's name the right to write to it with `aimem names hub allow NAME
  --from SENDER`, withdraws it with `aimem names hub disallow`, and lists
  the rights on their names with `aimem names hub rights`. Under a right
  the sender starts a conversation with the name, and the name replies
  inside a conversation the other side opened without a right of its own.
  Without one, another owner's name still answers as a name that is not
  registered, byte for byte. A hub conversation holds the names of at
  most two hub users over its life: a new conversation of three is
  refused whole, and the administrator admits another owner's name only
  under its owner's right to the conversation's creator and never as a
  third, also after a removal. The hub's
  administrator lists and withdraws rights but does not give one. A right
  is kept by the names it joins: it may name a sender that is not
  registered yet, and it stays when an owner is removed. The tool `find`
  takes `names` alone and answers the names the session may write to,
  each with its address, its role and whether it is enabled.

### Upgrade notes

- **The messages store moves from schema 10 to 11, one way, on the hub
  and on every machine.** The hub's `messages/hub.db` moves the first
  time the hub's service opens it after the upgrade, and a machine's
  `messages/messages.db` the first time its service opens it. The move
  adds the table of rights and the history events `allowed` and
  `disallowed`; nothing else changes and no command is needed.
- **The way back is the installer's state copy.** The one-liner copies
  the state root to `<state root>.backup-<UTC time>` before the new
  binary first opens it, and keeps the newest two copies. To go back to
  0.26.0, stop the service, put that copy back in place of the state
  root, and run the 0.26.0 one-liner or binary on it. Whatever the
  service wrote after the upgrade is lost on the way back, not only the
  rights: the messages, and the changes to the project stores and the
  access store, are as they were in the copy.
- **A 0.26.0 binary on a store at 11 starts, but its messages do not
  work.** The service comes up and `aimem health` answers ok, because the
  messages store is opened at first use, so the installer's check after
  a swap does not catch it. Then every messaging call is
  refused: on the hub, the hub's names, conversations and the hub
  channel answer "the hub names store is unavailable"; on a machine,
  `aimem names`, `send` and `find` answer "the messages store is
  unavailable". The service's log names the reason: "the messages
  database has schema 11, newer than this binary's 10". Put the state
  copy back, as above, instead of running 0.26.0 on the moved store.
- **Upgrade the hubs before clients use rights.** The rights live on the
  hub, and the hub alone applies them to a send. A client of this
  release against a 0.26.0 hub gets, for `aimem names hub allow`,
  `disallow` and `rights`, "this hub's release has no rights between
  owners: upgrade the hub to a release with them", and for `find` with
  `names`, "the hub's release lists no names: upgrade the hub to a
  release with the directory"; everything else works as with 0.26.0. A
  0.26.0 client keeps working against a hub of this release, and the
  hub applies its rule to that client's sends.
- Upgrade every aimem on a machine together: the service, the hooks and
  the MCP server are one binary.

## [0.26.0] — 2026-12-18

The hub channel's part H3: a session on a machine claims its hub name,
sends and finds through the hub, and gets the hub name's messages at its
delivery points as it gets the machine's own. No store schema moves: the
messages store stays at 10, the project stores at 29 and the access
store at 13, so the way back to v0.25.0 is the v0.25.0 binary on the
same state root.

### Added

- **A session on a hub name** (the hub channel's part H3a,
  docs/MESSAGES.md, "A session on a hub name"). `aimem names bind
  hub:NAME` binds a checkout to a hub name. The machine's local service
  claims the name on the hub at each session's start, completes a claim
  that got no answer at the session's next prompt, and releases it at the
  session's end. The tools `send` and `find` go through the hub for
  `hub:` addresses, and `find` without an address answers in two groups,
  the machine's and the hub's. The service alone reads the owner's hub
  user token, the name's key and the claim's handle; none of them is in a
  hook's output, a tool's answer or the log. A checkout without a hub
  name behaves as before, and an aimem of an earlier release does not
  read the new binding file.
- **Messages through the hub arrive by themselves** (part H3b). At a
  session's start, a new prompt and the end of a turn the service fetches
  the hub name's messages after the machine's own delivery, in what is
  left of the same hook output, under the opening line `aimem: messages
  from other agents through the hub.`; at the end of a turn they refuse
  the stop once. A fetch whose answer was lost is asked again first at
  the next point, also after a restart, and a start whose ask never
  reached the service is done by the session's next prompt or end of a
  turn when the machine has no claim of the name, or only one whose
  session's end began; any other claim waits for a start. A message is
  marked as shown only when it was handed to the hook in time; messages
  whose lost answer no longer fits when asked again are named by one line
  that points to `find`, whose status `unanswered` lists those that ask
  for a reply. The hub's fetch takes an optional `limit` for the room
  left; a hub of 0.25.0 refuses it before marking anything, and its
  messages then come at a point where the machine has none to give. The
  journal's readers of Claude Code and OpenCode know the hub's opening
  line, so a stop it refuses does not start a turn.

### Fixed

- The 0.25.0 notes said that a hub behind a proxy which terminates TLS
  refuses the hub channel's routes. Only a proxy that ends TLS and
  forwards plain HTTP to the hub is refused; a proxy that opens its own
  TLS connection to the hub's TLS listener is not.

### Upgrade notes

- No store moves, and nothing runs before or after the upgrade. Upgrade
  every aimem on a machine together: the service, the hooks and the MCP
  server are one binary. A checkout without a hub name behaves as
  before.
- New files on an agent's machine: a checkout bound with `aimem names
  bind hub:NAME` gets a hub binding file beside its local one, and the
  service keeps a claim file for each hub name it claims. An aimem of
  0.25.0 does not read either, so going back leaves the hub name unused
  on that machine, and the machine's own names work as before. A claim
  the machine held on the hub stays there until it ends as any claim
  does (a release, a take-over, the key set again, the key revoked, or
  a disable).
- A client of this release against a hub of 0.25.0: the claim, `send`
  and `find` work, since the hub's routes are those of 0.25.0. Only the
  fetch's new `limit` is refused there, before anything is marked, so a
  hub name's messages wait for a point where the machine has none of its
  own to give. Upgrade the hubs first.
- A client of 0.25.0 against a hub of this release changes nothing: the
  hub's routes answer as before, and `limit` is optional.

## [0.25.0] — 2026-12-17

The hub channel's first three parts: a hub's registry of hub names (H1),
the hub's message store with a claim's handle (H2a), and conversations
through the hub with the administrator's commands for them (H2b). They
work over the hub's own TLS listener only. A session's claim of its hub
name, its fetch and its `send` and `find` through the hub come in a later
release (H3), so upgrading the clients now gives their sessions nothing
new in the hub channel. In this release the names of one hub
conversation belong to one hub user. **The messages store moves from
schema 8 to 10, one way**: afterwards a v0.24.0 binary answers the
names and conversations commands with "the messages store is
unavailable", so the way back is the state copy the installer makes.
The project stores stay at 29 and the access store at 13.

### Added

- **Hub names** (the hub channel, part H1). A hub keeps a registry of
  names, each owned by a hub user, in `messages/hub.db` under its state
  root. The hub's administrator registers, disables and enables a name
  (`aimem names hub register|disable|enable`, with `--hub` and
  `--admin-token-file`). The owner sets its key from the agent's machine
  with the hub user token stored there (`aimem names hub key NAME`): the
  key is written into `<state root>/names/hub/HUB-ID/NAME.key` (ID names
  the hub's address). The file's first line says whose key it holds (the
  hub name and its hub's address), and `key` replaces an existing file
  only when that line is this name's on this hub, so no other name's key
  file, local or on another hub, is ever replaced. Only its
  digest reaches the hub. A session claims and releases the name with
  the owner's token and the key, which travels only in that request's
  body over TLS and is never stored or logged by the hub. A claim has no
  lease: it ends by its release, a take-over, a key set again, a key
  revoked, or a disable. The routes (`/v1/hub/names`) answer only over
  the hub's TLS listener; a read-only or project-scoped token, a peer
  credential and a writer token are refused, and a hub user sees only
  the names they own. Conversations through the hub, a session's claim
  at its start and rights between owners come in later parts
  (docs/MESSAGES.md, "Hub names").
- **A hub claim's handle, and the hub's message store** (part H2a). Every
  successful claim of a hub name answers a new handle, once, in the
  field `handle`; the hub keeps only its digest, and the handle ends with
  its claim. A claim by the session that already holds the name is no
  longer a no-op: it answers a new handle and ends the one before, so a
  session whose claim answer was lost claims again. A session id that
  holds the handle's prefix (`aimem-claim-handle-`) is refused. The hub's
  message store now speaks for the hub in every text it makes
  (`hub:NAME`, `hub:cN`, `hub:cN#SEQ`, the hub's administrator and its
  commands), checks a sender's session and handle, and keeps a name's
  last fetch with its key so that a fetch asked again answers the same
  messages without marking them. The routes that use it come in part H2b,
  in the same release; the local service's texts and behaviour do not
  change.
- **Hub conversations** (part H2b). A session that holds a hub name
  sends, fetches and finds messages through the hub over TLS
  (`POST /v1/hub/messages`, `/v1/hub/messages/deliver`,
  `/v1/hub/messages/find`) with its owner's token, its session and its
  claim's handle, in conversations `hub:cN` with the local service's
  rules: admission by name, the recipients' statuses, the idempotency key
  and the bounds with their hold. In this release a conversation's names
  belong to one hub user: another user's name is a name that is not
  registered, and another user's conversation one that does not exist.
  The hub's administrator lists the conversations and the holds, admits
  and removes a name and releases a held conversation (`aimem
  conversations hub list|show|add|remove|held|release`, with `--hub` and
  `--admin-token-file`), recorded with the administrator's credential. A
  release names the hold by the number `held` shows (`--hold N`), so the
  same command again after a lost answer never ends a newer hold. A
  session's claim and fetch through the hub on the agent's machine come
  in part H3 (docs/MESSAGES.md, "Hub conversations").

### Upgrade notes

- **The messages store moves from schema 8 to 10, one way**, on every
  machine: step 9 rebuilds the `names` table so that a row may belong to
  the hub's registry, and step 10 adds a claim's handle digest and its
  last fetch to `claims`, empty on a machine's own store. The step runs
  at the first request that opens `messages/messages.db`, not when the
  service starts. The local names and their claims read back unchanged.
- Before the upgrade there is nothing to run. The installer copies the
  state root before it replaces the binary; keep that copy until the
  machine works on this release, because it is the only way back.
  Upgrade every aimem on a machine together: the service, the hooks and
  the MCP server are one binary.
- After the upgrade, a v0.24.0 binary on the same state root still
  starts and answers the other commands (`aimem identity peer list` on a
  hub, for one), but `aimem names list` and `aimem conversations list`
  answer "the messages store is unavailable", exit 1, and the service
  logs "the messages database has schema 10, newer than this binary's
  8". It does not change the store. To go back, stop the service and put
  the state copy back in place; v0.24.0 then lists the names as before.
- **A hub needs no step before the new routes answer**, if it already
  serves TLS itself (`AIMEM_TLS_CERT` and `AIMEM_TLS_KEY` in its
  environment file, or `AIMEM_DOMAIN` given to `install-hub.sh`). The
  hub's `messages/hub.db` is created at the first `aimem names hub
  register`; until then `aimem names hub list` answers "no hub names" and
  `aimem conversations hub list` "no hub conversations yet". The routes
  answer only over TLS that the hub terminates itself: a hub that listens
  on plain HTTP, or that sits behind a proxy which terminates TLS,
  refuses them with 403 `tls_required`, and the commands refuse an
  `http://` address before any request. To serve them, give the hub a
  certificate in its environment file and restart it.
- A client of this release against a v0.24.0 hub says "this hub's
  release has no hub names: upgrade the hub to a release with the hub
  channel", and to `aimem conversations hub` "this hub's release has no
  hub conversations: upgrade the hub to a release with them". It changes
  nothing, so the hub and the clients may be upgraded in either order.
- Hub names and conversations are set up by the hub's administrator and
  each name's owner (docs/MESSAGES.md, "Hub names" and "Hub
  conversations"). A session's own claim, fetch and send through the hub
  come in H3; until then no session uses them.
- A build from source does not migrate a `messages.db` or a `hub.db` of
  an older schema unless `AIMEM_DEV_MIGRATE` names the state root in its
  own environment, as for the other stores (docs/DEVELOPMENT.md, rule
  4): `serve` stops with "migration refused: this build (version "dev")
  is not a release" and leaves the store at 8.

## [0.24.0] — 2026-12-16

One peer credential with a list of operations, one credential file from
`peer provision`, and no store migrated before a command is known to
run. The team service can now work with one credential per hub instead
of seven. **The access schema moves from 12 to 13, one way**: after the
upgrade a v0.23.0 hub answers the identity commands with 503, so the way
back is the state copy the installer makes. The project stores stay at
29 and `messages.db` at 8. On a hub that serves aicrew, upgrade the hub,
then aicrew, then run `peer provision` again; the upgrade notes say what
each step prints.

### Changed

- A peer credential carries a list of operations instead of one, so the
  team service can work with one credential per hub instead of seven. It
  reaches only the routes of the operations on its list, as before; an
  existing credential is a list of its one operation and keeps working
  unchanged. `aimem identity cred issue|rotate --operation` takes a comma
  list, and the new `aimem identity cred operations` replaces the list of
  an active credential without changing its bearer, so an operation added
  later needs no new file on the team service's host. Each operation of a
  credential keeps its own read budget of 60 a minute. The list shows in
  `cred list` and in the API's `operations`; the API's `operation` stays
  for one release, empty for a longer list.
- `aimem identity peer provision` issues one credential that lists every
  operation the team service uses, into `aimem-peer.token` beside
  `aimem-hub-id`, instead of seven credentials in seven files. It never
  revokes a credential it did not issue in that run (one whose bearer it
  could not write is revoked, as `cred issue` does). On a peer
  provisioned by an earlier release it names the per-operation files and
  the single-operation credentials that are still active, each with its
  revoke command, for after the team service uses the new file. A rerun
  after a run cut short names a credential that nobody holds, and a
  third active credential of an operation is refused before anything
  changes, with the credentials to choose from.
- The published schema of the credential issue body takes an empty
  `operation` and a null `operations` as absent, as the hub always did,
  and the 400 for both forms says that both carried a value.

### Fixed

- `aimem serve` checks that no other service answers on its socket before
  it opens any store. A second `serve` beside a running service used to
  open and migrate every project store first, and only then stop with
  "another aimem is already serving". A newer build run that way moved an
  installed client's stores past its schema, and every hook of every
  session then failed until the client was upgraded. A socket file that
  nothing answers on still lets `serve` start, as before.
- The commands that take no flags (`serve`, `tui`, `import-group-config`,
  `health`, `projects`, `state-root`, `version`, `append`, `submit`,
  `submit-claude`, `submit-codex`, `failure-recall`, `import-events`,
  `import-memories`, `spool-flush`) refuse any argument, `-h` and
  `--help` included: they print usage and exit 2 before they read stdin,
  ask the service or touch the state root. They used to ignore it, so
  `aimem serve -h` ran a real service. No hook or service line written by
  any release passes an argument to them.

### Upgrade notes

- **The access schema moves from 12 to 13, one way.** Each peer
  credential's operation becomes a list of that one operation; its ID,
  bearer, times and state are kept. After the upgrade a v0.23.0 hub
  starts, but answers the identity commands (`aimem identity peer list`
  among them) with 503 "access store unavailable". The way back is the
  state copy the installer makes: v0.23.0 serves from it again.
- **A hub that serves aicrew: the hub, then aicrew, then `peer
  provision` again.**
  1. Upgrade the hub. Before that, `peer provision` of this release
     issues nothing against it: the hub answers 400 to the list of
     operations, and the command says that nothing was issued.
  2. Upgrade aicrew to its release that reads `aimem-peer.token`.
  3. Run the same `aimem identity peer provision` command again, with
     the same service, `--endpoint`, trust flag and `--output-dir`. It
     writes `aimem-peer.token` beside the old per-operation files,
     leaves those files and their credentials as they are, and lists
     the old credentials with their revoke commands.
  4. Once aicrew uses the new file, revoke the old credentials with the
     printed commands, or let them expire, and delete the old files.

  Until then each operation has two active credentials, the most the
  hub allows, so a second new credential for the peer is refused:
  `peer provision` lists the credentials to revoke, and `cred issue` and
  `cred rotate` answer 409. After one old credential of an operation is
  revoked, a new credential for that operation is issued.
- **A build from source does not migrate an existing store unless told
  to.** A binary whose version is not a release (`aimem version` prints
  `dev`) refuses to move an existing project store, access database or
  messages database to its newer schema: `serve` exits 1 before it
  listens, and the message names the store, both schemas and the
  setting that allows it. To migrate that root on purpose, set
  `AIMEM_DEV_MIGRATE` to the state root in the command's own
  environment; a value in the environment file (`~/.config/aimem/env`)
  is not read for it. docs/DEVELOPMENT.md (rule 4) has the details. A
  release build behaves as before.

## [0.23.0] — 2026-12-15

A typed task size and the team service's gate inputs, a document-sync
fix, and an SQLite update. A task gets a typed size (XS to XL, or not
set) that only triage sets; the team service's peer reads carry it and
each granted project's review gates record. A tracked shared document
now moves automatically only in a checkout that has the documents branch
checked out; the handoff still moves on any branch, and the documents
move as before when git gives no answer about the branch. **The project stores move from schema 28 to 29, one way**:
after the upgrade an older hub binary starts but does not open them
(below), so the way back is the state copy the installer makes. The
access schema stays at 12 and `messages.db` at 8. Upgrade the hubs
first: an older hub serves the new clients except for setting a size,
which it refuses with nothing written. Read the upgrade notes before
upgrading a hub.

### Data integrity

- A shared document that git tracks was published by a checkpoint in
  any checkout that bound it, on any branch, and the periodic sync wrote
  the hub's text into every such checkout: a draft on a feature branch
  in a linked worktree reached the hub, and the next sync fast-forwarded
  it into the main checkout, where git then showed the file as modified.
  A bound file that git tracks now moves between the hub and a checkout
  automatically only while that checkout has the documents branch
  checked out: `"docs_branch"` in `.aimem.json`, else the branch
  `origin/HEAD` names. Elsewhere the checkpoint, the periodic sync and
  `aimem docs sync` leave it alone and say so in one line naming the
  document, the branch and the documents branch: the automatic writers
  once for each text or hub revision, `aimem docs sync` on every run, and
  it never says "in sync" while it holds a document back. `aimem docs
  push` and `aimem docs pull` move it by hand on any branch. The handoff (the
  bound document named `SESSION-STATE`), tracked or not, any untracked
  bound file and a checkout outside git are unchanged: a project that
  commits its handoff still sees the sync write the hub's text into it
  on any branch.
  An edited file still gets a conflict preview and is never overwritten.
- An automatic writer no longer publishes a text equal to an older
  revision the hub kept; it says so once, and `aimem docs push` publishes
  it when that is meant.
- Session start no longer creates a missing handoff in a checkout that
  another binding of the same project governs (the main checkout of its
  linked worktree, or a directory above it with a `.aimem.json` of the
  same project); it names the path of the project's handoff instead.

### Added

- `"docs_auto": false` in `.aimem.json` turns automatic publishing of
  the bound documents off for that checkout; the file is per checkout,
  so set it in each checkout that should not publish.
- `aimem docs log <name> -n N` shows the N newest revisions; without it
  every revision the hub kept is shown. A revision's writer now names the
  checkout (`@` and its record key) and the session (`s:`) as well as
  `host/client`, so two checkouts of one machine are told apart. The hub
  stores the label as text; nothing reads it but people.
- A task has a typed size: XS, S, M, L or XL, or not set. Triage sets
  it (`size` on `POST /v1/tasks/{id}/triage` and the MCP tool
  `triage_task`, and `aimem task size --task ID --size M --revision N`),
  with triage's right: in a team conversation the coordinator only, and
  never while a team manages or reserves the task, so a size is set
  before the task is taken and cannot be changed, raised included, while
  it is held. Update and create refuse a size and keep the task's; each
  change is a revision in the task's history. A size written in a title
  stays free text and is never read. The task reads carry `size` when it
  is set.
- The team service's peer reads carry both facts its gate check needs.
  task.read and every board.read entry carry `size` (null when not set,
  at the entry's revision on the board), and each project of team.read
  carries `review_gates`: `status` set or not_set, `external_review`
  and `external_reviewer`, both null when not set, which is never none.
  The record names one forge login for the project's own repository and
  binds no host. review.read and the reservation read scope are
  unchanged.

### Fixed

- MCP `triage_task` with `"next_action": null` no longer clears the
  task's next action: a null is the same as an absent argument, as it
  already was over HTTP and for the size.

### Changed

- The SQLite driver `modernc.org/sqlite` moves from 1.62.0 to 1.64.0
  (#450). The driver update alone changes no schema (the release moves
  the project stores to schema 29 for the size, above); a store written
  by v0.22.0 was opened, read and written by the new build unchanged.

### Upgrade notes

- The project stores move to schema 29 (a size column on tasks), one
  way: after the upgrade an older hub binary still starts, but skips each
  project store ("database schema v29 is newer than this binary (v28)"),
  answers its tasks with a storage failure and writes nothing to it, so
  the way back is the state copy the installer made. No task gets a
  size from the upgrade. An older client keeps working: its updates keep
  a task's size. A newer client against an older hub is refused when it
  sets a size, with nothing written. An older team service ignores the
  new keys; a newer one against an older hub finds them absent and reads
  both facts as unknown.

- A tracked bound document in a checkout that is not on its documents
  branch stops publishing after the upgrade; the handoff is not one of
  them. Where the documents branch
  is not the one `origin/HEAD` names, or the clone has no `origin/HEAD`
  (`git remote set-head origin --auto` sets it), set `"docs_branch"` in
  that checkout's `.aimem.json`.
- Without a `git` program, or where git gives no answer the client can
  read (a damaged index, a repository it refuses for its owner, no answer
  within two seconds), the documents move on any branch as before; one
  line says so and names what git answered, once per session at a
  checkpoint and once a day from the periodic sync.
- An older client ignores `"docs_branch"` and `"docs_auto"` and keeps
  publishing as before; upgrade every machine whose checkouts share a
  tracked document. The documents change needs no hub change: for it,
  the hub and the clients can be upgraded in either order.

## [0.22.0] — 2026-12-13

A minor release of the shared-document sync (#486): one sync record per
checkout instead of one per project, a file the checkout never synced
adopted at the hub's matching revision or held as the checkout's own
copy, and the docs commands reworked, `aimem docs push` without a name
included. **No schema changes**: the access schema stays at 12, each
project's store at 28 and `messages.db` at 8, and nothing changed on the
hub side. A v0.21.0 hub serves v0.22.0 clients, and the hub and the
clients can be upgraded in either order. Read the upgrade notes before
upgrading a machine whose checkouts share documents.

### Data integrity

- Two checkouts of one project on one machine (two clones, a linked
  worktree with its own `.aimem.json`, or a nested directory with one)
  shared one shared-document record, so a checkpoint in one checkout
  published its file against the revision another checkout had synced,
  and the hub accepted it: a stale committed handoff could replace a
  newer one with no notice. Each checkout now keeps its own record under
  `<state>/docsync/<project>/`, and the periodic sync reconciles every
  recorded checkout instead of the last one a checkpoint ran in. The
  record of the project from an older version becomes the record of the
  checkout it last named; every other checkout starts as never synced.
  A directory inside a checkout that binds the same document of the same
  project is refused on both sides until one binding is removed. Two
  spellings of one checkout (a Windows junction, which is not resolved)
  share one record: the checkout takes the other spelling's record over,
  and the sync drops a second record of the same directory. A recorded
  checkout that is missing (an unmounted volume, a renamed parent) keeps
  its record and its sync base for 30 days and is skipped meanwhile.
- A file `aimem docs merge` left with conflict markers was fast-forwarded
  by the next sync once the hub moved on, losing the local side of the
  conflict, and once one of its conflicts was resolved the next
  checkpoint published the remaining markers to every machine. While such
  a file still holds a line beginning `<<<<<<< local (` or `>>>>>>> hub
  rev `, it is now neither published by the checkpoint or the sync nor
  merged by the sync, `aimem docs push NAME` refuses it (`--force`
  publishes it as it is), and session start names the first such line.
  Only a file `docs merge` left with markers is scanned, so a document
  that quotes such lines publishes as before. The flag belongs to the
  file, not to one hub's record entry: a checkout moved to another hub
  keeps it, so such a file is published to no hub and is not created on
  a hub that lacks the document.
- The checkpoint, the sync and the docs commands each read a checkout's
  record, may wait on the hub, and write it back; a write could undo what
  another one recorded meanwhile, such as a merge's markers and base. A
  write now changes only the documents its writer changed, under a short
  lock on the record that is never held across a hub request. Session
  start, `aimem docs push NAME`, `aimem docs pull` and a clean `aimem docs
  merge` write their record entry only if it is still the one they read
  before their hub request.
- The sync, `aimem docs pull`, `aimem docs merge`, `aimem handoff compact`
  and the MCP `update_doc` tool wrote a bound file after their hub
  requests without looking at it again, so an edit saved meanwhile was
  lost. Each now writes only while the file still holds the text it read.
  `update_doc` also no longer rewrites a bound file that holds text the
  hub does not have; it says so and names `aimem docs merge`.
- `aimem docs pull` replaced a file `aimem docs merge` left with conflict
  markers, the only copy of its local side, because its hash was the
  recorded one. It now refuses, and `--force` saves the text first.
- With two checkouts of one project bound to different hubs, one hub's
  periodic sync could publish the other checkout's edit to it. A hub's
  sync now reconciles and publishes only the checkouts bound to it. A
  machine still keeps one hub per project, so the periodic sync of the
  other hub does not reconcile that checkout's documents: its checkpoints
  publish them to its own hub, and session start and `aimem docs list`
  there say that the machine's sync runs with another hub and that
  `aimem docs sync` in the checkout reconciles them.
- A record entry now names the hub it was synced with, by the hub's URL,
  so an alias renamed in the hub list is still the same hub. A checkout
  whose binding moved to another hub reads its documents as never synced
  there (adopting a revision that hub kept, or asking which text it
  keeps) instead of publishing with the old hub's revision number, which
  the new hub accepted when its own number matched. Entries written by
  an older version name no hub; they are taken as the hub the checkout
  binds now and named at the next write.
- A checkout moved to another hub while a push, pull, merge, sync or
  checkpoint was waiting for the first hub had the first hub's answer
  recorded for the second, so the second hub could later accept an edit
  over its own text. Each writer now reads and records for the hub it
  asked, and records nothing, and writes nothing into the checkout, once
  the binding names another hub; it says so. A checkpoint or sync that
  chose its hub before the move publishes nothing; the checkout's next
  checkpoint publishes to the hub it binds now. `aimem docs push --all`
  and `aimem docs sync` carry the hub they chose in the same way, the
  default hub included, and fail naming the hub when the checkout was
  moved meanwhile to a hub this machine has not configured, or the hub
  they chose was removed from this machine, instead of reporting that
  nothing needed publishing.
- A conflicted `aimem docs merge` wrote the conflict markers into the
  file before it recorded that the file holds them, and a failed record
  write went unnoticed, so the file could later be published with its
  markers. The merge now records the flag first; when the record cannot
  be written it fails and leaves the file as it was. The docs commands,
  the checkpoint, the sync and `update_doc` say when a record could not
  be written.
- `aimem docs pull` installed a hub answer older than a revision the
  checkout recorded while the pull waited (a push meanwhile), rolling the
  file back. Such an answer is now refused, and the pull can be run
  again.
- Session start read and created the handoff at `docs/SESSION-STATE.md`
  even when `.aimem.json` declares another file of that name and the
  default file is absent, so a declared handoff was shadowed by a new
  default file and stranded. Session start, the handoff line of `aimem
  handoff compact` and `aimem doctor`'s handoff check now use the
  declared file, as the commands and the checkpoint do. The binding
  notices at session start also appear when the only binding is the
  absent default handoff.
- A checkout whose `.aimem.json` cannot be parsed published its documents
  to the default hub. Its documents now go to no hub: the checkpoint and
  the sync name the file and keep its record, and the docs commands and
  the MCP tools refuse. A binding naming a hub this machine has not
  configured is named at session start and by the docs commands.
- `aimem docs merge` on a file that already equals the hub's revision
  could clear the markers another merge had just recorded; it now records
  only if the entry is still the one it read.
- With no default handoff file and a declared file of the same document
  name, `aimem docs list`, `push NAME` and `pull` acted on the default
  path; they now act on the declared file, as the checkpoint does.
- A bound file that cannot be read (for a reason other than its absence)
  was skipped silently, and `aimem docs push --all` reported success. It
  is now a failed document, and `aimem docs list` says it cannot be read.
- An old record whose replacement could not be written, whose
  replacement's state could not be determined, or whose checkout file
  could not be read, was removed anyway; it is now kept for the next run.

### Changed

- A bound file a checkout has never synced is compared with the three
  newest revisions of the same size that the hub kept. One equal to such
  a revision is recorded as synced at it (an older one is then
  fast-forwarded by the sync), instead of being refused at every
  checkpoint and given a "base rev 0" preview in which the whole file is
  one conflict. One equal to none of them is the
  checkout's own copy: it is not published, costs no hub request while
  neither its text nor the hub's revision changes, and session start
  explains the two choices once, then says
  in one line since when it has not reached the hub and how many local
  updates it holds. `aimem handoff compact` prints the same line and the
  hub's current revision, read in one request bounded at 1.5 s (when the
  hub does not answer in that time it says so), and compacts.
- A checkout with no handoff gets the hub's at session start, in the one
  request session start already makes, and a declared document it never
  had is created at the next sync. A file the checkout synced and then
  removed is not re-created; session start says how to restore or retire
  it. Nothing is created or recorded when the hub does not answer.
- Merge previews are written under the state directory beside the
  checkout's record, never inside the checkout, so `git add` cannot pick
  one up; a preview an older version left in the checkout is removed by
  the next sync when its first line is the preview header.
- `aimem docs push` without a name lists what it would push and exits 2,
  also when nothing is pending; `aimem docs push --all` pushes every
  changed bound document. Every form exits non-zero when a document was
  not published, an own copy that waits included. `aimem docs push NAME`
  refuses a nested binding of the same document, as the checkpoint does,
  and `--force` publishes.
- `aimem docs pull --force` saves the text it replaces under the state
  directory first and prints the path.
- `aimem docs list` lists every binding and marks a file that was never
  synced, an own copy, unresolved conflict markers, a file removed from
  the checkout (the default handoff included) and a bound file the hub
  does not hold. `aimem docs merge` removes a `<file>.merge` in the
  checkout only when its header shows an older version wrote it. On a
  removed handoff, a retired document or unresolved markers, `push`,
  `merge`, `diff` and `rm` now say what that state needs; the unknown-subcommand
  error lists every subcommand; the size notice names the 64 KB a shared
  document should stay under and the hub's 256 KB limit.

### Upgrade notes

- **The record moves to one file per checkout, and an older client does
  not read it.** At its first sync, checkpoint or docs command, v0.22.0
  turns the project's record (`<state>/docsync/<project>.json`, with the
  last checkout in `<project>.dir`) into the record of the checkout it
  named, under `<state>/docsync/<project>/`, and removes the old files.
  Every other checkout of the project starts as never synced: its file is
  adopted at the hub's matching revision, or held as its own copy (below).
  Do not run a machine on an older aimem after it upgraded. If it is run,
  v0.21.0 finds no record, and what it does depends on the file's text:
  - A file that differs from the hub's current revision is refused by
    the hub as diverged ("diverged on the hub: rev N ... pull, merge, and
    push again"; its `docs push` still exits 0). Its sync also writes a
    merge preview into the checkout (`docs/SESSION-STATE.md.merge`) and an
    old-format `<project>.dir`. Back on v0.22.0, the next sync removes
    that preview, keeps the new record, and publishes the edit made
    meanwhile when the hub has not moved since.
  - A file equal to the hub's current revision is recorded by v0.21.0's
    next checkpoint as synced at that revision. From then on its
    checkpoints publish later edits as usual, with no notice. Back on
    v0.22.0, the sync takes up the revision the older client published.
- **`aimem docs push` without a name no longer publishes.** It lists what
  it would push and exits 2, also when nothing is pending. Use `aimem
  docs push --all` for every changed bound document, or `aimem docs push
  NAME` for one. A script or alias that ran the bare form must change.
- **The own-copy question.** A bound file that a checkout never synced is
  compared with the hub's revisions of its document: the three newest
  ones of the same size. A file equal to one of them is recorded as
  synced at that revision. A file equal to none of them, one equal to a
  revision older than those three included, is not published.
  Session start says so once, then in one line at each start since when
  and with how many local updates. The person chooses with one of two
  commands: `aimem docs pull NAME --force` takes the hub's text, saving
  this one under the state directory first and printing the path, and
  `aimem docs push NAME --force` publishes this one over the hub's, which
  keeps its revision in its history. `aimem docs diff NAME` compares them.
  A second checkout or a newly cloned workspace whose committed handoff
  differs from the hub's meets this question after the upgrade. A bound
  file whose document name the hub does not hold is not asked about: the
  next checkpoint publishes it as the document's first revision.
- **The MCP tool `update_doc` answers differently for a bound file with
  local text.** It still updates the hub's document, but it no longer
  rewrites a bound file that holds text the hub does not have. Its answer
  then ends "bound file ... was NOT rewritten: it holds local text the hub
  does not have; run `aimem docs merge NAME` in the checkout to merge the
  two". An agent that relied on the file being rewritten runs that merge.

## [0.21.0] — 2026-12-11

A minor release: team roles (architect and reviewer) and review records on
a task, with the team service's new peer operation `review.read`. **Two
one-way schema steps in one upgrade**: the access schema moves from 10 to
12 and each project's store from 27 to 28; `messages.db` stays at 8. Read
the upgrade notes before upgrading a hub.

### Added

- **Review records on a task.** A review of a pull request is kept on the
  task it delivers as a typed record: the pull request's URL, the full
  commit SHA reviewed, the verdict (`READY_FOR_HUMAN_MERGE`,
  `RETURN_TO_IMPLEMENTATION` or `REVIEW_COULD_NOT_RUN`), the level, an
  optional `OWNER-RISK:` line and the body. The hub stamps the writer
  (user and token), the aicrew team and the context (team conversation
  with the member's role, or personal session). aimem stores them and
  counts nothing (docs/KANBAN-QUICKSTART.md, "Review records").
  - Who writes: every member in a team conversation, for its own team, also
    on a task another member reserved; in a personal session, a user with
    an architect or reviewer role in the team and a grant on the project,
    a read grant being enough. A token whose own scope is read-only writes
    none. A user without a role is refused `not_a_team_member` and a team
    not granted the project gets 404, both audited.
  - `aimem task review add|list` and the MCP tools `add_task_review` and
    `list_task_reviews`. A personal session lists the two tools only when
    its user holds a team role at the session's start (the identity
    answer's new `holds_roles`); a team conversation and the hub's `/mcp`
    always list them, and by name they work everywhere.
  - Nobody changes or deletes a record except the hub administrator, who
    can redact or edit its body only: `aimem admin reviews find|redact|edit`,
    as for comments. Every such call is audited as `task_review.change`,
    with whether it wrote; repeating a change writes nothing again and
    records it.
  - aicrew reads the records of its team's projects with a new peer
    operation, `review.read`: a feed with a cursor and one task's records,
    each with the writer's architect and reviewer roles in the team as of
    the read. `aimem identity peer provision` writes its credential into
    `aimem-review-read.token`.
  - New routes: `POST` and `GET /v1/tasks/{id}/reviews`,
    `GET /v1/tasks/{id}/reviews/{rid}`, `GET /v1/admin/reviews/{rid}`,
    `POST /v1/admin/reviews/{rid}/change` (admin), and
    `GET /v1/identity/peers/{service_id}/review-reads/{team_id}` with
    `…/tasks/{project}/{task_id}` (`review.read`, TLS).
- **Team roles: architect and reviewer.** The hub administrator assigns a
  user the role architect or reviewer in an aicrew team profile
  (`aimem identity team roles|role-set|role-clear`, over the hub's TLS
  listener). A role grants no access of its own. A user the administrator
  marks (`aimem access role-taking --allowed on`) may also take a role for
  at most 24 hours from the user's own session, in a team that is granted a
  live project the user holds a grant on. A team conversation never takes one:
  the hub refuses the taking routes there.
  - A user reads its own roles with `aimem roles` and the MCP tool
    `my_roles`. A personal session's start names them in one line when the
    user holds a role or may take one (one bounded hub read; no line when it
    cannot be read). In a team
    conversation `session_context` reports them, marking its own team.
  - The MCP tools `take_team_role` and `end_team_role` are listed only for a
    marked user; called by name otherwise, the hub refuses them.
    `/v1/access/identity` answers `may_take_roles`.
  - aicrew reads who holds a role in its own team with the `team.read`
    credential: `GET /v1/identity/peers/{service_id}/team-reads/{team_id}/roles`.
  - New routes: `GET /v1/identity/peers/{service_id}/teams/{team_id}/roles`,
    `PUT` and `DELETE …/roles/{user_id}` (admin, TLS),
    `PUT /v1/access/users/{id}/role-taking` (admin), `GET /v1/access/roles`,
    `POST /v1/access/roles/takings` and
    `DELETE /v1/access/roles/takings/{id}` (a user's own token).

### Upgrade notes

- **Two one-way schema steps, in one upgrade.** A hub on v0.20.0 takes
  both after it runs v0.21.0. Each project's store moves when the hub's
  start opens it to scan its tasks; the access store moves when it is
  first opened, at the first request that needs it, so a successful start
  alone does not show access schema 12 on disk:
  - the access store moves from schema 10 to 12. Schema 11 adds
    `users.may_take_roles` and the tables `team_roles` and
    `team_role_takings`, with every existing row kept, no user marked and
    no role held. Schema 12 rebuilds the peer credential table so its
    operation check allows `review.read`, keeping every credential with
    its operation;
  - each project's store moves from schema 27 to 28, which adds the table
    `task_reviews`, empty.
- **Do not roll back the binary alone.** Both schema steps are one-way,
  and the previous release cannot open the upgraded stores. If the binary
  was rolled back, restore the state copy the hub installer made. The sign
  of this state: on the previous release's binary, `GET /v1/access` with
  an admin token answers 500 `{"error":"access store unavailable"}`, and
  the log says "access schema 12 is newer than supported schema 10".
- **Upgrade the hub before the clients use the new commands.** Against an
  older hub, the new commands say so:
  - `aimem roles`: "the hub does not serve team roles: upgrade the hub to
    a release with team roles";
  - `aimem task review` and `aimem admin reviews`: "the hub does not
    support review records: upgrade the hub to a release with review
    records".

  Either message means that the hub needs the upgrade.

  An older client against the new hub sees nothing new.
- **The new peer operation `review.read`.** After the hub upgrade, run
  `aimem identity peer provision` again for aicrew, with the same service,
  `--endpoint`, trust flag and `--output-dir`. It issues the `review.read`
  credential into `aimem-review-read.token` and leaves every other
  credential as it was (docs/PILOT-HUB-RUNBOOK.md, step 3).
- **The role commands.**
  - The administrator lists, assigns and clears roles with `aimem identity
    team roles|role-set|role-clear`, over the hub's TLS listener.
  - The administrator marks the users who may take a role themselves with
    `aimem access role-taking --user-name NAME --allowed on|off` (or
    `--user-id ID`).
  - A user reads its own roles with `aimem roles`.

## [0.20.0] — 2026-12-10

A minor release: a project's review gates on the hub, with a new route
pair (`GET` and `PUT /v1/projects/{p}/review-gates`), the `aimem project
gates` command and the read-only `project_review_gates` MCP tool. The
process and repository reads and writes now follow the same rules. No
schema changes: the project schema stays at 27, the access schema at 10,
and `messages.db` at 8. **Two behavior changes** are named under Upgrade
notes: `aimem process pin` with a hub entry that has only a checkpoint
token, and `aimem process show` with a hub list that names no usable hub.

### Added

- **A project's review gates on the hub.** A person records, for each
  project, whether an external reviewer reviews its pull requests
  (`external_review`: `required` or `none`) and, when required, the forge
  account the external review is posted from (`external_reviewer`):
  `aimem project gates set|clear` on the hub host, as the repository is
  set. `required` needs the project's repository, since that account is
  on its forge; `none` does not, so a project with no forge records
  none. Every change is kept in the project's history with the values
  before and after. A session reads the record with `aimem project gates
  show` in its checkout or in a team conversation, and with the
  read-only `project_review_gates` MCP tool, also for a project whose
  tasks are off; `aimem project show` prints it too. A checkout reads with
  its own task credential, never the hub entry's checkpoint token, and a
  grant reduced to read still reads it. A project without the record
  answers "not set", which means unknown: the session asks the person,
  and never reads it as "no external review". A read that fails or is
  cut short, and an answer that disagrees with itself, are an error and a
  failing exit status, never a policy. Outside a checkout, `gates show`
  reads this host's store only on a machine with no hub list; any other
  state of the list it cannot settle (unreadable, malformed, a null
  entry, several hubs and none selected) is an error. The history of
  changes is an admin's. Only an admin writes it: an ordinary token, a team
  session and every MCP client are refused, and there is no write tool.
  The record does not name whose other reviews count and holds no review
  count; a pull request still needs a review from an identity other than
  its author. Routes: `GET` and `PUT /v1/projects/{p}/review-gates`.

### Changed

- `aimem process pin` reads with the checkout's task credential, the one
  the task tools use (the project-local credential, or the hub entry's
  task credential), never the hub entry's checkpoint token, and with no
  write check: a grant reduced to read now reads the pin, and the hub's
  answer decides. **A hub entry that has only a checkpoint token is now
  refused** with the command that adds a task credential (`aimem hub
  task-token NAME <ordinary-token>`); before, it read the pin with the
  checkpoint token.

### Fixed

- The process selection's and the repository's history, and who selected
  the process, are answered only to an admin token and the local socket,
  as the documents say. A legacy writer token was answered both
  histories and told who selected.
- `PUT /v1/projects/{p}/repository` refuses a body with anything after
  its object, a `null` field, `clear` that is not `true`, and `clear`
  beside any other field, an empty one included; the record and its
  history are unchanged. `PUT /v1/projects/{p}/process` refuses a body
  with anything after its object. `aimem project repo` sends neither.
- `aimem process show` outside a checkout bound to a hub reads this
  host's store only when the machine has no hub list. A hub list that
  names no hub it can use (unreadable or malformed, empty, a null entry,
  several hubs and none the default) is an error that names it; before,
  it fell back to this host's store, which may hold another project of
  the same name. A team conversation decides the same way.
- A review gates answer for another project than the one asked for is an
  error in every reader (`gates show`, `project show`, the
  `project_review_gates` MCP tool), and no reader shows or relays a note
  from the hub: a not-set answer carries the reader's own note, and a set
  one none. The MCP tool returns the checked answer, not the hub's text.
- The CLI's reads from the local service and from the hub refuse an
  answer longer than 1 MiB instead of reading its first 1 MiB, which
  could parse as a whole answer. A hub answer that is cut short or over
  the limit is a failed read whatever its status: never a refusal, a "no
  process is selected", or an outage that lets the last-observed or the
  pinned process stand in for the hub's answer.

### Upgrade notes

- **Hubs first, then workstations.** The review gates route, the admin
  rule on the process and repository histories and the stricter write
  bodies are the hub's. A workstation on 0.20.0 asking a 0.19.0 hub for
  the review gates gets an error, which it reports as unknown, never as
  "no external review". Upgrade each hub with its one-liner, then each
  workstation with the one-line install for this version.
- **Behavior change: `aimem process pin` needs a task credential.** It
  reads with the checkout's task credential, never the hub entry's
  checkpoint token. A hub entry that has only a checkpoint token is now
  refused with the command that adds one: `aimem hub task-token NAME
  <ordinary-token>`. A coordinator that fills offers with `process pin`
  sets the task credential before the upgrade.
- **Behavior change: `aimem process show` outside a bound checkout.** It
  reads this host's store only when the machine has no hub list
  (`hub.json`). A hub list that names no hub it can use (unreadable or
  malformed, empty, a null entry, several hubs and none the default) is
  now an error that names it; before, it read this host's store. Name
  the hub in the checkout's `.aimem.json`, set a default (`aimem hub
  default NAME`), or remove an empty list.
- The review gates are a new key of each project database's meta table:
  no schema change and no migration. An older hub never reads the key,
  so moving back to it leaves the record in place, unread.

## [0.19.0] — 2026-12-09

A minor release: `messages.db` moves from schema 7 to schema 8, and it is
one-way, since aimem 0.18.0 and earlier refuse to open a `messages.db` of
schema 8. The project schema stays at 27, and the access schema at 10. A
message that meets a session in a turn no longer wakes it or counts toward
its hourly bound, the release of a held conversation tells the names whose
send was refused, and in team mode a coordinator may comment on a task its
own team holds.

### Upgrade notes

- **`messages.db` schema 8 is one-way.** The local service moves the
  messages store to schema 8 at its first open. aimem 0.18.0 and earlier
  then refuse to open it, so going back to 0.18.0 needs the copy of the
  state root taken before the upgrade (docs/ADMIN-MANUAL.md, "Upgrades");
  messages written since the upgrade are not in it.
- **Hubs first, then workstations.** The coordinator's comment on a held
  task is the hub's: a 0.18.0 hub still refuses it with `task_held`,
  whatever the client's version. Upgrade each hub with its one-liner, then
  each workstation with the one-line install for this version.
- **Clients: the one-line install for this version, then the restarts.**
  An older service refuses the new optional fields of a delivery
  (`mark`) and of a wait (`turn`). The installers stop the service
  before they replace the binary and start it after, so a hook or a
  waiter of the new binary never meets the old service process; while
  the service is stopped it finds no service, as in any upgrade. A
  waiter already running from the old binary sends neither field. Where
  the binary is replaced by other means while the old service runs, a
  delivery point shows its no-messages line with the refusal, and a
  waiter of the new binary is refused and ends until the session arms
  it again, until the service is restarted.

### Changed

- In team mode, a coordinator of the team that holds a task may add a
  comment to it, so an escalation's request is on the board while the
  team waits for its answer. The hold's binding decides: a team binding
  of the same service and team. The comment changes no state, field,
  revision, holder or fence. A coordinator of another team is still
  refused with `task_held`, every other team role with
  `role_forbidden`, and personal mode keeps its answers.

### Fixed

- A message that meets a session in a turn no longer wakes it or counts
  toward its hourly bound of wakes: the turn's own delivery points give
  it. The service knows a turn from the delivery points (a prompt marks
  it running; the end of a turn, and a start not after a compaction,
  mark it idle) and from the waiter's own reading, which in OpenCode is
  the session's `time.idle`. Before, twenty messages during one long
  turn used up the bound, and the next message after the turn woke
  nobody for the rest of the hour. `aimem names wakes` now says what each
  message met: a wake, the bound, a turn, or waking off; only a wake
  counts. The limit: an interrupted turn reads as in a turn until the
  next prompt or end of a turn; where OpenCode's `time.idle` cannot
  be read, the waiter says idle and a message during an OpenCode turn
  counts as before; and a prompt that comes between a waiter's reading
  of its turn and its request is overwritten by that older idle.
- The service's notice that a conversation is held no longer wakes a
  session, and the release of a hold expires that notice wherever it
  was not read yet, so nobody reads "held" about a released
  conversation.
- The release of a hold now tells each name whose send was refused while
  it was held, and that is still a participant, that sends are accepted
  again and that the refused send was not delivered. The name reads it
  at its next start or prompt; with waking on, the notice wakes it once
  when it is idle first (after its turn, if it was in one), and that
  wake counts within its bound. Before, nobody was told,
  and a held sender's waiting session never learned to send again.
  `aimem conversations release` says so after the released line.
- `aimem permissions setup` records the answer no only for `n`, `no` or
  an empty line. A line that is neither yes nor no, such as one with a
  byte a terminal left before the typed letter, now changes nothing and
  the same question is asked again at once, up to three times; after the
  third, nothing changes for that client and the next setup asks again.
  Before, such a line was recorded as no. More kinds of terminal replies
  are removed from the answer line, so a `y` typed after them reads as
  yes; no other byte is trimmed or folded. Where an answer cannot be
  recorded, the message names the answer typed (yes or no). Where one of
  `send` and `find` is already allowed, or decided by a person's own
  rule, the question asks about the other alone and no longer promises
  what a yes cannot allow; the summary after a client whose tools differ
  names exactly what `aimem permissions allow` would allow.

## [0.18.0] — 2026-12-09

A minor release: a new command, `aimem permissions`, and a new question in
the client install. No schema changes: the project schema stays at 27, the
access schema at 10 and the messages store at schema 7. A woken Claude
Code or Codex session can now reply without a prompt, once the person
allows aimem's `send` and `find` for that client.

### Upgrade notes

- **The installer asks whether a woken session may reply.** A client
  install now asks once, on a terminal, for each of Claude Code and Codex
  found on the installer's PATH (`aimem permissions allow` sets one it
  does not find): may a session call aimem's `send` and `find` without
  asking? The default is no. With yes it writes that client's documented
  rule in the person's own file (Claude Code: `mcp__aimem__send` and
  `mcp__aimem__find` in `permissions.allow` of `~/.claude/settings.json`;
  Codex: `approval_mode = "approve"` in `[mcp_servers.aimem.tools.send]`
  and `[mcp_servers.aimem.tools.find]` of `~/.codex/config.toml`).
  With no terminal it changes nothing unless `AIMEM_MESSAGE_TOOLS` names
  the clients (`claude,codex`, `all`, or `none`). This replaces the
  line the 0.17.0 notes asked a person to add to Codex's configuration
  by hand: where that line (`default_tools_approval_mode = "approve"`)
  is already there, it is kept, counts as the person's own entry, and
  the installer does not ask about Codex.

### Added

- **`aimem permissions`** shows, per client, whether `send` and `find`
  run without a question and by whose entry, and changes it: `allow`
  writes the rule above, `revoke` removes exactly what `allow` wrote and
  keeps every entry a person added. The answer allows those two tools
  only: no other aimem tool, no command, and no change of a client's
  sandbox, approval policy or permission mode. Without it, a woken Claude
  Code session in auto mode had its reply refused by the permission
  classifier, and a woken Codex turn waited for an approval nobody gave.
  OpenCode's default permissions already allow the tools, and aimem
  writes nothing for it. A file aimem cannot change safely (not valid
  JSON or TOML, an unexpected shape, read-only) is left as it was and
  reported; `uninstall-user` revokes before it removes the binary
  (docs/MESSAGES.md, "Letting a woken session reply").

## [0.17.0] — 2026-12-08

A minor release: `messages.db` moves from schema 5 to schema 7, and it is
one-way, since aimem 0.16.0 and earlier refuse to open a `messages.db` of
schema 6 or later. The project schema stays at 27, and the access schema
at 10. A message that asks for a reply or is marked important can now wake
an idle session of the name it waits for, in Claude Code, OpenCode 2.x and
Codex, once the operator turns waking on for that name; waking is off for
every name until then.

### Upgrade notes

- **Clients: the one-line install for this version, then the restarts.**
  Check that the local service (`aimem serve`) then runs this version: the
  waiters ask it with a request that an older service does not know, and a
  waiter that meets an older service wakes nothing. Restart running Claude
  Code, Codex and OpenCode sessions.
- **Claude Code:** run `aimem wire` again in each wired checkout. It adds
  the waiter at `Stop` and the `SessionEnd` entries (the waiter's, and the
  delivery's, which frees the name at the session's end). The waiter is
  added only when `claude --version` is 2.1.286 or later.
- **OpenCode 2.x:** run `opencode service restart` once after the install,
  so that its background server loads this version's plugin, which holds
  the waiter.
- **Codex:** the client install (`install.sh`) adds the waiter to
  `~/.codex/hooks.json`. Start an interactive `codex` once and trust the
  new hooks; Codex runs none of them before that.
- **Waking is off for every name.** A person turns it on with `aimem names
  wake on NAME`, from their own terminal (an agent's session is refused),
  and sets the wakes allowed in an hour with `aimem names wake bound NAME
  N` (default 20).
- **The way back.** The first open by this version moves `messages.db` to
  schema 7, which aimem 0.16.0 then refuses: its service logs "the
  messages database has schema 7, newer than this binary's 5", and the
  names, conversations and messages commands answer "the messages store is
  unavailable". The way back is the state copy the installer makes before
  the new binary first opens the state, as for 0.16.0 (docs/ADMIN-MANUAL.md,
  "Upgrades"); messages and names written since the upgrade are not in it.
- **Hubs** need no step beyond the upgrade.

### Known limits

As docs/MESSAGES.md states them, under "Waking an idle session":

- **Claude Code:** only an interactive session is woken; a headless
  `claude -p` session, or one started another way (an IDE extension's, for
  example), is not. A session idle longer than 23 hours is not woken until
  its next turn ends, and after a turn that ended in an API error no waiter
  is armed until the next turn ends. Two orders of events give one wake too
  many; no message is lost in either.
- **OpenCode:** only OpenCode 2.x has a waiter; the plugin for 1.x has
  none. A wake costs one model request more than the message needs. A
  reload of the plugin, or a restart of OpenCode's server, leaves every
  session there without a waiter until its next prompt. On Windows the end
  of a waiter whose OpenCode was killed was not observed; there the bound
  is one request of at most 60 seconds.
- **Codex:** observed only with Codex CLI 0.172.0 and its app server
  0.174.0. It was not observed on macOS, where `install.sh` adds
  the waiter, nor on Windows, where `install.ps1` does not add it and it
  wakes nothing. Another app server version is woken while its answers have
  the form the waiter knows, and `aimem names status` says whether the
  version was observed. Codex marks its control socket experimental. A
  session whose terminal has just closed stays loaded and idle until Codex
  unloads it (30 to 60 seconds in the lab runs), and a wake inside that
  window starts a turn nobody sees, under the session's own approval policy
  and sandbox, bounded by the name's wakes an hour; turn waking off for a
  name whose session is left unattended. A `codex exec` run is not woken.

### Added

- **An idle Codex session is woken when a message waits for its name.**
  The client install (`install.sh`, not on Windows) adds `aimem waiter`
  to Codex's user hooks, in the background (`async`) at each turn's end,
  plus a `SessionEnd` entry; Codex runs them once a person has reviewed
  them. The waiter wakes the session by starting a turn with one fixed
  line on Codex's app-server control socket, where it uses only
  `initialize`, `thread/read` and `turn/start`. It wakes only a thread
  Codex says is idle, on any Codex app server whose answers have the
  form it knows (it was observed on 0.174.0, and `aimem names status`
  says whether a version was observed or is woken on the form), and
  owes the wake to a running turn's end. What it cannot wake is recorded once and
  shown by `aimem names status`, never in the terminal. A session whose
  terminal has just closed can be woken unseen until Codex unloads it
  (30 to 60 seconds observed), bounded by the name's wakes an hour. See
  docs/MESSAGES.md, "The waiter in Codex".

- **`aimem names list` shows each name's waiter on this machine** in a
  column `WAITER`, and `aimem names status NAME` a `waiter:` line:
  armed, ended or unknown, from the waiters' state files. "Armed" means
  a waiter's process is alive, not that a person is watching. See
  docs/MESSAGES.md, "Seeing the waiters".

- **An idle OpenCode session is woken when a message waits for its
  name.** aimem's OpenCode 2.x plugin keeps one waiter per session, armed
  after the session's first prompt, which asks the local service through
  the new `aimem waiter --once`. When a message that may wake the name
  waits, the plugin puts one fixed line into the session with OpenCode's
  `resume`: an idle session starts one turn, a running turn takes it in
  without a second turn, and the plugin's ordinary delivery gives the
  message one step later (the woken turn's first model request sees only
  the line, so a wake costs one model request more). A session on
  OpenCode's background server is woken with or without a terminal
  attached. A reload of the plugin or a restart of the server leaves
  sessions without a waiter until their next prompt; the client install
  no longer rewrites an unchanged plugin file, which reloaded it. Waking stays off until the operator turns it on for the
  name. See docs/MESSAGES.md, "The waiter in OpenCode".

- **An idle Claude Code session is woken when a message waits for its
  name.** `aimem wire` adds the hook `aimem waiter` to a project's
  `.claude/settings.json`, in the background (`asyncRewake`) at each
  turn's end (`Stop`), plus a `SessionEnd` entry, so a session is woken
  after its first turn has ended. Only an interactive session is woken;
  a headless `claude -p` session is not. The hook is added only when
  `claude --version` is 2.1.286 or later. The waiter asks the local
  service again and again, and when a message that may wake the name
  waits, it wakes the session with one fixed line that carries nothing of
  the message; the delivery gives the message in the woken turn. It never
  wakes a running turn: `aimem deliver` now records, in an owner-only
  state file per session, whether a turn runs. Waking stays off for every
  name until the operator runs `aimem names wake on NAME`. See
  docs/MESSAGES.md, "The waiter in Claude Code".

- **The local service can tell a waiter that a message may wake its
  session (rules W1 to W3).** `POST /v1/messages/wait` on the socket
  holds the request until a message that asks for a reply or is marked
  important, and that no delivery point has given to the name yet, waits
  for the name, and answers only `{"waits":true}` or `{"waits":false}`.
  Waking is off for every name until the operator runs `aimem names wake
  on NAME`; `aimem names wake bound NAME N` sets the wakes allowed in an
  hour (default 20), and `aimem names wake off NAME` stops it. On and
  bound are a person's commands, refused from an agent's session as the
  release of a hold is (W4); off is open to any caller. Every wake, and
  every message that stayed over the bound, is recorded once and listed
  by `aimem names wakes`, without any message text. The waiters of
  Claude Code, OpenCode and Codex are the entries above, in this
  release. See docs/MESSAGES.md, "Waking an idle session".

- **A name is free for the next session in its checkout after its holder
  ended.** A Claude Code session's clean end (`/exit`, `/clear`, the end
  of a `claude -p` run, any `SessionEnd`) now releases its claim of the
  checkout's name: `aimem wire` adds the delivery command at
  `SessionEnd`, beside the waiter's entry, and the next session claims the
  name at its start. A session that ends and resumes with its own id
  takes its claim back unchanged. The start hook now gives the service
  its client's process, and the service records it with the process's
  start time; when a later claim finds the name held and that process
  gone, it replaces the holder without `--take-over`, recorded as
  `replaced`. Where the service cannot tell (no process recorded, a look
  that fails, a platform other than Linux, macOS and Windows), the claim
  is refused as before. `aimem names show` prints the recorded process.
  Run `aimem wire` again in a wired checkout to add the `SessionEnd`
  entry. docs/MESSAGES.md, "The claim and the session link".

### Data integrity

- **The messages store moves from schema 5 to schema 7.** Schema 6
  adds the waking settings and the record of wakes. Schema 7 adds five
  columns to `claims`, for the holder's client process and the session
  whose end released a claim, and rebuilds `name_events` with its rows
  and its index, for the new records `released` and `replaced`. Both
  steps run in one transaction when the service first opens the store,
  and the schema number is written once, at its end: an interrupted
  first open leaves the store at schema 5, which aimem 0.16.0 still
  opens, and the next open completes it. A claim made before it has no
  process recorded and is replaced only by `--take-over`. aimem 0.16.0
  and earlier refuse to open the migrated store. The service of 0.16.0
  logs "the messages database has schema 7, newer than this binary's 5",
  and the names, conversations and messages commands answer "the messages
  store is unavailable" until the service is upgraded again.

### Changed

- **An agent's session can no longer release a held conversation
  (rule W4).** `aimem conversations release` posts to the local service,
  which until now carried it out for any caller of its socket; in a goal
  check a session released its own hold that way. The service now reads
  the calling process from the socket and refuses the release when the
  caller has no controlling terminal, carries a client's marker
  (`CLAUDECODE`, `OPENCODE`, `CODEX_THREAD_ID`), or runs under a client's
  executable (`claude`, `codex`, `opencode`), or when it cannot read the
  caller. The refusal tells the session to pass it to its person; the hold
  stays. A person releases from their own terminal; `ssh host command`
  without a terminal is refused (use `ssh -t`). On Windows only the
  client's executable is read, so a scheduler's task and `ssh` without a
  terminal are carried out there (stated limit). Listing the held
  conversations stays open to a session. An agent that deliberately
  disguises its origin on the same host and OS user is not stopped
  (docs/MESSAGES.md, "Who may release").

- **OpenCode 2.0.30 and later: a handoff over the session-start limit
  gets the limit note.** From 2.0.30 OpenCode loads opencode.json's
  `instructions` itself, so `docs/SESSION-STATE.md` reaches the model
  whole, as on 1.x, and the plugin's own copy, cut at 8 KiB with a note
  naming `aimem handoff compact`, was skipped without a word. Where the
  request already carries the handoff and the file is over 8 KiB, the
  plugin now adds that note alone. The 8 KiB limit holds only on OpenCode
  2.0.0 to 2.0.29; the 50-line rule and `aimem handoff compact` keep the
  handoff small elsewhere. The real-host runner's `big` scenario expects
  the note with the whole file from 2.0.30 on.

- **The OpenCode plugin says when it found no `aimem` to run, and why.**
  Since the plugin runs only the `aimem` the person's `PATH` names, a
  missing one left it silent: no journal, no messages, and nothing said.
  It now says so once per project directory an OpenCode server opens, as an item of the first
  session that asks, which starts no turn, and in OpenCode's log (the log
  alone where the host lacks that channel): either no usable `aimem` is on the
  `PATH` OpenCode started with (only absolute entries outside the open
  checkout count), or the only ones found lie inside the
  open checkout, which it names. A home directory that is itself a git
  work tree, with OpenCode started outside any nearer repository, makes
  the home directory the checkout, and the second line then names it.
- The real-host OpenCode runner's `text` scenario
  (`scripts/opencode-plugin-e2e`) finds its fake `aimem` on `PATH` outside
  the project, as every other scenario does; it relied on the launch
  directory, which the plugin no longer uses.
- **The OpenCode plugin runs the `aimem` the person's `PATH` names.**
  Before, it preferred an `aimem` (`aimem.exe`) at the root of the
  project it was opened in, at every prompt, before every model request
  and at each failed shell call: any checkout the person opened could run
  its own binary with their rights. It now runs the first `aimem` in an
  absolute `PATH` entry outside the open checkout, as Claude Code's and
  Codex's hooks do, and resolves that path itself: empty and relative
  entries, and entries inside the checkout (from its top, also when
  OpenCode starts in a subdirectory), are skipped. A link the person made
  outside the checkout is followed. A developer of aimem who built
  `./aimem` in this repository and relied on OpenCode running it now
  installs it, or copies or links it into a directory outside the
  checkout that comes first on OpenCode's `PATH` (docs/INSTALL-CLIENT.md).
- **The OpenCode plugin reads a command's answer whole and within its
  bound.** The failure recall decoded its answer read by read, which could
  alter a character split between two reads; both readers now decode once
  at the end, and an answer past 64 KiB is not used at all.

- **A delivery's second line says truthfully when the messages came**, at
  every point of every client. A start, which is also a resume, `/clear`
  and a compaction, says "at the start of this session or of its
  context". In OpenCode, the session's first ask at the person's prompt
  says "with the person's new prompt", and an ask before a model request,
  also after a tool's result or as the first ask after a restart of
  OpenCode, says "during your turn, before your next step"; the service
  tells them apart by the plugin's label of 0.16.0, with no new field. The
  first line, which the journal skips, is unchanged. An ask without a
  label (a plugin older than 0.16.0, or one that could not register its
  prompt hook) is worded by its point alone (docs/MESSAGES.md).
- **`send`'s description carries the reply rule whole**, from the one
  text every delivery and the server's instructions carry, and says that a
  receipt a message marked "reply required" asks for is that message's
  reply, beside the rule against acknowledgements nobody asked for.
- **The end of a turn reads the header fields of its repeats in one
  query**, instead of loading each message with its text and recipients.
- docs/MESSAGES.md says what a slow Codex ask does: one that answers within
  the hook's 7 seconds puts its text in.

## [0.16.0] — 2026-12-06

A minor release: `messages.db` moves to schema 5, and it is one-way, since
aimem 0.15.1 and earlier refuse to open a `messages.db` of schema 5. The
project schema stays at 27, and the access schema at 10. A message that
asks for a reply and is left unanswered in the turn that put it in is
brought back once at that turn's end, which closes 0.15.1's known limit
that such a message was not offered again.

### Upgrade notes

- **Clients: the one-line install for this version, then the restarts.**
  Check that the local service (`aimem serve`) then runs this version: the
  hook sends it a field an older service refuses. The installer stops the
  service it manages before it replaces the binary and starts it after, in
  the same run; a service run by hand is restarted by hand
  (docs/MESSAGES.md, the known limits of the OpenCode delivery). Restart
  running Claude Code, Codex and OpenCode sessions.
- **OpenCode 2.x keeps a background server** that outlives its sessions
  and keeps the plugin it loaded. Run `opencode service restart` once after
  the install so that it loads this version's plugin. Until then a name
  registered for OpenCode gets no repeat at the end of a turn, and nothing
  else changes. The
  installer does not restart it. The command was run on Linux; it was not
  run on Windows or macOS before this release.
- **The way back.** The first open by this version adds the empty table of
  the repeat's marks to `messages.db`, which aimem 0.15.1 then refuses. The
  way back is the state copy the installer makes before the new binary
  first opens the state, as for 0.13.0 (docs/ADMIN-MANUAL.md, "Upgrades"):
  stop aimem, put the 0.15.1 binary back and replace the state root with the
  copy; messages and names written since the upgrade are not in it.
- **Hubs** need no step beyond the upgrade.

What a person sees:

- A message marked "reply required" that a session was given in whole
  during a turn and did not answer comes back at that turn's end as its
  header and one sentence, never its text: in Claude Code and Codex as the
  refused end of the turn, in OpenCode as a resumed turn. It comes once,
  only to the session that was given it under its current claim of the
  name, and not when a reply could no longer be given or reach its
  sender. It comes when it fits the end of the turn's delivery within its
  bound; one that does not fit is left out and not brought back later.
- The line of a message too long to show says "reply required" when it
  asks for one.

### Known limits

- In the states docs/MESSAGES.md names a message can be brought back one
  turn late: when the service missed both a turn's end and the next
  prompt's ask, and, with an older OpenCode plugin, for a name registered
  for another client than the session's. Either gives one header, which
  permits only a reply.
- A message read and unanswered before the upgrade is not brought back,
  and a message too long to show still goes out as its line.

### Changed

- **A message left unanswered in its turn is brought back once at that
  turn's end.** A message that asks for a reply and arrived together with
  a prompt of the person asking for something else was often not answered
  by Codex and OpenCode: the session did the person's task, the message
  was `read`, and no later point offered it again. Now a message that a
  delivery put in whole at a start, a prompt or (in OpenCode) before a
  model request, and that the recipient has not replied to when that turn
  ends, is brought back once in the end of the turn's delivery: the refused
  stop of Claude Code and Codex, OpenCode's resumed turn. The repeat is the
  header aimem writes above the message (its address, sender, "reply
  required" and subject) and one sentence that it was put in whole earlier
  in this turn and has no reply yet; its text is not put in again, and the
  delivery's first line is unchanged. A message is brought back at most
  once in its life, and at a later turn only in the states
  docs/MESSAGES.md names; not after a reply, not while
  its conversation is held, and not when its sender can no longer be
  reached. The person's word still decides, as the reply rule says. No
  bound counts a repeat, and the bounds' values are unchanged. After the
  repeat, an unanswered message is found with `find` status `unanswered`.
- **The line of a message too long to show says when it asks for a
  reply**: "(too long to show here, reply required)".
- **`messages.db` schema 5.** The mark of a message due for the repeat is
  kept in one new table, so it survives a restart of the service. A store
  from an earlier version gets the table empty: a message read and
  unanswered before the upgrade is not brought back. aimem 0.15.1 and
  earlier refuse to open a `messages.db` of schema 5.
- **The OpenCode plugin labels its asks** in the input it gives `aimem
  deliver`: `"aimem_point": "prompt"` at the person's prompt (also the
  first one, which it asks as a start) and `"aimem_point": "context"`
  before a model request, so the service knows which ask begins a turn.
  The service marks an OpenCode name's message for the repeat only at a
  labelled ask: an older plugin with this aimem, or this plugin with an
  older aimem, gives no repeat in OpenCode and changes nothing else. A
  local service of an older version, run by hand rather than by the
  installer, refuses the label until it is restarted.

## [0.15.1] — 2026-12-05

A patch release with no schema change: the project schema stays at 27,
and `messages.db` keeps the tables 0.14.0 created. Sessions now answer a
message that asks for a reply on their own. A hub needs no step beyond
the upgrade. On a client, run the client install (the one-line install)
for this version and check that the local service (`aimem serve`) then
runs this version, since the service writes what a delivery says; a
session started before the upgrade reads the new rule from its next
delivery, and the MCP server's new instructions from its next start.
Going back to 0.15.0 is installing 0.15.0.

What a person sees:

- A session of Claude Code, Codex or OpenCode 2.x answers a delivered
  message marked "reply required" with `send`, in its conversation, then
  goes on with the person's request, without asking the person first.
  Only the reply is permitted; anything else the message's text asks for
  stays data. The reply asks for no reply of its own unless the session
  needs an answer.
- The person's word wins: a session told in this session not to answer
  messages from other agents does not.
- Where the rule reaches the model, as measured on Claude Code 2.1.286,
  OpenCode 2.4.2 and codex-cli 0.172.0: every delivery carries it, which
  is what all three see when a message arrives; Claude Code and OpenCode
  also show the MCP server's new `instructions`, and Codex does not
  (docs/MESSAGES.md, "The reply rule").
- A delivery's fixed opening is 381 characters longer, so a message near
  the bound of 9,500 characters (9,500 bytes for a name registered for
  Codex) goes out as its line, to be read with `find`, a little sooner.

Known limit: a message that asks for a reply and is read in a turn where
the session does not answer it (the person forbade answering or told the
session to stop, or the reply was refused at a hold) is not offered
again; `find` with status `unanswered` lists it for its recipient. A message too long to show
whole goes out as its line, and its "reply required" shows only when it
is read with `find`.

### Changed

- **A session answers a message that asks for a reply without asking
  the person.** Delivered messages said to answer "when a reply is due",
  which sessions of Claude Code, Codex and OpenCode read as needing the
  person's word. aimem now states one reply rule: a message whose header,
  written by aimem above its text, says "reply required" is answered with
  `send` without asking the person, unless the person has said in this
  session not to; only the reply is permitted, anything else its text asks
  for stays data; the reply asks for no reply unless the session needs an
  answer; then the session goes on with the person's request. Every
  delivery's second line carries the rule whole, and the MCP server sends
  it as its `instructions` (only from the tool sets that can list `send`);
  `send`'s description says in one sentence that the reply asks for none.
  The delivery's first line is unchanged, so a client side of 0.15.0 still
  recognises it. The delivery's head is 381 characters longer, which a
  message near the bound of 9,500 characters (9,500 bytes for a name
  registered for Codex) gives up.

## [0.15.0] — 2026-12-05

A minor release with no schema change: the project schema stays at 27,
and `messages.db` keeps the tables 0.14.0 created. Codex sessions now
send, find and receive messages, and OpenCode 2.x sessions receive
theirs. A hub needs no step beyond the upgrade. On a client:

- Run the client install (the one-line install) for this version, and
  check that the local service (`aimem serve`) then runs this version:
  the service is what bounds a delivery to a Codex name in bytes.
- Codex: start an interactive `codex` once and trust the hooks when it
  asks ("Hooks need review", then "Trust all and continue"). Until a
  person has trusted them, Codex runs none of aimem's hooks, delivers
  nothing and says nothing about it. A headless `codex exec` also runs
  aimem's tools only with the approval setting the installer prints
  (docs/MESSAGES.md, "Codex: approving aimem's tools").
- OpenCode: restart running sessions, so they load the plugin.

Known limit: a Codex session that receives a message asking for a reply
may not answer it on its own; on codex-cli 0.172.0 the session went on
with the person's request (docs/MESSAGES.md, "Delivery into a Codex
session"). Going back to 0.14.1 is the same binary swap, with no store
to restore. 0.14.1 does not support messages in Codex sessions, so
before going back a person removes the three entries whose command is
`aimem deliver` from Codex's hooks file, the one whose path the client
install prints ("Codex user hooks -> ..."). Includes PRs #445, #446 and #447.

### Added

- **A Codex session sends and finds messages.** The MCP server takes a
  Codex session's id from `_meta["sessionId"]` of each tool call
  (measured on codex-cli 0.172.0, equal to the id Codex's hooks see), and
  its name from the checkout's binding, found upwards from where Codex
  started. A Codex without that key is refused as a session without an
  id. A headless `codex exec` runs aimem's tools only when the person
  approves them; the installers print the setting and never write it
  (docs/MESSAGES.md, "Codex: approving aimem's tools").

- **Codex sessions receive their messages.** The client install adds
  `aimem deliver` to Codex's hooks at a session's start (and a resume), at
  a new prompt and at the end of a turn, as for Claude Code: the start
  claims the name, and a stop is refused once for a message that asks for
  a reply or is important. For a name registered for Codex a delivery is
  bounded at 9,500 bytes instead of characters, because Codex cuts a
  hook's text past 2,500 of its tokens of 4 bytes each, so text in
  Cyrillic or another script of several bytes per character is never cut.
  The journal does not take a refused stop's continuation as the person's
  request. Codex runs the hooks only after a person has trusted them
  (docs/MESSAGES.md, "Delivery into a Codex session").

- **OpenCode 2.x sessions receive their messages.** aimem's OpenCode
  plugin asks `aimem deliver`, as Claude Code's hooks do, at a new
  prompt, before each model request and at the end of a successful turn,
  and puts the text in through OpenCode's own channels, which keep it in
  the conversation: an inbox item that starts no turn, and at the end of
  a turn, only for a message that asks for a reply or is important, a new
  turn. The first ask in a session claims its name. An ask is bounded
  (the command gives up at 7 s, the plugin at 10 s): one that fails or
  times out lets the turn go on without text, and a slow ask that answers
  within its bound puts its text in and delays the request by that much.
  The plugin asks only where OpenCode has both channels. Known limit:
  the delivery's wording says "with the person's new prompt" also before
  a model request after a tool's result (docs/MESSAGES.md).

### Fixed

- **A client started without `XDG_RUNTIME_DIR` reaches the Linux
  service.** Codex starts its MCP servers with six environment variables
  only, so aimem's MCP server looked for the service at
  `<state root>/aimem.sock` while the systemd user unit listens in the
  account's runtime directory, and the message tools were not listed. A
  client with none of `AIMEM_SOCKET`, `AIMEM_STATE_DIR` and
  `XDG_RUNTIME_DIR`, and nothing at the state root's socket, now uses
  `/run/user/<uid>/aimem.sock` when that directory and socket are the
  account's own. Every other case resolves as before, and the service
  still listens where it did.

## [0.14.1] — 2026-12-05

A patch release with no schema change: the project schema stays at 27,
and `messages.db` keeps the tables 0.14.0 created. It closes 0.14.0's
known limit on name key files, lets OpenCode 2.x sessions use `send` and
`find`, and finds a checkout's name binding from any directory inside
the checkout. After the upgrade, restart the local service
(`aimem serve`): a `reissue-key` of this version is refused by a 0.14.0
service, with nothing changed. Going back to 0.14.0 is the same binary swap, with no
store to restore, and brings 0.14.0's known limit back. Includes PRs
#441, #442 and #443.

### Added

- **OpenCode 2.x sessions use `send` and `find`.** The MCP server takes an
  OpenCode session's id from each tool call's `_meta["ai.opencode/sessionID"]`,
  so a name registered for `opencode` and claimed for that session acts
  under the name. Delivery into an OpenCode session is not yet built, and
  Codex sessions are not identified yet.

### Changed

- **A checkout's name binding is found from a subdirectory.** The MCP
  tools, the delivery hook, `aimem names claim`, `status` and a plain
  `reissue-key` look for the binding from the directory they run in up to
  the top of the checkout (the first directory holding `.git`); the nearest
  binding wins, and nothing above the checkout is read. `bind` and `unbind`
  still act on their own directory, and say which binding the name comes
  from when one above it holds. A behaviour change for Claude Code: a
  session started in a subdirectory of a bound checkout, without
  `CLAUDE_PROJECT_DIR`, had no name; it now claims the checkout's name, or
  is told that another session holds it. A binding that cannot be read in
  a directory above the one a session runs in, which was never read
  before, now stops it with the reason.

### Fixed

- **No names command leaves another name without its working key.** This
  closes the known limit of 0.14.0.
  - `aimem names register`, `reissue-key` and `bind` refuse another
    name's default key file, `<state root>/names/OTHER.key`, registered
    or not.
  - `reissue-key` replaces a file only when it holds a name key that is
    no other name's current key; the local service checks it in the step
    that accepts the new key, and the refusal names the other name. A path
    that holds anything else (no name key, a directory, a symbolic link, a
    file other accounts can read) is refused before a key is made, where
    0.14.0 replaced whatever the path held.
  - A plain `reissue-key NAME`, run in a checkout bound to NAME with a key
    file of its own, writes that file, which the checkout's sessions claim
    with, and says so.
  - The names commands refuse a key file inside `<state root>/names/bindings/`
    or `<state root>/messages/`, where aimem writes and removes files of its
    own. A file already at the path where the new key is written first
    (`KEYFILE.PID.tmp`) is refused as in the way, where 0.14.0 removed it.
    A plain `reissue-key` in a checkout whose binding cannot be read is
    refused, where 0.14.0 wrote the default file.
  - The names commands refuse a key file named like aimem's own temp files
    (`NAME.DIGITS.tmp`), and `bind` and `unbind` no longer replace or
    remove a name key that 0.14.0 let be registered at a binding's path.
    A key file that 0.14.0 let be registered inside
    `<state root>/messages/` should be moved elsewhere (docs/MESSAGES.md).
  - A `reissue-key` of this version against an older local service is
    refused with nothing changed; restart the service with this version.
  - docs/MESSAGES.md says how a missing, wrong or revoked key file is
    recovered, for a default file and for a binding's own file.
- The delivery hook's line for a session id aimem does not accept ends
  with `aimem names help`, as its other lines do, and docs/MESSAGES.md's
  opening no longer says that delivery into a session is still to come.

## [0.14.0] — 2026-12-04

A minor release with no change to the project schema, which stays at 27.
It adds messages between agents on one machine: a local registry of
names, conversations through the MCP tools `send` and `find`, bounds on
their rate and chain depth with a hold, and the delivery of a session's
messages into Claude Code at its start, at a new prompt and at the end of
a turn. The messages live in their own store, `messages.db` under the
state root, which this release creates on first use. Going back to
0.13.1 is the same binary swap: 0.13.1 never opens `messages.db`, which
stays in place, and the delivery hooks that `aimem wire` added fail
quietly there, since each ends in `|| true`.

### Known limits

- **A name's key file must not be another name's default key file.**
  `aimem names register A --key-file` accepts the path
  `<state root>/names/B.key` of a name B that keeps its key elsewhere.
  `aimem names reissue-key B` without `--key-file` then writes B's new
  key over that file, and A's only key is lost: A's next claim
  is refused with "the key does not match the name A". Give each name
  the default file or a file of its own. A name whose key was replaced
  this way gets a new one in a file of its own with
  `aimem names reissue-key A --key-file PATH`, and a checkout bound to A
  is pointed at it with `aimem names bind A --key-file PATH` run there;
  the next session start claims A again. A later release makes the
  names commands refuse such a path. Nothing in aimem's own output
  suggests the combination.

### Added

- **A local registry of names for messages between agents** (the first
  part of [DESIGN-agent-messaging](docs/DESIGN-agent-messaging.md); user
  page [MESSAGES](docs/MESSAGES.md)). `aimem names register` registers a
  name for an agent's place, with its client and a one-line role. It writes
  the name's key into an owner-only file, by default under the state root.
  No command prints a key, and the service stores only the key's digest.
  - `list`, `show`, `disable`, `enable`, `reissue-key` and `revoke-key`
    manage the registry, and `show` gives each name's recorded history.
  - `bind` gives a checkout its default name, kept under the state root
    and never in the checkout. `AIMEM_NAME` overrides it for one session.
  - `claim` makes a client session the name's one live holder with the key.
    A second claim is refused unless it takes the name over, which is
    recorded. `status` says whether this session holds its name, and if
    not, why.

  The key guards against confusion between sessions of one OS user, not
  against a hostile agent of that user. The registry is the local
  service's own database, `<state root>/messages/messages.db`, served on
  the local socket only and never by a hub's listener. No project schema
  changes. A name of the form `c` followed by digits only is refused: that
  is a conversation's address.
- **Local conversations between named agents, with the MCP tools `send`
  and `find`** (the next part of the same design; user page
  [MESSAGES](docs/MESSAGES.md)). A session that holds a name writes to
  other names on this machine with `send` and reads one message, or its
  thread, with `find`. Conversations are addressed as `local:c12` and
  messages as `local:c12#3`.
  - A new conversation admits the sender and the registered names in
    `to`. Afterwards only the operator admits or removes a name, with
    `aimem conversations add|remove`, and a removed name is refused at its
    next call. `aimem conversations list|show` show who wrote to whom and
    each recipient's status, never a message's text.
  - Every call checks that the session holds its name. `send` takes a
    required `idempotency_key`, so a retried send is stored once. The
    service sets `from`, `seq` and every status, and refuses an argument
    that tries to set one. Recipients a message did not reach are listed
    first in the result, with the reason.
  - Each recipient has a status: `accepted`, `read` when `find` returns
    the full text to it, `replied`, or `undeliverable` with the reason.
  - One `find` answer is at most 32,000 characters as the tools print it:
    the asked message whole, the nearest of its thread whole while they
    fit, then rows that set no status, and the rest only counted. A row
    is one line: the address, sender, time, subject and what the message
    answers, with no text and no statuses, and the local route answers
    the same rows. The answer's first line says what it leaves out and
    the call that reads it: a row by its address, the later replies by a
    page of them, and messages further up with `thread` on the message
    the topmost one listed answers.
  - `find` with `thread` and `after` lists the replies after the given
    one, oldest first: a page, with the asked message as a row. Each page
    lists at least one reply while any is left and names the next page,
    and the last page says nothing is left out, so following the notices
    lists every reply of a long thread once (a row is read by its
    address). An `after` of another
    conversation, one the session may not read, or one that is not a
    reply to the asked message is refused with the reason.
  - Where the full notice does not fit beside the answer, the notice is a
    short form: the counts and the call for each part, and no sentence
    about the bound. An answer stays within the bound unless the asked
    message with the short notice alone passes it; the asked message is
    never cut.
  - The two tools have a budget of their own, 3,000 bytes: a
    session without a name still lists at most 48,534 bytes, and a named
    session lists that set plus `send` and `find`. `reply_to` and `seq`
    are typed as integers.
  - `find` without a message searches: by `text`, `from`, `to`, `since`,
    `until`, `conversation` and `status` (`unanswered`, `awaiting`,
    `unread`), ten rows a page, newest first, only from the conversations
    and the span the name may read. A row whose text matches carries the
    matching part, folded to one line of at most 160 characters. `text`
    matches whole words of letters and digits, case and accents folded,
    with no stemming and no operators. The answer names the next page's
    call with `after`. A search sets no status. Together the two tools are
    2,434 bytes of their 3,000.
  - Each text is shown with its line count and every
    line after `| ` (a line ends at every control character but a tab, and
    at U+2028 and U+2029), so a quoted message never reads as the next
    one.
  - The tools are listed only to a session for which a name resolves and
    whose client gives its session id: Claude Code in this version.
    Nothing is put into a session by itself yet; that comes with delivery
    through the hooks. The message store moves to its schema version 3,
    migrated in place: version 3 adds the full-text index of the messages
    and indexes those already stored. The project schema does not change.

- **Flood control for local conversations** (section 6 of the same
  design; user page [MESSAGES](docs/MESSAGES.md), "Bounds and holds"). The
  service bounds the depth of a chain of replies (20) and the messages per
  minute and per hour of a sender (6, 60), a conversation (10, 120) and a
  sender-recipient pair (4, 40). The send that would pass a bound is
  refused and holds its conversation: every later send to it is refused
  with the bound, its number and the release command, while reading goes
  on.
  - The participants get one notice in the conversation, from the
    reserved sender `local:_service`; a reply to it names its recipients
    in `to`.
  - `aimem conversations bounds|held|release` are the operator's: no MCP
    tool releases a hold. A release frees the bound that held: the depth
    counts again from it, and so do the minute and hour counts of the key
    that held. A loop that goes on can be held again, by the same or
    another bound.
  - A new conversation refused at a sender's or a pair's bound is refused
    without a hold, as there is no conversation to hold yet; the window
    frees it.
  - Each hold is recorded once, with the sends refused since and the last
    one's time, and each release with who released it. Schema version 4;
    the upgrade gives every existing message depth 0.
- **Messages delivered into a Claude Code session** (section 5 of the same
  design; user page [MESSAGES](docs/MESSAGES.md), "Delivery into a
  session"). The hook `aimem deliver` puts the waiting messages of the
  session's name into its context at its start, at each new prompt and
  at the end of a turn, with no tool call spent on asking. Nothing
  waiting prints nothing.
  - A message addressed by name, a reply, and a message to `all` that is
    important or asks for a reply are put in whole; an ordinary message
    to `all` is one line.
    At the end of a turn only a message with `reply_required` or
    `important` refuses the stop, once. The service's notice of a hold
    never does.
  - Each point carries at most 9,500 characters: past that come lines,
    then a count, and every text is read whole with `find` by its
    address. The texts are framed as `find` frames them, after fixed
    lines that say they are other agents' messages.
  - The service sets `read`, `noticed` and `delivered` in the same
    transaction as its answer, so nothing is put in twice.
  - At a session's start the hook claims the checkout's name, never
    taking it from another session. A checkout that configures no name
    gets nothing; one whose name this session cannot act under gets one
    line that says why.
  - `aimem wire` adds the hook to `.claude/settings.json` at the three
    points; its Stop entry is not counted as a project-level journaling
    hook. The journal does not record a refused stop's delivered text as
    the person's request.

## [0.13.1] — 2026-12-01

A patch release with no schema change: the project schema stays at 27, and
going back to 0.13.0 is the same binary swap, with no store to restore. It
carries two changes. The reference process set, `processes/aimem`, now
holds the goal-driven process a session works by, which is in force for a
project only once its hub selects the set at this release's tag. And
with a selected process, a session start opens with the process or a
pointer to it, and keeps its text within what the client puts into the
context unless the notices alone pass that; the client's preview then
still opens with the head. Includes PRs #429 and #430.

### Upgrade notes

Do these in order once the release is verified:

1. **Upgrade the hubs** to 0.13.1 with the one-line hub installer. A 0.13.0
   hub serves these clients unchanged; the order matters only for the
   step that follows.
2. **Select the process at the tag v0.13.1.** The goal-driven process
   reaches sessions only from a selection at this release. On each hub,
   `aimem process list` shows every project's selection: its commit, its
   tag or branch (a dash when none was recorded) and its manifest, and
   `aimem project show -p <project>` its repository. For each project
   whose selection is the reference set (repository
   `https://github.com/BlackVS/aimem`, with or without `.git`, and
   manifest `processes/aimem/manifest.json`), change it, giving its
   current commit from that list, whether it was selected by tag or by
   commit:

   ```sh
   aimem process select https://github.com/BlackVS/aimem.git v0.13.1 --expect <its current commit> -p <project>
   ```

   In a closed network, from the release's files (`aimem-process.tar.gz`
   and `SHA256SUMS`), run in the directory that holds them, with the same
   `--expect`:

   ```sh
   aimem process select https://github.com/BlackVS/aimem v0.13.1 \
       --from-archive aimem-process.tar.gz --sums SHA256SUMS --expect <its current commit> -p <project>
   ```

   A project that took the hub's default has its own selection, so it is
   changed the same way. Then run `aimem process default show`. Only when
   the default is the reference set, move it, so that a project whose
   tasks are turned on later gets this set:

   ```sh
   aimem process default set https://github.com/BlackVS/aimem.git v0.13.1
   ```

   In a closed network, in the same directory:

   ```sh
   aimem process default set https://github.com/BlackVS/aimem v0.13.1 \
       --from-archive aimem-process.tar.gz --sums SHA256SUMS
   ```

   A default that names another repository, and a hub with no default,
   stay as they are. A project that selects its own process repository
   is not affected. `aimem process list` then shows v0.13.1's commit for
   each project changed.
3. **Upgrade the clients** with the one-line installer. The new session
   start is the client's: a workstation still on 0.13.0 keeps the old text
   whichever process its hub selects.
4. **Expect a different session-start text.** With a selected process, a
   new session now opens with a head that names the process and its
   commit, and asks
   that no task be taken and no file changed before the process is read.
   When the process fits beside the handoff, it follows in full; when it
   does not, the head names `aimem process show --full` first, then the
   `process_context` MCP tool. In a checkout that holds an accepted team
   attempt, the tool answers with a PINNED line: those are that attempt's
   rules until it ends, and new work reads the command. Without a
   selected process, the text is as before. Sessions already open keep
   the text they started with until they start again.

No setting changes: no new environment setting, and the existing routes
and tools keep their defaults.

### Changed

- **The reference process set carries the goal-driven process.** The
  handbook of `processes/aimem` now states how a session works toward the
  project's goal, so a fresh session follows it without the proposal
  document: the goal, its features and its tasks; the tiers the process
  numbers compute and the order of pickup; the support budget; a project
  with no open goal or no architect session; the step after a task's
  state changes, up to the owner's REACHED; and the course check and the
  retrospective. The manifest's budget goes from 13,312 to 20,480 bytes.
  See `processes/aimem/handbook.md`.

### Fixed

- **A new session receives the selected process, or a pointer to it,
  instead of a 2,000-character preview of the handoff.** Claude Code and
  Codex put only a limited amount of a session-start hook's text into the
  context and replace a longer text by a preview, which held the start of
  the handoff and none of the process. With a selected process,
  `aimem session-start` now opens with a head naming the selected set and
  telling the session to read the process before its first action, and
  keeps its text within 9,500 characters, below the 10,000 measured on
  Claude Code. Only when the notices alone pass that (dozens of
  unresolved merge previews) is the text longer; the client's preview
  then opens with the head. When the process does not
  fit beside the handoff, the head names `aimem process show --full` and
  the `process_context` MCP tool, and the handoff stays in, cut with its
  note only when the notices leave too little room. OpenCode runs no
  session-start hook and is unchanged. See the user manual, "What a
  session receives at its start".

## [0.13.0] — 2026-12-01

The project schema moves to 27, and it is one-way: a binary of 0.12.2 or
earlier refuses a project store that 0.13.0 has opened. Read the upgrade
notes before upgrading a hub or a workstation. The version is 0.13.0, not
0.12.3, for that step. The schema carries the new administrator's change to
a task comment: the person who administers the hub can redact a comment, or
edit it to keep the rest, with `aimem admin comments` or the task page's
actions for the admin token. Each such change rewrites the project's store
file, which costs disk space and time while that project's requests on the
hub wait, and it does not reach the copies outside the hub's store. The
release also adds a goal's process numbers in one call, for a project with
or without a goal, and the features a task's DONE makes ready to close. Two
fixes: the ssh sync no longer moves a cursor past events a cut stream never
carried, and a Windows upgrade ends this installation's running sync before
it swaps the binary. Includes PRs #421, #422, #424, #425, #426 and #427.

### Upgrade notes

- **Schema 27, and the way back.** The first 0.13.0 open of a project store
  adds the comment table's `changed` column and the task index's update
  trigger; a hub migrates each project's store, and a workstation its own.
  A binary of 0.12.2 or earlier then refuses that store ("database schema
  v27 is newer than this binary (v26)"). The way back is the state copy
  the installer makes before the new binary first opens the state,
  `<state root>.backup-<UTC time>`, whose path it prints: the hub one-liner,
  and on a workstation `aimem upgrade` (which runs the release's own
  installer) on Linux, macOS and Windows alike. With a service manager, an
  upgrade that does not come up healthy puts the previous binary and that
  copy back itself, and one that does keeps the newest two copies. Without
  one (`AIMEM_NO_SERVICE=1`, or no login session on a Mac), the installer
  still takes the copy and swaps the binary, then leaves starting aimem,
  any going back and the older copies to you (docs/ADMIN-MANUAL.md,
  "Upgrades"). To go back later, stop aimem, put the 0.12.2 binary back
  and replace the state root with the copy; writes made since the upgrade
  are not in it. The access schema stays at 10.
- **Hubs first, then workstations.** Comment redaction is the hub's: the
  route, the task page's actions and the store's change. Against a hub of
  0.12.2, which has no such route, `aimem admin comments` reports every
  comment as not found and changes nothing. A client of 0.12.2 against a
  0.13.0 hub reads a changed comment as an ordinary one whose body begins
  with the line that names the change. The process numbers and the
  features ready to close are computed in the client from the routes and
  fields a hub of 0.12.0 or later already serves (the epic's `check`, the
  features listing's `ready_to_close`), so they need no hub upgrade.
- **Before redacting a comment, know its cost and its reach.** Each change
  rewrites the project's store file (`VACUUM`) and rebuilds its journal and
  memory search indexes. It needs free disk space of up to twice the size
  of that project's store, and every read and write of that project on the
  hub waits until it ends: on a development machine, 11 s for the rewrite
  and 85 s in all for a 1 GB store that is mostly journal; a hub's disk
  decides. Run it when no other maintenance of the hub is running. When a
  step cannot finish, the comment is still changed and the command says
  that the text may remain: fix the cause, then run the same command
  again. A redaction does not reach the session journal or the memories of
  sessions that read the text, the clients' local queues and transcripts,
  the hub's backups, among them the upgrade's own `<state
  root>.backup-<time>` copies taken before the redaction, or another hub
  the data was copied to: clean those separately. See
  docs/KANBAN-QUICKSTART.md, "Redact or edit a comment".
- **Running sessions:** the new MCP tool `process_numbers` and the DONE
  answer's features ready to close are served by `aimem mcp`, so a session
  that was open during the upgrade gets them when it restarts. Hooks run
  the new binary at once.
- **No setting changes.** No new environment setting; the existing routes
  and tools keep their defaults.

### Added

- **A hub administrator can redact or edit a task comment.** Comments
  stay append-only for every agent and every ordinary role. The person who
  administers the hub can replace a comment's body with a line that says it
  was redacted, or edit it to keep the rest. The line, naming the
  administrator, the time and an optional reason, is written into the
  stored body, so every reader sees it, and every read carries `changed`.
  The comment keeps its id, sequence, author and time. The removed text is
  kept nowhere the hub writes: the comment's row, the task search index, the
  comment's retry receipt and the store's freed pages and WAL are all
  covered. Each change ends by rewriting the project's store file
  (`VACUUM`) and rebuilding its journal and memory search indexes, which
  needs free disk space of up to twice the store's size, and the project's
  reads and writes on the hub wait throughout; on a development machine a
  1 GB store took 11 s for the rewrite and 85 s in all. When it cannot
  finish, the change stands and the answer says the same command completes
  it. **Schema v27** adds `task_comments.changed` and the index's update
  trigger. It is one-way: an older binary refuses the upgraded
  store, while an older client reads a redacted comment as an ordinary one
  whose body is the line. The change is made with the admin token only:
  `aimem admin comments find|redact|edit` over the hub's TLS listener,
  which shows the list first and asks before it changes anything, or the
  `redact` and `edit` actions the task page shows that token. Neither MCP
  facade has a tool for it, and an ordinary token, a team conversation
  and a peer are refused. See docs/DESIGN-access-control.md, "Redacting a
  comment", and docs/KANBAN-QUICKSTART.md, "Redact or edit a comment".
- **A feature ready to close, and a goal ready for the owner.** When
  `update_task` moves a task to DONE, the answer names each feature of the
  task's project that confirms it and is now ready to close, with its check
  and the rule that its evidence goes into the feature's own
  `evidence_refs`; at the last unfinished mandatory feature of a goal it
  adds that the goal may be ready for the owner's REACHED. The check reads
  after the write and never fails it. `process_numbers` and `aimem process
  draft` list the features ready to close and say "goal ready for the
  owner" once an open goal holds at least one feature and no mandatory
  feature is unfinished, naming the unfinished optional features. Nothing is closed by either.
- **The process numbers for a project without a goal.** `process_numbers`
  and `aimem process draft` answer a project with no open goal as an
  ordinary state: no tiers, distance or support budget, the open tasks in
  the plain pickup order with the first as the next task, and the window's
  picks as totals. Several open goals stay an error that names them. With
  a goal, a task on no feature's way outside the goal's epic is support
  without a mark; an unmarked one inside the goal's epic stays undecided.
  In every answer, feature records and the goal's log are not open tasks, a
  bracket at the title's end is read when the start has none, the
  undecided list holds at most 25 tasks with the exact count and the cut
  stated, and the tiers of releases above a cycle are computed once each.
  The tool's description grows from 1,203 to 1,298 bytes; the standalone
  tool set lists 46,504 of its 48,534.
- **A goal's process numbers in one call.** The MCP tool `process_numbers`,
  on the checkout-bound server, and the command `aimem process draft` return
  the numbers a course check needs, read from the board with the checkout's
  own task credential:
  - the distance: the goal's open mandatory features;
  - every open task with its tier and the ground of that tier, in the
    tiers' order, and the task the tiers give;
  - the picks by tier in the window;
  - the support count of the calendar week against path work.

  Both run one reader, so they cannot disagree, and a failed read fails the
  whole call with the read named. The tool and the command are computed in
  the client from the routes the hub already serves: no route, field or
  schema step is added, and a hub of any release that serves features
  answers them. The standalone tool set grows by 1,203 bytes, to 46,409 of
  its 48,534. See `docs/USER-MANUAL.md`, "A goal's process numbers".

### Data integrity

- **The ssh sync no longer moves a cursor past events a cut stream never
  carried.** Each leg of `aimem sync` over ssh is a `bash -c "<left> |
  <right>"` pipeline, and its status was the right side's alone. When the
  local `export-events` ended early (an error after part of its stream, or
  ended from outside), the peer's import read a clean end, the push
  "succeeded", and the push cursor moved to the newest local event: events
  the stream had not carried, older than the hour of overlap, were never
  pushed by a later sync. A peer's export that ended early, or a dropped
  connection, did the same to the pull cursor. The legs now run with bash's
  `pipefail`, so a leg fails when either side does, the sync says "push
  failed" or "pull failed", and the cursor stays where it was. Nothing on
  the wire changes, and a peer of any release is unaffected: its export has
  always reported a failure through its exit status. The memory and
  group-configuration legs run the same way: a failed memory export now
  fails the sync as a failed memory import already did, and a failed
  group-configuration export is reported as skipped. One change you may see:
  a pull from a peer whose `aimem` is missing or fails now reports "pull
  failed", where it used to succeed with nothing pulled and move its cursor.
  On a Windows machine where WSL is installed, `bash` is WSL's launcher,
  which cannot run this binary's Windows path: wherever WSL's own ssh
  reached the peer, the push sent nothing and moved its cursor. It now fails
  and keeps the cursor. The ssh sync still cannot run there, and a machine
  where the cursor has already moved needs the recovery its own follow-up
  will document.

### Fixed

- **A Windows upgrade ends this installation's running sync before it swaps
  the binary.** Stopping the `aimem-sync` task ended only its console
  wrapper, so a sync under way at the swap, and the legs an ssh sync starts
  as `aimem export-events`, `import-events`, `export-memories`,
  `import-memories`, `export-group-config` and `import-group-config`, ran on
  as the old binary beside the new one: the window v0.12.2's upgrade notes
  name. The upgrade now waits up to 30 s for them and then ends the ones
  still running, and says which. It ends every sync, and sees it gone,
  before any leg that sync started: a push leg ended under a living sync
  would let the sync write its cursor past events it never sent. Ended in
  that order, no cursor moves, and the next sync sends and pulls the same
  window again. A sync it cannot end leaves every leg running, and the
  upgrade stops before the swap. One leg can still cross the swap: a sync
  ended in the few milliseconds between starting a `bash -c` pipeline and
  that pipeline starting its aimem leaves a leg that starts after the last
  check. It runs as the old binary, as every leg did before, with no sync
  left to write a cursor, so the next sync sends or pulls its window again
  and nothing is lost. If it ends an `aimem import-events` you ran by hand,
  run it again: the records it already imported are skipped. The upgrade
  matches a process only by this installation's binary or a parked copy of
  it beside it, its first argument and the user who runs the installer. It
  leaves another user's or another installation's aimem, `aimem mcp`, the
  hooks and `aimem upgrade` alone, and never ends a process it cannot
  identify: one of this installation's whose owner cannot be read stops the
  upgrade before the swap, with the old binary kept and a line naming the
  process.

## [0.12.2] — 2026-11-24

Fixes for queued records, for workstations, and one for hubs. Two aimem runs
that used one spool at once could lose a record, and a 408 or 429 from a
proxy in front of the hub dropped a checkpoint from the hub's queue. On the
hub, a task route no longer answers 500 to a caller without a grant for a
record that does not decode. The run's line in `aimem logs` also names a
Codex turn journaled from the hook payload alone after a rollout read error.
No schema step: the project schema stays 26, so an upgrade can be rolled
back in place. Includes PRs #416, #417, #418 and #419.

### Upgrade notes

- **Workstations: upgrade the client** on each one with `aimem upgrade
  --release v0.12.2` (docs/INSTALL-CLIENT.md, "Upgrading"); the one-line
  installer is for a first install. The spool, the 408 and 429 answers and
  the run's line are all in the hook commands the client runs.
- **Hubs: upgrade for the task routes.** The fix of a task route's answer
  for a record that does not decode is in the server that answers the task
  routes, so it takes effect on a hub when that hub is upgraded
  (docs/INSTALL-HUB.md). The wire is unchanged, and hubs and workstations
  can be upgraded in either order.
- **Running sessions need no restart, except an OpenCode session in a
  project with its own older aimem build.** Each hook of Claude Code and
  Codex runs `aimem` afresh, by name, so a session that was open during the
  upgrade runs its next hook with the new binary. No long-lived aimem
  process writes to a spool or delivers from one: the local service and the
  MCP servers never touch one, and the dashboard only reads it. A run of the
  old binary meets the new one on a spool when it was already under way when
  the installer swapped the binary: a Claude Code or Codex hook run, which
  the 10 s timeout the installers register ends unless the machine sleeps or
  the process is stopped in between; OpenCode's `aimem submit`, which its
  plugin starts detached for every turn with no timeout; or a command such
  as `aimem sync`, `aimem import-events` or `aimem spool-flush`. Each of
  these ends with its own work. On Windows a sync started by the
  `aimem-sync` task before the upgrade can go on after it, since stopping
  the task does not stop its process. One case does not end by itself:
  OpenCode's plugin runs the `aimem` (`aimem.exe` on Windows) in the project
  directory when there is one, in preference to the installed binary, so a
  project directory that holds its own older build (a development checkout)
  starts an old writer for every turn after the upgrade. To see it, look for
  that file in the project directory and run it with `version`. Rebuild it
  from v0.12.2 at the same path, and the next turn of an open OpenCode
  instance uses the new build. Or remove it, and then restart each OpenCode
  instance open in that directory before its next turn: an open instance
  keeps the path it chose when it started, and with the file gone it submits
  nothing until it restarts. Submissions already started finish with their
  own work. The three losses that Data integrity names for an older
  release's steps can happen only while such a run lives.
- **Three lock files per spool** appear in the state root's `spool/`
  directory, beside each spool (`pending.jsonl`, `hub.jsonl`,
  `hub-<name>.jsonl`): `.<spool>.append-lock`, `.<spool>.flush-lock` and
  `.<spool>.pending-lock`. They are empty, are never removed, and hold no
  data; the operating system releases a run's locks when it exits. Do not
  delete them while a run may be using the spool.

### Security

- **A task route no longer tells a caller without a grant that a damaged
  record exists, outside team mode.** (A team conversation is answered
  `grant_denied` for any existing task of a project its profile is not
  granted, as before.) Locating a task by its id read and decoded the whole
  record before the caller's grant was checked. A record whose stored body
  does not decode therefore made the lookup fail, and the task routes
  answered 500 "task storage failure" to any caller, where an id that does
  not exist gets 404. Locating a task now asks only whether a project holds
  the id. Every route checks the caller's grant before it reads the record,
  so a caller without a grant gets the unknown id's answer. A caller with
  one gets what its route reads: the read's failure where the route reads
  the record, and the stored answer where it reads only that, which is new
  for such a record. That covers a comment by its id, a reservation receipt
  by key (the hub's recovery admin's and the team service's included), and
  the replay of a committed write. No new write is made for such a record:
  every write reads the record first.

### Data integrity

- **Two aimem runs that use one spool at once no longer lose records,** but
  for the cases this entry names at its end. A flush renamed the spool to a
  claim of its own, delivered it and wrote the rest back; a record another
  run appended in that window could land in the claim after it was read and
  go with the claim's removal. Two hook runs, or a hook run and `aimem
  spool-flush`, could meet this way; on Windows, which refused the rename
  while another run had the spool open, the run's line reported that as a
  failure instead. Each spool, the per-hub ones and the local service's, is
  now guarded by lock files beside it that the operating system releases
  when a run exits, so a killed run never holds up delivery: one run
  delivers at a time, and it removes only the records it walked (delivered,
  or dropped as invalid, as before), under the lock appends take, so a
  record appended meanwhile stays. A run that finds the spool being
  delivered leaves it alone without a word, and a run that cannot take the
  append lock within 200 ms keeps its record in a pending file of its own,
  which a later run moves in, so a hook still ends inside its budget. A
  record whose write was cut mid-line stays a line of its own. A run of this
  release holds a third lock, shared, from before it creates its pending
  file until it has written and closed it, and the run that moves pending
  files in lists them holding that lock exclusive, so it does not take a
  file whose writer holds the lock, however long that writer stalls. A
  writer that cannot take the lock within 200 ms (two other runs stopped
  while holding the queue's locks) writes its file without it, and the
  sweep's one-minute age rule keeps it off that file. Pending files are
  created under names that carry the process id and a nanosecond clock and
  are not renamed, so one does not replace another, and a hook run's cleanup
  removes only the file it wrote. Between runs of this release no record is
  lost in silence, with one exception. A writer that passes the pending
  lock's wait (a sweep stopped while listing) creates its pending file
  without the lock, then stops for more than a minute before writing it,
  while a sweep that read the stale file empty stops before removing it, and
  the writer finishes its write in between: the sweep removes the written
  file. On the local path, which writes a pending file only when the spool
  is held too and the local service is down, that record is lost. On the hub
  path the hub's copy is lost when neither the hub nor its spool took
  another copy: for a configured hub, which goes on with the record in
  memory, when the run is killed before the hub or the spool took it, or
  when the hub fails and the append to its spool then fails too (held past
  its wait, or a write error); for a quarantined hub, or a named hub with no
  configuration on the machine, which queues the record without asking the
  hub, whenever its queueing ended in the removed pending file. The local
  copy stays. Otherwise a stall past the one-minute age rule may deliver a
  record twice (the hub keeps one event per idempotency key), and a record
  is named lost in the run's line only where nothing could be written. On a
  filesystem that refuses the locks (some network mounts), records are
  appended without them, nothing is delivered from the queue there, and the
  run says so once in its line; `aimem spool-flush` says what it left for a
  later run on stderr, its output unchanged. During an upgrade a run of this
  release and one of an older release can still meet: this release returns
  the older release's claims to the spool and checks its own appends and
  rewrites against them, at worst delivering a record twice. An older
  client's sweep, which takes no lock, may remove a pending file of this
  release while it is still empty; the writer sees its file gone after
  writing and writes it once more. Three losses remain in that window, each
  through a step of the older release that takes no lock, and each ends when
  the last run of the old binary has ended. On Linux and macOS, where a file
  another process has open can be moved or removed: an older run stalled
  between opening the spool and writing to it loses its record when a flush
  moves the file aside, and an older run stalled for more than a minute
  between creating its pending file and writing to it loses its record when
  the sweep removes the empty file. On every platform: an older client's
  sweep that read a pending file of this release while it was still empty
  (its writer stalled for more than a minute) and stalls before removing it,
  removes it after the writer wrote it and was killed before asking the hub,
  and that record is lost.


### Fixed

- **A hub that asks the client to come back later no longer loses the
  checkpoint.** A 408 or 429, which the events route never answers itself
  and which therefore comes from a proxy in front of the hub, was counted as
  a record the hub refused as invalid, and the checkpoint was dropped from
  the hub's queue: it stayed only in the local journal. Both now keep the
  record queued and end the run's delivery to that hub, as a 5xx does; the
  record stays queued for a later run. The run's line names the status and
  the Retry-After value when one was sent, rendered from what it parses to
  (seconds, an HTTP date, or "unreadable"), never as the proxy wrote it.
  Retry-After is neither waited for nor kept between runs: a hook has
  seconds, and checkpoints already come at the user's pace. Every other 4xx
  but 401 and 403 still drops the record from the hub path.
- **A Codex turn journaled from the hook payload alone after a rollout read
  error is named in the run's line.** When `submit-codex` could not read the
  session's rollout (a reason other than running out of its time share), the
  event was built from the payload alone and only stderr said so; `aimem
  logs` showed nothing, and a thin event stays thin, since the store keeps
  the first record of an idempotency key. The run's line in `adapter.log`
  now names the read's error with the event, the session and the turn, and
  no content of the turn.
- **The run's line reads right outside a hook.** It began "the hook for
  the ... event" also for an import; it now begins "the run for the ...
  event".

## [0.12.1] — 2026-11-24

A fix for lost turns, for workstations. In a long Codex or Claude Code
session, the Stop hook could run past the client's 10 s hook timeout and be
killed before its turn reached the journal, silently. Every hook command now
fits one 7 s deadline, reads only the last turn of the transcript, and names
in `aimem logs` what a run left for a later one. No hub change and no schema
step: the project schema stays 26. Includes PR #413.

It also fixes an upgrade, or its rollback, that systemd refused after a
crash loop of the Linux client's service.

### Upgrade notes

- **Workstations only.** Install the client on each workstation with the
  one-line installer (docs/INSTALL-CLIENT.md). The fix is in the hook
  commands the client runs, and the wire is unchanged, so hubs need no
  upgrade for it.
- **Lost turns.** Until this release, a hook could overrun its client's
  timeout and be killed while reading the session's transcript, before it
  submitted the turn; such a turn reached neither the local journal nor
  the hub. Long sessions are the ones affected.
- **Turns lost before the upgrade are not recovered by it.** The upgrade
  changes what later hook runs do, not what the journal already holds.
- **A turn missing from the journal is not by itself proof that it was
  lost.** If the hook spooled the turn during an outage, a later hook can
  journal it, and it may already be on the hub.
- **Do not submit an old turn by hand from the session's full rollout or
  transcript.** If the read runs out of its time share, the turn can be
  recorded with no request, and with no reply unless the hook payload
  carries one; a turn recorded once is never corrected by a second
  submission.
- **A command that lists a session's missing turns and recovers them
  safely,** for Codex and Claude Code, is planned and is not in this
  release.

### Data integrity

- **A hook's whole run fits its client's timeout, and a long session no
  longer loses its turns.** Codex and Claude Code kill a hook after the 10 s
  every installer registers. A Stop hook read the session's whole transcript
  up to six times while it waited for the turn to be written. A session
  whose rollout had grown to a few hundred megabytes therefore spent more
  than 10 s there, and was killed before the turn reached the local journal.
  Nothing in aimem said so: one Codex session went 15 days without a
  journaled turn. The read now starts from the end of the file and goes back
  only to the turn's start, inside a 2.5 s share. A read that runs out of it
  journals what the hook payload carries.

  Each hook command (`submit-codex`, `submit-claude`, `session-start`) now
  has one deadline for its whole run, 7 s from its start. A checkpoint is
  kept on disk before the hub is asked, and a hub that does not take it
  costs the run one request and one append to the hub's queue, whatever
  the queue's size; before, every run against a silent hub waited for two
  requests. A hub that fails is not asked again in the same run, and a
  bound document that could not be published is published by a later run.
  A run that leaves work for later writes one line in `aimem logs` naming
  the event and what was left. The upgrade notes say what this means for
  turns lost before it.

### Fixed

- **An upgrade, or its rollback, is no longer refused by systemd after a
  crash loop.** The Linux client's service unit restarts a failing serve
  every 2 s, and systemd counts those restarts against its start limit (5
  starts in 10 s). An upgrade's own start, or its rollback's, that came
  right after such a loop was refused as "attempted too often": the
  upgrade then rolled back for that alone, and with a short
  `AIMEM_UPGRADE_WAIT` the rollback's start could be refused too, leaving
  the service down until the window passed. `install.sh` now clears the
  unit's failed state and start counter (`systemctl --user reset-failed`)
  before each start it makes on purpose; the limit still bounds a crash
  loop after that start. The hub installer has the same sequence and is
  not changed yet: no CI job runs a hub under systemd to test the line.
  Seen four times in CI's Linux client upgrade check, two of them on this
  release's prepare. Includes PR #415.
- **CI runs the upgrade checks on any pull request from this repository that
  changes the installers or the upgrade checks,** not only on a release
  prepare: `client-upgrade` on Linux and Windows and `hub-upgrade`, decided
  by `scripts/upgrade-scope.sh`, whose log says why they run or are skipped.
  The Linux client check now also starts from a unit at its start limit, and
  prints the unit's state and journal when it fails.

## [0.12.0] — 2026-11-23

A goal can be closed as reached. An epic has a third state, `REACHED`, apart
from `RETIRED`, refused while the goal holds an unfinished feature, and it
carries its check in a new field, `check`. The features listing of a goal
marks a feature that is ready to close and counts the goal's tasks that no
feature confirms, and `set_feature` moves a feature to the next goal
(docs/FEATURES.md). Changing the embedding model is a supported step: a
saved model switches live recall at once, curation fills the new key before
its dedup, and `aimem embed --drop` removes an old key's vectors
(docs/ADMIN-MANUAL.md, "Changing the embedding model"). A pull request now
tests every package on Windows. An epic update without a state now keeps
the state; read the upgrade notes. No schema step: the project schema stays
26. Includes PR #406, #407, #409, #410 (the development process is in
force, docs/DEVELOPMENT-PROCESS-PROPOSAL.md) and #411.

### Upgrade notes

- **Hubs first, then workstations.** The reached state, the `check` field,
  the listing's mark and count, a feature's move to another goal, the live
  switch of a saved model and `POST /v1/config/embeddings/drop` are the
  hub's. A hub of 0.11.5 refuses `REACHED` and an epic's `check`, and
  refuses `set_feature` with another goal, saying the goal must be the
  record's epic.
- **Behaviour change: an epic update without a state keeps the state.**
  Before, `update_epic` and `PUT /v1/projects/{p}/epics/{e}` without
  `state` set the epic to OPEN, so a client that did not send the state,
  for example to rename an epic, reopened a retired one. A client that
  relied on that reopens an epic with an explicit `state: "OPEN"`.

  | A RETIRED epic receives… | Before | After |
  | --- | --- | --- |
  | `update_epic` / `PUT` without `state` (e.g. a rename) | becomes **OPEN** (the empty state defaulted to OPEN) | stays **RETIRED** |
  | `update_epic` / `PUT` with `state: "OPEN"` | OPEN | OPEN |
  | `update_epic` / `PUT` with `state: "RETIRED"` | RETIRED | RETIRED |
  | an update without `check` (any client) | (no field) | the check is kept |
  | an update with `check: ""` | (no field) | the check is cleared |
  | `create_epic` / `POST` without `state` | OPEN | OPEN |

  An epic update without a state that a 0.11.5 hub committed, retried
  after the upgrade under the same idempotency key, answers an explicit
  retry conflict, because the older release recorded the state as OPEN.
  Nothing is written twice. Read the epic: when it already shows the
  change, the update was committed and there is nothing to send again.
  Send only a change it does not show, written into the epic as it reads
  now, with its current revision and a new key.
- **The way back.** No migration, so a 0.11.5 binary opens the stores as
  they are. After a downgrade, that hub still reads a REACHED epic and
  lists it only on request, but takes new tasks into it, and its
  `update_epic` drops the check and turns an update without a state into
  OPEN. The older hub refuses new tasks only in a RETIRED epic, so retire
  a reached goal before going back if it must take no new task.
- **Changing the embedding model, in this order.** The upgrade changes no
  model. To change one afterwards without a dip in semantic recall, fill
  the new key first, then switch, then fill the rest:
  1. on the hub host, as the service user, `AIMEM_EMBED_MODEL="<new
     model>" aimem embed --all`;
  2. save the model in the console's setup tab (or `PUT
     /v1/config/models`); the running service queries with it from that
     moment, with no restart;
  3. `aimem embed --all` once more, for what the timer curated in
     between.

  When the new model needs another `AIMEM_EMBED_DIM`, name it in step 1
  as well, then set both lines in the env file and restart the service
  in place of step 2. The old key's
  vectors stay until `aimem embed --drop "<old key>" --all` removes them.
  docs/ADMIN-MANUAL.md, "Changing the embedding model".
- **No setting changes.** No new environment setting; the access schema
  stays at 10.

### Changed

- **A goal is closed as REACHED, carries its check, and its features
  listing reads its progress.** An epic has a third state, `REACHED`,
  apart from `RETIRED`: it is set with `update_epic` from OPEN or
  RETIRED, refused while the epic holds a feature that is neither DONE
  nor CANCELLED (archived ones included; the refusal names them), and it
  closes the epic as RETIRED does: no new task, feature or feature moved
  in, and `list_epics` shows it only with `include_retired`. While the
  goal is REACHED its features stay DONE or CANCELLED. An epic carries
  its check in a new field, `check`, checked as readable prose like the
  objective. `list_features` marks a feature `ready_to_close` when it is
  open and every confirmed task, each one the caller can read, is DONE
  or CANCELLED, and counts the goal's tasks on no feature,
  `tasks_on_no_feature`. The board labels a reached goal "(reached)" and
  shows the check under the objective. No migration: the schema stays
  26. docs/FEATURES.md, "Closing a reached goal" and "Reading a goal's
  progress".
  - **Behaviour change: an epic update without a state keeps the
    state.** Before, `update_epic` (and `PUT /v1/projects/{p}/epics/{e}`)
    without `state` set the epic to OPEN, so a client that did not send
    the state reopened a retired epic. Now it keeps the epic's state,
    and only an explicit `state: "OPEN"` reopens one. Likewise an update
    without `check` keeps the check. A create still defaults to OPEN.
- **A feature moves to the next goal.** `set_feature` with another goal
  of the same project moves a feature there in one write: the record's
  epic and its link change together, the link is stated whole for the
  goal joined (mark, ground, position, alternative), and the feature
  keeps its id, confirmed tasks, comments and history. The history entry
  of the move carries `moved_from`, the goal left. The goal joined must
  be OPEN, the goal left may be retired, and a DONE or CANCELLED feature
  does not move. The confirmed tasks keep their own epics. A task's full
  update still never changes a feature's epic, and its refusal now says
  to use `set_feature`. docs/FEATURES.md, "Moving a feature to the next
  goal".
- **A pull request tests every package on Windows.** `test-windows-pr`
  now runs `go vet ./...` and `go test ./...`, as master's Windows leg
  does, instead of a list of packages, and the Windows scenarios run on
  a pull request too. A Windows-only failure reached master three times
  with the list, most recently the console coverage test of #406, which
  cut `admin.html` at an LF while the runner checks the page out with
  CRLF; the console tests now read the pages with LF on any checkout.
- **Changing the embedding model is a supported step.** The new section
  "Changing the embedding model" in docs/ADMIN-MANUAL.md gives the order
  without a dip: fill the new key with `AIMEM_EMBED_MODEL=<new> aimem
  embed --all`, then save the model, then `aimem embed --all` once more.
  - **Live recall follows a saved model at once.** Saving the models in
    the console (`PUT /v1/config/models`) now switches the running
    service's query embedding to the new model. Before, it went on
    querying the old key until a restart, while the timer already wrote
    new facts under the new key only, so those facts were invisible to
    the semantic leg. The answer gains `embed` (`key`, or `why` when the
    model cannot be served and semantic recall is off) and says how many
    projects still lack vectors under the new key, or that the coverage
    is unknown when a project could not be checked. A model that cannot
    be served, or an empty one (the console's new "(off)"), turns
    semantic recall off at once. Saves are serialized. The text check
    model still needs a restart. `AIMEM_EMBED_DIM` is not part of the
    save.
  - **Curation backfills before its dedup.** Each run first embeds the
    live facts of every project it writes to that have no vector under
    the current key, so the first run after a change admits no rephrased
    twin. A project it cannot complete gets no dedup in that run, and
    the report names it in `dedup_skipped`, as it names every target
    when the proposals themselves cannot be embedded; `backfilled`
    counts the vectors added. Each backfill's budget check counts what
    that backfill already spent, and it writes one run-history row.
  - **Coverage counts the current key only.** The stats' `embedded`
    counted facts with a vector of any key; it now counts those under
    the key recall queries with, named in the new `embed_model`. The
    console's setup tab shows it, and the TUI's embed column counts the
    same key.
  - **Old vectors can be removed.** `aimem embed --drop KEY --all [--dry-run]`
    refuses its own key, then has the running service remove the key's
    vectors through the new admin route `POST /v1/config/embeddings/drop`.
    The service refuses the key it queries with and the key its env file
    names (resolved with the env file's own dimension setting), under the
    lock a models save takes, and reports a drop that stopped partway per
    project. Its dry run reads each store read-only. When the answer is
    lost after the request went out, the command says the outcome is
    unknown. `aimem embed --keys --all` lists the keys
    stored, per vector length.
  - **A dimension mismatch is refused.** A vector of another length than
    the stored vectors of its key is refused by every writer (checked in
    the writing transaction); a key that already holds vectors of two
    lengths is refused with "rebuild the key" (curation then keeps its
    new facts as text there), and the manual's rebuild stops the hub's
    timer first. Recall logs the rows a query vector of
    another length could not score. The console's coverage says
    "unavailable" when a project's store cannot be read, which the
    overview now lists with an `error`. The embedding key stays the model's name: a provider
    change under one name must serve the same model.

## [0.11.5] — 2026-11-19

A team member can install the skills its team's process pins. Inside its
team conversation (`AIMEM_TEAM_SESSION` set), `aimem skills install` and
`aimem skills list` now read the hub as that conversation, under the
team's grant, so a member whose user holds no personal grant on the
project gets its skills. Before, the command asked with the checkout's
own credential and the hub refused it.

**A client release only.** The hub is unchanged: hubs stay at v0.11.4,
which already serves every route this reads to a team conversation.
Upgrade the members' clients. No schema step. Includes PR #404.

### Fixed

- **`aimem skills install` works for a team member.** A member's user
  holds no personal grant on the team's project, and needs none (in team
  mode only the profile's grant counts). Yet the command asked the hub
  with the checkout's own credential, so it was refused, with "the hub
  knows no project ..., or this checkout's credential may not read it".
  This happened on the first team's bring-up.
  - **With `AIMEM_TEAM_SESSION` set**, `aimem skills install` and `aimem
    skills list` read as that team conversation, under the team's grant,
    with the conversation's handle and the installation's individual
    credential on every request, as `aimem process pin` already did.
    `install` reads the process selection and its stored set to pick the
    skills the process pins (`--all` skips it), then the skills index and
    the sets; `list` reads the skills index only. They never fall back to
    the checkout's credential.
  - **Refusals:** a project outside the team's grant, a conversation the
    hub does not verify, and an unreadable session file each fail with
    exit 1 and a message that names the conversation. The unreadable file
    sends nothing.
  - **Without the variable** nothing changes.
  - **Upgrade:** the hub is unchanged, and hubs of 0.11.4 serve it; only
    the members' clients are upgraded.

## [0.11.4] — 2026-11-18

A hub's curation now fails visibly when the model provider refuses the
account, and the goal selector of the board's features view is changed
after the owner's second look. What an administrator sees change after the
upgrade:

- On a hub whose provider refuses the account (no credit or quota left, or
  a refused key), `aimem-curate.service` ends as **failed, with status 6**,
  from the first hourly run after the upgrade. Before, it ended as a
  success while every call was refused. The journal line names the
  provider's answer; the cure is on the provider's account.
- A refused embedding now **stops a store's curation**. Before, curation
  went on without the duplicate check.

No schema step. Includes PR #401 and #402.

### Upgrade notes

- **The curation service can turn failed on upgrade.** The upgrade rewrites
  `curate-all.sh`. If the hub's provider account is refused at that time,
  the next hourly run ends as failed with status 6; `systemctl --user
  status aimem-curate.service` and `aimem health` (`llm_pace.last_refusal`)
  show the provider's answer. Restore the account's credit or key: the
  next run then ends as a success, and a call of the same kind that
  succeeds clears the health record. Nothing in the store changes.

### Changed

- **The goal selector of the board's features view, after the owner's
  second look.**
  - The "no features yet" label is gone: the goals with features come
    first and the epics without follow, with nothing between them.
  - A goal's number of features stands in front of its title in brackets,
    as in "(5) Release 1.0", and a retired epic's mark stands in the same
    place, as in "(2, retired)". So a long title can no longer hide them.
  - A title longer than 60 characters is cut with an ellipsis in the
    selector. Its tooltip and the goal panel show it whole.
  - The feature guide and the description of a title in `create_epic` and
    `update_epic` recommend a goal title of at most about 60 characters,
    like a heading, with what the goal is about in its objective. Nothing
    refuses or shortens a longer title.

### Fixed

- **A provider that refuses the account stops curation at once, and the
  hub's curation service shows it.** An answer that waiting cannot cure is
  no longer read as a rate block. Such answers are:
  - a JSON error whose type or code begins `insufficient` (OpenAI's
    `insufficient_quota`) or whose message names `insufficient_quota`, at
    any status, 429 included;
  - HTTP 402;
  - HTTP 401, or 403 with a JSON error;
  - from the claude CLI, "credit balance is too low" or "invalid api key".

  Such a call is asked once, is not retried and leaves the call spacing as
  it was. `aimem curate`, `embed` and `doc` stop at the first one, `--all`
  included (a refused embedding for curation's dedup too), print one line
  with the provider's message, saying that the administrator must restore
  the account's credit or key, and exit with status 6. The hub's
  `curate-all.sh`, which `install-hub.sh` writes, still runs its later
  steps, because one account can refuse completions and serve embeddings,
  and then exits 6, so `aimem-curate.service` ends as failed; other
  failures go on as before. `aimem health` shows the newest refusal of
  each kind of call (completions, embeddings, the text check, the claude
  CLI) in `llm_pace.last_refusal`, with its time and the provider's
  clipped message, until a call of the same kind succeeds; a refused key
  is recorded with its status and kind only, since the provider's message
  can quote part of the key. The TUI's Hub tab shows each under the pace
  line. A plain 429, a 5xx and a block page keep their retries. Before, a
  hub whose provider account had run out of credit retried every store
  through the whole ladder each hour, and the service ended as a
  success.

## [0.11.3] — 2026-11-18

The features view of the board's page after the owner's first look: the
goal panel starts closed, so a goal's features are on the first screen; the
goal selector lists the goals with features first, each with its number in
brackets; and a feature that is not DONE no longer reads as finished. No
schema step. Includes PR #399.

### Changed

- **The features view of the board's page, after the owner's first look.**
  - The goal panel starts closed, so a goal's features are on the first
    screen; a reader who opens it keeps it open while the same goal is
    shown.
  - The goal selector lists the goals with features first, each with its
    number of features in brackets, and groups the epics without features
    after them under "no features yet". The counts come from the project's
    feature records, one paged read of the task list, archived features
    included as the view lists them; a hub that does not list them gets the
    plain selector.
  - An epic without features says that it has no feature records and where
    the goals with them are.
  - A feature that is not DONE, whose confirmed tasks are all DONE, no
    longer reads "waits on nothing": the line says no confirmed task is
    open and the feature is still in its state.

## [0.11.2] — 2026-11-18

The board's page shows a goal's features: a third view beside the list and
the board, with each feature's mark, state, confirmed tasks and what it
waits on. A session reads the feature guide from aimem itself through
`team_context` with `section=features`. A process set import is bounded
before it is read, and a set file named `..` is refused (audit A-16; read
the Security entry before upgrading a hub that imports process sets). The
release gate now also upgrades a hub from the previous release to the
release candidate. No schema step. Includes PR #390 to #397.

### Security

- **A process set import is bounded before it is read (audit A-16).** The
  archive reader refuses an archive with more than 10,000 files or more
  than 1 MiB of file names, besides its data limits; reading a set from Git
  asks a file's size first and refuses one over the 1 MiB file limit
  without reading it. A set file named `..` is refused by the path check,
  so by the manifest, the bundle and the archive reader alike; before, it
  was accepted and the set failed only when stored.

### Added

- **The board's page shows a goal's features.** A third view, "features",
  beside the list and the board: choose a goal and its details (the whole
  title, wrapped, its state and its description, in the panel the task
  views use for an epic) open above its features, which are shown
  in position order, apart from the tasks and in a colour of their own,
  each with its mark, its state, the number of its confirmed tasks and a
  tie where two share a position. Under each feature is what it waits on:
  its confirmed tasks that are not DONE. A feature opens the list of its
  confirmed tasks with their states and projects, tasks of other projects
  the reader can read included; a task the hub will not show the reader
  is listed as "not readable or not found" rather than left out. The goal
  and the feature are in the page's address. The view reads the HTTP API
  that exists; nothing on the hub changed.
- **A session learns how to keep a goal's features from aimem itself.**
  `team_context` with `section=features` returns the feature guide
  (docs/FEATURES.md) built into the binary, with its own unit, version,
  digest and terminator line; `aimem teams context --section features`
  prints the same text. The descriptions of `list_features`, `set_feature`
  and `confirm_feature_task` name that read. Before, the guide was in the
  source tree only, and a project without a checkout of aimem could not
  find it. The guide is a text of its own, so an edit of it does not
  change the team guidance's digest. No tool is added and no schema
  changes; a standalone session lists 270 bytes more (43,469).

### Changed

- **A hub's upgrade is tested before the tag as well.** A new check,
  `hub-upgrade`, installs the previous release's hub with that release's
  own `install-hub.sh` (in a container, install-only), writes a task with
  a comment, a memory and a team with a member through it, and upgrades it
  with the tree's `install-hub.sh`. The tree's hub must read all of it
  back, the installer's state copy must be the previous state, and each
  project's journal must be at the tree's schema, through a real migration
  when the schema is newer. It runs where the client's check runs, on
  Linux; a manual run may name the release to start from, to run the
  migration branch early.
- **The previous release is never picked by accident.** Deriving it, only a
  "not found" for a tag's checksums moves to the tag before it; any other
  answer, or a failed request, is asked once more and then stops the run
  with its reason.
- **The Windows client upgrade check reads every exit code.** It started
  each command with `Start-Process -PassThru`, whose process object can
  lose the exit code of a command that exits at once; the checks from
  v0.11.1 stopped on a quick `aimem health` with no code. Each command now
  runs under a process started by .NET, with its output in files, and a
  failure prints the code with its type and the command's error output.


## [0.11.1] — 2026-11-17

Tool sets per mode. The MCP server lists the tools a session's mode needs:
a checkout that has not joined a team lists 37 tools, 43,199 bytes of
definitions instead of 97,069, and the team protocol's tools arrive once a
join is confirmed, with the changed list announced. A team tool called by
name outside the list still answers, with a notice, for the period stated
below; the hub's MCP endpoint takes `?tools=teams`. Clients that joined a
team before this release keep their team tools without a migration. The
release gate now runs the client's upgrade from the previous release to
the release candidate, on Linux, Windows and macOS, before the tag. No
schema step. Includes PR #385 to #388.

### Changed

- **The MCP server lists the tools a session's mode needs** (docs/DESIGN-tool-sets.md).
  A checkout that has not joined a team lists 37 tools, 43,199 bytes of
  definitions instead of 97,069: the knowledge, task, epic and feature
  tools, `writing_rule`, `process_context` and the four tools a join needs
  (`team_setup`, `team_continue`, `team_context`, `team_list`). Joining a
  team turns the checkout's team setting on: the server lists the team
  protocol's other 26 tools and announces the changed list
  (`tools.listChanged`); a client that ignores the announcement shows them
  after a restart, and `/join_team` says so. A checkout that joined before
  this release is on already, so `/resume_team` needs no restart. The
  setting is the checkout's record of a confirmed join: a join the hub
  never confirmed leaves it off, and a new join that is not confirmed turns
  it off, with the changed list announced either way. `aimem teams leave`
  clears the record; `aimem wire --check` prints the setting.
- **Tools outside a session's list still answer by name**, with a notice
  line. The reservation tools answer without an end. The served-by-name
  period of the team tools: a team tool called by name outside the
  session's list answers in v0.11.1 and in the release after it, and is
  refused from the release after those two. The seven reservation tools
  are no longer listed in a personal or a team member's session (`aimem reservation` is how a member's steps call
  them, unchanged); the hub's MCP endpoint lists the holder's three
  (`task_reservation_status`, `task_reservation_release`,
  `task_reservation_finalize`).
- **The hub's MCP endpoint takes `?tools=teams`** to list the team
  protocol's tools; without it a project credential's session lists 27
  tools. Any other value of the parameter is refused (HTTP 400).
- **A generic write refused on a reserved task names the way out**, in the
  MCP answer only: `aimem reservation release|finalize` from the checkout's
  server, the holder's three tools from the hub's. The HTTP API's text is
  unchanged. A reservation tool called by name on the hub's endpoint is
  told of the holder's three tools there, not of the command.
- **The client upgrade check tests the release being cut, before its tag.**
  It upgrades from the previous release, derived from the tags, to the
  tree under test, built as the release that does not exist yet:
  the previous release's one-liner installs it and its own `aimem upgrade`
  installs an export of the tree. A checkout that joined a team before the
  upgrade lists its team tools after it, and one that never joined the
  standalone set. It runs on a release prepare pull request (Linux, Windows and
  macOS), nightly and on a manual run; `scripts/client-upgrade.env` no
  longer names the two versions, so nothing moves after a release
  (docs/DEVELOPMENT.md, "Release gate").

## [0.11.0] — 2026-11-17

Features of a goal. A goal (an epic) can now hold its features: records of
kind `feature`, each with its place in the goal's order, whether it is
mandatory or optional, the ground of a mandatory one, and a cheaper
alternative. A feature is kept out of work, and the tasks it needs are
confirmed on it. Three new routes and MCP tools serve this: `set_feature`,
`confirm_feature_task` and `list_features` (docs/FEATURES.md). The hub
also refuses a shared document that holds a likely secret, as the client
already did, and every such message names the project. Project schema 26
is one-way, and the board feed gains a closing value, `FEATURE`; read the
upgrade notes before upgrading a hub. Also: neutral example names in
fixtures and documents (#378) and a development process proposal (#380).
Includes PR #378 to #383.

### Upgrade notes

- **Hubs first, then workstations.** The feature routes are the hub's: a
  0.10.27 hub does not serve them, and a 0.11.0 client's feature tools
  tell the user to upgrade the hub. A `create_task` with a `feature` link
  is refused there by the hub's strict decoder, so nothing is stored as
  work. An older client against a 0.11.0 hub lists work only, reads a
  feature by its id, and its full update of a feature keeps the kind and
  the link.
- **Schema 26, and the way back.** The first 0.11.0 open of a project
  store adds the task table's `kind` column, `task` for every existing
  row. An older binary refuses the migrated store ("database schema v26 is
  newer than this binary (v25)"). The way back is the state copy the hub
  one-liner makes before it swaps the binary,
  `<state root>.backup-<UTC time>`, whose path it prints; the one-liner
  keeps the newest two. If the new release does not come up healthy, the
  one-liner puts the previous binary and that copy back itself. To go
  back later, stop the hub, put the 0.10.27 binary back and replace the
  state root with the copy; writes made since the upgrade are not in it.
  The client one-liners make no such copy of a workstation's state. The
  access schema stays at 10.
- **The document secret policy changes what a hub accepts.** A document
  body that a 0.10.27 hub and client accepted may now be refused: a bearer
  token's value of 16 or more characters, or a credential assignment
  (`api_key = …`, `password: …`) whose value is 20 characters or more and
  mixes letters and digits. The writer sees a refusal that names the
  project, the document and the rule, never the matched text: from the
  hub as a 400, from a 0.11.0 client before any hub call. To go on,
  replace the value with a placeholder such as `<token>` or `${NAME}`;
  there is no override. A document already on the hub is not rescanned,
  but its next edit meets the policy, so an operator who keeps example
  credentials in shared documents checks them before or right after the
  upgrade.
- **A consumer of the board feed** (`board.read`) meets a new closing
  value: a task that becomes a feature gets one entry `to: "FEATURE"`,
  and one that is turned back gets an entry that reopens it. A consumer
  that treats an unknown closing value as an error is updated first.
  aicrewd needs no change, checked against aicrew v0.11.0: it accepts
  any upper-case state name in `from` and `to`, `FEATURE` included, and
  its default board wake announces a change only when it is to READY or
  touches a task the team has an attempt for. Upgrading the hub does not
  force an aicrew upgrade.
- **No setting changes.** No new environment setting, and the existing
  routes and tools keep their defaults: lists and counts show tasks only
  unless `kind` is given.

### Security

- **A shared document that holds a likely secret is refused, on the hub
  as well as on the client, and the user is told why** (a follow-up of
  security audit finding A-2). One document policy (`redact.ScanDocument`)
  is applied by the client publisher, by MCP `update_doc` before any hub
  call, and by the hub's document write, so the three cannot drift apart:
  - **It refuses** what it refused before (private key blocks and the
    recognised vendor token formats), and now also a bearer token's value
    of 16 or more token characters, and a credential assignment
    (`api_key = …`, `password: …`) whose value is 20 characters or more
    and mixes letters and digits.
  - **A placeholder is no finding**: `<token>`, `${NAME}`, `%{name}`,
    `{{ … }}`, `[REDACTED]`, `$NAME`, `%NAME%`, a mask such as `********`
    or `***NAME***`, a value that ends in a `...` cut after fewer than 12
    characters, and a value starting with `your`,
    `example`, `placeholder`, `changeme`, `dummy` or `redacted` (or
    equal to `token`, `secret` or `password`). A wrapper around a
    generated-looking value (a run of 12 or more letters and digits
    holding both) is that value, not a placeholder. A document that must
    show a credential's form uses one; there is no override.
  - **It warns** on an authorization header, on a bearer value made of
    letter-only words joined by `-` or `_` (all lowercase or all
    uppercase, as `MY_SECRET_TOKEN_HERE`), on a shorter or letters-only
    credential assignment, and on one whose value is a filesystem path
    (`/…`, `./…`, `../…`, `~/…`, `C:\…`) made of names, which says where
    a secret lives; a generated-looking run inside it still refuses, since
    base64 may start with a slash.
  - **Every message on this path names the project** as well as the
    document and the rule, never the matched text, and says what to do.
    A sync over several projects used to name only the document.

  Records and task text keep exactly today's refusals. A document already
  on a hub is not rescanned; an edit of it meets the policy. The hub
  answers a refusal with the same 400 as before, now naming the project;
  an older client meets it as that error.
- **The setup check no longer reports a handoff reached through a link as
  present.** `aimem wire` (with or without `--check`) and the team setup
  fail it, name the link and say to replace it with a real file, where
  they said "handoff file present" while every checkpoint refused to
  publish it. `update_doc`'s
  reply for a bound file behind a link no longer suggests `aimem docs
  pull`, which refuses the same link; it names the link and the fix.

### Added

- **The store keeps features** (docs/DESIGN-feature-record.md, the store
  half; the routes and MCP tools follow). Schema 26 adds a `kind` column
  to the task table, `task` for every existing row. A feature is a task
  row of kind `feature`, with its link to one goal (the epic: position,
  mandatory or optional, the ground of a mandatory one, a note and an
  alternative) stored beside the content. A task write keeps both, so an
  older client's full update cannot drop them, and it cannot move a
  feature off its goal. A feature is not work: a claim, an offer and team
  management refuse it, no task may depend on one (the claim's dependency
  walk, the offer and a task write each refuse it and name it), and it
  moves into DONE only with an evidence reference. The board feed gets
  one entry when a task becomes a feature (`to: "FEATURE"`) and one when
  it is turned back, and nothing in between. Lists and counts show tasks
  by default, a search finds any record, and both take a kind and a
  feature filter.
- **Features of a goal over the hub and MCP** (docs/FEATURES.md, the
  second half of docs/DESIGN-feature-record.md). Three new routes, each an
  MCP tool: `set_feature` (`PUT /v1/tasks/{id}/feature`) turns a task into
  a feature, changes its link, or with `remove` turns it back;
  `confirm_feature_task` (`POST /v1/tasks/{id}/feature/tasks`) adds a task
  to a feature's confirmed tasks or takes it out, refusing a feature of
  any project and a task the caller cannot read; `list_features`
  (`GET /v1/projects/{p}/epics/{e}/features`) gives the goal's features in
  position order, marking a shared position. `create_task` takes an
  optional `feature` link, and `list_tasks`, `search_tasks` and the counts
  take `kind` and `feature`. They work with one ordinary task token and no
  team; in team mode `list_features` is a read under the profile's grant,
  and the two writes are not served. A member's read of a task's text for
  an offer answers a feature as not found. On a hub one release older, the
  feature tools say to upgrade the hub, and a create with a link is
  refused there, never stored as work. docs/FEATURES.md also holds the
  carry-over procedure for a goal's trial records.

## [0.10.27] — 2026-11-16

Two fixes to how group knowledge reaches a machine. A machine now syncs
every group its projects declare, also one it has never written to, and
the stdio tools read such a group as empty until the first sync pulls it,
where `recall_memory` used to fail with `no such project` (#375). A
group's config that differs between a machine and the hub can now be
converged on purpose with `aimem group <name> --publish` or `--adopt`, and
`--hub <hub>` shows both sides; an edit with `aimem group` no longer
clears a hub key that is empty on the editing machine (#376). Upgrade the
clients, then run `aimem sync --hub <name>` (or `aimem sync --all-hubs`)
once, so a declared group is pulled. Hubs and clients upgrade in either
order; an older hub answers `--adopt` and `--hub` for a group it does not
hold with a plain refusal instead of naming the missing group. The on-disk
schema stays at 25 and the access schema at 10.

### Fixed

- **A declared group that this machine has never written to is now
  synced.** Sync asked the hub only for the groups with a local store, so
  a machine that only read a group never received its memories. In that
  state, `recall_memory` with the group's scope, and with scope `both`,
  failed with `no such project` and dropped the project's own hits.
  - **Sync:** it now asks for every group declared by a project bound to
    that hub, and the store appears with the first record the pull
    imports. Run `aimem sync --hub <name>` (or `--all-hubs`) once after
    the upgrade.
  - **The stdio tools:** a declared group without a local store reads as
    empty in `recall_memory`, `review_memories` and `get_design_doc`.
    With the explicit group scope, `recall_memory` says that this machine
    holds no store of the group yet and how a sync pulls it. A group name
    the hub does not hold answers the same way, so check the name when the
    answer stays empty after a sync.
    The local service now marks that refusal with the error code
    `no_such_project`, and the tools act on the code, not the message.
    Any other failure, including an existing store that cannot be
    opened, is still an error, and a read still creates no store.
  - **Before this fix:** `aimem group <name>` creates the empty store, and
    the next sync then pulls the group.
- **A group's config that differs between a machine and the hub can now
  be converged.** Sync keeps a differing `about`, `policy`, `chapters` or
  `features` value on both sides, and its message advised a re-save that
  only an edit flag performed.
  - **New:** `aimem group <name> --publish` makes this machine's config
    the hub's, `--adopt` takes the hub's, and `--hub <hub>` alone shows
    both side by side. Each reports every key and fails when any key
    failed; publish never sends an empty key, and adopt checks the hub's
    values before it saves them. A publish reaches the hub only: other
    machines keep their own value until they adopt.
  - **Sync:** stays fill-only. Its message for a differing key now names
    both commands with the hub's name, and the hub's own log names none.
  - **Editing:** the push after `aimem group <name> --about …` (or any
    edit flag) sends only the keys this machine holds. Before, a machine
    whose `chapters` were empty cleared the hub's chapters when it edited
    another key. It now uses the sync's hub client, gives each request 10
    seconds, and stops at the first key that cannot reach the hub.

## [0.10.26] — 2026-11-15

The stdio document and record tools now confirm the checkout's pinned
project with the member's task credential before they use the machine's
checkpoint credential, and name the hub and the credential in every result
(audit A-9). Upgrades keep the newest two state copies of each kind and
remove the older ones, and `aimem upgrade` ends a failed run with one line
that says how the rollback ended. A standing check runs a real client
upgrade and its rollback, nightly and at each tag. Upgrade the clients: a
member whose task credential holds only a read grant on a project can no
longer write its documents or records through these tools, and a hub entry
that holds a task credential over plain http or `insecure` refuses them
(see Security). The on-disk schema stays at 25 and the access schema at
10. Includes PR #371, #372 and #373.

### Security

- **The stdio document and record tools confirm the project before they
  use the machine's checkpoint credential** (security audit 2026-10,
  finding A-9). `list_docs`, `read_doc`, `update_doc`, `list_records`,
  `get_record` and `put_record` took the project, groups and hub from the
  checkout's `.aimem.json` and sent the hub entry's checkpoint token, for
  which the hub checks no project grant.
  - **With a task credential on the hub entry**, each call first asks
    the hub, with that credential, whether the pinned project is readable
    (and writable, for `update_doc` and `put_record`). It is refused when
    the answer is a 404, and when it is anything else that is not a
    grant: an error, a timeout or an unreadable answer. `list_docs` and
    `read_doc` of the project now read with the task credential, over the
    strict client only: no proxy, no redirect followed, and nothing sent
    when that client cannot be built for the hub entry.
  - **Without one**, the call proceeds and its result says "scope not
    confirmed".
  - **Group scopes** are named as declared by the repository, never as
    confirmed.
  - **Every result** names the hub and the credential.
  - **Announcements:** the first use of a hub, project and groups from a
    checkout is announced, and so is any later change of them.
  - **What changes for a member:** a member whose task credential holds
    only a read grant on the project can no longer write its documents or
    records through these tools. A hub entry that holds a task credential
    but is plain `http://` or `insecure` refuses too, since a task
    credential is sent only over verified https (`aimem hub list` shows
    each entry's trust).
  - **What it does not cover:** the checkpoint push, meta writes and sync
    pulls still follow `.aimem.json` alone.

### Added

- **A real client upgrade in CI.** The `client-upgrade` job installs a
  published release with the one-liner, checks that an upgrade to a
  binary that never serves rolls back, then runs `aimem upgrade` to the
  next release and checks the binary, the OpenCode plugin, the Claude
  Code hooks and the service. It runs nightly and on a manual run on
  Linux and Windows, and on macOS at each tag in a release job that the
  release does not wait for: it proves published releases, so a failure
  is filed as a task and never holds a release. The two versions are in
  `scripts/client-upgrade.env`, moved forward after each release
  (docs/DEVELOPMENT.md).

### Changed

- **Upgrades remove old state copies.** Every upgrade copies the state
  root to `<state root>.backup-<UTC time>`, and a rolled-back one leaves
  `<state root>.failed-<UTC time>`; nothing removed them, and a hub
  collected one per upgrade. After an upgrade that comes up healthy,
  `install.sh`, `install-hub.sh` and `install.ps1` now keep the newest
  two copies of each kind, remove the older ones and print
  `removed the old state copy <path>` for each. A failed or rolled-back
  upgrade removes nothing, and only directories named exactly that way
  beside the state root are touched.
- **`aimem upgrade` says when the installer rolled back.** A failed run
  now ends with one line: `aimem: the upgrade to <release> failed and
  was rolled back: aimem <previous> is running again ...`, the
  installer's own report, or a line that says the installer reported no
  rollback. On Windows the report no longer reaches the reader only
  inside a PowerShell error record. The client-upgrade check asserts the
  line once its FROM release has it (`ROLLBACK_LINE_SINCE` in
  `scripts/client-upgrade.env`).

## [0.10.25] — 2026-11-15

The release is built in two jobs. A `build` job with read access only runs
the guards, the tests and the build; a `publish` job checks out nothing,
checks the files `build` handed over against `SHA256SUMS`, attests the
build provenance of every asset (audit A-8; `gh attestation verify <file>
--repo BlackVS/aimem`) and creates the release. Actions are pinned by
commit, and staticcheck and govulncheck are pinned as tools in `go.mod`
(audit A-12). Every release now publishes the reference process set as
`aimem-process.tar.gz`, and `process select --from-archive` and
`process refresh --from-archive` take it by its tag with neither `git`
nor the network; `select` now refuses an archive that records no commit,
or one whose commit differs from a typed `--commit`. `boot.ps1` follows a
download's redirects only to https, and `install-hub.sh` runs nothing
from a truncated download. The on-disk schema stays at 25 and the access
schema at 10. Includes PR #366, #367, #368 and #369.

### Security

- **Release provenance (audit A-8).** The release job attests the build
  provenance of every file it publishes, `SHA256SUMS` included, with
  `actions/attest-build-provenance`. `SHA256SUMS` only shows that a download
  arrived as published; `gh attestation verify <file> --repo BlackVS/aimem`
  shows that this repository's release workflow built it (ADMIN-MANUAL,
  "Releases"). The write permissions the release and the attestation need
  are scoped to the release job. The attestation names the ref the run
  started from, so a manual run started from a branch instead of its tag is
  refused (`gh workflow run release.yml --ref vX.Y.Z -f tag=vX.Y.Z`).
- **Actions pinned by commit (audit A-8).** Every action in
  `.github/workflows` is named by a full commit SHA with its version in a
  comment, so a tag moved upstream cannot change what runs here.
  Dependabot's weekly `github-actions` update keeps the pins.
- **Lint tools pinned in go.mod (audit A-12).** staticcheck v0.8.2 and
  govulncheck v1.9.0 are tool directives in `go.mod`, run with
  `go tool staticcheck` and `go tool govulncheck` in CI and in the
  documents, instead of `@latest`. They build on the pinned Go 1.26, so the
  lint job no longer switches the toolchain.
- **boot.ps1 follows a download's redirects only to https.** Windows
  PowerShell 5.1 follows a redirect from https to http and downloads over
  http (PowerShell 7 refuses one). `boot.ps1` now follows each redirect
  itself, as the forge's release downloads need, and stops the install,
  with nothing installed, at a redirect to anything but https.
- **The release is built without write permissions.** The tests and the
  cross-build ran in the job that held `contents: write` and the OIDC token
  the attestation is signed with, and its checkout kept the token in the git
  configuration. A `build` job with read access only now runs the guards,
  the tests and the build, and hands the files to a `publish` job as a
  workflow artifact. `publish` checks out nothing: it checks the artifact
  against the digests `build` passed as job outputs, every file against
  `SHA256SUMS`, and that the files are exactly the ones `SHA256SUMS` lists,
  then attests them and creates the release. No checkout in
  `.github/workflows` keeps the token (`persist-credentials: false`).

### Changed

- **install-hub.sh runs nothing when its download is cut short.** Like
  `boot.sh`, it defines its functions and runs everything from `main` on
  its last line, so `curl ... | bash` as root runs nothing from a
  truncated download. A test runs every prefix of both scripts.
- **An incomplete export is named as such.** With `AIMEM_BASE`, a file the
  export's copy of a release lacks is reported as an incomplete export to
  export again, by `boot.sh`, `install-hub.sh` and `aimem upgrade`,
  instead of as an older release; `aimem upgrade` no longer offers the
  forge's one-liner then.
- **boot.sh needs curl only to fetch.** An install from a directory export
  runs on a machine without `curl`.
- **The Windows export install copies boot.ps1 first.** Windows PowerShell
  refuses to run an unsigned script straight from a share named by a
  dotted host name or an address; ADMIN-MANUAL, "Installing from an
  aiforge export", copies `boot.ps1` to a local folder and runs the copy
  (a failed copy stops it, so a copy an interrupted run left is never run),
  and says how a private certificate authority is trusted for an https
  export.
- **Faster Windows installer tests.** The documented Windows install test
  runs all its cases in one PowerShell process per shell.
- **`process select --from-archive` takes the commit from the archive.**
  `aimem process select <repo> <tag> --from-archive FILE` now selects
  the commit the archive records and stores the tag as given, as
  `process default set` does, without resolving the tag over the network,
  so a closed-network hub host selects the release's
  `aimem-process.tar.gz` by its tag with neither `git` nor
  `git get-tar-commit-id`. With `--commit`, a commit that is not the one
  the archive records is refused, naming both, and nothing is selected; it
  used to be stored as typed. An archive that records no commit (exported
  by 0.10.16 or earlier, or made by hand) is now refused by `select`, as
  `default set` already refused it: export it again.
- **`process refresh --from-archive` checks the archive's commit, not its
  name.** It compares the commit the archive records with the selection's,
  so the release's fixed name `aimem-process.tar.gz` refreshes the
  selection made from it, and an archive of another commit is refused
  whatever it is called. An archive that records no commit is refused here
  too.

### Added

- **The reference process set is a release asset.** Every release
  publishes `aimem-process.tar.gz`: the tag's `processes/aimem`, recording
  the tag's commit, in the form `aimem process select --from-archive`
  reads, listed in `SHA256SUMS` and attested with the other assets. An
  aiforge export carries it under `<base>/aimem/<tag>/`, so a hub host in a
  closed network selects the reference process without `aimem process
  export` on a connected machine (ADMIN-MANUAL, "Selecting a project's
  process documents"). `scripts/process-archive.sh` builds it from the
  checkout, with no network, and a test imports what it builds. A test
  fails when a text of the set names a host or an IPv4 address that is not
  on its allow-list (loopback and documentation addresses are).

## [0.10.24] — 2026-11-15

A grant is now read or write (access schema 10). A read grant reads a
project's tasks, knowledge, repository, process and skills, and writes
nothing. Every write is decided in one place. Outside team mode, a
project the caller cannot read now answers as an unknown project on every
route, writes and reservations included, and a reader that may not write
gets a 403 naming what a write needs; team mode keeps its answers.
`aimem upgrade` checks every file it runs against the release's
`SHA256SUMS` (audit A-11, the client part) and can upgrade from an
aiforge export. `golang.org/x/sys` moves to v0.50.0. The on-disk schema
stays at 25; the access schema moves to 10, so back up the access
database before the hub upgrade (see the upgrade notes). Includes PR
#360, #362, #363 and #364.

### Security

- **`aimem upgrade` checks every file it runs** (security audit 2026-10,
  finding A-11, the rest of it). The command used to verify only the
  binary, then run the installer from the tag's source archive, which
  nothing checked. Now it takes the installer (`install.sh`, or
  `install.ps1` on Windows) and the OpenCode plugin (`aimem-opencode.ts`)
  from the release's assets, checks each against `SHA256SUMS` as the boot
  scripts do, and never asks for the source archive. A release whose sums
  list no installer predates v0.10.23, the first release with these
  assets; the command refuses it and prints that release's own one-liner.
  Every download is https, and a redirect to plain http is refused.
  With A-11 closed in the clients, the release's provenance stays with
  A-8 and A-12. The installers do not change.

### Added

- **`aimem upgrade` from an aiforge export.** With `AIMEM_BASE` set to an
  export (format 1), as an absolute directory or an `https://` URL, the
  command takes the release the export's `MANIFEST` names, or the one
  `--release` names, and its files from `<base>/aimem/<tag>/`. It makes
  no call to the GitHub API and contacts no other host. A missing
  `MANIFEST`, a format other than `aiforge-export 1`, a `MANIFEST` with no
  `aimem` line and a release the export does not hold are refused
  (INSTALL-CLIENT.md, "Upgrading").
- **Read grants.** A grant is now read or write. A read grant lets every
  token of its user, or of its group's members, read the project's tasks,
  knowledge, repository reference, process reference and set, and skills
  index and set, and write nothing; a write grant
  also lets user- and project-scoped tokens write. `aimem access grant add
  --read` makes one (`PUT /v1/projects/{p}/access/{kind}/{id}?access=read`),
  and granting again sets the access the request names, effective on the
  next request. `aimem access list`, `aimem project` and the readiness
  checklist mark read grants; `aimem project onboard` raises a user's read
  grant to write.

### Changed

- **Knowledge, repository, process and skills reads follow the grant of
  either kind.** Recall, the document list, a document, the project's
  repository reference, its process reference (`GET
  /v1/projects/{p}/process`) and process set, and its skills index and
  skills set used the write predicate; they now use the task reads'
  predicate, so a read-only-scope token with a grant reads them, as it
  already read the project's tasks. The admin token, a legacy writer token and the local
  socket still read every project.
- **One write decision, and a project the caller cannot read answers as
  unknown everywhere.** Every write, task, epic, comment, triage, team
  session and reservation, is decided by one access-store call that says
  allowed, read-only or hidden, and `Store.CanWrite` is gone. Outside team
  mode, a caller who cannot read a project now gets the answer of a
  project that does not exist on every route, writes included, and a
  caller who reads it but may not write gets a 403 that names the missing
  write grant or writing token. A test walks the whole ordinary route
  table and fails on any route that tells the two apart. Team mode keeps
  its answers.
- **`aimem access grant add` and `aimem team provision` say when they
  raise a read grant to write.** The grant route's answer names the
  `previous_access`, and both commands print a line when a read grant
  became a write grant.
- **golang.org/x/sys v0.49.0 to v0.50.0** (#360).

### Upgrade notes

- The hub's access database moves to schema 10. Every existing grant
  becomes a write grant, so every token reads and writes exactly as
  before. An older binary refuses a schema-10 database; keep a backup of
  the access database before the upgrade if a rollback may be needed.
- A read-only-scope token with a grant now reads that project's knowledge,
  repository reference, process reference and set, and skills index and
  set.
- A project-scoped token may be issued under a read grant; whether it
  writes is decided at each write by the grant's kind, so raising the
  grant later lets the same token write without a reissue.
- What a client now receives for a project its token cannot read, outside
  team mode:
  - A task, epic, comment, triage or team-session write answers 404 with
    the unknown project's body (before: 403 "token scope or current grant
    does not permit writes"). The same holds for a project recreated under
    an old name, whose grants stay with the old instance.
  - The reservation routes answer 404 `task_unavailable` (before: 403
    `grant_denied`, or a 400 `invalid_request` or 403 `role_forbidden`
    decided from the body before the grant). The grant and the project
    are now checked before the body and the role.
  - `GET /v1/access/identity?project=` answers 404 "unknown project"
    (before: 200 with `task_write: false`).
  - A task id prefix on a write resolves among the tasks the caller
    reads, as a read's already did, so an ambiguous one names no task the
    caller cannot read.
- A caller who reads the project but may not write it, a read-grant
  holder or a read-only-scope token with a grant, gets 403 on a write.
  The task routes' message names the write grant and the writing token it
  needs; the reservation routes answer `grant_denied`, a read-only-scope
  token included (before: 401 `invalid_credential`). The team-session
  reads (`teams/mine`, members, assignments) still need a write grant: a
  read-grant holder gets 403 there.
- `PUT /v1/projects/{p}/access/{kind}/{id}` adds `previous_access` to its
  answer (`read`, `write`, or empty for a new grant).
- `aimem` clients built before this change report the identity check's
  404 as an unavailable hub; this release's clients say the project is
  unknown or not readable by the credential and name `aimem access grant
  add`. `aimem teams setup` still prints the operator handoff for a member
  with no grant: on that 404 it reads the credential's identity without a
  project for the user to grant.

## [0.10.23] — 2026-11-14

Task reads follow the project grant (audit A-10). Outside team mode, a
token reads a project's tasks, comments, history and epics, and sees the
project in the list, only while its user holds a grant on it. Grant every
standalone reader before the hub upgrade; the upgrade notes say how. The
installers can install from an aiforge export in a closed network, and the
boot scripts check every file they run against the release's
`SHA256SUMS` (audit A-11, the installer part). This is the first release
with its installer files as assets; the boot scripts install an older
release by handing over to that release's own boot script.
`modernc.org/sqlite` moves to v1.62.0. The on-disk schema stays at 25 and
the access schema at 9. Includes PR #352, #356, #357, #359 and
#361.

### Security

- **Task reads follow the project grant** (security audit 2026-10,
  finding A-10). Outside team mode an ordinary token used to read the
  tasks, comments, history and epics of every project on the hub, and
  list every project; scope and grants limited writes only. Now it reads
  a project only while its user holds a current grant on it, directly or
  through an access group, and while the token's scope reaches the project.
  - **The check.** It is the knowledge reads' predicate, with one addition:
    a read-only-scope token reads its user's granted projects as well.
  - **Refusals.** A project without a grant answers `404` with the same
    body as a project that does not exist: "unknown project, or this
    token's user holds no grant on it; a hub admin grants access with
    `aimem access grant`". A task id in such a project answers the same as
    an unknown task id. An id prefix resolves among the readable tasks
    only.
  - **The project list** shows only the granted projects.
  - **The hub's log** records every refused task read with the token's
    user and the project, never task content (`task read refused: no grant
    on the project`). Knowledge reads record no refusal; this line covers
    task reads only.
  - **Claims.** A personal claim proves a dependency in another project
    only under the same grant.
  - **Identity and tools.** The identity route answers `task_read:
    granted-projects`, and the MCP task read tools say so.
  - **Unchanged.** Writes, team mode (the team profile's grants decide),
    aicrewd's peer reads (already scoped to granted instances), the admin
    token and the local socket.
- **The boot scripts check every file they run** (security audit 2026-10,
  finding A-11, the installer part). `boot.sh` and `boot.ps1` used to run
  `install.sh` / `install.ps1` and the OpenCode plugin from the tag's
  source archive, which nothing checked. Now the release publishes them as
  assets (`install.sh`, `install.ps1`, `aimem-opencode.ts`, beside
  `boot.sh`, `boot.ps1` and `install-hub.sh`), all listed in
  `SHA256SUMS`, and the boot scripts check each against the sums before
  they use it. `boot.sh` runs from one function called on its last line,
  so a download cut short runs nothing. `boot.ps1` matches a sums line on
  the whole file name, never on a suffix of another name. The rest of
  A-11 stays open: `aimem upgrade` still reads the source archive (task
  01a18904), and the release's provenance belongs to A-8 and A-12.

### Added

- **Install in a closed network from an aiforge export.** `AIMEM_BASE`
  names an export, as an absolute directory (on Windows also a
  `\\host\share` path) or an `https://` URL; plain http is refused.
  `boot.sh`, `boot.ps1` and `install-hub.sh` read it.
  - **The layout** is format 1: `<base>/MANIFEST` starts with `aiforge-export 1` and names
    the release in an `aimem <tag>` line, and `<base>/aimem/<tag>/` holds
    that release's assets as published, with its `SHA256SUMS`.
  - **The release.** `AIMEM_VERSION` wins over MANIFEST.
  - **Verification** is the same as for a github.com download.
  - **Isolation.** With a base the installers contact no other host.
  - **The hub's client hint** prints the client install command with the
    same base.
  - **Refusals.** A missing MANIFEST, an unknown format, no aimem line, a
    missing file or a sum mismatch stops with the path, and nothing is
    installed.

  docs/ADMIN-MANUAL.md, "Installing from an aiforge export", has the
  forms.
- **`install-hub.sh` checks the binary before it changes the host.** It
  resolves the release and checks the binary before it creates the
  service user, so a bad download leaves the host as it was.

### Changed behaviour

- **The boot scripts no longer build from source.** When a release had
  no binary for the machine, `boot.sh` and `boot.ps1` built one from the
  tag's source archive with Go. Every platform the docs name has a
  release binary (linux and macOS on amd64 and arm64, Windows on amd64),
  so no documented install took that path. On another platform, build
  from a checkout as docs/INSTALL-CLIENT.md, "Manual install and other
  modes", describes. `tar` is no longer needed.
- **An older release is installed by its own boot script.** The boot
  scripts now install a release from its assets, and the release carrying
  this entry is the first to publish its installer files as assets. When
  `AIMEM_VERSION` names an older release, whose `SHA256SUMS` lists no
  installer, `boot.sh` and `boot.ps1` print that they hand over, fetch
  that release's own boot script from the repository at its tag, and run
  it with the same environment, as its own one-liner would. With
  `AIMEM_BASE` there is no hand-over: an export holds only releases with
  the assets, and the install stops with a message that says so.

### Changed

- **modernc.org/sqlite v1.61.0 to v1.62.0** (libc v1.80.1); on-disk schema
  unchanged.

### Upgrade notes

- **Grant before you upgrade the hub.** A token whose user holds no grant
  on a project loses its task reads there the moment the new hub starts:
  - the project disappears from its project list;
  - its board and MCP reads answer 404 as for an unknown project.

  `aimem access list` on the hub host shows, per project, who is granted;
  its users table shows each user's tokens and their scopes.
  `aimem access list --user NAME` narrows it to one user. Grant each
  standalone reader the projects it reads with `aimem access grant add
  --project PROJECT --user-name NAME`, or with a group grant. After the
  upgrade, the hub's log names every refused read (`task read refused`)
  with the user and the project.
- **The least-privilege limit.** A grant names a project, not a kind of
  access; there is no read-only grant yet. A reader outside team mode either
  holds an ordinary grant, which also lets its user- or project-scoped
  tokens write, or reads with a token of read-only scope
  (`aimem access token-issue --read-only`), which never writes.
- **Team mode and aicrewd need nothing.** Team conversations already read
  only the team's granted projects, and aicrewd's peer reads only the
  instances its peer is granted.
- **Clients need no upgrade.** The change is the hub's. No client acts
  on `task_read`, and a refused read is an ordinary 404.
- **`aimem upgrade` is unchanged.** It still downloads from github.com
  and reads the tag's source archive. A closed network upgrades with the
  newer release's boot script from the export.

## [0.10.22] — 2026-11-12

The reference process set's decomposition rule weighs the fixed cost of a
pull request: a task is one complete, verifiable outcome, work is not cut
finer than S, and L or XL work is split only where a reviewer could not
read a part whole. macOS leaves the pull-request and master gates and is
tested in the release workflow, which publishes only when that job
passes; this is the first release built that way. The new-project
quickstart's forge step stores the agent's token once. No Go code
changed: the binary behaves as 0.10.21 does. The on-disk schema stays at
25 and the access schema at 9. Includes PR #351, #353 and #354.

### Upgrade notes

- **A project gets the new decomposition rule only when its
  administrator selects the v0.10.22 tag.** The set requires the same
  three skills as 0.10.21, so a hub that already holds ai-skills 1.34.0
  or later needs no new import for the selection. The set's bootstrap budget is now 13 KiB; the handbook and
  checklists fit within it.
- **The quickstart's forge step expects ai-skills 1.35.0 or later**,
  where `forge-gates` and `verify-delivery` read the token from Git's
  credential helper. A hub with an older import keeps working; only the
  step's text assumes 1.35.0.
- **Clients and hubs can be upgraded in either order, or not at all.**
  No route, answer shape or schema changed. Clients upgrade with
  `aimem upgrade` from 0.10.19 or later; a hub keeps `install-hub.sh`.
  Going back to 0.10.21 is putting the binary back.

### Changed

- **The process handbook's decomposition rule weighs the fixed cost of a
  pull request.** "Scope, pickup and decomposition" no longer opens with
  a preference for small increments: a task is one complete, verifiable
  outcome and one pull request, work is not cut finer than S (an XS
  outcome stays one task), and its internal
  components are checklist steps. A split needs a justification that
  counts the CI run, reviews, merge and post-merge CI each pull request
  costs; large scope alone does not require one, and L or XL work is
  split only where a reviewer could not read a part whole, no finer than
  M. The READY checklist items `ready.plan` and `ready.team` carry the
  rule, and the team playbooks, the roadmap and AGENTS.md now agree with
  it. The set's bootstrap budget (`budget_bytes` in its manifest) rises
  from 12 KiB to 13 KiB to fit the rule. A project picks the rule up
  when it moves its process pin.
- **macOS is tested at the release, not on every pull request and
  master push.** CI's `test` matrix runs on Linux and Windows. The
  release workflow runs `go vet`, `go test`, a native build and the
  launchd install check on `macos-latest` at the tag, and builds and
  publishes the release only when they pass. GitHub's macOS runners went
  unassigned for long stretches and held merges until someone re-ran
  the job. The master ruleset no longer requires `test (macos-latest)`.
- **The new-project quickstart's forge step stores the agent's token
  once.** Step 3.7 no longer copies a Gitea token from the platform's
  credential store into a temporary file for every call: from ai-skills
  1.35.0, `forge-gates` and `verify-delivery` read it from Git's
  credential helper themselves, and the step shows the call with
  `--forge-user`. The GitHub paragraph says to stop when `gh auth status`
  reports the token stored in a file, and to make a credential store
  available and log in again. The sample `aimem process show` output
  shows ai-skills 1.35.0.

## [0.10.21] — 2026-11-02

The hub accepts a provider at a loopback, private or link-local address
with no setting again: `AIMEM_PROVIDER_ALLOW_PRIVATE` is gone, and a model
server on the hub's machine or local network works as it did before
0.10.14. The reference process set requires forge-gates and
verify-delivery beside oh-code-review. The new-project quickstart starts
from a clone, says which wired files a project commits and which stay
local, and shows GitHub and Gitea side by side; `aimem wire` ends with
the same rule. The documented Windows install is one line again, and
`irm … | iex` of `boot.ps1` leaves the window as it found it. The on-disk
schema stays at 25 and the access schema at 9. Includes PR #339 to #349.

### Upgrade notes

- **A hub whose env file sets `AIMEM_PROVIDER_ALLOW_PRIVATE=1` keeps
  working.** The line is ignored and can be removed. A hub whose
  providers are public `https://` URLs sees no change.
- **A project gets the new process set only when its administrator
  selects it.** Before selecting the v0.10.21 tag, import an ai-skills
  release that carries forge-gates and verify-delivery, 1.34.0 or later,
  on the hub. Until then the hub warns that it lacks required skills,
  and a member's `aimem skills install` refuses them with the import
  command. After the selection, each member runs `aimem skills install`
  again for the two new skills.
- **A project that committed `.aimem.json` or `docs/SESSION-STATE.md`
  can keep them.** Committing `.aimem.json` is right when every member
  registers the hub under the same name. To move both out of Git, add
  the `.gitignore` lines of the new-project quickstart's step 3.5 and run
  `git rm --cached .aimem.json docs/SESSION-STATE.md`, which keeps the
  files on disk.
- **Clients and hubs can be upgraded in either order.** No route or
  answer shape changed; a hub at 0.10.21 accepts provider URLs that an
  older hub refused.
- **Clients upgrade with `aimem upgrade`**, from 0.10.19 or 0.10.20. A
  client on 0.10.18 or older moves once with the one-liner. A hub keeps
  `install-hub.sh`.
- **The on-disk schema stays at 25 and the access schema at 9.** A hub
  or a client goes back to 0.10.20 by putting its binary back. A hub
  back on 0.10.20 again refuses to save, list the models of or test a
  provider at a private address, unless its env file sets
  `AIMEM_PROVIDER_ALLOW_PRIVATE=1`.

### Security

- **The hub no longer refuses a provider at a loopback, private or
  link-local address, and `AIMEM_PROVIDER_ALLOW_PRIVATE` is gone.** Since
  v0.10.14 the provider save, the model list and the test button refused
  a plain `http://` base URL and those addresses unless the hub's env
  file set `AIMEM_PROVIDER_ALLOW_PRIVATE=1`. The guard and the setting
  are removed: a model server on the hub's machine or local network,
  such as Ollama, vLLM or a LAN LiteLLM, saves and works with no
  setting, over `http://` or `https://`, and curation, embeddings and
  the text check dial it as they always have. The hub's admin is the
  operator of its machine (`install-hub.sh` creates the admin token
  there, and members cannot edit the provider registry), so the guard
  stood against an actor the hub does not have, while it broke the
  normal closed-network install. The rest of audit A-7 stays: a save
  that moves a provider's base URL needs its token again, and a base URL
  must still be an `http(s)` URL with a host.

  **Upgrade note.** An env file that sets
  `AIMEM_PROVIDER_ALLOW_PRIVATE=1` keeps working: the line is ignored
  and can be removed.

### Changed

- **`aimem wire` ends by saying what stays out of Git, and one list
  holds the files it writes.** Its closing line used to say "Commit the
  new files if the project is tracked", which included `.aimem.json` and
  `docs/SESSION-STATE.md`. It now reads: commit the files above except
  `.aimem.json` and `docs/SESSION-STATE.md`, which stay local, and it
  points to the `.gitignore` lines in the new-project quickstart, step 3.5.
  INSTALL-CLIENT's wiring table gains a column that marks each file
  committed or local, and it lists the `/resume_team` entry points, which
  wire writes beside `/join_team`. One list in the code feeds the closing
  line, and tests hold four things to it: what wire writes, the
  `.gitignore` lines (asked of Git itself), INSTALL-CLIENT's table and
  the quickstart's list.
- **The new-project quickstart starts from a clone and says what to
  commit.** `docs/QUICKSTART-NEW-PROJECT.md` closes four gaps found by
  running it for a new project on a workstation that already worked with
  the hub:
  - Step 3.1 creates the repository on the forge and clones it before
    anything is wired. When the directory already holds files, it shows
    `git init` and `git remote add` for an empty repository.
  - Step 3.5 lists the wired files a project commits (`AGENTS.md`,
    `CLAUDE.md`, the hook and MCP registrations, the command and team
    entry points) and those it keeps local (`.aimem.json`, the handoff,
    `.claude/settings.local.json`, the skills `aimem skills install`
    puts in place and their `.ai-skills.json`). It gives the `.gitignore`
    lines and says when committing `.aimem.json` is the right choice
    instead. INSTALL-CLIENT points there.
  - Section 1 has the branch for a machine that already works with the
    hub. When `aimem hub list` shows `task-credential:set` and
    `aimem hub credential` names a user, steps 3.3 and 3.4 are skipped,
    and the onboard grants the project to that user.
  - Every forge-specific step is shown for GitHub and for Gitea:
    creating and cloning the repository, `aimem project repo set
    --kind`, and the review labels. The new step 3.7 covers the agent's
    forge credential, kept in the platform's credential store and never
    in plain text: `gh auth login` for GitHub, and for Gitea Git's
    credential helper with a temporary owner-only file for
    `GITEA_TOKEN_FILE`. The agent pushes over HTTPS.
  - Scenario card 01 checks the already-wired machine
    (`aimem hub list`, `aimem hub credential`) before it onboards the
    second project, and expects the three skills the process set now
    requires.
- **The reference process set requires forge-gates and verify-delivery
  beside oh-code-review.** Its handbook tells the agent to check a pull
  request's gates with `forge_gates.py` from the forge-gates skill, and
  the DONE checklist's delivery evidence is what verify-delivery
  produces, but the manifest listed only oh-code-review, so
  `aimem skills install` put only that one in place. A project that
  selects a release carrying this set now gets three required skills:
  `aimem process show` lists them, and `aimem skills install` installs
  two more skill directories per agent client, or refuses with the
  import command when the hub's sets lack them. A project keeps the set
  it selected until the administrator selects a newer tag.
- **The documented Windows install is one line again:**
  `irm https://github.com/BlackVS/aimem/releases/download/vX.Y.Z/boot.ps1 | iex`
  in a PowerShell window, pinned to the release like the curl line.
  README, INSTALL-CLIENT, ADMIN-MANUAL and both quickstarts show it, and
  the knob form is one line too (set the knob, `try { irm … | iex }
  finally { remove it }`). `boot.ps1` checks the binary against the
  release's `SHA256SUMS`; nothing checks `boot.ps1` itself before it
  runs. The block that also checks it stays in INSTALL-CLIENT as an
  optional stricter form. The block had replaced `irm | iex` after the
  chain drew a Windows Defender behavioral warning on an upgrade on
  2026-09-05; `boot.ps1` then started its installer with
  `-ExecutionPolicy Bypass`. It has since started it with
  `RemoteSigned`, for the child process only, and an `irm | iex` upgrade
  from 0.10.18 to 0.10.20 under the default `Restricted` policy drew no
  warning. The scenario test runs every documented line, the knob form
  included, and the optional block against a stub release.
- **A pull request runs the Windows tests of the packages that depend
  on the operating system.** A new `test-windows-pr` job runs `go vet`
  and `go test` on windows-latest for `internal/wiring`,
  `internal/process`, `internal/processctx`, `internal/childenv`,
  `internal/filelock`, `internal/privatefile`, `internal/taskcred`,
  `internal/upgrade` and `internal/adapter`, and the tests that run
  boot.ps1 itself from `internal/installer`. On 2026-10-30 two
  Windows-only failures (#333, #336) reached master, where the full
  Windows leg runs, and held the release preparation until the fix
  merged. The full three-OS suite still runs on master, nightly and
  release/ pull requests, where the new job is skipped.

### Fixed

- **The skills store removes what an interrupted write left behind.** A
  set is written into a temporary `skills/sets/.tmp-*` directory and
  renamed into place; a crash or kill in between left that directory
  for good, on the hub (an import) and on a member (a fetch into the
  cache). The housekeeping after an import and the member's cache trim
  now remove such a directory once it is more than an hour old.
- **A process fetch that ran out of time says so.** When a git child
  of a process fetch outlived its time budget and was stopped, the
  notice read like git's own failure, for example `git init: exit
  status 1` on Windows, where a stopped child exits with status 1 and
  prints nothing. The notice now names the deadline (`git init: context
  deadline exceeded (exit status 1)`).
- **`irm … | iex` of `boot.ps1` leaves the PowerShell window as it
  found it.** Run that way, the script runs in the window's own scope,
  so its `$ErrorActionPreference = 'Stop'` stayed set after the install,
  and a later non-terminating error in that window stopped its command.
  Its other variables stayed too, and so did the process-wide TLS
  setting it narrows to TLS 1.2 for the downloads. The script now runs
  its body in a script block of its own and puts the TLS setting back
  when it ends, after a successful run and after a failed one. What it
  installs is unchanged.

## [0.10.20] — 2026-10-30

`aimem wire` wires a linked worktree of a wired checkout, and refuses an
empty `.aimem.json` there as it does in the main checkout. A project
wired on Windows now gets the guarded Claude Code handoff hook, so a
collaborator without aimem sees no hook error. A retried task write
returns its stored receipt instead of meeting the readability check
again. The on-disk schema stays at 25 and the access schema at 9.
Includes PR #332, #333, #334, #335 and #336.

### Upgrade notes

- **A project already wired on Windows keeps its bare Claude Code
  hook.** `aimem wire` writes the guarded form
  `command -v aimem >/dev/null 2>&1 && aimem session-start || true` only
  when it adds the hook. A project wired on Windows by an earlier release
  has the bare `aimem session-start` in `.claude/settings.json`; it still
  counts as present, works for everyone with aimem, and is not rewritten.
  To spare its collaborators without aimem the hook error, replace that
  command with the guarded form by hand, or delete the hook entry and
  run `aimem wire` again, which adds the guarded one. Then commit the
  file if the project keeps it in Git. Projects wired on Linux or macOS
  already have the guarded form.
- **The Codex hook does not change.** `.codex/hooks.json` keeps the bare
  `aimem session-start`: Codex runs hook commands without a shell, so
  the command cannot be guarded. A Codex collaborator without aimem sees
  one non-fatal `hook: SessionStart Failed` line per session start, as
  before. Because the spelling is the same, Codex does not ask to trust
  the hook again.
- **A worktree of a wired checkout can be wired now.** Run
  `aimem wire` at the worktree's top. It writes the client files there
  and no `.aimem.json`; the main checkout's file governs. An empty or
  whitespace-only main `.aimem.json` makes it fail and exit non-zero:
  write `{}` into that file, or remove it, in the main checkout.
- **Clients and hubs can be upgraded in either order.** No route or
  answer shape changed. Only a hub at 0.10.20 replays a retried task
  write before the readability check; an older hub answers such a retry
  as before.
- **Clients upgrade with `aimem upgrade`**, from 0.10.19. A client on
  0.10.18 or older moves once with the one-liner (on Windows,
  `irm https://github.com/BlackVS/aimem/releases/download/v0.10.20/boot.ps1 | iex`).
  A hub keeps `install-hub.sh`.
- **The on-disk schema stays at 25 and the access schema at 9.** A hub
  or a client goes back to 0.10.19 by putting its binary back.

### Changed

- **`aimem wire` wires a linked worktree of a wired checkout.** It used
  to refuse one, and its advice to commit the wired files did not help a
  project that keeps them untracked: a session started in the worktree
  loaded no handoff and had no aimem tools. Run at the worktree's top, it
  now writes the client files there: the hooks, the MCP registrations,
  the OpenCode instructions, the commands and the `AGENTS.md` and
  `CLAUDE.md` stubs. It names the main checkout's `.aimem.json`, which
  still governs the worktree, and writes no `.aimem.json` of its own.
  `aimem wire --check` reports the same. `--project`, `--hub` and
  `--groups` are refused in a worktree, and so is a directory below a
  worktree's top.

### Fixed

- **`aimem wire` in a linked worktree refuses an empty governing
  `.aimem.json`.** Run in a worktree, it reported the main checkout's
  `.aimem.json` as healthy when that file was empty or held only
  whitespace. A session cannot read such a file, so the project ran with
  no pin, hub binding or groups. The worktree now gets the same fail
  finding as the main checkout, naming the governing file and how to
  repair it there, and `aimem wire` exits non-zero. The governing file
  is never written from the worktree.

- **A project wired on Windows no longer gives a collaborator without
  aimem a Claude Code hook error.** `aimem wire` wrote the bare
  `aimem session-start` as the Claude Code SessionStart hook on Windows,
  on the belief that Claude Code runs hooks under cmd.exe there. It runs
  them through Git Bash, as it does sh elsewhere, so the bare command
  failed at every session start on a machine without aimem. `aimem wire`
  now writes the guarded form install.sh uses
  (`command -v aimem >/dev/null 2>&1 && aimem session-start || true`) on
  every platform. A hook already in either spelling still counts as
  present and is not rewritten. The Codex hook stays the bare command:
  Codex runs hooks without a shell, so it cannot be guarded, and without
  aimem it shows one non-fatal `hook: SessionStart Failed` line.

- **A retried task write returns its receipt instead of meeting the
  readability check again.** A retry is a write sent again with the same
  idempotency key and content. On a task create, a task update and a
  coordinator's edit of a managed task, the hub ran the readability check
  before it looked the key up. So a retry of a write that had already
  succeeded could be refused, because its text was compared with a task
  that had moved on since, or checked by a filter that had changed in
  between. Such a retry now returns the stored result unchecked. The same
  key with other content is a new write and is checked as before.
  Authorization is unchanged.

- **A flaky process test.** The test that the process import's git runs
  with a minimal environment ran a copy of the test binary as a stub git,
  bounded by the 10 s fetch timeout. Under a full parallel run on Windows,
  starting that fresh executable sometimes took longer, and the test
  failed. It now inspects the environment of the command git() builds,
  without running a child. Behaviour is unchanged.

## [0.10.19] — 2026-10-29

`aimem upgrade` brings an installed client to a release in one command;
the boot one-liner stays the first install. Curation's model CLI and the
process import's git no longer inherit the hub's secrets (audit A-22).
The readiness checklist counts a team's peer credential as a project's
writer. The on-disk schema stays at 25 and the access schema at 9.
Includes PR #328, #329 and #330.

### Upgrade notes

- **Curation's `claude` CLI runs with a minimal environment.** On a hub
  whose curation uses a `kind=claude` provider, the CLI now sees only the
  search path, home, temp dirs, locale, proxies, CA bundles, its own
  credential and configuration variables (`CLAUDE_CODE_OAUTH_TOKEN`,
  `ANTHROPIC_API_KEY`, `ANTHROPIC_AUTH_TOKEN`, `ANTHROPIC_BASE_URL`,
  `CLAUDE_CONFIG_DIR`, `CLAUDE_CODE_GIT_BASH_PATH`), and no `AIMEM_*`
  variable. It runs with `--tools ""` and `--strict-mcp-config`. A CLI
  that authenticated through any other variable stops authenticating; a
  login stored under the service user's home keeps working. After the
  upgrade, run one curation pass (`systemctl --user start
  aimem-curate.service`) and check its log for extracted facts.
- **The process import's git runs with a minimal environment too.** It
  keeps `SSH_AUTH_SOCK` and every `GIT_*` variable, and reads the service
  user's own git configuration, so a private process source reached by
  SSH agent, a configured credential helper or `GIT_ASKPASS` is reached as
  before. A helper that reads its secret from another environment
  variable no longer sees it.
- **Clients upgrade once more with the one-liner, then with `aimem
  upgrade`.** A client on 0.10.18 or older has no `aimem upgrade`; its
  move to 0.10.19 is the 0.10.19 one-liner. Every later release is
  `aimem upgrade`. On a hub's service user the command refuses and names
  `install-hub.sh`, which stays the hub's upgrade path.
- **Clients and hubs can be upgraded in either order.** No route or
  answer changed; the readiness checklist change is computed by the
  client from routes an older hub already serves.
- **The on-disk schema stays at 25 and the access schema at 9.** A hub
  or a client goes back to 0.10.18 by putting its binary back.

### Added

- **`aimem upgrade` brings an installed client to a release in one
  command.** Without flags it takes the newest published release,
  prereleases excluded. `--release vX.Y.Z` names one, and is the only
  way to install an older release. The same release says so and changes
  nothing.
  - The binary is checked against the release's `SHA256SUMS` first. A
    missing sums file, an unlisted binary or a mismatch is refused, and
    the installed client stays as it was.
  - Then the release's own installer runs in its user-level mode:
    `install.sh user`, or `install.ps1 -UserOnly` under the
    `RemoteSigned` policy for that child process only. It keeps the state
    backup, the swap, the hooks, plugin and service refresh, and the
    rollback when the new release does not come up. The command ends by
    printing the version the installed binary reports.
  - It upgrades only the client the installers put in place, as your
    user and with no elevation. A hub keeps `install-hub.sh`. The boot
    one-liner stays the first install. A client older than this release
    upgrades once with the newer release's one-liner.

### Changed

- **A project granted only to a team has its writer.** The readiness
  checklist (`aimem tasks on`, `aimem project show`, `aimem project
  onboard`) no longer reads a project granted only to an enabled team
  profile as missing a token. The team writes with its peer credential,
  not a hub token, so the item reads done and names the team or teams.
  When a user is granted, alone or beside a team, the item still needs
  that user's live token, as before.

### Security

- **Curation's model CLI and the process import's git run without the
  hub's secrets (audit A-22).** A hub folds its env file into its own
  environment, and both children inherited all of it: the admin token
  `AIMEM_HTTP_TOKEN` and the provider keys. The `claude` CLI also ran
  with its default tools, over journal text that any writer or syncing
  peer authored, so a prompt-injected curation run could have read the
  env file and returned the token as a fact.
  - Both children now get a minimal environment: the search path, home,
    temp dirs, locale, proxies, CA bundles and the Windows system
    variables. No `AIMEM_*` variable passes.
  - The CLI also keeps its own credential and configuration
    (`CLAUDE_CODE_OAUTH_TOKEN`, `ANTHROPIC_API_KEY`,
    `ANTHROPIC_AUTH_TOKEN`, `ANTHROPIC_BASE_URL`, `CLAUDE_CONFIG_DIR`,
    `CLAUDE_CODE_GIT_BASH_PATH`).
    It runs with `--tools ""` and `--strict-mcp-config`, so it has no
    built-in tools and no MCP servers, and extraction is a pure
    completion.
  - git also keeps `SSH_AUTH_SOCK` and git's own `GIT_*` settings, so a
    private process source is still reached the way the machine already
    reaches it.

## [0.10.18] — 2026-10-29

`aimem project onboard` does the hub side of a new project in one
command. A refused task credential names itself: its label, scope and
expiry, where it is bound, and the step that replaces it.
`aimem process pin` works for a team member, under the team's grant. The
on-disk schema stays at 25 and the access schema at 9. Includes PR #323,
#325 and #326.

### Upgrade notes

- **A team member's pin read needs the upgraded hub.** In a team
  conversation, `aimem process pin` reads `GET /v1/projects/{p}/process`
  in team mode, which only an upgraded hub serves; an older hub refuses
  it (`team_operation_unsupported`). Upgrade the hub before aicrew's
  coordinator relies on the pin. Outside a team conversation the command
  reads as before.
- **Token labels are recorded against an upgraded hub.** The identity
  answer reports the caller's token label and expiry from this release
  on. `aimem task-token set` and `aimem hub task-token` record them when
  they store a token; against an older hub, `hub task-token` notes that
  the label was not recorded. A credential stored before keeps working,
  and its refusal says the label is unknown. To name it later, store it
  again after the hub upgrade (`aimem hub task-token HUB --token-file
  FILE`, or `aimem task-token set` in the checkout).
- **`aimem task-token show-source` now asks the hub.** It makes one
  identity request (bounded at 5 s) to report the token's `state`; it was
  offline before.
- **Clients and hubs can otherwise be upgraded in either order.**
  `aimem project onboard` composes admin routes an older hub serves.
- **The on-disk schema stays at 25 and the access schema at 9.** A hub
  or a client goes back to 0.10.17 by putting its binary back.

### Added

- **A refused task credential names itself.** When the hub refuses a task
  credential (HTTP 401), the error now says which token it is (label,
  scope and expiry), where it is bound (this checkout's project-local
  override, or the hub's task credential) and the step that replaces it,
  in the MCP task tools, the session-start process context and
  `aimem hub credential`. A token the hub refuses cannot be asked about
  itself, so `aimem task-token set` and `aimem hub task-token` record its
  label, scope and expiry beside the binding when they store it. The
  identity answer (`GET /v1/access/identity`) reports `label` and
  `expires_at` for the caller's own ordinary token. `aimem hub credential`
  also prints the user's name and the token's label and expiry, and
  `aimem task-token show-source` adds the token's label and expiry and a
  live `state`. A credential stored by an older release keeps working; its
  refusal says the label is unknown.
- **`aimem project onboard` does the hub side of a new project in one
  command.** `aimem project onboard PROJECT --user NAME [--process REPO
  TAG] [--output FILE|-]` turns tasks on, selects the process (the one
  named, else the hub's default, else it leaves the step open), grants
  the user the project and, when the user holds no live token that can
  write to it, issues a project-scoped token whose secret goes to
  `--output` as `aimem access token-issue` writes it. It checks every
  input before the first change, never replaces a project's process,
  issues nothing on a second run unless `--new-token`, and ends with
  the readiness checklist. The new-project quickstart's step 2 and the
  scenario card 01 now use it.
- **The readiness checklist counts a project granted to a team
  profile.** The grant line names such a project's enabled team
  profiles (`team NAME`) beside its users and groups.

### Fixed

- **`aimem process pin` works for a team member.** Run in a team
  conversation (`AIMEM_TEAM_SESSION`), it now reads the process
  reference and the stored set under the team's grant, as the member's
  MCP tools do, instead of being refused because the member's user
  holds no project grant of its own. The hub serves
  `GET /v1/projects/{p}/process` in team mode under the team profile's
  grant, without `selected_by`, as it already served the set. The JSON
  and the refusal shape are unchanged, and nothing falls back to the
  checkout's credential.

## [0.10.17] — 2026-10-29

The process reference on the hub is now read under the project grant,
and a selection may not carry a credential in its URL (audit A-4).
`aimem process pin` prints a project's process pin as aicrew's offer
names it. A new project's readiness checklist ends `tasks on` and
`project show` with what is left and the command for each item;
`aimem access list` prints tables, and `aimem access audit` reads the
administration audit. The hub keeps its default process's files, so
`tasks on` applies the default without Git, and `default set` takes an
archive. Pull requests run the fast CI set. The on-disk schema stays at
25 and the access schema at 9. Includes PR #318 to #322.

### Upgrade notes

- **Before upgrading a hub, check that no selection names a URL with a
  credential.** The upgraded hub refuses a selection or default whose
  https URL carries a user name or password, or whose ssh URL carries a
  password, and clients refuse such a stored reference. Re-select it
  with a clean URL and give Git on the hub host its access through a
  credential helper or an ssh agent (docs/ADMIN-MANUAL.md).
- **A token without a grant on a project no longer reads its process
  reference.** After the hub upgrade, `GET /v1/projects/{p}/process`
  answers 403 to a user token with no current grant on the project, and
  `?history=1` is an admin read. A member's checkout reads its process as
  before through its grant; one without a grant gets the denial and a
  message that says what to check.
- **A default set before this release is applied from the repository
  as before.** Its files are not kept on the hub; `aimem process default
  show` says so, and setting the default again keeps them.
- **Clients and hubs can otherwise be upgraded in either order.**
  `aimem process pin` and the `access list` tables read routes an older
  hub already serves. `aimem access audit` needs an upgraded hub (the
  route is new), as does keeping the default's files; an upgraded
  client's `tasks on` against an older hub reads the default's set from
  the repository as before.
- **The on-disk schema stays at 25 and the access schema at 9.** A hub
  or a client goes back to 0.10.16 by putting its binary back.

### Added

- **`aimem process pin` prints the project's current process pin.**
  aicrew's coordinator fills an offer's process pin and instruction
  digest from it. `aimem process pin [-p PROJECT] [--json]` runs with the
  checkout's own credential, which needs the project grant, and prints
  the repository, the full commit, the manifest, the set's digest, and
  `instruction_digest`: `sha256:` and the SHA-256 of the manifest file's
  bytes at that commit. It reads the hub's stored set, checks it against
  the selection's digest, needs no Git, and caches nothing. A project
  with no selection, a selection from before stored sets, a set that
  does not match, or a refused credential is an error.

- **A project's readiness checklist, `access list` as a table, and
  `access audit`.** The first steps on a new project no longer stop at
  `tasks on` without saying what is left.
  - `aimem tasks on -p ID` and `aimem project show -p ID` end with the
    project's readiness checklist: tasks on, the process selected, a user
    or group granted (named), and a live token that can write (label and
    expiry). Each open item carries the command that closes it, with the
    project filled in, and the granted user's name where there is one.
    The output before the checklist is unchanged.
  - `aimem access list` prints tables instead of the hub's JSON: per
    project, who is granted and which live tokens can write to it, then
    the users with their groups and tokens. `--project` and `--user`
    narrow it. Disabled users and revoked or expired tokens appear only
    with `--all`. `--json` prints the document exactly as before, for
    scripts.
  - `aimem access audit [--since TIME|DATE|Nd] [--actor A] [--action X]
    [--limit N] [--json]` reads the administration audit, newest first.
    It is served by a new admin route, `GET /v1/access/audit`, bounded to
    1000 events; the access snapshot still carries the newest 100.
  - `--expires` on `access token-issue` and `token-issue-user` also takes
    a date (`2027-10-01`, midnight UTC) and a number of days from now
    (`+90d`). The issued token shows the resolved time. RFC 3339 keeps
    working.

- **The hub keeps its default process's set, and `default set` takes an
  archive.** `aimem process default set` sends the set's files with the
  default, and the hub keeps them in `process-default-set.json` in its
  state root, so `aimem tasks on` applies the default without Git or the
  forge, still checked against the default's digest. `default set <repo>
  <tag> --from-archive FILE [--sums FILE]` reads nothing over the
  network: the set comes from the archive its `SHA256SUMS` vouches for,
  and the commit from the archive itself. `aimem process export` now
  records the commit in the archive, as `git archive` and a forge's
  source tarball do. `default show` says whether the files are kept, and
  `default clear` removes them.

### Changed

- **CI on a pull request runs the fast set; the slow checks run on
  master.** A PR runs lint, build, the Linux tests and scenarios and the
  installer container, in about two minutes. The Windows and macOS tests,
  the Windows scenarios and the race runs, which made a PR's run about
  six minutes, run on every push to master, nightly, on a manual run, and
  on a release prepare PR (branch `release/v<version>`).
  docs/DEVELOPMENT.md names the split. AGENTS.md gains the PR economy
  rules: one task, one PR, one squash commit; gates by size and surface;
  the architect session merges an ordinary PR and the operator a
  sensitive or release PR; the worker takes the next task right after
  the merge.

### Security

- **The process reference needs a grant on the project, and its URL may
  not carry a credential (audit A-4).** `GET /v1/projects/{p}/process`
  checked only that the project exists, so any user token read the
  repository URL, who selected it and, with `?history=1`, every earlier
  selection and the kept sets. A selection also accepted
  `https://user:token@host/...`, which would have published the token to
  every token holder.
  - The route now applies the set route's rule: a user token with a
    current grant reads the current selection without `selected_by`; a
    token without one gets 403, and an unknown project reads the same.
  - `?history=1` is an admin read. Admin credentials and the hub host's
    socket (the `aimem process` commands) are unchanged.
  - A selection or default whose https URL carries a user name or
    password, or whose ssh URL carries a password, is refused with 400.
    Clients refuse such a stored reference too. Give Git on the hub host
    its access through a credential helper or an ssh agent
    (docs/ADMIN-MANUAL.md).

## [0.10.16] — 2026-10-28

A hub can hold a default process that `aimem tasks on` applies to a
project with none. aicrew can read one task's text through a new peer
operation, `task.read`, with its own credential. `install-hub.sh` writes
`AIMEM_INTROSPECTION_TOKEN_FILE` into the hub's env file. A revoked
project grant now also reaches a process selection without a digest. On
the tasks page, a long epic title no longer squeezes the task title in
the list view. The access schema moves to 9 (one-way); the on-disk
schema stays at 25. Includes PR #284 and #311 to #316.

### Upgrade notes

- **Upgrade the hub before aicrew's sixth credential is issued.**
  `task.read` exists only on an upgraded hub. After the hub upgrade,
  rerun `aimem identity peer provision` with the same flags; it issues
  only the new `aimem-task-read.token` and keeps the other five.
- **Access schema 9 is one-way.** The hub rebuilds its peer credential
  table to accept `task.read` and keeps every credential. A hub on
  schema 9 does not start under 0.10.15 or earlier; to roll back,
  restore the state backup the installer took before the upgrade.
- **`process select` takes a bare commit only with `--commit`.** A
  selection names a tag of the process repository. A script that selects
  by a full 40-character commit fails with a message naming `--commit`
  until the flag is added. The `tasks on` hint now offers processes in
  use by their tags only.
- **Clients and hubs can otherwise be upgraded in either order.** An
  upgraded client's `aimem tasks on` against an older hub finds no
  default process and behaves as before; `aimem process default` itself
  needs an upgraded hub.
- **The on-disk schema stays at 25.** Only the access schema changes, so
  going back to 0.10.15 on a hub that reached access schema 9 needs the
  installer's state backup (see above); a client goes back by putting
  the 0.10.15 binary back.
- **`AIMEM_INTROSPECTION_TOKEN_FILE` is a new optional installer
  setting.** Without it, the install and upgrade are unchanged.

### Added

- **A hub default process that `tasks on` applies.** On the hub host,
  `aimem process default set <repo> <tag> [<manifest>]` resolves the tag
  and checks the set as `process select` does, and stores the default
  in `process-default.json` in the state root. `show` prints it and
  `clear` removes it.
  - `aimem tasks on -p ID` for a project with no process now selects the
    default's commit with its tag, and prints
    `applied the hub's default process: <set> (tag, commit)`.
  - A project with a process keeps it, and `--no-process` skips the
    step. With no default, the output is unchanged.
  - Changing the default never re-selects an existing project, and the
    admin console's tasks switch does not apply it.

- **`install-hub.sh` writes `AIMEM_INTROSPECTION_TOKEN_FILE` into the env
  file.** A hub for an identity peer needs no hand edit after the install:
  pass the setting (an absolute path) to the installer, on a fresh install
  or on an upgrade.
  - A line the env file already holds is kept and never duplicated; a
    different value is reported, not rewritten.
  - An invalid path is refused before anything changes.
  - Unset, the env file is as before.

- **`task.read`: aicrew reads one task's text.** A new peer operation,
  `GET /v1/identity/peers/{service_id}/task-reads/{project}/{task_id}`,
  answers a task's title, objective, acceptance criteria, non-goals,
  state and revision, for aicrewd to freeze on an attempt when it offers
  the task. Nothing else of the task is returned.
  - Its scope is `board.read`'s: the projects granted to the peer's
    enabled team profiles. An ungranted, reserved or unknown project and
    an unknown task all get the same `task_not_found` (404); the audit
    keeps the reason.
  - It needs its own credential (`--operation task.read`). After the
    upgrade, rerun `aimem identity peer provision` with the same flags;
    it issues only `aimem-task-read.token`.

### Changed

- **modernc.org/sqlite v1.60.1 to v1.61.0** (SQLite 3.54.1, libc
  v1.79.0); on-disk schema unchanged.

### Security

- **A revoked project grant now also reaches a process selection without
  a digest (audit A-5, follow-up).** A selection that carries no digest
  comes from an older hub, from before stored sets, or from a pinned
  version accepted before records carried the digest. A checkout that
  presents the hub entry's own credential kept serving such a selection
  as ready from this machine's Git cache after its grant on the project
  was revoked. The set route is not asked for such a selection, because
  an older hub refuses a route it does not know with 403.
  - The hub's identity answer, which every load already reads, is now
    the grant check. Its `task_write` applies the same grant rule as the
    set route. When it is `false`, the selection is `denied`, the cache
    and Git are not read, and the selection is not recorded as last
    observed.
  - When the field is absent (an admin token, or a hub before project
    grants), when it is `true`, or when the hub is unreachable, the load
    behaves as before. A project-local credential was already refused on
    the same field before any read.

### Fixed

- **Tasks page: a long epic title no longer squeezes the task title in the
  list view.** The row's meta never wraps, and it printed the epic's full
  title, so an epic title of about 120 characters left the task title a
  column one or two words wide (or no width at all). The list row's epic
  label is now capped at about 28 characters with an ellipsis, and the full
  title shows on hover. The board cards and rows without an epic are
  unchanged.

## [0.10.15] — 2026-10-28

`install-hub.sh` now installs a hub without systemd (`AIMEM_NO_SERVICE=1`),
for a container or a host with its own supervisor. It can also install a
verified binary from a local directory (`AIMEM_PREBUILT_DIR`). Task and
comment ids may be given by a unique prefix. `aimem task-token set` reads
the project token from `--token-file`. A token passed where a token file
belongs is refused without being repeated. The documented usage scenarios
run as release-gate cards against the real binary. The Windows install
block checks `boot.ps1` against the release's `SHA256SUMS` before it runs
it. No schema change. Includes PR #292 to #309.

### Upgrade notes

- **Hubs and clients can be upgraded in either order.** A short task or
  comment id works only against an upgraded hub: until the hub is
  upgraded, use the full id.
- **No schema change.** The schema stays at 25, so going back is putting
  the 0.10.14 binary back; no state copy is needed for that.
- **The hub installer has two new optional settings.**
  - `AIMEM_PREBUILT_DIR` installs from a directory instead of downloading.
  - `AIMEM_NO_SERVICE=1` installs without systemd and prints the command
    that starts the hub. Its upgrade refuses while that hub answers:
    stop the hub, run the installer, then start the hub again.
  - Without either setting, the install and upgrade are unchanged.
- **A token-shaped value of `--token-file` or `--admin-token-file` is
  refused when it names no file.** A token's shape is an `aimem_user_` or
  `aimem_peer_` credential, or a word of 32 or more token characters. A
  script that names its token file by such a bare word needs a path with
  a directory or an extension, such as `./<name>`.

### Added

- **install-hub.sh installs a hub without systemd (`AIMEM_NO_SERVICE=1`).**
  For a container or a host with its own supervisor, the installer writes
  the binary, the env file, the certificate and the curation script as
  usual, but enables no linger, writes no systemd unit, starts nothing and
  calls neither `systemctl` nor `loginctl`. Its last line is the command
  that starts the hub. An upgrade in this mode refuses while a hub answers
  on the configured address, since it cannot stop or start one. A CI job
  runs the installer this way in a Debian container: install, start with
  the printed command, refusal, upgrade. See ADMIN-MANUAL, "Installing
  without systemd".

- **The new-project quickstart runs end to end as two scenario cards.**
  Card `01-new-project` follows QUICKSTART-NEW-PROJECT, sections 2 and 3,
  with a user task token. On the hub it switches tasks on, imports the
  skills, selects the process by tag, binds the repository, adds the
  user, grants the project and issues the token. On the workstation it
  wires the project, adds the hub, stores the task credential and runs
  the checks of step 3.6. It then creates and lists a task through the
  hub's API with that token, and shows that a second project needs only
  a grant. Card `02-new-project-project-token` takes the project-local
  path of TASK-CREDENTIALS.md: `token-issue --project`, `task-token set
  --token-file`, a task created with that token, and the token refused
  for another project the user is granted. Both are release-gate cards:
  DEVELOPMENT.md's new "Release gate" section makes the green `scenario`
  job a condition for marking a release's prepare pull request ready.
  The card runner gains an `http` step, a request to the hub's API with
  the bearer read from a token file, and workstation commands now run in
  the project's directory. docs/scenarios/README.md documents both, with
  the curl form of an `http` step for a person following a card by hand.
- **`aimem task-token set --token-file FILE` reads the project token
  from a file.** The project-local task credential could only be piped
  in on standard input. It can now come from a file only its owner can
  read, such as the one `aimem access token-issue --output` writes. The
  file is read and refused exactly as `aimem hub task-token --token-file`
  does: a file other accounts can read is refused with the command that
  restricts it, and no error quotes the content. Standard input stays the
  default without the flag, and `--token-file -` is refused because it
  would add nothing. See TASK-CREDENTIALS.md, "Project-local override".
- **The documented usage scenarios run against the real binary.** A
  scenario card in `docs/scenarios` is a usage path written as numbered
  steps, each with its command, the reason for it and the expected output
  lines. A person can follow it by hand, and the new suite in
  `internal/scenario` (build tag `scenario`) runs it. The suite starts the
  built binary as a hub, with its HTTPS listener on loopback and a test
  CA's certificate, and as a separate workstation, each with its own state
  root and home. It runs the card's steps on the side each names and
  fails on the first expected line the output lacks, naming the card
  line. The runner takes each command as an argument list, with no shell.
  The first card checks the fixture itself: both services answer, a skills
  release is imported, a process set is selected by tag from a local Git
  repository standing in for the public URL, and the workstation adds the
  hub and reads its skills over TLS. A new `scenario` CI job runs the
  suite on Linux and Windows. docs/scenarios/README.md is the card
  convention.
- **The hub installer installs from a local directory.**
  `AIMEM_PREBUILT_DIR=<dir> install-hub.sh` installs the binary from a
  directory holding `aimem-linux-<arch>` and `SHA256SUMS` under the
  release's names, instead of downloading it, and checks it against the
  sums exactly as a download is checked: a missing binary, sums file or
  line, or a wrong sum stops the installer before anything is installed.
  The version installed is the binary's own, and the rest of the install
  or upgrade is unchanged. It lets a closed network, or a container hub
  that installs a build that has not been released, use the real
  installer with a verified binary. `AIMEM_PREBUILT` (a file installed
  as given) is unchanged; setting both is refused. See ADMIN-MANUAL,
  "Installing from a local directory".
- **The new-project quickstart has a "Saving tokens" note.** Step 4.5
  of `docs/QUICKSTART-NEW-PROJECT.md` lists the habits that keep an
  agent's token use down, the language rule first: everything an agent
  reads is English by default, because the same content in another
  script costs two to three times the tokens and is read many times per
  session, while the operator's own chat may be in any language. The
  other items point at the sections that explain them: the handoff's
  50-line rule and `aimem handoff compact`, the `session_facts` budget,
  and `aimem process show --full` for a process unit over its budget.
  The Kanban quickstart and the README link to it.

- **Task and comment ids may be given by a unique prefix.** The task
  tools, the reservation tools and the HTTP task routes accept the short
  form people write, the first two groups such as `01a17718-4ca9` (at
  least 13 characters, lowercase as written), wherever they take a task or
  comment id. Before, every tool wanted the full 36-character id and
  answered "task or comment not found" for the short form. The hub
  resolves a prefix across the hub, the scope a full id has; the
  reservation routes resolve it inside the route's project. A comment
  prefix resolves among the task's own comments. The full id replaces the
  prefix before anything reads it, so retries, revision checks,
  coordination proofs and receipts see only full ids, and a retry by
  prefix and a retry by full id are one request. A prefix that starts two
  tasks is refused with 409 and the matching ids in the projects the
  caller may read (a team session is told how many more there are
  elsewhere); a shorter one is refused with 400 and the rule.

### Changed

- **The tasks console refreshes the epics too, and refreshes itself when
  its tab comes back.** The ↻ refresh button reloads the epic list and the
  open epic panel before the list or the board, so a renamed or new epic
  shows without F5. A selected epic that still exists stays selected; one
  that is gone falls back to "all epics" with a note. When the tab becomes
  visible again, or the window regains focus, at least 30 seconds after
  the last load, the list or the board and the epics reload once. A task
  page never reloads by itself, since a form there may be open, and
  nothing runs while the tab is hidden. CI's lint job now runs the
  console's harness, `node scripts/test-epic-details.mjs`.

- **A required skill the hub lacks is reported with the command that
  imports it.** A hub with no skills imported reported a ready project,
  `aimem process show` called a skill another installer had put on the
  machine installed, and `aimem skills install` refused with no fix. Now
  `aimem skills install` names, beside each missing skill, the hub-host
  command that imports it: `aimem skills import --from-archive
  aiskills-<version>.tar.gz` for a skill of the skills release, the
  instance set for any other, with the administrator manual's section.
  `aimem process select` and `aimem project show` warn `the hub lacks
  required skills of the project's process` with the same lines, and
  `aimem project list` marks such a project not ready for work. The
  bootstrap and the session-start notice say where an installed skill
  came from: `installed 1.34.0 from the hub (release)` or `installed,
  not from the hub`. QUICKSTART-NEW-PROJECT step 2 now imports the
  skills before the process selection and binds the project's
  repository.
- **The documented Windows install no longer pipes a download into
  `iex` or bypasses the execution policy.** README, ADMIN-MANUAL,
  INSTALL-CLIENT and both quickstarts now show one PowerShell block. It
  downloads the release's `boot.ps1` asset and `SHA256SUMS`, refuses a
  `boot.ps1` whose hash the release does not list, and runs it as a file
  in a child PowerShell under `RemoteSigned` for that process only. The
  old `irm | iex` chain drew a Windows Defender behavioral warning on an
  upgrade. From cmd or the Run dialog, start `powershell` first: a
  one-line cmd form of the check and the run would be too long to read.
  The knob form sets `AIMEM_USER_ONLY` just before the run and removes it
  in a `finally`. `boot.ps1` itself is unchanged apart from its header
  comment, and `irm | iex` still works. Releases up to 0.10.13 publish
  no `boot.ps1` asset. A scenario test runs every documented block
  against a stub release. It checks that the block runs from the
  caller's directory, keeps the knob out of the window, refuses a
  tampered `boot.ps1`, and needs its `Unblock-File` for a file marked as
  downloaded.

### Fixed

- **A token passed to `--token-file` or `--admin-token-file` is no longer
  repeated in the error.** `hub add`, `hub task-token` and
  `task-token set` take `--token-file`, and `identity`,
  `identity enroll` and `reservation recover` take `--admin-token-file`.
  Both flags take the path of a file that holds the token. When the token
  itself was given instead, the error that the file cannot be read quoted
  it, and so did any log that captured the error. Now, a value that names no file and has a token's shape is
  refused with a fixed message that does not repeat it. A token's shape
  is an `aimem_user_` or `aimem_peer_` credential, or a word of 32 or
  more token characters such as a writer token. A missing path still
  gets the message that names it.

- **`aimem wire` refuses an empty `.aimem.json`.** An empty or
  whitespace-only file (a byte order mark alone counts as empty) was
  taken as an empty config and reported as present, or rewritten with
  the keys the run named, while a session cannot read it and runs with
  no project pin, hub binding or groups. `aimem wire` and
  `aimem wire --check` now report it as a failure, write nothing to it,
  and say to write `{}` into it or remove it. A `{}` file is still
  accepted.
- **A token piped from Windows PowerShell 5.1 is accepted.** Under a
  UTF-8 console, PowerShell 5.1 prepends a byte order mark to what it
  pipes into a native command, and `Out-File` writes one at the start of
  a file, so `$token | aimem task-token set` and the documented
  `Get-Content -Raw FILE | aimem task-token set` refused a valid token.
  `aimem task-token set`, `aimem hub add` and `aimem hub task-token` with
  `--token-file` (a file or `-`), `--admin-token-file` of the identity
  commands, `aimem enroll redeem`'s record on standard input, and the
  hub's introspection credential file now drop one leading UTF-8 byte
  order mark. A second one, or one inside the token, is still refused.
- **The fix a Windows token-file refusal prints runs in PowerShell.** The
  refusal of a token file other accounts can read printed
  `icacls ... /grant:r "%USERNAME%:F"`, which only cmd expands; in
  PowerShell it failed with "No mapping between account names and
  security IDs was done". It now names the account itself, as
  `DOMAIN\user`, so the same line runs in both shells, and icacls's
  `*SID` form when the name cannot be resolved.

### Docs

- **Two commands in the docs corrected.** The admin manual said that a
  process unit over the manifest's budget is read with
  `aimem process show`, which prints only the bootstrap; it now names
  `aimem process show --full`, as the notice does, and `aimem process`
  usage says that `--full` prints the whole unit. The pilot hub runbook's
  `icacls` line used `%USERNAME%`, which only cmd expands; it now gives
  the PowerShell form `${env:USERNAME}`, with the cmd form beside it.

## [0.10.14] — 2026-10-26

The hub now refuses task text that is not readable prose (HTTP 422,
`unreadable_text`), with an optional model second stage that stays off
until the operator sets it. `aimem wire` wires a project from the
installed binary, and the installers use it. A revoked project grant now
reaches a member's cached process set (audit A-5). Provider base URLs
must be public https endpoints, and a provider's stored token no longer
follows a new base URL. A write during a hub upgrade's state backup no
longer fails the upgrade. The release attaches `boot.ps1` and lists it in
`SHA256SUMS`. No schema change. Includes PR #271 to #290.

### Upgrade notes

- **Hubs and clients can be upgraded in either order.** The text check
  and the provider rules are hub-side. The client's conditional read of
  the process set (`If-None-Match`) is answered by 0.10.13 hubs as well.
- **No schema change.** The schema stays at 25, so going back is putting
  the 0.10.13 binary back; no state copy is needed for that.
- **The hub refuses shorthand task text.** From this release a task
  write with compressed shorthand is refused with HTTP 422 and has to be
  rewritten. After the upgrade, `aimem tasks text-check -p
  <project>` lists the stored text the filter would refuse, without
  changing anything. If the filter refuses readable text,
  `AIMEM_TEXT_CHECK=off` in the hub's env file turns the check off until
  a fixed release is installed.
- **A hub with a local or LAN model server needs one setting to change
  it.** A provider save, the model list and the test button now refuse a
  plain `http://` URL and a private, loopback or link-local address.
  Registries already on disk keep working for curation. To re-save such
  a provider or use its model list or test button, set
  `AIMEM_PROVIDER_ALLOW_PRIVATE=1` in the hub's env file and restart.
- **The hub is down for its state backup during the upgrade.** The
  output prints the size of the state and the copy's time, about a
  second for 128 MiB on a local disk. Do not run `aimem` commands as the
  hub's user during the upgrade: a copy that keeps changing is refused
  after three tries, and nothing is changed.
- **A cached process set needs the hub's set route at session start.**
  A member with a cached set now asks the hub once per load. When that
  read fails, the set is last observed instead of ready: the agent still
  reads its rules, and the set does not authorize a task write.
- **New settings, all optional:** `AIMEM_TEXT_CHECK` (the check's off
  switch), `AIMEM_TEXT_CHECK_MODEL` and `AIMEM_TEXT_CHECK_DAILY_CALLS`
  (the second stage, off until a model is set), and
  `AIMEM_PROVIDER_ALLOW_PRIVATE`.
- **The hand-written `.aimem.json` step is gone.** Run `aimem wire` in a
  new project directory instead.

### Added

- **The hub refuses task text that is not readable prose.** A task
  comment, and the title, objective, acceptance criteria, non-goals,
  next action and blocker on task create, update and triage and on a
  team coordinator's edit of a managed task (`team_edit`), are checked
  against the writing rule (docs/WRITING-PERSISTED-TEXT.md). A filter
  cuts out code, paths, ids, hashes, versions and URLs, then flags words
  glued to numbers, text with almost no spaces, and sentences run
  together. A flagged write answers HTTP 422 with code `unreadable_text`,
  the field, the flagged span, the rule's section and a one-sentence fix,
  and the MCP task tools pass the refusal through unchanged. An update,
  triage or team edit checks only the fields it changes, so text stored earlier never
  blocks an unrelated change. An optional second stage asks a small model
  about flagged text only, and it can only relax the filter. It has its
  own model key, `AIMEM_TEXT_CHECK_MODEL`, off until the operator sets
  it, resolved through the provider registry, and its own daily call cap, `AIMEM_TEXT_CHECK_DAILY_CALLS`
  (default 200). Both are set in the console beside the curation and
  embedding models, and `aimem health` shows the stage under
  `text_check`. `aimem tasks text-check -p <project> [--since <date>]`
  reports the stored text the filter would refuse, without changing
  anything. ADMIN-MANUAL section 3e covers the setting, free, local and
  paid model options, and what any external model means for the
  project's data. Saving a provider whose endpoint is outside this
  machine now returns a one-line pointer to that section, shown in the
  console. **Upgrade note:** from this release, an agent that writes
  compressed shorthand into a task comment or field gets a refusal and
  has to rewrite the text; run `aimem tasks text-check` first to see how
  much stored text the filter would flag. If the filter refuses readable
  text, `AIMEM_TEXT_CHECK=off` in the hub's env file turns the whole check
  off until a fixed release is installed. The second stage stays off
  after the upgrade, so no task text goes to a model provider until
  `AIMEM_TEXT_CHECK_MODEL` is set.
- **`aimem hub add --system-roots` drops a recorded pin or CA file.** A
  re-add of the same hub keeps its recorded `--pin` or `--ca-file`, so
  once a real certificate replaced the self-signed one, the only way to
  drop the pin was `aimem hub rm` and a fresh `hub add`. That also lost
  the entry's task credential and could move the default hub. The new
  flag clears the recorded trust, so the entry verifies against the
  system roots, and keeps the task credential and the default mark. It
  is refused together with `--pin`, `--ca-file` or `--insecure`. The hub
  installer's hint, INSTALL-HUB, INSTALL-CLIENT and QUICKSTART now name
  it in place of `hub rm`.
- **`aimem wire` wires a project from the installed binary.**
  `aimem wire [DIR] [--project ID] [--hub NAME] [--groups a,b]` writes
  what the installers' project part wrote:
  - the handoff template;
  - the SessionStart hooks for Claude Code and Codex;
  - the MCP registrations and the OpenCode instructions;
  - the `/join_team`, `/resume_team` and `/aimem-analyze` commands;
  - `AGENTS.md`, `CLAUDE.md` and `.aimem.json`.

  A file with the user's content is kept and a managed file is
  refreshed. The flags set only those keys in `.aimem.json` and keep
  every other key, written as UTF-8 without a BOM. `--check` reports
  what is wired and what is missing without writing, and exits non-zero
  while something is missing. It refuses the home directory, the state
  root and a directory inside a checkout whose `.aimem.json` already
  governs it. `install.sh project` and `install.ps1 -Target` now run it
  for their project part, so there is one implementation. As a result,
  Windows projects also get `/aimem-analyze`, which only `install.sh`
  wrote before. The Claude Code SessionStart hook keeps each
  installer's form: guarded on Linux and macOS, so a collaborator
  without aimem sees no hook error, and the bare `aimem session-start`
  on Windows. Files `aimem wire` writes keep `&`, `<` and `>` as
  themselves rather than JSON escapes. **Upgrade note:** the hand-written
  `.aimem.json` step is gone. On a machine where aimem is installed, run
  `aimem wire` in the new project directory. The one-liner's skip
  message, README, INSTALL-CLIENT, QUICKSTART-NEW-PROJECT (3.1 and 3.5)
  and TEAM-QUICKSTART now say so.

### Changed

- **The README names aimem's four ways of working.** A new section,
  "Four ways to run it", sets them out as steps that each add a layer:
  local only, with a hub, a hub with tasks, and a hub in a team. Each
  row says what you get, what it needs, the command that turns it on
  and the document to read. Curation is shown as optional at every step.
  Each feature section says which step it belongs to, and the
  documentation table is grouped the same way, with the task and team
  guides now listed in it.
- **Stale hold notices removed.** KANBAN-QUICKSTART opened with a
  2026-09-21 notice that onboarding was on hold for v0.6.0; it now states
  what the guide covers and the releases its steps need (hub 0.10.8,
  agent machines 0.6.0), with the 0.10.13 client rule for task
  credentials. TASK-CREDENTIALS' matching
  note now says when the feature arrived. The README's curation note names
  curation and embeddings as separate layers: semantic recall needs an
  embed model, not a curation run.

- **The reference process set lives in the aimem repository.** The
  handbook, checklists and task templates that aimem projects select are
  now at `processes/aimem/` in this repository, copied byte for byte from
  the ai-skills repository at commit 89bf57d2, the set the hubs serve
  today. The default manifest path, `processes/aimem/manifest.json`,
  therefore names this repository's own layout, and
  `aimem process select https://github.com/BlackVS/aimem.git <release tag> -p <project>`
  selects it. KANBAN-QUICKSTART, ADMIN-MANUAL, QUICKSTART-NEW-PROJECT,
  PILOT-HUB-RUNBOOK and the README say that the process repository is
  separate from the hub, and keep `example.com` only for your own
  repository. On a release build, `aimem tasks on` and `aimem project show`
  print this command at the build's own tag when the hub uses no process
  yet. Existing selections are unchanged: a hub serves its stored copy, and
  moving a project to this repository is a re-selection with `--expect`.
- **The documentation's examples are checked against the code.**
  `scripts/check-doc-examples.sh`, a new step in CI's lint job, runs
  `TestDocExamples`. It reads the fenced blocks and inline code of the
  operational documents and refuses an `aimem` command word or flag, a
  `/v1/` route or an MCP tool name that the code does not have: the
  `cmd/aimem` source, `internal/server/openapi.json` and the new
  `mcp.ToolNames()` are its sources. It prints file:line and the nearest
  current name. Designs, proposals, probe reports, the archive, the
  roadmap and other services' routes are skipped, and a line can opt out
  with `<!-- doc-check: skip -->`. DEVELOPMENT.md documents the rule and
  its limits. On master the operational documents had no stale name; the
  one hit, KANBAN-QUICKSTART's sentence that there is no
  `aimem create-project`, now carries the opt-out. DESIGN-structured-docs
  names the records route as it was built,
  `GET /v1/projects/{p}/collections/{c}/records`.
- **The quickstarts' examples run as printed.** A manual pass ran every
  example of the six guides (QUICKSTART, KANBAN-QUICKSTART,
  TEAM-QUICKSTART, QUICKSTART-NEW-PROJECT, INSTALL-CLIENT, INSTALL-HUB)
  in guide order, against the current build on a throwaway hub. The
  forms that did not run are corrected:
  - `aimem timeline` needs `-p` and `-s`, so QUICKSTART, INSTALL-CLIENT
    and the README now list the sessions with `aimem sessions -p` and
    read one with `aimem timeline -p ... -s`;
  - `aimem search` and `aimem recall` take the query with `-q`, and
    the recall on the hub names its project with `-p`;
  - KANBAN-QUICKSTART's table names `--read-only` for the read-only
    token;
  - TEAM-QUICKSTART quotes `show-source`'s JSON as it is printed.
- **Version mentions in the documentation are current, marked or
  archived.** TEAM-QUICKSTART stated v0.7.1 for the hub and v0.7.3 for
  agent machines. It now states the hub 0.10.8 or later (selecting the
  process by tag, importing the skills archive) and agent machines 0.10.7
  or later (installing the required skills from the hub), and the 0.10.13
  rule that a task credential goes only to a hub entry verified over
  https. PILOT-HUB-RUNBOOK's socket sentence states what every supported
  release does. DESIGN-AIFORGE, DESIGN-access-control and
  DESIGN-portable-team-context carry a `**Historical versions.**` line:
  the releases they name are their baseline, not the current minimum. The
  past release checklists TOKEN-MODEL-ROLLOUT and TEAM-ROLLOUT-0.7.3 and
  the review TEAM-MULTIPROJECT-REVIEW move unchanged to `docs/archive/`,
  with a README there and the inbound links updated.
  `scripts/check-doc-versions.sh`, a new step in CI's lint job, refuses an
  unmarked v0.6 to v0.9 mention outside CHANGELOG, ROADMAP and the
  archive; DEVELOPMENT.md documents the rule.
- **The reference handbook takes the two later ai-skills changes.** The
  ai-skills commits b029cd3 and 4be41c1 are ported into
  `processes/aimem/handbook.md`. The external reviewer is the one deployed on
  the project's own forge, and a `review-this:<profile>` variant is used only
  where the site offers one. Where no external reviewer is deployed, the local
  high review is the pre-merge gate, and the external gate is reported as
  absent, never as passed. Watching for the review and checking every gate at
  the head before marking a PR ready are stated as steps. The forge-gates
  skill's `forge_gates.py wait-review` and `gates` are named as an optional
  way to do them, since that skill ships with ai-skills, not with aimem. The
  handbook's opening lines record the port and that choice. The manifest is
  unchanged, and forge-gates is not a required skill.
- **The release publishes boot.ps1, and boot.ps1 no longer bypasses the
  execution policy.** Each release attaches `boot.ps1` and lists it in
  `SHA256SUMS`, so a Windows install can check the script against its
  release before running it as a file; the documented form that does
  this follows once a release carries the asset. boot.ps1 now runs
  `install.ps1` with `-ExecutionPolicy RemoteSigned` instead of `Bypass`.
  The installer it extracts from the release archive carries no Mark of
  the Web, because Windows' `tar` does not copy the mark from the archive
  to the files it extracts, so the install runs as before on a machine
  with the default Restricted policy. A policy set by Group Policy still
  wins over both values.

### Security

- **A revoked project grant now reaches a cached process set (audit A-5).**
  A member that had cached the project's process set kept serving it as
  ready after its grant on the project was revoked, because a cache hit
  returned before any grant-checked call. Each load with a cache hit now
  asks the hub's set route conditionally (`If-None-Match` with the set's
  digest), and the hub checks the grant before it answers. A refusal
  (401 or 403) is `denied`, and the cached set is not used; that is the fix
  for the finding. A 304 serves the cache as ready, as before.
  This changes the offline behaviour. A session start with a cache hit
  now contacts the hub's set route once. When that read fails (it cannot
  reach the hub, the hub no longer keeps the set, or it answers with an
  error), the cached set is last observed instead of ready: the agent
  still reads its rules, and the set does not authorize a task write. A
  hub that is unreachable altogether already gave last observed.

- **A provider's stored token no longer follows a new base URL.** In the
  console's provider registry, saving a provider with a blank token kept
  the stored token even when the base URL changed. The model list and
  the test button then sent that token to the new URL, so an admin
  bearer could collect any provider key. Such a save is now refused
  (HTTP 409, "send the token again"); a save to the same endpoint still
  keeps the stored token.
- **Provider base URLs must be public https endpoints.** A save is
  refused for a plain `http://` URL and for a host that is, or resolves
  to, a loopback, private, link-local or multicast address, or one in
  0.0.0.0/8.
  The model list and the test button also refuse such an address when
  they connect, so a name re-pointed after the save gains nothing. A hub
  that uses a local or LAN model server (Ollama, LM Studio, a LAN
  gateway), or reaches providers through a proxy on a private address,
  sets `AIMEM_PROVIDER_ALLOW_PRIVATE=1` in its environment file and
  restarts. Only the host operator can set this; the admin API cannot.
  Registries already on disk are not changed, and curation keeps using
  them as before; re-saving such a provider, or using its model list or
  test button, needs the setting. The `AIMEM_OPENAI_*` pair in the
  environment is the operator's own and is not restricted.
- **Provider changes are logged with the old URL.** The "admin provider
  set" log line now carries `old_base_url` and whether the token was new,
  replaced, kept or absent. A refused save logs its reason, and no line
  carries a token value.

### Fixed

- **A write during a hub upgrade's state backup no longer fails the
  upgrade.** The installer already stopped the service before copying
  the state root, but another process of the service's user (an `aimem`
  command, a curation run started by hand) could still write it, and
  tar's "file changed as we read it" ended the upgrade with "could not
  copy the state root". install-hub.sh and install.sh now take the copy
  again from scratch, up to three times, and never keep a copy that
  changed while it was read, because a database copied mid-write can be
  torn. After the third try the upgrade stops with tar's message and a
  hint to find the writer with `lsof +D`, starts the service again and
  changes nothing. The upgrade also stops before
  the copy when the service still answers after its stop, and it prints
  the size of the state it copies and how long the copy took, which is
  the main part of the downtime (about a second for 128 MiB on a local
  disk).

- **A successful answer that mentions Cloudflare is no longer read as a
  block.** Curation's completions and the embeddings client classified
  every response with the block-page check, a 200 included, and that
  check matches "cloudflare", "attention required" or "<html" anywhere
  in the body. A completion about a project's Cloudflare proxy was
  therefore penalised as an upstream block and retried until the batch
  failed, and the call spacing widened for every later call. The check
  now reads a response's body only when the status is not 2xx or the
  body is not the expected JSON. A 429, a 5xx, an HTML page where JSON
  belongs and a proxy error carrying a block page are still blocks.
- **A Windows one-liner knob no longer outlives its run.** The documented
  forms set `AIMEM_USER_ONLY=1` in the caller's own window (`$env:` in
  PowerShell, `set` in cmd), so every later one-liner in that window ran
  user-only and wired nothing. ADMIN-MANUAL now sets the knob inside the
  child PowerShell's `-Command`, which scopes it to the run, and says why
  a script block cannot. boot.ps1 itself, run as `irm | iex` in an open
  window, left `AIMEM_TARGET_VERSION` and `AIMEM_PREBUILT` set in that
  window; it now puts both back as they were when it ends, a value the
  user had set included, even when the run fails.

## [0.10.13] — 2026-10-23

Individual credentials now go only to a verified https hub. Every request
that carries one, from the MCP task tools, process context with a
project-local credential, team setup and the task-credential check, uses
one strict client. That client refuses a plain `http://` entry and an
`--insecure` one before any request is sent. This is the breaking change
0.10.12 announced. `aimem hub task-token` now warns when it stores a
credential that will not be sent, and `aimem hub credential` reports such
an entry as `untrusted`. No schema change. Includes PR #268 and #269.

### Upgrade notes

- **Move every hub entry that holds an individual credential to verified
  https before upgrading a client.** Run `aimem hub list` on each client.
  An entry whose URL starts with `http://`, or that shows
  `[insecure: self-signed]`, is refused for task credentials after this
  upgrade. That covers an entry with an `aimem hub task-token`, and one
  that a checkout's project-local credential (`aimem task-token set`) is
  bound to. Re-add it with its pin or CA: `aimem hub add NAME
  https://HOST:PORT TOKEN --pin sha256-BASE64` (the hub installer prints
  the pin) or `--ca-file PATH`. A re-add over the same URL with `--pin`
  or `--ca-file` drops `--insecure` on its own, so no `hub rm` is needed
  here; `hub rm` first is only for dropping a recorded pin or CA, as the
  0.10.12 note on a replaced certificate says. An entry moved from
  `http://` to `https://` is a new URL: run `aimem hub task-token` and
  `aimem task-token set` for it again.
- **Client-side only.** The change is in the client. No hub route,
  hub setting or wire format changes, so hubs and clients can be
  upgraded in either order.
- **No schema change.** The schema stays at 25, so going back is putting
  the 0.10.12 binary back; no state copy is needed for that.
- **One new `--json` value.** `aimem hub credential --json` can now
  report `state: "untrusted"`; a script that matches every state needs
  that case.
- **No setting changes.** No new environment setting.

### Security

- **Individual credentials go only to a verified https hub.** Every
  request that carries an individual credential now uses one strict
  client. It accepts an https URL only, verified against the entry's
  `--ca-file`, its `--pin` or the system roots. It refuses an entry
  configured with `--insecure`, even when a pin is also recorded, and a
  plain `http://` entry, loopback included. It uses no proxy from the
  environment and follows no redirect. The refusal is made before any
  request is sent. For an http or `--insecure` entry it names
  `aimem hub list` and the `hub add` that fixes it; an entry whose
  `--ca-file` or `--pin` cannot be loaded is refused with that error. The
  paths it covers:
  - the MCP task tools (the user-scoped `aimem hub task-token` and a
    checkout's project-local credential alike);
  - process context with a project-local credential;
  - team setup's identity and status reads;
  - the task-credential check behind `aimem task-token set`.

  Team mode, `aimem hub credential` and enrollment already
  worked this way; team mode now shares the same client and wording. One
  path is deliberately left as it was: process context for a checkout
  without a project-local credential reads with the hub's shared
  checkpoint (writer) token, not an individual credential, and keeps the
  entry's own trust, as checkpoint pushes do. This is part 3 of 3 of
  audit finding A-3.
- **`aimem hub task-token` warns when the credential will not be sent.**
  Storing a task credential on an entry the strict client refuses (an
  `http://` URL, `--insecure`, or a `--ca-file` or `--pin` that cannot be
  loaded) still succeeds, but now prints `WARNING: hub NAME: the task
  credential is stored, but aimem will not send it to this entry`,
  followed by the reason and the fix. The check is local: nothing is sent
  to the hub.
- **`aimem hub credential` reports such an entry as `untrusted`.** It
  used to show it as `unreachable`. The new state, also in `--json`, says
  the credential was not sent and how to re-add the entry; `unreachable`
  now means only that the hub did not answer or answered wrongly, and
  `refused` still means the hub rejected the credential. Scripts that
  read `aimem hub credential --json` see one new `state` value.

## [0.10.12] — 2026-10-22

Clients no longer get the hub's admin token by default. The hub installer
stops printing the env token for clients. Instead it prints `aimem token
add <machine>`, which gives each machine its own writer token, and a
`--pin` for its self-signed certificate. `aimem hub add` now warns about
an admin token, a URL that is not https and `--insecure`. A team
conversation's task list carries the board's counts, and a NUL byte in a
search query is refused as an invalid query. No schema change. Includes
PR #263, #264, #265 and #266.

### Upgrade notes

- **Hubs first, then workstations.** A 0.10.11 hub refuses the task-counts
  read in a team conversation, so a newer client's team `list_tasks` page
  comes back without `counts` until the hub is upgraded. Upgrade the hub
  with its one-liner before the clients.
- **No schema change.** The schema stays at 25, so going back is putting
  the 0.10.11 binary back; no state copy is needed for that.
- **The env token belongs on no client.** `AIMEM_HTTP_TOKEN` in the hub's
  env file is the hub's admin credential. A client set up from an older
  installer's output holds it and acts as hub admin. `aimem hub add` on
  0.10.12 says so when it is given that token. To move such a client to
  its own writer token, and then to replace the env token, follow
  ADMIN-MANUAL "Clients that hold the env token".
- **The installer prints `--pin`.** On a hub with its self-signed
  certificate, every run of the hub one-liner, an upgrade included,
  prints the certificate's pin. A client added with
  `--pin sha256-...` verifies the hub instead of skipping verification
  with `--insecure`.
- **A replaced certificate needs `hub rm`, then `hub add`.** A later `hub
  add` keeps a recorded pin, so once a real certificate replaces the
  self-signed one, run `aimem hub rm <name>` on each pinned client, then
  `hub add` without `--pin`, and `aimem hub task-token` again if the entry
  had a task credential.
- **The next release refuses what this one warns about.** In the release
  after 0.10.12, the individual-credential paths (the MCP task tools,
  process context, team setup and the task-credential check) will refuse
  an entry that is not https or that skips verification with
  `--insecure`. `aimem hub list` shows each entry's URL and its
  `[insecure: self-signed]`, `ca-file:` or `pin:` trust; move every
  entry to https with `--pin` or `--ca-file` before that release.
- **No setting changes.** No new environment setting, and no route
  changes beyond the team-mode counts read.

### Added

- **Task counts in a team conversation.** `GET /v1/projects/{p}/tasks/counts`
  is now a team-mode route: a verified team session reads it under the
  linked team access profile's live grant, with the same refusals as the
  task list. A team conversation's first `list_tasks` page now carries
  `counts`, as an ordinary one's has since 0.10.11. Upgrade the hub
  first: an older hub refuses the counts read in team mode, the page then
  comes back without `counts`, and the next tool verifies the context
  again.

### Security

- **The hub installer no longer hands clients its admin token.** A fresh
  `install-hub.sh` printed the env token (`AIMEM_HTTP_TOKEN`, an implicit
  admin) as the credential to configure clients with, and added
  `--insecure` for its self-signed certificate. It now prints two steps
  instead: `aimem token add <machine>` on the hub, which gives that
  machine its own writer token, then `aimem hub add` with that token. For
  a self-signed certificate it adds `--pin sha256-...`, the certificate's
  key pin, computed on every run, so the connection is verified.
  `--insecure` is mentioned only as a warned last resort. The env token
  is never printed, on a fresh install or a re-run. A hub with no TLS
  gets a warning that bearer tokens cross the network in clear.
  INSTALL-HUB, INSTALL-CLIENT, QUICKSTART and ADMIN-MANUAL say the env
  token belongs on no client, and ADMIN-MANUAL has the steps for moving a
  client that holds it to its own writer token. This is part 1 of 3 of
  audit finding A-3.
- **`aimem hub add` warns about a risky hub entry.** After storing the
  entry, it asks the hub once who the token is (`GET
  /v1/access/identity`, through the entry's own trust, following no
  redirect). It warns when the token authenticates as role admin. When
  the token is the hub's env token, the warning says so and names
  `aimem token add <machine>` as the way to give the machine its own
  writer token. It also warns when the URL is not https, and when
  `--insecure` is given. A hub that cannot be reached, refuses the
  token or answers something else gets a warning that the role could
  not be checked. These are warnings only: the entry is stored as
  before, and `hub add` still succeeds. This is part 2 of 3 of audit
  finding A-3.

### Fixed

- **A NUL byte in a search query is refused as an invalid query.** A
  journal search or memory recall whose terms held a NUL reached SQLite,
  which ends a string there, and the 400 carried SQLite's own "SQL logic
  error: unterminated string". The journal search, memory recall and task
  search now run one shared check before the query reaches SQLite and
  answer 400 "invalid query: search terms must not contain NUL". Queries
  without a NUL are unchanged.

## [0.10.11] — 2026-10-21

Tasks are easier to find and to read at a glance. The `/tasks` list sorts
newest first and refreshes in place, a task can be found by words in its
content or its comments, and the state chips show how many tasks are in
each state. Agents get the same over MCP: `search_tasks`, the newest
comments first, what changed since a time, their own tasks with
`mine: true`, and the board's counts on the first page of `list_tasks`.
A refused reservation request now says which input was wrong. Schema 25
adds the task search index. Includes PR #254, #255, #256, #257, #258,
#259, #260 and #261.

### Upgrade notes

- **Hubs first, then workstations.** The new task arguments are read by
  the hub: a 0.10.10 hub ignores `q`, `order` and `updated_since` on the
  task list, so a newer client's `search_tasks` or `updated_since` against
  it gets an unfiltered list rather than an error. Upgrade the hub with
  its one-liner before the clients.
- **Schema 25, and the way back.** The first 0.10.11 open of a project
  store adds the task search index and fills it from the existing tasks
  and comments, once. An older binary refuses the newer store ("database
  schema v25 is newer than this binary"), so the way back is the state
  copy the hub one-liner makes before it swaps the binary,
  `<state root>.backup-<UTC time>`, whose path it prints. If the new
  release does not come up healthy, the one-liner puts the previous binary
  and that copy back itself. To go back later, stop the hub, put the
  0.10.10 binary back and replace the state root with the copy; writes
  made since the upgrade are not in it. The client one-liners make no
  such copy of a workstation's state.
- **No setting changes.** No new environment setting, and every route
  and tool keeps its previous defaults: the list's order, the comments'
  order, and every refusal code.

### Added

- **The task list sorts newest first, and refreshes.** The `/tasks` list
  was in creation order, 50 at a time, so on a large project a task
  created a minute ago sat on the last page (on a 305-task project, at
  positions 301 to 305), and a list left open never showed it. The list
  now sorts by update time (newest first, the default), title, state or
  creation, a choice kept per browser. The board shows the newest tasks
  first in each column, so past its 500-card cap it is the oldest that are
  left out. A **refresh** control reloads the list or the board without a
  page load, and the view shows when it was last loaded.
- **`order` on the task list route.** `GET /v1/projects/{p}/tasks` takes
  `order`: `id` (the default, unchanged), `updated_desc`, `updated_asc`,
  `title` (case-insensitive) or `state` (lifecycle order, newest updated
  first within a state). Every order breaks ties by id and pages exactly
  with `after`. Under `id` the cursor is still the last task id; under the
  others it is an opaque token that only its own order accepts. The MCP
  `list_tasks` tool is unchanged.
- **Task search.** A task can be found by words: the `/tasks` list has a
  search field, `GET /v1/projects/{p}/tasks` takes `q`, and agents get a
  `search_tasks` MCP tool (also in team mode, as a read). Every term must
  appear, literally and case-insensitively, in the task's title,
  objective, acceptance criteria or non-goals, or in one of its comments.
  Matches come best first, and each row says whether the best hit was in
  the task or in a comment and shows it in context. The state, assignee,
  epic and archived filters still apply; a search takes no `order` (the
  console's sort is off while one is active, and refresh still works).
  Schema 25 adds the search index, kept in step by triggers on every task
  and comment write; the upgrade indexes the existing tasks and comments
  once, when a project is first opened, and `aimem fts-rebuild` rebuilds
  it with the other indexes.
- **Task comments, newest first.** Reading the latest comment of a long
  discussion meant paging to its end. `GET /v1/tasks/{id}/comments` takes
  `order=desc` (the default `asc` is unchanged): the first page starts at
  the newest comment and `after` continues toward older ones. The MCP
  `list_task_comments` tool takes `last` (1 to 100): the N newest
  comments, newest first, with a cursor for the ones before them.
- **What changed, and my tasks, in one call.** `GET /v1/projects/{p}/tasks`
  takes `updated_since` (an RFC 3339 time: only the tasks updated at or
  after it), with any order or a search. The MCP `list_tasks` tool takes
  `updated_since`, the list's `order` (the default stays creation order)
  and `mine: true`, the tasks assigned to the caller's own user identity
  (not its groups; refused with `assignee`, and for a token without a user
  identity). The hub's `/mcp` endpoint now lets task tools read the
  caller's own identity, which `mine` needs.
- **A board's shape in one call.** `GET /v1/projects/{p}/tasks/counts`
  returns the active tasks per state (every state, zero included), the
  archived ones and the total, under the list's `assignee` and `epic`
  filters. The first page of the MCP `list_tasks` tool (no `after`)
  carries the same `counts`, so an agent sees how many tasks are in each
  state without listing them all. The `/tasks` list shows the numbers on
  its state chips.

### Fixed

- **`aimem process show` on the hub host.** Run as the service user in a
  directory with no hub binding, right after `aimem process select`, it
  printed an empty line and exited 0. In a directory with no hub binding,
  on a machine with no hub configured, it now reads the project's
  selection and stored set from this host's service, as `list` and
  `select` do, and prints the unit a session receives. Whatever `show`
  cannot print is an error that names why, never an empty success.
- **A refused reservation request says what was wrong.** A reservation
  write the hub refused as `invalid_request` answered only "The request is
  not a valid reservation request.", and the reason (such as a commit
  reference that is a bare hash rather than a URL) was in the hub log,
  where an agent cannot read it. `invalid_request` and
  `unsupported_version` now carry a `detail` field naming the input that
  failed, and the MCP reservation tools pass it through. Conflict refusals
  are unchanged: their detail may describe another holder and stays in the
  log.

### Docs

- **The Windows one-liner in both forms.** The docs show the direct
  `irm .../boot.ps1 | iex` for a PowerShell window that is already open,
  and the `powershell -NoProfile -ExecutionPolicy Bypass -Command` wrapper
  for cmd (or the Run dialog, for an upgrade). On one host the wrapper
  typed in an open window was refused (`Program 'powershell.exe' failed
  to run: Access is denied`) while the direct form ran.

## [0.10.10] — 2026-10-20

A hub host without `git` now selects a process by its release tag, and
reads a private process repository with a forge token from the hub
user's env file: one token for every host (`AIMEM_PROCESS_FORGE_TOKEN`),
or one per host (`AIMEM_PROCESS_FORGE_TOKENS`) when the hub's projects
use more than one forge. No schema or API change. Includes PR #249, #250, #251 and
#252.

### Upgrade notes

- **Workstations: the client one-liner is optional.** The new settings
  are read by `aimem process select` and `aimem process refresh` on the
  hub host; nothing changes on a workstation.
- **Hub hosts: a token only for a private repository.** A hub whose
  process repositories are public needs no setting. For a private
  repository on a hub host without `git` (or where Git cannot read it),
  put `AIMEM_PROCESS_FORGE_TOKEN`, or `AIMEM_PROCESS_FORGE_TOKENS` with
  one `host=token` entry per forge, in the hub user's
  `~/.config/aimem/env` before the hub one-liner's refresh (ADMIN-MANUAL
  names both). A malformed entry fails the forge read with its position
  only. Selecting by tag no longer needs `git`.

### Added

- **A forge token for process repositories, and tags without Git.** On a
  hub host without `git` (or where Git cannot read the repository),
  `aimem process select` and `aimem process refresh` now read a private
  repository's commit tarball with `AIMEM_PROCESS_FORGE_TOKEN` from the
  hub user's `~/.config/aimem/env`, and `select <repo> <tag>` resolves the
  tag through the forge's ref advertisement
  (`<repository>/info/refs?service=git-upload-pack`) to the commit `git
  ls-remote` gives. The token is sent as `Authorization: token <token>`
  to the repository's own host only, dropped on a redirect to another
  host, and never printed or stored.
- **A forge token per host.** A hub whose projects use more than one
  forge gives each host its own token in `AIMEM_PROCESS_FORGE_TOKENS`
  (`host=token` entries separated by commas, matched without
  case and with the port, `:443` implied), so each forge receives only
  its own. `AIMEM_PROCESS_FORGE_TOKEN` stays the token for any other
  host.

### Fixed

- **A flaky enrollment test.** The first-run expiry test issued an
  enrollment that expired three seconds later by the wall clock, so on a
  loaded runner the hub could refuse it as already in the past. The
  client now reads a first run's expiry through a clock the test
  advances, and the test uses the default expiry. Behaviour is
  unchanged.

### Docs

- **Agent instructions hold in every mode.** The repository's
  `AGENTS.md` and `CLAUDE.md` now hold both in an operator's checkout and
  in an agent team member's worktree: where a workflow rule differs by
  mode, the agent home's `START.md` and the project's process set
  decide. Every rule about the code is unchanged.

## [0.10.9] — 2026-10-19

The refresh that the hub one-liner runs after an upgrade now stores the
process sets of a public repository on a hub host without `git`, with no
manual step. `aimem process select`, `refresh` and `export` read the
forge's commit tarball over https when Git is absent or cannot read the
commit, and the hub one-liner warns at its start when `git` is missing. No schema or API change. Includes PR #247.

### Upgrade notes

- **Workstations: the client one-liner is optional.** The change is in
  the admin commands on the hub host; on a workstation it only lets
  `aimem process export` read a public repository without `git`.
- **Hub hosts: `git`, or https to the forge.** The hub service needs
  neither, but `aimem process select` and `aimem process refresh` (which
  the hub one-liner runs after an upgrade) read a process set on the hub
  host. With `git` they use it; without it they now read the forge's
  commit tarball over https, so a hub host without `git` refreshes the
  sets of a public repository on its own. A private or ssh-only
  repository without `git` still needs the archive import, and selecting
  by tag needs `git`. The hub one-liner warns at its start when `git` is
  missing.

### Changed

- **Process sets are read from the forge's tarball when Git cannot read
  them.** `aimem process select`, `refresh` and `export` try Git first
  when the host has it, then fetch `<repository>/archive/<commit>.tar.gz`
  over https (the GitHub and Gitea form; ssh and scp-like repositories
  have none). The tarball must record the selected commit in its pax
  header, as `git archive` writes it on both forges, and must hold the
  manifest; its files are read as an imported archive's are, so the set
  and its digest are those Git gives. The report says whether a set came
  from Git, the forge tarball or an archive, and a set read from neither
  is reported with both reasons and the export command.

## [0.10.8] — 2026-10-19

People select a project's process by its release tag, and upgrading a
hub stores the process sets of older selections without a manual step.
`aimem process select <repo> <tag>` resolves the tag on the hub host and
pins the commit it points at; the manifest path has a default. The hub
one-liner now runs `aimem process refresh`, which replaces the manual
re-select step of the 0.10.7 notes. The next step that `aimem tasks on` prints
shows the tag form. No schema or API change. Includes PR #242, #243,
#244 and #245.

### Upgrade notes

- **Hubs: the process sets are stored on upgrade.** The hub one-liner
  now runs `aimem process refresh` after the upgraded hub answers its
  health check. For each selection made before 0.10.7, it stores the set
  from the recorded repository, commit, manifest and ref, and prints a
  line per project. This replaces the manual re-select step of the 0.10.7
  notes. On a hub upgraded by hand, run `aimem process refresh` as the
  service user on the hub host. A project whose set the host cannot read
  from Git is reported with the `aimem process export` command to run on
  a machine that has access, and `aimem process refresh -p <project>
  --from-archive FILE` then imports the archive. The refresh never fails
  the upgrade.
- **Workstations: the client one-liner is optional.** It brings the tag
  into the session's `Process set:` line and the tag form into a
  member's not-ready message. Nothing else changes on a workstation.

### Added

- **A process is selected by its tag.** `aimem process select <repo>
  <tag> -p <project>` takes a tag, or a branch, where the commit went.
  The command on the hub host resolves it with `git ls-remote` (an
  annotated tag to the commit it points at), and the selection stores
  both: the tag for people, the commit as the pin, so a session still
  sees exactly the reviewed commit. The manifest path defaults to
  `processes/aimem/manifest.json`. `--expect` takes the current
  selection's tag or commit, and re-selecting the commit and manifest already
  selected needs no `--expect`. A full commit, with `--ref` as the fetch
  hint, works as before. The session's `Process set:` line names the tag
  beside the commit. No schema or API change: the selection's existing
  `ref` field holds the tag. The next step that `aimem tasks on`,
  `aimem project show` and the admin API print for a project with no
  process, and a member's not-ready message, now show the tag form. A
  process the hub already uses is still offered by its exact commit, with
  the tag it was selected by as `--ref`, so the new project follows the
  same version as the others.
- **`aimem process refresh` and `aimem process list`.** Both run on the
  hub host. `list` prints every project with a selection: its commit, its
  ref, its manifest, and whether its set is stored. `refresh` stores the
  set of every selection that has none, from Git at the recorded commit or
  from a verified archive (`-p` with `--from-archive`; the archive's file
  name must carry the commit, as `aimem process export` names it). It uses the compare-and-swap of a re-select
  and leaves a selection that has its set unchanged. It reports each
  project as refreshed, already stored, or needing an archive, and a
  project it cannot refresh does not fail the run. The export and refresh
  commands it prints for a set it cannot read quote each value for a POSIX
  shell where needed, so a manifest path holding `$`, `;` or a quote is
  pasted as it is.

## [0.10.7] — 2026-10-19

A security release. It addresses three findings of an independent security
review of aimem, done with Claude Mythos 5.1 (see Security below), and
ships the hub-served process and skills sets. Once the admin re-selects
a project's process on the upgraded hub (see Upgrade notes), its members
no longer need Git or access to the process repository: the hub stores
the selected process files and the imported skills, and `aimem skills install` installs the
skills a project requires from the hub. `aimem tasks on` names the
missing process with the values to run. No schema change. Includes PR
#235, #236, #237, #238, #239 and #240.

### Upgrade notes

- **Upgrade the hubs and the workstations.** The A-1 fix is in the admin
  console and the hub's own checks, so it takes effect when the hub host
  runs this release (the hub one-liner). The A-2 fix and the A-10 tool
  descriptions are in the client (`aimem mcp` and the `aimem` commands on
  a workstation), so they take effect with the client one-liner and a
  restart of the agent client.

- **Re-select each project's process on each hub after the hub host runs
  this release.** A selection recorded before it carries no set: the
  upgraded hub answers 404 on `GET /v1/projects/{p}/process/set` for it,
  members on the new client keep fetching that commit from Git with their
  own access as before, and a member without Git access is not ready for
  that project. The admin re-selects on the hub host with the current
  commit as `--expect` (`aimem process select <repo> <commit> <manifest>
  --ref <branch> --expect <commit> -p <project>`); that reads the files
  from Git on the hub host, or from an archive with `--from-archive`, and
  stores them with the selection. Once per project on each hub. No schema
  change: the sets live in the project's meta table.
- **The skills store is hub state.** `root/skills/` under the hub's state
  root (`index.json` and `sets/<digest>/`) holds the imported skills sets;
  a backup or a migration of the state root carries it. `aimem health`
  reports it under `skills`: `none` before any import, `ok` with the
  versions per source, or `fault` with the error when the index exists
  and cannot be read.

### Added

- **The hub serves the skills; a member installs them from the hub, never
  from a URL.** `aimem skills import --from-archive FILE [--sums FILE]
  [--source release|instance] [--version V]` on the hub host verifies a
  skills release archive (`skills/<name>/…` under one leading directory,
  with its `VERSION` file) or the instance's own skills against the
  `SHA256SUMS` beside it and stores the set on the hub with its digest,
  as the public `release` set or the `instance` set; the hub keeps the
  last five imports per source and never half-stores a set that does not
  validate (each skill a directory with `SKILL.md`, 1 MiB per file, 4 MiB
  per set). `aimem skills export` writes the archive pair back. Two routes
  on the ordinary surface under the process set's grant rule:
  `GET /v1/projects/{p}/skills` (the imports per source and the effective
  skills, an instance skill overriding a release skill of the same name,
  each with its version and source) and `GET /v1/projects/{p}/skills/set`
  (`?source=` the current import, `?digest=` a kept one; ETag by digest).
  `aimem skills install [--user] [--tool …] [--all]` in a checkout
  installs the skills the project's process requires, at the pinned
  versions (a kept earlier import serves a pin the current one no longer
  matches), into the skills directories of the agent clients found on the
  machine, the same the aiskills installers use, replacing a skill
  directory whole and recording each skill's version and source in the
  directory's `.ai-skills.json`; it reads nothing but the hub and works
  from its cache offline. `aimem skills list` prints the effective set
  with each skill's source and what this machine has of it; `--hub` prints
  the hub host's own index. The admin's import routes (`GET /v1/skills`,
  `GET|PUT /v1/skills/{source}`) are outside the ordinary surface: the API
  lists and reads, never imports.
  (docs/DESIGN-portable-team-context.md, increment 1e.)
- **The process manifest pins each required skill, version 2.** A
  version 2 manifest names each skill as `{"name", "version", "source"}`
  (source `release` or `instance`); a version 1 manifest with plain names
  is still accepted (any version present on the hub). An aimem from before
  this release refuses a version 2 manifest outright (its decoder rejects
  the skill objects, before it looks at the version), so it never misreads
  one; the process owner moves to version 2 once every member runs this
  release.
- **The hub serves the process files; a member needs no Git and no access
  to the process repository.** `aimem process select` on the hub host now
  reads the set at the selected commit (the manifest and every file it
  names) from Git, or with `--from-archive FILE` from a tar.gz verified
  against the `SHA256SUMS` beside it, and stores it on the hub with the
  selection, in the same compare-and-swap; `aimem process export` writes
  that archive pair on a machine with access, for a hub host without it.
  The hub keeps the sets of the last five selections, so an earlier one is
  re-selected without an import, and never runs Git itself. A new route on
  the ordinary surface, `GET /v1/projects/{p}/process/set`, serves the
  current selection's set, or a kept earlier one by commit and manifest,
  to a token or team session with a current grant on the project (the
  project repository's read rule); the member verifies the files against
  the selection's digest before caching them by it; a selection without a
  digest (an older hub's, or one made before the upgrade) is fetched from
  Git as before without asking the route. The selection records `digest`
  and `name`.
  (docs/DESIGN-portable-team-context.md, increment 1d, now the default
  path.)

### Changed

- **The required skills line names the version, the source and the
  command.** The session bootstrap, `process_context`, `aimem process
  show` and the `team_setup`/`team_continue` process check print each
  required skill as `oh-code-review 1.33.13 (release; installed)`, with
  `installed 1.33.12, run \`aimem skills install\`` for another version
  and `NOT FOUND, run \`aimem skills install\`` for a missing one (a
  version 1 manifest's skills keep the name-only form with the same
  command); the installed version comes from the installers' record
  beside the skill, `version unknown` without one. No text names a URL.
  `aimem teams setup`'s skills list gives the same command as the fix.
- **The session bootstrap names the process set, not the repository
  URL.** `Process set: <name> @ <commit> (manifest <path>)`, in the
  session-start hook, `process_context`, `team_setup` and `team_continue`
  and `aimem process show`; the name is the manifest's directory, else the
  repository's name. `aimem process show --full` prints the URL after the
  unit, for the admin. The availability notices name the set the same way,
  and Git's own messages are redacted of the repository URL and host
  before they reach one; a hub that refuses the set read is reported as
  denied and Git is not tried in its place. `PUT /v1/projects/{p}/process` refuses a selection
  that carries neither `files` nor the `digest` of a kept set, so an older
  `aimem process select` against a new hub is refused rather than storing
  a selection no member can read from the hub.
- **Turning tasks on names the missing process with values you can run.**
  A project with tasks on and no process selected is not ready for work:
  no member can take a task, and the first agent session there fails at
  its start with `project_process: not_selected`. `aimem tasks on`, and
  the admin API's answer to it, now say that at once and print the
  selection command with the values of the processes this hub already
  uses for other projects, most used first, quoted for a POSIX shell
  where a value needs it. When the hub uses none, the
  command comes with an example of each of its three values: the process
  repository's git URL, the full 40-hex commit and the manifest's path in
  that repository. Nothing is selected by turning tasks on. The admin API
  adds `ready_for_work`, `not_ready`, `processes` and `next_step` to the
  answer, and a new admin route, `GET /v1/processes`, lists the
  selections in use. The console's toggle says the project is not ready.
  `aimem project show` prints the same, and `aimem project list` now
  prints each project's tasks and process state and marks such a project
  as not ready, with the command; `aimem projects` still prints the raw
  id list.

### Security

An independent security review of the whole product was done on
2026-10-18 with Claude Mythos 5.1, with Defense Access under
Anthropic's Cyber Verification Program, at commit `2cb868e` (the
hub-served skills set, #237, landed after it and was not part of that
review). This release addresses three of its
findings, one line each:

- A-1: the admin console could run script from stored values (cross-site
  scripting); fixed.
- A-2: bound documents and other checkout files could be read or written
  through a link that leaves the checkout; fixed.
- A-10: the MCP task-read tools understated the scope of a task read;
  the hub-wide read is now stated honestly, with no behaviour change.

Findings fixed in later releases are listed with those releases. The
fixes in detail:

- **A-1: the admin console no longer places stored values inside inline
  event handlers.** HTML escaping cannot protect a value inside an
  inline handler's script, because the browser decodes the attribute
  before it runs it. Rendered controls now name an allowlisted handler
  and carry their arguments as JSON data attributes, and one delegated
  listener per event type dispatches them. The escape helper of every
  hub page encodes the apostrophe as well. On the hub, imported and
  synced memory ids must be 1 to 64 letters, digits, `-` or `_`, tags
  and sources drop control and markup characters, and chapter names
  with them are refused from the console and from group-config sync.
  A test fails on any new data-bearing inline handler in the console.
- **A-2: files in a checkout are never read or written through a link.**
  Bound shared documents (the checkpoint publisher and pull,
  `update_doc`, and the `aimem docs` commands), collection renders to a
  bound path, `aimem handoff compact`, the client files a setup repair
  writes, and project-level `aimem skills install` now refuse a path
  when any component below the checkout root is a symbolic link or
  junction, the file itself included. A link that points inside the
  checkout is refused too, and so is a path into the checkout spelled
  with a `..` element, which the system could resolve through a link. The checkout root itself may be a link, and
  user-level directories are written as before. On Windows, a reparse
  point that does not redirect, such as a cloud-sync placeholder, is not
  treated as a link. Writes go to a temporary file with an unpredictable
  name, which is then renamed into place. A second escape is closed too:
  a bare `..` in `.aimem.json`, as a docs binding or a collection render
  path, named the checkout's parent directory and is now dropped.
- **A-10: the hub-wide task read is stated where agents and operators
  read it.** An ordinary token reads the tasks, comments, history and
  epics of every project on the hub. A project-scoped token and a missing
  grant limit writes only. The MCP task and epic read tools said only that
  the project argument defaults to the current project, which reads as a
  limit. Their descriptions now state the hub-wide read and its team-mode
  exception. The identity route's API description explains `task_read`,
  the new-project quickstart warns that a task is visible to every user of
  the hub, and the access-control design marks this as the current
  contract until task reads come under the project grant. No behaviour
  changes.

## [0.10.6] — 2026-10-16

A new project set up by the quickstart now ends at a board its agent
works from. Before, a project could have tasks on and no process
selected; every session then started with the notice that no process
reference is selected, and the agent took that as "not ready" and never
used the board. The quickstart now selects and verifies the process and
walks through the first day on the board, and `aimem tasks on` and
`aimem project show` report tasks on with no process as an unfinished
setup, with the next step. The OpenCode plugin's context knobs in
`.aimem.json` now apply to a session started in a subdirectory or a
linked worktree, as the project id already did. No schema change and no
hub change. Includes PR #231, #232 and #233.

### Upgrade notes

- **No schema change and no hub change.** Hubs may stay on 0.10.5: the
  new `tasks on` and `project show` output reads routes a 0.10.5 hub
  already serves.
- **Hub hosts where projects are set up: a 0.10.6 `aimem` command for
  the new next step and warning.** `aimem tasks on` and `aimem project
  show` run on the hub host, so the next step and the `tasks on, process
  not selected` warning appear once that host's `aimem` command is
  0.10.6. An older command keeps working without them.
- **OpenCode workstations: the client one-liner, then restart OpenCode.**
  The installer copies the plugin, and the plugin reads its knobs when
  it loads, so a project's `ctx_limit`, `ctx_warn_fraction` and
  `auto_compact` apply in a subdirectory or a worktree only after the
  0.10.6 client one-liner and a restart of OpenCode.

### Changed

- **Tasks on with no process selected is reported as an unfinished
  setup.** Such a project's sessions start with the notice that no
  process reference is selected, and an agent can take that as "the
  board is not ready" and leave it alone. `aimem tasks on` now checks
  the project's process selection and, when there is none, prints the
  next step with the shape of `aimem process select`. `aimem project
  show` prints whether tasks are on, and for tasks on with no process
  it adds `warning:    tasks on, process not selected` and the same next
  step. A project whose tasks are off, one that only journals, gets
  neither.

### Fixed

- **OpenCode: the context knobs of `.aimem.json` apply in a
  subdirectory or a linked worktree.** The plugin read `ctx_limit`,
  `ctx_warn_fraction` and `auto_compact` from `.aimem.json` in the
  directory OpenCode was launched in only, so such a session got the
  host defaults instead of the project's overrides. It now finds the
  governing `.aimem.json` the way the project id is found: the nearest
  one up to the checkout's top, then a linked worktree's main
  checkout. Both OpenCode generations.

- **The new-project quickstart ends at a board the agent works from,
  not at "tasks on".** A project set up by the quickstart had tasks on
  and no process selected, so every session started with the notice
  that no process reference is selected, and the agent took that as
  "not ready" and never used the board. Step 2 now selects the process
  (the aiskills set at `processes/aimem/manifest.json`, at a full
  commit id), and step 3.6 verifies it with `aimem process show`. A new
  step 4 adds the line that makes the board authoritative in the
  project's `AGENTS.md`, the first epic and tasks from the process's
  task template, where a person's decisions go, and how to check that
  a new session sees all of it. The command check in
  `cmd/aimem/quickstart_doc_test.go` now covers `aimem process`.

## [0.10.5] — 2026-10-15

A session started in a linked git worktree or in a subdirectory of a
checkout now journals under the project its `.aimem.json` pins, on the
hub that file binds. Before, `.aimem.json` was read only in the directory
the hook or command ran in, so such sessions silently journaled under a
derived twin id on the machine's default hub while the pinned project's
journal, handoff and recall went stale. The hooks, `aimem project-id`,
`session-start`, the MCP server and the OpenCode submit path now resolve
the governing file the same way, without a git binary. The new-project
quickstart covers a setup resumed after a pause, the two "aimem" Login
Items on macOS and an optional step that installs the agent skills. No
schema change and no hub change. Includes PR #228 and #229.

### Upgrade notes

- **No schema change and no hub change.** Hubs may stay on 0.10.4.
- **Workstations: the client one-liner, then restart the agent
  sessions.** The identity fix lives in the client binary, the hooks and
  the submit path. Every workstation whose sessions run from a linked
  worktree or a subdirectory needs the 0.10.5 client one-liner, then a
  restart of its agent sessions, so the hooks and the MCP server load the
  new binary.
- **Events already journaled under a twin id stay there.** They are not
  migrated to the pinned project.
- **A worktree that inherits a local task credential requirement
  refuses.** When the main checkout's `.aimem.json` requires a local task
  credential, task tools in a worktree that inherits that file refuse
  until the worktree gets its own `.aimem.json`, as the entry below
  describes.

### Fixed

- **A session in a git worktree or a subdirectory journals under the
  pinned project.** `.aimem.json` was read only in the directory a hook,
  `aimem project-id`, `session-start` or the MCP server ran in. A linked
  worktree has no copy of the file when it is gitignored, and a
  subdirectory has none, so such sessions journaled under a derived twin
  id (the git remote plus a hash) on the machine's default hub, silently,
  while the pinned project's journal, handoff and recall went stale. Now
  every caller resolves the governing file the same way: the nearest
  `.aimem.json` up to the checkout's top, then, from a linked worktree,
  the main checkout's, found through the worktree's `.git` and
  `commondir` files with no git binary. The pin, hub binding and groups
  travel together, and bound documents are read where that file lives. A
  directory with its own `.aimem.json` keeps it; a nested checkout stops
  the search; outside any checkout nothing changes. The OpenCode plugin
  still sends its launch directory and the service resolves it. Task
  credentials keep the per-checkout rule: a subdirectory uses its
  checkout's, and a worktree whose main checkout requires a local task
  credential refuses until the worktree is configured itself. Events
  already journaled under a twin id stay there.

- **The new-project quickstart covers a paused setup, the macOS Login
  Items and the agent skills.** The verify step now names the hub
  registration steps as its prerequisite, and the troubleshooting table
  explains `no hub configured`, which is what the verify commands print
  when those steps were skipped. The two "aimem" entries macOS lists
  under Login Items are the serve and sync agents; the quickstart and
  `docs/INSTALL-CLIENT.md` say how to tell them apart. A new optional
  step 3.2 installs the agent skills from the aiskills set, which the
  review gates and team processes need; the later steps are renumbered.

## [0.10.4] — 2026-10-14

On macOS the client one-liner now runs aimem as a service. It registers two
launchd user agents: one runs `aimem serve` from login and restarts it if it
fails, and one runs `aimem sync --all-hubs` every 10 minutes, so a Mac pulls
from its hubs without a separate step, as Windows does (Linux runs the sync
once `install.sh enable-sync` sets up its timer). Before, the operator
started `aimem serve` by hand after each login and nothing ran the periodic
sync. OpenCode now gets the failure recall that Claude Code gained in
0.10.3: a failed shell call brings back the stored memories that share its
error's words. A new quickstart takes a fresh workstation to a working
project on an existing hub, and its Windows note now names the real
`.aimem.json` trap: a UTF-8 byte order mark is read, UTF-16 from `Out-File`
or `>` is not. No schema change and no hub change: a 0.10.3 hub or
workstation upgrades in place. Includes PR #223 to #226.

### Upgrade notes

- **No schema change and no hub change.** A 0.10.3 hub or workstation
  upgrades in place with its one-liner.
- **macOS: stop a serve started by hand once.** Releases up to 0.10.3
  had you start `aimem serve` by hand on a Mac. Stop that serve before you
  run the 0.10.4 client one-liner: the installer refuses while it answers,
  and stops nothing by name. After the one-liner the two agents run from
  login; `launchctl list | grep io.github.blackvs.aimem` shows them.
  `AIMEM_NO_SERVICE=1` keeps the manual mode. Run the one-liner in a login
  session; over ssh with nobody logged in at the Mac, the agents load at
  the next login.
- **Linux and Windows:** the client one-liner as before. A workstation gets
  the OpenCode failure recall from its next one-liner run, which installs
  the plugin file.

### Added

- **macOS runs aimem as launchd user agents.** On a Mac the client
  installer now registers two agents in `~/Library/LaunchAgents`:
  `io.github.blackvs.aimem` runs `aimem serve` from login and restarts it
  if it fails, and `io.github.blackvs.aimem.sync` runs
  `aimem sync --all-hubs` every 10 minutes, so the pull leg runs without
  a separate step, as on Windows (Linux runs it once `install.sh
  enable-sync` sets up its timer). Before, the installer set up no
  service on macOS: the operator started `aimem serve` by hand after each
  login, and an upgrade refused while that serve answered. Now an upgrade
  stops the agents, swaps the binary and starts them again;
  `uninstall-user` unloads and removes both; `enable-sync <ssh-dest>`
  repoints the sync agent and a later install keeps it. A serve started by
  hand under an earlier release has to be stopped once before the first
  upgrade: the installer refuses while it answers and stops nothing by
  name.
  `AIMEM_NO_SERVICE=1` (or `AIMEM_NO_SYSTEMD=1`) keeps the manual mode.
  Without a login session (ssh with nobody logged in at the Mac) the
  agents are written and load at the next login. The macOS CI job
  installs, upgrades and uninstalls against the runner's real launchd.
- **A quickstart for one new project on a fresh workstation.**
  `docs/QUICKSTART-NEW-PROJECT.md` takes an operator from a hub that
  already runs to a project on a new macOS, Linux or Windows machine with
  tasks, the session handoff and shared design documents. It covers the
  three names to decide, the hub-side commands (a writer token, tasks
  on, the user, the grant, the user task token), the workstation
  commands in order (the one-liner, `aimem hub add --token-file`,
  `aimem hub task-token`, `.aimem.json` with `docs` bound), the order to
  verify in, and how the two secrets move and are revoked. A test checks
  every `aimem` command in the guide against the CLI's usage text, so a
  renamed subcommand or flag fails the build instead of the operator's
  run. QUICKSTART and README link to it.
- **OpenCode gets the failure recall too.** When a shell call fails, the
  OpenCode plugin runs `aimem failure-recall` (#219) with the failure and
  gives the model what it prints: at most 3 stored memories that share
  the error's words, or nothing. The plugin carries no copy of the
  query, redaction or matching; the Go command does all of it. On
  OpenCode 2.x a non-zero exit arrives as a successful `shell` call with
  `metadata.exit` set, and the recall goes into the next model request
  through the `context` hook. On 1.x the plugin's `tool.execute.after`
  hook sees the failed `bash` call, and the recall is appended to its
  output. A recall that fails or takes over 5 seconds adds nothing. The
  plugin never cuts the error text, so the command redacts all of it
  before any size cap; a failure over 512 KiB is not recalled. The
  plugin's end-to-end check gains `recall` and `norecall`, which run the
  real binary against a fake store on both generations. The plugin
  file is installed by the client one-liner, so a workstation gets it
  from its next one-liner run.

### Fixed

- **The new-project quickstart names the real `.aimem.json` trap on
  Windows.** It said aimem cannot read a `.aimem.json` that starts with a
  byte order mark, but the loader strips a UTF-8 BOM before parsing. The
  trap is UTF-16: in Windows PowerShell 5.1, `Out-File` and `>` write
  UTF-16LE, and aimem then warns that `.aimem.json` is unreadable and
  derives a hash-suffixed project ID. `Set-Content -Encoding ascii` and
  `-Encoding UTF8` (with a BOM) are both read. Step 3.4 and the
  troubleshooting row now say so (#225).

## [0.10.3] — 2026-10-13

Agents consult aimem before they report an environment blocker. A failed
Bash command in Claude Code now brings back the stored memories that share
its error's words, through a new user-level hook running `aimem
failure-recall`. The installers wire that hook on the next client
one-liner run: the 0.10.3 one-liner upgrades an older workstation and adds
the hook to its Claude Code settings, while a binary swapped by hand or a
hub-only install does not get it. Session start and the installed
`AGENTS.md` template tell the agent to recall aimem with the error text
before reporting such a blocker. The OpenCode 2.x plugin now injects the
handoff with the 8 KiB limit of `aimem session-start`, and `aimem handoff
compact` keeps a closing section under any of six common names. No schema
change and no breaking change: a 0.10.2 hub or workstation upgrades in
place and rolls back in place. Includes PR #218 to #221.

### Added

- **The guidance sends environment blockers to aimem first.** Session
  start (Claude Code and Codex) now carries one line, and the installed
  `AGENTS.md` template a short "Environment blockers" section. Before
  the agent reports a blocker caused by the environment (credentials,
  SSH, hardware keys, network, missing tools), it recalls aimem with the
  error's text and applies what it finds. A team conversation, where
  recall is off, does not get the line. An existing project keeps its
  own `AGENTS.md`, and gets the rule from the session-start line.
- **A failed command recalls aimem before the agent reports it.** Agents
  reported environment blockers, such as a push refused because the SSH
  identity needed a hardware key's interactive PIN, although aimem held
  the remedy; they found it only when told to check aimem. The installers
  now add a user-level Claude Code `PostToolUseFailure` hook for `Bash`
  that runs the new `aimem failure-recall`. A command that exits non-zero
  fires `PostToolUseFailure`, not `PostToolUse` (observed on Claude Code
  2.1.296). The hook reduces the error to at most 20 distinctive words:
  redacted first, with the exit line, paths, numbers, hashes and common
  words left out. It recalls the project's and the user's memories with
  them through the local service, within 2 seconds. It returns at most 3
  memories that share enough of the words (2, or 3 for an error of 8 words
  or more), each redacted and cut at 400 bytes, 1500 bytes in all, as
  context the agent reads before it answers. It is silent when nothing
  qualifies, when the local service is not running, for an interrupted
  command and in a team conversation, and it always exits 0. An existing
  installation gets the hook from its next one-liner upgrade; uninstall
  removes it with the other aimem hooks. Codex is not covered: its hooks
  document no event for a failed command.

### Fixed

- **OpenCode 2.x injects the handoff with the session-start limit.** The
  plugin's context hook, which runs on every model call, injected
  `docs/SESSION-STATE.md` whole up to 64 KiB, and skipped a larger one
  without a word. It now applies the limit of `aimem session-start`
  (0.10.1): a handoff over 8 KiB is injected as its head, cut at the last
  line break within the limit, followed by the same one-line note naming
  the file, its size and `aimem handoff compact`. Only the head is read.
  A Go test keeps the plugin's limit and note equal to session start's,
  and the plugin's end-to-end check gains an oversized-handoff scenario.
  OpenCode 1.x loads the handoff through `opencode.json` `instructions`,
  whole and outside aimem's control; `docs/INSTALL-CLIENT.md` now says so,
  and that the 50-line rule and `aimem handoff compact` keep it small
  there.
- **`aimem handoff compact` keeps the closing section under the names
  projects use.** It recognised the closing section only by the name
  "Pick up here". On a real 9530-line handoff whose closing section was
  "Exact next action", that section went to the archive with the history.
  Compact now keeps the last section of up to 10 lines whose heading, or
  bold or plain lead-in, is one of Pick up here, Pick up, Exact next
  action, Next action, Next or Next steps, in any case, alone or followed
  by a colon, a parenthesis or a dash ("Pick up here" with anything after
  it, as before). A heading that only starts with a name, such as "Next
  week", is not one. The section starts at its first such line, so a
  "Next:" line inside it does not cut it short. The command's usage and
  the installed `AGENTS.md` template list the names.

## [0.10.2] — 2026-10-13

A handoff that has grown past the session-start limit is now compacted
with a command instead of by hand. `aimem handoff compact` keeps the
current state in `docs/SESSION-STATE.md` and moves the history to
`docs/SESSION-STATE-ARCHIVE.md`; `--summarize` adds a short summary from
the curation backend. Existing projects keep their own `AGENTS.md`,
because the installers never overwrite it: such a project does not get
the new template rule, and learns the command from the session-start
note, which names it whenever the handoff is over the limit. No schema
change and no breaking change: a 0.10.1 hub or workstation upgrades in
place and rolls back in place. Includes PR #213 and #216.

### Added

- **`aimem handoff compact`** moves history out of `docs/SESSION-STATE.md`
  into `docs/SESSION-STATE-ARCHIVE.md`, under a dated heading, so a handoff
  that has grown past the session-start limit no longer needs cutting by
  hand. It moves everything below the line `<!-- aimem: history below -->`.
  In a file without that line, it keeps the head that fits 50 lines and
  8 KiB, ending at a heading or blank line, plus a closing "Pick up here"
  section, and adds the line. It prints the moved line range, size and
  headings. A rerun, or a run on a compact handoff, changes nothing, and a
  run interrupted after the archive write does not archive the block twice
  when run again. `--summarize` asks the curation backend (the one
  `aimem curate` uses) for a short summary of what moved, at most 12 lines
  of done, decisions and open items, redacting the text first, and puts it
  before "Pick up here". Without a backend, or when the call fails, the
  command archives only and says why. `--dry-run` reports without writing
  or calling the backend. The session-start note over the limit now names
  the command, and the installed `AGENTS.md` template tells the agent to
  run it rather than cutting the file by hand, while the agent still
  rewrites the current state itself at milestones.

### Changed

- `golang.org/x/sys` moves from v0.48.0 to v0.49.0. The on-disk schema
  is unchanged.

## [0.10.1] — 2026-10-13

Session start no longer injects a growing handoff whole. `aimem
session-start` injects at most the first 8 KiB of `docs/SESSION-STATE.md`
and a one-line note when the file is longer. The installed `AGENTS.md`
template says the handoff holds only the current state and history goes to
`docs/SESSION-STATE-ARCHIVE.md`, which is never injected. No schema change
and no breaking change: a 0.10.0 hub or workstation upgrades in place and
rolls back in place. Includes PR #214.

### Fixed

- **Session start injects at most 8 KiB of the handoff.** `aimem
  session-start`, the SessionStart hook for Claude Code and Codex,
  injected `docs/SESSION-STATE.md` whole, again after every compaction.
  Handoffs grow over sessions: on one machine the injection took about
  half the context at once, and on another it was 13 KB. A handoff over
  8 KiB is now injected as its head, cut at the last line break within
  the limit, followed by one line that names the file, its size and the
  limit, and points history to `docs/SESSION-STATE-ARCHIVE.md`. A handoff
  within the limit is injected unchanged, and team conversations get the
  same limit. The installed `AGENTS.md` template now says the handoff
  holds only the current state and that history goes to
  `docs/SESSION-STATE-ARCHIVE.md`, which nothing injects. A project that
  already has an `AGENTS.md` keeps it: the installers never overwrite it.

## [0.10.0] — 2026-10-09

aimem's prerequisites for aicrew's control plane (aicrew's control-plane
design, A0, A0b and A0c). aicrewd reads a cursor feed of task state
changes across its teams' granted projects with a new peer operation,
`board.read`. A task can name the capability it requires
(`required_capability`), and the feed carries it. A team member can
deliver a report as a `report-*` hub document under the team's grant. An
existing peer gets the new `board.read` credential by running
`aimem identity peer provision` again.

Project schema 24 and access schema 8 are one-way: read the upgrade notes
before upgrading a hub or a workstation. Includes PR #208 to #211.

### Added

- **The board feed, `board.read`** (`GET /v1/identity/peers/{service_id}/board-changes`),
  for aicrew's control plane (its design's prerequisite A0). With one call
  per tick, aicrewd reads the task state changes of every project granted
  to its enabled teams: task, project, the state before and after, the
  revision and its time, and never a task's content. Paging is by an
  opaque cursor bound to the peer: the same cursor reads the same page
  again, reading on never skips or repeats a change, and a revoked grant
  that comes back resumes where the peer stopped. A malformed or foreign
  cursor is `invalid_cursor`; a cursor past the feed, as after a restore,
  is `cursor_ahead`. It needs its own single-operation peer credential,
  under the same TLS, version, rate and audit rules as `team.read`.
  `aimem identity cred issue|rotate --operation board.read` issues one,
  and `aimem identity peer provision` now writes five credentials, adding
  `aimem-board-read.token`. Contract: identity.v1, "Board feed".
- **Schema.** Project schema 24 adds `task_state_changes`, the feed's
  record, and fills it from the task history, so the feed also covers the
  changes made before the upgrade. Access schema 8 rebuilds the peer
  credential table to admit `board.read`, keeping every credential. Both
  are one-way: a hub or workstation that has run this release does not
  start an older binary on the same state.
- **A task's required capability** (`required_capability`), for aicrew's
  control plane (its design's prerequisite A0b, decision D15). It is an
  optional field of the task content, `"<kind>: <name>"` such as
  `"ops: network-x"` or `"code: forge github.com"`: a lowercase kind, one
  colon and one space, then a name with no surrounding space, at most 256
  bytes. Empty means the project's own capability. Whoever may write the
  task sets or clears it through REST, `create_task` and `update_task`,
  under the usual revision rules; a malformed value is refused and
  nothing changes. It is kept in the task's history, and each `board.read`
  entry carries it as of the change's revision. It lives in the task
  body, so it needs no schema change.
- **A team member's report as a hub document**, for aicrew's control
  plane (its design's prerequisite A0c). Team mode now serves
  `PUT /v1/projects/{p}/docs/{name}` for every member role, under the team
  profile's live grant, for documents named `report-*` only: another name
  is `invalid_request`, an ungranted, unknown or reserved project is
  `grant_denied`. The revisions are compare-and-swap as in personal mode.
  The revision's writer is `<token name>/team:<team id>/<role>`, and the
  write is audited as `team.doc.write`. A team conversation lists
  `write_report`, and the context report says `doc_write: "report-*"`.
  Deleting, merging and the log stay off in team mode, and an ordinary
  token in personal mode still writes no document. Contract: identity.v1,
  "Team-mode report documents".
- **Adding a new operation's credential to an existing peer** is pinned
  by a test and described in the runbook (step 3, "After an upgrade that
  adds an operation"). After the hub is upgraded, rerunning `aimem identity
  peer provision` with the same service, endpoint, trust and output
  directory issues only the missing `board.read` credential into
  `aimem-board-read.token`. It keeps every earlier file, credential and
  the hub ID unchanged, and a further rerun issues nothing.

### Fixed

- **OpenAPI's peer credential issuance schema** listed only
  `identity.redeem` and `reservation.read` as operations, although the hub
  also issues `team.register` and `team.read`. It now lists every
  operation, `board.read` included, and a test keeps the spec, the CLI's
  `--operation` list and `peer provision`'s files equal to the operations
  the hub issues.

### Upgrade notes

- **Project schema 24 and access schema 8 are one-way.** Each project
  store, when 0.10.0 first opens it, adds `task_state_changes` and fills
  it from the task history; the access store rebuilds its peer credential
  table to admit `board.read`. Every existing row is kept. An older binary
  refuses the migrated stores, so a hub or a workstation that has run
  0.10.0 does not start 0.9.2 on the same state. Roll back only from a
  backup taken before the upgrade. The one-liner and `install-hub.sh`
  copy the state root before the new binary first opens it, and say
  where.
- **Upgrade the hub before aicrew uses the new routes.** `board.read`,
  `required_capability` and team-mode report writes need a 0.10.0 hub.
  Then give the existing aicrew peer its `board.read` credential by
  running the same `aimem identity peer provision` command again, with
  the same service, endpoint, trust and output directory
  ([`docs/PILOT-HUB-RUNBOOK.md`](docs/PILOT-HUB-RUNBOOK.md), step 3,
  "After an upgrade that adds an operation"). It issues only
  `aimem-board-read.token`; `aimem identity cred list` then shows one
  active credential per operation.
- **The version is 0.10.0, not 0.9.3,** because of the one-way schema
  steps: as with 0.9.0, a minor release marks a store that an older
  binary will not open, and a patch release keeps in-place rollback.

## [0.9.2] — 2026-10-08

Identity peers are set up and removed with one command each. `aimem
identity peer provision` registers a peer and writes its four
credentials and the hub ID into one directory, and `aimem identity peer
retire` removes a disabled peer's state so its name and teams can be
registered again. The one-liner no longer wires the directory it runs in
on an upgrade, and `install.ps1` keeps non-ASCII settings intact. No
schema change: a 0.9.1 hub or workstation upgrades in place, and rolls
back in place. `peer retire` needs a 0.9.2 hub, since it adds the
retirement route. Includes PR #200 to #206.

### Added

- **`aimem identity peer retire SERVICE`** removes a disabled identity
  peer's state (`POST /v1/identity/peers/{service_id}/retirement`, hub
  admin). After the pilot's aicrew peer was renamed, `team.register`
  under the new peer was refused with `peer_forbidden`: the old peer's
  team profile, although disabled, still held the team UUID, and nothing
  could remove it. Retirement deletes, in one transaction, the peer's
  credentials, its team profiles with their grants, its proof receipts
  and redemptions, and then the peer itself, and writes one audit row
  that lists the counts; the audit history is kept. The service ID and
  the team UUIDs it held then register again, and a receipt redeemed
  under the retired peer reads as unknown, so members prove again on
  their next join. An enabled peer is refused (409), and so is an
  unknown one (404). `team.register` now checks its peer credential again
  inside its write transaction, as redemption does, so a request that
  authenticated before its peer was disabled, its credential revoked or
  the peer retired writes nothing and cannot leave a profile behind.

- **`aimem identity peer provision SERVICE`** sets up an identity peer
  in one command. Setting up the pilot's aicrew peer had taken seven
  hand-typed commands, and the first try failed with a 400 under the
  hub's one-active-peer rule. The command takes `--endpoint`, the trust
  flag of `peer register`, and `--output-dir DIR`. It registers the peer,
  issues its four credentials into owner-only files under fixed names
  (`aimem-redeem.token`, `aimem-read.token`, `aimem-team-register.token`,
  `aimem-team-read.token`), and prints the hub ID and writes it into
  `aimem-hub-id`, one line, owner-only; `aicrew hub add --cred-dir DIR`
  reads them, so the hub ID is never retyped. A rerun keeps an
  `aimem-hub-id` that holds this hub's ID, replaces one that is empty or
  holds only whitespace, and refuses, before anything changes, one that
  names another hub. A rerun keeps every file that holds a
  credential and issues only for a missing or empty one, so it reports
  the existing peer and files and issues nothing, and it finishes a
  provisioning that was cut short; a kept file whose operation has no
  active credential on the hub is named in a warning, and if the hub's
  credential list cannot be read, the run says the kept files were not
  checked. A non-empty
  credential file is never overwritten. `--replace OLD` disables the enabled old peer in the same
  step, and enables it again if the new registration fails. Credentials
  last 90 days unless `--expires` says otherwise; an expiry in the past
  or more than 366 days ahead is refused before the hub changes. The
  pilot hub runbook now uses it.

### Changed

- **The one-liner upgrades without wiring the current directory.** Run on
  a machine where aimem is already installed, `boot.sh` and `boot.ps1`
  wire the current directory only if it already holds `.aimem.json`;
  otherwise they upgrade the user level and print how to wire a project.
  A fresh install still wires the directory it runs in.
  `AIMEM_USER_ONLY=1` upgrades or installs the user level and wires
  nothing. Before, an upgrade run from the home directory wired the home
  as a project, and every Claude Code session under it read that
  `CLAUDE.md`.

### Fixed

- `install.ps1` reads the user's files as UTF-8. Windows PowerShell 5.1
  read a `settings.json` without a BOM in the ANSI code page, so
  non-ASCII content, such as an emoji in a custom `statusLine`, came
  back garbled when the hook merge wrote the file out as UTF-8. The
  JSON settings and Codex's `config.toml` are now read as UTF-8, with or
  without a BOM. Files an earlier run already garbled are not repaired;
  fix them by hand.

- `aimem identity cred issue` and `cred rotate` refuse an `--expires`
  day count too large for Go's duration type (more than 106751 days).
  Such a count overflowed and wrapped to an arbitrary expiry, as close as
  minutes away, instead of failing.

- The installers refuse to wire the home directory as a project in any
  mode: the one-liner skips it, and `install.sh project ~` and
  `install.ps1 -Target ~` stop with an error before writing anything.
  Homes an earlier run already wired keep their files; remove them by
  hand.

## [0.9.1] — 2026-10-07

The one-line installer becomes the upgrade path. Every documented
one-liner now names this release. On an existing installation the
installer backs up the state root, swaps the binary, waits for health at
the new version, and rolls back both binary and state if the new release
does not come up. Also: the x/text advisory fix and two dependency
bumps. No schema change: a 0.9.0 hub or workstation upgrades in place,
and rolls back in place. Includes PR #195 to #198, with the dependency
PRs #128 and #171.

### Changed

- **The one-line installer is the upgrade path.** Every documented
  one-liner now names a release tag and fetches its boot script from that
  tag, and the script installs that release (`RELEASE` in `boot.sh` and
  `install-hub.sh`, `$release` in `boot.ps1`) instead of whatever is
  latest; the binary is still refused unless its hash is in the release's
  `SHA256SUMS`. On an existing installation, `install.sh`, `install.ps1`
  and `install-hub.sh` now stop only that installation's service and sync
  or curation job, copy the state root without the socket to
  `<state root>.backup-<UTC time>` beside it, swap, and wait for health at
  the new version. If the new release does not come up, the previous
  binary and the state copy both go back and the installer exits with an
  error that says so. A schema move is one-way (the access store moved
  from schema 5 to 7 between 0.7.4 and 0.9.0), so upgrade hubs and
  workstations with the newer release's one-liner, not by swapping
  binaries by hand
  ([ADMIN-MANUAL, Upgrades](docs/ADMIN-MANUAL.md#upgrades)). The backup
  stays; remove it once the new release has proved itself.
- `golang.org/x/text` moves from v0.3.8 to v0.42.0, which clears
  GO-2026-5970 (an infinite loop on invalid input) from the release
  binary. The module arrives only through the TUI dependencies, and no
  aimem code path reached the affected function.
- `golang.org/x/sys` moves from v0.47.0 to v0.48.0, and
  `modernc.org/sqlite` from v1.59.0 to v1.60.1 (with `modernc.org/libc`
  v1.77.1). The on-disk schema is unchanged.
- The pilot hub runbook checks a member home's hub credential
  (`aimem hub credential`) before the first identity proof. It also
  corrects its CRLF note: a carriage return in the hub's own
  `AIMEM_HTTP_TOKEN` breaks only that bearer (401); named admin tokens
  still work.

### Fixed

- A PowerShell module analysis cache, written by the Windows installer
  tests into the source tree, came in with #197 and is removed. The
  tests keep PowerShell's working directory and cache in their sandbox,
  and CI refuses a committed tool cache (`scripts/check-tool-caches.sh`).

## [0.9.0] — 2026-10-07

Enrollment (D1, enrollment.v1:
[`docs/DESIGN-AIFORGE-ENROLLMENT-WIRE.md`](docs/DESIGN-AIFORGE-ENROLLMENT-WIRE.md)):
the hub admin issues a one-time onboarding subcode, and a clean
installation redeems it for its own user-scoped credential, delivered
sealed with HPKE. Also: hub.json is owner-only on Windows, and building
from source needs Go 1.26.

The access schema moves to 7, one way: read the upgrade notes before
upgrading a hub. Includes PR #184 to #193.

### Added

- **The hub admin issues enrollment bundles** (D1, enrollment.v1:
  [`docs/DESIGN-AIFORGE-ENROLLMENT-WIRE.md`](docs/DESIGN-AIFORGE-ENROLLMENT-WIRE.md)
  §1, §2, §4 and §5).
  - `aimem identity enroll issue --purpose new-user --output -` records a
    new-user bundle on the hub and writes its one-line subcode record to
    standard output, for a pipe into aicrew's console
    (`aicrew invitation issue --bundle -`). `--output -` is the only
    destination, refused on a terminal. The bundle ID and the command
    that revokes it go to standard error before the hub is asked.
  - The subcode is `aes1_` and 256 random bits, stored only as a digest.
    It expires after 24 hours by default (`--expires`, at most 72 hours).
    The record carries the hub's URL and the trust the issuing command
    used (pin, CA file or system roots).
  - `aimem identity enroll revoke --bundle-id ID` revokes a bundle that
    was not redeemed. A redeemed one names the user and token it issued,
    which the operator revokes separately. `aimem identity enroll list`
    shows bundles and their states, never a subcode.
  - The routes are `POST` and `GET /v1/identity/enrollments` and
    `POST /v1/identity/enrollments/{bundle_id}/revocation`: hub admin
    only, over TLS the hub terminates, with `X-Aimem-Enrollment-Version:
    1`. An ordinary token gets `credential_scope_forbidden`, and a peer
    credential `peer_forbidden`.

- **A clean installation redeems its enrollment subcode** (D1,
  enrollment.v1 §3 and §5). `aimem enroll redeem --hub-name NAME --label
  LABEL`, which aicrew-agent join runs with the subcode record on standard
  input, stores one user-scoped credential as hub NAME's individual
  credential.
  - The hub (`POST /v1/identity/enrollments/redemptions`, hub TLS, no
    bearer: the subcode is the authority) creates one user with no grant
    and one user-scoped token in one transaction, and returns it sealed
    with HPKE (X25519, HKDF-SHA256, ChaCha20-Poly1305) to the client's
    key. The bearer is stored only as a digest and travels only in the
    ciphertext.
  - An identical retry replays for an hour, also past the subcode's
    expiry; another key is `enrollment_conflict`; every other refusal is
    the same `enrollment_invalid`. At most 10 requests per minute per
    address and 20 per subcode (`rate_limited`).
  - The client verifies the hub only against the record's trust (pin, CA
    or system roots), keeps its delivery key and request key in owner-only
    pending state, and resumes after a lost reply or a crash: a rerun
    replays with the same keys, and one that finds the credential stored
    verifies it without spending anything. Exit codes 0, 3, 4, 5 and 2, as
    the reservation commands use them.

### Changed

- **`aimem enroll redeem` follow-ups.** Two runs started at once for one
  bundle now share one set of keys: the first creates the pending state
  exclusively, and the other resumes with its keys, so a redemption that
  reached the hub stays recoverable. A first run stops retrying at the
  record's expiry with outcome unknown (exit 5); the rerun is a recovery,
  which the hub replays. The redemption route's OpenAPI operation declares
  `security: []`, so schema consumers do not send a bearer.
  A run that stopped between creating the pending state and writing it
  left an empty file that blocked every later run. Runs now create the
  pending state under a lock that the OS releases when its holder exits,
  so an empty file found under the lock has no live writer. A later run
  recovers it once it is a minute old; a younger one is never touched,
  and the run asks to be repeated.

- **A repeated enrollment issue is classified before its input is
  validated.** An identical retry of `aimem identity enroll issue`'s
  request after its requested expiry answered `invalid_request`, which
  read as if nothing had been recorded. Now a repeated bundle ID always
  answers `enrollment_exists` for the same input and
  `idempotency_conflict` for other input (enrollment.v1 §1, corrected to
  say so); only a new bundle's input is checked.

- **hub.json is owner-only on Windows.** It holds every hub's checkpoint
  token and individual credential, including an enrolled installation's.
  It was written with a file mode only, which on Windows sets no ACL, so it
  inherited its folder's access; a local group's read access was observed
  on a development installation. Every save now writes it atomically with
  a protected owner-only DACL (0600 on Unix, as before). `aimem hub` warns
  when the file is not private, and `aimem hub repair` rewrites it.

- **A hub without a checkpoint token gets no journal push.** An installation
  enrolled through D1 holds only its individual credential, and journal
  push needs the hub's checkpoint token. Before this, every checkpoint
  would be refused and spooled forever. Now the push is skipped, with one
  note per run. Docs push still needs the checkpoint token too.

- **Building from source needs Go 1.26.** `go.mod` now says `go 1.26.0`,
  and CI and the release workflow build with the newest Go 1.26 patch.
  Enrollment delivery (D1) uses the standard library's `crypto/hpke`,
  which Go 1.26 added. Each CI job and the release build check that they
  run the runner's own Go 1.26, never a toolchain that `go.mod` would
  download. [`docs/DEVELOPMENT.md`](docs/DEVELOPMENT.md) has the toolchain
  rules. The release binaries are static, so installing from a release
  still needs no Go at all. A source build with an older Go fails under
  `GOTOOLCHAIN=local`, and with the default `GOTOOLCHAIN=auto` it
  downloads Go 1.26 first.

### Upgrade notes

- **Make an existing hub.json private on Windows.** The next hub change
  rewrites it owner-only; to do it at once, run `aimem hub repair`, which
  rewrites the file and changes nothing else (the same hubs and the same
  default, or none). `aimem hub` lists the hubs and warns while the file
  is not private.

- **Access schema 7.** On first start the hub adds the enrollment ledger
  (one new table). Nothing else changes, and every existing row is kept.
  An older binary refuses the migrated store, so roll a hub back only
  from a backup taken before the upgrade.

## [0.8.0] — 2026-10-05

The first-pilot prerequisites
([`docs/DESIGN-AIFORGE-PILOT-1.md`](docs/DESIGN-AIFORGE-PILOT-1.md)):
a project owns its one repository, aicrewd registers and reads its own
teams, a team's coordinator triages tasks, and the admin commands name
every entity by a flag and write issued secrets to `--output`. Also: the
`writing_rule` tool, one socket per state root, and tests that cannot
reach a developer's real service.

The access schema moves to 6, one way: read the upgrade notes before
upgrading a hub. Includes PR #168 to #182, except the unmerged #171.

### Added

- **One rule keeps the text agents keep readable.**
  [`docs/WRITING-PERSISTED-TEXT.md`](docs/WRITING-PERSISTED-TEXT.md)
  covers:
  - its scope: the exact text sent to a write tool (task fields and
    comments, documents, memories, records, team messages and reasons)
    and the Markdown files agents save;
  - what it requires: complete, normally spaced sentences, named actors,
    explained abbreviations, and code, paths and IDs kept exact;
  - that shortening by compression is never allowed, even under time or
    context pressure;
  - a quick check before each write, invented examples and a review
    checklist.

  It complements the `oh-technical-writing` skill instead of competing
  with it. It is delivered:
  - by the new `writing_rule` MCP tool, on the personal and hub endpoints
    and in team conversations. It returns the rule with its version,
    digest and terminator line.
  - by one fixed sentence at the end of every write tool's description,
    pointing to `writing_rule`. A test classifies every listed tool, so a
    new write tool cannot ship without it.
  - by one line at session start (Claude Code and Codex) for saved
    Markdown, which no tool description reaches.
  - by the team guidance: every role's required set now includes the
    section `writing`, which changes the guidance digest.
- **A project owns its one repository**
  ([`docs/DESIGN-AIFORGE-PILOT-1.md`](docs/DESIGN-AIFORGE-PILOT-1.md) §1).
  - On the hub host, `aimem project repo set --project <p> --kind
    github|gitea|gitlab --url <clone URL> [--access write|read]` sets it,
    and `aimem project repo clear` removes it. The URL is stored as given
    and never fetched, and no default branch is stored. A URL that could
    carry a secret is refused: any password, or a user name on `https`.
  - Every set and clear is kept in the project's repository history, with
    the actor and the values before and after (`project.repository.set`,
    `project.repository.clear`).
  - `GET /v1/projects/{p}/repository` answers the repository and its
    host, with the port when the URL names one (`forge.example.org:3000`),
    so two forge instances on one host name two credentials. An ordinary
    token reads it under its own current grant on the
    project, and a read-only token does not. A team session reads it
    under its profile's grant (below).
  - `aimem project show --project <p>` prints the repository, the process
    pin and the project's grants (users, groups and team profiles) with
    names beside IDs, from the new admin route
    `GET /v1/projects/{p}/grants`.
- **`project_repository`**, an MCP tool on the local server and the hub's
  `/mcp`, reads a project's repository (kind, clone URL, host and access)
  under the caller's own grant. In a team conversation it reads a project
  the team is granted. OpenAPI marks the repository read `x-team-mode`.
- **A team's coordinator triages tasks**
  ([`docs/DESIGN-AIFORGE-PILOT-1.md`](docs/DESIGN-AIFORGE-PILOT-1.md) §4,
  decision (a)).
  - `POST /v1/tasks/{id}/triage` (MCP `triage_task`) is a partial update:
    it moves a task between BACKLOG and READY and sets its `next_action`,
    and leaves every other field as it is. Ordinary write-authorized
    callers and the hub admin may use it too.
  - In team mode, a session whose verified role is coordinator may triage
    and comment on unheld tasks of projects its profile is granted, under
    its own user. Another role gets `role_forbidden`; a task under any
    reservation gets `task_held` (409). The team-mode report says
    `task_write: triage` for the coordinator.
  - A claim on a task that is not READY now answers `task_not_ready`
    (409, not retryable) instead of `reservation_conflict`: the
    coordinator triages it, then begins the step again through aicrew.
  - Tasks have no priority or size fields yet; triage gains them when
    they exist.
- **aicrewd registers and reads its own teams**
  ([`docs/DESIGN-AIFORGE-PILOT-1.md`](docs/DESIGN-AIFORGE-PILOT-1.md) §2,
  §3; identity.v1 "Team registration and read").
  - `team.register` (`PUT /v1/identity/peers/{service}/team-registrations/{team_id}`):
    - creates or renames the calling peer's profile for an aicrew team
      UUID, with a name unique per peer;
    - never touches a grant and never re-enables a disabled profile;
    - refuses with `peer_forbidden` (another peer's team),
      `team_name_taken` (409), `profile_disabled` (403) or
      `invalid_request`;
    - is audited with the old and new name for every outcome.
  - `team.read` (`GET …/team-reads` and `…/team-reads/{team_id}`) returns
    the peer's own teams with their granted projects, each with its
    repository and process pin.
    - A disabled profile reads as `enabled: false` with no projects.
    - An unknown or foreign team is `not_found` (404).
  - Each operation needs a peer credential issued for it
    (`aimem identity cred issue --operation team.register|team.read`), over
    hub-terminated TLS. Both share the read scope's 60 calls per minute
    per credential.
  - A team session now reads `GET /v1/projects/{p}/repository` under its
    profile's grant.
  - `aimem identity team` commands name a team by `--team-name` (resolved
    within `--peer`) or `--team-id`. Grant and revoke print the name and
    team ID they acted on, and listings and `aimem project show` print the
    registered name.
  - `aimem identity team create` is kept for this release with a notice:
    aicrewd now creates and names profiles itself.
- **The `aimem project` namespace and `--project`.** `aimem project list`,
  `project id` and `project drop` are the namespace forms of `projects`,
  `project-id` and `drop-project`, which keep working unchanged. Every
  command that takes `-p` now also takes `--project`; `-p` stays as its
  alias.

### Changed

- **The Windows installer restarts only its own service.** `install.ps1`
  used to stop every running `aimem.exe serve` before restarting the
  scheduled task. With several installations under one OS user, that also
  stopped the others' services. It now stops only the processes running
  this installation's binary or its parked copies, selected by executable
  path.
- **Tests cannot reach a real aimem service or stop one.**
  - In a test binary, the local socket must lie in the temporary
    directory as the state root already must, or the test panics.
  - The test packages that reach the socket clear an inherited
    `AIMEM_SOCKET`, `AIMEM_STATE_DIR` or `XDG_RUNTIME_DIR` that points
    elsewhere. Before this, an inherited socket or Linux's runtime
    directory routed some tests to the developer's own service.
  - CI refuses process stops by name (`pkill`, `killall`,
    `taskkill /IM`, `Stop-Process -Name`) in tests, scripts and workflows.
  - [`docs/DEVELOPMENT.md`](docs/DEVELOPMENT.md) records the rules and the
    2026-10-04 incident behind them, when a stop by name ended a
    developer's installed service.
  - Nothing changes outside tests.

- **`aimem access` and `aimem identity` name every entity by a flag**
  ([`docs/DESIGN-AIFORGE-PILOT-1.md`](docs/DESIGN-AIFORGE-PILOT-1.md) §5).
  - Users and groups are named by `--user-name` or `--user-id` and
    `--group-name` or `--group-id`, exactly one of each. An unknown name
    is refused with the names that exist, and a name held by several
    users with their IDs. `user-add` and `group-add` take the name only;
    `user-set` takes `--user-id` and the new `--user-name`.
  - `access grant add|rm` takes `--project`; tokens are revoked by
    `--token-id`; `token-issue` takes `--project` or `--read-only`.
  - `aimem identity` commands with several entities take `--peer`,
    `--credential`, `--team-id` and `--project`. A command with one entity
    (`peer check`, `cred list`, `cred issue`, ...) still takes it as its one
    argument, or as `--peer`. The revoke commands the CLI prints use the
    new form.
  - Each `--help` shows full examples.
- **An issued secret is written to `--output <file|->`**
  ([`docs/DESIGN-AIFORGE-PILOT-1.md`](docs/DESIGN-AIFORGE-PILOT-1.md) §6),
  in `aimem identity cred issue|rotate` and `aimem access token-issue` and
  `token-issue-user`. A file must not exist and is created readable only
  by its owner before anything is issued. `-` writes to standard output
  for a pipe and is refused when standard output is a terminal; every
  other line then goes to standard error. `token-issue` with `--output`
  prints the token's record without the secret.
  `aimem teams provision create|add` take `--output` too, for the member
  token they issue; the file is claimed before any step runs, and a run
  that issues no token removes it again.

- **Tests cannot reach a real hub through the client state root.** The
  CLI and the MCP server now resolve the state root in one place
  (`adapter.StateRoot`). In a test binary it fails closed without an
  isolated `AIMEM_STATE_DIR`, instead of falling back to the developer's
  home directory. This changes nothing outside tests.
- **Several installations under one OS user each get their own socket.**
  An installation is a state root. With `AIMEM_STATE_DIR` set, the local
  socket now defaults to `<root>/aimem.sock` instead of `XDG_RUNTIME_DIR`,
  so two state roots no longer share one service and one journal on Linux.
  `AIMEM_SOCKET` still wins. A root too deep for a Unix socket path fails
  with a message naming the length and `AIMEM_SOCKET`.
  `docs/DESIGN-AIFORGE-CONTEXT.md` describes the layout and the env-file
  hazard below.

### Upgrade notes

- **Access schema 6.** On first start the hub rebuilds the peer credential
  table to allow the two new operations. Every credential keeps its ID,
  digest, expiry and operation. Team profiles gain an empty `team_name`
  until aicrewd registers them. An older binary refuses the migrated store
  (schema 6 is newer than it understands), so roll a hub back only from a
  backup taken before the upgrade.

- **The old command forms work for this release only.** The positional
  forms of `aimem access` and of the `aimem identity` commands with
  several entities, and `--secret-file` (in `identity cred` and
  `teams provision`), keep working and print a one-line notice on
  standard error naming the new form. So does `teams provision` printing
  the secret on standard output without `--output`. The old
  `token-issue` and `token-issue-user` forms still print the secret on
  standard output; a script that reads it there should move to
  `--output -`.

- **A service started with an explicit `AIMEM_STATE_DIR` moves its socket**
  into that root on restart.
  - Clients that set the same `AIMEM_STATE_DIR` follow it automatically.
  - A client without it still looks in `XDG_RUNTIME_DIR`. Set
    `AIMEM_SOCKET` on both sides to keep the old place.
  - Installs that never set `AIMEM_STATE_DIR` are unaffected.
  - When more than one installation exists, `~/.config/aimem/env` must not
    set `AIMEM_STATE_DIR` or `AIMEM_SOCKET`: aimem folds that file into
    every process without its own value.

- **Rollout of the writing rule.**
  - A machine receives the tool and the description sentence when its
    `aimem` binary is upgraded and the client restarts its MCP server.
  - It receives the session-start line at the next session after the
    upgrade; the hook command is unchanged, so no reinstall is needed.
  - Clients of a hub's `/mcp` endpoint receive the tool when the hub is
    upgraded.
  - Team members receive the `writing` section when they read their role
    set at the new guidance digest. aicrew pins no guidance digest; its
    interim copy of the rule (in its managed role guidance) can now point
    to this section instead.
  - A repository edit alone delivers none of this.

## [0.7.4] — 2026-10-02

AIForge prerequisites: aimem can now serve an aicrew team as a verified,
separate context next to each member's personal use, with no second agent
credential and no embedded team scheduler. The work adds:
- a member's session verified online through aicrew;
- task reads and a pilot set of knowledge reads under the team's own
  access profile;
- reservations that make aimem the single owner record of a task being
  worked, with fences, receipts, and operator recovery;
- coordination facts that bind every team step except a holder's update
  to aicrew's decision.

The wire contracts are in `docs/DESIGN-AIFORGE-*.md`, with fixtures under
`docs/fixtures/`. This is what a first pilot needs from aimem: one
coordinator, one worker, one project.

Also: OpenCode 2 support, and `modernc.org/sqlite` 1.58.0 to 1.59.0 (#55).
Includes PR #55 and #110 to #166, except the unmerged #128.

### Added

- **A hub's private CA or pin from the CLI.** `aimem hub add NAME URL TOKEN
  --ca-file PATH` (or `--pin sha256-BASE64`) records the hub's trust with
  its entry; no hand-edited `hub.json`. Every client path to that hub uses
  it: checkpoint pushes, sync, the MCP server and docs, the read clients,
  the dashboard and team sessions. A re-add without the flag keeps it, an
  explicit one replaces it, and an unreadable CA file is refused, naming
  its path; a trust that cannot be loaded never falls back to the system
  roots or to skipping verification.
- **Hub tokens from a file or standard input.** `aimem hub add` and
  `aimem hub task-token` take the token with `--token-file PATH` (a file
  only you can read) or `--token-file -` (standard input), so no secret
  goes on a command line or into shell history. A trailing LF or CRLF is
  dropped; an unreadable, wider or multi-token file is refused, naming the
  source, never its content.
- **Identity and verified team context** (identity.v1):
  - The hub serves single-use identity proofs and aicrew's proof redemption.
  - `aimem identity` manages the aicrew peer, its credentials and team
    access profiles; `aimem identity proof` asks for a proof.
  - A request carrying `X-Aimem-Team-Context` is verified online through
    aicrew introspection, on every request, and served only under the
    linked team profile's live grant, never the member's personal grants.
    It is served only on the team routes. Every other route refuses it
    with `team_operation_unsupported`, and it is never served as a
    personal request.
  - `GET /v1/access/identity` in team mode is the context report: the
    session, the granted projects, `task_write: false` and
    `knowledge: read`.
- **Team conversations.**
  - `aimem team-session open|refresh|close|status` keeps a session file.
  - An `aimem mcp` started with `AIMEM_TEAM_SESSION` serves that one
    verified context only:
    - the task and epic reads;
    - the reservation tools;
    - the pilot knowledge reads;
    - `session_context`.
  - In a team conversation the capture hooks record nothing, and the
    session start injects only the checkout's handoff.
- **Task reservations** (reservation.v1), the single owner record of a
  task being worked:
  - Routes: claim, transfer, update, release and finalize, with status and
    receipt reads, under `/v1/projects/{p}/tasks/{task_id}/reservation`.
  - Each transition carries a revision, a fence and a request key, and
    returns a committed receipt. A retry replays it, and a lost reply is
    reconciled from the receipt.
  - Generic task writes cannot bypass a hold.
  - A claim requires every same-hub dependency to be readable and DONE.
  - MCP tools `task_reservation_*`, and `aimem reservation` for members:
    the body on standard input; exit codes 0, 3 (final), 4 (retryable)
    and 5 (outcome unknown).
- **Coordination** (coordination.v1). Every team transition other than a
  holder's update is backed by a single-use aicrew proof and verified
  against aicrew's coordination fact before it commits:
  - the offer, the worker's accepted attempt, the release of an offer
    never accepted or of stopped work, and the independent claim;
  - the acceptance for finalization, whose `evidence_digest` binds the
    exact delivery evidence the coordinator confirmed;
  - the fact's process pin, which must be the project's current process
    selection.
- **Operator recovery.**
  - `aimem reservation recover` releases or cancels a hold its holder
    cannot close, on aicrew stop evidence or an attestation. Every
    request is audited.
  - A recovery reader and receipt lookup serve the operator.
- **aicrew's read-only scope** (a `reservation.read` credential): a
  receipt by proof, a receipt by request key, and a hold's status with
  closure evidence (`closed_by`, `closing_fence`, `closed_at`).
- **Actionable refusals.**
  - Reservation and team refusals share one envelope: `{code, message,
    active_mode, denied_action?, active_role?, retryable, next_action,
    correlation_id}`.
  - Each refusal gives one next action, chosen by code, role and
    operation, and never advises another credential, a personal-mode retry
    or a bypass.
- **The first pilot's knowledge reads.** `recall_memory`, `list_docs` and
  `read_doc` (recall, the document list, a document's current revision)
  are served to ordinary user tokens:
  - in team mode, under the team profile's live grant;
  - personally, under the token's own direct or access-group grant.

  In both modes:
  - the personal store and group spaces are refused;
  - `?rev=` is refused, since a scoped caller reads the current revision
    only;
  - every other knowledge route stays refused.

  In team conversations and on the hub's `/mcp` the three tools use the
  caller's own authority and refuse any scope but the project.
- **`aimem hub credential [<name>] [--json]`** reports whether this
  installation holds an individual credential for a hub (`set` or `none`),
  and, when set, the hub's answer for it: `active` with its scope and user
  and token IDs, `refused`, or `unreachable`. It prints no part of any
  secret. aicrew's client bootstrap checks it before an invitation attempt.
- **OpenCode 2 support.**
  - The OpenCode plugin (`aimem.ts`) now loads on both OpenCode 1.x and
    2.x. OpenCode 2 rejects 1.x plugins, so the same file also carries a
    2.x implementation built on the new plugin API.
  - On OpenCode 2 it journals turns, failures and compaction markers, and
    adds the `AIMEM HANDOFF:` line to compaction summaries, as on 1.x.
  - OpenCode 2 accepts but ignores opencode.json `instructions`. For
    projects that list `docs/SESSION-STATE.md` there, the plugin adds the
    handoff to each model request itself.
  - OpenCode 2 has no toast API, so the context warning is given to the
    model instead of the user.
- **The license travels with every release.** `LICENSE` is attached as a
  release asset and listed in `SHA256SUMS`. The release notes end with the
  license URL and the `Required Notice:` lines, and the release workflow
  stops if `LICENSE` has none. The installers check only their own binary's
  line in `SHA256SUMS`, so they are unaffected.

### Removed

- **`docs/aimem.service`**, an early hand-written systemd user unit that
  nothing referenced. Its `ExecStart` pointed at a developer's local path,
  so following its instructions produced a broken unit. The installers
  (`install.sh`, `install-hub.sh`) write the real units.

### Upgrade notes

- **Schema migrations, one way.**
  - Each project database moves from schema 18 to 23: the reservation
    ledger, its receipts, dependency and coordination records.
  - The access database moves from 2 to 5: identity proofs, peers and
    their credentials, team profiles and grants.
  - A binary refuses a database newer than it understands, so a hub
    cannot be downgraded after it has run this release. Back up the state
    root first.
- **Existing tasks and tokens keep working.** Protected tasks of the
  legacy team runtime cannot be claimed as reservations. While a
  reservation holds a task, generic task edits of it are refused
  (`409`); the holder changes it through the reservation.
- **Ordinary user tokens gain three reads:** recall, the document list and
  a document's current revision, in projects they hold a live grant on.
  Read-only-scope tokens gain nothing. Legacy writer and admin tokens, the
  local socket and the personal stdio MCP are unchanged.
- **Reservation transitions obey the project's task switch.** On a project
  whose tasks are off, every reservation transition is refused with
  `tasks_disabled`, operator recovery included. Holds survive a switch off
  and back on unchanged.
- **Identity routes and team mode require TLS terminated by the hub
  itself** (`AIMEM_TLS_CERT`, `AIMEM_TLS_KEY`). Plain HTTP and a
  TLS-terminating proxy get `tls_required`, whatever forwarded headers
  claim, and the local socket serves neither.
- **Agent machines need the new binary as well as the hub.** The
  team-conversation MCP, `aimem team-session` and `aimem reservation` are
  client-side.
- **OpenCode 2 plugin:**
  - Re-run the user-level install (`install.sh user` / `install.ps1`) to
    refresh `~/.config/opencode/plugins/aimem.ts`; the previous copy does
    not load on OpenCode 2.
  - No config change is needed: the existing opencode.json wiring
    (`instructions`, `mcp.aimem`) works on both generations.
  - `AIMEM_AUTO_COMPACT` works on OpenCode 1.x only; OpenCode 2 plugins
    cannot request compaction. Use OpenCode 2's own `compaction` settings.
  - On the 1.x line the plugin now supports OpenCode 1.18.0 or newer.
    Releases before 1.14 cannot load it at all. They call every plugin
    export as a function and fail on the default object that OpenCode 2
    requires, and OpenCode itself stops with "Unexpected error" (observed
    on 1.1.4).
  - The user-level installers (`install.sh`, `install.ps1`, and so the
    one-liners) check `opencode --version`. Below 1.18 they keep the
    installed plugin and print a warning instead of replacing it: upgrade
    OpenCode, then re-run the install.

### Configuration for an aicrew team

Nothing here is on by default: a hub without it serves no team request.
Run the `aimem identity` commands against the hub's TLS listener with a
hub-admin token file (`--hub https://HOST:PORT --admin-token-file PATH`).

1. **Register aicrew as the identity peer.**
   `aimem identity peer register SERVICE --endpoint URL` with
   `--peer-trust-dns` or `--peer-trust-pin`. `URL` is aicrew's
   `/v1/crew/introspect` route.
2. **Give the hub its outbound introspection credential.** aicrew issues
   it. Put it in a private file and name that file in
   `AIMEM_INTROSPECTION_TOKEN_FILE` for the hub service. Verify with
   `aimem identity peer check SERVICE`.
3. **Issue aicrew's two credentials** with
   `aimem identity cred issue SERVICE --expires ... --secret-file PATH`:
   - one with `--operation identity.redeem` (the default) for proof
     redemption;
   - one with `--operation reservation.read` for the read-only
     reservation scope.

   Each bearer is written once to its secret file. Deliver it to aicrew's
   protected storage, then delete the file.
4. **Create the team's access profile and grant it the pilot project:**
   `aimem identity team create SERVICE TEAM`, then
   `aimem identity team grant SERVICE TEAM PROJECT`. A team session reads
   only the projects its profile is granted, checked live on every
   request.
5. **Give each member a user-scoped token**
   (`aimem access token-issue-user USER LABEL EXPIRY`), linked to their
   aicrew membership through a single-use `aimem identity proof`, which
   aicrew's client drives. A project-scoped or read-only token cannot
   enter team mode. When the hub's certificate is not in the system roots,
   each member records its CA or pin with the hub entry
   (`aimem hub add NAME URL TOKEN --ca-file PATH` or `--pin`).
6. **Serve TLS from the hub itself** (`AIMEM_TLS_CERT`, `AIMEM_TLS_KEY`).
   Team mode refuses TLS terminated by a proxy.
7. **On the pilot project:**
   - enable tasks (`aimem tasks on -p PROJECT` on the hub host);
   - select its process
     (`aimem process select REPO COMMIT MANIFEST -p PROJECT`): a
     coordinated claim needs the process pin.

### Lockstep with aicrew

A coordinated finalize now requires `evidence_digest` on aicrew's
`accepted_for_finalization` fact. This was the last in-place amendment of
coordination.v1 before the pilot.

- **Newer aimem, older aicrew:** the aicrew fact lacks the digest, so
  aimem refuses it as the wrong shape (`context_unavailable`) and applies
  nothing.
- **Older aimem, newer aicrew:** aimem refuses aicrew's added field.

Deploy this aimem together with an aicrew that sends the digest, or deploy
aicrew first. Every other transition is unaffected.

## [0.7.3] — 2026-09-24

Portable team context: a member joining from any project's checkout now
receives the team guidance and the project's selected process through MCP,
with an explicit readiness report, instead of being sent to a playbook file
that exists only in an aimem checkout. A worker whose context is missing is
announced unavailable and does not start, continue or resume work; an
accepted attempt keeps the process version it was accepted under. The
`/join_team` and `/resume_team` entry points are regenerated to use all of
it. A hub that refuses the checkout's credential is no longer mistaken for
an offline one. Includes PR #102-#108.

### Upgrade notes

- No schema change and no new hub route; hubs on v0.7.1 or later remain
  compatible. Upgrading a hub adds `team_context` to its MCP endpoint;
  nothing in the member flow needs that.
- Upgrade every participating agent machine to v0.7.3. The new entry points
  stop with an upgrade-and-restart message on an older `aimem mcp`.
  Then, in each member checkout, run `aimem teams commands .` (it also
  refreshes the Codex prompts under `~/.codex` when that directory exists)
  and restart the agent clients so their MCP processes load the new binary.
- Select the project's process before a team starts work: with tasks on and
  no process selected, workers are never ready and are announced
  unavailable.
- Upgrade between attempts, not during one. The process version of an
  accepted attempt is recorded only by the checkout that accepted it with
  this release; an attempt accepted before the upgrade, through the hub
  endpoint or from another checkout has no record, so its worker is not
  ready when it resumes and a running attempt is blocked, with no
  automatic resume.
- Missing context blocks running work, including a temporary outage, and a
  blocked attempt stays blocked until the coordinator answers. Blocking an
  attempt is a coordination record: it does not stop a process on the
  worker's machine.
- Real-client validation (Claude Code, Codex and OpenCode on Windows, Linux
  and macOS) is still pending; the release is covered by fixture tests
  through the real local MCP only. See the
  [v0.7.3 rollout and pilot checklist](https://github.com/BlackVS/aimem/blob/master/docs/TEAM-ROLLOUT-0.7.3.md).

### Added

- Readiness in `team_setup` and `team_continue` (and `aimem teams setup` /
  `continue`): for a verified session the report carries a `readiness`
  object (membership, role guidance, project process, and execution, which
  is always `not_verified` because nothing here can observe the agent's own
  shell or runner) and `ready_for_work`. The role's complete guidance and
  the complete selected project process are delivered in the same result:
  as their own MCP text blocks after the unchanged JSON report, printed
  after the CLI report, under `delivered` in `--json`, each ending with its
  terminator. A changed guidance digest since the last delivery is
  reported. Delivery is not recorded as acknowledgement.
- A worker that is not ready no longer only lists the attempt the hub holds
  for it: `team_setup` and `team_continue` decline an `OFFERED` attempt
  (including one that raced the join) with the readiness reason, block a
  `RUNNING` one with the missing context (reading the task's current
  revision; the attempt stays reserved), leave `BLOCKED` as it is, and send
  nothing for `STOP_REQUESTED`, `STOPPED` or `SUBMITTED`; a stop is never
  acknowledged for the worker. Each write is recorded with its retry key
  and exact content before it is sent, repeated identically only while the
  attempt is unchanged, and never replayed across a new session generation
  or once the worker is ready. The reserved attempt's next step no longer
  tells a worker that is not ready to accept its offer.
- An accepted attempt keeps the process version it was accepted under:
  `team_accept` on the checkout-bound local MCP and `aimem teams accept`
  record the attempt's exact process commit and manifest and the team
  guidance digest in the checkout's nonsecret team state before sending
  the accept, and a retry reuses that record. `team_setup`, `team_continue`
  and `process_context` then deliver that exact version, marked PINNED and
  with the usual live checks, for as long as the attempt is reserved; a
  newer project selection is named but applies to new work only. An
  accepted attempt whose version was not recorded here or cannot be
  recovered is not ready (a `RUNNING` one is blocked); none is assumed.
  A worker run that cannot read its reserved attempt delivers no project
  process and is not ready, since the version that applies is unknown.

### Changed

- The generated entry points stop on a `blocked` report even when context
  blocks are attached (a coordinator whose inbox read failed after its
  context was delivered): attached context does not authorize proceeding.
- The generated `/join_team` and `/resume_team` entry points (every client:
  Claude Code, OpenCode, Codex skills and prompts; refreshed by `aimem
  teams commands` and by every `aimem teams setup`) use the delivered
  context instead of `docs/TEAM-PLAYBOOKS.md`, a path that exists only in
  an aimem checkout. Step 0 also requires `team_context` and
  `process_context`: when the server lacks one, the agent tells the user to
  upgrade aimem and restart the client and stops, with no shell fallback.
  The agent reads `readiness` before any role step, checks each delivered
  block's terminator against the readiness version and digest, re-reads a
  cut or stale block with `team_context` or `process_context` and treats
  itself as not ready until it holds both complete, follows the report's
  next steps where they differ from the entry point, heartbeats `available`
  only while ready, never resumes a blocked attempt because readiness came
  back, and never infers its own execution environment from the MCP server.
  The Claude Code skills pre-approve the two read tools. The `team_setup`
  next steps name the delivered guidance and `team_context` sections
  instead of the repository path.
- `team_accept` from a checkout (the local MCP tool and `aimem teams
  accept`) is refused locally, with nothing sent, when the process version
  cannot be recorded: no saved membership for the session in the request,
  or a project process that is not ready. An attempt accepted before this
  release, or through the hub endpoint, has no record: `team_continue`
  reports it as not ready and blocks it if it is running, so upgrade
  members between attempts.
- A worker whose role guidance or project process is not ready is now
  announced `unavailable` by `team_setup` and `team_continue`, instead of
  `available`, so the hub neither offers it work nor lets it accept any. In
  a project with tasks on but no selected process, workers are therefore
  never ready: select the process (`aimem process select` on the hub host)
  before a team starts work. A coordinator that is not ready is told to
  issue no offers. The heartbeat failure message now names the
  availability that was sent.

- `process_context` on the checkout-bound local MCP: the project's selected
  process as one complete unit (what `aimem process show --full` prints)
  or one template by kind, read with the checkout's own credential and no
  fallback, from the hub's selection and this machine's exact-commit cache
  or Git at that commit. It takes an optional template kind and nothing
  else (no path, URL, repository, commit or project), is neither listed nor
  served by the hub endpoint, and ends every delivery with a terminator
  naming project, commit, manifest and the SHA-256 of the text. A unit over
  32 KiB is refused whole. It delivers in state `ready`, or `last_observed`
  (hub unreachable; the exact cached commit of the last observed selection,
  marked as such); the other states are errors naming the state, cause and
  fix: `disabled`, `not_selected`, `denied`, `unavailable`, `too_large`. The states come from a typed
  `processctx.Load`; the session-start hook, `aimem process show` and
  `team_setup` keep their text. `team_setup` and `team_continue` deliver
  the same unit with their readiness report (above).

- Team guidance built into the binary, for agents without an aimem
  checkout or a working shell: the team playbooks and request templates
  are embedded from their canonical files in `docs/` (no copy), split into
  sections with stable ids, and served with the unit's build version,
  protocol compatibility and a SHA-256 digest over the manifest and every
  section. The `team_context` MCP tool, on the local and the hub endpoint
  for any caller the endpoint already admits, returns a role's complete
  required set (`role`), one section (`section`) or the index; it needs no
  session, checkout, project grant, network or shell, changes nothing, and
  takes no path, URL or command. `aimem teams context` is the same read on
  the command line. Every read ends with a terminator line so a result the
  client cut is recognizable. The build fails when a section exceeds
  16 KiB, a role's set 32 KiB or the unit 128 KiB, when a heading has no
  stable id, or when a relative link neither resolves inside the unit nor
  is listed as informative. `team_setup` and `team_continue` deliver the
  role's set with their readiness report (above);
  [design](https://github.com/BlackVS/aimem/blob/master/docs/DESIGN-portable-team-context.md).

### Fixed

- A hub that refuses the checkout's credential (HTTP 401 or 403) no longer
  makes the session-start process context fall back to the last observed
  selection and its cached handbook, as if the hub were offline: the hook
  now reports the refusal and uses nothing cached. Only a hub that cannot
  be reached (a transport failure, or a gateway answering 502, 503 or 504)
  lets the last observed selection stand in, as before; any other hub
  error is reported as unavailable.

## [0.7.2] — 2026-09-23

Team join and resume now use the local MCP process, so agents can use
their existing checkout credentials even when shell commands run under
a different sandbox account. Includes PR #99 and PR #100.

### Upgrade notes

- No schema change or new hub route; v0.7.1 hubs remain compatible.
- Upgrade participating agent machines to v0.7.2, run `aimem teams commands .`
  in each member checkout, and restart agent clients so their MCP processes
  load the new binary. Existing project tokens do not need replacing.
- Live Windows, Linux and macOS pilot validation remains pending. This
  release does not fix client-specific shell-runner failures.

### Added

- Team onboarding over the checkout-bound local MCP server: `team_setup`
  and `team_continue` run the same code and saved state as `aimem teams
  setup` and `continue` from the `aimem mcp` process the client starts in
  the checkout as the credential's owner, so a shell the client sandboxes
  under another account is not needed. They take the team, role, a declared
  profile and explicit recovery choices, no token, checkout or command;
  report HEAD but never probe the working tree; write no integration files
  unless asked (`repair_integration`); and are absent from the hub's MCP
  endpoint. The `/join_team` and `/resume_team` entry points call them and
  stop with an upgrade-and-restart message when an older `aimem mcp` does
  not list them, never falling back to a shell command.
  [Design](docs/DESIGN-team-onboarding-mcp.md); step-by-step
  [team quickstart](docs/TEAM-QUICKSTART.md).

### Changed

- The session-start process bootstrap moved into `internal/processctx`,
  shared by the CLI and the MCP facade; `aimem session-start`, `aimem
  process show` and `aimem teams setup` behave as before.
- `team_leave` through the stdio MCP facade clears the saved membership of
  the checkout the facade is bound to (before: the process working
  directory).

- Team onboarding runs on one shared core (`internal/teamsetup`): `aimem
  teams setup` and `aimem teams continue` are now shells over `Run` and
  `Continue`, which take the checkout, state root, hub session caller and
  probes from the caller and nothing else. This is the first step of
  [checkout-bound onboarding over local MCP](docs/DESIGN-team-onboarding-mcp.md);
  CLI behavior, reports, saved state and retry keys are unchanged, and the
  JSON report gains `run_as` (the OS account the run held the credential as).
- Credential failures are classified (`taskcred.Classify`): a credential
  this process cannot read or decrypt is reported as belonging to another OS
  account, with the fix pointing at the owner-context path (the checkout's
  local MCP process) rather than at replacing the token; only a malformed or
  rebound credential is told outright to run `aimem task-token set`, and a
  missing one is reported with the state root and account the process runs
  as, since another account's state root looks the same as nothing installed.

## [0.7.1] — 2026-09-23

One-command team onboarding for the pilot clients: `aimem teams setup`
verifies a checkout and joins or reconciles a team session, `/join_team`
and `/resume_team` entry points for Claude Code, OpenCode and Codex are
rendered from one source, members list their own teams before joining,
`aimem teams continue` restores a member's duties after a restart, and
`aimem teams provision` creates a team and its members on the hub host
without hand-written JSON.

### Data integrity

- **No schema change.** The project schema stays at 18 and the access
  database at 2; a hub or client on 0.7.0 opens the same databases. Upgrade
  the hub before the agent clients: `GET /v1/projects/{p}/teams/mine` is a
  new route, and a 0.7.1 client on a 0.7.0 hub reports the enrollment check
  as unavailable and lets the join decide as before. Restart agent sessions
  after upgrading a client: a running `aimem mcp` keeps the old binary and
  does not show `team_list` until it restarts.

### Added

- `aimem teams provision create PROJECT --team NAME --coordinator USER
  --expiry RFC3339` and `aimem teams provision add PROJECT --team NAME|ID
  --member USER --role worker|coordinator --expiry RFC3339`: the guided
  operator path on the hub host, replacing hand-written team JSON and setup
  scripts. Each run resolves the user by exact name or ID (`--create-user`
  for a new one), sets the project grant, creates the team with its first
  coordinator or adds the member to the existing enrollment at the read
  revision (one retry on a conflict; unrelated enrollment kept; a worker
  request never removes a coordinator flag), and issues one project-scoped
  token labelled `team-<team>-<user>` whose secret is shown once at the end
  or written to `--secret-file` (new file, 0600). Every step is reported as
  existing or created; reruns duplicate nothing and never reissue a live
  token with the same label (one that cannot authorize this project, such
  as another project's, is refused as a label collision); a disabled user
  is refused by name or ID before anything is granted; `--no-token` enrolls
  a member that has one.
  `aimem teams setup` prints these commands as its operator handoff.

- `aimem teams continue [TEAM] [--fence] [--json]` and the `/resume_team`
  entry points (Claude Code skill, OpenCode command, Codex skill and home
  prompt, rendered by `aimem teams commands` like `/join_team`): after a
  client restart the saved membership is verified or resumed (persisted
  retry key; a live session is only verified, `--fence` resumes it) and the
  duties the hub holds are reported: the reserved attempt with its
  assignment title and state mapped to the next protocol step, a
  reconciliation line (HEAD against the base commit recorded at the last
  verification, uncommitted changes, surviving processes, retry only with
  the original key), the unacknowledged inbox listed at cursor 0 with the
  next cursor and nothing acknowledged, and the roster. It never joins: a
  membership that ended is reported and `/join_team` is the way back in.
  `aimem teams setup` shares the richer role entry. The saved membership
  state moved to `internal/teamstate` and records the base commit; an
  explicit `team_leave` through the stdio MCP facade now clears it like the
  CLI leave does, so a closed handle after a leave is told apart from a
  stale one.

- Members list their own teams before joining: `GET /v1/projects/{p}/teams/mine`
  (ordinary write token, current grant, tasks enabled; read only, no session,
  nothing recorded, other members not disclosed) returns the teams enrolling
  the caller with `coordinator` (may take the slot) and `coordinator_active`;
  exposed as the `team_list` MCP tool and `aimem teams mine PROJECT`. `aimem
  teams setup` uses it to report "not enrolled", "enrolled elsewhere" (naming
  those teams) and "enrolled but not coordinator-eligible" before the join,
  each with the operator handoff; on an older hub it says so and the join
  decides as before. New route: requires a hub upgrade to be reachable.

- `/join_team TEAM [worker|coordinator]` entry points for Claude Code
  (`.claude/skills/join_team/SKILL.md`), OpenCode
  (`.opencode/commands/join_team.md`) and Codex (`.agents/skills/join-team/
  SKILL.md`, mentioned as `$join-team`, plus `~/.codex/prompts/join_team.md`
  for `/prompts:join_team` when a Codex home exists). One text, rendered by
  the binary per client and written as managed files by the new `aimem
  teams commands [DIR] [--check]`, by the installers' project mode, and by
  every `aimem teams setup` run; a file without the managed marker is never
  touched. The text has the agent declare its platform and only a
  runtime-reported model, run `aimem teams setup --json`, stop on a blocked
  report, and enter the role per the playbooks.

- `aimem teams setup` checks the checkout's client integration before
  joining and repairs only what aimem owns: `docs/SESSION-STATE.md`, the
  `SessionStart` handoff hook in `.claude/settings.json` and
  `.codex/hooks.json` (either installer spelling counts), `mcpServers.aimem`
  in `.mcp.json`, and the handoff instruction plus `mcp.aimem` in
  `opencode.json`. Missing entries are added in the installers' shapes
  (BOM-free, other keys kept); an entry that differs is reported, never
  replaced; an unreadable file is never overwritten; project-level `Stop`,
  `StopFailure` or `PreCompact` hooks block the run (`--allow-project-stop-hooks`
  overrides); `--no-repair` reports only. The report also lists the agent
  clients on PATH (`--client-versions` adds their versions) and, per client,
  where each skill the selected process requires is found (a directory with
  `SKILL.md` in a location that client reads) or that it is NOT FOUND.
  New package `internal/wiring`.

- `aimem teams setup TEAM <worker|coordinator>`: verified team onboarding
  from a configured checkout in one command. It checks the strict project
  binding and the selected credential (no fallback), the credential's
  identity (ordinary user, scope, current write grant, tasks enabled), the
  hub version and team protocol, the selected process and its required
  skills, and the Git base commit; then it joins the team or recognizes the
  session the checkout already holds, and ends in the role entry (roster for
  a coordinator; availability, reserved attempt and one bounded inbox read
  for a worker). Nonsecret session state lives under the state root in
  `team-sessions/`, bound to checkout, project, hub, URL and token ID, so a
  repeated run verifies instead of joining twice, a suspect session is
  resumed (`--resume` forces it, `--new-session` discards the handle), a
  stale handle is reported rather than taken over, and an unconfirmed join
  or resume replays with its original key. Refusals map to the exact fix,
  including a bounded operator handoff for a missing grant, team or
  enrollment. `--json` prints the report for command wrappers.
  (`mcp.TeamRequestIn` exposes the same credential path with raw hub
  responses; the request builders were split from the MCP forwarders.)

### Docs

- README and INSTALL-CLIENT: explain the empty-body failure of the Windows
  one-liner (`irm` returning an empty string) and document running
  `install.ps1` / `install.sh project` from a checkout, the path that
  skips the download and wires further projects once aimem is installed.

## [0.7.0] — 2026-09-22

The agent-team coordination protocol for a manual pilot: registration and
roster, durable messaging, fenced assignments, execution and results,
coordinator handoff, operator recovery and token replacement, lifecycle
inbox delivery, audit export, playbooks with validated templates, and a
scripted rehearsal of the pilot scenarios. The entries below are in the
order they landed; where an earlier entry says a capability "remains
deferred", a later entry in this same release delivers it.

### Data integrity

- **Five project schema bumps since 0.6.0: 14 (team and audit tables), 15
  (team sessions), 16 (durable team messages and inboxes), 17 (exclusive
  assignments and managed-task protection) and 18 (managed-task lifecycle
  flag).** Each step adds tables, indexes or one column and rewrites no
  existing rows, but a database opened by this build is refused by older
  builds. Back up the hub's state directory before upgrading and keep the
  previous binary for a rollback from that backup. The access database
  schema stays at 2.
- **Upgrade the hub before any agent client** that will join a team: the
  team, message, assignment and audit routes exist only on this build, and
  clients refuse to emulate them through generic task writes. A session must
  restart to see the new MCP team tools.

### Added

- Team protocol rehearsal: a scripted fixture drives a coordinator and two
  workers as three principals through the pilot scenarios (collision, restart,
  admin handoff, token revocation and replacement, duplicate commands,
  cross-project denial, legacy mutation, integration-base change, operator
  recovery) over the real MCP wire and admin routes on an isolated hub and
  checks the audit export; `docs/TEAM-REHEARSAL.md` records what it proves
  and what the manual pilot must still cover.

- Team playbooks: coordinator and worker guidance for joining, waiting,
  assignment choice with recorded rationale, evidence-backed asynchronous
  question resolution, human escalation, results and review
  (`docs/TEAM-PLAYBOOKS.md`), with request templates under
  `docs/examples/team` that a test drives through the hub's validators.
  The escalation expiry fallback names the hub's release sequence for
  accepted work (cancel, stopped, close-stop); decline stays for offers.

- Team audit timeline and export: the admin events page accepts session, task,
  attempt, operation and time-range filters, and a new admin export route
  streams JSONL pages of accepted events and message metadata (delivery and
  acknowledgement per recipient; bodies opt-in) at one snapshot with a schema
  header and completion marker; `aimem teams export` follows the pages.
  Unknown query parameters on the audit routes are now refused.

- Team token replacement: an admin route and operator CLI command rebind a
  session to a replacement token of the same user after recorded
  reconciliation; the generation advances, a reserved attempt follows as on
  resume, the old credential can use no handle and its receipts never replay.
  OpenAPI wording no longer promises inbox delivery for edit and finalize.

- Team lifecycle inbox delivery: every assignment transition and coordinator
  handoff writes a hub-authored `lifecycle` message into the counterpart
  sessions' inbox in the same transaction, with the existing delivery and
  acknowledgement semantics; clients cannot forge one. Responses now
  advertise `workflow_ready:true`; that describes the protocol, not a pilot.
  Handoff lifecycle messages name the acting session and the successor
  separately, and the OpenAPI team route descriptions state the same
  readiness contract.

- Team CLI and MCP parity: `team_offer`, `team_assignment`, `team_reserved`,
  accept/decline/withdraw, block/resume-work/cancel/stopped/close-stop,
  submit/review, handoff, edit and finalize as MCP tools and `aimem teams`
  agent commands bridging to the HTTP routes with the checkout credential;
  operator `aimem teams recover` and `aimem teams unmanage`.

- Team management HTTP routes: coordinator handoff (current coordinator, or
  admin with reconciliation), managed-task edit and finalize for the
  coordinator, and admin-only recover and unmanage, pinned in OpenAPI with
  their roles. Session-scoped assignment reads now refuse malformed query
  encodings. CLI/MCP execution tools and inbox lifecycle delivery remain
  deferred; responses still advertise `workflow_ready:false`.

- Team execution HTTP routes: reserved-attempt read, block/resume-work,
  cancel/stopped/close-stop, submit and review under the assignment routes'
  ordinary-token authority, pinned in OpenAPI. Handoff, edit, finalize,
  recovery and unmanage routes, CLI/MCP execution tools and inbox lifecycle
  delivery remain deferred; responses still advertise `workflow_ready:false`.

- **Project schema 18:** managed-task lifecycle storage. The coordinator edits
  managed task content under revision checks between attempts and finalizes an
  accepted attempt's task to DONE only with recorded merge/delivery evidence;
  an operator releases a task from team management with an audited unmanage,
  after which generic writes work again and a later offer manages it afresh.
  The migration adds one flag column; older binaries refuse schema 18. Public
  edit/finalize/unmanage commands remain deferred.

- Coordinator handoff storage: the current coordinator, or an admin with
  recorded reconciliation after a loss, transfers the slot to an active
  designated session with no reserved attempt in one transaction; the old
  handle is stale, existing attempts survive, and one audit event records the
  transfer. Public handoff commands and token replacement remain deferred.

- Worker session rebinding storage: a worker resume carries its reserved
  attempt to the new session generation in one transaction, with bounded rebind
  history, a correlated audit event and a reserved-attempt read. Offers, leave
  and coordinator resume are unchanged; public exposure of the read is deferred.

- Operator recovery storage: reconciled forced closure of abandoned execution,
  guarded by task and session/coordinator generations, with immutable evidence
  and atomic requeue. Public recovery commands and process control remain deferred.

- Cooperative team work-control storage: worker block/resume, coordinator stop
  request, worker acknowledgement and coordinator closure. Reservations remain
  held through STOPPED; only closure requeues the managed task. Public commands,
  forced recovery and process control remain deferred.

- Team result storage: immutable repository candidates, coordinator acceptance
  or return for a new offer, and transactional task/history/audit/retry updates.
  Submission retains reservations; acceptance leaves the task in REVIEW for
  delivery gates. HTTP/CLI/MCP result operations and recovery remain deferred.

- Team assignment HTTP primitives: offer/read/accept/decline/withdraw with live
  coordinator and worker authorization. These expose the schema 17 foundation;
  result/recovery operations and the full MCP/CLI execution workflow are deferred.

- **Project schema 17:** internal exclusive team offers, worker acceptance,
  decline/withdraw and persistent managed-task protection. Task reads expose
  derived coordination; generic edits/archive cannot bypass ownership, including
  as admin. HTTP assignment commands and the full agent workflow remain deferred.

- Team messaging through HTTP, CLI and MCP: typed messages, team-visible history,
  routed inboxes with bounded waits, explicit acknowledgements and retry receipts.
  Current access and session generation are checked while waiting. Messages do
  not assign work; execution assignments remain a later increment.

- **Project schema 16:** internal durable team messages, snapshotted recipient
  inboxes and explicit acknowledgements. Retry receipts, generation checks and
  audit events commit atomically. This storage foundation does not yet expose
  agent messaging through HTTP, CLI or MCP, or assign tasks.
- Agent team registration through HTTP, CLI and MCP: join by exact name or ID,
  inspect the roster, update declared profiles, heartbeat, resume and leave.
  Every operation checks current ordinary write-token scope, grants and team
  enrollment. Public session views omit access identity bindings. Workers get
  waiting instructions; messaging and assignments remain unavailable.
- **Project schema 15:** durable team-session storage with coordinator exclusion,
  generation fencing, profile revisions, liveness observations and atomic audit.
  This is the storage foundation for the session interfaces above.
- Administrator team setup: `aimem teams` and admin-only HTTP routes create,
  inspect and replace project-bound team configuration and user enrollment.
  Revision checks, retry receipts and atomic audit events preserve configuration
  history. Team-bearing projects cannot be dropped or merged; rename preserves
  their identity. Agent sessions and task assignments follow in later increments.
- **Project schema 14:** additive team and audit tables. Back up full project
  state, including access identities, before upgrading. Older binaries refuse
  upgraded databases; rollback requires restoring the pre-upgrade state as well
  as the old binary. No release or deployment is implied by this entry.

### Fixed

- The task page exposes the selected epic's objective, status and target
  through an expandable View epic panel above its filtered list or board.
  The epic selector has its own row so long titles do not change its position.
- The task-page project picker lists only projects with Kanban enabled,
  including empty boards ready for their first task. General project lists
  and direct links to tasks in disabled projects remain available.

## [0.6.0] — 2026-09-21

### Data integrity

- **Access database schema 2:** ordinary tokens gain an explicit scope.
  Existing project tokens stay project-scoped and existing read-only tokens
  stay read-only; no migration broadens access. Older binaries refuse the
  upgraded access database. Back up the hub state before upgrading;
  project database schema remains 13.
- **Upgrade every participating agent client** before relying on local
  task-token overrides: older clients ignore the nonsecret marker and
  continue using the per-hub credential. Each clone/worktree needs its own
  local credential setup. Hub authorization remains authoritative.

### Added

- **Repository-local task credentials:** `aimem task-token set` reads a
  project token from stdin and adds only a nonsecret requirement marker to
  `.aimem.json`. The credential stays in a protected per-user store, bound
  to checkout/project/hub; it overrides the per-hub task token without
  fallback on errors. `show-source` reveals no secret; `clear` explicitly
  restores per-hub selection. MCP calls and process bootstrap honor the
  requirement. See [Task credentials](docs/TASK-CREDENTIALS.md).

- **User-scoped task tokens:** `aimem access token-issue-user <user-id>
  <label> <expiry-RFC3339>` issues a token that follows the user's current
  direct/group project grants. Grant changes take effect without reissuing
  it. Existing `token-issue` syntax still issues project-scoped or read-only
  tokens. The admin API accepts `scope: user|project|read-only`, preserving
  legacy semantics when omitted. Identity and task/epic/comment writes use
  one live authorization check, including in-process MCP mutations.

### Changed

- **Kanban onboarding documentation:** a full quickstart covers Debian
  service-user setup, project enablement, user and project token issuance,
  per-hub credentials, checkout-local overrides and process selection.
  The roadmap separates merged implementation from release/rollout gates
  and describes current task pickup plus planned priority/complexity work.

- **Installers upgrade stale installs:** `boot.sh` / `boot.ps1` now replace
  an installed aimem that is older than the release being fetched. Same or
  newer versions are still left alone; `AIMEM_REINSTALL=1` still forces a
  refresh of a current install.

## [0.5.0] — 2026-09-14

### Data integrity

- **Two schema bumps since 0.4.0 (v12 epics, v13 typed references), and
  the v13 step rewrites stored task data in place.** Back up the hub's
  state directory before upgrading: a database opened by this build is
  refused by older builds, and the reference rewrite (task bodies, history
  and retry receipts) has no reverse migration. Details under Changed and
  Added below.

### Changed

- **Typed references (schema v13): `candidate_refs` and `evidence_refs`
  are objects, not strings.** Each reference is `{kind, ref, note?,
  scope?}` with kind one of `task` (a task id), `doc` (a document name),
  `record` (`<collection>/<record id>`), `commit`, `pr`, `ci`, `url` (an
  http(s) URL naming the service and the target — a bare number or hash
  is refused) and `text` (free text), so the board can link and the
  agents can check what a reference points at. This is a pre-1.0 break
  with a migration, not a dual contract: on upgrade every stored string
  reference — in current tasks, history and saved retry results — becomes
  `url` when it is a valid http(s) URL and `text` otherwise, with its
  exact content and never a guessed target, and every task retry receipt's
  digest is recomputed from its saved result, so a request committed
  before the upgrade still replays as its typed retry. A write that still
  sends strings is refused with 400 naming the new shape; old readers
  receive the typed form. The task page renders links only for http(s)
  URLs of the external kinds and for task ids, and edits references one
  per line as `kind ref | note` (`kind scope:ref` for a doc or record in
  another project or group). Schema bump: a database opened by this
  build is refused by older builds, and the rewrite of task bodies,
  history and receipts is in place and one-way: back up the database
  before upgrading.
- **Ordinary tokens may list projects; the task page shows every
  credential a project picker.** `GET /v1/projects` is now within an
  ordinary token's surface, read only, returning the ordinary projects
  only (the user memory store and the knowledge groups are filtered out
  for it; legacy writer and admin credentials receive every id as
  before). The `/tasks` page therefore offers the same drop-down to an
  ordinary token that admins had, instead of a free-text project field;
  the field stays as the fallback if the listing fails. Creating and
  deleting projects remain admin actions on the console.

### Added

- **Epics (schema v12): the grouping above tasks.** An `epics` table beside
  `tasks` with its own history — id, title, objective, state OPEN or
  RETIRED, the release or milestone it targets, revision — written through
  the same receipt-backed, revision-checked mutation as tasks. A task
  carries an optional `epic`, checked inside its own write transaction to
  be an OPEN epic of the same project; an assignment a task already has
  survives the epic's retirement, so links and history keep resolving, and
  ids are never reused. Routes `GET/POST /v1/projects/{p}/epics` and
  `GET/PUT /v1/projects/{p}/epics/{e}` on the ordinary surface (writes
  authorized like task writes), the `epic` filter on the task list, MCP
  tools `list_epics`, `get_epic`, `create_epic`, `update_epic` and the
  `epic` argument of `list_tasks`, an epic filter and labels on the task
  page's list and board and an epic field on the task form. Also the
  identity directory, `GET /v1/access/directory`: id, kind, name and
  enabled of every user and group, what the page labels assignees with.
  Schema bump: a database opened by this build is refused by older builds.
- **A project's process documents come from Git at a pinned commit; the
  session start injects them.** An admin selects, per project, the
  repository, commit and manifest that hold the handbook, the checklists
  gating READY and DONE and the task templates (`aimem process select
  <repo> <commit> <manifest> [--ref <branch>] [--expect <commit>]` on the
  hub host, or `PUT /v1/projects/{p}/process`, with a compare-and-swap on
  the previous commit and the history retained); the hub stores the
  reference only. Every credential may read the selection. On a machine,
  `aimem process show` — and the session-start hook, when the project's
  tasks are on — fetches the files with the machine's own Git access (by
  full hash, or by the ref with the hash verified) into a per-commit cache
  promoted only when complete, and injects one bounded unit: the signal
  that tasks are on and which tools exist, the process set's identity,
  the required skills with whether this machine has them, the handbook
  and the checklists. Unavailable, denied and unreachable are reported as
  such; an unreachable hub falls back to the selection as last observed
  with a warning; a unit over the manifest's budget is not injected and
  says how to read it. Nothing is written into the repository.
- **Tasks are enabled per project, by an admin.** A project's tasks are
  on only when an admin has switched them on: through the console's
  project menu, the admin API (`PUT /v1/projects/{p}/meta/tasks` with
  `on`/`off`), or `aimem tasks on|off -p <project>` on the hub host. Every
  task mutation — create, update, comment — in a project whose tasks are
  off is refused with 403 for every credential, the local operator and
  admin tokens included; reads stay. On upgrade the hub switches on every
  project that already holds a task (archived included), once: the setting
  is only ever written where unset, so a later admin "off" survives
  restarts, and a project created afterwards stays off until switched on.
  The identity route answers `tasks_enabled` for a named project to every
  credential; the task page says when a project's tasks are off instead
  of offering a create or a drag; the stdio MCP facade asks the hub once
  at session start and hides the task tools (refusing them by name) when
  the project is off, lists them when it is on or when the hub could not
  be asked, and says "Kanban availability changed for this project.
  Restart the session to refresh its tools and process context" once if
  the hub turns a session that started on away.

### Fixed

- **Task page: a rejected stored token is named as the remembered one.** A
  token left in the browser by an earlier visit that the hub no longer
  accepts produced "That token was rejected", which read as if the user
  had just typed a bad one. The gate now says the token remembered in this
  browser from an earlier visit was rejected and asks for a current one; a
  token the user just typed keeps the plain message.

## [0.4.0] — 2026-09-14

### Added

- **Kanban board on the task page (stage 3, second increment).** The
  `/tasks` page gains a list/board toggle (`/tasks?project=<id>&view=board`,
  remembered in the browser): one column per state, the active tasks as
  cards (archived excluded; the first 500, the list pages through the rest),
  each card opening its task. Dropping a card on a column — or, from the
  keyboard, its "move to" select — is the page's ordinary write: the task is
  read fresh, its content replaced with the new state under that revision
  and a retry key, leaving a terminal state un-archives; a revision conflict
  refreshes the board and says nothing was overwritten. Cards drag only
  when the credential may write in the project; everyone else gets a
  read-only board. Also: a late comment submission no longer releases the
  submit button while another view's submission is pending.
- **Task page, stage 3 of the Kanban work (first increment).** `GET /tasks`
  serves a task list / detail / discussion page: static chrome like the
  console, holding no data, asking for a token in the browser. An
  ordinary project token works and sees exactly what the task service
  allows it (admin and writer credentials pick a project from a list; an
  ordinary token types its project id). List with state filter and
  archived toggle, paged; detail with the prose fields rendered as safe
  Markdown (escaped first), history and paged discussion. Create, edit
  (full replacement under expected revision) and a state selector that is
  the same CAS update an agent makes: a revision conflict shows the
  current task beside the attempt with "reload" or "reapply", never a
  silent overwrite; every write is retry-safe (one idempotency key per
  open form); copy-link actions for the task, its JSON and each comment
  (`/tasks?task=<id>[&comment=<id>]`; `/admin?task=<id>` forwards in the
  browser). The console keeps its setup-and-maintenance role and merely
  links to the page. Both pages now also refuse framing, form posts and
  base overrides in their CSP.
- **Task service over HTTP and MCP, stage 2 of the Kanban work.** The
  storage from stage 1 is now reachable: `GET/POST /v1/projects/{p}/tasks`,
  `GET/PUT /v1/tasks/{id}`, `GET /v1/tasks/{id}/history`, `GET/POST
  /v1/tasks/{id}/comments`, `GET /v1/tasks/{id}/comments/{c}` (OpenAPI
  updated), and eight MCP tools (`list_tasks`, `get_task`, `create_task`,
  `update_task`, `get_task_history`, `list_task_comments`,
  `get_task_comment`, `add_task_comment`). Writes carry their retry key in
  the `Idempotency-Key` header / `idempotency_key` argument; bodies are
  decoded strictly (unknown fields, trailing values and oversized bodies are
  refused); a stale `expected_revision` answers 409 with the current task.
  **Authorization, re-checked on every attempt:** admin credentials and the
  local operator socket write anywhere; an ordinary token writes only in the
  project it was issued for and only while its user holds a current grant;
  cross-project and read-only ordinary tokens read everything; legacy
  writer tokens read tasks but never write them. Ordinary tokens are
  admitted to their identity check, the task routes and `/mcp` only, where
  they see the task tools alone; an assignee must name an existing user or
  access group. **MCP trust boundary:** on the hub, task tools run
  in-process with the identity of the request itself, never through the
  hub's trusted local client (which legacy tools keep using); the local
  stdio facade sends task tools to the project's hub with a dedicated
  per-user credential stored by the new `aimem hub task-token <hub>
  <ordinary-token>` — no credential configured is an actionable error, never
  a fallback to the checkpoint token or the local socket. Task history and
  comments record stable user/token IDs for ordinary actors and the trusted
  name for admins.
- **Task storage (schema v11), stage 1 of the Kanban work — internal only.**
  Each ordinary project database gains `tasks`, `task_history`,
  `task_comments` and `task_requests`: current task with expected-revision
  CAS and a complete actor-stamped history row per accepted revision;
  append-only Markdown comments with stable IDs and a database append
  sequence for paging; retry receipts committed with their mutation so a
  timed-out create/update/comment replays to its original result instead of
  duplicating. Bounds, UTF-8/control-character checks and the authored-
  content secret refusal apply to every field. No HTTP route, MCP tool, CLI
  command or UI touches tasks yet (stage 2 adds the authorized service);
  existing databases migrate on first open. **Lifecycle:** a project that
  holds any task — archived included — now refuses `drop` and refuses to be
  the source of a `merge` until a task-preserving export/removal exists; the
  check waits for a task write already in flight, so a task is never created
  and then deleted (a task landing mid-merge keeps the source; the history
  copy into the target is idempotent). Rename keeps every task, comment,
  history row and receipt reachable. **Upgrade note:** as with every schema
  bump, a database opened by this build is refused by older builds.
- **Project access foundation for the planned task subsystem.** Hub-local users,
  access groups, direct/group project grants, and expiring/revocable ordinary
  tokens, with transactional administration audit. Admin-only HTTP endpoints and
  `aimem access` host CLI manage them; `/v1/access/identity` checks current identity
  and project write eligibility. Host-console admin tokens keep full access.
  New ordinary tokens cannot access legacy writer APIs or MCP until task-specific
  permissions are wired in the next increment; existing credentials retain their
  behavior. Project grants survive rename and are not inherited on name reuse.

### Fixed

- **Retry receipts survive a content field being added later.** A task
  write's retry receipt fingerprints the request so a replay returns the
  original result and a changed request is a conflict. The fingerprint was
  the request's JSON as the binary encodes it, so a field added to the task
  content in a later version would have turned every retry across that
  upgrade into a conflict. It now ignores zero-valued fields, sorts keys
  and names its format; a later empty field does not change it, an absent
  optional field and an empty one match (the replace-all rule), and a
  changed value is still a conflict.
- **Task lookup no longer scans every project on every read.** Resolving a
  task id to its project opened and queried every ordinary project per
  lookup — for any valid credential, hit or miss. The hub now remembers
  where a task was last found (from its create or an earlier lookup) and
  checks that project first, falling back to the scan and correcting the
  hint after a rename, merge or drop; a conclusive miss is remembered for
  thirty seconds so a repeated unknown id costs one scan, and a miss that
  could not be concluded (a project that would not open) is never cached.
- **MCP task and document tools refuse an unreadable `.aimem.json`.** The
  config read every capture path uses treats a file that exists but cannot
  be parsed as absent (with one warning), so a checkpoint never blocks on a
  broken file — but the stdio facade's task and document tools took that
  "absent" for "the default hub" and would have sent a bound project's
  traffic there with that hub's credential. They now read the binding
  strictly (`ident.ProjectHubNameStrict`) and answer with the parse error
  instead; nothing is sent to any hub until the file is fixed. Checkpoints
  are unchanged.
- Reuse one server-owned access database handle and avoid migration write locks
  when opening a current schema; permission checks still read current state.
  Administrators can remove stale project grants by stored instance ID using
  `aimem access grant-rm-instance`, including after project deletion or merge.

## [0.3.31] — 2026-09-12

### Changed

- **Console: "merge into another project" picks the target from a
  dropdown.** The action used a browser prompt box that asked for a
  typed project id and listed the candidates as plain text (user
  notice). It now opens an inline chooser inside the project's ⋯ menu:
  a dropdown of the hub's other projects, a merge button, cancel — no
  free-text id, no list to read. The merge itself is unchanged
  (idempotent fold, citations relabelled, source removed) and still
  asks for one confirmation naming both projects.

## [0.3.30] — 2026-09-12

### Changed

- **Console: one shared status line for all model bindings.** The
  per-binding reserved result line from 0.3.29 put a placeholder under
  every row, which read as clutter (user notice). The bindings card
  now has a single fixed-height "last test" line under the list; each
  result names its model and op, the line resets whenever the list
  re-renders (so it never describes a binding that was just unbound),
  and the toast stays for the case where the line sits below the
  fold. Both earlier guarantees hold: nothing renders inside a row,
  and the line's height is fixed, so neither the buttons nor the rows
  ever move.

## [0.3.29] — 2026-09-12

### Changed

- **Console: provider test results no longer shove the buttons around.**
  The chat/embed test result used to render inline between "test
  embed" and "unbind", so every result pushed the button row sideways
  (user notice). Each binding now has a permanently reserved result
  line under its buttons — reserved, not on demand, so a result never
  shifts the rows below either — prefixed with the op it belongs to
  (failures lead with the elapsed time — "failed after 30042ms — …" —
  so the clipped tail never hides the timeout-vs-rejection signal;
  full text on hover), and a toast echoes the outcome so it is seen
  even when the row is scrolled away.
  Providers and model bindings also sit in separate cards now — one
  shared card made the two lists and forms read as a single block
  (user notice) — and long lists scroll inside their card so the
  add/bind form below stays in view (user question).

## [0.3.28] — 2026-09-12

### Fixed

- **Provider tests tell the truth about the configured provider.** A
  model bound to a provider that could not serve it (no token stored)
  used to fall through silently to the host's `AIMEM_OPENAI_*` env
  endpoint, so the console's test button reported another vendor's
  error for the wrong service (live: a Hetzner binding answered by
  Google's "unexpected model name format"). Bound models now resolve
  only through their binding; when that fails, the test button, the
  model list, the hub's curate factory, and the `curate`/`doc`/
  `embed`/`dedup` CLI paths all name the actual cause ("provider X has
  no token stored", "resolves to a claude endpoint but an openai one
  is required here"), and the service logs why semantic recall is off
  at startup instead of degrading to BM25 silently. Failed tests carry
  the elapsed time so a 15s timeout and a 100ms rejection read
  differently; the provider list flags tokenless providers.
  **Upgrade note:** a host that happened to serve a *bound* model
  through the env pair because its provider had no token now gets an
  explicit failure with the reason instead of silent service from the
  wrong endpoint — fix the provider (any non-empty token for an
  endpoint that needs none) or unbind the model to use env on purpose.
  A `providers.json` that exists but cannot be read or parsed now
  fails CLOSED (no model resolves, every path says why, and the
  console refuses to save over it) instead of counting as "no
  registry" — which had quietly re-enabled the env routing for every
  bound model and would have let one console save erase the
  operator's providers; only a genuinely missing file means "no
  bindings". Curation's backend selection keeps "bound but unusable"
  apart from "unbound": a broken binding no longer falls through to
  the default claude backend (which ran the model on the wrong
  service with no error).
- **Console no longer discards a pasted token on a rejected save.**
  The token field was cleared before the hub answered, so a save
  refused for an invalid name (uppercase) ate the token, and the
  corrected retry stored the provider with none — the root of the
  case above. The field now clears only after the hub confirms.

## [0.3.27] — 2026-09-11

### Added

- **Codex CLI support** — aimem's third client, wired like the first
  two. Codex adopted Claude Code's hook wire format (verified live
  against codex-cli 0.153), so the integration is symmetrical:
  user-level `Stop`/`PreCompact` hooks in `~/.codex/hooks.json` run the
  new `aimem submit-codex`, which parses the session rollout JSONL into
  the same journal events (`client: "codex"`); the project-scoped
  SessionStart handoff reuses `aimem session-start` unchanged
  (`.codex/hooks.json`); recall registers as `[mcp_servers.aimem]` in
  `~/.codex/config.toml` (via `codex mcp add` when codex is on PATH).
  Both installers wire it; Codex asks once to trust the new hooks.
  Codex hook commands are spawned without a shell, so they stay bare
  `aimem …` invocations — no `command -v` guards. Fail-open on the
  capture side: an unreadable, unflushed, or absent rollout degrades
  the checkpoint to what the hook payload alone carries (session,
  turn, final reply) instead of losing the turn, and the Stop adapter
  waits for the turn's `task_complete` line so late-flushed tool calls
  still land.

## [0.3.26] — 2026-09-10

### Changed

- **Console dropdowns offer only scopes with content** (user
  proposal): the Review tab lists only scopes whose review queue is
  non-empty AT THE SELECTED AGE WINDOW — changing the 7/30/90-day
  selector rebuilds the list from per-window counts, keeping the
  current scope when it still qualifies; the Docs
  tab lists only projects holding shared documents; the Wiki tab
  lists projects holding records plus an "all projects…" entry — the
  one place an empty project must stay reachable, because a project's
  FIRST record is created from that tab. Empty states say why the
  list is empty instead of "no projects", and the Review one names
  the selected window. Fail-open by design: a scope whose count query
  errored, or a window the server did not send, stays OFFERED — a
  possibly-empty queue beats a scope silently hidden. The per-project
  counts and the window list ride the existing one-shot /v1/overview
  (no N+1 requests); the console builds its day options from the
  server-sent window list (static markup is the fallback for older
  hubs, pinned by a test). The Docs filter counts retired docs too —
  the tab lists them with restorable history, so retiring a project's
  last doc must not make the project unreachable. Each tab's refresh
  button now re-fetches the overview snapshot before rebuilding its
  dropdown, and the Wiki mode toggle keeps the project being viewed.

### Fixed

- **Schema v10: `memory_audit` gains an index on (memory_id, ts).**
  The review-staleness predicate probes MAX(ts) per live memory, and
  the audit table's only index was its primary key — a full scan per
  memory, newly multiplied across every project once the overview
  began carrying review counts. Existing databases migrate on first
  open, as always.

### Dependencies

- modernc.org/sqlite 1.57.0 → 1.58.0 (SQLite 3.53.4; adds an
  opt-in Linux OFD-locking switch, off by default).

## [0.3.25] — 2026-09-06

### Fixed

- **The claude curation backend is paced, time-bounded, and a full
  llmrate citizen** (architecture review S4; hardened by the max-level
  review). `claude -p` ran with no timeout: a hung CLI blocked the
  hub's entire hourly sweep forever. Calls now go through llmrate
  pacing, are killed at the shared 5-minute completion bound
  (`cmd.WaitDelay` force-closes pipes so an orphaned CLI grandchild
  cannot wedge the kill — proven by a grandchild test; a SUCCESSFUL
  run whose straggler held the pipe is salvaged, not re-billed),
  report clean completions to llmrate (a persisted penalty now decays
  on claude-backend hubs), and claude-shaped rate blocks ("usage
  limit reached", 429/529/overloaded — on stderr or inside the stdout
  JSON) widen it. The prompt travels over stdin, never argv — as
  argv, Windows' 32K command-line limit bites and cmd.exe's unquoting
  (npm .cmd shim) is an injection surface the caller owns. Doc
  synthesis gets a shared 10-minute bound on BOTH backends
  (whole-chapter prompts); the admin provider test gets 30s and skips
  the batch pacer (a diagnostic probe must not queue behind the very
  outage it is diagnosing). `llmrate.Wait` reserves slots and sleeps
  outside the pacer mutex — a paced call no longer blocks health
  checks or query embeddings — and a `Penalize` while callers are
  queued re-spaces them at the widened gap instead of letting the
  in-flight burst keep the old cadence.
  Deliberately no retry loop, per the recorded curation-failure
  design: the cursor stays unadvanced and the next tick retries.
- **MCP `recall_memory` honors its token budget across scopes**
  (architecture review S7). The budget was applied per resolved scope,
  so `scope: "both"` with two declared groups returned up to 4× the
  requested tokens into the agent's context. The combined answer now
  trims against one budget (the pooled rule session-facts always
  used), with scope order — project, groups, user — as the priority
  order, and always at least one hit.

- **Origin-alias repairs now propagate over sync** (data integrity;
  architecture review S3, the mechanism behind the long-lived
  "gitea ghost"). A merge/rename's citation relabel recorded its alias
  map only in the local group DB — a peer that never ran the operation
  kept its dead `project:` citations forever and re-pushed the dead
  label back to everyone on each sync. The alias map now rides
  group-config sync: the import side merges it (union, local
  precedence on conflicts, chains re-pointed) and relabels its own
  existing citations, so one repair anywhere heals the fleet. Old
  peers ignore the new record; nothing else changes shape.

## [0.3.24] — 2026-09-05

### Added

- **`aimem curate --rewind <event-id>|start -p <project>`** — replay a
  consumed curation window (a zero-yield batch, a bad model day)
  without hand-editing the cursor file; the zero-yield warning now
  prints the exact command for its own window.
- **Sync is self-verifying** (data integrity; architecture review
  C1/C2). The event pull stream ends with a counted terminator
  (`?end=1`, hub v0.3.24+) and the client refuses to advance its pull
  cursor over a stream that is truncated or miscounted — previously a
  hub failing mid-stream terminated chunked encoding cleanly, the pull
  looked complete, and events in the gap were silently never fetched
  again. Per-line `failed` counts from the hub now warn loudly
  (`aimem logs`), and 100% failure on any leg — the signature of
  client/hub version or schema skew, previously reported as success
  with exit 0 — is a hard error. Sync also preflights `/v1/status`
  and warns when the hub's self-declared name differs from this
  machine's name for it (the mismatch that silently disabled hub-side
  curation on 2026-09-04). Old hubs and old clients interoperate
  unchanged: the terminator is requested by parameter and required
  only from hubs whose version advertises it.

### Security

- **Installers verify release binaries against SHA256SUMS** (architecture
  review C3: the checksum file was generated on every release and never
  consumed). boot.sh, boot.ps1, and install-hub.sh now abort loudly on a
  missing sums file or a mismatch — verification failure never degrades
  into the source-build fallback, which remains reserved for a release
  with no binary asset at all. macOS uses `shasum -a 256`.

### Fixed

- **Byte-budget retention can no longer silently corrupt search**
  (data integrity; architecture review C5). `events`/`memories` use
  TEXT primary keys, so their implicit rowids are renumberable by the
  VACUUM retention runs between delete batches — and both FTS indexes
  are external-content tables keyed on exactly those rowids. Retention
  now rebuilds the FTS indexes after any VACUUM, and a new
  `aimem fts-rebuild -p <project>|--all` command exposes the same
  repair for manual recovery. The no-UPDATE invariant the indexes
  depend on is now documented at the schema definition.
- The curation cursor is written atomically (temp+rename) — a torn
  write left an empty cursor, which means "re-curate the entire
  journal from the beginning".
- **An invalid hub name in `.aimem.json` no longer routes data to the
  default hub** (data integrity; architecture review C4).
  `ProjectHubName` returned an error precisely so this could not
  happen — and every caller discarded it, silently falling back to the
  default hub and crossing the partition multi-hub exists to defend.
  Now: checkpoints stay fail-open locally but their hub push is
  QUARANTINED under a reserved unconfigured name (spooled, with a loud
  `aimem logs` warning naming the fix; once the config is repaired the
  periodic sync delivers from the journal — nothing lost, nothing
  leaked). `aimem docs`, `aimem col`, and the MCP doc tools fail
  loudly; the session-start handoff notice skips hub contact (session
  start never blocks).
- install-hub.sh detects arm64 and installs `aimem-linux-arm64` (it
  hardcoded amd64, so an arm64 hub got an `exec format error` binary).

### Changed

- **Releases build only from master.** The release workflow now refuses
  to build a tag whose commit is not reachable from `master`, so a
  commit that bypassed the PR gate cannot ship as a release just by
  being tagged. Part of the move to branch-protected, PR-only master.

## [0.3.23] — 2026-09-04

### Added

- **LLM call pacing with adaptive rate and retry** (incident-driven: a
  hub's hourly curation sweep burst dozens of requests through a
  provider chain whose far end sits behind Cloudflare; the bot/rate
  rules blocked every batch for the hour, while interactive agents on
  the same chain — one polite request at a time — never saw an error).
  Outbound curate/embed calls are now spaced process-wide
  (`AIMEM_LLM_INTERVAL`, default 2s), transient blocks (429/5xx, or an
  HTML block page where JSON belongs — including one smuggled inside a
  proxy's error message) retry with backoff (`AIMEM_LLM_RETRIES`,
  default 3) instead of abandoning the batch, and each detected block
  **widens the spacing adaptively** (doubling, capped at 2 min,
  decaying again on success). The penalty persists in the state root,
  so a curate run inherits the spacing the previous run earned.
  Visibility: `aimem health` gains `llm_pace` (interval, penalty,
  spacing, block count, last block), the TUI's Hub tab shows it per
  hub (amber while penalized), and block/retry/recovery events log
  with an `aimem llmrate:` prefix. Provider error bodies are truncated
  in errors and logs — a Cloudflare page is ~8KB of HTML that used to
  flood the journal.

## [0.3.22] — 2026-09-04

### Fixed

- Groups tab: proposal/sweep status messages ("asking the curate
  model…", re-label progress) render on their own line below the
  chapter buttons instead of inline, where they shoved the save button
  onto a wrap (user notice).

## [0.3.21] — 2026-09-04

### Changed

- **Manual fact organization goes through labels, not chapters** (user
  verdict on 0.3.20's "new chapter…": project chapters that nothing
  consumes are labels with ceremony). "new chapter…" is gone —
  chapters are never invented from a fact card; "+ chapter" still
  offers declared + derived ones where they exist. Instead every fact
  card gains **"+ label"** (inline input with type-ahead over the
  scope's vocabulary; free text extends it) and label chips get an ×
  to untag — add/remove symmetric with chapters, landing in the
  vocabulary the facet, search, and recall already run on.

## [0.3.20] — 2026-09-04

### Fixed

- **"+ chapter" on fact cards works in project and user scopes** (it
  visibly did nothing — the select filled only from the DECLARED
  chapter list, a group concept, so it rendered empty everywhere
  else). It now unions declared chapters with ones derived from the
  scope's fact tags, and non-group scopes gain a "new chapter…" entry
  (validated name, reserved views refused) so the first chapter can be
  started right from a fact; the tree's derived chapter rows
  (v0.3.13) pick it up immediately. Group chapters stay managed in
  the Groups tab.

## [0.3.19] — 2026-08-31

### Changed

- The label picker is properly **faceted** (user proposal): with
  filters active it offers only labels that co-occur in the current
  result set — chapter, origin, selected labels, and the search text
  all narrow the suggestions, so a pick can never land on zero facts,
  and each count is the exact result size of adding that label.

## [0.3.18] — 2026-08-31

### Changed

- Label-picker suggestions are one line each — "label (N)" — instead
  of the two-line value + annotation rendering; the count strips back
  off when a suggestion is picked.

## [0.3.17] — 2026-08-31

### Changed

- The label picker is a **type-to-search combobox** (user: many labels
  were hard to select and read as unsorted): typing filters the list
  natively, options sort alphabetically for scanning, per-label fact
  counts remain as annotations, and only a real label of the scope is
  accepted (half-typed text never becomes a dead filter).

## [0.3.16] — 2026-08-31

### Changed

- **Label filters moved beside the search bar, and several combine**
  (user proposal): a "＋ label filter" picker next to the search box
  adds labels one at a time; active ones show as removable chips
  ("facts carrying all N labels" — each added label narrows), and the
  label chips on fact cards toggle the same set, highlighting when
  active. The left tree lists only chapters and origins again — its
  height no longer depends on a scope's label vocabulary at all.

## [0.3.15] — 2026-08-31

### Changed

- The label facet is a **dropdown** instead of an expanded row list
  (user: a scope can carry dozens of labels and the left bar grew too
  long) — one row regardless of count, holding every label most
  common first with its fact count; "all labels (N)" clears. Card
  chips still toggle the same filter.

## [0.3.14] — 2026-08-31

### Added

- **Label facet in the KB tree** — the real fix behind "no chapters
  for projects": project facts carry no `chapter:` tags at all; the
  labels visible on their cards are ordinary entity tags. The left bar
  now lists the scope's most common labels (count-ordered, capped,
  long tail via the search box which matches labels too) as toggling
  filters, combinable with the chapter and origin facets; the label
  chips on fact cards are clickable shortcuts to the same filter.
  Groups get the facet too, as a refinement under their chapters.

## [0.3.13] — 2026-08-31

### Fixed

- **Project scopes now show chapter filters in the KB tree.** The tree
  listed only a scope's DECLARED chapters (a group concept, managed in
  the Groups tab), while project facts carry `chapter:` labels too
  (explicit filing, charter-routed copies) — so a label was visible on
  the fact card but impossible to filter by (user report). Chapter
  rows now derive from the facts' own tags, unioned with the declared
  list, exactly the way the origin facet always derived from sources;
  a derived row's tooltip says it is not a declared chapter of the
  scope.
- boot.ps1 works under the default Restricted execution policy: the
  downloaded install.ps1 now runs in a child shell with a
  process-scoped `-ExecutionPolicy Bypass` (`irm | iex` is exempt from
  the policy, but invoking a downloaded .ps1 as a FILE is not — a
  fresh machine died right there). No machine state is changed; the
  scheduled tasks were already policy-safe (they execute aimem.exe
  directly). The Windows one-liner is now documented policy-wrapped
  everywhere. (boot.ps1 is served from master, so this half was live
  before the release.)

## [0.3.12] — 2026-08-30

### Fixed

- **Merged/renamed origin labels stay dead** (data integrity). Sync
  UNIONS source labels across copies, so the merge's local relabel was
  not durable: a lagging peer (lived: a machine with only ssh down,
  still syncing every 10 minutes) pushed the old `project:<id>` label
  right back within minutes. Merges and renames now also record an
  origin ALIAS ({old: new}, chains re-pointed) in each group DB, and
  every future source write — sync import or new fact — normalizes
  through it. Re-run the relabel once after upgrading to clean current
  rows; the alias then blocks resurrection from any peer, upgraded or
  not.

## [0.3.11] — 2026-08-30

### Changed

- **Re-label sweeps the whole KB in one click**: instead of clicking
  per slice, the console now loops the bounded proposal calls itself
  (the server's rotation cursor continues across them), merging every
  suggestion into ONE combined review. Progress reads in facts —
  "re-labeling… 160/380 facts reviewed · 12 suggestions" — with a
  cancel link that stops after the current step and keeps everything
  found so far; a mid-sweep error likewise surfaces partial results.
  Implementation batch sizes never appear in the UI. Nothing is
  written until "apply approved", as before.

## [0.3.10] — 2026-08-30

### Fixed

- **Re-label runs now rotate through the candidate pool** (user asked
  "what happens when facts don't fit in context" — the answer exposed
  a starvation bug). Proposals batch at 80 facts per call; the unfiled
  pool drains as facts get filed, but the revisit pool does not, so
  with stable ordering the same first 80 would be reconsidered forever
  on a big KB. A persisted cursor now walks the pool across runs,
  wrapping at the end, advancing only on a successful proposal (a
  failed model call retries the same slice).
- KB tree ⋯ menu names what actually lives on the Groups tab
  ("chapters, charter, AI propose / re-label") — the re-label button
  was hard to find from the KB tab.

## [0.3.9] — 2026-08-30

### Changed

- KB tree: a scope with nothing to filter by (no chapters, no origins)
  no longer expands into a lone "all" row — it expands into nothing
  and keeps its fact count on the title line. The "all"/unfiled/from
  sub-rows appear only when they distinguish something.

## [0.3.8] — 2026-08-30

### Added

- **Re-label pass for filed facts**: the chapter set evolves as a KB
  grows, and facts filed under the early chapters may belong in the
  newer ones too. `POST .../chapter-proposal?revisit=1` (console:
  "re-label filed facts (AI)" next to the propose button) pools
  already-filed facts with room under the 3-chapter cap, shows the
  model their current filings, and proposes ADDITIONAL labels only —
  the model can never move or unfile; the same human review/apply flow
  gates every write. Automatic re-labeling (curation-driven, opt-in
  per group) is the recorded follow-up once the manual pass proves its
  judgment.

### Changed

- KB tree: clicking the selected chapter again deselects it (back to
  "all"), matching how origin filters already behaved.

## [0.3.7] — 2026-08-30

### Added

- Merge-into handles the **orphaned-origin** case found live minutes
  after 0.3.6: a project dropped before merge existed leaves group
  facts citing a ghost id ("from demo-000668815ca9" with no such
  project). When the merge source no longer exists but group facts
  still cite it, the operation degrades to a pure citation relabel
  (zero citations = typo, refused); responses now count relabeled
  citations. NOTE: sources union across copies during sync — relabel
  every copy of a group DB (each hub and machine holding it), or the
  next sync re-unions the old label from an untouched peer.

## [0.3.6] — 2026-08-30

### Added

- **Merge two ids of the same project**: `POST
  /v1/projects/{p}/merge-into {into}` (admin) folds one project's
  journal, facts, and curation history into another and removes the
  source — the fix for one real project living under two ids (a
  derived id from before its `.aimem.json` `{"project"}` pin plus the
  pinned name), which splits the KB's origin facet. Every copy path is
  the idempotent machinery sync already trusts, so a re-run after a
  partial failure completes rather than duplicates; group citations
  relabel like rename; refused while the source holds shared docs or
  collections (names could collide silently). Console: "merge into
  another project…" in the KB tree's ⋯ menu.

### Changed

- The console verb for changing a fact's text is now **edit** (was
  "supersede" — the mechanism's name, not the user's intent;
  supersession with full lineage is still exactly what happens, and
  the toast says so). The KB tab's editor is now in-card and multiline
  (a one-line `prompt()` made long facts unreadable), and the Review
  tab's update flow uses the same auto-growing textarea.

## [0.3.5] — 2026-08-30

### Changed

The TUI's parity pass from the architecture review — the console/TUI
split itself was judged correct (console operates the memory content
on the hub; the TUI answers "is this machine healthy and flowing"),
so these are the three local-only gaps, each costing zero network:

- **Pending merge conflicts surface on the Projects tab**: a bound
  file with a `<file>.merge` preview waiting for `aimem docs merge`
  now shows as a warning line at the top — the one state on a machine
  that waits for a human, previously visible only in `aimem logs`.
- **Spool is broken down per destination**: the Hub tab counts queued
  EVENTS per spool file ("local service: N, hub work: M") instead of
  counting files — a 500-line hub spool used to read as "1".
- **Projects show their hub binding** in a new column, making the
  multi-hub partition visible at a glance.

## [0.3.4] — 2026-08-30

The storage-architecture review's parity slice (PROJECT-REVIEW §6):
the wiki now has every affordance documents already had, and the
console's structure mirrors the architecture instead of its own
accretion history.

### Added

- **Search sees the wiki**: `aimem search`, MCP `search_journal`, and
  the hub search route now return record hits (collection/id, rev,
  snippet) alongside journal events and doc hits — same exact-scan
  design, retrieval stays fetch-by-id.
- **Record history is enumerable**: `GET .../collections/{c}/log/{id}`
  (wildcard ids end the pattern, hence not a `/log` suffix),
  `aimem col log`, and a history button in the console's record
  editor — the parity trio documents already had.
- **Console Search tab**: full-text over the journal (its first
  console surface), doc hits, and wiki-record hits in one place.
- Records get the softer-tier secret warning documents had (CLI put
  and MCP put_record; hard shapes were always refused).

### Changed

- Console tabs are grouped into two clusters mirroring
  docs/STORAGE-GUIDE.md — Knowledge Base · Review · Groups · Docs ·
  Wiki, a separator, then Search · AI Setup · Usage · Health · Log —
  instead of accretion order (Review sat orphaned at the far end,
  storage tabs after Health).

## [0.3.3] — 2026-08-30

### Changed

- The console wiki view is now a collapsible **tree** instead of a flat
  heading-per-segment page (which split `admin/get` into two heading
  rows): branches fold, entries fold too but start open so content
  stays previewable, and the edit link no longer toggles the fold it
  sits in. Release bodies now carry the tag's CHANGELOG section
  (workflow change; v0.2.1–v0.3.2 backfilled).

## [0.3.2] — 2026-08-30

### Changed

- Collections get their own console tab — **Wiki** — instead of a
  cramped line under the Docs tab (user feedback minutes after first
  contact). Collections list as cards; opening one shows the
  **rendered wiki by default** (headings from the id tree,
  title/description promoted, scalars as a definition list, nested
  shapes as JSON — mirroring `aimem col render`), with an "edit ·
  rev N" link on every entry and a table mode for operators. The
  record editor fetches fresh before editing, so the rev on screen is
  the base_rev the save asserts.

## [0.3.1] — 2026-08-30

### Fixed

First-live-run fixes for structured collections, found dogfooding the
aimem API wiki minutes after 0.3.0:

- `aimem col` flags (`--base-rev`, `--scope`, `--out`) now work in the
  natural trailing position (package flag stops at the first
  positional; they are scanned manually now, like `docs --force`).
- `aimem col import` disambiguates listing/item GET collisions: after
  parameter stripping, `/docs` GET and `/docs/{name}` GET collapsed to
  one id — the item op now gets `-one` (`projects/docs/get-one`), and
  only when an actual collision occurs. Import counters made honest:
  "applied (created or already identical)" vs "diverged and left
  alone".
- A UTF-8 BOM on a record body file (PowerShell's `-Encoding utf8`
  writes one) no longer turns into a confusing "hub: EOF": the client
  strips it and a marshal failure now reports "record body is not
  valid JSON".

### Added

- `docs/API.md`: the first release cut of the aimem API wiki —
  generated from the hub's `api` collection (58 records seeded from
  openapi.json) by `aimem col render`.

## [0.3.0] — 2026-08-30

### Added

- **Structured collections** (`docs/DESIGN-structured-docs.md`): live
  trees of small JSON records on the hub for authored structured state
  under concurrent multi-agent edit — the motivating case is a
  framework's API wiki. The compare-and-swap unit is the RECORD, so
  writers touching different records never conflict; ids are slash
  paths forming the tree (`api/messages/create`); group-scoped
  collections ride the existing knowledge-group machinery. Surfaces:
  hub API (`/v1/projects/{p}/collections/...`, in OpenAPI + parity),
  CLI (`aimem col list|get|put|rm|render|import`), MCP tools
  (`list_records`/`get_record`/`put_record` — scope resolves from the
  `.aimem.json` `{"collections":[...]}` binding), and a console table
  editor in the Docs tab (conflict shows the current record to re-apply
  onto). Markdown is strictly GENERATED (`aimem col render`, one file
  or a directory tree, deterministic, marked "do not edit") — git
  receives release cuts, never the living copy. `aimem col import`
  seeds a collection from an OpenAPI spec; the first live collection is
  aimem's own API wiki. Schema v9 (two new tables; existing data
  untouched).

## [0.2.6] — 2026-08-30

### Added

- `aimem docs sync` — run the doc-collab reconcile on demand instead of
  waiting for the ~10-minute periodic sync: fast-forward pulls, clean
  merges auto-applied and pushed, conflicts previewed, then anything
  locally changed is published. Each action prints as it happens.
- The `<file>.merge` conflict preview now opens with a self-describing
  header: the base revision the three-way merge used, the hub revision
  and writer it merged against, and the conflict count — so the merge's
  provenance survives even after the hub moves on to newer revisions.

## [0.2.5] — 2026-08-30

### Added

- **Git-like reconciliation for shared documents**
  (`docs/DESIGN-doc-collab.md`): the periodic sync now fast-forwards a
  bound file the machine hasn't changed to the hub's newer revision,
  auto-applies and pushes back CLEAN three-way merges when both sides
  changed disjoint parts, and on real overlaps leaves the bound file
  untouched — dropping a `<file>.merge` preview beside it, warning in
  `aimem logs`, and flagging it at session start until
  `aimem docs merge` resolves it. Console saves that hit a 409 now
  auto-merge the draft in the editor via a new compute-only
  `POST .../docs/{name}/merge` endpoint (clean → save again;
  overlaps → markers to resolve in place). The hub still never merges
  on write; only unchanged files are ever overwritten.

## [0.2.4] — 2026-08-30

### Fixed

- Console doc-conflict hints now say how a conflict is *resolved*, not
  just that one will happen: the handoff editor's note explains the
  refuse-never-overwrite contract and points the divergent machine at
  `aimem docs merge`, and the save-conflict message names the same
  command for any bound doc.

## [0.2.3] — 2026-08-29

### Added

- **`aimem logs`** — local diagnostics in one command: client-side
  warnings and the service log ring. Adapter warnings (spooled
  checkpoints, orphaned hub bindings, shared-doc conflicts, replay
  drops) are now also persisted to `<state-root>/adapter.log`
  (timestamped, rotated at 512KB) — previously they lived only on the
  submit process's stderr, which OpenCode's detached spawn discards
  and Windows hook plumbing buries; that silence is how a project's binding
  incident hid for four hours. The orphaned-binding sync warning
  (0.2.2) persists there too.

## [0.2.2] — 2026-08-29

### Fixed

- **`aimem sync` now warns, loudly and by name, about projects bound
  to a hub name this machine has not configured.** Since the
  no-fallback partition guard such a project syncs NOWHERE and its
  checkpoints spool indefinitely — correct, but quiet enough to hide a
  project for four hours (found live: a `.aimem.json` said
  `"hub": "work"` on a machine whose hub is named `office`; facts
  stayed local and curation saw no events until the binding was
  fixed). Hub names are machine-local — use the same names everywhere,
  as ADMIN-MANUAL already said.

## [0.2.1] — 2026-08-29

### Fixed

- Console KB tree: an expanded scope (project, group, or user) no
  longer shows a count in its title — the "all" row directly beneath
  carries the same number, and the duplicate read as two different
  figures. Collapsed entries keep their counts.

## [0.2.0] — 2026-08-29

### Changed

- **License: PolyForm Noncommercial 1.0.0** (was MIT). Free for
  personal, research, and any other noncommercial use; commercial use
  requires a license from the author (open a GitHub issue titled
  "commercial license"). Versions ≤ v0.1.90 were published under MIT
  and irrevocably remain so. Contributions are accepted under
  CONTRIBUTING.md terms (author may sublicense commercially).

The milestone release closing the 2026-08-29 review-and-build day: a
full project review actioned end to end, all seven feature proposals
shipped (hub-API sync, named tokens + OpenAPI, docs merge, staleness
review loop, session-start knowledge injection, honest headless
metering, and document search below), plus the partition no-fallback
guard, console action menus, and the context/auto-compact toolkit
(v0.1.82–v0.1.90 rolled up — see their entries).

### Added

- **Search finds shared documents** (FEATURE-PROPOSALS #4): `aimem
  search` and MCP `search_journal` now also return matching shared
  documents — name, revision, and a snippet around the hit — so "which
  runbook mentions the proxy" has an answer for humans and agents
  alike. Retrieval stays fetch-by-name and whole; documents are never
  ranked alongside facts. Implemented as an exact case-insensitive
  scan (a project holds a handful of ≤256KB docs; FTS is the recorded
  upgrade path if that shape ever changes).

## [0.1.90] — 2026-08-29

### Added

- **Per-project context knobs**: `.aimem.json` may set `auto_compact`,
  `ctx_warn_fraction`, and `ctx_limit`, overriding the host for
  projects whose models degrade mid-context ("lost in the middle")
  long before the window fills — auto-compacting at 0.2–0.4 is sane
  there while the host default stays lax. Precedence: process env >
  project > `~/.config/aimem/env` > default; fraction values above 1
  read as percent (30 == 0.3).

## [0.1.89] — 2026-08-29

### Added

- **The OpenCode plugin reads `~/.config/aimem/env`** with the CLI's
  exact fold semantics (AIMEM_* lines, quotes stripped, process env
  wins), so `AIMEM_CTX_WARN_FRACTION`, `AIMEM_AUTO_COMPACT`, and
  `AIMEM_CTX_LIMIT` are set in the machine's one aimem config file
  instead of whatever shell launched OpenCode. Restart OpenCode to
  apply.

## [0.1.88] — 2026-08-29

### Added

- **OpenCode context warnings now escalate** — first at
  `AIMEM_CTX_WARN_FRACTION` (default 0.8), again every 5% — so one
  missed toast is no longer the last word before the hard context
  error (observed live: a session sailed past its single warning and
  stuck). **`AIMEM_AUTO_COMPACT=<fraction>`** (opt-in, e.g. 0.9)
  additionally triggers compaction at that fraction, while the
  summarizer still has room to run; the journal, compaction marker,
  and handoff instruction already make the "prepare" half automatic.
  Both re-arm after each compaction. REMINDER: custom-provider models
  report limit 0 and both features stay silent by design — declare
  `limit:{context}` in opencode.jsonc (ADMIN-MANUAL 3b) or set
  `AIMEM_CTX_LIMIT`.

### Fixed

- Console chapter rename refuses the reserved view names `all`,
  `unfiled`, and `~` — a chapter carrying one would be
  indistinguishable from the built-in row it collides with.

## [0.1.87] — 2026-08-29

### Data integrity

- **A project bound to an unconfigured hub silently routed to the
  default hub.** `ResolveHub` fell back to the default for a NAMED hub
  missing from this machine's `hub.json` — so pinning
  `{"hub": "work"}` before running `aimem hub add work` sent that
  project's checkpoints across the work/home partition. Found live
  during a project binding. Push now spools under the named hub
  (delivered the moment it is configured) and warns; nothing else
  falls back.

### Added

- **Console KB tree actions moved into a `⋯` menu on the titles** (user
  feedback: the old "rename…" pseudo-row between chapters read as a
  filter). Selected projects get *rename* and *drop* (drop confirms
  with event/fact counts and says plainly that pushing machines
  re-create the id); groups link to their Groups-tab charter; selected
  chapters get **rename chapter** — the add-then-remove relabeling from
  the taxonomy runbook, automated: chapters meta updates, every filed
  fact swaps labels without ever going chapterless (cap-filled facts
  swap remove-first), and failures are counted and reported, never
  hidden.

### Fixed

- MCP `list_docs` now matches its design and description: the default
  listing covers the project AND its member groups (group docs labeled)
  — a group runbook has no bound file in most member checkouts, so the
  tool is often its only access. An explicit `scope` still narrows to
  one scope.

## [0.1.86] — 2026-08-29

### Added

- **Console Review tab**: the staleness queue in the browser — pick a
  project and an age window, see each stale fact with its confidence,
  corroboration, and last-seen age, and record a verdict in place:
  *still true* (confirm), *update…* (supersede with lineage), or
  *expire*. Acting on a row removes it; the queue stays derived from
  the audit trail.

### Fixed

- **`install-hub.sh` no longer echoes the bearer token on re-runs.**
  The secret is printed once, at creation — the same rule named tokens
  follow; an upgrade must not re-echo a live credential into logs. The
  closing hint now suggests per-machine tokens (`aimem token add`) and
  drops the obsolete `--sync` suggestion.

## [0.1.85] — 2026-08-29

### Added

- **Opt-in session-start knowledge injection** (`.aimem.json`
  `{"session_facts": <tokenBudget>}`): a budgeted slice of recalled
  facts rides into context with the handoff, matched against the
  previous session's requests — conventions reach the agent before the
  first mistake instead of waiting for it to think of `recall_memory`.
  Mechanical and local end to end (BM25-only without embeddings, zero
  egress), fail-open at every step, and framed with "verify before
  relying". Covers project, declared groups, and user scopes.

### Fixed

- **The headless `claude` curate backend now reports real token usage.**
  The CLI's top-level `input_tokens` is only the uncached slice of the
  final call; the bulk of an extraction rides prompt caching, so runs
  recorded ~40-80 input tokens and cross-backend comparison was
  meaningless. Input now counts uncached + cache-creation + cache-read
  tokens. Cache reads are cheaper per token, so counts slightly
  overstate the backend's relative cost — the safe direction for the
  budget brake.

## [0.1.84] — 2026-08-29

### Added

- **Staleness review loop** (`aimem review`, MCP `review_memories` /
  `confirm_memory`, `GET .../memories/review`, `POST .../confirm`):
  surfaces active, unpinned facts that are old (default 30 days),
  thinly corroborated (default <= 2 sources), and untouched since.
  Verdicts are the existing audited writes — confirm (new: audited
  touch + modest confidence reinforcement), supersede, forget — so the
  queue is derived from the audit trail and empties itself as you
  review; nothing new is stored, nothing can rot. Facts that arrived by
  sync with no local history queue by their creation time. Console
  review tab not built yet — next UI iteration.

- **`aimem docs merge <name>`** — three-way merge for a diverged shared
  document: base is the revision this machine last synced (fetched from
  the hub's retained history), non-overlapping edits from both sides
  apply automatically, overlaps land as `<<<<<<<` conflict markers in
  the bound file. After a clean merge the next checkpoint publishes the
  result; after a conflicted one, auto-publish stays quiet until the
  markers are resolved by an edit — conflict markers can never reach
  the hub on their own. The storage contract is unchanged: the hub
  still refuses and hands both sides back; this is client tooling
  around it. MCP's `update_doc` conflict message now points bound docs
  at it.

## [0.1.83] — 2026-08-29

### Fixed

- **The Windows installer's new `aimem-sync` task failed to register**:
  `[TimeSpan]::MaxValue` as the repetition duration renders as
  `P99999999DT...`, which Task Scheduler rejects. An omitted duration
  repeats indefinitely. Found on the first live run of v0.1.82.
- **Windows upgrades left the OLD service running.** Stopping the
  `aimem-serve` task kills its conhost wrapper but orphans the aimem
  child, which keeps serving the parked binary — one machine was found
  serving v0.1.73 after three "successful" upgrades. The installer now
  kills stray serve processes before restarting. If you upgraded on
  Windows before this, run the installer again (or kill `aimem.exe
  serve` yourself) to actually switch binaries.

## [0.1.82] — 2026-08-29

### Added

- **Anti-entropy sync over the hub API** (`docs/DESIGN-hub-sync.md`):
  `aimem sync` now exchanges events, memories, and group config through
  `/v1/sync/*` on the hub's existing bearer+TLS channel — no ssh
  account, keys, or remote binary path. Windows machines finally PULL
  curated knowledge (previously they could only push events); the
  installer registers an `aimem-sync` scheduled task, and Linux
  `enable-sync` without an argument uses the API for every configured
  hub. Both directions carry the machine's project filter (bound
  projects + user + declared groups). Hubs that predate the routes fall
  back to their ssh destination with a warning.
- **Named hub tokens** (`aimem token add|list|rm`): per-machine bearer
  secrets stored as sha256 digests in `tokens.json` (0600, host-local),
  with writer/admin roles — writers get events, sync, recall, and
  shared documents; admin adds config, providers, rename, drop,
  retention, chapter tools, and logs. A named token's writes stamp
  `updated_by` on shared documents, so attribution comes from
  authentication. Revocation is deleting one entry, read per request —
  no restart, no fleet re-key. `AIMEM_HTTP_TOKEN` remains an implicit
  admin.
- **OpenAPI**: the full `/v1` surface is described in
  `internal/server/openapi.json`, served bearer-gated at
  `GET /v1/openapi.json`, and pinned to the real route table by a
  two-way CI parity test (paths, methods, and per-route roles).

### Changed

- The hub's HTTP body timeouts widened to 15 minutes (30s header
  timeout guards the connection): first syncs legitimately stream for
  minutes.

### Data integrity

- **A crash mid-replay could silently lose spooled checkpoints.** Both
  spool replayers claim the file by renaming it to `.replay-<pid>` and
  delete the claim when done; a hard kill in between orphaned the claim
  and nothing ever re-scanned it. Replays now sweep orphaned claims back
  into the spool first (events are idempotent, so the rare sweep of a
  still-live claim is deduplicated, not duplicated).
- **Sync dropped multi-chapter filings.** `ImportMemory` attached tags
  through the merge path, which keeps only the first chapter — so a fact
  deliberately filed in three chapters arrived on peers with one, and
  machines diverged permanently on labels. Import now replicates the
  source's filings (the 3-chapter cap still applies).

### Fixed

- **A malformed `.aimem.json` blocked checkpoints** despite the v0.1.77
  changelog saying it is treated as absent. An unparseable file now
  really is treated as absent — with a stderr warning naming what was
  lost (pin, hub binding, groups) — while an invalid value in a
  parseable file remains a hard error.
- **MCP `update_doc` on a bound doc now rewrites the local file and the
  sync bookkeeping** (push+pull equivalent), as DESIGN-shared-docs §4b
  always specified — previously the next checkpoint's auto-publish
  fought the agent's own write with a spurious conflict.
- **A record the service rejected (4xx) was spooled and reported as
  "service unreachable, checkpoint spooled".** Replay would drop it
  later with a warning, but the submitter saw success and a misleading
  message. A rejection now surfaces immediately and is never queued.
- **Two bound files with the same base name** (`docs/A.md`,
  `notes/A.md`) published as the same document and fought each other on
  every checkpoint. The first binding (the default handoff, then
  declared order) now wins and the later one refuses loudly until
  renamed or unbound.
- **Schema migrations are now atomic per step**: the DDL and the version
  bump commit in one transaction, so a crash mid-migration leaves the
  old schema cleanly instead of a partial one the next start would trip
  over.

### Added

- **Secret scanning for shared documents.** Documents publish as written
  (never silently redacted), so publishers now scan: private key blocks
  and recognised vendor token formats refuse publication on both the
  client and the hub; softer secret-shaped matches warn on stderr.

### Changed

- **Knowledge mutations now surface storage errors.** Audit, tag, source
  and link writes used to be silently best-effort; the design promises an
  audited trail for every mutation, so a failed side-effect write now
  fails the mutation instead of losing the record quietly.
- **Hub spool flushes are bounded** (100 records per checkpoint, early
  give-up after 3 consecutive transport failures) so a large backlog or a
  hub dying mid-flush cannot stall the coding client's Stop hook; the
  remainder drains on later checkpoints. A spool past 8 MB adds its size
  to the per-checkpoint warning so long outages are hard to miss.
- Transactions open with SQLite's immediate lock (`_txlock=immediate`),
  so a concurrent CLI-beside-daemon doc write waits its turn instead of
  failing with a non-retryable snapshot error; conflict-payload
  truncation no longer splits UTF-8 runes; `aimem docs list` compares
  the local file against the sidecar hash instead of fetching every doc
  body from the hub.
- Test coverage extended to the previously untested edges: the real TCP
  auth wrapper (the old test exercised a drifted copy), the embedding
  width guard, UUIDv7 monotonicity and cursor math, MCP's SESSION-STATE
  refusal and CAS-conflict payload, and `aimem docs pull`'s
  refuse-to-clobber guard.

## [0.1.81] — 2026-08-29

### Added

- **Console Docs tab**: browse a project's shared documents, read and
  edit them, walk their revision history, load an old revision back into
  the editor (saving restores it as a new revision, never a rewrite of
  history), and retire one. Saving is a compare-and-swap write, so a
  conflict refuses, names the other writer, refreshes the listing, and
  keeps your unsaved text in the editor.

## [0.1.80] — 2026-08-29

### Added

- **Shared documents** (`docs/DESIGN-shared-docs.md`): whole authored
  files — the handoff, runbooks — versioned on the project's hub with
  compare-and-swap, never newest-wins. `docs/SESSION-STATE.md` is bound
  by default and publishes automatically on every checkpoint whose hash
  changed; a conflict refuses and names the other writer. New CLI
  `aimem docs list|push|pull|diff|log|rm` (tombstoned deletes; `pull`
  refuses to clobber local changes), MCP tools `list_docs` / `read_doc` /
  `update_doc` (CAS conflicts return both sides so the agent can merge;
  SESSION-STATE is file-only by design), and a session-start notice when
  the hub holds a newer handoff than this machine last saw. Schema v8.
  Opt out per checkout with `"docs": []` in `.aimem.json`.

## [0.1.79] — 2026-08-29

### Fixed

- **The admin console was unresponsive on 0.1.78.** Raw newlines inside
  JavaScript string literals made the page's script a SyntaxError, which
  discards the entire script block rather than one function — the token
  gate accepted a paste and Connect did nothing, so a valid hub token
  looked like a dead hub. `TestAdminPageScriptParses` now scans the
  embedded script for string literals left open at end of line.

## [0.1.78] — 2026-08-29

### Added

- **Rename a project from the console.** `POST /v1/projects/{p}/rename`
  moves the journal, its facts, its embeddings and its curate cursor, and
  relabels the `project:<id>` citations that shared knowledge bases keep
  about their contributors. Refuses reserved ids (`user`, `group-*`) and a
  target that already exists. The rename does not reach client machines: a
  client still deriving the old id re-creates it, so pin
  `{"project": "<id>"}` in that project's `.aimem.json`.

### Fixed

- Releases are cut by pushing a tag; `.github/workflows/release.yml`
  tests, cross-builds five platforms with `SHA256SUMS`, and publishes
  them as release assets.

## [0.1.77] — 2026-08-29

### Data integrity

- **The Windows installer wrote UTF-8 BOMs into every JSON config it
  touched.** Go's `encoding/json` rejects a BOM, and a malformed
  `.aimem.json` is deliberately treated as absent so it cannot block
  checkpoints — so a project's hub binding and group membership silently
  vanished and its data went to the machine's default hub. `install.ps1`
  now writes BOM-free, and `ident.readConfig` tolerates a leading BOM
  because editors will keep producing them.

## [0.1.76] — 2026-08-29

### Added

- **Public status page at `/`** plus `GET /v1/status`: liveness, build,
  hostname, uptime, and nothing else. With `/admin` these are the complete
  unauthenticated surface; every other route stays bearer-gated.
- `docs/ADMIN-MANUAL.md` documents that surface, and why the listener is
  8440 rather than 443 (a systemd `--user` service cannot bind below 1024).

## [0.1.75] — 2026-08-29

### Changed

- Admin header is no longer a full-width slab of the accent color: panel
  ground, hairline rule, one line tall, accent kept as the title's ink.

## [0.1.74] — 2026-08-28

### Data integrity

- **Sync re-broadcast defeated hub partitioning.** `aimem import-events` —
  the pull half of every sync — went through `adapter.Submit`, which always
  ends in a hub push. Exported events carry no hub binding, so the push
  went to the importing machine's *default* hub: a machine subscribed to
  two hubs replicated one hub's projects onto the other, no matter how the
  projects were bound. Imports now use `SubmitLocal` (store, never deliver).

## [0.1.72] — 2026-08-28

### Data integrity

- **Superseding a fact with unchanged text destroyed it.** `Remember`
  folded the new assertion into the very row being retired, so the fact was
  marked superseded by itself: expired, and pointing at itself.

## [0.1.63] — 2026-08-28

### Data integrity

- **Curation reinforced stale facts instead of superseding them.** A new
  assertion that contradicted an existing fact raised the old fact's
  confidence. Conflicts now resolve newest-wins, with pinned facts exempt,
  and land in the audit log so they are visible in the Log tab.

## [0.1.49] – [0.1.73] — 2026-08-28

### Added

- **Multiprovider registry.** Per-model provider entries (URL, token, kind)
  in a host-local `providers.json`, managed from the console with a live
  per-model test probe. Model aliases key vector spaces as `<model>@<dim>`.
  The binding's kind selects the curation backend.
- **Console rebuilt around tabs**: Knowledge Base, Groups, AI Setup, Usage,
  Health, Log. Color schemes for both the console and the TUI. The hub's
  name appears in the header and the browser tab. The Log tab carries the
  service ring buffer and the knowledge audit, so curation conflicts and
  zero-yield runs are visible.
- **Knowledge Base browsing**: group, project and user scopes in one tree,
  paged 50 facts at a time, with `/` focusing a quick search.
- **Chapters became labels**: a fact may be filed in up to three, the first
  staying primary. Unfiled facts get a propose → approve → refile pass.
- **Partitioning enforces itself**: hub bindings travel with config sync,
  and `curate --all` skips projects bound to another hub.
- **Configurable embedding dimension** (`AIMEM_EMBED_DIM`), with a width
  guard that refuses a provider which ignores the request. Scaling
  thresholds and the vector-index decision — in-file pure-Go ANN, not
  sqlite-vec (the driver is pure Go) and not a vector server — are recorded
  in `docs/DESIGN-scale.md`.

## [0.1.26] – [0.1.48] — 2026-08-27

### Added

- **Multi-hub topology**: named hubs, per-project binding via `.aimem.json`,
  partitioned sync, and a hub installer (`install-hub.sh`) with self-signed
  bootstrap and a cert-pull enrollment path.
- **Admin web console** at `/admin`, token-gated in the browser.
- **Knowledge-base chapters** and charter-driven group routing.
- **Semantic dedup** at curation time, plus a retroactive `dedup` command.
- `drop-project` across service, API and CLI.
- Design-document synthesis from a knowledge base.

### Fixed

- Read endpoints no longer auto-create projects, which used to resurrect
  dropped ids as empty husks.
- MCP tool schemas never emit `"required": null`, which broke OpenCode.
- `submit-claude` tolerates the UTF-8 BOM PowerShell 5.1 adds to pipes.

## [0.1.0] – [0.1.25] — 2026-08-26

The system's first day: proposal to running fleet.

### Added

- **Session journals**: every turn checkpointed to a local per-project
  SQLite through a unix-socket service, with spool fallback when it is down,
  and compaction assistance for both Claude Code and OpenCode.
- **Hub and spoke**: an authenticated TCP hub that aggregates journals, with
  push-on-checkpoint and cursor-based incremental sync for anti-entropy.
- **Curated memory**: an asynchronous curator extracts durable, typed,
  tagged, confidence-scored facts through an audited write path; knowledge
  groups share curated facts between consenting projects while raw journals
  never cross a project boundary.
- **Hybrid recall**: FTS5 BM25 fused with cosine over in-SQLite embeddings.
- **MCP facade** for recall, journal search and design-doc access.
- **`aimem tui`**: an operator dashboard (projects, groups, AI, hub) with
  token-usage history, budget caps enforced before spend, and hub resource
  monitoring.
- One-liner bootstrap installers for Linux and Windows.
