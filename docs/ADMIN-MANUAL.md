# aimem — Admin Manual

How to set up and operate aimem: workstations, the hub, curation,
embeddings, and releases. For daily usage see `USER-MANUAL.md`;
for architecture see `DESIGN.md`.

## 1. Install on a workstation (user install)

One-liner in any project directory (installs the binary if missing, then
wires the project):

```sh
curl -fsSL https://raw.githubusercontent.com/BlackVS/aimem/v0.35.0/boot.sh | bash
```

Windows (supported, tested less than Linux), in a PowerShell window.
From cmd, or from the Run dialog (Win+R) for an upgrade, type
`powershell` first:

```powershell
irm https://github.com/BlackVS/aimem/releases/download/v0.35.0/boot.ps1 | iex
```

`boot.ps1` checks the aimem binary against the release's `SHA256SUMS`
before it installs it, and runs the installer under `RemoteSigned` for
that one child process; nothing checks `boot.ps1` itself before it runs
([INSTALL-CLIENT](INSTALL-CLIENT.md#1-one-liner) has the details and an
optional stricter form). The line works the same in `powershell` and
`pwsh`.

Environment knobs for the boot script:

- `AIMEM_VERSION=vX.Y.Z` — install another release than the one the
  one-liner names (the boot script still comes from the URL's tag). A
  release whose assets hold no installer files (those before v0.10.23) is
  installed by its own boot script, which the boot script fetches from the
  repository at that release's tag and runs with the same environment.
- `AIMEM_BASE=<dir or https URL>` — install from an aiforge export
  instead of github.com ([Installing from an aiforge
  export](#installing-from-an-aiforge-export)).
- `AIMEM_UPGRADE_WAIT=30` — seconds an upgrade waits for health at the new
  version before it rolls back.
- `AIMEM_REPO=owner/name` — install from a fork.
- `AIMEM_HUB_URL` / `AIMEM_HUB_TOKEN` — configure hub push at install time.
- `AIMEM_REINSTALL=1` — force reinstall of the user-level binary. Not needed
  for upgrades: an installed aimem older than the release is replaced anyway.
- `AIMEM_PREBUILT` — path to a prebuilt binary (skips download).
- `AIMEM_GROUPS=shared,platform` — pre-declare shared knowledge groups in
  the generated `.aimem.json` (default: `{"groups":[]}` = isolated;
  an existing `.aimem.json` is never overwritten).

What a user install does: binary → `~/.local/bin/aimem` (Windows:
`%LOCALAPPDATA%\aimem\bin`), systemd user unit `aimem.service` with
`EnvironmentFile=-%h/.config/aimem/env` (Windows: logon task via
`conhost --headless`), user-level Claude Code hooks
(Stop/StopFailure/PreCompact → `aimem submit-claude`; PostToolUseFailure
for Bash → `aimem failure-recall`), global OpenCode
plugin. The installer **restarts** the service (enable --now alone keeps a
stale binary running).

What a project install does (run boot.sh/install.sh in the project dir):
`docs/SESSION-STATE.md` template, `.claude/settings.json` with SessionStart
hook `aimem session-start`, MCP registration in `.mcp.json` and
`opencode.json`, handoff protocol stubs in `AGENTS.md`/`CLAUDE.md`.

Important: checkpoint hooks live at **user level only**. Never add
Stop/StopFailure/PreCompact hooks to a project's `.claude/settings.json` —
duplicate registration produces duplicate journal events.

### Upgrades

Upgrade a workstation with `aimem upgrade`, from any directory: it
checks the newest release's binary, installer and OpenCode plugin (or
those of the release `--release vX.Y.Z` names) against its `SHA256SUMS`,
then runs that release's installer in its user-level
mode, which does the steps below
([INSTALL-CLIENT.md, Upgrading](INSTALL-CLIENT.md#upgrading)). A client
older than the first release with the command, and an upgrade that needs
a knob, use the one-liner of the newer release. Do not swap binaries by
hand. Each one-liner fetches its boot script from a release
tag, and the script installs that release's binary, refusing one whose
hash is not in the release's `SHA256SUMS`. Run it from any directory:
when aimem is already installed the one-liner wires only a directory
that already holds `.aimem.json` (`aimem wire` wires any other), and it
never wires the home directory.
`AIMEM_USER_ONLY=1` upgrades the user level and wires nothing:

```sh
curl -fsSL https://raw.githubusercontent.com/BlackVS/aimem/v0.35.0/boot.sh | AIMEM_USER_ONLY=1 bash
```

The `VAR=value bash` form sets the knob for that `bash` only; your shell
keeps no `AIMEM_*` variable.

On Windows, set the knob just before the run and take it out again in a
`finally`, so it lives only for that run and your window keeps no
`AIMEM_*` variable:

```powershell
$env:AIMEM_USER_ONLY = 1; try { irm https://github.com/BlackVS/aimem/releases/download/v0.35.0/boot.ps1 | iex } finally { Remove-Item Env:AIMEM_USER_ONLY }
```

`$env:` is the whole process's environment: a knob set in your window
without the `finally` would stay set for every later run there. The
same form passes any other knob boot.ps1 reads.

On an existing installation the installer:

1. reads the installed version and asks the running service for its
   state root (a stopped service's binary answers `aimem state-root`,
   which reads the same environment and env file the service would);
2. stops only this installation's service (the systemd user unit, or on
   Windows the `aimem-serve` task and the serve processes of this
   binary), and the sync job that opens the same databases. The service
   stays down until step 4; the output names the size of the state it
   copies. On Linux and macOS the upgrade stops there if the service
   still answers after the stop;
3. copies the state root, without the socket, to
   **`<state root>.backup-<UTC time>`** beside it: by default
   `~/.local/state/aimem.backup-20261007T170945Z`, on Windows
   `%USERPROFILE%\.local\state\aimem.backup-…`, on a hub
   `~sessiond/.local/state/aimem.backup-…`. Another process of the
   service's user (an `aimem` command, a curation run started by hand)
   can still write the state root during the copy. On Linux and macOS a
   copy that changed while it was read is never kept, even though tar
   only warns "file changed as we read it": a database copied mid-write
   can be torn. The copy is taken again from scratch, up to three
   times; after the third, the upgrade stops with tar's message and a
   hint (`lsof +D <state root>` lists the writers), starts the service
   again and changes nothing. On Windows the installer lists the
   state root before and after the copy, and compares the copy with both
   lists. A backup that it keeps holds every file that stood still during
   the copy (the same size and time of the last write in both lists), at
   its size, and every database as it was. A database is a file whose name
   ends in `.db`, and its log one that ends in `.db-wal` or `.db-journal`
   and is not empty; a database under another name counts as any other
   file. Any other file that changed during the copy, such as a log or the
   queue of an open session, is in the backup but may lack its newest
   lines or end in a cut one; one that appeared or disappeared may be
   missing. `.db-shm` files do not count, because SQLite makes them again.
   A copy that does not hold this is also taken again, up to three times.
   Then the upgrade stops in the same way, and its message names up to
   five of the files that are missing, differ or changed. If a database
   changed, end the program that writes it and upgrade again. One cause of
   missing files is a state root in a directory where
   your account may modify files but has no full control: Windows then
   refuses to copy the files' permissions. The message names the right
   and, unless that directory is the root of a drive or a share, the
   `icacls` command that gives it;
4. swaps the binary, starts the service, and waits for health at the new
   version (`AIMEM_UPGRADE_WAIT`, 30 seconds);
5. if the new release does not answer at its version in time, stops it,
   puts the previous binary back, moves the state it left to
   `<state root>.failed-<UTC time>`, restores the copy, starts the
   previous release, and exits with an error that says so. `aimem
   upgrade` ends such a run with one line, `the upgrade to <release>
   failed and was rolled back: ...`, which repeats the installer's
   report, or says that the installer reported no rollback.

On Windows the rollback checks the copy in the same way before it puts it
in place. If the copy is not whole, or a program keeps a file of the
state root open, the installer leaves the state root whole where it is
and does not start the service. Its message says where both states are,
gives the command that restores the earlier one by hand with its
permissions, and says how to enable the scheduled sync again if it is
disabled. A rollback that was interrupted after it began its copy and
before that copy took the state root's place, or that moved the state root
away and could not put the copy there, leaves
`<state root>.restored-<UTC time>`, and the next upgrade stops until you
have moved that directory away. It also stops if it cannot list the
directory that holds the state root, because it then cannot tell whether
such a copy is there. A rollback that was interrupted before it began its
copy leaves the failed release's state in the state root and the state
from before the upgrade in the backup. The next upgrade does not notice
this: put the backup back first.

A schema move is one-way (a binary refuses a database newer than it
understands), which is why the copy is taken before the new release
first opens the state. The backup stays after a successful upgrade.
It holds everything the state root holds, credentials included, with
the same permissions. The installer keeps the newest two backups: after
an upgrade that came up healthy it removes the older
`<state root>.backup-<UTC time>` copies, and the older
`<state root>.failed-<UTC time>` copies beyond the newest two, and names
each one it removes. It removes nothing after a failed or rolled-back
upgrade, and nothing on an upgrade without a service manager. It touches
only directories named exactly that way beside the state root; a copy
you renamed, or one of another state root, stays.
On macOS the service is a launchd user agent, which the upgrade stops
and starts the same way. Without a service manager (`AIMEM_NO_SERVICE=1`
or `AIMEM_NO_SYSTEMD=1`, or no login session on a Mac) the installer
still takes the backup and swaps, but it refuses to run while an
unmanaged `aimem serve` answers, and leaves starting the service to you.

### Going back on a hub

An earlier release's hub one-liner, run as root, puts that release back.
When no store has moved to a new schema since (the upgrade notes in
CHANGELOG.md say so for each release), that is all. From an export
(`AIMEM_BASE`), also set `AIMEM_VERSION` to the release you go back to:
without it, the earlier script installs the release that the export's
`MANIFEST` names.

When a store has moved, the earlier release refuses it, and the state copy
from before the move has to go back first. What the hub wrote after that
copy is then lost in every store. The commands below are for a hub with
systemd and the default state root, `~sessiond/.local/state/aimem`. With
`hubdo` from the second block, `hubdo ~sessiond/.local/bin/aimem state-root`
prints your hub's; if it is another, write it instead. Stop and start a hub
without systemd as in "Installing without systemd" below. As root, list the
copies:

```sh
ls -d ~sessiond/.local/state/aimem.backup-*
```

The right copy is the one that the upgrade over the move made, which is not
always the newest. Put its path into the first line. Until it names a
directory, the rest does nothing:

```sh
copy=PATH-OF-THE-COPY
hubdo() { runuser -u sessiond -- env "XDG_RUNTIME_DIR=/run/user/$(id -u sessiond)" "$@"; }
[ -d "$copy" ] && {
  hubdo systemctl --user stop aimem-curate.timer aimem-curate.service &&
    hubdo systemctl --user stop aimem.service &&
    hubdo mv -T ~sessiond/.local/state/aimem ~sessiond/.local/state/aimem.set-aside &&
    hubdo mv -T "$copy" ~sessiond/.local/state/aimem &&
    echo "the copy is in place; now run the earlier release's one-liner"
}
```

Run the one-liner only after that last line: it starts the service and the
timer. Do not use `aimem upgrade --release` here: it is for a machine, and a
hub refuses it. If the one-liner fails, it can start the newer release
again, which moves the restored store once more; `aimem.set-aside` holds the
state from before you went back. With another `AIMEM_HUB_USER`, write that
name for `sessiond` everywhere.

## 2. Hub setup

The hub is the same binary run as a server. Throughout this manual
`hub.example.com` stands for your own host; a deployment may run several
physically separate hubs (see 3d) so that, say, work and personal
projects never share a server.

Fresh host (Debian/Ubuntu LXC or VM), as root — one command does user,
binary, env, units, timers:

```sh
curl -fsSL https://raw.githubusercontent.com/BlackVS/aimem/v0.35.0/install-hub.sh | bash
```

Knobs (env): `AIMEM_HUB_USER` (default sessiond), `AIMEM_HTTP_LISTEN`
(:8440), `AIMEM_HTTP_TOKEN` (generated if unset; the hub's admin
credential, kept in the env file, never printed and never put on a
client), `AIMEM_DOMAIN=<fqdn>` (generates a **self-signed** cert for that
name into `~/.config/aimem/tls/` and serves TLS — the installer prints
the certificate's pin at the end, and clients record it with
`aimem hub add ... --pin sha256-BASE64` (or the certificate with
`--ca-file cert.pem`) and keep verification on; `--insecure` skips
verification, is a last resort, and every path that carries an
individual credential (task tools, team setup, team mode) refuses it),
`AIMEM_TLS_CERT`/`AIMEM_TLS_KEY` (explicit cert paths; nothing set =
plain HTTP, which carries checkpoints but not the task tools, team setup
or team mode), `AIMEM_OPENAI_API_KEY` + `AIMEM_OPENAI_BASE_URL` + models
(enables the curation timer's LLM work), `AIMEM_PREBUILT=<file>` (a
binary installed as given, unverified), `AIMEM_PREBUILT_DIR=<dir>` or
`AIMEM_BASE=<export>` (see below; set only one of the three). Idempotent: run the newer
release's one-liner to upgrade, with the backup and rollback of
[Upgrades](#upgrades) (the hub's backup lands in
`~sessiond/.local/state/aimem.backup-<UTC time>`). Everything stateful
lives outside the binary — config
`~/.config/aimem/env`, certs `~/.config/aimem/tls/`, data
`~/.local/state/aimem/` — so an LXC backup captures the whole hub.

### Installing from an aiforge export

A closed network installs from an aiforge export: a copy of the
releases, taken on a connected machine and carried in on a local
directory, a share, or an internal https server. Its layout (format 1):

```text
<base>/MANIFEST                 aiforge-export 1
                                aimem v0.35.0
                                <product> <tag> ...
<base>/aimem/<tag>/             the release's assets as published,
                                with its SHA256SUMS
<base>/README.txt
```

`AIMEM_BASE` names the export to the boot scripts and to
`install-hub.sh`: an absolute directory (on Windows a drive path or a
`\\host\share` path) or an `https://` URL; plain http is refused. The
installer reads `<base>/MANIFEST` for the release unless `AIMEM_VERSION`
names one, then reads the binary, the installer and the OpenCode plugin
from `<base>/aimem/<tag>/` and checks each against that release's
`SHA256SUMS` before it uses it. With a base it contacts no other host.
Any of these stops it with a message naming the path, and nothing is
installed: `MANIFEST` missing while no `AIMEM_VERSION` is set, a format
other than `aiforge-export 1`, no `aimem` line, a missing file, a sum
that does not match. Several releases can sit side by side;
`MANIFEST` names the default.

```sh
# a workstation, the export mounted at /media/aiforge-export
AIMEM_BASE=/media/aiforge-export bash /media/aiforge-export/aimem/v0.35.0/boot.sh

# the same from an internal https server
curl -fsSL https://dist.example.internal/aiforge/aimem/v0.35.0/boot.sh | AIMEM_BASE=https://dist.example.internal/aiforge bash

# a hub, as root
AIMEM_BASE=/media/aiforge-export bash /media/aiforge-export/aimem/v0.35.0/install-hub.sh
```

On Windows, set `AIMEM_BASE` to the export (a drive path such as
`D:\aiforge-export`, a `\\host\share` path, or the https URL), copy the
export's `aimem\<tag>\boot.ps1` to a local folder and run the copy as a
file under `RemoteSigned`, removing the variable and the copy afterwards.
Windows PowerShell refuses to run an unsigned script straight from a
share named by a dotted host name or an address, as most shares are; the
copy runs, and `AIMEM_BASE` still names the share. The copy stops the
block when it fails, so a copy an interrupted earlier run left behind is
never run:

```powershell
$env:AIMEM_BASE = '\\fileserver.example.internal\aiforge-export'
$boot = Join-Path $env:TEMP 'aimem-boot.ps1'
try {
  Copy-Item -LiteralPath "$env:AIMEM_BASE\aimem\v0.35.0\boot.ps1" -Destination $boot -ErrorAction Stop
  powershell -NoProfile -ExecutionPolicy RemoteSigned -File $boot
} finally { Remove-Item Env:AIMEM_BASE; Remove-Item -LiteralPath $boot -ErrorAction SilentlyContinue }
```

From an https export, the hub's printed
`irm <base>/aimem/<tag>/boot.ps1 | iex` line works as well.

An https export served with a certificate from a private certificate
authority needs that authority trusted where the download runs. On
Linux, add it to the system store, which `curl` and `aimem upgrade` both
read (on Debian and Ubuntu, copy it into
`/usr/local/share/ca-certificates/` and run `update-ca-certificates`).
On Windows, add it to the machine's Trusted Root Certification
Authorities store, which PowerShell and `aimem upgrade` both read
(`Import-Certificate -FilePath ca.crt -CertStoreLocation Cert:\LocalMachine\Root`,
as an administrator). The installers keep verification on and take no
option to skip it.

Run with a base, `install-hub.sh` prints the client install command with
the same base, not the github.com one-liner. A workstation upgrades from
the export with `AIMEM_BASE=<base> aimem upgrade`. The command takes the
release `MANIFEST` names, or the one `--release` names, checks the same
three files against its `SHA256SUMS` and contacts no other host
([INSTALL-CLIENT.md, Upgrading](INSTALL-CLIENT.md#upgrading)). The
newer release's boot script from the export, as above, works as well. A
release older than the first one that publishes its installer files as
assets (`install.sh`, `install.ps1`, `aimem-opencode.ts`) cannot be
installed either way.

### Installing from a local directory

A host that should not download the binary from GitHub (a closed network
without an export, or a container hub that installs a build that has not
been released) installs it from a directory with `AIMEM_PREBUILT_DIR`. The directory holds
the release's own asset names: `aimem-linux-amd64` (or
`aimem-linux-arm64` on arm64) and `SHA256SUMS` with a line for it, which
is what you get by downloading those two assets of a release, or by
writing them from a local build (`sha256sum aimem-linux-amd64 > SHA256SUMS`).
The installer checks the binary against `SHA256SUMS` exactly as it checks
a download, and stops before anything is installed when the binary, the
sums file or its line is missing or the sum does not match. The version
installed is the binary's own (`AIMEM_VERSION` does not apply), and nothing
after that changes: the backup, the rollback and the process refresh run
as for a download.

```sh
AIMEM_PREBUILT_DIR=/srv/aimem-dist bash install-hub.sh
```

The script itself still has to reach the host: run a copy of
`install-hub.sh` of the same version, taken from the release's tag.
`AIMEM_PREBUILT` stays for a binary you vouch for yourself, such as one
you just built on this host; it is installed without a check.

### Installing without systemd

A container, or a host whose processes another supervisor runs, has no
systemd user manager. `AIMEM_NO_SERVICE=1` installs the hub there:

```sh
AIMEM_NO_SERVICE=1 AIMEM_PREBUILT_DIR=/srv/aimem-dist bash install-hub.sh
```

The installer creates the service user, stages and verifies the binary,
and writes the env file, the self-signed certificate (with `AIMEM_DOMAIN`)
and `curate-all.sh`, as in the service mode. It does not enable linger,
write the systemd units, start anything or check health, and it calls
neither `systemctl` nor `loginctl`. The last line it prints is the
command that starts the hub, for your supervisor to run as root:

```sh
runuser -u sessiond -- sh -c 'umask 077 && exec env -u XDG_RUNTIME_DIR HOME=/home/sessiond PATH=/home/sessiond/.local/bin:/usr/local/bin:/usr/bin:/bin /home/sessiond/.local/bin/aimem serve'
```

`aimem serve` reads the env file itself. Curation is yours to schedule as
well: run `~/.local/sbin/curate-all.sh` hourly as the service user, with the
env file's variables in its environment, as the timer would, and with
`XDG_RUNTIME_DIR` unset: the local socket's path follows that variable, and
the serve command clears it.

An upgrade cannot stop the hub, and nothing would start the new release,
so while anything answers on the env file's `AIMEM_HTTP_LISTEN` address
the installer refuses and changes nothing. Stop the hub, run the
installer again, then start the hub with the printed command. The state
backup is taken as in the service mode; a hub that does not come up is
yours to roll back with the backup the installer names. After an upgrade,
run `aimem process refresh` as the service user once the hub is up.

### What a hub serves

| Path | Auth | Contents |
|---|---|---|
| `/` | none | Status card: liveness, build, hostname, uptime. Nothing about what the hub holds. |
| `/v1/status` | none | The JSON behind that card. |
| `/admin` | none to load | The console shell. Holds no data; it asks for the hub token once (browser localStorage) and calls the API with it. |
| `/tasks` | none to load | The task page (list, detail, history, discussion). Holds no data; it asks for a token in the browser — an ordinary project token works, and sees exactly what the task service allows it. The list sorts by update time (newest first, the default), title, state or creation, a choice kept per browser; the board shows the newest tasks first in each column. **↻ refresh** reloads the list or the board from the hub without reloading the page, and the view shows when it was last loaded; nothing refreshes on its own. The list route takes the same choice as `order` (`id`, the API's default, `updated_desc`, `updated_asc`, `title`, `state`). The list's search field finds tasks by words in their title, objective, acceptance criteria, non-goals or comments, best match first, with the hit shown under each row; the sort is off while a search is active (the route's `q`, which takes no `order`). `/tasks?task=<id>` and `/tasks?task=<id>&comment=<id>` are the copyable links. |
| everything else | `Authorization: Bearer $AIMEM_HTTP_TOKEN` | The whole API — projects, memories, usage, logs, config. |

Those first four are the complete unauthenticated surface. Adding a
field to `/v1/status` is a disclosure decision: hubs listen on routable
names, so anything served there is served to the internet.

The port is 8440, not 443, because the hub runs as a **systemd `--user`**
service under an unprivileged account, and ports below 1024 need
`CAP_NET_BIND_SERVICE`. Moving to 443 means a root-owned socket unit, a
system unit with `AmbientCapabilities=CAP_NET_BIND_SERVICE`, or a
reverse proxy — not a change to `AIMEM_HTTP_LISTEN` alone. (`setcap` on
the binary would work until the next upgrade replaces it.)

Manual equivalent (what the script sets up):

1. Install binary (same install.sh, or copy the release binary).
2. `~/.config/aimem/env` (referenced by the unit's `EnvironmentFile`):

   ```sh
   AIMEM_HTTP_LISTEN=:8440
   AIMEM_HTTP_TOKEN=<bearer token>
   AIMEM_TLS_CERT=/path/fullchain.pem
   AIMEM_TLS_KEY=/path/privkey.pem
   # curation + embeddings (optional, enables LLM egress):
   AIMEM_OPENAI_API_KEY=<api key>
   AIMEM_OPENAI_BASE_URL=https://llm.example.com/v1   # omit for api.openai.com
   # Provider registry (console, Usage tab): a base URL is any http(s)
   # URL, a model server on this machine or the local network included.
   # The hub trusts its admin with this machine's network position; a hub
   # whose admin is not the machine's operator is not a supported
   # deployment. A plain http:// provider gets its key in clear text, so
   # keep it on this machine or its private network.
   # LLM call pacing (optional): outbound curate/embed calls are spaced
   # AIMEM_LLM_INTERVAL seconds apart (default 2; 0 disables) and retry
   # transient upstream blocks AIMEM_LLM_RETRIES times (default 3) with
   # backoff. On a detected rate-block the spacing widens adaptively
   # (doubling, capped, decaying on success) — Cloudflare-fronted
   # provider chains block bursts, not clients. Current pacing shows in
   # `aimem health` (llm_pace) and the TUI's Hub tab; block/retry events
   # log to stderr with an "aimem llmrate:" prefix.
   #AIMEM_LLM_INTERVAL=2
   #AIMEM_LLM_RETRIES=3
   AIMEM_CURATE_MODEL=gpt-4o-mini
   AIMEM_EMBED_MODEL="text-embedding-3-large"
   # the readability check's model (section 3e); unset, the second
   # stage is off:
   #AIMEM_TEXT_CHECK_MODEL=gpt-4o-mini
   ```

   Any OpenAI-compatible endpoint works here: the vendor API, a LiteLLM
   or vLLM proxy, Ollama. An endpoint outside this machine receives the
   project's text under its vendor's terms; section 3e, "Data sent to
   model providers", says what that means. Values containing spaces MUST be quoted (the
   file is also shell-sourced by scripts). Some newer model families
   reject a `temperature` field — the client already omits it; don't add
   one.
3. TLS certificate. `AIMEM_DOMAIN` generates a self-signed one to get
   started; replace it with a real certificate by pointing
   `AIMEM_TLS_CERT`/`AIMEM_TLS_KEY` at the files and restarting. Prefer
   delivering renewed certificates onto the hub from elsewhere over
   putting ACME or DNS-provider credentials on it — the hub holds every
   project's memory and should hold as few other secrets as possible.
4. Client-side secrets: keep the bearer token in a 0600 file, never
   committed. If you enable ssh sync, its key is authorized for the
   service user on the hub.

### Named tokens (per-machine credentials)

Every machine gets its own named token; the `AIMEM_HTTP_TOKEN` env token
is the hub's admin credential and belongs on no client. A named token is
revocable alone, carries a role, and stamps shared-document writes with
its name (so "who overwrote my handoff" is answered by authentication).
On the hub host:

```sh
aimem token add laptop                # role writer (default); secret printed ONCE
aimem token add ops --role admin
aimem token list                      # names and roles — no secrets exist to show
aimem token rm laptop                 # revoke = delete one line
```

A **writer** token covers what a workstation needs: events, sync,
recall, shared documents, MCP. **admin** adds config, providers,
rename, drop, retention, chapter tools, and logs. Secrets are stored as
sha256 digests in `<state-root>/tokens.json` (0600, host-local, never
synced); the `AIMEM_HTTP_TOKEN` env token keeps working as an implicit
admin. No restart needed — the registry is read per request. The full
route-by-route contract is served at `GET /v1/openapi.json` (bearer)
and shipped in the repo (`internal/server/openapi.json`).

#### Clients that hold the env token

Installers before 0.10.12 printed the env token as the client
credential, so a client set up from that output acts as hub admin: its
checkpoint pushes, syncs and document tools all carry admin authority. A
client holds the env token when the token in its hub entry (`hub.json`
in the client's aimem state directory; `aimem hub list` shows its first
six characters) is the hub's `AIMEM_HTTP_TOKEN`. To move each such
client to its own writer token:

1. On the hub host, as the service user: `aimem token add <machine>`.
2. On the client: `aimem hub add <name> <url> "<writer-token>"`, with
   `--pin sha256-...` (as the installer prints it) for a self-signed
   certificate. The entry keeps its task credential and its recorded
   trust; an `--insecure` flag that is not restated is dropped.
3. When no client holds the env token any more, replace
   `AIMEM_HTTP_TOKEN` in `~/.config/aimem/env` on the hub with a new
   random value, restart the service (`hubdo systemctl --user restart
   aimem`, with `hubdo` as in "Hub timers" below), and paste the new value
   into the console.

Step 3 ends the old token everywhere at once, so finish steps 1 and 2 on
every client first.

### Hub timers

The `systemctl --user` commands for the hub's units run as the service user
and need that user's runtime directory, which a plain `su` does not set. As
root on the hub's host, define this once in the shell, with your
`AIMEM_HUB_USER` for `sessiond` if you set one, and put `hubdo` before each
of them:

```sh
hubdo() { runuser -u sessiond -- env "XDG_RUNTIME_DIR=/run/user/$(id -u sessiond)" "$@"; }
```

For example, `hubdo systemctl --user status aimem-curate.service`. The
shorter `systemctl --user -M sessiond@` does not work on every host.

- `aimem-curate.timer` — hourly at :15 (+ <=5min jitter; drop-in
  `aimem-curate.timer.d/override.conf`) + `OnStartupSec=5min` +
  `Persistent=true`, runs `curate-all.sh`:
  `aimem curate --backend openai --all` then `aimem embed --all`.
  Hourly is cheap: projects with no new events cost zero LLM calls,
  re-extractions reassert, and semantic dedup (v0.1.33; threshold
  `AIMEM_DEDUP_SIM`, default 0.90, 0 disables) folds rephrased twins
  onto the existing fact instead of inserting duplicates. The 04:xx UTC
  run additionally sweeps pre-existing twins with `aimem dedup --all`
  (v0.1.35; retroactive fold, audited, pure local vector math).
  The hub VM is often powered off overnight, so the boot trigger and
  persistent catch-up guarantee maintenance still happens whenever the
  hub comes up (the service user has linger enabled, so its timers start
  at boot). If the model endpoint is on an internal network, the hub
  needs a route to it.
- The `claude` backend runs `claude -p` with `--tools ""` and
  `--strict-mcp-config`: no built-in tools and no MCP servers, because it
  reads journal text that any writer authored. The CLI must accept both
  flags; Claude Code 2.1 and later does. It also runs with a minimal
  environment. Its credential must be one of `CLAUDE_CODE_OAUTH_TOKEN`,
  `ANTHROPIC_API_KEY` or `ANTHROPIC_AUTH_TOKEN` in the env file, or the
  CLI's own login under the service user's home. `ANTHROPIC_BASE_URL`,
  `CLAUDE_CONFIG_DIR` and `CLAUDE_CODE_GIT_BASH_PATH` pass too. No `AIMEM_*` variable reaches the
  CLI, so the admin token and the provider keys stay with the hub.
- The console's Health tab says how the last run ended, and so does
  `aimem health` on the hub, under `curation`: when it ended, when one last
  succeeded, and for a failing one the class of the failure (the provider
  refused the key, is unreachable, has no credit, answers with an error, or
  is not configured; or the hub's budget is spent). The mark in the page's
  header then reads "curation failing" instead of a plain "ok"; `status` in
  the health answer stays `ok`, since the service itself answers. A page
  that stays open and visible reads this again every five minutes. The runs
  write it to `curation.json` in the state root when they end: `aimem curate
  --all` and `aimem embed --all`, from the timer or by hand. A run of one
  project, a dry run, `aimem dedup` and `aimem doc` write nothing there. The
  file holds the class, the HTTP status, times and counts, and nothing of a
  provider's answer; the journal has that. After an upgrade from a release
  without this record, the page says "no run recorded yet" until the first
  run ends.
- A run that is killed before its end writes nothing, so the page then shows
  the run before it, with its age. When no run has ended for more than three
  intervals, counted from the last end or from the service's start if that
  is later, the page calls curation failing. Embeddings follow the same rule
  by their own last end, so when the whole schedule stops, both are called
  failing. `curate-all.sh` states the
  interval, 3600 seconds. If you change the timer, set
  `AIMEM_CURATE_INTERVAL` in the env file to the new number of seconds (60
  to 2678400), or to 0 for runs without a fixed interval, which are never
  called overdue.
- To switch curation off for good, stop the timer (`hubdo systemctl --user
  disable --now aimem-curate.timer`), then a run that is still active
  (`hubdo systemctl --user stop aimem-curate.service`), which would write its
  record at its end, and remove `curation.json` from the state root.
  Otherwise the page goes on to report the runs that no longer come. Every
  hub upgrade enables and starts the timer again, so do all three once more
  after each upgrade.
- To run curation by hand, start the unit: `hubdo systemctl --user start
  aimem-curate.service`. `aimem curate --all` in a shell reads the env file
  too, but without `AIMEM_CURATE_BACKEND` there it takes the `claude`
  backend, where `curate-all.sh` takes `openai`; give `--backend` then. The
  page shows how that run ended as it shows a run of the timer.
- Check runs: `journalctl --user -u aimem-curate.service`; per-project
  reports include token usage. A run that ends as **failed**, with status
  6 in `systemctl --user status aimem-curate.service`, met a provider that
  refuses the account. Its journal carries one line, `aimem: provider
  refused the account (HTTP 429, insufficient_quota): <the provider's
  message>. Waiting will not cure this: ...`. The provider has no credit
  or quota left for the account, or refuses its key. Waiting does not cure
  it. The refused command stops at its first store, so that kind of call
  does nothing until the account is restored at the provider; the run's
  other steps still run (embeddings may come from an account that works),
  and the next hourly run goes on by itself. `aimem health` lists the
  newest refusal of each kind of call (`completions`, `embeddings`,
  `text_check`, `claude_cli`) in `llm_pace.last_refusal`, and the TUI's
  Hub tab shows each, until a call of that kind succeeds again. A refused
  key is listed with its status and kind only; the provider's message,
  which can quote part of the key, stays in the journal line. A real rate
  block (a plain 429, a 5xx, a block page) is still retried and widens the
  spacing instead. Since v0.1.85 the headless `claude`
  backend counts its cached prompt tokens too (they are most of the
  run), so token totals are comparable across backends — with one
  caveat: cache-read tokens are much cheaper per token, so raw counts
  slightly overstate the claude backend's relative cost (the safe
  direction for the budget brake). For paid APIs the provider's own
  spend page remains the authoritative ledger — `aimem budget` is a
  brake, not an accountant.

## 3. Connect a workstation to the hub

Mint the machine a writer token on the hub (`aimem token add
<machine>` — see "Named tokens" above), then:

```sh
aimem hub add home https://hub.example.com:8440 "$(cat ~/.config/aimem/hub_token)"
```

Add `--pin sha256-...`, as the hub installer printed it, when the hub
serves its self-signed certificate. The token is the machine's own
writer token, never the hub's env token.

Real-time push is then automatic on every checkpoint (hub outage spools
locally, flushes on next contact). Anti-entropy sync — the leg that
also PULLS curated knowledge down to this machine — runs periodically
(`aimem sync --all-hubs`; Linux `aimem-sync.timer`, Windows the
`aimem-sync` scheduled task) **over the hub's HTTPS API** with the same
token: no ssh account, no keys. A hub that predates the `/v1/sync`
routes falls back to its configured ssh destination with a warning —
upgrade it and the ssh key can be retired.

### 3d. Multiple hubs (separate work/home data)

One machine can push different projects to different hubs so their data
lives on physically separate servers. Hubs are named in
`<state-root>/hub.json`; the legacy single-hub config keeps working as a
hub named `default`.

```sh
aimem hub add work https://hub.example.com:8440  <token> --default
aimem hub add home https://hub2.example.com:8440 <token>
aimem hub              # list (default marked *)
aimem hub default home # change default
aimem hub rm home
```

(`--sync <ssh-dest>` on `hub add` is only needed for a hub old enough
to lack the sync API.)

A project binds to a hub in its `.aimem.json`:
`{"project":"budget","hub":"home","groups":[...]}` — unbound projects
use the default hub. The binding rides on every event push (like
groups) and is stored as project meta, which is what partitions sync:

- **Real-time push** routes each checkpoint to its project's hub, with
  a per-hub spool (one hub down never blocks or misroutes another).
- **`aimem sync --hub <name>`** exchanges only that hub's bound
  projects (plus the `user` DB and the groups those projects declare)
  with that hub, both directions carrying the filter. `--all-hubs`
  loops every configured hub — that is what the timer/task runs. The
  plain `aimem sync <dest>` form refuses to run when several hubs are
  configured (it would cross-pollinate them).
- Group config edits (`aimem group`) push to every hub that has a
  member project of that group. Only the keys this machine holds are
  sent, so an edit never clears a key on the hub.

Sync treats a group's config (`about`, `policy`, `chapters`,
`features`) as fill-only: a key empty on one side is filled from the
other, and a key both sides hold with different values is kept on each
side and reported at every sync. Two commands make one side's value the
common one, over the hub's API with the hub entry's token:

- `aimem group <name> --hub <hub>` prints this machine's config and the
  hub's side by side, with the keys that differ.
- `aimem group <name> --publish [--hub <hub>]` writes this machine's
  keys over the hub's. A key empty here is not sent. The hub checks each
  value as for any edit (`chapters` names, `policy` all or domain).
- `aimem group <name> --adopt [--hub <hub>]` writes the hub's keys over
  this machine's, after the same checks. A key empty on the hub keeps
  the local value.

Each prints one line per key and exits non-zero when any key failed. A
hub that cannot be reached, or does not answer within 10 seconds, stops
the command at that key; the remaining keys are not tried.
`--hub` may be left out when the group's projects use one hub. A
publish reaches the hub only: every other machine that already holds a
value keeps it, and is told at its next sync, until someone runs
`--adopt` there. Any machine holding the hub's writer token can replace
a group's config on the hub; that was so before these commands too.

Hub names are machine-local config, but use the same names everywhere —
the binding stored in `.aimem.json` travels with the repo. The TUI Hub
tab shows every configured hub with its own gauges.

## 3b. Custom-provider model limits (OpenCode)

OpenCode does not read `max_input_tokens` from an OpenAI-compatible
`/v1/models`; custom-provider models default to context limit 0 (unknown).
Declare limits explicitly in `~/.config/opencode/opencode.jsonc` so both
OpenCode's auto-compaction and the aimem 80% context warning have the
right denominator:

```jsonc
"provider": { "myproxy": { "models": {
  "my-model": { "name": "My Model",
                "limit": { "context": 128000, "output": 16000 } }
} } }
```

The values come from the proxy itself (`GET /v1/models` →
`max_input_tokens`/`max_output_tokens`). The aimem plugin warns only when
the model's limit is known (or `AIMEM_CTX_LIMIT` is set) — unknown limits
produce no warning rather than a wrong one. With a known limit, three
knobs. Put them in `~/.config/aimem/env` — the plugin folds that file
exactly like the CLI does (process env wins), so the machine's one aimem
config file tunes everything; restart OpenCode to apply:

- `AIMEM_CTX_WARN_FRACTION` (default 0.8) — first warning threshold;
  warnings then repeat every 5%, so one missed toast is not the last
  word before the hard context error. OpenCode 2 has no toast API:
  there the warning goes to the model, as a system note on each
  request past the threshold, and to the OpenCode server log.
- `AIMEM_AUTO_COMPACT=<fraction>` (e.g. 0.9; unset = off) — trigger
  compaction automatically at that fill, while the summarizer still has
  room to run. The journal, compaction marker, and handoff injection
  make the "prepare" half automatic; this closes the loop for long
  unattended tasks. OpenCode 1.x only: OpenCode 2 plugins cannot
  request compaction, so on 2.x use its `compaction` settings
  (`auto`, `buffer`, `keep.tokens`) instead.
- `AIMEM_CTX_LIMIT` — hard override of the model's context limit.

A project can override the host in its `.aimem.json` —
`{"auto_compact": 0.3, "ctx_warn_fraction": 0.25}` — for models that
degrade mid-context ("lost in the middle") long before the window
fills. Precedence: process env > project > env file > default; values
above 1 read as percent (30 == 0.3).

## 3c. Curation budgets (paid-API brake)

`aimem budget` caps curation spend per window; enforcement is pre-spend
(usage + worst-case projection of the next run must fit the cap), so a
cap can never be overrun — runs are refused with "budget exhausted"
(`curate --force` bypasses deliberately).

```sh
aimem budget --daily 500k --monthly '$10'   # combined tokens or USD
aimem budget --daily 'in:2M,out:300k'         # separate in/out caps (prices differ)
aimem budget                                # show usage vs limits
aimem budget --reset                        # restart windows (history kept)
aimem budget --unlimited                    # remove
aimem budget -p <project> --daily 100k      # per-project override
```

USD caps need prices (USD per 1M tokens) in the env:
`AIMEM_PRICE_IN` / `AIMEM_PRICE_OUT` — without them a USD cap refuses to
run at all (never spend unpriced); unpriced recorded runs are charged at
these prices when counting usage. The openai backend also records
LiteLLM's `x-litellm-response-cost` header when present. NOTE: budget
config is machine-local (meta does not sync) — set it on the hub too,
where the hourly curation actually runs. The TUI AI tab shows global
budget windows with a warning at 80%.

The console's Health tab shows the hub's global caps with their use, and
says so when there is no monthly cap. From 80% of the monthly cap, and
whenever the next run no longer fits under it, the tab also gives the
command that changes the cap, to be run on the hub host as the service's
user. `--monthly` replaces the whole monthly cap, so the command names each
number the cap has now, for example `aimem budget --monthly in:N,out:N`.
Under a cap in USD without prices no run can start, and another cap in USD
does not help: set both prices in the env file, or a cap in tokens. The
service reads the prices when it starts, so restart it after you set them;
until then the tab goes on to say that no price is set.
The next run must fit whole (see above), so curation stops before 100%, and
under a small cap even before 80%. The hub computes the numbers at most once
a minute. When the stores do not answer in time, the tab shows the numbers
before them with their age, or says "not computed" when there are none, as
can happen right after a start. It says "not computed" also when a recorded
cost or a price is not a finite number. `aimem health` has the numbers under
`curation.budget`.

## 3e. Readability check on task writes

The hub refuses task text that is not readable prose, under the rule in
[WRITING-PERSISTED-TEXT.md](WRITING-PERSISTED-TEXT.md). It checks the
comment body on `POST /v1/tasks/{id}/comments`, and the title,
objective, acceptance criteria, non-goals, next action and blocker on
task create, update and triage, and on a team coordinator's edit of a
managed task (`team_edit`). On an update, a triage or an edit it checks
only the fields the write changes, so text stored before this check existed
never blocks an unrelated change. A refused write answers HTTP 422 with
code `unreadable_text`. The answer names the field, the first flagged
span, the reason, the rule's section and a one-sentence fix, and the MCP
task tools pass it to the agent unchanged, so the agent can correct the
text and retry. There is no per-project switch: the rule belongs to the
product.

The hub has one switch for the whole check, `AIMEM_TEXT_CHECK=off` in
its env file. It is the way out when the filter refuses text that is
readable, until a fixed release is installed. With the switch off, the
hub stores task text unchecked, the model stage is off too, and
`aimem health` shows `"filter": "off"` under `text_check`. Unset or
`on` is the default. Any other value is logged as a warning and leaves
the check on, so a mistyped switch never turns it off. Like the model
keys, the switch takes effect when `aimem.service` restarts.

The check has two stages:

1. **The filter** always runs first and makes no model call. It cuts out
   exact text (code spans and fenced blocks, URLs, paths, ids and hashes,
   versions, identifiers and flags) and then looks for words glued to
   numbers (`Checkpoint74files`, `approval573`), text with almost no
   spaces, and sentences run together without a space after their
   punctuation. Text it passes is stored at once.
2. **The model** is asked only about text the filter flagged, and it can
   only relax the filter's verdict. A small model gets the flagged span
   with at most 300 bytes of context on each side and answers one word:
   READABLE stores the text, and SHORTHAND refuses it. Without a model,
   or on a timeout (5 seconds, including the shared LLM call spacing), an
   error, an unclear answer or a reached daily cap, the filter's verdict
   stands and the text is refused. The refusal says which stage decided:
   "the filter alone", or "the filter, confirmed by the model".

The second stage's model is its own setting, beside the curation and
embedding models in the console's Setup tab and in the hub's env file:

```sh
#AIMEM_TEXT_CHECK=off                  # the whole check off, the filter included
#AIMEM_TEXT_CHECK_MODEL=small-model    # unset or empty: stage off (the default)
#AIMEM_TEXT_CHECK_DAILY_CALLS=200      # model calls per UTC day; 0: stage off
```

The stage is off until `AIMEM_TEXT_CHECK_MODEL` names a model, even on a
hub where curation runs, so no task text goes to a model provider until
you choose one (see "Data sent to model providers" below). The model is resolved
through the provider registry like `AIMEM_EMBED_MODEL`, and it must be an
OpenAI-compatible endpoint (the `openai` kind). The daily cap is counted
before each call, a failed call included, in `textcheck.json` under the
state root. Changes take effect when `aimem.service` restarts.
`aimem health` shows the check under `text_check`: whether the filter
runs (`filter`), and the stage, on with its model and today's calls, or
off with the reason. The
console shows the same line under the models.

### Reporting text stored before the check

On the hub host, `aimem tasks text-check` runs the filter over a
project's existing task fields and comments and prints what it would
refuse today. It reads through the local service and changes nothing,
and it never asks the model, so the report is the filter's view:

```sh
aimem tasks text-check -p demo                     # every task, archived ones included
aimem tasks text-check -p demo --since 2026-10-01  # fields updated and comments written since
```

Each flagged field or comment is one line, followed by a summary:

```text
task 01a119cc-0a7c-7000-8000-000000000001 objective: "All11containersremoved" (words and numbers joined together)
task 01a119cc-0a7c-7000-8000-000000000001 comment 3 by rc-agent at 2026-10-08T14:02:11Z: "CI409" (words and numbers joined together)
project demo: 12 tasks, 72 fields and 40 comments checked, 2 flagged (the filter alone; nothing was changed)
```

### Giving the stage a model at little or no cost

Each option below is a provider of the existing `openai` kind, added in
the console's Setup tab (name, base URL and token), with the model bound
to it and chosen as the text check model. Model ids and URLs below are as
of 2026-10-24; vendors change both, so check the vendor's model list (the
console's model list button asks the provider).

- **A hosted free tier.** Google's Gemini API has a free tier through
  Google AI Studio, where you create the API key. Base URL
  `https://generativelanguage.googleapis.com/v1beta/openai`, model
  `gemini-3.5-flash-lite`. A free tier may use the submitted text to
  improve the vendor's products, and people may review it, so it is not
  for confidential projects. It also has rate limits: when the tier
  throttles, the stage falls back to the filter alone and those writes
  are refused.
- **A local model.** An OpenAI-compatible server on the hub's own machine
  or network, such as Ollama (`http://127.0.0.1:11434/v1`), llama.cpp's
  server or vLLM, keeps the text inside your network. This is the choice
  for a closed network or a confidential project. The provider needs a
  token, so give any non-empty value when the server checks none.
- **A paid API.** Any vendor's API at a small, cheap model. The stage
  sends a few hundred tokens per flagged write and only for flagged
  writes, and the daily cap bounds the rest.

A subscription CLI, such as the `claude` provider kind that curation can
use, is not an option for this stage. The hub is a server, and the stage
runs on every flagged write from every agent on the hub, which a
subscription's terms of use do not cover.

### Data sent to model providers

Every model outside this machine receives the project's text. For the
text check, a flagged comment or task field is sent with its context to
the provider you configured. For curation, batches of the journal are
sent. Whatever that text holds leaves the machine: names, hosts,
credentials pasted by mistake, commercial or personal information. It is
then governed by that vendor's terms, retention and training rules. This
holds on a free tier and on a paid plan, and through an API key as much
as through a subscription. You decide, per hub and per provider, whether
that is acceptable for the projects the hub serves. For a confidential
project, use a local model or leave the stage off. When you save a
provider whose base URL is not on this machine or a private network, the
console shows a one-line pointer to this section.

## 4. Embeddings on a workstation (optional)

Add to `~/.config/aimem/env` (then `systemctl --user restart aimem`):

```sh
AIMEM_OPENAI_API_KEY=<key>
AIMEM_EMBED_MODEL="Text Embedding 3 Large"
```

Backfill: `aimem embed --all`. The CLI folds `~/.config/aimem/env` into
its own environment for any `AIMEM_*` variable not already set (process
env wins), so interactive `aimem embed`/`curate`/`tui` see the same
config as the systemd units — no manual `export` needed.

Embeddings are machine-local derived data
and are not synced — but `aimem sync` runs an embed backfill
automatically after each successful memory sync (when the env above is
configured), and the hub does it after each hourly curation run, so no
manual step remains.
Embed spend is metered into the run history and budget-gated.
Unset env = BM25-only recall — everything still works.

### Changing the embedding model

You can change the embedding model, or the provider that serves it, at
any time. The facts are kept as text, and a vector is a derived row
stored under its *embedding key*: the model's upstream name, or
`<model>@<dim>` when `AIMEM_EMBED_DIM` is set. Recall, curation's
dedup and `aimem dedup` read only the vectors of the current key, so
two models' spaces never mix. A change loses nothing: the old key's
vectors stay until you remove them, and the new key is filled from the
texts.

**The order without a dip.** Fill the new key first, then switch:

```sh
# 1. On the hub host, as the service user: embed every live fact under
#    the new model. The model named on the command line wins over the
#    env file for this one command; the service and the timer go on
#    with the old model meanwhile.
AIMEM_EMBED_MODEL="<new model>" aimem embed --all
# 2. Switch: the console's setup tab (save models), or
#    PUT /v1/config/models. The running service embeds queries with
#    the new model from that moment; no restart. A model the service
#    cannot serve, or "(off)", turns semantic recall off at that
#    moment just as well: recall then ranks by keywords only.
# 3. Fill what the timer curated between step 1 and step 2 (a few
#    facts, written under the old key only):
aimem embed --all
```

On a Windows hub, step 1 is
`$env:AIMEM_EMBED_MODEL = "<new model>"; aimem embed --all` in a new
PowerShell window. The save changes the model only, not
`AIMEM_EMBED_DIM`. When the new model needs another dimension setting,
name it the same way for step 1 (`AIMEM_EMBED_DIM=<n>`, or `0` for the
model's own size), then set both lines in the env file and restart the
service in place of step 2.

**Switching first.** If you save the new model before filling its key,
nothing is lost, but for a while the semantic leg of recall sees only
the facts already embedded under the new key. Recall still finds every
fact by its words (BM25). The save's answer says how many projects
still lack vectors. The hourly timer fills them: each curation run
first embeds the facts of every project it writes to, before its
dedup, so it never admits a rephrased twin against a half-filled
space. A project it cannot complete in that run (an outage, the
budget, a different dimension under the key) is written without the
dedup, and the run report names it in `dedup_skipped`. Run
`aimem embed --all` yourself to finish at once.

**Seeing the coverage.** The console's setup tab shows the key the
service queries with and how many live facts have a vector under it,
naming the projects that miss some. The TUI's embed column counts the
same key, named on its AI line. `GET /v1/config/models` reports the
service's key as `embed.key` ("" when semantic recall is off, with the
reason in `embed.why`). `aimem embed --keys --all` lists every key
stored, with its vectors, their length and size; a key holding two
lengths shows as two lines.

**Rolling back.** Save the old model again. Its vectors are still there,
so recall uses them at once; run `aimem embed --all` for the facts
written since the change.

**Removing the old vectors**, once you no longer want the rollback:

```sh
aimem embed --drop "<old key>" --all --dry-run   # what would go: vectors and bytes
aimem embed --drop "<old key>" --all
```

Nothing is removed automatically. `--drop` refuses the key this
command's configuration resolves to, then hands the drop to the
running service (`POST /v1/config/embeddings/drop`, an admin route,
over the local socket). The service refuses the key it queries with
and the key its env file names at that moment, and holds the lock a
models save takes for the whole drop, so no save can make the key
live while its vectors go: a save in that time waits. The wait is
short: one store of 20,000 vectors of 1,536 floats (about 120 MB of
rows) drops in about 0.2 s on an SSD; a slower disk takes longer, and
the drop handles one store after another. The service gives a drop up
to 10 minutes. When a project fails, the drop stops there: the command
lists what was removed in the projects before it and names the one it
stopped at; run it again after fixing that store. The dry run reads
each store read-only and changes nothing, not even an older store's
schema; the real drop opens each store as every command does, which
first brings an older store up to the current schema. A project
directory without a database is skipped by both. When the service
cannot be reached, or is an older release without the route, the
command refuses. When the request went out but its answer was lost,
the command says the outcome is unknown: check with
`aimem embed --keys --all`. The database files shrink at the next
`VACUUM`.

**The same name through another provider.** The key is the model's
upstream name, not its provider or its local binding name: two
bindings of one upstream model share one key, as aliases intend, so
moving a model between a proxy and its upstream keeps its vectors.
Check the key you get before you rely on it: the console's setup tab
(or `embed.key` of `GET /v1/config/models`) names it after the save.
Only keep one key when the new provider serves the same model under
that name. If it serves a different model, its vectors would sit in
the old model's space; a new local binding name does not help, since
it resolves to the same upstream name. Either set `AIMEM_EMBED_DIM`,
which makes the key `<model>@<dim>`, or rebuild the key:

```sh
# 0. Stop every writer of vectors, and let a running one finish: a run
#    that fetched old-model vectors before the drop would store them
#    under the emptied key afterwards. As the service user on the hub:
systemctl --user stop aimem-curate.timer
systemctl --user is-active aimem-curate.service
#    Repeat the last line until it prints "inactive" or "failed".
#    "activating" means a curation pass is still running (the unit is
#    a oneshot): never proceed on it. Do not start
#    `aimem embed`, `aimem curate` or `aimem sync` (which embeds what
#    it pulls) meanwhile.
# 1. Turn embeddings off: the console's setup tab, embed model "(off)",
#    save. Recall ranks by keywords only from that moment.
# 2. Remove the key's vectors (no save and no env file names it now):
aimem embed --drop "<key>" --all
# 3. Save the model again in the setup tab.
# 4. Embed every live fact with the model the provider serves now:
aimem embed --all
# 5. Start the writers again:
systemctl --user start aimem-curate.timer
```

On a hub where curation or `aimem sync` runs from another schedule (a
Windows hub, or a schedule of your own), disable that task in step 0
and enable it again in step 5. With a second embedding model at hand
you can save that one in step 1 instead of "(off)", so semantic recall
goes on meanwhile.
One case is caught on its own: a vector of another length than the
stored vectors of its key is refused by every writer (`aimem embed`
stops with the reason, and curation skips its dedup and names the
project), and recall logs the mismatch and ranks those facts by their
words alone.

### Enabling tasks for a project

For the complete enablement, user/grant/token and agent setup sequence,
see the [Kanban quickstart](KANBAN-QUICKSTART.md).
To redact or edit a task comment that holds text which must not be
there, see [Redact or edit a comment](KANBAN-QUICKSTART.md#redact-or-edit-a-comment).

Tasks (the Kanban work: the `/tasks` page, the task routes, the MCP task
tools) are off for a project until an admin switches them on. Most
projects on a hub are journals and memories and never need them.

```sh
aimem tasks on  -p <project>     # on the hub host, as the service user
aimem tasks off -p <project>
```

The console offers the same switch in a project's menu ("tasks (Kanban):
switch on / off"), and the admin API is `PUT /v1/projects/<p>/meta/tasks`
with `{"value":"on"}` or `"off"`; a writer token cannot set it. Switching
off refuses every task mutation immediately, for every credential, and
keeps the tasks readable through their links; switching on again resumes.
On upgrade to the first release with this setting, every project that
already held a task was switched on once; nothing switches a project on
after that except an admin. An agent whose session started with tasks on
gets one notice when the hub turns them off, and needs a session restart
to see the tools again after they are switched back on.

#### The hub side of a new project in one command

`aimem project onboard` composes the separate commands on the hub host,
over the local socket, and adds no route:

```sh
aimem project onboard <project> --user <name> [--process <repo> <tag>] [--manifest <path>] \
  [--repo-kind github|gitea|gitlab --repo-url <clone URL>] \
  [--external required --reviewer <forge account> | --external none] \
  [--scope-owner <forge account>]... \
  [--expires TIME|DATE|+Nd] [--label <label>] [--output FILE|-] [--new-token]
```

In order, it turns tasks on (which creates a project the hub does not
know yet), selects the process, grants the user the project, makes
sure the user holds a live token that can write to it, and records the
project's repository, its review gates and its scope owners, those that you
name. The process is
the one `--process` names, resolved by tag as `aimem process select`
resolves it; without `--process`, the hub's default process; with
neither, the step stays open and the checklist names the command. A
project that already has a process keeps it: a `--process` naming
another one is refused with the `aimem process select ... --expect`
command that changes it. A user who already holds a write grant, directly
or through a group, is not granted again; a direct read grant is raised to
write.

The token step issues nothing when the user already holds a live token
that writes to the project, user-scoped or scoped to this project.
Otherwise it issues a project-scoped token, labelled with the project ID
unless `--label` names another, expiring in 90 days unless `--expires`
says otherwise. Its secret goes to `--output` exactly as `aimem access
token-issue` writes it: a new owner-only file, or `-` for a pipe. With
`--output -` the whole report goes to standard error, also when no token is
issued, so standard output holds the secret or nothing. `--new-token` issues
one even when the user already has a writer.

`--repo-kind` and `--repo-url`, `--external` with `--reviewer`, and
`--scope-owner` take what `aimem project repo set` and `aimem project gates
set` take. `--external required` and `--scope-owner` need a repository, named
in the same command or recorded before. For each of the three records:

| Recorded before the run | Named in the run | Result |
| --- | --- | --- |
| nothing | yes | recorded; a repository with the access `write` |
| the same value | yes | nothing written, reported as already recorded |
| another value | yes | the whole run is refused before any change, with both values and the command that changes the record |
| anything | no | only reported |

One case is left in which a run replaces a record: another command writes it
after this run's check and before this run's own write. The run then prints
`REPLACED` with the previous value and the new one, and ends with an error;
decide which of the two is right. This holds also for a repository that was
recorded meanwhile with the same URL and the access `read`, because the run
writes `write`. If the other command recorded the same value, the run prints
`recorded` as usual.

When the hub's answer to a write does not arrive whole, the run stops and says
that it is not known whether the value was recorded, nor whether it replaced
one that another command recorded meanwhile. `aimem project show --project
<project>` then shows what is recorded, with who set it and when. A second run
that reports the record as already recorded says what the hub holds now, not
what the first run did.

A repository is the same when its kind and URL are the same, character for
character; its recorded access is reported and not compared. Accounts are
compared without letter case, and the scope owners without order. When no
review gates are recorded after the run, the command names, as a hint, the
external reviewers that this hub's other projects on the same forge host
record. It does not choose one.

Every input is checked before the first change: the user (an unknown
name is refused with the users that exist, and a disabled user is
refused), the expiry, the process tag, the three records, and `--output`
when a token will be issued: its directory exists and the path does not. A
refusal changes nothing. The file itself is created directly before the token
is asked for. If that fails, because the directory cannot be written or the
path was taken meanwhile, no token is issued and the steps before it stay
done; the same command with another `--output` does the rest.

A second run reports each step as it finds it and issues nothing. If a run is
interrupted, run the same command again: it does what is missing. Leave out
`--new-token` once its token is issued. The token step itself cannot be made
one write. An interruption between creating the file and writing the secret
leaves an empty file, with or without an issued token:

- With one, the second run issues nothing and does the rest, but nobody has
  the secret. `--new-token` with a new `--output` issues another token.
- Without one, the second run refuses the existing path before any change. Name
  another `--output`.

The command ends with the project's readiness checklist.

`aimem project repo set`, `repo clear`, `gates set` and `gates clear` write the
store of the machine they run on. In a directory that works with a hub, by its
own binding or by this machine's default hub, they print a warning on standard
error that says so, and still write. On a workstation that is the wrong store:
run them on the hub host. A hub host that lists other hubs, for its peers, can
print the warning too.

### Selecting a project's process documents

When a project's tasks are on, its agents receive the process documents
at session start: the handbook (states, who moves a task, evidence and
review rules), the checklists that gate READY and DONE, and where the
task templates are. The files live in a Git repository; the hub stores
the selection (repository, commit, manifest) and, with it, the files of
that version (the set), and serves them to each member under its project
grant. A member machine needs neither Git nor access to the repository.

The process repository is separate from the hub. aimem's own repository
carries the reference set at `processes/aimem/`, the default manifest
path, so `https://github.com/BlackVS/aimem.git` at a release tag selects
it. Below, `https://example.com/team/process.git` stands for your own
repository, started from a copy of `processes/aimem`.

**The hub's default process.** Most hubs run one process for every
project. Set it once, by a tag, and `aimem tasks on -p <project>` selects
it for each project that has no process:

```sh
aimem process default set https://github.com/BlackVS/aimem.git v0.10.14   # or: <repo> <tag> <manifest>
aimem process default show
aimem process default clear
```

`default set` resolves the tag and reads and checks the set exactly as
`select` does, so a tag the repository lacks, or a set that does not
validate, is refused before anything is stored. The hub stores the
repository, the tag, the commit the tag held, the manifest and the set's
digest in `process-default.json` in its state root, and the set's files
in `process-default-set.json` beside it: instance configuration, which
the installer's state backup carries. `default show` prints them, with
when and by whom the default was set and whether the files are kept.

**On a hub host without network access**, set the default from an
archive. On a machine with access to the repository, `aimem process
export <repo> <commit> <manifest>` writes the archive and its
`SHA256SUMS` line (a forge's source tarball of the tag's commit works
too); carry both over and run:

```sh
aimem process default set https://github.com/BlackVS/aimem.git v0.10.14 \
    --from-archive aimem-0123456789ab.tar.gz --sums SHA256SUMS
```

This reads nothing over the network. The archive must match its
`SHA256SUMS` line, as `select --from-archive` requires; the commit is the
one the archive records (`process export` and `git archive` write it),
and the tag is taken as given, since nothing can check it offline. An
archive that records no commit, such as one exported by 0.10.16 or
earlier, is refused with the next step.

`tasks on` for a project with no process then selects the default's
commit, with its tag recorded as the selection's ref, takes the set the
hub keeps for it, checks that it is the set the default was stored
with, and prints `applied the hub's default process: <set> (tag <tag>,
commit <commit>)`. It needs neither Git nor the forge. A default set by
0.10.16, which kept no files, is applied by reading the set at its
commit from the repository again, as before; setting it again keeps the
files. The selection is an ordinary one: `process show`,
`--expect` and the history treat it like any other. A tag moved after
`default set` does not change what is applied; set the default again to
follow it. A project that already has a process keeps it, `--no-process`
turns tasks on without selecting anything, and with no default `tasks on`
prints the next step as before. Changing or clearing the default never
re-selects an existing project. If the default cannot be applied (the
set cannot be read, or reads differently), tasks stay on and the command
fails with the reason and the next step. The admin console's tasks
switch does not apply the default.

**An explicit selection** is for a project that needs another process,
and for changing a project's process later:

```sh
aimem process select https://github.com/BlackVS/aimem.git v0.10.14 -p <project>   # the reference set
aimem process select https://example.com/team/process.git v1.4.0 -p <project>     # your own repository
aimem process select https://example.com/team/process.git v1.5.0 --expect v1.4.0 -p <project>   # change it later
aimem process select https://example.com/team/process.git \
    3f2a…(40-hex commit) process/manifest.json --commit --ref main -p <project>   # by commit: the exception
aimem process clear --expect <current tag or commit>
aimem process show -p <project>                      # what a session gets
aimem process show --full -p <project>               # the whole unit, plus the repository URL
aimem process list                                   # every project's selection, and whether its set is stored
aimem process refresh                                # store the sets of selections that have none
```

`select` takes a tag (or a branch) and the manifest path, which defaults
to `processes/aimem/manifest.json`. A full 40-character commit is taken
only with `--commit`, for a repository with no tag for it; without the
flag it is refused with a message that names it. A tag is
resolved on the hub host with `git ls-remote` to the commit it holds at
that moment (an annotated tag to the commit it points at); without `git`,
or when Git cannot resolve it, from the forge's ref advertisement over
https (`<repository>/info/refs?service=git-upload-pack`, what `git
ls-remote` reads, with the same result); the selection
stores both, the tag for people and the commit as the pin. A name that is
both a tag and a branch, on different commits, is refused. `select` runs
on the hub host and reads the set at the commit from Git
with that host's access; on a host without `git`, or when Git cannot read
it, from the forge's tarball of the commit over https
(`<repository>/archive/<commit>.tar.gz`, the GitHub and Gitea form),
which must record that commit (`git archive` writes
it in the tarball's header), and the report names the source. With
`--from-archive FILE` it reads a tar.gz
verified against the `SHA256SUMS` beside it (`--sums` names another
file); a forge's source tarball of the commit works as the archive. The
archive names the commit: `select <repo> <tag> --from-archive FILE` takes
the commit the archive records and stores the tag as given, with no
resolution over the network, and `--commit` with a commit that is not the
archive's is refused, naming both. An archive that records no commit,
such as one exported by 0.10.16 or earlier, is refused; export it again.
For
a hub host without access to the repository, `aimem process export
<repo> <commit> <manifest>` on a machine that has it writes
`<name>-<commit12>.tar.gz` and its `SHA256SUMS` line, to carry over and
import. The hub keeps the sets of the last five selections, so an earlier
one is re-selected without an import; the hub itself never runs Git.
The prerequisites on the hub host are therefore those of these admin
commands only: `git`, or https to the forge.

**The reference set from a release.** Every release publishes the
reference set as `aimem-process.tar.gz`, listed in its `SHA256SUMS` and
attested with the other assets: the tag's `processes/aimem`, recording the
tag's commit. An aiforge export carries it with the release's other assets
under `<base>/aimem/<tag>/`, `SHA256SUMS` beside it, so a hub host in a
closed network needs no `process export`.

Both commands below take the commit from the archive and need neither
`git` nor the network. Select it for one project by the release's tag:

```sh
cd /media/aiforge-export/aimem/<tag>
aimem process select https://github.com/BlackVS/aimem <tag> \
    --from-archive aimem-process.tar.gz --sums SHA256SUMS -p <project>
```

To change a project that already has a selection, add `--expect` with
its current commit, as `aimem process list` shows it; without it the hub
refuses the change.

Or make it the hub's default, which `tasks on` applies to a project with
no process (see "On a hub host without network access" above):

```sh
aimem process default set https://github.com/BlackVS/aimem <tag> \
    --from-archive aimem-process.tar.gz --sums SHA256SUMS
```

The hub then shows the public repository, the tag and the commit the
archive records, as a selection read from Git would. The tag is taken as
given, since nothing can check it offline.

The forge reads (the tarball and the ref advertisement) are anonymous
unless `AIMEM_PROCESS_FORGE_TOKEN` is set in the hub user's
`~/.config/aimem/env`: a read-only token the forge accepts for the
process repository. It is sent as `Authorization: token
<token>` to the repository's own host only, and a redirect to another
host (GitHub sends tarballs to `codeload.github.com`) is followed
without it. That one token goes to the host of every selected
repository (`refresh` reads them all), so it must be accepted by, and
safe to send to, every forge the hub's projects use. When they use more
than one forge, give each host its own token in
`AIMEM_PROCESS_FORGE_TOKENS`, as `host=token` entries separated by commas
(the env file is also read by a shell, so a value with spaces would need
quotes):

```sh
AIMEM_PROCESS_FORGE_TOKENS=github.com=<token>,git.example.org:3000=<token>
```

A host is matched without case and with its port, `:443` implied, so
`github.com` covers `https://github.com/...` and a forge on another port
is named with that port. A host with its own entry gets that token; any
other host gets `AIMEM_PROCESS_FORGE_TOKEN` when it is set, and an
anonymous read otherwise. A malformed entry fails the read with the
entry's position, never its text. A token is never
printed or stored with the selection, and Git
does not use it: with `git` installed, Git reads with the host's own
credentials first. A repository reached only over ssh, or a forge the
host cannot reach over https, still needs the archive import. A
`.gitattributes` with `export-subst` or `eol` rules can make a forge
tarball's set differ from the one Git gives; the hub serves the set it
stored.

The repository URL is stored with the selection and served to every
token with a grant on the project, so it never carries a credential: an
https URL with a user name or a token (`https://user:token@host/...`) and
an ssh URL with a password are refused. For a private repository, give
Git on the hub host its access through a credential helper (`git config
--global credential.helper ...`) or an ssh key and agent, and the forge
reads through `AIMEM_PROCESS_FORGE_TOKEN(S)` above. The selection's log
line records `userinfo=none`. A token with a grant on the project reads
the current selection (repository, ref, commit, manifest, digest, name,
when); a token without one is refused, as for the set. The history, the
kept sets and who selected are admin reads: an admin token or the local
socket (`process show --full` and `process list` on the hub host). Every
other token, a legacy writer token included, is refused the history and
is not told who selected; the repository's history follows the same rule.

The manifest is JSON (`version` 1 or 2): `handbook` (Markdown path),
`checklists` (task state to a JSON file of `{state, items:[{id,text}]}`),
`templates` (kind to a JSON file), `skills` (the skills the process
requires: plain names in version 1; in version 2 each one pinned as
`{"name", "version", "source"}`, the source `release` or `instance`, see
[Importing the skills sets](#importing-the-skills-sets)) and an optional
`budget_bytes` for the injected unit (24 KiB by default). An aimem from
before version 2 refuses a version 2 manifest outright (a decoding error
on the skill objects, not a message naming the version), so move to
version 2 once every member runs a release that reads it.

A template whose kind begins with `role-` is a **role file**: the rule text
of one role of a team and the role it reports to.

```json
{"version": 1, "role": "worker", "reports_to": "architect", "text": ["one line", "the next line"]}
```

`role` is the kind after `role-`: at most 32 lowercase letters, digits, `.`,
`_` and `-`, beginning with a letter or a digit. `reports_to` is always
written: another role of the same set, or `""` for one that answers to the
person, and following it must reach such a role. `text` holds one entry for
each line, without control characters, at most 1,400 bytes together with one
byte for each line's break.
The hub refuses a set that breaks one of these, and says which, when the set
is selected (also one it kept from an earlier release) or made the hub's
default. An older hub does not check, so upgrade the hub before you select a
set with roles. A template of yours that begins with `role-` and is not a
role file needs another kind in the manifest. `aimem process show --template
role-worker` prints one. The session of a member with that role gets the text
at its start (docs/MESSAGES.md, "What a member's session is told at its
start").

A selection is
pinned to a full commit id, so what a session sees is exactly what was
reviewed, even if the tag it was selected by later moved (release tags of
a process repository are best protected as immutable); the session's
`Process set:` line names the tag and the commit. With a commit, `--ref`
lets a machine fetch from a server that refuses fetch-by-hash, and the
commit must be what that ref holds. Changing the selection needs the
current one named in `--expect`, by its commit or by its tag, so two
admins cannot overwrite each other unseen; re-selecting the commit and
manifest already selected needs no `--expect`. Every selection stays in the
project's history.

A session names the set by its name (the manifest's directory, else the
repository's name), commit and manifest, never by the repository URL,
which `--full` prints for the admin after the unit. Each machine keeps a
cache per set digest under its state directory; the first session after
a selection reads the set from the hub once, verifies it against the
selection's digest and caches it, later sessions read the cache. A member
the hub refuses (an expired credential, a grant removed) sees "denied" and
nothing else; a hub that cannot be reached leaves the session with the
selection last observed on that hub and a warning (the machine keeps one for
each project, of the hub reached last; one that an older release kept names
no hub and is not used until a session has reached the hub); a unit larger than the budget is
not injected and the notice says to read it in full with
`aimem process show --full`. A
hub from before sets were stored, or a selection it recorded then, serves
no set, and the member fetches the commit from Git with its own access, as
before. `aimem process refresh` on the hub host stores those sets from
the recorded repository, commit, manifest and ref, with the same
compare-and-swap a re-select makes, and reports each project; the hub
installer runs it after an upgrade, and warns at its start when the host
has no `git`. A set the host can read neither from Git nor from the
forge's tarball is reported with the `aimem process export` command that writes its
archive elsewhere, and `aimem process refresh -p <project> --from-archive
FILE` imports it when the archive records the selection's commit,
whatever the file is called (the release's `aimem-process.tar.gz`
included); an archive of another commit, or one that records none, is
refused and nothing is stored.
`aimem process list` shows which selections still lack a set.

`aimem process show` prints what a session receives for the project. In
a checkout bound to a hub, or on a machine with a default hub, it asks
that hub with this machine's credential, exactly as the session-start hook
does. In a directory with no hub binding, on a machine with no hub list
(no `hub.json` in the state directory), such as the service user's home
on the hub host where `select` runs, it reads the project's selection and
its stored set from this host's service, as `list` and `select` do, and
prints the same unit; `--full` and `--template` work there too. A hub
list that names no hub it can use (unreadable or malformed, empty, a null
entry, or several hubs and none the default) is an error that names it,
never this host's store, which may hold another project of the same name.
A project with no selection, or
a selection without a stored set, is an error that says so, never an
empty line.

`aimem process pin -p <project> --json` prints the project's current pin
as an offer names it, for a coordinator that fills offers from the hub:

```json
{"project":"example","repository":"https://example.com/team/process.git","commit":"<40-hex commit>","manifest":"process/manifest.json","set_digest":"<64-hex>","instruction_digest":"sha256:<64-hex>"}
```

`instruction_digest` is `sha256:` and the SHA-256 of the manifest file's
exact bytes at that commit; `set_digest` is the digest of the whole
stored set. The command runs with the checkout's task credential, the one
the task tools use (the project-local credential, or the hub entry's task
credential set with `aimem hub task-token`), never the entry's checkpoint
token. It needs the project grant, and a grant reduced to read is enough:
the hub's answer decides (the reference and the set are served under it).
A hub entry without a task credential is refused with the command that
adds one. The command reads the hub's stored set, checks it against the
selection's digest, and needs no Git and no route to the process
repository. It caches nothing. A
project with no selection, a selection without a stored set, a set that
does not match, or a refused credential is an error with a non-zero exit.

In a team conversation (`AIMEM_TEAM_SESSION` set, as aicrew launches a
member), the command reads under the team's grant instead, the way the
member's MCP tools do. It uses the session's hub and the installation's
individual credential over verified TLS, and sends the session's handle
with every request. It also checks that the hub's context report matches
the session. The member's user needs no project grant of its own. A
project the team's profile is not granted is refused (`grant_denied`) with
the same message shape. Nothing falls back to the checkout's credential.
The JSON is the same.

### Importing the skills sets

The skills a process requires reach a member from the hub too, never from
a URL. Two sources, one stored form: the public skills release
(`release`), and the instance's own skills and any modified copy of a
public one (`instance`, kept in the instance's configuration repository).
The effective set is the release plus the instance set; an instance skill
replaces a release skill of the same name, and every listing names each
skill's source, so an override is visible.

```sh
aimem skills import --from-archive aiskills-1.33.13.tar.gz             # the release (SHA256SUMS beside it)
aimem skills import --from-archive skills.tar.gz --source instance --version site-3
aimem skills list --hub                                                # this hub's imports and the effective set
aimem skills export [--source instance] --out /srv/transfer            # the archive pair, to carry to another hub
```

`import` runs on the hub host: it verifies the archive against the
`SHA256SUMS` beside it (`--sums` names another file), reads
`skills/<name>/…` below the archive's leading directory (a skills release
archive is laid out so; its `VERSION` file is the version, `--version`
names it otherwise, and an instance archive without one needs it),
requires `SKILL.md` in every skill directory, bounds the sizes and stores
the set on the hub with its digest; a set that does not validate stores
nothing. The hub keeps the last five imports per source, so a process
that pins an earlier version is still served, and removes the files of
sets no source keeps. The archive never leaves the hub host's disk for the
import, and the API imports from no URL and no file: `PUT
/v1/skills/{source}` takes the files from the admin's command only.

A member runs `aimem skills install` in the project checkout. It reads the
process manifest's pins, takes each skill from the hub at the pinned
version (the source's current import, else a kept one), caches the sets by
digest under its state root and writes the skills into the skills
directories of the agent clients found on the machine, the same the
aiskills installers use (`--tool claude,codex,opencode,openhands` names
them, `--user` installs for the user instead of the checkout, `--all`
installs every effective skill); it replaces a skill directory whole and
records each skill's version and source in the directory's
`.ai-skills.json`, which is also what the session bootstrap reads to say
`installed 1.34.0 from the hub (release)`, `installed, not from the hub`
(a copy the aiskills installers or a hand put there), `installed 1.33.12
from the hub (release), run aimem skills install` or `NOT FOUND`. A
required skill the hub does not hold makes `aimem skills install` refuse
with the import command for it, `aimem process select` and `aimem project
show` warn `the hub lacks required skills of the project's process`, and
`aimem project list` marks the project not ready for work.
`aimem skills list` shows the effective set and what the machine has.

A team member installs the skills inside its team conversation. With
`AIMEM_TEAM_SESSION` naming the session file aicrew opened, `aimem skills
install` and `aimem skills list` read the process and the skills as that
conversation, under the team profile's grant. The member's user needs no
personal grant on the project. Every request carries the conversation's
handle and the installation's individual credential, and nothing falls
back to the checkout's credential. A project outside the team's grant, a
conversation the hub does not verify, and an unreadable session file are
each refused, naming the conversation. `aimem skills import` and `aimem
skills export`, and `aimem skills list --hub`, are the hub host's admin
commands over the local socket. They have no team form.

The skills store is hub state: `skills/index.json` and `skills/sets/` under
the state root travel with a backup or a migration of the state root
(section 7). `aimem health` reports it under `skills`: `none` before any
import, `ok` with the version per source, or `fault` with the error when
the index exists and cannot be read, which is a damaged state root to
restore, not an empty store.

## 5. Releases

Releases are cut by pushing a tag:

```sh
git tag v0.2.0 && git push origin v0.2.0
```

`.github/workflows/release.yml` runs the tests, cross-builds static
binaries (CGO_ENABLED=0) for linux/darwin amd64+arm64 and windows-amd64.
It publishes them as release assets with `LICENSE` and a `SHA256SUMS` that
covers both. The release notes are the tag's CHANGELOG section, followed by
the license URL and the `Required Notice:` lines from `LICENSE`.

Two jobs make the release, so the code the tests run never holds a token
that writes:

- `build` has read access only. It checks out the tag, refuses a tag that
  is not on master or that the installers do not pin, runs the tests,
  builds every asset into `dist/` with its `SHA256SUMS`, writes the
  release notes, and hands these over as a workflow artifact. The digests
  of `SHA256SUMS` and of the notes leave the job separately, as job
  outputs.
- `publish` holds `contents: write` and the OIDC token the attestation is
  signed with, checks out nothing and runs no code from the repository.
  It checks the downloaded `SHA256SUMS` and notes against those digests,
  every file against `SHA256SUMS`, and that the files are exactly the
  ones `SHA256SUMS` lists, nothing more and nothing missing. Then it
  attests the files and creates the release with all of them in one step.

A failure anywhere in `build`, or in any check of `publish`, publishes
nothing. No checkout in the workflows keeps the token in its git
configuration (`persist-credentials: false`).

`SHA256SUMS` is a transport check: it shows that a download arrived as
published, not who published it, because whoever could replace an asset
could replace the sums with it. The publish job also attests the build
provenance of every published file, `SHA256SUMS` included, through
`actions/attest-build-provenance`. The attestation ties each file's digest
to this repository's release workflow at the tagged commit, and GitHub's
CLI checks it:

```sh
gh attestation verify aimem-linux-amd64 --repo BlackVS/aimem
gh attestation verify SHA256SUMS --repo BlackVS/aimem
```

The attestation names the ref the run started from, not the one it checked
out, so a manual run must start from its tag
(`gh workflow run release.yml --ref vX.Y.Z -f tag=vX.Y.Z`); the workflow
refuses a manual run started from a branch.

Every action the workflows use is named by a full commit SHA with its
version in a comment, so a moved tag upstream changes nothing here;
Dependabot's weekly `github-actions` update moves the pins.

The installers are pinned to a release. The commit that rolls the
CHANGELOG into the new version also bumps `RELEASE` in `boot.sh`,
`install-hub.sh` and `$release` in `boot.ps1`, and the tag in every
one-liner in `README.md` and `docs/`. `internal/installer` fails while
these disagree with the newest CHANGELOG version, and the release
workflow refuses a tag the installers do not name.
`.github/workflows/ci.yml`
runs vet and tests on Linux, Windows and macOS for every push and pull
request.

## 6. Troubleshooting

| Symptom | Check |
|---|---|
| Anything silently wrong on a client | **`aimem logs`** — client-side warnings (spooled checkpoints, projects bound to unconfigured hubs, doc conflicts; persisted in `<state-root>/adapter.log`) plus the service log ring. This is the first command to run: the submit process's stderr is discarded by OpenCode and buried on Windows |
| No checkpoints appearing | `systemctl --user status aimem`; hooks in `~/.claude/settings.json`; `aimem health` |
| Hub push failing | token file perms; `curl -H "Authorization: Bearer $T" https://hub.example.com:8440/v1/health`; spool flushes automatically |
| Duplicate journal events | hooks registered at both user and project level — remove project-level ones |
| Curation produces nothing | **the console's Health tab first** (or `aimem health` on the hub, under `curation`): it says when the last run ended and why it fails; then hub → LiteLLM route (HTTP 200 from the hub?); key valid; cursor already past events |
| `... command not found` sourcing env | unquoted value with spaces in `~/.config/aimem/env` |
| Recall misses obvious semantic matches | embeddings backfilled under the current key (console setup tab, `aimem embed --all`)? the env file changed by hand without a restart or a save in the console? |
| A dropped project keeps reappearing on a hub | Some machine still holds a LOCAL database for that id. Memory sync is filtered by hub binding, so every sync re-pushes it and re-creates the project. Fix it at the source, in this order: drop it on BOTH hubs first, then `aimem drop-project -p <id> --yes` on the machine, then sync. Dropping locally while a hub still has it just lets the next pull restore it. |
| ...and it reappears on the *other* hub than you expected | The local copy's binding decides the destination: `meta hub=<name>` sends it there, while an UNBOUND copy goes to that machine's default hub. Two stale copies with different bindings resurrect on two different hubs. Check with `aimem meta -p <id> hub`. |
| Binary update doesn't take effect | service restart required; copy over a running binary via `cp new .new && mv` (text-busy) |
| Context toast shows absurd % (e.g. "296% of 200000") | OpenCode reports limit 0 for custom-provider models (it ignores `/v1/models` `max_input_tokens`) — declare `limit:{context,output}` per model in opencode.jsonc (section 3b); plugins from v0.1.4 stay silent when the limit is unknown |
| No 80% context warning at all | model limit unknown (see above) and `AIMEM_CTX_LIMIT` unset — declaring the limit re-enables the warning |
| `aimem conversations bound` answers "refused: setting a rate bound is the operator's command" | The same rule as for `release` in the next row: run it in your own terminal |
| An agent reports that a send was refused at a bound | The refusal says when a send passes, and nothing has to be released. `aimem conversations refused` lists such refusals, `aimem conversations bounds` the rates, and `aimem conversations bound KIND WINDOW N` changes one (docs/MESSAGES.md, "Rate bounds"). For a `hub:` conversation use the same commands under `aimem conversations hub`, as the hub's administrator |
| `aimem conversations release` answers "refused: releasing a held conversation is the operator's command" | The local service refuses the release from an agent's session: a process without a terminal, with a client's marker variable, or under a client's executable (docs/MESSAGES.md, "Who may release or set a rate"). Run it in your own terminal, not through `ssh host command` (use `ssh -t`) and not from a terminal opened inside a client. On Windows only the client's executable counts |

## 7. Data locations

- State root: `~/.local/state/aimem/` (per-project `*.db`, `sync/` cursors,
  `spool/`, `process/sets/` the cached process sets, and on a hub
  `skills/` the imported skills sets with their `index.json`, hub state a
  backup must carry).
- `aimem state-root` prints it; `aimem project-id .` prints a project's ID.
- Backups: the hub holds a merged copy of all journals and memories;
  any machine can re-seed another via `sync`.
