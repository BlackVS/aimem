package main

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"unicode/utf16"

	"aimem/internal/msgstore"
)

// argvEnv makes the test binary run `aimem wire` on its own arguments, as a
// shell gives them after `wire`, up to the point where DIR is read, and print the result.
const argvEnv = "AIMEM_TEST_WIRE_ARGV"

type arrived struct {
	Dirs    []string
	Check   bool
	Refused string
}

func printWireArgv() int {
	if os.Getenv(argvEnv) == "args" { // the arguments alone, as they came
		json.NewEncoder(os.Stdout).Encode(os.Args[1:])
		return 0
	}
	var a arrived
	runWireMember = func(values []string, o memberOptions, _ memberEnv) error {
		ms, err := parseMembers(values)
		for _, m := range ms {
			a.Dirs = append(a.Dirs, m.dir)
		}
		a.Check = o.check
		return err
	}
	if err := wireCmd(os.Args[2:], os.Stderr); err != nil {
		a.Refused = err.Error()
	}
	json.NewEncoder(os.Stdout).Encode(a)
	return 0
}

// The table of the spellings of DIR (docs/DESIGN-simple-team.md, section
// 4), in each shell of the platform: Windows PowerShell 5.1, PowerShell 7
// and Git Bash on Windows, bash elsewhere.
func TestWireMemberSpellingsInTheShells(t *testing.T) {
	missing := func(t *testing.T, what string) {
		if os.Getenv("CI") != "" {
			t.Fatalf("no %s on CI", what)
		}
		t.Skipf("no %s", what)
	}
	// The state root goes to the child as t.TempDir() spells it: the child
	// clears one outside its temporary directory, and on macOS the resolved
	// path is outside it (/private/var for /var).
	state := t.TempDir()
	base, err := msgstore.Canonical(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	demo, spaced, cwd := filepath.Join(base, "demo"), filepath.Join(base, "my demo"), filepath.Join(base, "cwd")
	for _, d := range []string{demo, spaced, cwd} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	run := func(t *testing.T, name string, args ...string) arrived {
		t.Helper()
		cmd := exec.Command(name, args...)
		cmd.Dir = cwd
		cmd.Env = append(os.Environ(), argvEnv+"=1", "AIMEM_EXE="+filepath.ToSlash(exe), "AIMEM_STATE_DIR="+state, "HOME="+base, "USERPROFILE="+base)
		var out, errb bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &errb
		err := cmd.Run()
		var a arrived
		if jerr := json.Unmarshal(out.Bytes(), &a); err != nil || jerr != nil {
			t.Fatalf("%v %v\n%s\n%s", err, jerr, out.String(), errb.String())
		}
		return a
	}
	type row struct {
		what, arg string
		dir       string // what the command takes, or
		refused   string // what the refusal says
	}
	check := func(t *testing.T, rows []row, in func(t *testing.T, line string) arrived, call string) {
		t.Helper()
		for _, r := range rows {
			t.Run(r.what, func(t *testing.T) {
				a := in(t, call+" wire -p demo --member "+r.arg+" --check")
				switch {
				case r.refused != "":
					if !strings.Contains(a.Refused, r.refused) {
						t.Fatalf("%+v, want the refusal %q", a, r.refused)
					}
				case a.Refused != "" || len(a.Dirs) != 1 || a.Dirs[0] != r.dir || !a.Check:
					t.Fatalf("%+v, want %s and --check", a, r.dir)
				}
			})
		}
	}
	const w = "worker:w:codex:"
	if runtime.GOOS != "windows" {
		bash, err := exec.LookPath("bash")
		if err != nil {
			missing(t, "bash")
		}
		check(t, []row{
			{"whole", w + demo, demo, ""},
			{"quoted", `"` + w + spaced + `"`, spaced, ""},
			{"quotes around the path only", w + `"` + spaced + `"`, spaced, ""},
			{"a space without quotes", w + spaced, "", "a separate directory is refused: demo"},
			{"a last slash", `"` + w + spaced + `/"`, spaced, ""},
			{"relative", w + "../demo", demo, ""},
			{"empty", w, "", "DIR is empty"},
			{"a home sign", w + "~/demo", "", "does not replace ~ after a colon"},
		}, func(t *testing.T, line string) arrived { return run(t, bash, "-c", line) }, `"$AIMEM_EXE"`)
		return
	}
	slashed := filepath.ToSlash(demo)
	drive := "/" + strings.ToLower(slashed[:1]) + slashed[2:] // C:/x as /c/x
	powershell := []row{
		{"whole", w + demo, demo, ""},
		{"quoted", `"` + w + spaced + `"`, spaced, ""},
		{"quotes around the path only", w + `"` + spaced + `"`, spaced, ""},
		{"a space without quotes", w + spaced, "", "a separate directory is refused: demo"},
		{"relative", w + `..\demo`, demo, ""},
		{"slashes", w + slashed, demo, ""},
		{"empty", w, "", "DIR is empty"},
		{"a home sign", w + `~\demo`, "", "does not replace ~ after a colon"},
	}
	inPowerShell := func(exe string) func(t *testing.T, line string) arrived {
		return func(t *testing.T, line string) arrived {
			return run(t, exe, powershellArgs(line)...)
		}
	}
	last := `"` + w + spaced + `\"`
	t.Run("Windows PowerShell 5.1", func(t *testing.T) {
		p, err := exec.LookPath("powershell.exe")
		if err != nil {
			missing(t, "powershell.exe")
		}
		check(t, append(powershell, row{"a last backslash", last, "", "Leave out the last backslash of DIR"},
			row{"a last backslash before another member", last + ` --member "` + w + spaced + `"`, "", "Leave out the last backslash of DIR"}), inPowerShell(p), "& $env:AIMEM_EXE")
	})
	t.Run("PowerShell 7", func(t *testing.T) {
		p, err := exec.LookPath("pwsh.exe")
		if err != nil {
			missing(t, "PowerShell 7")
		}
		// It passes the last backslash whole.
		check(t, append(powershell, row{"a last backslash", last, spaced, ""}), inPowerShell(p), "& $env:AIMEM_EXE")
	})
	t.Run("Git Bash", func(t *testing.T) {
		bash := filepath.Join(sshSyncBash(t), "bash.exe")
		check(t, []row{
			{"quoted", `"` + w + spaced + `"`, spaced, ""},
			{"quotes around the path only", w + `"` + spaced + `"`, spaced, ""},
			{"backslashes without quotes", w + demo, "", "Git Bash takes a backslash outside quotation marks away"},
			{"a last backslash", `'` + w + spaced + `\'`, spaced, ""},
			{"relative", w + `../demo`, demo, ""},
			{"the drive as a folder", w + drive, "", "Git Bash does not convert a path after a colon, so write " + strings.ToUpper(slashed[:1]) + slashed[1:]},
			{"slashes", w + slashed, demo, ""},
			{"empty", w, "", "DIR is empty"},
			{"a home sign", w + "~/demo", "", "does not replace ~ after a colon"},
		}, func(t *testing.T, line string) arrived { return run(t, bash, "-c", line) }, `"$AIMEM_EXE"`)
	})
}

// What a refusal repeats of the command line is short and plain.
func TestShownIsBounded(t *testing.T) {
	for v, want := range map[string]string{`C:\work\my demo`: `C:\work\my demo`, "": `""`, "a\nb": `"a\nb"`, "a\x1b[2J": `"a\x1b[2J"`, "a\u2028b": `"a\u2028b"`} {
		if got := shown(v); got != want {
			t.Errorf("%q: %s, want %s", v, got, want)
		}
	}
	if got := shown(strings.Repeat("x", 5000)); len(got) > 300 {
		t.Errorf("%d bytes", len(got))
	}
	if _, err := parseMember(fmt.Sprintf("worker:w:%s:/", strings.Repeat("c", 5000))); err == nil || len(err.Error()) > 700 {
		t.Errorf("%v", err)
	}
}

// The table of "How a folder stands in a printed command": what is printed
// on each system, and that the shells of this one give it back.
func TestQuoted(t *testing.T) {
	type row struct {
		name, unix, windows string // the folder's name, and it in a command
		limit               bool   // PowerShell does not give it back
	}
	rows := []row{
		{name: "plain-1_b.c+d", unix: `/w/plain-1_b.c+d`, windows: `E:\w\plain-1_b.c+d`},
		{name: "SHORT~1", unix: `'/w/SHORT~1'`, windows: `E:\w\SHORT~1`},
		{name: "my demo", unix: `'/w/my demo'`, windows: `"E:\w\my demo"`},
		{name: "work;archive", unix: `'/w/work;archive'`, windows: `"E:\w\work;archive"`},
		{name: "a&b", unix: `'/w/a&b'`, windows: `"E:\w\a&b"`},
		{name: "a(b)", unix: `'/w/a(b)'`, windows: `"E:\w\a(b)"`},
		{name: "a%b%", unix: `'/w/a%b%'`, windows: `"E:\w\a%b%"`}, // cmd puts a variable b there
		{name: "it's", unix: `'/w/it'\''s'`, windows: `"E:\w\it's"`},
		{name: "it's 'b' c", unix: `'/w/it'\''s '\''b'\'' c'`, windows: `"E:\w\it's 'b' c"`},
		{name: "a,@{b}#!^=[c]", unix: `'/w/a,@{b}#!^=[c]'`, windows: `"E:\w\a,@{b}#!^=[c]"`},
		{name: "робоча тека", unix: `'/w/робоча тека'`, windows: `"E:\w\робоча тека"`},
		{name: "тека", unix: `'/w/тека'`, windows: `"E:\w\тека"`},
		{name: "a$HOME", unix: `'/w/a$HOME'`, windows: `"E:\w\a$HOME"`, limit: true},
		{name: "a`b", unix: "'/w/a`b'", windows: "\"E:\\w\\a`b\"", limit: true},
		{name: "a\u201cb", unix: "'/w/a\u201cb'", windows: "\"E:\\w\\a\u201cb\"", limit: true},
	}
	for _, r := range rows {
		if got := quotedFor("/w/"+r.name, false); got != r.unix {
			t.Errorf("Linux and macOS: %s, want %s", got, r.unix)
		}
		if got := quotedFor(`E:\w\`+r.name, true); got != r.windows {
			t.Errorf("Windows: %s, want %s", got, r.windows)
		}
	}
	for _, c := range []struct {
		v, want string
		windows bool
	}{
		// No command records or binds an empty folder.
		{"", `''`, false}, {"", `""`, true},
		{`/w/a"b`, `'/w/a"b'`, false},
		{`/w/a\b`, `'/w/a\b'`, false},
		{`C:\`, `C:\`, true},
		{`\\srv\my share\`, `"\\srv\my share\\"`, true},
		{`worker:w:codex:E:\w\my demo`, `"worker:w:codex:E:\w\my demo"`, true},
		{`worker:w:codex:/w/it's`, `'worker:w:codex:/w/it'\''s'`, false},
	} {
		if got := quotedFor(c.v, c.windows); got != c.want {
			t.Errorf("%q: %s, want %s", c.v, got, c.want)
		}
	}

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// through gives the arguments that a program gets from the printed line.
	through := func(t *testing.T, name string, args ...string) []string {
		t.Helper()
		cmd := exec.Command(name, args...)
		cmd.Env = append(os.Environ(), argvEnv+"=args", "AIMEM_EXE="+exe, "AIMEM_STATE_DIR="+t.TempDir())
		out, err := cmd.Output()
		var got []string
		if jerr := json.Unmarshal(out, &got); err != nil || jerr != nil {
			t.Fatalf("%v %v\n%s", err, jerr, out)
		}
		return got
	}
	missing := func(t *testing.T, shell string) {
		if os.Getenv("CI") != "" {
			t.Fatalf("no %s on CI: the printed spelling was read by no shell", shell)
		}
		t.Skipf("no %s", shell)
	}
	var values, limits []string
	for _, r := range rows {
		at := "/w/"
		if runtime.GOOS == "windows" {
			at = `E:\w\`
		}
		for _, v := range []string{at + r.name, "worker:w:codex:" + at + r.name} {
			if r.limit && runtime.GOOS == "windows" {
				limits = append(limits, v)
			} else {
				values = append(values, v)
			}
		}
	}
	line := func(values []string) string {
		var out []string
		for _, v := range values {
			out = append(out, quoted(v))
		}
		return strings.Join(out, " ")
	}
	if runtime.GOOS != "windows" {
		sh, err := exec.LookPath("sh")
		if err != nil {
			missing(t, "sh")
		}
		values = append(values, "", `/w/a"b`, `/w/a\b`)
		if got := through(t, sh, "-c", `"$AIMEM_EXE" `+line(values)); !slices.Equal(got, values) {
			t.Fatalf("sh gives\n%q\nwant\n%q", got, values)
		}
		return
	}
	for _, shell := range []string{"powershell.exe", "pwsh.exe"} {
		t.Run(shell, func(t *testing.T) {
			p, err := exec.LookPath(shell)
			if err != nil {
				missing(t, shell)
			}
			run := func(line string) []string { return through(t, p, powershellArgs("& $env:AIMEM_EXE "+line)...) }
			if got := run(line(values)); !slices.Equal(got, values) {
				t.Fatalf("%s gives\n%q\nwant\n%q", shell, got, values)
			}
			// The root of a share keeps its last backslash. One more of them
			// is the same folder, and the argument after it stays its own.
			for _, v := range []string{`\\srv\my share\`, `\\srv\a;b\`, `worker:w:codex:\\srv\my share\`} {
				if got := run(line([]string{v}) + " --check"); len(got) != 2 || strings.TrimRight(got[0], `\`) != strings.TrimRight(v, `\`) || got[1] != "--check" {
					t.Fatalf("%s gives %q for %s", shell, got, v)
				}
			}
			// The named limit: these do not come back as they are.
			for _, v := range limits {
				if strings.Contains(v, "\u201c") {
					continue // it ends the string, so the line does not even end
				}
				if got := run(line([]string{v})); slices.Equal(got, []string{v}) {
					t.Fatalf("%s gives %q back: it is no limit", shell, v)
				}
			}
		})
	}
}

// powershellArgs makes PowerShell run line, in whichever characters.
func powershellArgs(line string) []string {
	var raw bytes.Buffer
	binary.Write(&raw, binary.LittleEndian, utf16.Encode([]rune("$ProgressPreference='SilentlyContinue'; "+line)))
	return []string{"-NoProfile", "-NonInteractive", "-EncodedCommand", base64.StdEncoding.EncodeToString(raw.Bytes())}
}
