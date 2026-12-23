# A real client upgrade on a hosted Windows runner, from the previous
# release to the tree under test: the checks of scripts/check-client-upgrade.sh
# (read its header), without the team join, whose path on Windows is the
# same shell script's. The service is the aimem-serve logon task.
#
# scripts/upgrade-versions.sh derives FROM and TO (Git for Windows' bash
# runs it). README's boot.ps1 block installs FROM; FROM's own
# `aimem upgrade --release TO` installs an export of the tree. Before the
# upgrade FROM's binary serves a throwaway hub and FROM wires a checkout to
# it; after the upgrade the tree's MCP server lists the standalone set there.
# The failure run's stand-in binary is compiled here with Add-Type.
#
# It installs into the account it runs in, so it runs only on a CI runner,
# and it needs go to build the tree.
$ErrorActionPreference = 'Stop'
if ($env:CI -ne 'true' -or $env:OS -ne 'Windows_NT') {
  [Console]::Error.WriteLine('check-client-upgrade: runs only on a Windows CI runner (it installs into this account)')
  exit 2
}
$root = Split-Path -Parent $PSScriptRoot
Set-Location $root
$versions = & bash scripts/upgrade-versions.sh
if ($LASTEXITCODE -ne 0) { throw 'FAIL: scripts/upgrade-versions.sh could not derive the versions' }
$cfg = @{}
foreach ($l in @($versions) + @(Get-Content (Join-Path $root 'scripts\client-upgrade.env'))) {
  if ($l -match '^(FROM|TO|ROLLBACK_LINE_SINCE)=(.*)$') { $cfg[$Matches[1]] = $Matches[2] }
}
$From = $cfg['FROM']; $To = $cfg['TO']; $Since = $cfg['ROLLBACK_LINE_SINCE']
foreach ($v in $From, $To, $Since) {
  if ($v -notmatch '^v[0-9]+\.[0-9]+\.[0-9]+$') { throw "FAIL: bad version '$v'" }
}
"upgrade: $From (the previous release) -> $To (this tree, $(git rev-parse --short HEAD))"
$Repo = 'BlackVS/aimem'
$DL = "https://github.com/$Repo/releases/download"
$Bin = Join-Path $env:LOCALAPPDATA 'aimem\bin\aimem.exe'
$Asset = 'aimem-windows-amd64.exe'
$Plugin = Join-Path $env:USERPROFILE '.config\opencode\plugins\aimem.ts'
$W = Join-Path $env:RUNNER_TEMP ('client-upgrade-' + [guid]::NewGuid().ToString('N').Substring(0, 8))
New-Item -ItemType Directory -Path $W | Out-Null
[Net.ServicePointManager]::SecurityProtocol = [Net.SecurityProtocolType]::Tls12

function Fail($m) { throw "FAIL: $m" }
function Sha($p) { (Get-FileHash -LiteralPath $p -Algorithm SHA256).Hash.ToLower() }
$f = Join-Path $W "SHA256SUMS.$From"
Invoke-WebRequest "$DL/$From/SHA256SUMS" -OutFile $f -UseBasicParsing
$SumsFrom = @{}
foreach ($l in Get-Content $f) { $p = $l -split '\s+'; if ($p.Count -ge 2) { $SumsFrom[$p[1].TrimStart('*')] = $p[0].ToLower() } }

