package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"aimem/internal/process"
	"aimem/internal/teamsession"
)

// The service learns of a newer release and keeps it; a session's start
// then tells the agent, `aimem version` tells a terminal, and a program
// that reads `aimem version` gets the version alone.
func TestNewReleaseFromTheServiceToTheReaders(t *testing.T) {
	t.Chdir(t.TempDir()) // no project: the start text is the notices alone
	base := t.TempDir()  // an export stands for the source: no network
	if err := os.WriteFile(filepath.Join(base, "MANIFEST"), []byte("aiforge-export 1\naimem v0.34.0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	root, sock := t.TempDir(), shortSocket(t)
	env := func(version string) []string {
		return childEnv(t, root, sock, version, "AIMEM_TEST_INSTALLED=1", "AIMEM_BASE="+base)
	}
	start := func(version string, extra ...string) string {
		t.Helper()
		r := runChild(t, append(env(version), extra...), "session-start")
		var out struct {
			H struct {
				Text string `json:"additionalContext"`
			} `json:"hookSpecificOutput"`
		}
		if r.code != 0 || json.Unmarshal([]byte(r.stdout), &out) != nil {
			t.Fatalf("session-start: %+v", r)
		}
		return out.H.Text
	}
	if s := start("v0.33.0"); strings.Contains(s, "newer aimem release") {
		t.Fatalf("a notice before any answer:\n%s", s)
	}

	startServe(t, env("v0.33.0"), sock)
	kept := filepath.Join(root, "newest-release.json")
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(20 * time.Millisecond) {
		if b, _ := os.ReadFile(kept); bytes.Contains(b, []byte("v0.34.0")) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the service kept no answer")
		}
	}

	const line = "aimem: a newer aimem release is out: v0.34.0 (this machine runs v0.33.0). " +
		"This is news for the person at this computer, not a task for you. " +
		"Do not run the upgrade and do not ask whether to run it. " +
		"If a person reads this session, tell them once that they can upgrade with `aimem upgrade`."
	if s := start("v0.33.0"); strings.Count(s, line) != 1 {
		t.Fatalf("session-start:\n%s", s)
	}
	if s := start("v0.34.0"); strings.Contains(s, "newer aimem release") {
		t.Fatalf("a notice after the upgrade:\n%s", s)
	}
	if s := start("v0.33.0", teamsession.EnvVar+"=s"); !strings.Contains(s, "team conversation") || strings.Contains(s, "newer aimem release") {
		t.Fatalf("a team conversation:\n%s", s)
	}
	for _, arg := range []string{"version", "--version", "-v"} {
		if r := runChild(t, env("v0.33.0"), arg); r.code != 0 || r.stdout != "aimem v0.33.0\n" || r.stderr != "" {
			t.Fatalf("%s for a program: %+v", arg, r)
		}
	}

	t.Setenv("AIMEM_STATE_DIR", root)
	t.Setenv("AIMEM_BASE", base)
	wasVersion, wasApplies := version, releaseCheckApplies
	defer func() { version, releaseCheckApplies = wasVersion, wasApplies }()
	version = "v0.33.0"
	var out bytes.Buffer
	if versionCmd(&out, true); out.String() != "aimem v0.33.0\n" {
		t.Fatalf("a binary that is not the installed client: %q", out.String())
	}
	releaseCheckApplies = func(string, string) bool { return true }
	out.Reset()
	if versionCmd(&out, true); out.String() != "aimem v0.33.0\nA newer aimem release is out: v0.34.0. To upgrade, run: aimem upgrade\n" {
		t.Fatalf("at a terminal: %q", out.String())
	}
	// The start text keeps its limit with the line in it, at both sides of
	// the edge where the process no longer fits.
	set, notice := limitTestSet(), newReleaseNotice()
	parts := func(proc int) string {
		return sessionParts{handoffPath: "docs/SESSION-STATE.md", handoff: "short\n", hasHandoff: true, extra: notice,
			process: strings.Repeat("p", proc), set: set, unit: true, tail: writingNotice + environmentNotice}.context()
	}
	room := sessionStartLimit - contextChars(parts(1)) + 1
	for proc, whole := range map[int]bool{room: true, room + 1: false, process.DefaultBudgetBytes: false} {
		s := parts(proc)
		if contextChars(s) > sessionStartLimit || !strings.Contains(s, notice) || strings.Contains(s, "ppp") != whole {
			t.Errorf("process of %d: %d characters, whole %v", proc, contextChars(s), !whole)
		}
	}
	// Without a process the handoff gives way, with the line and without it.
	for _, extra := range []string{"", notice} {
		bare := func(handoff, tail int) string {
			return sessionParts{handoffPath: "docs/SESSION-STATE.md", handoff: strings.Repeat("h", handoff), hasHandoff: true,
				extra: extra, tail: strings.Repeat("t", tail) + writingNotice + environmentNotice}.context()
		}
		room := sessionStartLimit - contextChars(bare(handoffInjectLimit, 0))
		for tail, whole := range map[int]bool{room: true, room + 1: false, room + 5000: false} {
			s := bare(handoffInjectLimit, tail)
			if n := contextChars(s); n > sessionStartLimit || whole && n != sessionStartLimit || !strings.Contains(s, extra) ||
				strings.Contains(s, "only its first") == whole || !strings.HasPrefix(s, "Canonical session handoff") {
				t.Errorf("line %v, tail %d: %d characters, whole %v", extra != "", tail, n, whole)
			}
		}
		// The notices alone pass the limit: all of them stay.
		if s := bare(handoffInjectLimit, sessionStartLimit); strings.Contains(s, "hh") || !strings.Contains(s, extra) || !strings.HasSuffix(s, environmentNotice) {
			t.Errorf("line %v: notices over the limit: %d characters", extra != "", contextChars(s))
		}
	}
	out.Reset()
	if versionCmd(&out, false); out.String() != "aimem v0.33.0\n" {
		t.Fatalf("for a program: %q", out.String())
	}
}
