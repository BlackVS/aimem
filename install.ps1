# aimem installer for Windows. Idempotent; safe to re-run.
# Usually invoked by boot.ps1 (the one-liner), but can be run directly:
#
#   .\install.ps1 -Target C:\path\to\project      # user install (if needed) + wire project
#   .\install.ps1 -UserOnly                       # user-level install only
#   .\install.ps1 -Bootstrap -Target <dir>        # what boot.ps1 runs; wires
#                                                 # <dir> unless Get-WireSkipReason says not
#   .\install.ps1 -UninstallUser
#
# User install: aimem.exe -> %LOCALAPPDATA%\aimem\bin (added to user PATH),
# Claude Code checkpoint hooks, OpenCode global plugin, Codex checkpoint
# hooks + MCP registration, and a logon scheduled task running
# `aimem serve` (headless via conhost).
# NOTE: Windows support is best-effort; the service uses an AF_UNIX socket
# (supported on Windows 10 1803+ / Go 1.23+ std). Report issues.
param(
  [string]$Target,
  [switch]$UserOnly,
  [switch]$Bootstrap,
  [switch]$UninstallUser
)
$ErrorActionPreference = 'Stop'
$RepoDir = Split-Path -Parent $MyInvocation.MyCommand.Path
$BinDir = Join-Path $env:LOCALAPPDATA 'aimem\bin'
$Exe = Join-Path $BinDir 'aimem.exe'
$ClaudeSettings = Join-Path $env:USERPROFILE '.claude\settings.json'
$OcPluginDir = Join-Path $env:USERPROFILE '.config\opencode\plugins'
$CodexHome = if ($env:AIMEM_CODEX_HOME) { $env:AIMEM_CODEX_HOME } else { Join-Path $env:USERPROFILE '.codex' }
$SubmitCmd = 'aimem submit-claude'
$FailureRecallCmd = 'aimem failure-recall'
# Codex space-splits hook commands and spawns them directly (no shell),
# so its command must stay a bare program + args.
$CodexSubmitCmd = 'aimem submit-codex'
# The message delivery's hook at Codex's session start, new prompt, tool
# call and end of turn (docs/MESSAGES.md), the same command Claude Code runs.
$CodexDeliverCmd = 'aimem deliver'
# Codex's message waiter (docs/MESSAGES.md, "The waiter in Codex"): an
# async entry at a turn's end arms it, and one at a session's end removes
# the turn state that `aimem deliver` writes for the session.
$CodexWaiterCmd = 'aimem waiter'

function Say($m) { Write-Host "==> $m" }

# BEGIN Get-ComparablePath
# Get-ComparablePath gives the form both sides of a path match are compared
# in: GetFullPath, which on Windows PowerShell also turns an existing 8.3
# short name into its long form. A process keeps the form of the path it
# was started with, so a short `RUNNER~1\...` process path and a long
# installation path name one file and must compare equal.
function Get-ComparablePath($path) {
  if (-not $path) { return $path }
  try { [IO.Path]::GetFullPath($path) } catch { $path }
}
# Test-InstallationPath tells whether $path, in Get-ComparablePath's form,
# is this installation's binary $full or a parked copy of it: a file in the
# same directory whose name starts with the binary's name and `.old-`. Only
# a sibling counts, so an aimem.exe under a directory that happens to be
# named `aimem.exe.old-...` is another installation's.
function Test-InstallationPath($full, $path) {
  if (-not $path) { return $false }
  if ([string]::Equals($path, $full, [StringComparison]::OrdinalIgnoreCase)) { return $true }
  [string]::Equals([IO.Path]::GetDirectoryName($path), [IO.Path]::GetDirectoryName($full), [StringComparison]::OrdinalIgnoreCase) -and
    [IO.Path]::GetFileName($path).StartsWith([IO.Path]::GetFileName($full) + '.old-', [StringComparison]::OrdinalIgnoreCase)
}
# END Get-ComparablePath

# BEGIN Select-ServeProcess
# Select-ServeProcess picks, from Win32_Process objects, the `aimem serve`
# processes of THIS installation: the binary at $exe or one of its parked
# copies ($exe.old-*, which a running service keeps serving after an
# upgrade renamed it). It never selects by name alone: another
# installation's service under the same OS user, run from another
# directory, is left running (docs/DEVELOPMENT.md, "Processes and state in
# tests"). A process whose path cannot be read is not ours to stop. The
# command is the first argument as the program reads it (Get-AimemVerb), so
# `"serve"` is one and `remember -u serve` is not.
function Select-ServeProcess($exe, $processes) {
  $full = Get-ComparablePath $exe
  @($processes | Where-Object {
    $path = Get-ComparablePath $_.ExecutablePath
    $path -and ((Get-AimemVerb $_.CommandLine $_.ExecutablePath) -ceq 'serve') -and (Test-InstallationPath $full $path)
  })
}
# Stop-AimemServe ends this installation's serve processes and returns when
# a new listing shows none. It throws when one is still there after $seconds:
# a service that still runs has files of the state root open.
function Stop-AimemServe($exe, $seconds) {
  $deadline = (Get-Date).AddSeconds($seconds)
  while ($true) {
    $found = @(Select-ServeProcess $exe (Get-CimInstance Win32_Process -Filter "Name LIKE 'aimem.exe%'"))
    if (-not $found.Count) { return }
    if ((Get-Date) -ge $deadline) { throw "aimem serve (PID $($found[0].ProcessId)) still runs ${seconds}s after it was told to end" }
    $found | ForEach-Object { Stop-Process -Id $_.ProcessId -Force -ErrorAction SilentlyContinue }
    Start-Sleep -Milliseconds 200
  }
}
# END Select-ServeProcess

# BEGIN Select-SyncProcess
# Select-SyncProcess sorts, from Win32_Process objects that carry an
# OwnerSid (null when it cannot be read), the processes of THIS
# installation that run a sync or one of its legs: the binary at $exe or a
# parked copy, with a first argument in $SyncVerbs. The ssh sync runs its
# legs as `bash -c "... | aimem <verb>"` pipelines, which on Windows outlive
# the `aimem sync` that started them, so the legs are matched too. They
# are resumable when ended in Stop-AimemSync's order, the sync before its
# legs: no cursor is written once the sync is gone, and memories and group
# config are pulled whole. Every selected process gets a Kind:
#   stop    the installer's user owns it: the upgrade may end it;
#   unknown its owner cannot be read: never ended, and the upgrade does not
#           swap while it runs.
# A process of another owner, another installation, another command, or
# whose path cannot be read is not selected (Select-ServeProcess's rule:
# never by name).
$SyncVerbs = @('sync', 'export-events', 'import-events', 'export-memories',
  'import-memories', 'export-group-config', 'import-group-config')
# Get-AimemVerb reads a process's first argument: after its own path when
# the command line starts with it (quoted or not, so a path with a space
# is not split), else after the first quoted or unquoted word. A quoted
# argument is read without its enclosing quotes, as Windows hands it to
# the program: `"sync"` runs sync.
function Get-AimemVerb($commandLine, $path) {
  if (-not $commandLine) { return '' }
  $rest = $null
  if ($path) {
    foreach ($head in @(('"' + $path + '"'), $path)) {
      if ($commandLine.StartsWith($head, [StringComparison]::OrdinalIgnoreCase)) {
        $rest = $commandLine.Substring($head.Length)
        break
      }
    }
  }
  if ($null -eq $rest) {
    if ($commandLine -notmatch '^\s*(?:"[^"]*"|\S+)(.*)$') { return '' }
    $rest = $Matches[1]
  }
  if ($rest -match '^\s+"([^"]*)"(?:\s|$)') { return $Matches[1] }
  if ($rest -match '^\s+(\S+)') { return $Matches[1] }
  ''
}
function Select-SyncProcess($exe, $sid, $processes) {
  $full = Get-ComparablePath $exe
  @($processes | Where-Object {
    $path = Get-ComparablePath $_.ExecutablePath
    $path -and ($SyncVerbs -ccontains (Get-AimemVerb $_.CommandLine $path)) -and
      (Test-InstallationPath $full $path) -and (-not $_.OwnerSid -or $_.OwnerSid -eq $sid)
  } | ForEach-Object {
    $kind = if ($_.OwnerSid) { 'stop' } else { 'unknown' }
    $_ | Add-Member -NotePropertyName Kind -NotePropertyValue $kind -Force -PassThru
  })
}
# END Select-SyncProcess