# Runs an executable with its output in files; returns @{Out; Err; Code}.
# Not &: PowerShell 5.1 would wrap the command's stderr lines in error
# records. Not Start-Process -PassThru either: it hands back a process
# object it opened after the start, and a command that exits first, such
# as a quick `aimem health`, can leave its ExitCode empty. So cmd.exe runs
# the command with its output in files (files, not pipes: a service the
# command starts may hold them open), started by Process.Start, which owns
# the process handle from the start; cmd /c exits with the command's code.
# Vars names environment variables for this command only; In is a file
# for its standard input; Dir its working directory. An argument with
# whitespace or a cmd metacharacter is quoted; one with % or a double
# quote, which cmd would still change, is refused.
function Invoke-Exe($exe, [string[]]$a, $Vars = @{}, $In = $null, $Dir = $W) {
  foreach ($x in @($exe) + $a) { if ($x -match '[%"]') { Fail "Invoke-Exe cannot pass an argument with % or a double quote through cmd: $x" } }
  $log = Join-Path $W ('run-' + [guid]::NewGuid().ToString('N').Substring(0, 8))
  $q = @($a | ForEach-Object { if ($_ -match '[\s&|<>^()]') { '"' + $_ + '"' } else { $_ } })
  $line = '"' + $exe + '" ' + ($q -join ' ') + ' > "' + $log + '.out" 2> "' + $log + '.err"'
  if ($In) { $line += ' < "' + $In + '"' }
  $psi = New-Object Diagnostics.ProcessStartInfo
  $psi.FileName = Join-Path $env:SystemRoot 'System32\cmd.exe'
  $psi.Arguments = '/d /s /c "' + $line + '"'
  $psi.UseShellExecute = $false
  $psi.WorkingDirectory = $Dir
  foreach ($k in $Vars.Keys) { $psi.EnvironmentVariables[$k] = $Vars[$k] }
  $p = [Diagnostics.Process]::Start($psi)
  $p.WaitForExit()
  $code = $p.ExitCode
  $p.Dispose()
  $read = { param($f) if (Test-Path -LiteralPath $f) { [IO.File]::ReadAllText($f) } else { '' } }
  @{ Out = (& $read "$log.out"); Err = (& $read "$log.err"); Code = $code }
}
# The exit code with its type, for a failure message.
function Show-Code($c) { if ($null -eq $c) { '(none)' } else { "$c ($($c.GetType().Name))" } }
# Runs the installed aimem with its output in a log, shown; returns its exit code.
function Invoke-Logged($log, [string[]]$a, $Vars = @{}) {
  $r = Invoke-Exe $Bin $a -Vars $Vars
  Set-Content $log ($r.Out + $r.Err)
  Get-Content $log | Out-Host
  $r.Code
}
function Assert-Serving($v, $when) {
  $h = Invoke-Exe $Bin @('health')
  if (($h.Out + $h.Err) -notlike "*`"version`":`"$v`"*") { $h.Out + $h.Err; Fail "no health at $v ($when)" }
  $task = Get-ScheduledTask -TaskName 'aimem-serve' -ErrorAction SilentlyContinue
  if (-not $task -or $task.State -ne 'Running') { Fail "the aimem-serve logon task is not running ($when)" }
  "ok: serving $v ($when)"
}
# Builds an aiforge export of release $To in $dir, with the tree's
# installers and plugin and $exe as the platform's asset.
function Export-Tree($dir, $exe) {
  $x = Join-Path $dir "aimem\$To"; New-Item -ItemType Directory -Path $x -Force | Out-Null
  Copy-Item (Join-Path $root 'install.sh'), (Join-Path $root 'install.ps1') $x
  Copy-Item (Join-Path $root '.opencode\plugin\aimem.ts') (Join-Path $x 'aimem-opencode.ts')
  Copy-Item $exe (Join-Path $x $Asset)
  $lines = foreach ($n in 'install.sh', 'install.ps1', 'aimem-opencode.ts', $Asset) { "$(Sha (Join-Path $x $n))  $n" }
  [IO.File]::WriteAllText((Join-Path $x 'SHA256SUMS'), (($lines -join "`n") + "`n"))
  [IO.File]::WriteAllText((Join-Path $dir 'MANIFEST'), "aiforge-export 1`naimem $To`n")
}

"--- the tree, built as $To"
$Tree = Join-Path $W 'tree\aimem.exe'
$r = Invoke-Exe 'go' @('build', '-trimpath', '-ldflags', "-s -w -X main.version=$To", '-o', $Tree, './cmd/aimem') -Vars @{ CGO_ENABLED = '0' } -Dir $root
if ($r.Code -ne 0) { $r.Err; Fail 'the tree does not build' }
if ((Invoke-Exe $Tree @('version')).Out.Trim() -ne "aimem $To") { Fail "the tree's build does not report $To" }
Export-Tree (Join-Path $W 'export') $Tree
$Stub = Join-Path $W 'stand-in.exe'
Add-Type -OutputType ConsoleApplication -OutputAssembly $Stub -TypeDefinition @"
public static class Stub {
  public static int Main(string[] a) {
    if (a.Length > 0 && a[0] == "version") { System.Console.WriteLine("aimem $To"); return 0; }
    return 1;
  }
}
"@
Export-Tree (Join-Path $W 'fail-export') $Stub

"--- one-liner install of $From (README's boot.ps1 block)"
$d = Join-Path $W 'boot'; New-Item -ItemType Directory -Path $d | Out-Null
$f = Join-Path $d 'boot.ps1'
Invoke-WebRequest "$DL/$From/boot.ps1" -OutFile $f -UseBasicParsing
if ((Sha $f) -ne $SumsFrom['boot.ps1']) { Fail "boot.ps1 does not match $From's SHA256SUMS" }
Unblock-File $f
$env:AIMEM_USER_ONLY = '1'
& powershell -NoProfile -ExecutionPolicy RemoteSigned -File $f
$rc = $LASTEXITCODE
Remove-Item Env:AIMEM_USER_ONLY
if ($rc -ne 0) { Fail "the install of $From exited $rc" }
Assert-Serving $From 'after install'
if ((Sha $Bin) -ne $SumsFrom[$Asset]) { Fail "the installed binary is not $From's $Asset" }

"--- a throwaway hub on $From's binary; a checkout wired by $From"
$H = Join-Path $W 'hub'
foreach ($s in 'home', 'state', 'tls') { New-Item -ItemType Directory -Path (Join-Path $H $s) -Force | Out-Null }
$HubExe = Join-Path $H 'aimem.exe'
Copy-Item $Bin $HubExe
$r = Invoke-Exe 'go' @('run', (Join-Path (& go env GOROOT) 'src\crypto\tls\generate_cert.go'), '--host', '127.0.0.1', '--ca', '--duration', '2h') -Dir (Join-Path $H 'tls')
if ($r.Code -ne 0) { $r.Err; Fail 'no certificate for the throwaway hub' }
$Port = 47941
$HubEnv = @{ AIMEM_STATE_DIR = (Join-Path $H 'state'); AIMEM_SOCKET = (Join-Path $H 'state\aimem.sock')
  HOME = (Join-Path $H 'home'); USERPROFILE = (Join-Path $H 'home') }
$ServeEnv = $HubEnv.Clone()
$ServeEnv.AIMEM_HTTP_LISTEN = "127.0.0.1:$Port"
$ServeEnv.AIMEM_HTTP_TOKEN = [guid]::NewGuid().ToString('N')
$ServeEnv.AIMEM_TLS_CERT = Join-Path $H 'tls\cert.pem'
$ServeEnv.AIMEM_TLS_KEY = Join-Path $H 'tls\key.pem'
$saved = @{}
foreach ($k in $ServeEnv.Keys) { $saved[$k] = [Environment]::GetEnvironmentVariable($k); [Environment]::SetEnvironmentVariable($k, $ServeEnv[$k]) }
try {
  $HubProc = Start-Process -FilePath $HubExe -ArgumentList 'serve' -NoNewWindow -PassThru `
    -RedirectStandardOutput (Join-Path $H 'serve.out') -RedirectStandardError (Join-Path $H 'serve.err')
} finally {
  foreach ($k in $saved.Keys) { [Environment]::SetEnvironmentVariable($k, $saved[$k]) }
}
try {
  function Hub([string[]]$a) {
    $r = Invoke-Exe $HubExe $a -Vars $HubEnv
    if ($r.Code -ne 0) { Fail "aimem $($a[0..1] -join ' ') on the throwaway hub exited $(Show-Code $r.Code); its error output: $($r.Err.Trim())" }
    $r
  }
  for ($i = 0; $i -lt 50; $i++) { if ((Invoke-Exe $HubExe @('health') -Vars $HubEnv).Code -eq 0) { break }; Start-Sleep -Milliseconds 200 }
  $null = Hub @('health')
  $Expiry = [DateTime]::UtcNow.AddDays(30).ToString('yyyy-MM-ddTHH:mm:ssZ')
  $null = Hub @('tasks', 'on', '-p', 'upgrade-scenario')
  # The secret is the one line of hex; it goes to a file and is never printed.
  $tok = @((Hub @('token', 'add', 'upgrade-workstation')).Out -split "`r?`n" | Where-Object { $_ -match '^[0-9a-f]{32,}$' })
  if ($tok.Count -ne 1) { Fail 'aimem token add did not print one token line' }
  $WsToken = Join-Path $H 'workstation.token'
  [IO.File]::WriteAllText($WsToken, $tok[0] + "`n")
  $me = [Security.Principal.WindowsIdentity]::GetCurrent().Name
  & icacls $WsToken /inheritance:r /grant:r "${me}:F" | Out-Null
  $WorkerToken = Join-Path $H 'worker.token'
  $null = Hub @('teams', 'provision', 'create', 'upgrade-scenario', '--team', 'Pilot', '--coordinator', 'upgrade-member',
    '--create-user', '--label', 'upgrade-member', '--expiry', $Expiry, '--output', $WorkerToken)
  $r = Invoke-Exe $Bin @('hub', 'add', 'upgrade', "https://127.0.0.1:$Port", '--token-file', $WsToken, '--ca-file', (Join-Path $H 'tls\cert.pem'))
  if ($r.Code -ne 0) { $r.Err; Fail "$From's hub add exited $(Show-Code $r.Code)" }
  $Co = Join-Path $W 'alone'; New-Item -ItemType Directory -Path $Co | Out-Null
  & git -C $Co init -q
  $r = Invoke-Exe $Bin @('wire', '--project', 'upgrade-scenario', '--hub', 'upgrade') -Dir $Co
  if ($r.Code -ne 0) { $r.Err; Fail "$From's aimem wire exited $(Show-Code $r.Code)" }
  $r = Invoke-Exe $Bin @('task-token', 'set') -In $WorkerToken -Dir $Co
  if ($r.Code -ne 0) { $r.Err; Fail "$From's task-token set exited $(Show-Code $r.Code)" }

  # The names the checkout's MCP server lists, from a session started now.
  $McpIn = Join-Path $W 'mcp.in'
  [IO.File]::WriteAllText($McpIn, (@(
    '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"upgrade-check","version":"1"}}}',
    '{"jsonrpc":"2.0","id":2,"method":"tools/list"}') -join "`n") + "`n")
  function Get-Tools {
    $r = Invoke-Exe $Bin @('mcp') -In $McpIn -Dir $Co
    foreach ($l in $r.Out -split "`r?`n") {
      if (-not $l.Trim()) { continue }
      $m = $l | ConvertFrom-Json
      if ($m.id -eq 2) { return @($m.result.tools | ForEach-Object { $_.name } | Sort-Object) }
    }
    $r.Err; Fail 'the MCP server answered no tools/list'
  }
  "$From lists $((Get-Tools).Count) tools in the checkout"

  "--- $To with a binary that never answers health: the upgrade must roll back"
  $rc = Invoke-Logged (Join-Path $W 'fail.log') @('upgrade', '--release', $To) -Vars @{ AIMEM_BASE = (Join-Path $W 'fail-export'); AIMEM_UPGRADE_WAIT = '10' }
  if ($rc -eq 0) { Fail 'the upgrade to a binary that never serves exited 0' }
  if (-not (Select-String -LiteralPath (Join-Path $W 'fail.log') -SimpleMatch 'ROLLED BACK')) { Fail 'the failed upgrade did not say ROLLED BACK' }
  if ([version]$From.TrimStart('v') -ge [version]$Since.TrimStart('v')) {
    $last = Get-Content (Join-Path $W 'fail.log') | Where-Object { $_.Trim() } | Select-Object -Last 1
    if (-not "$last".StartsWith("aimem: the upgrade to $To failed and was rolled back: aimem $From is running again")) {
      Fail 'the failed upgrade did not end with the line that says it was rolled back'
    }
  }
  if ((Sha $Bin) -ne $SumsFrom[$Asset]) { Fail "the binary after the rollback is not $From's $Asset" }
  Assert-Serving $From 'after the rollback'

  # The same failure while a program holds a file of the state root open: the
  # state root must stay whole, and the commands of the message must bring
  # the earlier state and the service back.
  "--- $To with a binary that never answers health, and a file of the state root in use"
  $StateRoot = (Invoke-Exe $Bin @('state-root')).Out.Trim()
  $Mark = Join-Path $StateRoot 'upgrade-check.txt'
  [IO.File]::WriteAllText($Mark, 'before')
  $held = [IO.File]::Open($Mark, 'Open', 'Read', 'ReadWrite')
  try {
    $rc = Invoke-Logged (Join-Path $W 'held.log') @('upgrade', '--release', $To) -Vars @{ AIMEM_BASE = (Join-Path $W 'fail-export'); AIMEM_UPGRADE_WAIT = '10' }
  } finally { $held.Dispose() }
  if ($rc -eq 0) { Fail 'the upgrade that could not be rolled back exited 0' }
  $said = "$(Get-Content (Join-Path $W 'held.log') | Where-Object { $_ -like 'the previous binary is back, but the state root could not be restored*' } | Select-Object -First 1)"
  if (-not $said) { Fail 'the rollback did not say that the state root could not be restored' }
  if ((Sha $Bin) -ne $SumsFrom[$Asset]) { Fail "the binary after the refused rollback is not $From's $Asset" }
  if (-not (Test-Path -LiteralPath $Mark)) { Fail 'the refused rollback moved the state root' }
  if ($said -notmatch 'is whole in (.+?) \(BACKUP below\)') { Fail 'the message names no backup' }
  $Copy = $Matches[1]
  if ($said -notmatch 'robocopy "BACKUP" "ROOT" ([^;]+?) ;') { Fail 'the message gives no copy command' }
  $flags = $Matches[1] -split ' '
  $syncTask = Get-ScheduledTask -TaskName 'aimem-sync' -ErrorAction SilentlyContinue
  if ($syncTask -and $syncTask.State -eq 'Disabled' -and $said -notlike '*Enable-ScheduledTask -TaskName aimem-sync*') { Fail 'the message does not say that the sync is disabled' }
  $aside = "$StateRoot-aside"
  [IO.Directory]::Move($StateRoot, $aside)
  & robocopy $Copy $StateRoot @flags | Out-Null
  if ($LASTEXITCODE -ge 8) { Fail "the copy command of the message exited $LASTEXITCODE" }
  if (-not (Test-Path -LiteralPath $Mark)) { Fail 'the copy command did not restore the state' }
  Start-ScheduledTask -TaskName aimem-serve
  if ($syncTask) { Enable-ScheduledTask -TaskName aimem-sync | Out-Null }
  for ($i = 0; $i -lt 100; $i++) { if ((Invoke-Exe $Bin @('health')).Code -eq 0) { break }; Start-Sleep -Milliseconds 300 }
  Assert-Serving $From 'after the restore by hand'
  $r = Invoke-Exe $Bin @('hub', 'list') -Dir $Co
  if ($r.Code -ne 0 -or $r.Out -notlike '*upgrade*') { $r.Out + $r.Err; Fail 'the restored state lost the hub binding' }
  [IO.Directory]::Delete($aside, $true)

  # The user may modify the state root's directory but has no full control:
  # the state cannot be copied with its permissions, so the upgrade stops
  # with nothing changed, and the command it prints opens the way. A runner's
  # account is an administrator whose privileges let robocopy set permissions
  # all the same, so the upgrade runs without them (testdata/limited). It
  # keeps the group, without which the tasks cannot be registered here. A
  # scratch copy first shows that the case is made: robocopy copies nothing.
  "--- $To where the state root cannot be copied: the upgrade must stop"
  $StateParent = Split-Path -Parent $StateRoot
  $Sid = [Security.Principal.WindowsIdentity]::GetCurrent().User.Value
  $before = @(Get-ChildItem -LiteralPath $StateParent -Directory -Force | ForEach-Object { $_.Name } | Sort-Object) -join ' '
  & icacls $StateParent /inheritance:r /grant:r "*${Sid}:(OI)(CI)M" '*S-1-5-18:(OI)(CI)F' | Out-Null
  if ($LASTEXITCODE -ne 0) { Fail 'icacls could not take full control away' }
  $Limited = Join-Path $W 'limited.exe'
  $r = Invoke-Exe 'go' @('build', '-o', $Limited, './internal/installer/testdata/limited') -Dir $root
  if ($r.Code -ne 0) { $r.Err; Fail 'testdata/limited does not build' }
  $scratch = Join-Path $W 'modify-only'
  New-Item -ItemType Directory -Path (Join-Path $scratch 'from') | Out-Null
  [IO.File]::WriteAllText((Join-Path $scratch 'from\file.txt'), 'x')
  & icacls $scratch /inheritance:r /grant:r "*${Sid}:(OI)(CI)M" '*S-1-5-18:(OI)(CI)F' | Out-Null
  if ($LASTEXITCODE -ne 0) { Fail 'icacls could not take full control of the scratch directory away' }
  $r = Invoke-Exe $Limited @('-keep-admin', 'robocopy', (Join-Path $scratch 'from'), (Join-Path $scratch 'to'), '/E', '/COPY:DATS', '/DCOPY:DAT', '/R:1', '/W:1')
  $n = @(Get-ChildItem -LiteralPath (Join-Path $scratch 'to') -Recurse -File -Force -ErrorAction SilentlyContinue).Count
  "premise: without the privileges robocopy exited with $($r.Code) and copied $n of 1 files"
  if ($n -ne 0 -or $r.Out -notmatch 'ERROR 5 ') { $r.Out + $r.Err; Fail 'the case was not made: robocopy was not refused the permissions' }
  # Diagnosis: the scratch directory and the state root's place side by side,
  # seen with that token, and again from inside the upgrade right before it
  # copies the state. It prints names of rights, groups and privileges only.
  $Probe = Join-Path $W 'probe.ps1'
  [IO.File]::WriteAllText($Probe, @'
param($Where)
function Get-Name($id) {
  try { $n = $id.Translate([Security.Principal.NTAccount]).Value } catch { return '(an unknown account)' }
  if ($id.Translate([Security.Principal.SecurityIdentifier]) -eq $me.User) { return 'the user' }
  ($n -split '\\')[-1]
}
function Show-Rights($what, $dir) {
  $acl = Get-Acl -LiteralPath $dir
  $rules = @($acl.GetAccessRules($true, $true, [Security.Principal.SecurityIdentifier]))
  $full = @($rules | Where-Object { "$($_.AccessControlType)" -eq 'Allow' -and $_.FileSystemRights -eq 'FullControl' -and ($_.IdentityReference -eq $me.User -or $me.Groups -contains $_.IdentityReference) })
  "probe ($Where): $what is owned by $(Get-Name $acl.GetOwner([Security.Principal.SecurityIdentifier])); inheritance cut: $($acl.AreAccessRulesProtected); full control for the token through: $(if ($full.Count) { ($full | ForEach-Object { Get-Name $_.IdentityReference } | Sort-Object -Unique) -join ', ' } else { 'nobody' })"
  foreach ($r in $rules) { "probe ($Where):   $(Get-Name $r.IdentityReference): $($r.AccessControlType) $($r.FileSystemRights); inherited $($r.IsInherited); applies to $($r.InheritanceFlags) $($r.PropagationFlags)" }
}
$me = [Security.Principal.WindowsIdentity]::GetCurrent()
$admin = (New-Object Security.Principal.WindowsPrincipal $me).IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)
$priv = @(& "$env:SystemRoot\System32\whoami.exe" /priv /fo csv /nh | ConvertFrom-Csv -Header Name, What, State | ForEach-Object { "$($_.Name) $($_.State)" })
"probe ($Where): the Administrators group counts: $admin; privileges: $($priv -join ', ')"
foreach ($p in @(@('the scratch directory', 'SCRATCH', 'SCRATCH\from'), @('the place of the state root', 'PARENT', 'ROOT'))) {
  $name, $place, $from = $p
  Show-Rights $name $place
  Show-Rights "what is copied in $name" $from
  $want = @(Get-ChildItem -LiteralPath $from -Recurse -File -Force | Where-Object { $_.Name -ne 'aimem.sock' }).Count
  foreach ($c in 'DAT', 'DATS') {
    $to = Join-Path $place 'upgrade-check-probe'
    $out = & robocopy $from $to /E "/COPY:$c" /DCOPY:DAT /XF aimem.sock /R:1 /W:1 /NFL /NDL /NJH /NJS /NP
    $code = $LASTEXITCODE
    $n = @(Get-ChildItem -LiteralPath $to -Recurse -File -Force -ErrorAction SilentlyContinue).Count
    $err = @($out | Where-Object { $_ -match 'ERROR [0-9]+ .*$' } | ForEach-Object { $Matches[0] -replace ' \S:\\.*$', '' })
    "probe ($Where): $name, /COPY:$c exited $code and copied $n of $want files$(if ($err.Count) { '; ' + $err[0] })"
    if (Test-Path -LiteralPath $to) {
      if ($c -eq 'DATS') { Show-Rights "the copy with /COPY:DATS" $to }
      Remove-Item -LiteralPath $to -Recurse -Force
    }
  }
}
'@.Replace('SCRATCH', $scratch).Replace('PARENT', $StateParent).Replace("'ROOT'", "'$StateRoot'"))
  $r = Invoke-Exe $Limited @('-keep-admin', 'powershell', '-NoProfile', '-ExecutionPolicy', 'Bypass', '-File', $Probe, 'directly')
  $r.Out + $r.Err
  Export-Tree (Join-Path $W 'probe-export') $Tree
  $x = Join-Path $W "probe-export\aimem\$To"
  $line = '    $why = Copy-StateRoot $root $backup'
  $ps1 = [IO.File]::ReadAllText((Join-Path $x 'install.ps1'))
  if (($ps1 -split [regex]::Escape($line)).Count -ne 2) { Fail 'install.ps1 has no single place for the probe' }
  [IO.File]::WriteAllText((Join-Path $x 'install.ps1'), $ps1.Replace($line, "    & powershell -NoProfile -ExecutionPolicy Bypass -File '$Probe' 'inside the upgrade' | Out-Host`r`n$line"))
  $sums = foreach ($n in 'install.sh', 'install.ps1', 'aimem-opencode.ts', $Asset) { "$(Sha (Join-Path $x $n))  $n" }
  [IO.File]::WriteAllText((Join-Path $x 'SHA256SUMS'), (($sums -join "`n") + "`n"))
  $r = Invoke-Exe $Limited @('-keep-admin', $Bin, 'upgrade', '--release', $To) -Vars @{ AIMEM_BASE = (Join-Path $W 'probe-export') }
  $rc = $r.Code
  Set-Content (Join-Path $W 'rights.log') ($r.Out + $r.Err)
  $r.Out + $r.Err
  if ($rc -eq 0) { Fail 'the upgrade without a state copy exited 0' }
  $said = [IO.File]::ReadAllText((Join-Path $W 'rights.log')) -replace '\s+', ' '
  if ($said -notlike '*could not copy the state root to*nothing was changed*') { Fail 'the upgrade did not say that nothing was changed' }
  if ((Sha $Bin) -ne $SumsFrom[$Asset]) { Fail "the binary after the stopped upgrade is not $From's $Asset" }
  $after = @(Get-ChildItem -LiteralPath $StateParent -Directory -Force | ForEach-Object { $_.Name } | Sort-Object) -join ' '
  if ($after -ne $before) { Fail "the stopped upgrade left something beside the state root: $before, then $after" }
  Assert-Serving $From 'after the stopped upgrade'
  if ($said -notlike "*icacls . /grant *${Sid}:(OI)(CI)F*") { Fail 'the stopped upgrade did not print the icacls command' }
  Push-Location $StateParent
  try { & icacls . /grant "*${Sid}:(OI)(CI)F" | Out-Null } finally { Pop-Location }
  if ($LASTEXITCODE -ne 0) { Fail 'the printed icacls command failed' }

  "--- aimem upgrade --release $To, from the tree's export"
  $rc = Invoke-Logged (Join-Path $W 'upgrade.log') @('upgrade', '--release', $To) -Vars @{ AIMEM_BASE = (Join-Path $W 'export') }
  if ($rc -ne 0) { Fail "the upgrade to $To exited $rc" }
  if (-not (Select-String -LiteralPath (Join-Path $W 'upgrade.log') -SimpleMatch "upgraded aimem $From -> $To; service healthy at $To")) {
    Fail "the upgrade did not report a healthy service at $To"
  }
  if ((Sha $Bin) -ne (Sha $Tree)) { Fail "the installed binary is not the tree's build" }
  $m = Select-String -LiteralPath (Join-Path $W 'upgrade.log') -Pattern 'state backup: (.+)$'
  if (-not $m) { Fail 'the upgrade named no state backup' }
  $copy = @(Get-ChildItem -LiteralPath $m.Matches[0].Groups[1].Value.Trim() -Recurse -File -Force)
  if (-not @($copy | Where-Object { $_.Name -like '*.db' }).Count) { Fail 'the state backup holds no store' }
  "ok: the state backup holds $($copy.Count) files"
  if ((Sha $Plugin) -ne (Sha (Join-Path $root '.opencode\plugin\aimem.ts'))) { Fail "the OpenCode plugin is not the tree's" }
  if (-not (Select-String -LiteralPath (Join-Path $env:USERPROFILE '.claude\settings.json') -SimpleMatch 'aimem submit-claude')) {
    Fail 'the Claude Code hooks are gone after the upgrade'
  }
  Assert-Serving $To 'after upgrade'

  "--- the list of a session started after the upgrade"
  $names = Get-Tools
  "$To lists $($names.Count) tools in the checkout"
  $team = @($names | Where-Object { $_ -like 'team_*' })
  if (($team -join ' ') -ne 'team_context team_continue team_list team_setup') {
    Fail "the checkout that never joined lists other team tools than the four a join needs: $($team -join ' ')"
  }
  if (@($names | Where-Object { $_ -like 'task_reservation_*' }).Count -ne 0) { Fail 'the checkout that never joined lists reservation tools' }
  if ($names -notcontains 'update_task') { Fail 'the checkout that never joined does not list the task tools' }
  'ok: the checkout that never joined lists the standalone set'
} finally {
  if ($HubProc) { Stop-Process -Id $HubProc.Id -Force -ErrorAction SilentlyContinue }
}

"PASS: client upgrade $From -> $To (this tree), the rollback, and the list after it"
