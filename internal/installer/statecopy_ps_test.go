package installer

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

func windowsOnly(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "windows" {
		t.Skip("install.ps1 runs on Windows only; the Windows test job runs this")
	}
}

// runStateCopy runs body with install.ps1's upgrade functions, $env:SRC (a
// state root with files) and $env:DST (a path that does not exist).
func runStateCopy(t *testing.T, dir, body string) string {
	t.Helper()
	script := "$ErrorActionPreference = 'Stop'\nfunction Say($m) { Write-Host \"==> $m\" }\nfunction Start-Sleep { }\n" +
		extract(t, "install.ps1", "Invoke-Upgrade") + body
	file := filepath.Join(t.TempDir(), "copy.ps1")
	if err := os.WriteFile(file, []byte("\ufeff"+script), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("powershell", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-File", file)
	cmd.Dir = filepath.Dir(file)
	cmd.Env = append(os.Environ(), "SRC="+filepath.Join(dir, "root"), "DST="+filepath.Join(dir, "root.backup-x"))
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("powershell: %v\n%s", err, out)
	}
	return strings.ReplaceAll(string(out), "\r\n", "\n")
}

// contents is every path under dir with its content; "" for a missing dir.
func contents(t *testing.T, dir string) string {
	t.Helper()
	var b strings.Builder
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		b.WriteString(rel)
		if !d.IsDir() {
			c, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			b.WriteString("=" + string(c))
		}
		b.WriteString("\n")
		return nil
	})
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return b.String()
}

func stateRoot(t *testing.T, files ...string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "root", "an empty directory"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		p := filepath.Join(dir, "root", filepath.FromSlash(f))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("content of "+f), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

const copyOnce = "Write-Host \"RESULT[$(Copy-StateRoot $env:SRC $env:DST)]\"\n"

// The copies that are whole: each is reported with an empty reason and
// holds what the state root holds.
func TestPowerShellStateCopyThatIsWhole(t *testing.T) {
	windowsOnly(t)
	long := strings.Repeat(strings.Repeat("d", 60)+"/", 5) + "f.txt"
	for name, files := range map[string][]string{
		"files":        {"messages/messages.db", "hub.json"},
		"an empty one": nil,
		"odd names":    {"a [1].txt", "with space/ї-é.txt", "$(x)'`.txt"},
		"a long path":  {long},
	} {
		t.Run(name, func(t *testing.T) {
			dir := stateRoot(t, files...)
			if len(files) > 0 {
				if err := os.Chmod(filepath.Join(dir, "root", filepath.FromSlash(files[0])), 0o400); err != nil {
					t.Fatal(err)
				}
			}
			before := contents(t, filepath.Join(dir, "root"))
			if out := runStateCopy(t, dir, copyOnce); !strings.Contains(out, "RESULT[]") || strings.Contains(out, "copying again") {
				t.Fatalf("want a whole copy at the first try:\n%s", out)
			}
			if got := contents(t, filepath.Join(dir, "root.backup-x")); got != before {
				t.Errorf("the copy holds\n%s\nwant\n%s", got, before)
			}
			// t.TempDir cannot remove a read-only file.
			_ = filepath.WalkDir(dir, func(p string, _ os.DirEntry, _ error) error { return os.Chmod(p, 0o600) })
		})
	}
}

// The service socket is not copied, and its absence from the copy is no
// difference.
func TestPowerShellStateCopyLeavesTheSocketOut(t *testing.T) {
	windowsOnly(t)
	dir := stateRoot(t, "hub.json", "aimem.sock")
	if out := runStateCopy(t, dir, copyOnce); !strings.Contains(out, "RESULT[]") {
		t.Fatalf("want a whole copy:\n%s", out)
	}
	if exists(filepath.Join(dir, "root.backup-x", "aimem.sock")) || !exists(filepath.Join(dir, "root.backup-x", "hub.json")) {
		t.Error("want the state copied without the socket")
	}
}

// The copies that are not whole: after three tries the reason says what is
// wrong, nothing is left at the copy's path, and the state root is as it was.
func TestPowerShellStateCopyThatIsNotWhole(t *testing.T) {
	windowsOnly(t)
	// A stand-in robocopy: the real one, then the fault.
	const real = "function robocopy { & robocopy.exe @args; $c = $LASTEXITCODE; "
	for _, c := range []struct{ name, robocopy, want string }{
		{"nothing copied, no directory", "function robocopy { $global:LASTEXITCODE = 0 }", "RESULT["},
		{"nothing copied, exit 0", "function robocopy { $null = New-Item -ItemType Directory $env:DST; $global:LASTEXITCODE = 0 }", "robocopy exited with 0, and 7 file(s) are missing or differ: a1, a2, a3, a4, a5, ...]"},
		{"one file missing", real + "Remove-Item -Force (Join-Path $env:DST 'a3'); $global:LASTEXITCODE = $c }", "robocopy exited with 1, and 1 file(s) are missing or differ: a3]"},
		{"one file shorter", real + "[IO.File]::WriteAllText((Join-Path $env:DST 'messages\\messages.db'), 'x'); $global:LASTEXITCODE = $c }", "1 file(s) are missing or differ: messages\\messages.db]"},
		{"an empty file missing", real + "Remove-Item -Force (Join-Path $env:DST 'empty'); $global:LASTEXITCODE = $c }", "1 file(s) are missing or differ: empty]"},
		{"a database that is in neither listing", real + "[IO.File]::WriteAllText((Join-Path $env:DST 'gone.db'), ''); $global:LASTEXITCODE = $c }", "1 database file(s) changed during the copy: gone.db]"},
		{"exit 8 with every file there", real + "$global:LASTEXITCODE = 8 }", "RESULT[robocopy exited with 8]"},
		{"robocopy cannot be started", "function robocopy { throw 'no such program' }", "RESULT[no such program]"},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := stateRoot(t, "a1", "a2", "a3", "a4", "a5", "messages/messages.db")
			root := filepath.Join(dir, "root")
			if err := os.WriteFile(filepath.Join(root, "empty"), nil, 0o400); err != nil {
				t.Fatal(err)
			}
			before := contents(t, root)
			out := runStateCopy(t, dir, c.robocopy+"\n"+copyOnce)
			if !strings.Contains(out, c.want) || strings.Contains(out, "RESULT[]") {
				t.Errorf("want %q:\n%s", c.want, out)
			}
			if !strings.Contains(out, "(try 1 of 3;") || !strings.Contains(out, "(try 2 of 3;") || strings.Contains(out, "(try 3 of 3;") {
				t.Errorf("want three tries:\n%s", out)
			}
			if exists(filepath.Join(dir, "root.backup-x")) {
				t.Error("want no incomplete copy left")
			}
			if got := contents(t, root); got != before {
				t.Errorf("the state root changed:\n%s\nwant\n%s", got, before)
			}
			_ = os.Chmod(filepath.Join(root, "empty"), 0o600)
		})
	}
}

