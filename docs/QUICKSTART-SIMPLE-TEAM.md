# Quickstart: an architect and its workers on one host

This page sets up a simple team: one session that plans, the architect,
and one or more sessions that do the work, the workers. They run in Claude
Code or Codex on one machine, each in its own folder, and write to each
other through aimem. You talk to the architect. It takes two commands, one
on the hub host and one on the workstation.

You need:
- a hub that runs, and a workstation that already works with it: aimem is
  installed, and `aimem hub credential team` reports
  `active, scope user (user my-agent ...)`. If not, do sections 1 and 2 of
  [the new-project quickstart](QUICKSTART-NEW-PROJECT.md) up to the user
  task token, then its steps 3.3 and 3.4;
- a process with the roles `architect` and `worker`. aimem's own set has
  them in the releases after v0.35.0. A hub that has aimem's skills and
  such a set as its default process needs nothing more
  ([the same page, section 2](QUICKSTART-NEW-PROJECT.md#2-on-the-hub-two-credentials-then-the-project-in-one-command));
- for a Codex member, Codex itself. aimem's client install has put aimem
  into `~/.codex/config.toml`, also when Codex came later.

The examples use the project `my-project`, the hub name `team`, the hub
user `my-agent` and the forge accounts `review-bot`, `my-account` and
`architect-bot`. Substitute your own. The same path is written as numbered
steps with the expected output in the scenario card
[09-simple-team](scenarios/09-simple-team.md), which CI runs on Linux and
Windows.

## What stays with you

The two commands do not do these for you. Ten are done once:

| # | You | When |
| --- | --- | --- |
| 1 | create the empty repository on the forge | before step 1 |
| 2 | clone it, once for each session | before step 2 |
| 3 | create a forge token for each session that posts there | before the sessions start |
| 4 | run the command on the hub host | step 1 |
| 5 | run the command on the workstation | step 2 |
| 6 | start each client in its folder, and log in to it | step 3 |
| 7 | trust the hooks when Codex asks | step 3 |
| 8 | type "check your messages" once in each Codex session | step 3 |
| 9 | tell the architect where its forge token is | step 3 |
| 10 | confirm the first push to the base branch | when the architect asks |

One comes back during the work: you answer the clients' permission prompts.
What the roles leave to you, such as a merge, a release or an accepted risk,
the architect brings to you.

A Codex session in its desktop app, in `codex exec` or started with
`--no-daemon` is not woken by a message on Windows. There step 8 is needed
each time a message waits.

## 1. On the hub host

The command turns the project's tasks on, gives it the hub's default
process, grants your user, and records the repository, the external
reviewer and the accounts whose word on a pull request's scope binds. Run
it as the hub's service account.

GitHub:

```sh
aimem project onboard my-project --user my-agent --repo-kind github --repo-url https://github.com/you/my-project.git --external required --reviewer review-bot --scope-owner my-account --scope-owner architect-bot
```

Gitea:

```sh
aimem project onboard my-project --user my-agent --repo-kind gitea --repo-url https://gitea.example.com/you/my-project.git --external required --reviewer review-bot --scope-owner my-account --scope-owner architect-bot
```

Without an external reviewer, write `--external none` and leave
`--reviewer` out. The last lines must read `readiness: ready for work`. A
second run changes nothing. If a record has another value, the command
refuses before it changes anything and names the command that changes it.

A project that is onboarded already can have a process without the roles.
Step 2 then says which roles it has. Select a newer release of the set as
[the administrator manual](ADMIN-MANUAL.md#selecting-a-projects-process-documents)
describes.

## 2. On the workstation

Clone the repository once for each session.

GitHub:

```sh
git clone https://github.com/you/my-project.git my-project-arch
git clone https://github.com/you/my-project.git my-project-work
```

Gitea:

```sh
git clone https://gitea.example.com/you/my-project.git my-project-arch
git clone https://gitea.example.com/you/my-project.git my-project-work
```

Then set up both sessions, in your own terminal. A member is
`ROLE:NAME:CLIENT:FOLDER`; the client is `claude-code` or `codex`, and the
folder is written out in full, without `~`.

Linux and macOS:

```sh
aimem wire -p my-project --hub team --member architect:arch:claude-code:/work/my-project-arch --member worker:work:codex:/work/my-project-work
```

Windows:

```powershell
aimem wire -p my-project --hub team --member architect:arch:claude-code:C:\work\my-project-arch --member worker:work:codex:C:\work\my-project-work
```

For each session it registers the name and its role, turns waking on, wires
the folder, binds the folder to the name and lets the client send messages
without asking. That last permission holds for every session of that client
in your account. For another worker, add a `--member worker:...` with a
name and a folder of its own, now or in a later run. A second run changes
nothing. This command is yours: no agent runs it for you, and the local
service refuses it to an agent's session.

The folders now hold new files. Commit them in one clone, as
[the new-project quickstart, step 3.5](QUICKSTART-NEW-PROJECT.md#35-bind-the-project-in-aimemjson)
says, and drop them in the other before it pulls that commit.

## 3. Start the sessions

The command ends with what is left for you, under `Left for you:`. Start
each client in its folder. When Codex asks "Hooks need review", choose
"Trust all and continue": until then a Codex session is not told its role.
Then type "check your messages" in it, since a message wakes a Codex
session only after its first turn. `aimem names list` shows who is there.

Each session is told its role at its start, and again after a `/clear`, a
resume and a compaction. The architect reads:

    aimem: you are local:arch, the architect of project my-project. Reporting to you: local:work.

and the worker:

    aimem: you are local:work, the worker of project my-project. Your lead is local:arch.

The rules of the role follow. In short, the architect plans with you,
assigns the tasks, answers the workers and reviews. A worker starts nothing
on its own, asks its lead and not you, and does nothing on the lead's word
that is yours to decide. `aimem process show --template role-worker` prints
the whole rule in a member's folder.
[MESSAGES.md](MESSAGES.md#the-members-of-a-project) describes the members
in full, with what to do when a session says that it has no rule.

Tell the architect where its forge token is and what the project is to do.
From here on you work with that session.

## After an upgrade of aimem

An upgrade can add or change a hook. Then run this once on the workstation,
when no session is in the middle of a task:

```sh
aimem wire --members
```

It wires the folder of every member again. The installer does not run it,
because it changes files that are committed in your repository. Restart the
sessions afterwards: a running one keeps its old hooks. The release notes
say when an upgrade needs it.

## Moving to a team run by aicrew

aicrew runs a team with a coordinator that assigns the work and a launcher
that starts each member. The project's records on the hub stay as they are:
the board, the process, the repository, the review gates and the grant. aicrew
has its own commands, which
[its bring-up guide](https://github.com/BlackVS/aicrew/blob/main/docs/BRING-UP.md)
describes. The move as a whole was not tried yet.

Two limits of the current aicrew release decide who can move:
- a Codex worker cannot. It stays in the simple team, or its place is taken
  by a member with a client that aicrew runs;
- a member's host is Linux. A member on Windows moves to a Linux host.

The order:

1. Set up the team, its grant and the coordinator with aicrew's guide, and
   keep the team paused.
2. Set up the architect's directory with aicrew. From then on the architect
   plans, and the coordinator assigns.
3. Move the workers one at a time. The worker finishes its task or hands it
   back, pushes its work and answers its messages. End its session, let the
   new member join with aicrew's guide, then disable the old name:

   ```sh
   aimem names disable work
   ```

4. Resume the team once the first worker has joined. The architect assigns
   by message only to workers that have not moved, and takes such a task off
   READY first, so that the coordinator does not offer it too.
5. After the last worker, disable the architect's name:

   ```sh
   aimem names disable arch
   ```

A name is not carried over, and the old conversations stay on the
workstation. To go back with one member, remove it from the team with
aicrew's guide, then enable its name and start the client in its old folder:

```sh
aimem names enable work
```
