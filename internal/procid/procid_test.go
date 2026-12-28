package procid

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

// live skips a test that reads real processes on a platform without a
// lookup, where every look answers Unknown (procid_other.go and its test).
func live(t *testing.T) {
	t.Helper()
	switch runtime.GOOS {
	case "linux", "darwin", "windows":
	default:
		t.Skip("no process lookup on " + runtime.GOOS)
	}
}

func TestLookupSelf(t *testing.T) {
	live(t)
	p, st := Lookup(int64(os.Getpid()))
	if st != Alive || p.Start == "" || p.Exe == "" {
		t.Fatalf("this process reads as %v %+v", st, p)
	}
	if got := Check(p); got != Alive {
		t.Fatalf("Check of this process: %v", got)
	}
	again, _ := Lookup(int64(os.Getpid()))
	if again.Start != p.Start {
		t.Fatalf("the start time changed between two looks: %q, %q", p.Start, again.Start)
	}
	other := p
	other.Start += "1"
	if got := Check(other); got != Gone {
		t.Fatalf("an id with another start time reads as %v, want gone", got)
	}
}

func TestLookupExited(t *testing.T) {
	live(t)
	c := exec.Command(os.Args[0], "-test.run=^TestHelper$")
	c.Env = append(os.Environ(), "AIMEM_PROCID_HELPER=exit")
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	pid := int64(c.Process.Pid)
	p, st := Lookup(pid)
	if err := c.Wait(); err != nil {
		t.Fatal(err)
	}
	if _, got := Lookup(pid); got != Gone {
		t.Fatalf("an exited and reaped process reads as %v", got)
	}
	if st == Alive {
		if got := Check(p); got != Gone {
			t.Fatalf("Check of the exited process: %v", got)
		}
	}
}

func TestCheckWithoutRecord(t *testing.T) {
	for _, p := range []Process{{}, {PID: int64(os.Getpid())}, {PID: -1, Start: "x"}} {
		if got := Check(p); got != Unknown {
			t.Fatalf("Check(%+v) = %v, want unknown", p, got)
		}
	}
}

// TestClientThroughAShell runs a helper through a shell, as a client runs
// a hook's command; the helper's walk finds this test process.
func TestClientThroughAShell(t *testing.T) {
	live(t)
	dir := t.TempDir()
	out := filepath.Join(dir, "client")
	var c *exec.Cmd
	self := os.Args[0]
	if runtime.GOOS == "windows" {
		c = exec.Command("cmd.exe", "/c", self+" -test.run=^TestHelper$ & ver >nul")
	} else {
		// The command after the helper keeps the shell from exec'ing it.
		c = exec.Command("/bin/sh", "-c", `"$0" -test.run='^TestHelper$'; true`, self)
	}
	c.Env = append(os.Environ(), "AIMEM_PROCID_HELPER=client", "AIMEM_PROCID_OUT="+out)
	if b, err := c.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, b)
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := strings.TrimSpace(string(b)), strconv.Itoa(os.Getpid()); got != want {
		t.Fatalf("the walk found %s, want this test process %s", got, want)
	}
}

// TestHelper is the child of the tests above; a plain run does nothing.
func TestHelper(t *testing.T) {
	switch os.Getenv("AIMEM_PROCID_HELPER") {
	case "exit":
		os.Exit(0)
	case "client":
		// This test binary stands in for the client's program.
		clients[base(os.Args[0])] = true
		p, ok := Client()
		s := "none"
		if ok {
			s = fmt.Sprint(p.PID)
		}
		os.WriteFile(os.Getenv("AIMEM_PROCID_OUT"), []byte(s), 0o600)
		os.Exit(0)
	}
}

