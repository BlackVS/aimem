//go:build scenario

package scenario

import (
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// TestNewReleaseNotice runs a release build of the client from the place
// the installers put it, with an answer kept by its service: a session's
// start tells of the newer release, a program that reads `aimem version`
// does not see it, and neither a source build, the switch, nor the same
// binary elsewhere tells of it.
func TestNewReleaseNotice(t *testing.T) {
	root := t.TempDir()
	home, state := filepath.Join(root, "home"), filepath.Join(root, "state")
	installed := filepath.Join(home, ".local", "bin", "aimem")
	if runtime.GOOS == "windows" {
		installed = filepath.Join(home, "aimem", "bin", "aimem.exe")
	}
	for _, d := range []string{state, filepath.Dir(installed), filepath.Join(home, ".config", "aimem")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	build := func(out, version string) {
		t.Helper()
		b := exec.Command("go", "build", "-ldflags", "-X main.version="+version, "-o", out, "aimem/cmd/aimem")
		b.Env = append(os.Environ(), "CGO_ENABLED=0")
		if o, err := b.CombinedOutput(); err != nil {
			t.Fatalf("build: %v\n%s", err, o)
		}
	}
	now := time.Now().UTC().Format(time.RFC3339)
	kept := fmt.Sprintf(`{"format":1,"sources":{"forge:%x":{"asked_at":%q,"answered_at":%q,"version":"v0.34.0"}}}`,
		sha256.Sum256([]byte("https://github.com/BlackVS/aimem")), now, now)
	if err := os.WriteFile(filepath.Join(state, "newest-release.json"), []byte(kept), 0o600); err != nil {
		t.Fatal(err)
	}
	var env []string
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(strings.ToUpper(kv), "=")
		if !strings.HasPrefix(k, "AIMEM_") && !strings.HasPrefix(k, "XDG_") && k != "HOME" && k != "USERPROFILE" && k != "LOCALAPPDATA" && k != "PATH" {
			env = append(env, kv)
		}
	}
	env = append(env, "PATH="+machinePath, "HOME="+home, "USERPROFILE="+home, "LOCALAPPDATA="+home, "AIMEM_STATE_DIR="+state)
	run := func(exe string, args ...string) string {
		t.Helper()
		c := exec.Command(exe, args...)
		c.Dir, c.Env = root, env
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	const told = "a newer aimem release is out: v0.34.0 (this machine runs v0.33.0)"
	tells := func(what, exe string, want bool) {
		t.Helper()
		if s := run(exe, "session-start"); strings.Contains(s, told) != want {
			t.Errorf("%s: told %v, want %v:\n%s", what, !want, want, s)
		}
	}

	build(installed, "v0.33.0")
	tells("the installed client", installed, true)
	if s := run(installed, "version"); s != "aimem v0.33.0\n" {
		t.Errorf("version for a program: %q", s)
	}
	elsewhere := filepath.Join(root, filepath.Base(installed))
	build(elsewhere, "v0.33.0")
	tells("the same version elsewhere", elsewhere, false)
	settings := filepath.Join(home, ".config", "aimem", "env")
	if err := os.WriteFile(settings, []byte("AIMEM_UPDATE_NOTICE=0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tells("turned off in the settings file", installed, false)
	if err := os.Remove(settings); err != nil {
		t.Fatal(err)
	}
	build(installed, "dev")
	tells("a source build", installed, false)
}