// A copy that is whole at the second or third try is taken; each try starts
// from an empty directory.
func TestPowerShellStateCopyTriesAgain(t *testing.T) {
	windowsOnly(t)
	for _, whole := range []string{"2", "3"} {
		t.Run(whole, func(t *testing.T) {
			dir := stateRoot(t, "hub.json", "messages/messages.db")
			out := runStateCopy(t, dir, `$global:n = 0
function robocopy {
  $global:n++
  if ($global:n -eq `+whole+`) { & robocopy.exe @args; return }
  $null = New-Item -ItemType Directory $env:DST
  [IO.File]::WriteAllText((Join-Path $env:DST 'torn'), 'x')
  $global:LASTEXITCODE = 1
}
`+copyOnce)
			if !strings.Contains(out, "RESULT[]") {
				t.Fatalf("want try %s taken:\n%s", whole, out)
			}
			if got, want := contents(t, filepath.Join(dir, "root.backup-x")), contents(t, filepath.Join(dir, "root")); got != want {
				t.Errorf("the copy holds\n%s\nwant\n%s", got, want)
			}
		})
	}
}

// Something that stands at the copy's path already is refused and left alone.
func TestPowerShellStateCopyLeavesWhatWasThere(t *testing.T) {
	windowsOnly(t)
	for _, kind := range []string{"directory", "file"} {
		t.Run(kind, func(t *testing.T) {
			dir := stateRoot(t, "hub.json")
			dst := filepath.Join(dir, "root.backup-x")
			p := dst
			if kind == "directory" {
				p = filepath.Join(dst, "someone's")
				if err := os.Mkdir(dst, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(p, []byte("kept"), 0o600); err != nil {
				t.Fatal(err)
			}
			before := contents(t, dst)
			if out := runStateCopy(t, dir, copyOnce); !strings.Contains(out, "exists already; it was left as it is]") {
				t.Errorf("want a refusal:\n%s", out)
			}
			if got := contents(t, dst); got != before {
				t.Errorf("what stood there changed:\n%s", got)
			}
		})
	}
}

// The spelling for long paths, and the hint on the root of a drive or a
// share, where the command would open everything there.
func TestPowerShellStateCopyPathsAndHint(t *testing.T) {
	windowsOnly(t)
	out := runStateCopy(t, stateRoot(t), `
foreach ($p in 'C:\a\b', '\\srv\share\b', '\\?\C:\a') { Write-Host "LONG[$(Get-LongPath $p)]" }
foreach ($p in 'X:\root', '\\srv\share\root', 'X:\a\root') { Write-Host "HINT[$(Get-RightsHint $p)]" }
`)
	for _, want := range []string{`LONG[\\?\C:\a\b]`, `LONG[\\?\UNC\srv\share\b]`, `LONG[\\?\C:\a]`,
		`HINT[A copy needs full control of X:\ for your account; the right to modify is not enough.]`,
		`HINT[A copy needs full control of \\srv\share for your account; the right to modify is not enough.]`,
		`HINT[A copy needs full control of X:\a for your account; the right to modify is not enough. If that is the cause, open PowerShell in that directory and run: icacls . /grant "*S-1-`} {
		if !strings.Contains(out, want) {
			t.Errorf("want %q:\n%s", want, out)
		}
	}
}

func powershell(t *testing.T, dir, command string) string {
	t.Helper()
	cmd := exec.Command("powershell", "-NoProfile", "-NonInteractive", "-Command", command)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s: %v\n%s", command, err, out)
	}
	return strings.TrimSpace(string(out))
}

// moveState gives the sandbox a state root at place\name, spelled as given.
func moveState(s *sandbox, spelled, state string) {
	s.state = state
	s.env = append(s.env, "AIMEM_STATE_DIR="+spelled, "STATE="+state)
}

// Where the user may modify the state root's directory but has no full
// control, the upgrade stops before it changes anything, says which command
// gives the right, and goes through once that command was run. It runs
// without administrator rights, as a user's own upgrade does.
func TestPowerShellUpgradeStopsWhereTheStateCannotBeCopied(t *testing.T) {
	windowsOnly(t)
	s := newSandbox(t, binary(t, "v0.0.1"), false)
	place := filepath.Join(s.dir, "p")
	if err := os.Mkdir(place, 0o700); err != nil {
		t.Fatal(err)
	}
	moveState(s, filepath.Join(place, "state"), filepath.Join(place, "state"))
	powershell(t, s.dir, "$u = [Security.Principal.WindowsIdentity]::GetCurrent().User.Value; icacls . /grant \"*${u}:(OI)(CI)F\"; exit $LASTEXITCODE")
	powershell(t, place, "$u = [Security.Principal.WindowsIdentity]::GetCurrent().User.Value; icacls . /inheritance:r /grant:r \"*${u}:(OI)(CI)M\" '*S-1-5-18:(OI)(CI)F'; exit $LASTEXITCODE")
	out := runPowerShellUpgradeWith(t, s, binary(t, "v0.0.2"), "20", 0, []string{"LIMITED=1"})
	if !strings.Contains(out, "THROWN: could not copy the state root to ") || !strings.Contains(out, "nothing was changed") {
		t.Fatalf("want the upgrade stopped:\n%s", out)
	}
	if got := s.version(t); got != "aimem v0.0.1" {
		t.Errorf("the installed binary is %q, want the old one", got)
	}
	if b := s.siblings(t, ".backup-"); len(b) != 0 {
		t.Errorf("want no backup left, found %v", b)
	}
	if b, err := os.ReadFile(filepath.Join(s.state, "marker")); err != nil || string(b) != "before\n" {
		t.Errorf("the state root's marker is %q, %v", b, err)
	}
	if !exists(filepath.Join(s.dir, "serve-2.out")) || exists(filepath.Join(s.dir, "serve-3.out")) {
		t.Error("want the old service started again, once")
	}
	m := regexp.MustCompile(`run: (icacls \. /grant "[^"]+")`).FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("want the command that gives the right:\n%s", out)
	}
	powershell(t, place, m[1]+"; exit $LASTEXITCODE")
	checkSuccess(t, s, runPowerShellUpgradeWith(t, s, binary(t, "v0.0.2"), "20", 0, []string{"LIMITED=1"}))
}

