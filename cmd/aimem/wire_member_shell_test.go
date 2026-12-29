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
		cmd.Env = append(os.Environ(), argvEnv+"=1", "AIMEM_EXE="+filepath.ToSlash(exe), "AIMEM_STATE_DIR="+base, "HOME="+base, "USERPROFILE="+base)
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
			var raw bytes.Buffer
			binary.Write(&raw, binary.LittleEndian, utf16.Encode([]rune("$ProgressPreference='SilentlyContinue'; "+line)))
			return run(t, exe, "-NoProfile", "-NonInteractive", "-EncodedCommand", base64.StdEncoding.EncodeToString(raw.Bytes()))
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