# BEGIN Stop-AimemSync
# Stop-AimemSync ends this installation's sync processes before the binary
# is swapped (the caller has already disabled and stopped the sync task, so
# no new one starts). It waits up to $seconds for them to end by
# themselves, then ends each one still running through a handle it opened
# and checked: the same executable and the same creation time as the
# process it selected, read again while the handle is held, so a reused
# process id is never ended. A process whose owner cannot be read is never
# ended: the function throws instead, and the upgrade does not swap.
#
# Every `aimem sync` is ended, and seen gone, before any of its legs. The
# ssh push leg is `aimem export-events | ssh ... import-events`, whose
# status is ssh's: a local export ended under a living sync gives the
# remote import a clean end, the push "succeeds", and the sync writes its
# push cursor past events it never sent. With the sync gone first, no
# cursor is written, and the next sync sends the window again. A sync that
# cannot be ended leaves every leg running, and the function throws.
#
# One leg can still cross the swap: a sync ended in the few milliseconds
# between its start of a `bash -c` pipeline and that bash's start of its
# aimem leaves a leg that starts after the last listing. bash and ssh are
# not followed. That leg runs as the old binary, as every leg did before
# this stop existed, with no sync left to write a cursor, so the next sync
# sends or pulls its window again and nothing is lost.
$script:SyncUnreadable = @{}
function Get-SyncCandidates($exe) {
  @(Get-CimInstance Win32_Process -Filter "Name LIKE 'aimem.exe%'" | ForEach-Object {
    $owner = $null
    try {
      $r = Invoke-CimMethod -InputObject $_ -MethodName GetOwnerSid -ErrorAction Stop
      if ($r.ReturnValue -eq 0) { $owner = $r.Sid }
    } catch {}
    if (-not $_.ExecutablePath -and -not $script:SyncUnreadable[$_.ProcessId]) {
      $script:SyncUnreadable[$_.ProcessId] = $true
      Say "left aimem PID $($_.ProcessId) alone: cannot read its path"
    }
    $_ | Add-Member -NotePropertyName OwnerSid -NotePropertyValue $owner -Force -PassThru
  })
}
function Stop-SyncByHandle($p) {
  $h = $null
  try {
    $h = [Diagnostics.Process]::GetProcessById([int]$p.ProcessId)
    $null = $h.Handle
    $now = Get-CimInstance Win32_Process -Filter "ProcessId = $([int]$p.ProcessId)"
    if (-not $now -or $now.CreationDate -ne $p.CreationDate -or
        -not [string]::Equals($now.ExecutablePath, $p.ExecutablePath, [StringComparison]::OrdinalIgnoreCase)) {
      Say "left aimem PID $($p.ProcessId) alone: it is no longer the process selected"
      return
    }
    $h.Kill()
    $h.WaitForExit(10000) | Out-Null
  } catch {
    Say "could not end aimem PID $($p.ProcessId): $($_.Exception.Message)"
  } finally { if ($h) { $h.Dispose() } }
}
# Test-ProcessAlive tells whether the process listed as $p still runs: the
# same id with the same creation time.
function Test-ProcessAlive($p) {
  $now = Get-CimInstance Win32_Process -Filter "ProcessId = $([int]$p.ProcessId)"
  [bool]($now -and $now.CreationDate -eq $p.CreationDate)
}
function Stop-SyncList($list, $seconds) {
  foreach ($p in $list) {
    $verb = Get-AimemVerb $p.CommandLine $p.ExecutablePath
    Say "ending aimem $verb (PID $($p.ProcessId)), still running after ${seconds}s; the next sync resumes where its cursors stand"
    if ($verb -eq 'import-events') { Say "  if you ran that import by hand, run it again: records already imported are skipped" }
    Stop-SyncByHandle $p
  }
}
# Assert-OwnersKnown throws for the first process in $list whose owner
# cannot be read: it is never ended, and the upgrade does not swap.
function Assert-OwnersKnown($list) {
  $u = @($list | Where-Object Kind -eq 'unknown') | Select-Object -First 1
  if ($u) {
    throw "aimem PID $($u.ProcessId) runs $($u.ExecutablePath) $(Get-AimemVerb $u.CommandLine $u.ExecutablePath) and its owner cannot be read; end it, or wait for it to end, and run the upgrade again"
  }
}
function Stop-AimemSync($exe, $seconds) {
  $sid = [Security.Principal.WindowsIdentity]::GetCurrent().User.Value
  $deadline = (Get-Date).AddSeconds($seconds)
  $said = $false
  while ($true) {
    $found = Select-SyncProcess $exe $sid (Get-SyncCandidates $exe)
    if (-not $found) { return }
    if ((Get-Date) -ge $deadline) { break }
    if (-not $said) {
      Say "waiting up to ${seconds}s for this installation's aimem sync to end: $(($found | ForEach-Object { "PID $($_.ProcessId) $(Get-AimemVerb $_.CommandLine $_.ExecutablePath)" }) -join ', ')"
      $said = $true
    }
    Start-Sleep -Milliseconds 500
  }
  # An owner read fails also for a process that ended after it was listed:
  # only a process that still runs counts.
  $found = @($found | Where-Object { Test-ProcessAlive $_ })
  if (-not $found) { return }
  Assert-OwnersKnown $found
  $isSync = { (Get-AimemVerb $_.CommandLine $_.ExecutablePath) -ceq 'sync' }
  Stop-SyncList @($found | Where-Object $isSync) $seconds
  $left = @(Select-SyncProcess $exe $sid (Get-SyncCandidates $exe) | Where-Object { Test-ProcessAlive $_ })
  if (@($left | Where-Object $isSync)) {
    throw "could not end aimem sync (PID $(@($left | Where-Object $isSync)[0].ProcessId)), so no sync leg was ended; end it and run the upgrade again"
  }
  # With every sync gone no new leg starts, so the legs are listed again:
  # one a sync started after the first listing is ended too.
  Assert-OwnersKnown $left
  Stop-SyncList $left $seconds
  $left = @(Select-SyncProcess $exe $sid (Get-SyncCandidates $exe) | Where-Object { Test-ProcessAlive $_ })
  if ($left) {
    throw "could not end aimem PID $($left[0].ProcessId) ($(Get-AimemVerb $left[0].CommandLine $left[0].ExecutablePath)); end it and run the upgrade again"
  }
}
# Invoke-AimemStop runs the sync stop and then the serve stop, the serve
# stop whether or not the sync stop threw. A serve stop that throws throws
# as it is. A sync stop's error is thrown after both, marked in its
# exception's Data as AimemSyncRefusal: the rollback goes on past that
# refusal alone, with serve stopped, and ends on any other error before a
# file is moved.
function Invoke-AimemStop([scriptblock]$stopSync, [scriptblock]$stopServe) {
  $err = $null
  try { & $stopSync } catch { $err = $_ }
  & $stopServe
  if ($err) {
    $e = New-Object Exception -ArgumentList $err.Exception.Message, $err.Exception
    $e.Data['AimemSyncRefusal'] = $true
    throw $e
  }
}
# END Stop-AimemSync