// A rollback whose copy is not whole puts nothing in place and starts no
// service: the backup and the state the failed release left both stay.
func TestPowerShellRollbackThatCannotCopyStartsNothing(t *testing.T) {
	windowsOnly(t)
	s := newSandbox(t, binary(t, "v0.0.1"), false)
	out := runPowerShellUpgradeWith(t, s, binary(t, "broken"), "15", 0, []string{"ROBOCOPY_LIES=2"})
	if !strings.Contains(out, "THROWN: the previous binary is back, but the state root could not be restored and the service is not started: robocopy exited with 0, and ") {
		t.Errorf("want the rollback to say that the state is not restored:\n%s", out)
	}
	if strings.Contains(out, "ROLLED BACK") {
		t.Errorf("want no success reported:\n%s", out)
	}
	if got := s.version(t); got != "aimem v0.0.1" {
		t.Errorf("the installed binary is %q, want the old one", got)
	}
	b := s.siblings(t, ".backup-")
	if len(b) != 1 || !exists(filepath.Join(b[0], "marker")) || exists(filepath.Join(b[0], "migrated-by-broken")) {
		t.Errorf("want the one backup as it was, found %v", b)
	}
	if !exists(filepath.Join(s.state, "marker")) || !exists(filepath.Join(s.state, "migrated-by-broken")) {
		t.Error("want the state that the failed release left still in its place")
	}
	if len(s.siblings(t, ".failed-"))+len(s.siblings(t, ".restored-")) != 0 {
		t.Error("want no other directory left beside the state root")
	}
	if exists(filepath.Join(s.dir, "serve-3.out")) {
		t.Error("want no service started on a state that was not restored")
	}
}