func TestClientFrom(t *testing.T) {
	tree := map[int64]info{
		10: {Process: Process{PID: 10, Start: "a", Exe: "claude"}, ppid: 1},
		11: {Process: Process{PID: 11, Start: "b", Exe: "bash"}, ppid: 10},
		12: {Process: Process{PID: 12, Start: "c", Exe: "sh.exe"}, ppid: 11},
		20: {Process: Process{PID: 20, Start: "d", Exe: "Claude.EXE"}, ppid: 1},
		21: {Process: Process{PID: 21, Start: "e", Exe: "timeout"}, ppid: 20},
		22: {Process: Process{PID: 22, Start: "f", Exe: "sh"}, ppid: 21},
		30: {Process: Process{PID: 30, Start: "g", Exe: "sh"}, ppid: 99},
	}
	for i := int64(40); i < 50; i++ {
		tree[i] = info{Process: Process{PID: i, Exe: "sh"}, ppid: i + 1}
	}
	look := func(pid int64) (info, State) {
		i, ok := tree[pid]
		if !ok {
			return info{}, Gone
		}
		return i, Alive
	}
	cases := []struct {
		from int64
		want int64
	}{
		{12, 10}, // two shells, then the client
		{10, 10}, // the parent is the client itself
		{20, 20}, // a client named in another case, with .exe
		{22, 0},  // a wrapper between the shell and the client: not recorded
		{30, 0},  // the shell's parent is gone
		{40, 0},  // more shells than the walk follows
	}
	for _, c := range cases {
		p, ok := clientFrom(c.from, look)
		if (c.want == 0) == ok || (ok && p.PID != c.want) {
			t.Errorf("from %d: got %+v %v, want %d", c.from, p, ok, c.want)
		}
	}
}

func TestParseStat(t *testing.T) {
	boot := func() (string, bool) { return "B", true }
	line := "42 (a (b) c) S 7 42 42 0 -1 4194560 100 0 0 0 1 2 0 0 20 0 1 0 98765 1000 10"
	i, st := parseStat(42, line, boot)
	if st != Alive || i.Exe != "a (b) c" || i.ppid != 7 || i.Start != "B:98765" {
		t.Fatalf("got %+v %v", i, st)
	}
	if _, st := parseStat(42, strings.Replace(line, ") S ", ") Z ", 1), boot); st != Gone {
		t.Fatalf("a zombie reads as %v", st)
	}
	if _, st := parseStat(42, "42 (x) S 7", boot); st != Unknown {
		t.Fatalf("a short line reads as %v", st)
	}
	if _, st := parseStat(42, line, func() (string, bool) { return "", false }); st != Unknown {
		t.Fatalf("no boot id reads as %v", st)
	}
}

func TestHostFrom(t *testing.T) {
	tree := map[int64]info{
		10: {Process: Process{PID: 10, Start: "a", Exe: "/usr/lib/node_modules/codex/codex"}, ppid: 1},
		11: {Process: Process{PID: 11, Start: "b", Exe: "bash"}, ppid: 10},
		20: {Process: Process{PID: 20, Start: "c", Exe: "timeout"}, ppid: 1},
		21: {Process: Process{PID: 21, Start: "d", Exe: "sh"}, ppid: 20},
		30: {Process: Process{PID: 30, Start: "e", Exe: "sh"}, ppid: 99},
	}
	look := func(pid int64) (info, State) {
		i, ok := tree[pid]
		if !ok {
			return info{}, Gone
		}
		return i, Alive
	}
	for _, c := range []struct {
		from int64
		want string
		ok   bool
	}{{11, "codex", true}, {10, "codex", true}, {21, "timeout", true}, {30, "", false}} {
		p, ok := hostFrom(c.from, look)
		if ok != c.ok || base(p.Exe) != c.want {
			t.Errorf("from %d: %q %v, want %q %v", c.from, base(p.Exe), ok, c.want, c.ok)
		}
	}
}

