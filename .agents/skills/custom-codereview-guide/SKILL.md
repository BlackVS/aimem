---
name: custom-codereview-guide
description: Repository-specific review guidance read by oh-code-review before every review of aimem: observed runtime contracts that settle otherwise speculative findings.
triggers:
- /oh-codereview
---

# Review guide for aimem

Read by `oh-code-review` before every review of this repository. Keep it short
and evidence-based; every entry names how it was established.

## Plain paths and compound-fault states

The rule is the review skill's (`references/dispositions.md`, "Plain path and
compound-fault state"): a compound-fault state blocks only when it does not
fail safe, one that fails safe is a FOLLOW_UP naming the state and the
evidence, and an unsafe one that needs more than two independent faults is a
FOLLOW_UP with its `OWNER-RISK:` line, which opens no round. This section names
only what the skill leaves to the repository.

The plain paths of aimem, each including one interruption or one failure of it:

- a hook run of a supported client (capture, spool, delivery to the local
  service or the hub);
- a sync between a checkout and the hub (journal events, memories and group
  configuration);
- one request to the hub's HTTP API by a documented user or token;
- an install or upgrade through the documented installers (`boot.sh`,
  `boot.ps1`, `install-hub.sh`), and the first open of a store a new release
  migrates.

A process stopped at one exact point counts as one fault, and so does each
other process that must be stopped at its own point. A file aimem did not
write under aimem's own name counts as an object no command of aimem makes.

Example. In pull request #418 the external review's fourth return named this
state: with the local service down, two other processes hold the append lock
and the pending lock until a writer's waits run out; the writer stops between
creating its pending file and writing it; a sweeper stops after reading that
file empty. The writer then reports the record spooled and the sweeper removes
it. That is more than two independent faults and it does not fail safe (a
record lost after a reported success), so under this rule it is a FOLLOW_UP
with an `OWNER-RISK:` line, not a further round.

The following policy lines are proposed for the owner's merge; the owner's
merge of this section makes them the repository's policy.

Protected data (proposed): the stores (each project store, the access store,
the hub's `hub.db` and the messages stores), the client's and the hub's
configuration, the credentials (tokens and key files), and the spool and its
pending files, which hold records not yet delivered. Logs and caches are not
protected.

The default form of a follow-up for a compound-fault state (proposed):

- the sync protocol and the installers: a task that fixes the state in code,
  for that surface;
- elsewhere: an entry in the troubleshooting section of `docs/ADMIN-MANUAL.md`
  that says how to see the state and how to recover from it, no code;
- nothing, where the state fails safe and the next plain run of the same
  command clears it.

## Observed Runtime Contracts

Do not infer runtime behaviour from documentation or source alone. If the
reviewed route differs from a contract below, or the runtime has changed
since, request a focused probe instead of proposing speculative hardening.

| Contract | Runtime | Observed | Date · how |
| --- | --- | --- | --- |
| `Invoke-WebRequest` follows a redirect from https to http and downloads over http | Windows PowerShell 5.1 (5.1.26100, and the GitHub `windows-latest` runner) | the 302 to an http URL was followed and the http request made; `boot.ps1` therefore walks redirects itself and refuses a non-https hop | 2026-11-15 · a local https listener answering 302, and workflow runs 43704068123 and 43704265021 on a scratch branch |
| A `UserPromptSubmit` hook does not run on after its client has gone to another session: Esc kills it, and without Esc `/clear` and `/resume` wait until the hook and the turn have ended | Claude Code 2.1.358 on Windows. Not observed: Esc followed by `/resume`, Linux, macOS | after Esc the hook's last line came within 0.2 s and the new session's `SessionStart` 2.0 s after it; without Esc `/clear` and `/resume` each waited 4.7 s, and `SessionStart` came 0.5 to 0.6 s after the hook's end. It says nothing of a request the hook had already sent: the local service finishes a hub name's point also when the hook is gone | 2026-12-25 · two client starts with a hook that runs 6 s and logs every half second, against a stand-in model |
| `Invoke-WebRequest` does **not** follow a redirect from https to http | PowerShell 7.6 on `windows-latest` | refused with an InvalidOperationException unless `-AllowInsecureRedirect` is given; https to https is followed | 2026-11-15 · runs 43704068123 and 43704265021 |
| A 3xx is returned to the caller with `-MaximumRedirection 0` | 5.1 and 7.6 | 5.1 returns it only with `-ErrorAction SilentlyContinue` (with `Stop` it throws); 7 only with `-SkipHttpErrorCheck` | 2026-11-15 · run 43704265021 |
| aimem reads a path lexically: it is made absolute and cleaned, then its links are resolved (`msgstore.Canonical`), for the writers of name bindings (`bind`, `unbind`) and for their readers (the binding search) alike. A spelling with `..` through a missing component, `missing/../sub`, names the cleaned directory `sub`, and the search for a binding starts there because the same command's write acts on it | Go's `filepath.Abs` and `EvalSymlinks`, on Linux (`golang:1.26`) and on Windows 11 | Linux refuses the raw spelling (`os.Stat` fails) while the cleaned path exists and resolves; Windows resolves the raw spelling itself | 2026-12-05 · a throwaway Go program on both platforms; pinned by `TestADotDotSpellingNamesTheCleanedDirectory` |
| OpenCode 2.x gives the plugin the physical launch directory, not the spelling of a directory alias: a launch through a symlink that points at a checkout's subdirectory reaches the plugin as that subdirectory's physical path, so `checkoutTop`'s walk-up sees the checkout's `.git` | OpenCode 2.4.2 on Linux, the plugin of 3de7094; observed on Linux only | a checkout with `.git`, `sub` and `bin`, a symlink outside it pointing at `sub`, a marker script `aimem` in the checkout's `bin`, that `bin` first (absolute) on the server's PATH: a launch from the symlink and a control launch from the physical `sub` both recorded the session's location as the physical path of `sub`, and the marker never ran | 2026-12-06 · the architect's lab reproducer for task 01a24b4e (follow-up of pull request 458) |
| An unsigned script run with `-ExecutionPolicy RemoteSigned -File` from a share | 5.1 and 7.6 on `windows-latest` | 5.1 refuses a share named by an address or a dotted host name; 7 runs the address and refuses the dotted name; an undotted name runs in both. A `Copy-Item` copy in a local folder runs in both and carries no Zone.Identifier, so the documented export form copies `boot.ps1` first | 2026-11-15 · runs 43703910712 and 43704504385 |

## Rejected hypotheses

- "PowerShell 7 downgrades a download to http on a redirect, so `boot.ps1`
  needs a PowerShell 7 specific guard" — disproved 2026-11-15 (row two
  above). The redirect walk in `boot.ps1` is for Windows PowerShell 5.1;
  under 7 it is harmless and 7's own guard stays in place.
- "A start directory spelled with `..` through a missing component does not
  resolve, so the binding search must read only its own binding" (external
  review of pull request 443, round 2): rejected 2026-12-05 (the path row
  above). Every names command cleans the path before it acts, the binding's
  writers included, so the search names the binding that holds for the
  existing directory the same command writes to. Following the kernel's
  reading of the raw spelling on Linux only would make the lookup and the
  write disagree there.
- "A launch through a directory alias escapes `checkoutTop`, because the
  walk-up reads the alias's spelling" (external review of pull request 458,
  round 2, PLAUSIBLE-RUNTIME): rejected 2026-12-06 (the OpenCode row
  above). OpenCode 2.x reports the physical launch directory, on Linux,
  where it was observed; another platform or a later OpenCode is a new
  probe, not a reason to resolve the launch path in the plugin.
