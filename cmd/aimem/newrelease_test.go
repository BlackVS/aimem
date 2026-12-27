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
	out.Reset()
	if versionCmd(&out, false); out.String() != "aimem v0.33.0\n" {
		t.Fatalf("for a program: %q", out.String())
	}
}

// The start text over every length of the notices, from "all fits" to "the
// notices alone pass the limit", in every row of its table: the longest form
// that fits is the one printed, and no notice is ever lost.
func TestSessionStartLimitSweep(t *testing.T) {
	const line = "\n\naimem: a newer aimem release is out: v0.34.0."
	unit, instead := "UNIT"+strings.Repeat("p", 300), "PROCESS-NOTICE"
	for _, c := range []struct {
		name, process string
		set           *process.Set
		unit          bool
	}{
		{"no process", "", nil, false},
		{"its unit", unit, limitTestSet(), true},
		{"a notice in its place", instead, nil, false},
		{"a notice in its place, with the head", instead, limitTestSet(), false},
	} {
		for _, extra := range []string{"", line} {
			sizes := []int{0, 100, 1000}
			if c.name == "no process" {
				sizes = append(sizes, handoffInjectLimit+1) // with a head it never fits at its own bound
			}
			for _, size := range sizes {
				sp := sessionParts{handoffPath: "docs/SESSION-STATE.md", handoff: strings.Repeat("~", size), hasHandoff: size > 0,
					process: c.process, set: c.set, unit: c.unit, extra: extra, tail: writingNotice + environmentNotice}
				block := func(limit int) string {
					if size == 0 {
						return ""
					}
					return "\n\n" + handoffBlock(sp.handoffPath, sp.handoff, limit)
				}
				head, inline, proc := "", "", ""
				if c.set != nil {
					head, inline = processHead(c.set, false), processHead(c.set, true)
				}
				if c.process != "" {
					proc = "\n\n--- Process context (docs/DESIGN-kanban-docs.md) ---\n" + c.process
				}
				seen := map[string]bool{}
				// The longest form has five characters of room at the start.
				longest := max(contextChars(inline+proc), contextChars(head+proc)) + contextChars(block(handoffInjectLimit)+extra+sp.tail) + 2
				for n := max(0, sessionStartLimit-longest-5); !seen["over"]; n++ {
					sp.hub = "\n\n" + strings.Repeat("r", n)
					rest := sp.hub + extra + proc + sp.tail
					if c.unit {
						rest = sp.hub + extra + sp.tail
					}
					form := func(parts ...string) string { return strings.TrimLeft(strings.Join(parts, ""), "\n") }
					fits := func(s string) bool { return contextChars(s) <= sessionStartLimit }
					got, row, ok := sp.context(), "", false
					switch withUnit := form(inline, block(handoffInjectLimit), sp.hub, extra, proc, sp.tail); {
					case c.unit && fits(withUnit):
						row, ok = "unit", got == withUnit
					case fits(form(head, block(handoffInjectLimit), rest)):
						row, ok = "whole", got == form(head, block(handoffInjectLimit), rest)
					case size > 0 && fits(form(head, block(0), rest)):
						row = "cut"
						ok = fits(got) && strings.HasPrefix(got, form(head, "\n\nCanonical session handoff")) &&
							strings.Contains(got, "only its first") && strings.HasSuffix(got, rest) &&
							contextChars(got) > sessionStartLimit-8 // the room is used, but for the note's shorter numbers
					case fits(form(head, rest)):
						row, ok = "left out", got == form(head, rest)
					default:
						row, ok = "over", got == form(head, rest)
					}
					if !ok {
						t.Fatalf("%s, line %v, handoff %d, notices %d: not %q: %d characters", c.name, extra != "", size, n, row, contextChars(got))
					}
					seen[row] = true
				}
				want := map[int]string{0: "over whole", 100: "left out over whole", 1000: "cut left out over whole", handoffInjectLimit + 1: "cut left out over whole"}[size]
				if c.unit {
					want = strings.Replace(want, "over", "over unit", 1)
				}
				var rows []string
				for _, r := range []string{"cut", "left out", "over", "unit", "whole"} {
					if seen[r] {
						rows = append(rows, r)
					}
				}
				if got := strings.Join(rows, " "); got != want {
					t.Errorf("%s, line %v, handoff %d: rows %q, want %q", c.name, extra != "", size, got, want)
				}
			}
		}
	}
}

// An empty handoff file: its header alone, or nothing when that does not fit.
func TestSessionStartEmptyHandoff(t *testing.T) {
	for room, want := range map[int]bool{200: true, 20: false} {
		sp := sessionParts{handoffPath: "docs/SESSION-STATE.md", hasHandoff: true, tail: "\n\n" + strings.Repeat("t", sessionStartLimit-room)}
		if s := sp.context(); contextChars(s) > sessionStartLimit || strings.Contains(s, "Canonical session handoff") != want || !strings.HasSuffix(s, sp.tail[2:]) {
			t.Errorf("room %d: %d characters, header %v", room, contextChars(s), !want)
		}
	}
}