// TestHostFromWindowsChains: Codex on Windows runs a hook as powershell.exe,
// a child of codex.exe (codex-cli 0.171.0 and the desktop app's bundled
// 0.178.0-alpha.5, both codex.exe). Each chain is a recorded process tree,
// nearest first.
func TestHostFromWindowsChains(t *testing.T) {
	const codexCLI = `C:\Users\u\AppData\Local\Programs\OpenAI\Codex\bin\codex.exe`
	const ps = `C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe`
	for _, c := range []struct {
		name  string
		chain []string // the hook's parent first; a "-" is an ancestor that cannot be read
		want  string
		ok    bool
	}{
		{"powershell under codex", []string{ps, codexCLI}, "codex", true},
		{"cased spellings", []string{`C:\WINDOWS\System32\WindowsPowerShell\v1.0\PowerShell.EXE`, `C:\X\CODEX.EXE`}, "codex", true},
		{"pwsh under codex", []string{`C:\Program Files\PowerShell\7\pwsh.exe`, codexCLI}, "codex", true},
		{"cmd under codex", []string{"cmd.exe", codexCLI}, "codex", true},
		{"a mixed chain", []string{ps, "cmd.exe", "pwsh.exe", codexCLI}, "codex", true},
		{"codex started from a person's powershell", []string{ps, codexCLI, ps, "WindowsTerminal.exe"}, "codex", true},
		{"a powershell a person started", []string{ps, "WindowsTerminal.exe"}, "windowsterminal", true},
		{"a powershell started from explorer", []string{ps, "explorer.exe"}, "explorer", true},
		{"powershell under Claude Code", []string{ps, "claude.exe"}, "claude", true},
		{"powershell under OpenCode", []string{ps, "opencode.exe"}, "opencode", true},
		{"powershell_ise is not a shell", []string{"powershell_ise.exe", codexCLI}, "powershell_ise", true},
		{"eight shells, then codex", []string{ps, ps, ps, ps, "pwsh.exe", "pwsh.exe", "cmd.exe", "cmd.exe", codexCLI}, "", false},
		{"an ancestor that cannot be read", []string{ps, "-", codexCLI}, "", false},
		{"an ancestor that is gone", []string{ps}, "", false},
	} {
		tree := map[int64]info{}
		for i, exe := range c.chain {
			tree[int64(100+i)] = info{Process: Process{PID: int64(100 + i), Start: "s", Exe: exe}, ppid: int64(101 + i)}
		}
		look := func(pid int64) (info, State) {
			i, ok := tree[pid]
			switch {
			case !ok:
				return info{}, Gone
			case i.Exe == "-":
				return info{}, Unknown
			}
			return i, Alive
		}
		p, ok := hostFrom(100, look)
		if ok != c.ok || base(p.Exe) != c.want {
			t.Errorf("%s: %q %v, want %q %v", c.name, base(p.Exe), ok, c.want, c.ok)
		}
	}
}

// A hook run through PowerShell under Claude Code records no holder, as
// before: Client does not walk past PowerShell.
func TestClientFromPowerShell(t *testing.T) {
	tree := map[int64]info{
		100: {Process: Process{PID: 100, Start: "a", Exe: `C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe`}, ppid: 101},
		101: {Process: Process{PID: 101, Start: "b", Exe: "claude.exe"}, ppid: 1},
		200: {Process: Process{PID: 200, Start: "c", Exe: "pwsh.exe"}, ppid: 101},
	}
	look := func(pid int64) (info, State) {
		i, ok := tree[pid]
		if !ok {
			return info{}, Gone
		}
		return i, Alive
	}
	for _, from := range []int64{100, 200} {
		if p, ok := clientFrom(from, look); ok {
			t.Errorf("from %d: recorded %+v", from, p)
		}
	}
}

// SameClaude: only the very process, alive, that runs `claude`.
func TestSameClaude(t *testing.T) {
	rec := Process{PID: 7, Start: "t1", Exe: "claude"}
	for name, c := range map[string]struct {
		rec, asked Process
		look       State
		want       bool
	}{
		"the same":                    {rec, Process{PID: 7, Start: "t1"}, Alive, true},
		"claude.exe":                  {Process{7, "t1", "claude.exe"}, Process{PID: 7, Start: "t1"}, Alive, true},
		"another number":              {rec, Process{PID: 8, Start: "t1"}, Alive, false},
		"the number reused":           {rec, Process{PID: 7, Start: "t2"}, Alive, false},
		"another spelling of a start": {rec, Process{PID: 7, Start: "t1 "}, Alive, false},
		"gone":                        {rec, Process{PID: 7, Start: "t1"}, Gone, false},
		"the look failed":             {rec, Process{PID: 7, Start: "t1"}, Unknown, false},
		"none recorded, none asked":   {Process{Exe: "claude"}, Process{}, Alive, false},
		"no start on either side":     {Process{PID: 7, Exe: "claude"}, Process{PID: 7}, Alive, false},
		"a negative number":           {Process{-7, "t1", "claude"}, Process{PID: -7, Start: "t1"}, Alive, false},
		"node":                        {Process{7, "t1", "node"}, Process{PID: 7, Start: "t1"}, Alive, false},
		"no program":                  {Process{7, "t1", ""}, Process{PID: 7, Start: "t1"}, Alive, false},
	} {
		if got := SameClaude(c.rec, c.asked, func(Process) State { return c.look }); got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}