# BEGIN Invoke-Upgrade
# Invoke-Upgrade replaces the installed binary $exe with $new without
# risking the state root. A schema move is one-way, so the state root is
# copied before the new binary first opens it, and a new binary that does
# not come up healthy at its own version is undone: the previous binary
# and the state copy both go back. The caller defines Stop-AimemService
# and Start-AimemService (this installation's service and its sync task,
# nothing else) and Say. A Stop-AimemService that throws before the swap
# leaves the binary and the state root as they were, and the service is
# started again.
function Invoke-Quiet($exe, [string[]]$argv) {
  # PS 5.1 under EAP=Stop turns a native command's stderr into a
  # terminating error; these probes expect failures, so relax it locally.
  $prevEap = $ErrorActionPreference
  $ErrorActionPreference = 'Continue'
  try { $out = (& $exe @argv 2>$null | Out-String) } catch { $out = '' }
  $ErrorActionPreference = $prevEap
  $out
}
function Get-AimemVersion($exe) {
  "$((Invoke-Quiet $exe @('version')).Trim() -split '\s+' | Select-Object -Index 1)"
}
function Get-AimemHealth($exe) {
  $raw = Invoke-Quiet $exe @('health')
  if (-not $raw.Trim()) { return $null }
  try { $raw | ConvertFrom-Json } catch { $null }
}
function Wait-AimemHealth($exe, $want, $seconds) {
  $deadline = (Get-Date).AddSeconds($seconds)
  do {
    $h = Get-AimemHealth $exe
    if ($h -and $h.version -and (-not $want -or $h.version -eq $want)) { return $true }
    Start-Sleep -Milliseconds 500
  } while ((Get-Date) -lt $deadline)
  $false
}
function Get-StateRoot($exe, $health) {
  # The running service knows its state root; a stopped one's binary
  # resolves it the same way it would (environment, then its env file).
  if ($health -and $health.state_root) { return $health.state_root }
  $named = (Invoke-Quiet $exe @('state-root')).Trim()
  if ($named) { return $named }
  # The order of internal/adapter.StateRoot (Go's home dir on Windows is
  # USERPROFILE), for a binary that cannot answer.
  if ($env:AIMEM_STATE_DIR) { return $env:AIMEM_STATE_DIR }
  $base = if ($env:XDG_STATE_HOME) { $env:XDG_STATE_HOME } else { Join-Path $env:USERPROFILE '.local\state' }
  Join-Path $base 'aimem'
}
# Get-LongPath spells an absolute path so that .NET reads names past 260
# characters: \\?\C:\dir, or \\?\UNC\server\share\dir for a share.
function Get-LongPath($path) {
  if ($path.StartsWith('\\?\')) { return $path }
  if ($path.StartsWith('\\')) { return '\\?\UNC\' + $path.Substring(2) }
  '\\?\' + $path
}
# Get-StateFiles lists the files under $dir, relative path to size and time
# of the last write, without the service socket. A directory it cannot read
# is an error. Refresh asks the file itself: the directory's own record of a
# file that a program has open can be old.
function Get-StateFiles($dir) {
  $base = Get-LongPath $dir
  $files = @{}
  foreach ($f in (New-Object IO.DirectoryInfo $base).GetFiles('*', 'AllDirectories')) {
    if ($f.Name -eq 'aimem.sock') { continue }
    $f.Refresh()
    if (-not $f.Exists) { continue }
    $files[$f.FullName.Substring($base.Length).TrimStart('\')] = @{ Size = $f.Length; Time = $f.LastWriteTimeUtc.Ticks }
  }
  $files
}
# Test-StoreFile tells whether $name is a database (.db) or a log of one
# with content (.db-wal, .db-journal), by the ending of its name alone.
function Test-StoreFile($name, $sizes) {
  if ($name -like '*.db') { return $true }
  ($name -like '*.db-wal' -or $name -like '*.db-journal') -and @($sizes | Where-Object { $_ -gt 0 }).Count -gt 0
}
# Compare-StateCopy says why the copy is not whole, or ''. $before and
# $after are the state root's listings around the copy, $copy is the copy's.
# Hooks of open sessions write logs and queues at any time, so a file that
# changed only has to be there, and one that came or went need not. A
# database that changed may be torn in the copy. SQLite makes a .db-shm
# again, so it does not count. The names are read by a call: for .Keys,
# PowerShell would answer with the entry of a file named Keys.
function Compare-StateCopy($before, $after, $copy) {
  $changed = @(); $bad = @()
  foreach ($name in @($before.get_Keys()) + @($after.get_Keys()) + @($copy.get_Keys()) | Sort-Object -Unique) {
    if ($name -like '*.db-shm') { continue }
    $b = $before[$name]; $a = $after[$name]; $c = $copy[$name]
    $still = $b -and $a -and $b.Size -eq $a.Size -and $b.Time -eq $a.Time
    if (-not $still -and (Test-StoreFile $name @($b.Size, $a.Size, $c.Size))) { $changed += $name }
    elseif ($still -and (-not $c -or $c.Size -ne $a.Size)) { $bad += $name }
    elseif ($b -and $a -and -not $c) { $bad += $name }
  }
  $why = @()
  if ($bad.Count) { $why += "$($bad.Count) file(s) are missing or differ: $(Join-Names $bad)" }
  if ($changed.Count) { $why += "$($changed.Count) database file(s) changed during the copy: $(Join-Names $changed)" }
  $why -join '; '
}
function Join-Names($names) {
  "$(($names | Select-Object -First 5) -join ', ')$(if ($names.Count -gt 5) { ', ...' })"
}
# Remove-MadeCopy removes a copy that this run made. It returns '' or why
# the copy is still there.
function Remove-MadeCopy($dir) {
  $long = Get-LongPath $dir
  if (-not [IO.Directory]::Exists($long)) { return '' }
  try { Clear-ReadOnly $long; [IO.Directory]::Delete($long, $true); '' }
  catch { "the copy $dir could not be removed: $($_.Exception.GetBaseException().Message)" }
}
# Move-StateRoot renames a directory: one rename, which happens whole or not
# at all. (Move-Item moves file by file where the rename fails, and stops in
# the middle at a file in use.) Windows refuses the rename while a file in
# the directory is open, so it is tried once a second, $tries times. It
# returns '' or the reason.
function Move-StateRoot($from, $to, $tries) {
  for ($try = 1; ; $try++) {
    try { [IO.Directory]::Move((Get-LongPath $from), (Get-LongPath $to)); return '' }
    catch { $why = $_.Exception.GetBaseException().Message }
    if ($try -ge $tries) { return "$from could not be renamed ($why). A program may have a file in it open$(Get-AimemList)" }
    Start-Sleep -Seconds 1
  }
}
# Get-AimemList names the aimem processes that run now, for a message about
# a file in use. Which of them holds a file, if any, is not known.
function Get-AimemList {
  try {
    $l = @(Get-CimInstance Win32_Process -Filter "Name LIKE 'aimem.exe%'" -ErrorAction Stop |
      ForEach-Object { "PID $($_.ProcessId) $(Get-AimemVerb $_.CommandLine $_.ExecutablePath)".TrimEnd() })
    if ($l.Count) { "; aimem processes that run now: $($l -join ', ')" }
  } catch {}
}
# Stop-Upgrade ends the upgrade with $msg. A plain line first: the thrown
# message reaches the reader inside an error record, broken over lines.
function Stop-Upgrade($msg) {
  Write-Host $msg
  throw $msg
}
# Copy-StateRoot copies the state root $src to $dst, a path that does not
# exist yet. It returns '' when the copy is whole, else the reason, and then
# leaves nothing at $dst. robocopy's exit code alone does not say it: where
# the user may modify a directory but has no full control, /COPY:DATS fails
# at the first directory, copies no file and exits with 0. A program of the
# user can write the state root during the copy, so a copy that is not whole
# is made again, three tries in all, as in install.sh.
function Copy-StateRoot($src, $dst) {
  $long = Get-LongPath $dst
  for ($try = 1; ; $try++) {
    # Only what this call made is ever removed.
    if ([IO.Directory]::Exists($long) -or [IO.File]::Exists($long)) { return "$dst exists already; it was left as it is" }
    try {
      # robocopy, not Copy-Item: it skips the service socket (an AF_UNIX
      # socket file that Copy-Item and Compress-Archive die on), and
      # /COPY:DATS keeps the owner-only ACLs of the credential files.
      $before = Get-StateFiles $src
      $null = & robocopy $src $dst /E /COPY:DATS /DCOPY:DAT /XF aimem.sock /R:1 /W:1 /NFL /NDL /NJH /NJS /NP
      $code = $LASTEXITCODE
      $why = "robocopy exited with $code"
      if ($code -lt 8) {
        $differs = Compare-StateCopy $before (Get-StateFiles $src) (Get-StateFiles $dst)
        if (-not $differs) { return '' }
        $why += ", and $differs"
      }
    } catch { $why = $_.Exception.GetBaseException().Message }
    $stays = Remove-MadeCopy $dst
    if ($stays) { return "$why; $stays" }
    if ($try -ge 3) { return $why }
    Say "the copy of the state root is not whole (try $try of 3; $why); copying again"
    Start-Sleep -Seconds 2
  }
}
# Get-RightsHint says which right a copy beside the state root needs, and the
# command that grants it. The command carries no path. On the root of a
# drive or a share it would open everything there, so only the right is named.
function Get-RightsHint($root) {
  $parent = Split-Path -Parent $root
  $hint = "A copy needs full control of $parent for your account; the right to modify is not enough."
  if ([IO.Path]::GetPathRoot($parent).TrimEnd('\') -eq $parent.TrimEnd('\')) { return $hint }
  $sid = [Security.Principal.WindowsIdentity]::GetCurrent().User.Value
  "$hint If that is the cause, open PowerShell in that directory and run: icacls . /grant `"*${sid}:(OI)(CI)F`" (it covers everything in the directory), then upgrade again."
}
# Clear-ReadOnly clears the read-only attribute of every file and directory
# under $dir (git writes its pack files read-only, and robocopy /COPY:DATS
# keeps the attribute in a state copy), so Directory.Delete can remove
# them. It never enters or changes a reparse point.
function Clear-ReadOnly($dir) {
  foreach ($e in (New-Object IO.DirectoryInfo $dir).GetFileSystemInfos()) {
    if ($e.Attributes -band [IO.FileAttributes]::ReparsePoint) { continue }
    if ($e.Attributes -band [IO.FileAttributes]::ReadOnly) {
      $e.Attributes = $e.Attributes -band -bnot [IO.FileAttributes]::ReadOnly
    }
    if ($e -is [IO.DirectoryInfo]) { Clear-ReadOnly $e.FullName }
  }
}
# Remove-OldStateCopies keeps, after a healthy upgrade, the newest two state
# copies of each kind (backup-, failed-) beside $root and removes the older
# ones. It matches only <root>.<kind>-<UTC stamp> exactly, only real
# directories (no reparse point), and the fixed-width stamp makes the name
# order the copies' age. A copy that cannot be removed is only a warning.
function Remove-OldStateCopies($root) {
  $parent = Split-Path -Parent $root
  $leaf = Split-Path -Leaf $root
  foreach ($kind in 'backup', 'failed') {
    $re = '^' + [regex]::Escape("$leaf.$kind-") + '[0-9]{8}T[0-9]{6}Z$'
    $copies = @(Get-ChildItem -LiteralPath $parent -Directory -Force -ErrorAction SilentlyContinue |
        Where-Object { $_.Name -match $re -and -not ($_.Attributes -band [IO.FileAttributes]::ReparsePoint) } |
        Sort-Object Name)
    for ($i = 0; $i -lt $copies.Count - 2; $i++) {
      # The root's own spelling (a short 8.3 path stays one), as the
      # backup line above names it.
      $p = Join-Path $parent $copies[$i].Name
      # The installer's copies hold no links: robocopy copies a junction's
      # content. Should one hold a link anyway, Windows PowerShell 5.1's
      # Directory.Delete refuses it ("access denied") and leaves its
      # target alone, so the copy stays and the warning says so.
      try { Clear-ReadOnly $p; [IO.Directory]::Delete($p, $true); Say "removed the old state copy $p" }
      catch { Write-Warning "could not remove the old state copy ${p}: $($_.Exception.Message)" }
    }
  }
}
# Get-UnfinishedRollback names the copy that a stopped rollback left beside
# $root. A rollback renames it to $root as its last step, so one that is
# there means that $root is absent, new and empty, or the failed release's.
# The listing reads names only and is whole or throws; one that throws stops
# the upgrade, for such a copy may be there. A missing directory holds none.
# A drive or a share itself has no directory beside it: a rollback would
# rename it into itself, which Windows refuses, so the upgrade stops too.
function Get-UnfinishedRollback($root) {
  $re = '^' + [regex]::Escape("$(Split-Path -Leaf $root).restored-") + '[0-9]{8}T[0-9]{6}Z$'
  $parent = Split-Path -Parent $root
  if (-not $parent) {
    Stop-Upgrade "the state root $root is a drive or a share itself: no copy can stand beside it, so an upgrade could not be rolled back. Nothing was changed. While no aimem runs, move aimem's files from there into a directory, set AIMEM_STATE_DIR to that directory where it names $root now (your environment or ~/.config/aimem/env), and upgrade again"
  }
  try { $dirs = [IO.Directory]::GetDirectories((Get-LongPath $parent)) } catch {
    $e = $_.Exception.GetBaseException()
    if ($e -is [IO.DirectoryNotFoundException]) { return }
    Stop-Upgrade "could not list the directory '$parent' of the state root $root ($($e.Message.Trim())), so it is not known whether the rollback of an earlier upgrade left a copy there. Nothing was changed. Make that directory readable for your account and upgrade again"
  }
  $name = $dirs | ForEach-Object { [IO.Path]::GetFileName($_) } | Where-Object { $_ -match $re } | Sort-Object | Select-Object -Last 1
  if ($name) { Join-Path $parent $name }
}
function Invoke-Upgrade($exe, $new) {
  $wait = if ($env:AIMEM_UPGRADE_WAIT) { [int]$env:AIMEM_UPGRADE_WAIT } else { 30 }
  $oldV = Get-AimemVersion $exe
  $newV = Get-AimemVersion $new
  $root = [IO.Path]::GetFullPath((Get-StateRoot $exe (Get-AimemHealth $exe)))
  if ($root -ne [IO.Path]::GetPathRoot($root)) { $root = $root.TrimEnd('\') }
  $ts = (Get-Date).ToUniversalTime().ToString("yyyyMMdd'T'HHmmss'Z'")
  $unfinished = Get-UnfinishedRollback $root
  if ($unfinished) {
    Stop-Upgrade "the rollback of an earlier upgrade did not finish: $unfinished is still there, so $root may be missing, empty or the failed release's. Nothing was changed. The state from before that upgrade is in $($unfinished -replace '\.restored-([^.]+)$', '.backup-$1'). To go on, move $unfinished out of its directory and upgrade again: the upgrade then takes $root as it is, and starts with an empty state if it is missing. To have the earlier state, first put that backup at $root"
  }
  Say "upgrading aimem $oldV -> $newV (state root $root)"
  try { Stop-AimemService } catch {
    Start-AimemService
    throw "the service could not be stopped for the upgrade; the binary and the state root are unchanged: $($_.Exception.Message)"
  }
  $backup = $null
  if (Test-Path -LiteralPath $root) {
    $backup = "$root.backup-$ts"
    $why = Copy-StateRoot $root $backup
    if ($why) {
      Start-AimemService
      $hint = @()
      if ($why -like '*changed during the copy*') { $hint += "A program is writing a database$(Get-AimemList). End it, then upgrade again." }
      if (-not $hint.Count -or $why -like '*missing or differ*') { $hint += Get-RightsHint $root }
      Stop-Upgrade "could not copy the state root to $backup; nothing was changed: $why. $($hint -join ' ')"
    }
    Say "state backup: $backup"
  } else { Say "there is no state root at $root, so no backup is made" }
  # A running aimem.exe (an `aimem mcp` inside an agent session) blocks
  # Copy-Item over it, but Windows allows RENAMING an in-use exe: park the
  # old file under a unique name and drop the new one in.
  $park = "$exe.old-$ts"
  try { Move-Item -LiteralPath $exe $park } catch {
    Start-AimemService
    throw "cannot replace $exe (still locked even for rename): $_"
  }
  Copy-Item -LiteralPath $new $exe -Force
  Start-AimemService
  if (Wait-AimemHealth $exe $newV $wait) {
    Say "upgraded aimem $oldV -> $newV; service healthy at $newV"
    if ($backup) {
      Say "the state backup stays at $backup; the installer keeps the newest two state copies"
      Remove-OldStateCopies $root
    }
    return
  }
  Write-Warning "aimem $newV did not answer health at its version within ${wait}s; rolling back"
  try { Stop-AimemService } catch {
    if (-not $_.Exception.Data['AimemSyncRefusal']) {
      $was = if ($backup) { " The state from before the upgrade is in $backup." } else { '' }
      Stop-Upgrade "the rollback stopped before it put anything back: $($_.Exception.Message). $exe is still aimem $newV, and $root is as it left it.$was$(Get-SyncNotice)"
    }
    Write-Warning "rolling back while the sync stop could not finish: $($_.Exception.Message)"
  }
  Move-Item -LiteralPath $exe "$exe.failed-$ts" -Force
  Move-Item -LiteralPath $park $exe
  if ($backup) {
    # The copy is made and checked beside the state root and then renamed
    # into place, so an incomplete one never stands at $root.
    $restored = "$root.restored-$ts"
    $why = Copy-StateRoot $backup $restored
    $left = $root
    if (-not $why) {
      $why = Move-StateRoot $root "$root.failed-$ts" 10
      if (-not $why) {
        $left = "$root.failed-$ts"
        $why = Move-StateRoot $restored $root 10
      }
      if ($why -and $left -ne $root) {
        # The state root was renamed away. The next upgrade would take none,
        # or the one that a hook has made since, as it is. The copy that
        # stays here stops it.
        $why += "; the checked copy stays at $restored, and an upgrade stops until it is moved out of its directory"
      } elseif ($why) {
        # The state root is whole in its place and the backup holds the same:
        # a copy left here would only stop the next upgrade.
        $stays = Remove-MadeCopy $restored
        if ($stays) { $why += "; $stays" }
      }
    }
    if ($why) {
      Stop-Upgrade ("the previous binary is back, but the state root could not be restored and the service is not started: $why. " +
        "The state from before the upgrade is whole in $backup (BACKUP below), and what the failed upgrade left is whole in $left. " +
        "To restore it by hand: close the programs that use $root (ROOT below); if ROOT is there, rename it; " +
        'then run, with the two paths in place of the two words: robocopy "BACKUP" "ROOT" /E /COPY:DATS /DCOPY:DAT /XF aimem.sock ; ' +
        "check that ROOT holds the files; then run: Start-ScheduledTask -TaskName aimem-serve$(Get-SyncNotice)")
    }
  }
  Start-AimemService
  $kept = if ($backup) { " ($backup; the state the failed upgrade left is in $root.failed-$ts)" } else { '' }
  $msg = if (Wait-AimemHealth $exe $oldV $wait) {
    "ROLLED BACK: aimem $oldV is running again on the state copied before the upgrade$kept."
  } else {
    "ROLLED BACK: the previous binary and state are restored$kept, but the service does not answer health; check it."
  }
  Stop-Upgrade $msg
}
# END Invoke-Upgrade

# The service hooks Invoke-Upgrade calls: this installation's logon task
# and serve processes, and the sync task, which opens the same databases.
$script:SyncWasEnabled = $false
function Stop-AimemService {
  $sync = Get-ScheduledTask -TaskName 'aimem-sync' -ErrorAction SilentlyContinue
  if ($sync -and $sync.State -ne 'Disabled') {
    $script:SyncWasEnabled = $true
    $sync | Disable-ScheduledTask | Out-Null
  }
  Stop-ScheduledTask 'aimem-sync' -ErrorAction SilentlyContinue
  # As for serve below, stopping the sync task ends its conhost wrapper,
  # not the aimem sync under it, nor the legs that sync started.
  Invoke-AimemStop { Stop-AimemSync $Exe 30 } {
    # Stopping the TASK kills the conhost wrapper but ORPHANS its aimem
    # child, which keeps serving through the socket. Stop this
    # installation's serve processes by executable path, never by name.
    Stop-ScheduledTask 'aimem-serve' -ErrorAction SilentlyContinue
    Stop-AimemServe $Exe 30
  }
}
# Get-SyncNotice says that the scheduled sync is disabled, when it is: an
# upgrade that ends without starting the service leaves it so, because a
# sync would open the state root.
function Get-SyncNotice {
  $sync = Get-ScheduledTask -TaskName 'aimem-sync' -ErrorAction SilentlyContinue
  if ($sync -and $sync.State -eq 'Disabled') {
    ' The scheduled sync is disabled; once the service answers again, run: Enable-ScheduledTask -TaskName aimem-sync'
  }
}
function Start-AimemService {
  Start-ScheduledTask 'aimem-serve'
  if ($script:SyncWasEnabled) { Enable-ScheduledTask -TaskName 'aimem-sync' | Out-Null }
}

# BEGIN json-io
# Windows PowerShell 5.1's `-Encoding UTF8` emits a BOM, and Go's
# encoding/json rejects one. A BOM in .aimem.json therefore silently
# voids the project's hub binding and group membership — the file parses
# as absent, and the project falls back to the machine's default hub.
# Every file this script writes goes through these two, BOM-free.
$Utf8NoBom = New-Object System.Text.UTF8Encoding $false
function Write-Text($path, $text) {
  New-Item -ItemType Directory -Force (Split-Path -Parent $path) | Out-Null
  [System.IO.File]::WriteAllText($path, $text, $Utf8NoBom)
}
# Get-Content in 5.1 decodes a BOM-less file in the ANSI code page, so a
# user's non-ASCII settings came back garbled once written out as UTF-8.
# Every file this script reads goes through Read-Text: UTF-8 with or
# without a BOM, which is dropped.
function Read-Text($path) {
  [System.IO.File]::ReadAllText($path, $Utf8NoBom).TrimStart([char]0xFEFF)
}
function Read-Json($path) {
  if (Test-Path $path) { Read-Text $path | ConvertFrom-Json } else { [pscustomobject]@{} }
}
function Write-Json($path, $obj) {
  Write-Text $path (($obj | ConvertTo-Json -Depth 16) + "`r`n")
}

# Merge one checkpoint hook entry, keyed on the "aimem " command marker so
# re-runs find it. Never touches other hooks. Claude Code settings.json and
# Codex hooks.json share the same hooks block shape, so one merger serves
# both clients.
function Add-AgentHook($file, $event, $cmd, $status, $marker, $matcher = '') {
  $s = Read-Json $file
  if (-not $s.PSObject.Properties['hooks']) { $s | Add-Member hooks ([pscustomobject]@{}) }
  if (-not $s.hooks.PSObject.Properties[$event]) { $s.hooks | Add-Member $event @() }
  foreach ($entry in $s.hooks.$event) {
    foreach ($h in $entry.hooks) { if ("$($h.command)" -match [regex]::Escape($marker)) { return } }
  }
  $entry = [pscustomobject]@{
    hooks = @([pscustomobject]@{ type = 'command'; command = $cmd; timeout = 10; statusMessage = $status })
  }
  if ($matcher) { $entry = [pscustomobject]@{ matcher = $matcher; hooks = $entry.hooks } }
  $s.hooks.$event = @($s.hooks.$event) + ,$entry
  Write-Json $file $s
}

# The message delivery's Codex hooks are found by their exact command
# (case-sensitive), never by a substring: a person's own command that
# mentions "aimem deliver" is theirs, so it is neither taken for aimem's
# entry at install nor removed with it. Removal takes out aimem's handler
# alone, keeps any sibling in its group, and drops a group, an event or the
# hooks key only when aimem's removal emptied it.
function Test-ExactHook($entry, $cmd) {
  return [bool](@($entry.hooks | Where-Object { $_ -and "$($_.command)" -ceq $cmd }).Count)
}
function Add-ExactAgentHook($file, $event, $cmd, $status, $timeout = 10, $async = $false) {
  $s = Read-Json $file
  if (-not $s.PSObject.Properties['hooks']) { $s | Add-Member hooks ([pscustomobject]@{}) }
  if (-not $s.hooks.PSObject.Properties[$event]) { $s.hooks | Add-Member $event @() }
  foreach ($entry in @($s.hooks.$event)) { if (Test-ExactHook $entry $cmd) { return } }
  $hook = [pscustomobject]@{ type = 'command'; command = $cmd; timeout = $timeout }
  if ($status) { $hook | Add-Member statusMessage $status }
  if ($async) { $hook | Add-Member async $true }
  $entry = [pscustomobject]@{ hooks = @($hook) }
  $s.hooks.$event = @($s.hooks.$event) + ,$entry
  Write-Json $file $s
}
function Remove-ExactAgentHook($file, $cmd) {
  if (-not (Test-Path $file)) { return }
  $s = Read-Json $file
  if (-not $s.PSObject.Properties['hooks']) { return }
  $changed = $false
  foreach ($ev in @($s.hooks.PSObject.Properties.Name)) {
    $entries = @($s.hooks.$ev)
    if (-not @($entries | Where-Object { Test-ExactHook $_ $cmd }).Count) { continue }
    $kept = @()
    foreach ($entry in $entries) {
      if (Test-ExactHook $entry $cmd) {
        $rest = @($entry.hooks | Where-Object { "$($_.command)" -cne $cmd })
        if (-not $rest.Count) { continue }
        $entry.hooks = $rest
      }
      $kept += ,$entry
    }
    if ($kept.Count) { $s.hooks.$ev = $kept } else { $s.hooks.PSObject.Properties.Remove($ev) }
    $changed = $true
  }
  if (-not $changed) { return }
  if (-not @($s.hooks.PSObject.Properties).Count) { $s.PSObject.Properties.Remove('hooks') }
  Write-Json $file $s
}
# END json-io

# Register-AimemTasks registers (or refreshes) the logon task for
# `aimem serve` and the periodic sync task; neither starts anything.
function Register-AimemTasks {
  # Logon task for `aimem serve`; conhost --headless keeps it windowless.
  Say 'registering logon task aimem-serve'
  $action = New-ScheduledTaskAction -Execute 'conhost.exe' -Argument "--headless `"$Exe`" serve"
  $trigger = New-ScheduledTaskTrigger -AtLogOn -User $env:USERNAME
  $settings = New-ScheduledTaskSettingsSet -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries -ExecutionTimeLimit ([TimeSpan]::Zero)
  Register-ScheduledTask -TaskName 'aimem-serve' -Action $action -Trigger $trigger -Settings $settings -Force | Out-Null
  # Periodic anti-entropy sync (DESIGN-hub-sync): rides the hub API, so
  # Windows machines finally PULL curated knowledge instead of only
  # pushing events. Harmless no-op cadence when no hub is configured.
  Say 'registering sync task aimem-sync (every 10 minutes)'
  $syncAction = New-ScheduledTaskAction -Execute 'conhost.exe' -Argument "--headless `"$Exe`" sync --all-hubs"
  # No -RepetitionDuration: an empty duration repeats indefinitely.
  # [TimeSpan]::MaxValue renders as P99999999DT... which Task Scheduler
  # rejects as out of range (verified live on Windows 11).
  $syncTrigger = New-ScheduledTaskTrigger -Once -At (Get-Date).AddMinutes(2) `
    -RepetitionInterval (New-TimeSpan -Minutes 10)
  Register-ScheduledTask -TaskName 'aimem-sync' -Action $syncAction -Trigger $syncTrigger -Settings $settings -Force | Out-Null
}

function Install-User {
  # AIMEM_PREBUILT lets boot.ps1 hand over a binary it just downloaded,
  # matching install.sh. The in-repo path stays as the manual fallback.
  $prebuilt = if ($env:AIMEM_PREBUILT) { $env:AIMEM_PREBUILT }
              else { Join-Path $RepoDir 'bin\windows-amd64\aimem.exe' }
  New-Item -ItemType Directory -Force $BinDir | Out-Null
  # Sweep the copies earlier upgrades parked once nothing holds them.
  Get-ChildItem "$Exe.old*", "$Exe.failed*" -ErrorAction SilentlyContinue | ForEach-Object {
    Remove-Item $_.FullName -Force -ErrorAction SilentlyContinue
  }
  if (-not (Test-Path $prebuilt)) {
    if (-not (Get-Command go -ErrorAction SilentlyContinue)) {
      throw 'no prebuilt binary (bin\windows-amd64\aimem.exe) and no Go toolchain'
    }
    Say 'building aimem'
    $prebuilt = Join-Path $BinDir 'aimem.new.exe'
    Push-Location $RepoDir
    try { $env:CGO_ENABLED = '0'; go build -o $prebuilt ./cmd/aimem } finally { Pop-Location }
  }
  Register-AimemTasks
  if (Test-Path $Exe) {
    # An existing installation: back up its state, swap, and roll back
    # binary and state together if the new release does not come up.
    Invoke-Upgrade $Exe $prebuilt
  } else {
    Say 'installing prebuilt binary'
    Copy-Item $prebuilt $Exe -Force
    Start-AimemService
    Start-Sleep -Milliseconds 800
    try { & $Exe health | Out-Null; Say 'service healthy' }
    catch { Write-Warning 'service not answering yet; check: Get-ScheduledTask aimem-serve' }
  }
  Remove-Item (Join-Path $BinDir 'aimem.new.exe') -Force -ErrorAction SilentlyContinue
  Say "installed $Exe"

  # user PATH
  $userPath = [Environment]::GetEnvironmentVariable('Path', 'User')
  if (($userPath -split ';') -notcontains $BinDir) {
    [Environment]::SetEnvironmentVariable('Path', "$userPath;$BinDir", 'User')
    Say "added $BinDir to user PATH (new shells only)"
  }
  $env:Path = "$env:Path;$BinDir"

  Say "Claude Code user hooks -> $ClaudeSettings"
  Add-AgentHook $ClaudeSettings 'Stop'        $SubmitCmd 'Checkpointing turn'            'aimem submit-claude'
  Add-AgentHook $ClaudeSettings 'StopFailure' $SubmitCmd 'Checkpointing failed turn'     'aimem submit-claude'
  Add-AgentHook $ClaudeSettings 'PreCompact'  $SubmitCmd 'Journaling compaction marker'  'aimem submit-claude'
  Add-AgentHook $ClaudeSettings 'PostToolUseFailure' $FailureRecallCmd 'Recalling aimem for the failure' 'aimem failure-recall' 'Bash'

  # The plugin supports OpenCode 1.18+ and 2.x from one file; 1.x loaders
  # before 1.14 call every export as a function and stop OpenCode at
  # startup on it. No opencode, an unreadable version, or a 0.0.0-<tag> snapshot
  # build (current code, not an old release): install as before.
  $ocOld = $null
  $oc = Get-Command opencode -ErrorAction SilentlyContinue
  if ($oc) {
    # Same PS 5.1 trap as the codex calls below: relax EAP around the
    # native call, or any stderr from it would abort the whole install.
    $prevEap = $ErrorActionPreference
    $ErrorActionPreference = 'Continue'
    $raw = ''
    try { $raw = (& $oc.Source --version 2>$null | Out-String) } catch { }
    $ErrorActionPreference = $prevEap
    if ($raw -match '(\d+)\.(\d+)(\.\d+)?' -and $Matches[0] -notin @('0.0.0', '0.0')) {
      $maj = [int]$Matches[1]; $min = [int]$Matches[2]
      if ($maj -eq 0 -or ($maj -eq 1 -and $min -lt 18)) { $ocOld = $Matches[0] }
    }
  }
  if ($ocOld) {
    Write-Warning ("OpenCode $ocOld is older than 1.18, the oldest release this aimem plugin supports " +
      "(before 1.14 it would stop OpenCode at startup), so $OcPluginDir\aimem.ts was not installed or updated. " +
      'Upgrade OpenCode, then re-run this install.')
  } else {
    # An unchanged plugin is not written again: OpenCode reloads the plugin
    # when its file is replaced, which ends every waiter of a running
    # OpenCode until each session's next prompt (docs/MESSAGES.md).
    $ocSrc = Join-Path $RepoDir '.opencode\plugin\aimem.ts'
    $ocDst = Join-Path $OcPluginDir 'aimem.ts'
    $ocSame = (Test-Path -LiteralPath $ocDst -PathType Leaf) -and
      ((Get-FileHash -LiteralPath $ocSrc -Algorithm SHA256).Hash -eq (Get-FileHash -LiteralPath $ocDst -Algorithm SHA256).Hash)
    if ($ocSame) {
      Say "OpenCode global plugin unchanged: $ocDst"
    } else {
      Say "OpenCode global plugin -> $ocDst"
      New-Item -ItemType Directory -Force $OcPluginDir | Out-Null
      Copy-Item $ocSrc $ocDst -Force
    }
  }

  # Codex CLI: same checkpoint hooks, user-level (loads regardless of
  # project trust; Codex has no StopFailure). Wired even when codex is
  # absent — inert config until Codex reads it, like the other clients.
  $codexHooks = Join-Path $CodexHome 'hooks.json'
  Say "Codex user hooks -> $codexHooks"
  Add-AgentHook $codexHooks 'Stop'       $CodexSubmitCmd 'Checkpointing turn'           'aimem submit-codex'
  Add-AgentHook $codexHooks 'PreCompact' $CodexSubmitCmd 'Journaling compaction marker' 'aimem submit-codex'
  Add-ExactAgentHook $codexHooks 'SessionStart'     $CodexDeliverCmd 'Checking messages from other agents'
  Add-ExactAgentHook $codexHooks 'UserPromptSubmit' $CodexDeliverCmd 'Checking messages from other agents'
  Add-ExactAgentHook $codexHooks 'Stop'             $CodexDeliverCmd 'Checking messages from other agents'
  # After each tool call, for critical messages only. It shows no status
  # line, and its own limit of a second is below this timeout.
  Add-ExactAgentHook $codexHooks 'PostToolUse'      $CodexDeliverCmd '' 5
  Add-ExactAgentHook $codexHooks 'Stop'             $CodexWaiterCmd '' 86400 $true
  # Codex clamps a SessionEnd hook to 3 s (and lists a larger timeout as
  # an issue on its hooks page), so the entry asks for exactly that. It
  # releases the session's claim of the name at its end (docs/MESSAGES.md,
  # "Codex: the end of a session").
  Add-ExactAgentHook $codexHooks 'SessionEnd'       $CodexDeliverCmd '' 3
  Add-ExactAgentHook $codexHooks 'SessionEnd'       $CodexWaiterCmd '' 3
  # MCP recall facade: Codex registers MCP servers globally in
  # ~/.codex/config.toml. Prefer the official CLI writer; the guarded
  # TOML append is the fallback BOTH when codex is off PATH and when
  # `codex mcp add` fails. CAUTION: under this script's EAP=Stop, a
  # `2>$null` on a native command turns its expected stderr ("server
  # not registered") into a TERMINATING error in PS 5.1 — the codex
  # calls run under a locally relaxed preference for that reason.
  $mcpDone = $false
  if (Get-Command codex -ErrorAction SilentlyContinue) {
    $prevEap = $ErrorActionPreference
    $ErrorActionPreference = 'Continue'
    $null = codex mcp get aimem 2>$null
    $mcpDone = ($LASTEXITCODE -eq 0)
    if (-not $mcpDone) {
      $null = codex mcp add aimem -- aimem mcp 2>$null
      $mcpDone = ($LASTEXITCODE -eq 0)
    }
    $ErrorActionPreference = $prevEap
    if (-not $mcpDone) { Write-Warning 'codex mcp add failed; falling back to config.toml append' }
  }
  if (-not $mcpDone) {
    $codexToml = Join-Path $CodexHome 'config.toml'
    # Match hand-written spellings too (quoted key, inline table): a
    # missed match would append a duplicate key and break the whole
    # config.toml parse. A false positive merely skips the append.
    $haveEntry = (Test-Path $codexToml) -and ((Read-Text $codexToml) -match '(?m)^\[mcp_servers\."?aimem"?\]|^\s*"?aimem"?\s*=\s*\{')
    if (-not $haveEntry) {
      New-Item -ItemType Directory -Force $CodexHome | Out-Null
      [System.IO.File]::AppendAllText($codexToml, "`n[mcp_servers.aimem]`ncommand = `"aimem`"`nargs = [`"mcp`"]`n", $Utf8NoBom)
    }
  }
  Say 'Codex wired (first Codex run will ask once to trust the new hooks)'
  Say 'Codex: until a person has trusted these hooks, Codex runs none of them: no message from other agents is delivered and nothing says so (docs/MESSAGES.md)'

  & $Exe spool-flush 2>$null | Out-Null
  # Whether a session may call aimem's message tools (send, find) without
  # asking is the operator's answer: asked once per client on a console,
  # default no, or given by AIMEM_MESSAGE_TOOLS; with neither, nothing
  # changes (docs/MESSAGES.md, "Letting a woken session reply"). aimem
  # asks only when its input is a console, so a redirected install is
  # never asked.
  & $Exe permissions setup
  if ($LASTEXITCODE -ne 0) { Write-Warning 'aimem permissions setup failed; run it again with: aimem permissions setup' }
  Say 'user install done. Restart running OpenCode, Claude Code, and Codex sessions to activate.'
  Say 'OpenCode 2.x keeps a background server that holds the plugin it loaded: run `opencode service restart` once to load this one.'
}

# BEGIN wire-decision
# Test-HomeDir: is $dir the user's home directory?
function Test-HomeDir($dir) {
  $a = (Resolve-Path -LiteralPath $dir).ProviderPath.TrimEnd('\', '/')
  $b = (Resolve-Path -LiteralPath $env:USERPROFILE).ProviderPath.TrimEnd('\', '/')
  return [string]::Equals($a, $b, [StringComparison]::OrdinalIgnoreCase)
}
# Get-WireSkipReason: '' when the bootstrap wires $dir as a project,
# otherwise why it does not. An upgrade wires only a project that already
# has its .aimem.json, so the one-liner can upgrade from any directory; a
# fresh install wires the directory it runs in.
function Get-WireSkipReason($dir, $wasInstalled) {
  if ($env:AIMEM_USER_ONLY -eq '1') { return 'AIMEM_USER_ONLY=1' }
  if (Test-HomeDir $dir) { return "$dir is the home directory, which is never wired as a project" }
  if ($wasInstalled -and -not (Test-Path -LiteralPath (Join-Path $dir '.aimem.json'))) {
    return "aimem was already installed and $dir has no .aimem.json"
  }
  return ''
}
# END wire-decision

function Assert-NotHome($dir) {
  if (Test-HomeDir $dir) {
    throw "refusing to wire the home directory $dir as a project: Claude Code would read its CLAUDE.md in every session under it. Run this inside a project directory."
  }
}

function Wire-Project($dir) {
  $dir = (Resolve-Path $dir).Path
  Assert-NotHome $dir
  Say "wiring project $dir"
  # The binary owns the project part (`aimem wire`), the same for both
  # installers. AIMEM_PROJECT and AIMEM_GROUPS pre-declare a new project's
  # pinned id and shared knowledge groups; an existing .aimem.json keeps its own.
  $aimem = if (Test-Path $Exe) { $Exe } else { (Get-Command aimem -ErrorAction Stop).Source }
  $wireArgs = @('wire', $dir)
  if (-not (Test-Path -LiteralPath (Join-Path $dir '.aimem.json'))) {
    if ($env:AIMEM_PROJECT) { $wireArgs += @('--project', $env:AIMEM_PROJECT) }
    if ($env:AIMEM_GROUPS) { $wireArgs += @('--groups', $env:AIMEM_GROUPS) }
  }
  & $aimem @wireArgs
  if ($LASTEXITCODE -eq 2) { throw "the installed aimem ($aimem) has no ``aimem wire``; re-run with AIMEM_REINSTALL=1 to install the current release" }
  if ($LASTEXITCODE -ne 0) { throw "aimem is installed, but $dir was not wired: the aimem wire message above says why and what to do next" }
}

function Uninstall-User {
  Unregister-ScheduledTask -TaskName 'aimem-serve' -Confirm:$false -ErrorAction SilentlyContinue
  Unregister-ScheduledTask -TaskName 'aimem-sync' -Confirm:$false -ErrorAction SilentlyContinue
  # Take out the permission entries aimem wrote while aimem, which reads
  # its record of them, is still installed; a person's own entries stay.
  if (Test-Path $Exe) {
    & $Exe permissions revoke --forget all
    if ($LASTEXITCODE -ne 0) { Write-Warning "aimem permissions revoke failed; remove aimem's entries by hand (docs/MESSAGES.md)" }
  }
  Remove-Item $Exe -ErrorAction SilentlyContinue
  Remove-Item (Join-Path $OcPluginDir 'aimem.ts') -ErrorAction SilentlyContinue
  if (Test-Path $ClaudeSettings) {
    $s = Read-Json $ClaudeSettings
    if ($s.PSObject.Properties['hooks']) {
      foreach ($ev in @($s.hooks.PSObject.Properties.Name)) {
        $kept = @($s.hooks.$ev | Where-Object {
          -not (@($_.hooks | Where-Object { "$($_.command)" -match 'aimem submit-claude|aimem failure-recall' }).Count)
        })
        if ($kept.Count) { $s.hooks.$ev = $kept } else { $s.hooks.PSObject.Properties.Remove($ev) }
      }
      Write-Json $ClaudeSettings $s
    }
  }
  $codexHooks = Join-Path $CodexHome 'hooks.json'
  if (Test-Path $codexHooks) {
    $s = Read-Json $codexHooks
    if ($s.PSObject.Properties['hooks']) {
      foreach ($ev in @($s.hooks.PSObject.Properties.Name)) {
        $kept = @($s.hooks.$ev | Where-Object {
          -not (@($_.hooks | Where-Object { "$($_.command)" -match 'aimem submit-codex' }).Count)
        })
        if ($kept.Count) { $s.hooks.$ev = $kept } else { $s.hooks.PSObject.Properties.Remove($ev) }
      }
      Write-Json $codexHooks $s
    }
  }
  Remove-ExactAgentHook $codexHooks $CodexDeliverCmd
  Remove-ExactAgentHook $codexHooks $CodexWaiterCmd
  if (Get-Command codex -ErrorAction SilentlyContinue) {
    # Same PS 5.1 trap as in Install-User: relax EAP around the native
    # call or the expected "no such server" stderr becomes terminating.
    $prevEap = $ErrorActionPreference
    $ErrorActionPreference = 'Continue'
    $null = codex mcp remove aimem 2>$null
    $ErrorActionPreference = $prevEap
  }
  # The TOML-append fallback registration must come out here too — the
  # CLI removal above only runs when codex is on PATH, which is exactly
  # the case in which the fallback was NOT used.
  $codexToml = Join-Path $CodexHome 'config.toml'
  if (Test-Path $codexToml) {
    $t = Read-Text $codexToml
    $t2 = [regex]::Replace($t, '(?ms)^\[mcp_servers\.aimem\]\r?\n.*?(?=^\[|\z)', '')
    if ($t2 -ne $t) { [System.IO.File]::WriteAllText($codexToml, $t2, $Utf8NoBom) }
  }
  Say 'user install removed (journal data left untouched)'
}

# Test-Older: is installed release $have older than $want? Build suffixes
# are ignored; an empty $have (binary too old for `aimem version`) counts as
# older; a $have with no numeric part (dev) is unknown and never does.
function Test-Older($have, $want) {
  if (-not $want) { return $false }
  if (-not $have) { return $true }
  $a = ($have -replace '^v', '') -replace '[^0-9.].*$', ''
  $b = ($want -replace '^v', '') -replace '[^0-9.].*$', ''
  if (-not $a) { return $false }
  try { return ([Version]$a -lt [Version]$b) } catch { return $false }
}

if ($UninstallUser) { Uninstall-User; return }
if (-not $UserOnly -and -not $Target) { $Target = (Get-Location).Path }
# An explicit project target is refused before anything is installed.
if (-not $UserOnly -and -not $Bootstrap) { Assert-NotHome $Target }
$wasInstalled = [bool](Get-Command aimem -ErrorAction SilentlyContinue) -or (Test-Path $Exe)
$have = ''
if (Get-Command aimem -ErrorAction SilentlyContinue) {
  try { $have = "$((& aimem version 2>$null) -split '\s+' | Select-Object -Index 1)" } catch { $have = '' }
}
if (-not (Get-Command aimem -ErrorAction SilentlyContinue) -or $env:AIMEM_REINSTALL -eq '1' -or $UserOnly) {
  Install-User
} elseif (Test-Older $have $env:AIMEM_TARGET_VERSION) {
  Say "installed aimem $have is older than $($env:AIMEM_TARGET_VERSION); upgrading"
  Install-User
} else {
  Say "aimem $have already on PATH and not older than the release; skipping user install (set AIMEM_REINSTALL=1 to force)"
}
if ($env:AIMEM_HUB_URL -and $env:AIMEM_HUB_TOKEN) {
  & $Exe hub $env:AIMEM_HUB_URL $env:AIMEM_HUB_TOKEN
  Say "hub push configured: $env:AIMEM_HUB_URL"
}
if ($UserOnly) { return }
$skip = if ($Bootstrap) { Get-WireSkipReason $Target $wasInstalled } else { '' }
if ($skip) {
  Say "user level only, no project wired: $skip"
  Say 'to wire a project, run `aimem wire` in the project directory'
  return
}
Wire-Project $Target
