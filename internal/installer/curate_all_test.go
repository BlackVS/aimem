package installer

// The hub's hourly curation script, written by install-hub.sh, runs every
// step even after one exits 6 (the provider refused the account for that
// kind of call), and then exits 6 so the service ends as failed; any other
// failure is logged and the run goes on to exit 0.

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// curateAllScript is the curate-all.sh install-hub.sh writes.
func curateAllScript(t *testing.T) string {
	t.Helper()
	s := read(t, "install-hub.sh")
	begin := "cat > \"$HOME_DIR/.local/sbin/curate-all.sh\" <<'EOS'\n"
	i := strings.Index(s, begin)
	if i < 0 {
		t.Fatal("install-hub.sh does not write curate-all.sh")
	}
	body := s[i+len(begin):]
	j := strings.Index(body, "\nEOS\n")
	if j < 0 {
		t.Fatal("curate-all.sh has no end")
	}
	return body[:j+1]
}

func TestCurateAllFailsAfterARefusal(t *testing.T) {
	shellOnly(t)
	bash, _ := exec.LookPath("bash")
	script := filepath.Join(t.TempDir(), "curate-all.sh")
	if err := os.WriteFile(script, []byte(curateAllScript(t)), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name     string
		failStep string // the aimem subcommand that fails
		failExit string
		want     string // the subcommands run, in order
		wantExit int
	}{
		{"curate refused", "curate", "6", "curate embed dedup doc", 6},
		{"embed refused", "embed", "6", "curate embed dedup doc", 6},
		{"doc refused", "doc", "6", "curate embed dedup doc", 6},
		{"curate fails otherwise", "curate", "1", "curate embed dedup doc", 0},
		{"all succeed", "", "", "curate embed dedup doc", 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			home := t.TempDir()
			bin := filepath.Join(home, ".local", "bin")
			if err := os.MkdirAll(bin, 0o755); err != nil {
				t.Fatal(err)
			}
			log := filepath.Join(home, "calls")
			stub := "#!/bin/sh\necho \"$1\" >> \"" + log + "\"\n[ \"$1\" = \"$FAIL_STEP\" ] && exit \"$FAIL_EXIT\"\nexit 0\n"
			// The deep pass runs at 04 UTC: a stub date puts every step in play.
			for name, body := range map[string]string{"aimem": stub, "date": "#!/bin/sh\necho 04\n"} {
				if err := os.WriteFile(filepath.Join(bin, name), []byte(body), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			cmd := exec.Command(bash, script)
			cmd.Env = append(os.Environ(), "HOME="+home, "AIMEM_EMBED_MODEL=m", "AIMEM_CURATE_BACKEND=openai",
				"FAIL_STEP="+c.failStep, "FAIL_EXIT="+c.failExit)
			out, err := cmd.CombinedOutput()
			exit := 0
			var ee *exec.ExitError
			if errors.As(err, &ee) {
				exit = ee.ExitCode()
			} else if err != nil {
				t.Fatal(err)
			}
			calls, _ := os.ReadFile(log)
			if got := strings.Join(strings.Fields(string(calls)), " "); got != c.want || exit != c.wantExit {
				t.Fatalf("ran %q and exited %d; want %q and %d\n%s", got, exit, c.want, c.wantExit, out)
			}
		})
	}
}

// The script states how often it runs to every step, once: 3600 seconds
// unless the environment sets another number. What is no number is passed on
// as it is, for aimem to refuse, and never run or split.
func TestCurateAllStatesItsInterval(t *testing.T) {
	shellOnly(t)
	bash, _ := exec.LookPath("bash")
	body := curateAllScript(t)
	if n := strings.Count(body, "3600"); n != 1 {
		t.Fatalf("the interval's number stands %d times in the script", n)
	}
	script := filepath.Join(t.TempDir(), "curate-all.sh")
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ name, set, want string }{
		{"unset", "", "3600"},
		{"empty", "AIMEM_CURATE_INTERVAL=", "3600"},
		{"another", "AIMEM_CURATE_INTERVAL=86400", "86400"},
		{"zero", "AIMEM_CURATE_INTERVAL=0", "0"},
		{"no number", "AIMEM_CURATE_INTERVAL=1 h $(touch ran) *", "1 h $(touch ran) *"},
	} {
		t.Run(c.name, func(t *testing.T) {
			home := t.TempDir()
			bin := filepath.Join(home, ".local", "bin")
			if err := os.MkdirAll(bin, 0o755); err != nil {
				t.Fatal(err)
			}
			log := filepath.Join(home, "seen")
			stub := "#!/bin/sh\nprintf '%s\\n' \"$1=$AIMEM_CURATE_INTERVAL\" >> \"" + log + "\"\n"
			if err := os.WriteFile(filepath.Join(bin, "aimem"), []byte(stub), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(bin, "date"), []byte("#!/bin/sh\necho 05\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(bash, script)
			cmd.Dir = home
			for _, kv := range os.Environ() {
				if !strings.HasPrefix(kv, "AIMEM_CURATE_INTERVAL=") {
					cmd.Env = append(cmd.Env, kv)
				}
			}
			cmd.Env = append(cmd.Env, "HOME="+home, "AIMEM_EMBED_MODEL=m")
			if c.set != "" {
				cmd.Env = append(cmd.Env, c.set)
			}
			out, err := cmd.CombinedOutput()
			seen, _ := os.ReadFile(log)
			if want := "curate=" + c.want + "\nembed=" + c.want + "\n"; err != nil || string(seen) != want {
				t.Fatalf("saw %q, want %q (%v)\n%s", seen, want, err, out)
			}
			if _, err := os.Stat(filepath.Join(home, "ran")); err == nil {
				t.Fatal("the value was run")
			}
		})
	}
}
