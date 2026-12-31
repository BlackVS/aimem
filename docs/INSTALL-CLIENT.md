# Installing aimem on a workstation

A workstation runs the local service that journals your coding sessions.
It works completely on its own — a hub is optional, and everything below
except section 4 applies whether or not you ever set one up.

## 1. One-liner

Run it **inside a project directory**. The first run installs the
user-level pieces and wires the project you are standing in. To wire
another project, run `aimem wire` inside it (see "Wiring another
project" below). The home directory is never wired: Claude Code reads a
`CLAUDE.md` in every directory above a session, so wiring the home would
reach every project under it.

Every later release installs with `aimem upgrade`, from any directory
(see "Upgrading" below). The one-liner stays the first install.

**Linux / macOS**

```sh
curl -fsSL https://raw.githubusercontent.com/BlackVS/aimem/v0.36.0/boot.sh | bash
```

**Windows**, in a PowerShell window. From cmd, or from the Run dialog
(Win+R) for an upgrade, type `powershell` first (the Run dialog starts
in your home directory, which is never wired):

```powershell
irm https://github.com/BlackVS/aimem/releases/download/v0.36.0/boot.ps1 | iex
```

The line runs the release's `boot.ps1` in your window. `boot.ps1` checks
the aimem binary against the release's `SHA256SUMS` before it installs
it; nothing checks `boot.ps1` itself before it runs. The line works on a
fresh machine, whose `Restricted` execution policy refuses every script
file: a script piped into `iex` is not a file, and `boot.ps1` runs the
installer as a file in a child PowerShell under `-ExecutionPolicy
RemoteSigned`, for that process only, with no machine state changed. A
Group Policy-enforced policy (`Get-ExecutionPolicy -List` showing
MachinePolicy/UserPolicy) overrides the flag, and no installer can or
should work around it.

Optional, stricter: this block also checks `boot.ps1` against the
release's `SHA256SUMS` before it runs it, and runs it as a file in a
child PowerShell. `Unblock-File` comes after the hash check, because
PowerShell 7 marks a downloaded file as coming from the internet and
`RemoteSigned` would refuse it.

```powershell
& {
  $ErrorActionPreference = 'Stop'
  $d = New-Item -ItemType Directory -Force (Join-Path $env:TEMP 'aimem-boot')
  $f = Join-Path $d 'boot.ps1'; $s = Join-Path $d 'SHA256SUMS'
  Invoke-WebRequest https://github.com/BlackVS/aimem/releases/download/v0.36.0/boot.ps1 -OutFile $f -UseBasicParsing
  Invoke-WebRequest https://github.com/BlackVS/aimem/releases/download/v0.36.0/SHA256SUMS -OutFile $s -UseBasicParsing
  $want = ((Select-String -LiteralPath $s -Pattern '\sboot\.ps1$').Line -split '\s+')[0]
  if ((Get-FileHash -LiteralPath $f).Hash -ne $want) { throw 'boot.ps1 does not match SHA256SUMS' }
  Unblock-File -LiteralPath $f
  powershell -NoProfile -ExecutionPolicy RemoteSigned -File $f
}
```

Then **restart any running Claude Code, OpenCode, or Codex session** —
hooks and plugins are read at startup. OpenCode 2.x also keeps a background server that outlives its sessions
and keeps the plugin it loaded: after an install or an upgrade, run
`opencode service restart` once so that it loads the new plugin. Codex
additionally asks once, in its own UI, to review-and-trust the new hooks
before running them.

The OpenCode plugin runs the `aimem` your `PATH` names, as Claude Code's
and Codex's hooks do: the first `aimem` (`aimem.exe` on Windows) in an
absolute `PATH` entry outside the open checkout. It never takes an
`aimem` because it lies in the open checkout: it skips empty and relative
`PATH` entries and every entry inside the checkout, whose top is the
first directory up from where OpenCode started that holds a `.git` entry.
A checkout is not trusted more than the person who opened it. A link you
made outside the checkout is followed where it leads. With no such
`aimem` the plugin runs nothing, and the session goes on: it says so once
per project directory an OpenCode server opens, in the first session that asks and in OpenCode's
log, with the reason (no usable `aimem` on `PATH`, or only ones inside the open
checkout, which it names). To use an
`aimem` you built yourself, install it, or copy or link it into a
directory outside the checkout that comes first on the `PATH` OpenCode
starts with.

If the Windows line stops with `checksum mismatch for
aimem-windows-amd64.exe`, or the optional block with `boot.ps1 does not
match SHA256SUMS`, the download was cut short or changed by the CDN or a
network filter, and nothing was installed. Retry, or install from a
checkout (section 5), which never touches the network for the script
itself.

The checksum shows that a download arrived as published, not who built
it. To check that, verify the file's build attestation with GitHub's CLI
(`gh attestation verify aimem-windows-amd64.exe --repo BlackVS/aimem`);
ADMIN-MANUAL, "Releases", explains what it proves.

### What the user-level install puts on the machine

| Path | What |
|---|---|
| `~/.local/bin/aimem` (`%LOCALAPPDATA%\aimem\bin\aimem.exe`) | the single static binary: CLI, service, hub, MCP server, curator |
| `~/.claude/settings.json` | On the operator's yes (or `AIMEM_MESSAGE_TOOLS`), `"mcp__aimem__send"` and `"mcp__aimem__find"` in `permissions.allow`, so a woken session can reply (docs/MESSAGES.md, "Letting a woken session reply"). Always: `Stop`, `StopFailure`, `PreCompact` hooks running `aimem submit-claude`, and a `PostToolUseFailure` hook for `Bash` running `aimem failure-recall`: when a command fails, it recalls the project's and the user's memories with the error's distinctive words (redacted; paths, numbers and hashes left out) and gives the agent at most 3 that share enough of them (2 words, or 3 for an error of 8 words or more), at most 1500 bytes. It says nothing when none qualifies, when the local service is not running, or in a team conversation. |
| `~/.config/opencode/plugins/aimem.ts` | the OpenCode plugin (1.18+ and 2.x). It journals turns, injects the handoff on 2.x, and, when a shell call fails, runs `aimem failure-recall` and gives the model at most 3 matching memories, as the Claude Code hook does. On 2.x it also delivers messages from other agents through `aimem deliver` (docs/MESSAGES.md) |
| `~/.codex/hooks.json` | `Stop`, `PreCompact` hooks running `aimem submit-codex`, and `SessionStart`, `UserPromptSubmit`, `PostToolUse`, `Stop` hooks running `aimem deliver`, which put messages from other agents into a Codex session (docs/MESSAGES.md, "Delivery into a Codex session"). `Stop` and `SessionEnd` hooks running `aimem waiter` let a message wake an idle session once the operator turns that on ("The waiter in Codex" there). They are added after the hooks already in the file; aimem's `aimem deliver` and `aimem waiter` hooks are found by their exact command, and `uninstall-user` removes only those, keeping a person's hook that only mentions the command and any other hook in the same group. Codex runs none of them until a person has trusted them, and says nothing about the ones it skips |
| `~/.codex/config.toml` | `[mcp_servers.aimem]` MCP registration (via `codex mcp add` when codex is on PATH). On the operator's yes (or `AIMEM_MESSAGE_TOOLS`), also `approval_mode = "approve"` in `[mcp_servers.aimem.tools.send]` and `[mcp_servers.aimem.tools.find]`, so a woken session can reply; without it nothing more (docs/MESSAGES.md, "Letting a woken session reply") |
| `~/.config/systemd/user/aimem.service` | the local service (macOS: launchd user agents, see section 6; Windows: an `aimem-serve` logon scheduled task). On Linux it listens at `$XDG_RUNTIME_DIR/aimem.sock`, and a client started without `XDG_RUNTIME_DIR` (Codex's MCP server) finds it in `/run/user/<uid>` |
| `~/.local/state/aimem/` | journals and memories, one SQLite database per project; `newest-release.json`, the kept answer about the newest release ("The notice of a newer release" below) |

Checkpoint hooks are installed at **user level only**. Never add
`Stop`/`StopFailure`/`PreCompact` to a project's `.claude/settings.json`
or `.codex/hooks.json`: registering them twice journals every turn twice.

### What wiring a project adds to it

| Path | Git | What |
|---|---|---|
| `docs/SESSION-STATE.md` | local | the handoff file, re-injected at session start |
| `AGENTS.md` | committed | the handoff protocol (edit its project-context section) |
| `CLAUDE.md` | committed | a one-line stub importing `AGENTS.md` |
| `.claude/settings.json` | committed | a `SessionStart` hook running `aimem session-start`, guarded as `command -v aimem >/dev/null 2>&1 && aimem session-start \|\| true` so that a collaborator without aimem gets no hook error (Claude Code runs hooks through sh on every platform, Git Bash on Windows). It injects `docs/SESSION-STATE.md` at the start of a session and after each compaction: at most its first 8 KiB, followed by a one-line note when the file is longer. `docs/SESSION-STATE-ARCHIVE.md`, where history goes, is never injected. `aimem handoff compact` moves the history there: everything below the line `<!-- aimem: history below -->`, or without that line everything past the head that fits 50 lines and 8 KiB, keeping a closing section of up to 10 lines headed "Pick up here", "Pick up", "Exact next action", "Next action", "Next" or "Next steps" (any case). `--summarize` adds a short summary of what moved, written by the curation backend (`aimem curate`'s), and `--dry-run` only reports. The file also holds the hooks of messages from other agents: `aimem deliver` at `SessionStart`, `UserPromptSubmit`, `Stop` and `SessionEnd` (docs/MESSAGES.md, "Delivery into a session"), when `claude --version` is 2.1.358 or later also at `PostToolBatch`, for critical messages ("Critical messages" there), and, when `claude --version` is 2.1.286 or later, `aimem waiter` at `SessionStart`, `Stop` and `SessionEnd`, which wakes an idle session when a message may wake its name (docs/MESSAGES.md, "The waiter in Claude Code") |
| `.codex/hooks.json` | committed | the same `SessionStart` hook for Codex (runs once the project is trusted in Codex). Codex runs hook commands without a shell, so this one cannot guard on aimem's presence: a collaborator without aimem sees one `hook: SessionStart Failed` line per session start, and the session goes on |
| `.mcp.json`, `opencode.json` | committed | MCP registration for recall. `opencode.json` also lists `docs/SESSION-STATE.md` in `instructions`. OpenCode 1.x loads that file whole into every session, with no size limit aimem can apply, so the handoff's 50-line rule and `aimem handoff compact`, which moves history to `docs/SESSION-STATE-ARCHIVE.md`, are what keep it small there. OpenCode 2.0.30 and later load it whole as well; for a handoff over 8 KiB the aimem plugin then adds only the limit note naming `aimem handoff compact`. OpenCode 2.0.0 to 2.0.29 ignore `instructions`, and the plugin injects the handoff itself with the same 8 KiB limit and note as `aimem session-start`. |
| `.claude/skills/join_team/SKILL.md`, `.claude/skills/resume_team/SKILL.md`, `.opencode/commands/join_team.md`, `.opencode/commands/resume_team.md`, `.agents/skills/join-team/SKILL.md`, `.agents/skills/resume-team/SKILL.md` | committed | the `/join_team` and `/resume_team` team entry points, rendered by `aimem teams commands` (managed files; `~/.codex/prompts/join_team.md` and `resume_team.md` too when a Codex home exists) |
| `.claude/commands/aimem-analyze.md`, `.opencode/command/aimem-analyze.md` | committed | the `/aimem-analyze` command, which builds the shared knowledge base subsystem by subsystem (managed files) |
| `.aimem.json` | local | project identity, knowledge groups, hub binding |

A project commits the files marked committed and keeps those marked local out of Git;
the `.gitignore` lines are in [the new-project quickstart, step 3.5](QUICKSTART-NEW-PROJECT.md#35-bind-the-project-in-aimemjson).
`aimem wire` ends with the same rule.
An existing `AGENTS.md`,
`CLAUDE.md` or handoff is kept as it is, and a managed file is refreshed.
Re-running the installer in another directory only wires that directory. `aimem teams setup` checks
this wiring in a checkout before joining a team and adds what is missing
in the same shapes (`--no-repair` to report only); see
[TEAM-AGENT-QUICKSTART.md](TEAM-AGENT-QUICKSTART.md#one-command-onboarding).

### Wiring another project

Once aimem is installed, `aimem wire` wires a project from the installed
binary: run it in the project directory, or name the directory. It writes
everything in the table above, and both installers run it for their
project part. Its flags set those keys in `.aimem.json` and keep every
other key; without them a new `.aimem.json` has no groups and a derived
project id:

```sh
aimem wire --project my-project --hub team --groups shared
aimem wire --check        # report what is wired and what is missing; write nothing
```

`--check` exits non-zero while something is missing. `aimem wire`
refuses the home directory, the aimem state root and a directory inside
a checkout whose `.aimem.json` already governs it. Registering the hub
(`aimem hub add`) and the task credential (`aimem task-token`) stay
separate steps (section 4).

A linked worktree (`git worktree add`) of a wired checkout belongs to
that checkout's project. When the wired files are tracked, the worktree
already has them. When they are kept untracked, run `aimem wire` at the
worktree's top. It writes the hooks, the MCP registrations, the OpenCode
instructions, the commands and the `AGENTS.md` and `CLAUDE.md` stubs
there, and names the main checkout's `.aimem.json`, which still governs
the worktree. The worktree gets no `.aimem.json` of its own. `--project`,
`--hub` and `--groups` are refused there: set them in the main checkout.

For a project with several agent sessions on this machine,
`aimem wire --member` wires each one's folder and gives it its name, role
and permission in the same run (MESSAGES.md, "The members of a project").
After an upgrade that adds a hook, `aimem wire --members` wires all their
folders again. A person runs it: the installer and `aimem upgrade` do not,
because it changes committed files in folders where a session may be at work.

### Upgrading

```sh
aimem upgrade                      # the newest release
aimem upgrade --release vX.Y.Z     # a named one, the only way to go back
```

Without `--release` the command takes the newest published release,
prereleases excluded. It does the following, in order:

1. It refuses an older release unless `--release` names it, and says so
   and changes nothing when the release is the one already installed.
2. It fetches the release's `SHA256SUMS`, then three of its assets: the
   binary for this platform, the installer (`install.sh`, or
   `install.ps1` on Windows) and the OpenCode plugin
   (`aimem-opencode.ts`). It refuses a missing sums file, a file the sums
   do not list, or a hash that does not match. A release whose sums list
   no installer is from before v0.10.23, the first release that publishes
   its installer files as assets; the command refuses it and prints that
   release's own one-liner, which installs it. A refusal leaves the
   installed client as it was.
3. It runs that release's own installer in its user-level mode, as the
   one-liner does: `install.sh user`, or on Windows `install.ps1
   -UserOnly` in a child PowerShell under the `RemoteSigned` policy for
   that process only. The installer backs up the state root, swaps the
   binary, refreshes the hooks, plugins, skills and the background
   service, and restores the previous binary and state if the new release
   does not answer health (ADMIN-MANUAL, "Upgrades").
4. It prints the version the installed binary reports.

It runs as your user, with no elevation, and wires no project. It
upgrades only the client the installers put in place (`~/.local/bin/aimem`,
or `%LOCALAPPDATA%\aimem\bin\aimem.exe` on Windows). A hub upgrades with
`install-hub.sh`. A client older than the first release with the command
upgrades once with the newer release's one-liner.

Every file is read over https or from a local directory. Plain http is
refused, and so is a redirect to it.

In a closed network, set `AIMEM_BASE` to an aiforge export, as for the
one-liner (ADMIN-MANUAL, "Installing from an aiforge export"): an absolute
directory (on Windows also a drive or `\\host\share` path) or an
`https://` URL. The command then takes the release the export's
`MANIFEST` names, or the one `--release` names, and its files from
`<base>/aimem/<tag>/`. It makes no call to the GitHub API and contacts no
other host. A `MANIFEST` that is missing, in a format other than
`aiforge-export 1` or without an `aimem` line is refused, and so is a
release the export does not hold.

```sh
AIMEM_BASE=/media/aiforge-export aimem upgrade
```

### The notice of a newer release

An installed client that is older than the newest version it knows of says
so in one line, and a person decides:

- `aimem version` prints it after the version, only at a terminal. A
  program that reads the output gets the version alone.
- A session's start in Claude Code and Codex tells the agent, asks it to
  tell its person once, and says not to run the upgrade. OpenCode sessions
  and team conversations get no line.

Neither makes a request. The local service asks in the background: ten
minutes after its start, then it looks every hour whether a source is due.
A source is asked again 24 hours after its last answer, or 6 hours after an
attempt that failed. So it gets about one request a day while it answers,
and at most four a day while it does not. The service asks, in this order:

1. the export that `AIMEM_BASE` names, and nothing else. A user name and
   password in its address are used, as `aimem upgrade` uses them. An https
   address with a query or a fragment is not asked: a file's name goes to
   the end of the address, which is not its path there;
2. every configured hub, for the version it runs (`GET /v1/status`, without
   a token and without a user name, password, query or fragment of its
   address), and not the public forge. The highest version counts. **A hub
   that is not upgraded hides newer releases**;
3. with no hub configured, github.com, for the newest release of the
   repository (`AIMEM_REPO` for a fork).

The answer is kept in `newest-release.json` in the state root and is used
for 7 days. The file names a source by its kind (`hub`, `forge`, `export`)
and a digest of its address, never by the address. A failure prints
nothing; in the file, an `asked_at` later than `answered_at` shows it.
Without the service nothing is asked: a client that never ran it prints no
notice. A hub installed by `install-hub.sh` and a binary outside the
installers' place neither ask nor print. A build from source does not
either, except one whose version is exactly a release tag: it is treated as
that release. `install.sh` gives a build that version when the checkout is
at the tag and no tracked file is changed. A machine set up by
`install.sh deploy-server` counts as a client, as it does for
`aimem upgrade`, so the notice can appear there when its build was made
exactly at a release tag.

To turn both the lookup and the line off, put this line into
`~/.config/aimem/env` (on Windows `%USERPROFILE%\.config\aimem\env`) and
restart the service:

```sh
AIMEM_UPDATE_NOTICE=0
```

Any value other than `1` or an empty one does the same. Set only in a
shell, the variable hides the line there, and the service goes on asking.
`AIMEM_BASE` and `AIMEM_REPO` belong into that file for the same reason:
the service and the commands must name the same source.

The notice is made for one service per state root. Two services with
different sources on one state root replace each other's entries in the kept
file. Each can then ask its sources at every hourly look, up to 24 requests
a day in place of one, and the line can be missing until the next look. It
never names a version of the other service's source.

## 2. Options

Set these before running the one-liner:

| Variable | Effect |
|---|---|
| `AIMEM_HUB_URL` + `AIMEM_HUB_TOKEN` | register a hub, so checkpoints push in real time |
| `AIMEM_GROUPS=a,b` | pre-declare shared knowledge groups in `.aimem.json` |
| `AIMEM_USER_ONLY=1` | install or upgrade the user level only and wire no project |
| `AIMEM_REINSTALL=1` | refresh the binary and hooks even if the installed aimem is already current (an older install is upgraded without it) |
| `AIMEM_VERSION=vX.Y.Z` | install another release than the one in the URL; a release from before v0.10.23, whose assets hold no installer files, is installed by its own boot script, fetched from the repository at its tag |
| `AIMEM_BASE=<dir or https URL>` | install from an aiforge export instead of github.com, in a closed network ([ADMIN-MANUAL](ADMIN-MANUAL.md#installing-from-an-aiforge-export)) |
| `AIMEM_UPGRADE_WAIT=30` | seconds an upgrade waits for health at the new version before rolling back |
| `AIMEM_REPO=owner/name` | install from a fork |
| `AIMEM_NO_SERVICE=1` | register no service (no systemd unit, no launchd agents): run `aimem serve` yourself. `AIMEM_NO_SYSTEMD=1` does the same |

## 3. Verify

```sh
aimem version
aimem health          # service reachable, state root, spool depth
aimem project-id .    # the identity this directory journals under
```

Run a turn in Claude Code or OpenCode, then:

```sh
aimem sessions -p "$(aimem project-id .)"                  # the session you just used
aimem timeline -p "$(aimem project-id .)" -s <session-id>  # its turns; the one you just did is the last
aimem tui             # operator dashboard: projects, groups, AI, hub
```

If nothing appears, see *Troubleshooting* in
[ADMIN-MANUAL.md](ADMIN-MANUAL.md).

## 4. Connect to a hub (optional)

A hub merges journals and curated memory across machines. With one
running (see [INSTALL-HUB.md](INSTALL-HUB.md)), mint this machine its
own **writer token** on the hub host — `aimem token add <machine>`
(secret printed once; covers events, sync, recall, and shared
documents, but not hub administration, and revokes alone) — then:

```sh
aimem hub add home https://hub.example.com:8440 "<writer-token>"
```

Never give a client the hub's env token (`AIMEM_HTTP_TOKEN`): it is the
hub's admin credential, and a machine holding it acts as hub admin.
`hub add` asks the hub once who the token is and warns when it is the
env token or another admin token. It also warns about a URL that is not
https and about `--insecure`, and when the hub cannot be reached to
check. The warnings never stop the entry from being stored.

If the hub's certificate is not in the system roots (a private CA or a
self-signed certificate), record its trust with the entry: add
`--ca-file /path/to/hub-ca.pem` or `--pin sha256-BASE64` (the SHA-256 of
the certificate's public key; the hub installer prints it for its
self-signed certificate). Every aimem path to that hub uses it; a later
`hub add` of the same hub keeps it unless you give a new one. To drop a
pin or CA file once the hub has a certificate the system roots trust,
run `hub add` again with `--system-roots`: it clears the recorded trust
and keeps the entry's task credential and default mark.
`--insecure` skips verification instead; use it only as a last resort.
An entry with `--insecure`, or with a plain `http://` URL, still carries
checkpoints, but aimem refuses to send an individual credential to it:
the MCP task tools, team setup and team mode, and a checkout's
project-local credential need verified https.

To keep the token off the command line and out of shell history, give it
with `--token-file PATH` (a file only you can read) or `--token-file -`
(standard input) instead of the third argument; `aimem hub task-token`
takes the same flag.

Every checkpoint now pushes there as well as landing locally. If the hub
is unreachable the event spools locally and flushes on the next contact —
capture never depends on the network. A per-machine token is
individually revocable and cannot touch hub configuration.

### Several hubs on one machine

Different projects can live on different hubs, so — for example — work
and personal projects never share a server. Mint a token per machine on
**each** hub (they are not interchangeable):

```sh
aimem hub add work https://hub.example.com:8440  <work-writer-token> --default
aimem hub add home https://hub2.example.com:8440 <home-writer-token>
aimem hub               # list; the default is marked *
aimem hub default home  # change the default
```

Task tools (the Kanban work, `create_task` and friends in the MCP facade)
use a separate per-user credential, never the writer token above: ask the
hub admin for an ordinary token issued to your user for your project
(`aimem access` on the hub) and store it with

```sh
aimem hub task-token home <aimem_user_...token>
```

Without it the task tools answer with exactly this instruction; nothing
falls back to the writer token or to the local service.

The task tools appear only for a project whose tasks the hub admin has
switched on (`aimem tasks on -p <project>` on the hub host, or the
console). The facade asks the hub once when the session starts: off hides
the tools; on lists them; a hub that cannot be reached lists them too,
with the hub refusing writes if the project turns out to be off. A change
of the setting takes a session restart to show.

When tasks are on and the hub admin has selected a process reference,
the session-start hook also injects the project's process documents —
the handbook and the READY/DONE checklists — fetched from the named Git
commit with this machine's own Git access and cached per commit. `aimem
process show` prints exactly what a session receives, including the
notice when something is unavailable (no selection, no access to the
repository, the hub unreachable, the unit over its budget). The first
session after a selection pays one bounded fetch; later ones none.

(`--sync <ssh-dest>` on `hub add` is only for hubs old enough to lack
the sync API; current hubs sync over HTTPS with the same token. Hub
NAMES are machine-local, but use the same names on every machine — a
project's `.aimem.json` binding travels with the repo, and a name that
no machine-local hub matches syncs nowhere; `aimem sync` and
`aimem logs` both warn when that happens.)

Bind a project to one of them in its `.aimem.json`:

```json
{"hub": "home", "groups": ["webstack"]}
```

An unbound project goes to the default hub. On a machine that talks to
more than one hub, leaving a project unbound is genuinely ambiguous —
bind them.

### Periodic sync

Real-time push covers the normal case; a periodic anti-entropy pass
reconciles anything missed while a machine was offline — and it is the
leg that PULLS curated knowledge down to this machine. It rides the
hub's HTTPS API with the same token as everything else:

```sh
bash ./install.sh enable-sync          # Linux: systemd timer, every ~10 min
```

On macOS and Windows the installer registers the periodic sync
automatically, at the same cadence: a launchd agent on macOS, an
`aimem-sync` scheduled task on Windows. On macOS, `enable-sync` repoints
that agent, and a later install keeps it. Passing an ssh destination
(`enable-sync aimem@hub.example.com`) keeps the legacy ssh transport
for hubs that predate the sync API.

## 5. Manual install and other modes

`install.sh` is committed without the executable bit (`boot.sh` invokes
it through `bash` for the same reason), so call it via `bash`:

```sh
bash ./install.sh user                 # user-level only (builds from source)
bash ./install.sh project [dir]        # wire one project (runs `aimem wire`)
bash ./install.sh bootstrap [dir]      # what the one-liner runs
bash ./install.sh enable-sync <ssh>    # periodic anti-entropy sync timer
bash ./install.sh uninstall-user       # remove everything `user` installed
```

The Windows installer has the same shape, run from a checkout with the
process-scoped policy bypass the one-liner also uses:

```powershell
powershell -NoProfile -ExecutionPolicy Bypass -File .\install.ps1 -Target C:\path\to\project   # user install if needed + wire project
powershell -NoProfile -ExecutionPolicy Bypass -File .\install.ps1 -UserOnly                        # user-level only
powershell -NoProfile -ExecutionPolicy Bypass -File .\install.ps1 -UninstallUser
```

Run this way, `install.ps1` leaves an aimem that is already on `PATH`
alone (only the one-liner knows the release version to compare against)
and just wires the project; `AIMEM_REINSTALL=1` forces a user-level
refresh, which builds from the checkout's source and therefore needs Go.
`install.sh project` never touches the user-level install at all.

Building from source needs Go 1.26+. The release binaries are static
(`CGO_ENABLED=0`), so a machine that installs from a release needs no
toolchain at all.

## 6. macOS notes

The installer needs `jq` (for example `brew install jq`). It registers
two launchd user agents in `~/Library/LaunchAgents`, loaded into your
login session:

| Agent | What it runs |
|---|---|
| `io.github.blackvs.aimem` | `aimem serve`, started at login and restarted if it fails |
| `io.github.blackvs.aimem.sync` | `aimem sync --all-hubs` every 10 minutes |

System Settings > General > Login Items shows them as two entries, both
named "aimem". That is expected: both agents run the same binary, and
macOS shows the executable's name for an agent without an app bundle.
`launchctl list | grep io.github.blackvs.aimem` tells them apart by label.

Their output goes to `~/Library/Logs/aimem/`. An upgrade stops the agents,
swaps the binary and starts them again; uninstall unloads and removes
both.

```sh
launchctl list | grep io.github.blackvs.aimem                  # both agents, with the serve agent's PID
launchctl print gui/$(id -u)/io.github.blackvs.aimem            # state, last exit status
launchctl bootout gui/$(id -u)/io.github.blackvs.aimem          # stop the service until the next login
launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/io.github.blackvs.aimem.plist   # start it again
```

- Run the one-liner in a login session. Over ssh with nobody logged in
  at the Mac, the installer writes the agents and they load at the next
  login.
- If an `aimem serve` you started by hand is running, as releases up to
  v0.10.3 asked on macOS, stop it first. The installer refuses while it
  answers and stops nothing itself.
- With `AIMEM_NO_SERVICE=1` the installer registers no agent and you run
  `aimem serve` yourself, as before.

## 7. Windows notes

Windows support is best-effort and tested less than Linux.

- The service runs as a logon scheduled task named `aimem-serve`, and
  periodic sync as one named `aimem-sync` — rather than systemd units.
- Windows 10 1803 or newer is required: the service listens on an
  `AF_UNIX` socket.
- The installer parks a replaced `aimem.exe` under a timestamped name,
  because Windows will not overwrite a running executable.

## 8. Uninstall

```sh
bash ./install.sh uninstall-user       # binary, hooks, plugin, service
```

Journals and memories under `~/.local/state/aimem/` are left alone —
delete that directory yourself if you want the data gone.