// Every spelling of the state root gets its backup beside it: brackets,
// which PowerShell reads as a pattern, forward slashes, and a last separator.
func TestPowerShellUpgradeBacksUpEverySpelling(t *testing.T) {
	windowsOnly(t)
	for name, c := range map[string]struct{ dir, spell string }{
		"brackets":       {"st[1]", ""},
		"slashes":        {"state", "slash"},
		"last separator": {"state", "last"},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSandbox(t, binary(t, "v0.0.1"), false)
			place := filepath.Join(s.dir, "p")
			state := filepath.Join(place, c.dir)
			spelled := state
			switch c.spell {
			case "slash":
				spelled = filepath.ToSlash(state)
			case "last":
				spelled += `\`
			}
			moveState(s, spelled, state)
			out := runPowerShellUpgrade(t, s, binary(t, "v0.0.2"), "20")
			if strings.Contains(out, "THROWN") || !strings.Contains(out, "service healthy at v0.0.2") {
				t.Fatalf("the upgrade failed:\n%s", out)
			}
			entries, err := os.ReadDir(place)
			if err != nil {
				t.Fatal(err)
			}
			n := 0
			for _, e := range entries {
				if strings.HasPrefix(e.Name(), c.dir+".backup-") && exists(filepath.Join(place, e.Name(), "marker")) {
					n++
				}
			}
			if n != 1 || len(entries) != 2 {
				t.Errorf("want the state root and one backup beside it, found %v\n%s", entries, out)
			}
		})
	}
}

// A rollback stopped before its last rename leaves a restored- copy: the
// next upgrade stops there, names both copies and changes nothing, whether
// the state root is absent or not. Going on would start on an empty state.
func TestPowerShellUpgradeAfterAStoppedRollback(t *testing.T) {
	windowsOnly(t)
	for _, root := range []string{"absent", "there"} {
		t.Run(root, func(t *testing.T) {
			s := newSandbox(t, binary(t, "v0.0.1"), false)
			out := runPowerShellUpgradeWith(t, s, binary(t, "v0.0.2"), "20", 0, []string{"STATE_GONE=" + root})
			const ts = "20000101T000000Z"
			for _, want := range []string{"THROWN: the rollback of an earlier upgrade did not finish: ", "Nothing was changed.",
				filepath.Base(s.state) + ".restored-" + ts + " is still there", "upgrade is in ", filepath.Base(s.state) + ".backup-" + ts + ". To go on, move "} {
				if !strings.Contains(out, want) {
					t.Errorf("want %q:\n%s", want, out)
				}
			}
			if got := s.version(t); got != "aimem v0.0.1" {
				t.Errorf("the installed binary is %q, want the old one", got)
			}
			if exists(s.state) != (root == "there") {
				t.Errorf("the state root was made or removed:\n%s", out)
			}
			if b := s.siblings(t, ".backup-"); len(b) != 1 || !exists(filepath.Join(b[0], "marker")) {
				t.Errorf("want the one backup as it was, found %v", b)
			}
			if r := s.siblings(t, ".restored-"); len(r) != 1 || !exists(filepath.Join(r[0], "marker")) {
				t.Errorf("want the restored copy as it was, found %v", r)
			}
			if exists(filepath.Join(s.dir, "serve-2.out")) {
				t.Error("want no service started")
			}
		})
	}
}

// A person who wants a clean start gets one: with only older copies beside
// a missing state root the upgrade goes on and says that it backs nothing
// up, and after a stopped rollback it does so once the restored- copy is
// moved away, as the stop says. The older copies stay as they are.
func TestPowerShellUpgradeOnARemovedStateRoot(t *testing.T) {
	windowsOnly(t)
	for _, how := range []string{"removed", "moved"} {
		t.Run(how, func(t *testing.T) {
			s := newSandbox(t, binary(t, "v0.0.1"), false)
			out := runPowerShellUpgradeWith(t, s, binary(t, "v0.0.2"), "20", 0, []string{"STATE_GONE=" + how})
			last := out
			if how == "moved" {
				first, again, ok := strings.Cut(out, "AGAIN")
				if !ok || !strings.Contains(first, "THROWN: the rollback of an earlier upgrade did not finish") {
					t.Fatalf("want the first run stopped:\n%s", out)
				}
				last = again
			}
			if strings.Contains(last, "THROWN") || !strings.Contains(last, "service healthy at v0.0.2") || !strings.Contains(last, "so no backup is made") {
				t.Errorf("want the upgrade to go on and say that there is no backup:\n%s", out)
			}
			if got := s.version(t); got != "aimem v0.0.2" {
				t.Errorf("the installed binary is %q, want the new one", got)
			}
			if !exists(s.state) || exists(filepath.Join(s.state, "marker")) {
				t.Error("want a new state root without the earlier state")
			}
			for _, kind := range []string{".backup-", ".failed-"} {
				if c := s.siblings(t, kind); len(c) != 1 || !exists(filepath.Join(c[0], "marker")) {
					t.Errorf("want the older copy %s kept, found %v", kind, c)
				}
			}
		})
	}
}

// A file of the state root that another program holds open at the rollback:
// the state root is not moved at all, both states stay whole, no service
// starts, and the copy command of the message restores the state.
func TestPowerShellRollbackWithAFileInUse(t *testing.T) {
	windowsOnly(t)
	s := newSandbox(t, binary(t, "v0.0.1"), false)
	out := runPowerShellUpgradeWith(t, s, binary(t, "broken"), "15", 0, []string{"HOLD=1"})
	for _, want := range []string{"THROWN: the previous binary is back, but the state root could not be restored and the service is not started: ",
		" could not be renamed (", "A program may have a file in it open", " SYNC NOTICE"} {
		if !strings.Contains(out, want) {
			t.Errorf("want %q:\n%s", want, out)
		}
	}
	if got := s.version(t); got != "aimem v0.0.1" {
		t.Errorf("the installed binary is %q, want the old one", got)
	}
	for _, f := range []string{"marker", "migrated-by-broken"} {
		if !exists(filepath.Join(s.state, f)) {
			t.Errorf("the state root lost %s", f)
		}
	}
	if n := len(s.siblings(t, ".failed-")) + len(s.siblings(t, ".restored-")); n != 0 {
		t.Errorf("want nothing but the backup beside the state root, found %d more", n)
	}
	if exists(filepath.Join(s.dir, "serve-3.out")) {
		t.Error("want no service started")
	}
	b := s.siblings(t, ".backup-")
	m := regexp.MustCompile(`robocopy "BACKUP" "ROOT"[^;]*`).FindString(out)
	if len(b) != 1 || m == "" {
		t.Fatalf("want one backup and the copy command, found %v and %q:\n%s", b, m, out)
	}
	if err := os.Rename(s.state, s.state+"-aside"); err != nil {
		t.Fatal(err)
	}
	powershell(t, s.dir, strings.NewReplacer("BACKUP", b[0], "ROOT", s.state).Replace(m)+"; if ($LASTEXITCODE -ge 8) { exit 1 }; exit 0")
	if got, want := contents(t, s.state), contents(t, b[0]); got != want || !strings.Contains(got, "marker=before") {
		t.Errorf("the command restored\n%s\nwant\n%s", got, want)
	}
}

// The serve stop returns only when no serve process of this installation is
// left, and throws when one stays. Another installation's is not touched.
func TestPowerShellServeStopWaitsUntilItIsGone(t *testing.T) {
	windowsOnly(t)
	dir := t.TempDir()
	script := "$ErrorActionPreference = 'Stop'\n" + extract(t, "install.ps1", "Get-ComparablePath") + extract(t, "install.ps1", "Select-ServeProcess") + extract(t, "install.ps1", "Select-SyncProcess") + `
$exe = Join-Path $env:BOX 'bin\aimem.exe'
$other = Join-Path $env:BOX 'other\aimem.exe'
$p = foreach ($f in $exe, $other) {
  $null = New-Item -ItemType Directory (Split-Path -Parent $f)
  Copy-Item -LiteralPath $env:STUCK $f
  $si = New-Object Diagnostics.ProcessStartInfo $f, '"serve"'
  $si.UseShellExecute = $false
  $si.CreateNoWindow = $true
  [Diagnostics.Process]::Start($si)
}
try {
  function Stop-Process { }
  try { Stop-AimemServe $exe 1; 'RETURNED' } catch { "THROWN: $($_.Exception.Message)" }
  Remove-Item Function:Stop-Process
  Stop-AimemServe $exe 30
  "GONE=$($p[0].HasExited) OTHER=$(-not $p[1].HasExited)"
} finally { foreach ($q in $p) { if (-not $q.HasExited) { $q.Kill() }; $q.WaitForExit() } }
`
	file := filepath.Join(dir, "stop.ps1")
	if err := os.WriteFile(file, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("powershell", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-File", file)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "BOX="+dir, "STUCK="+binary(t, "stuck"))
	b, err := cmd.CombinedOutput()
	if out := string(b); err != nil || strings.Contains(out, "RETURNED") || !strings.Contains(out, "still runs 1s after it was told to end") ||
		!strings.Contains(out, "GONE=True OTHER=True") {
		t.Errorf("%v\n%s", err, out)
	}
}

// The rule for a file that changes while the state root is copied: the
// class of the file, by the ending of its name, crossed with what happened
// between the listings before and after the copy. The change is made in
// every try, after robocopy has passed the file.
func TestPowerShellStateCopyWhileFilesChange(t *testing.T) {
	windowsOnly(t)
	const (
		pass  = ""
		store = " database file(s) changed during the copy: "
		lost  = " file(s) are missing or differ: "
	)
	// FILE is the file and $global:n the number of the try; the "gone" files
	// are there for the three tries to remove one each.
	const (
		still    = ""
		dropped  = "Remove-Item -Force -LiteralPath (Join-Path $env:DST 'FILE')"
		grew     = "[IO.File]::AppendAllText((Join-Path $env:SRC 'FILE'), 'x')"
		shrank   = "[IO.File]::WriteAllText((Join-Path $env:SRC 'FILE'), 'y' * (9 - $global:n))"
		touched  = "[IO.File]::SetLastWriteTimeUtc((Join-Path $env:SRC 'FILE'), [datetime]::UtcNow.AddHours($global:n))"
		appeared = "[IO.File]::WriteAllText((Join-Path $env:SRC \"new$global:n-FILE\"), 'x')"
		left     = "Remove-Item -Force -LiteralPath (Join-Path $env:SRC \"gone$global:n-FILE\")"
	)
	for _, c := range []struct{ name, file, act, want string }{
		{"database unchanged", "a.db", still, pass},
		{"database unchanged, not in the copy", "a.db", dropped, lost + "a.db"},
		{"database changed in size", "a.db", grew, store + "a.db"},
		{"database changed in time only", "a.db", touched, store + "a.db"},
		{"database changed in size only", "a.db", "$w = [IO.File]::GetLastWriteTimeUtc((Join-Path $env:SRC 'FILE')); " + grew + "; [IO.File]::SetLastWriteTimeUtc((Join-Path $env:SRC 'FILE'), $w)", store + "a.db"},
		{"database appeared", "a.db", appeared, store + "new3-a.db"},
		{"database disappeared", "a.db", left, store + "gone3-a.db"},
		{"database with its ending in capitals", "A.DB", grew, store + "A.DB"},
		{"wal unchanged", "a.db-wal", still, pass},
		{"wal unchanged, not in the copy", "a.db-wal", dropped, lost + "a.db-wal"},
		{"wal changed", "a.db-wal", grew, store + "a.db-wal"},
		{"wal appeared", "a.db-wal", appeared, store + "new3-a.db-wal"},
		{"wal disappeared", "a.db-wal", left, store + "gone3-a.db-wal"},
		{"wal emptied", "a.db-wal", "[IO.File]::WriteAllText((Join-Path $env:SRC \"gone$global:n-FILE\"), '')", store + "gone3-a.db-wal"},
		{"empty wal appeared", "a.db-wal", strings.Replace(appeared, "'x'", "''", 1), pass},
		{"rollback journal changed", "a.db-journal", grew, store + "a.db-journal"},
		{"shm unchanged", "a.db-shm", still, pass},
		{"shm unchanged, not in the copy", "a.db-shm", dropped, pass},
		{"shm changed", "a.db-shm", grew, pass},
		{"shm appeared", "a.db-shm", appeared, pass},
		{"shm disappeared", "a.db-shm", left, pass},
		{"other unchanged", "adapter.log", still, pass},
		{"other unchanged, not in the copy", "adapter.log", dropped, lost + "adapter.log"},
		{"other grew", "adapter.log", grew, pass},
		{"other shrank", "waiter.json", shrank, pass},
		{"other changed in time only", "waiter.json", touched, pass},
		{"other changed, not in the copy", "adapter.log", grew + "; " + dropped, lost + "adapter.log"},
		{"other appeared", "pending.jsonl", appeared, pass},
		{"other disappeared", "waiter.json", left, pass},
		{"database under another name", "store.sqlite", grew, pass},
	} {
		t.Run(c.name, func(t *testing.T) {
			files := []string{c.file, "still.txt"}
			if strings.Contains(c.act, "gone$") {
				files = append(files, "gone1-"+c.file, "gone2-"+c.file, "gone3-"+c.file)
			}
			dir := stateRoot(t, files...)
			out := runStateCopy(t, dir, "$global:n = 0\nfunction robocopy { & robocopy.exe @args; $c = $LASTEXITCODE; $global:n++; "+
				strings.ReplaceAll(c.act, "FILE", c.file)+"; $global:LASTEXITCODE = $c }\n"+copyOnce)
			if c.want == pass {
				if !strings.Contains(out, "RESULT[]") || strings.Contains(out, "copying again") || !exists(filepath.Join(dir, "root.backup-x", "still.txt")) {
					t.Errorf("want the copy taken at the first try:\n%s", out)
				}
				return
			}
			if !strings.Contains(out, c.want+"]") || !strings.Contains(out, "(try 2 of 3;") {
				t.Errorf("want a stop after three tries with %q:\n%s", c.want, out)
			}
			if exists(filepath.Join(dir, "root.backup-x")) {
				t.Error("want no copy left")
			}
		})
	}
}

// A database that changed during the first try is copied again and taken.
// An empty copy is refused also while a log changes.
func TestPowerShellStateCopyRetriesAndStaysHonest(t *testing.T) {
	windowsOnly(t)
	dir := stateRoot(t, "a.db", "adapter.log")
	out := runStateCopy(t, dir, "$global:n = 0\nfunction robocopy { & robocopy.exe @args; $c = $LASTEXITCODE; if ($global:n++ -eq 0) { [IO.File]::AppendAllText((Join-Path $env:SRC 'a.db'), 'x') }; $global:LASTEXITCODE = $c }\n"+copyOnce)
	if !strings.Contains(out, "RESULT[]") || !strings.Contains(out, "(try 1 of 3;") || strings.Contains(out, "(try 2 of 3;") {
		t.Errorf("want the second try taken:\n%s", out)
	}
	if got, want := contents(t, filepath.Join(dir, "root.backup-x")), contents(t, filepath.Join(dir, "root")); got != want {
		t.Errorf("the copy holds\n%s\nwant\n%s", got, want)
	}
	dir = stateRoot(t, "a.db", "adapter.log", "hub.json")
	out = runStateCopy(t, dir, "function robocopy { $null = New-Item -ItemType Directory $env:DST; [IO.File]::AppendAllText((Join-Path $env:SRC 'adapter.log'), 'x'); $global:LASTEXITCODE = 0 }\n"+copyOnce)
	if !strings.Contains(out, "3 file(s) are missing or differ: a.db, adapter.log, hub.json]") {
		t.Errorf("want the empty copy refused:\n%s", out)
	}
}

// A database that a program writes during every copy stops the upgrade
// before anything changes. The message names the database, not the log that
// changed too, and asks to end the program; it does not blame the rights.
func TestPowerShellUpgradeStopsWhileADatabaseIsWritten(t *testing.T) {
	windowsOnly(t)
	s := newSandbox(t, binary(t, "v0.0.1"), false)
	if err := os.MkdirAll(s.state, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"written.db", "adapter.log"} {
		if err := os.WriteFile(filepath.Join(s.state, f), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	out := runPowerShellUpgradeWith(t, s, binary(t, "v0.0.2"), "20", 0, []string{"STORE_WRITTEN=1"})
	if !strings.Contains(out, "nothing was changed: robocopy exited with 1, and 1 database file(s) changed during the copy: written.db. A program is writing a database") ||
		!strings.Contains(out, "End it, then upgrade again.") || strings.Contains(out, "full control") {
		t.Errorf("want the upgrade stopped with the database named:\n%s", out)
	}
	if got := s.version(t); got != "aimem v0.0.1" {
		t.Errorf("the installed binary is %q, want the old one", got)
	}
	if b := s.siblings(t, ".backup-"); len(b) != 0 {
		t.Errorf("want no backup left, found %v", b)
	}
	if !exists(filepath.Join(s.dir, "serve-2.out")) || exists(filepath.Join(s.dir, "serve-3.out")) {
		t.Error("want the old service started again, once")
	}
}

// A file named like a member of the listing's type hides nothing: an empty
// copy is refused, and a whole one is taken.
func TestPowerShellStateCopyWithAFileNamedLikeAMember(t *testing.T) {
	windowsOnly(t)
	for _, name := range []string{"Keys", "keys", "Values", "Count", "Item", "psbase", "get_Keys", "GetEnumerator", "Size", "Time"} {
		t.Run(name, func(t *testing.T) {
			dir := stateRoot(t, name, "b.txt")
			out := runStateCopy(t, dir, "function robocopy { $null = New-Item -ItemType Directory $env:DST; $global:LASTEXITCODE = 0 }\n"+copyOnce)
			if !strings.Contains(out, "2 file(s) are missing or differ: b.txt, "+name+"]") {
				t.Errorf("want the empty copy refused:\n%s", out)
			}
			dir = stateRoot(t, name, "b.txt")
			if out := runStateCopy(t, dir, copyOnce); !strings.Contains(out, "RESULT[]") || strings.Contains(out, "copying again") {
				t.Errorf("want the whole copy taken:\n%s", out)
			}
		})
	}
}

// Beside a file named Keys, a database that only one of the three listings
// holds is still seen.
func TestPowerShellStateCopySeesADatabaseBesideAFileNamedKeys(t *testing.T) {
	windowsOnly(t)
	for name, act := range map[string]string{
		"disappeared":      "Remove-Item -Force -LiteralPath (Join-Path $env:SRC \"$global:n.db\"); Remove-Item -Force -LiteralPath (Join-Path $env:DST \"$global:n.db\")",
		"appeared":         "[IO.File]::WriteAllText((Join-Path $env:SRC \"new$global:n.db\"), 'x')",
		"only in the copy": "[IO.File]::WriteAllText((Join-Path $env:DST 'extra.db'), 'x')",
	} {
		t.Run(name, func(t *testing.T) {
			dir := stateRoot(t, "Keys", "1.db", "2.db", "3.db")
			out := runStateCopy(t, dir, "$global:n = 0\nfunction robocopy { & robocopy.exe @args; $c = $LASTEXITCODE; $global:n++; "+act+"; $global:LASTEXITCODE = $c }\n"+copyOnce)
			if !strings.Contains(out, "1 database file(s) changed during the copy: ") || !strings.Contains(out, "(try 2 of 3;") {
				t.Errorf("want a stop after three tries:\n%s", out)
			}
		})
	}
}

// Where the rollback renamed the state root away and cannot rename the
// checked copy into its place, that copy stays: the next upgrade would take
// no state root, or the one a hook made in between, as it is, and with the
// copy there it stops.
func TestPowerShellRollbackWhoseLastRenameFails(t *testing.T) {
	windowsOnly(t)
	for _, how := range []string{"1", "hook"} {
		t.Run(how, func(t *testing.T) {
			s := newSandbox(t, binary(t, "v0.0.1"), false)
			out := runPowerShellUpgradeWith(t, s, binary(t, "broken"), "15", 0, []string{"SECOND_RENAME_FAILS=" + how})
			kept := s.siblings(t, ".restored-")
			failed := s.siblings(t, ".failed-")
			if exists(filepath.Join(s.state, "marker")) || len(kept) != 1 || len(failed) != 1 {
				t.Fatalf("want the state root renamed away and the copy kept, found %v and %v:\n%s", kept, failed, out)
			}
			if n := strings.Count(out, "RENAME, UP TO 10 TRIES"); n != 2 {
				t.Errorf("want both renames given 10 tries, found %d:\n%s", n, out)
			}
			for _, want := range []string{"THROWN: the previous binary is back, but the state root could not be restored and the service is not started: ",
				"the checked copy stays at " + kept[0], "is whole in " + failed[0]} {
				if !strings.Contains(out, want) {
					t.Errorf("want %q:\n%s", want, out)
				}
			}
			if got, want := contents(t, kept[0]), contents(t, s.siblings(t, ".backup-")[0]); got != want {
				t.Errorf("the kept copy holds\n%s\nwant\n%s", got, want)
			}
			if exists(filepath.Join(s.dir, "serve-3.out")) {
				t.Error("want no service started")
			}
			out = runPowerShellUpgrade(t, s, binary(t, "v0.0.2"), "20")
			if !strings.Contains(out, "THROWN: the rollback of an earlier upgrade did not finish: "+kept[0]) {
				t.Errorf("want the next upgrade stopped:\n%s", out)
			}
		})
	}
}

// A rename that fails while a program holds a file open is tried again, a
// second apart, up to the number of tries given, and then given up with
// nothing moved. The wait is a stand-in that closes the file, so no try
// depends on the machine's speed.
func TestPowerShellStateRootRenameIsTriedAgain(t *testing.T) {
	windowsOnly(t)
	for name, c := range map[string]struct {
		tries, closedAtWait, waits string
		moved                      bool
	}{
		"free at the second try": {"10", "1", "1", true},
		"free at the last try":   {"10", "9", "9", true},
		"free one try too late":  {"10", "10", "9", false},
		"one try":                {"1", "1", "0", false},
	} {
		t.Run(name, func(t *testing.T) {
			dir := stateRoot(t, "hub.json", "messages/messages.db")
			root, moved := filepath.Join(dir, "root"), filepath.Join(dir, "root.backup-x")
			before := contents(t, root)
			out := runStateCopy(t, dir, `$global:waits = 0
$global:held = [IO.File]::Open((Join-Path $env:SRC 'messages\messages.db'), 'Open', 'Read', 'ReadWrite')
function Start-Sleep($Seconds) {
  if ($Seconds -ne 1) { throw "a wait of $Seconds seconds" }
  $global:waits++
  if ($global:waits -eq `+c.closedAtWait+`) { $global:held.Dispose() }
}
$why = Move-StateRoot $env:SRC $env:DST `+c.tries+`
$global:held.Dispose()
Write-Host "WAITS[$global:waits] RESULT[$why]"
`)
			if !strings.Contains(out, "WAITS["+c.waits+"]") {
				t.Errorf("want %s waits:\n%s", c.waits, out)
			}
			at, gone := root, moved
			if c.moved {
				at, gone = moved, root
			}
			if c.moved != strings.Contains(out, "RESULT[]") || c.moved == strings.Contains(out, " could not be renamed (") {
				t.Errorf("want moved=%v:\n%s", c.moved, out)
			}
			if got := contents(t, at); got != before || exists(gone) {
				t.Errorf("want the state root whole at %s and nothing at %s, found\n%s", at, gone, got)
			}
		})
	}
}

// The look for a copy that a stopped rollback left: a directory that
// cannot be listed stops the upgrade, a missing one holds no copy, and an
// entry that cannot be opened hides nothing, since only names are read. A
// state root that is a drive or a share itself has none, and stops it too.
func TestPowerShellLookForAnUnfinishedRollback(t *testing.T) {
	windowsOnly(t)
	const deny = "$me = '*' + [Security.Principal.WindowsIdentity]::GetCurrent().User.Value\n"
	const look = "try { \"FOUND[$(Get-UnfinishedRollback $root)]\" } catch { \"THROWN: $($_.Exception.Message)\" }\n"
	for name, c := range map[string]struct{ body, want string }{
		"a copy": {"$root = $env:SRC\n" + look, `root.restored-20000101T000000Z]`},
		"not listed": {deny + "$root = $env:SRC; $dir = Split-Path -Parent $root\n& icacls.exe $dir /deny \"${me}:(RD)\" | Out-Null\n" + look +
			"& icacls.exe $dir /remove:d $me | Out-Null\n", "THROWN: could not list the directory '"},
		"an entry not opened": {deny + "$root = $env:SRC; $copy = \"$root.restored-20000101T000000Z\"\n& icacls.exe $copy /deny \"${me}:(F)\" | Out-Null\n" + look +
			"& icacls.exe $copy /remove:d $me | Out-Null\n", `root.restored-20000101T000000Z]`},
		"no directory":            {"$root = Join-Path $env:SRC 'none\\none\\aimem'\n" + look, "FOUND[]"},
		"a file as its directory": {"$root = Join-Path $env:SRC 'hub.json\\aimem'\n" + look, "THROWN: could not list the directory '"},
		"a drive":                 {"$root = 'X:\\'\n" + look, `THROWN: the state root X:\ is a drive or a share itself: `},
		"a share":                 {"$root = '\\\\server\\share'\n" + look, `THROWN: the state root \\server\share is a drive or a share itself: `},
	} {
		t.Run(name, func(t *testing.T) {
			dir := stateRoot(t, "hub.json")
			if err := os.Mkdir(filepath.Join(dir, "root.restored-20000101T000000Z"), 0o700); err != nil {
				t.Fatal(err)
			}
			if out := runStateCopy(t, dir, c.body); !strings.Contains(out, c.want) {
				t.Errorf("want %q:\n%s", c.want, out)
			}
		})
	}
}

// The same in a whole upgrade: it stops before it changes anything where
// the state root's directory cannot be listed, and is a clean start where
// that directory does not exist.
func TestPowerShellUpgradeWhoseParentIsNotListed(t *testing.T) {
	windowsOnly(t)
	for _, parent := range []string{"unlisted", "absent"} {
		t.Run(parent, func(t *testing.T) {
			s := newSandbox(t, binary(t, "v0.0.1"), false)
			state := filepath.Join(s.dir, "place", "aimem")
			moveState(s, state, state)
			env := []string{"PARENT=" + parent}
			if parent == "unlisted" {
				env = append(env, "STATE_GONE=there")
			}
			out := runPowerShellUpgradeWith(t, s, binary(t, "v0.0.2"), "20", 0, env)
			if parent == "absent" {
				if strings.Contains(out, "THROWN") || !strings.Contains(out, "service healthy at v0.0.2") || !strings.Contains(out, "so no backup is made") {
					t.Errorf("want a clean start:\n%s", out)
				}
				return
			}
			if !strings.Contains(out, "THROWN: could not list the directory '"+filepath.Dir(state)+"'") || !strings.Contains(out, "Nothing was changed.") {
				t.Errorf("want the upgrade stopped, and the directory named:\n%s", out)
			}
			if got := s.version(t); got != "aimem v0.0.1" {
				t.Errorf("the installed binary is %q, want the old one", got)
			}
			if b, r := s.siblings(t, ".backup-"), s.siblings(t, ".restored-"); len(b) != 1 || len(r) != 1 || !exists(filepath.Join(state, "marker")) {
				t.Errorf("want the state root and its two copies as they were, found %v and %v", b, r)
			}
			if exists(filepath.Join(s.dir, "serve-2.out")) {
				t.Error("want no service started")
			}
		})
	}
}
