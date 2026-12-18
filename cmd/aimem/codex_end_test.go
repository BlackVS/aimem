package main

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"aimem/internal/procid"
)

// The rows of the Codex end table (docs/MESSAGES.md, "Codex: the end of a
// session"), at the boundary aimem owns: the delivery hook with the input
// Codex gives its SessionEnd hook (codex-cli 0.171.0 and the desktop app's
// 0.178.0-alpha.5: cwd, hook_event_name, reason "other", session_id,
// transcript_path), and no client process, which aimem never records for
// Codex. Only that event frees the name; without it the name stays held.

// codexEnd is the input of Codex's SessionEnd hook, as measured.
var codexEnd = map[string]any{"reason": "other"}

// codexHosts are the programs a Codex hook runs under: the app server
// (`codex`) and, on Windows since codex-cli 0.171.0, `powershell`. The
// release reads neither.
var codexHosts = []string{"codex", "powershell"}

// codexEndWorld registers b for Codex, binds the checkout to it, and lets
// session T1 claim it at its start.
func codexEndWorld(t *testing.T, host string) *namesWorld {
	t.Helper()
	w := newNamesWorld(t)
	w.host = func() string { return host }
	w.agent("a")
	w.ok("register", "b", "--client", "codex", "--role", "test b")
	w.ok("bind", "b")
	if out := w.codexHook("SessionStart", "T1", map[string]any{"source": "startup"}); out != "" {
		t.Fatalf("T1's start: %q", out)
	}
	if !strings.Contains(w.ok("status", "b", "--session", "T1"), "holds local:b") {
		t.Fatal("T1's start did not claim b")
	}
	return w
}

// heldLine checks that out is the start's one line for a name another
// session holds.
func heldLine(t *testing.T, out, label string) {
	t.Helper()
	if ctx := wantContext(t, out, "SessionStart"); !strings.Contains(ctx, "the name local:b is held by another session") {
		t.Fatalf("%s: %q", label, ctx)
	}
}

// holds reports whether session holds b; a session that holds nothing
// makes the status command fail with its reason.
func (w *namesWorld) holds(session string) bool {
	w.t.Helper()
	out, err := w.run("status", "b", "--session", session)
	return err == nil && strings.Contains(out, "holds local:b")
}

// TestCodexEndLocalName runs the table's rows for a local name.
func TestCodexEndLocalName(t *testing.T) {
	for _, host := range codexHosts {
		t.Run(host, func(t *testing.T) {
			// Running: the next session's start is refused, with its line.
			w := codexEndWorld(t, host)
			heldLine(t, w.codexHook("SessionStart", "T2", map[string]any{"source": "startup"}), "T1 running")

			// Ended with the event: released, recorded, nothing printed;
			// the next start claims without a take-over.
			if out := w.codexHook("SessionEnd", "T1", codexEnd); out != "" {
				t.Fatalf("the end printed %q", out)
			}
			if h := w.history("b"); !strings.HasSuffix(h, "released") {
				t.Fatalf("history after T1's end: %s", h)
			}
			// The event twice, and the event of a session that holds no
			// name: nothing changes, nothing is printed.
			before := w.history("b")
			for _, s := range []string{"T1", "T9"} {
				if out := w.codexHook("SessionEnd", s, codexEnd); out != "" {
					t.Fatalf("%s's end printed %q", s, out)
				}
			}
			if w.history("b") != before {
				t.Fatalf("a repeated or foreign end changed the claim: %s", w.history("b"))
			}
			if out := w.codexHook("SessionStart", "T2", map[string]any{"source": "startup"}); out != "" {
				t.Fatalf("T2's start after T1's end: %q", out)
			}
			if !w.holds("T2") {
				t.Fatal("T2 does not hold b after T1's end")
			}

			// Ended without the event, or killed (no SessionEnd reaches
			// aimem): T2 keeps the name; T3 is refused until the command.
			heldLine(t, w.codexHook("SessionStart", "T3", map[string]any{"source": "startup"}), "T2 ended without an event")
			w.ok("claim", "--session", "T3", "--take-over")
			if !w.holds("T3") {
				t.Fatal("the take-over did not give T3 the name")
			}
			// T2's end after the take-over changes nothing.
			before = w.history("b")
			w.codexHook("SessionEnd", "T2", codexEnd)
			if !w.holds("T3") || w.history("b") != before {
				t.Fatalf("the end of a replaced session changed the claim: %s", w.history("b"))
			}
		})
	}
}

// TestCodexEndLocalNameResume: a session that goes on after its end (a
// thread archived and resumed, an app server's clean exit and a resume in
// a new one, `codex exec resume`) gets a SessionStart with source resume
// and its own id before its first prompt (measured on 0.171.0 and
// 0.178.0-alpha.5). It takes its claim back when the name is free, and is
// told it is held when another session took it meanwhile.
func TestCodexEndLocalNameResume(t *testing.T) {
	w := codexEndWorld(t, "codex")
	w.codexHook("SessionEnd", "T1", codexEnd)
	if out := w.codexHook("SessionStart", "T1", map[string]any{"source": "resume"}); out != "" {
		t.Fatalf("T1's resume after its own end: %q", out)
	}
	if !w.holds("T1") {
		t.Fatal("T1 did not take its claim back")
	}
	if h := w.history("b"); !strings.HasSuffix(h, "claimed") {
		t.Fatalf("history after the take-back: %s", h)
	}
	if show := w.ok("show", "b"); !strings.Contains(show, "takes back the claim it released") {
		t.Fatalf("the take-back is not recorded as such:\n%s", show)
	}

	w.codexHook("SessionEnd", "T1", codexEnd)
	w.codexHook("SessionStart", "T2", map[string]any{"source": "startup"})
	heldLine(t, w.codexHook("SessionStart", "T1", map[string]any{"source": "resume"}), "T1 resumed after T2 claimed")
	if !w.holds("T2") {
		t.Fatal("T1's resume took the name from T2")
	}
}

// TestCodexEndLocalNameAfterARefusal: the event arrives after the next
// session's start was refused. The name becomes free, and the refused
// session gets it at its next start, not at a prompt: a Codex prompt does
// not claim (docs/MESSAGES.md, "Codex: the end of a session").
func TestCodexEndLocalNameAfterARefusal(t *testing.T) {
	w := codexEndWorld(t, "codex")
	heldLine(t, w.codexHook("SessionStart", "T2", map[string]any{"source": "startup"}), "T1 running")
	w.codexHook("SessionEnd", "T1", codexEnd)
	w.codexHook("UserPromptSubmit", "T2", map[string]any{"prompt": "go on"})
	if w.holds("T2") {
		t.Fatal("a prompt claimed the name")
	}
	if out := w.codexHook("SessionStart", "T2", map[string]any{"source": "resume"}); out != "" {
		t.Fatalf("T2's next start: %q", out)
	}
	if !w.holds("T2") {
		t.Fatal("T2's next start did not claim the freed name")
	}
}

// TestCodexEndLocalServiceDown: the end's release that does not reach the
// local service leaves the name held, and nothing is printed; the next
// session is refused until the command.
func TestCodexEndLocalServiceDown(t *testing.T) {
	w := codexEndWorld(t, "codex")
	down := func(string, string, any) (int, []byte, error) { return 0, nil, errors.New("connection refused") }
	if out := w.hookCall(down, "SessionEnd", "T1", map[string]any{"cwd": w.checkout, "reason": "other"}); out != "" {
		t.Fatalf("an end without the service printed %q", out)
	}
	if !w.holds("T1") {
		t.Fatal("an end that did not reach the service released the name")
	}
	heldLine(t, w.codexHook("SessionStart", "T2", map[string]any{"source": "startup"}), "the release was lost")
}

// TestCodexEndOlderClaim: a claim from before this change records no
// client process either, so it reads as unknown, never as gone: the next
// session is refused, and the holder's own end (once the hook is wired)
// or the command frees it.
func TestCodexEndOlderClaim(t *testing.T) {
	w := newNamesWorld(t)
	w.host = func() string { return "codex" }
	w.agent("a")
	w.ok("register", "b", "--client", "codex", "--role", "test b")
	w.ok("bind", "b")
	w.ok("claim", "--session", "T0") // no process, as every Codex claim
	heldLine(t, w.codexHook("SessionStart", "T1", map[string]any{"source": "startup"}), "an older claim")
	w.codexHook("SessionEnd", "T0", codexEnd)
	if out := w.codexHook("SessionStart", "T1", map[string]any{"source": "startup"}); out != "" || !w.holds("T1") {
		t.Fatalf("after the older holder's end: %q", out)
	}
}

// codexHook runs the delivery hook in dir with Codex's input and no client
// process.
func (h *hubChannelWorld) codexHook(t *testing.T, dir, event, session string, extra map[string]any) string {
	t.Helper()
	h.w.checkout = dir
	out := h.w.codexHook(event, session, extra)
	h.answers = append(h.answers, out)
	return out
}

func codexHubWorld(t *testing.T, wrap func(http.Handler) http.Handler) (*hubChannelWorld, string) {
	t.Helper()
	h := newHubChannelWorldWrapped(t, wrap)
	h.w.client = func() (procid.Process, bool) { return procid.Process{}, false }
	h.w.host = func() string { return "codex" }
	h.adminOK(t, "register", "w1", "--owner", "Alice", "--client", "codex", "--role", "a worker")
	h.ownerOK(t, "key", "w1")
	c := t.TempDir()
	if _, err := h.bind(t, c, "hub:w1"); err != nil {
		t.Fatal(err)
	}
	if out := h.codexHook(t, c, "SessionStart", "s1", map[string]any{"source": "startup"}); out != "" {
		t.Fatalf("s1's start: %q", out)
	}
	if f := h.claimFile(t, "w1"); f == nil || f["session"] != "s1" || f["state"] != "held" {
		t.Fatalf("s1's start did not claim: %v", f)
	}
	return h, c
}

func hubHeldLine(t *testing.T, out, label string) {
	t.Helper()
	if !strings.Contains(out, "hub:w1 is held by another session") || !strings.Contains(out, "aimem names hub key w1") {
		t.Fatalf("%s: %q", label, out)
	}
}

// TestCodexEndHubName runs the table's rows for a hub name.
func TestCodexEndHubName(t *testing.T) {
	h, c := codexHubWorld(t, nil)
	start := func(s, src string) string {
		return h.codexHook(t, c, "SessionStart", s, map[string]any{"source": src})
	}
	// Running: refused, and the line names the owner's command.
	hubHeldLine(t, start("s2", "startup"), "s1 running")

	// The event of a session that holds no name changes nothing.
	h.codexHook(t, c, "SessionEnd", "s9", codexEnd)
	if f := h.claimFile(t, "w1"); f == nil || f["session"] != "s1" || f["state"] != "held" {
		t.Fatalf("a foreign end changed the claim file: %v", f)
	}
	// Ended with the event: the hub releases, the file goes.
	if out := h.codexHook(t, c, "SessionEnd", "s1", codexEnd); out != "" {
		t.Fatalf("the end printed %q", out)
	}
	if f := h.claimFile(t, "w1"); f != nil {
		t.Fatalf("the end did not release: %v", f)
	}
	if out := h.ownerOK(t, "show", "w1"); !strings.Contains(out, "released") {
		t.Fatalf("the hub did not record the release: %s", out)
	}
	// The event twice: nothing more.
	if out := h.codexHook(t, c, "SessionEnd", "s1", codexEnd); out != "" || h.claimFile(t, "w1") != nil {
		t.Fatalf("a repeated end: %q %v", out, h.claimFile(t, "w1"))
	}

	// After the refusal: s2, refused while s1 ran, gets the freed name at
	// its next prompt.
	h.codexHook(t, c, "UserPromptSubmit", "s2", map[string]any{"prompt": "go on"})
	if f := h.claimFile(t, "w1"); f == nil || f["session"] != "s2" || f["state"] != "held" {
		t.Fatalf("s2's prompt after s1's end: %v", f)
	}

	// Ended without the event, or killed: s2 keeps it; s3 is refused
	// until the owner sets the key again.
	hubHeldLine(t, start("s3", "startup"), "s2 ended without an event")
	h.ownerOK(t, "key", "w1")
	if out := start("s3", "startup"); out != "" {
		t.Fatalf("s3's start after the key was set again: %q", out)
	}
	if f := h.claimFile(t, "w1"); f == nil || f["session"] != "s3" || f["state"] != "held" {
		t.Fatalf("s3 does not hold w1: %v", f)
	}
}

// TestCodexEndHubNameResume: a session resumed after its own end claims
// the hub name again; one resumed after another session claimed it is
// told it is held.
func TestCodexEndHubNameResume(t *testing.T) {
	h, c := codexHubWorld(t, nil)
	h.codexHook(t, c, "SessionEnd", "s1", codexEnd)
	if out := h.codexHook(t, c, "SessionStart", "s1", map[string]any{"source": "resume"}); out != "" {
		t.Fatalf("s1's resume: %q", out)
	}
	if f := h.claimFile(t, "w1"); f == nil || f["session"] != "s1" || f["state"] != "held" {
		t.Fatalf("s1 did not claim again: %v", f)
	}
	h.codexHook(t, c, "SessionEnd", "s1", codexEnd)
	h.codexHook(t, c, "SessionStart", "s2", map[string]any{"source": "startup"})
	hubHeldLine(t, h.codexHook(t, c, "SessionStart", "s1", map[string]any{"source": "resume"}), "s1 resumed after s2 claimed")
	if f := h.claimFile(t, "w1"); f == nil || f["session"] != "s2" {
		t.Fatalf("s1's resume took the name from s2: %v", f)
	}
}

// TestCodexEndHubUnreachable: the release that does not reach the hub
// leaves the claim file ending; the next session's start carries the
// ended session in its take-over list and gets the name once the hub
// answers.
func TestCodexEndHubUnreachable(t *testing.T) {
	var down atomic.Bool
	h, c := codexHubWorld(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if down.Load() {
				io.Copy(io.Discard, r.Body)
				http.Error(w, "unavailable", http.StatusServiceUnavailable)
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	down.Store(true)
	if out := h.codexHook(t, c, "SessionEnd", "s1", codexEnd); out != "" {
		t.Fatalf("the end printed %q", out)
	}
	if f := h.claimFile(t, "w1"); f == nil || f["session"] != "s1" || f["state"] != "ending" {
		t.Fatalf("an end the hub did not answer: %v", f)
	}
	down.Store(false)
	if out := h.ownerOK(t, "show", "w1"); strings.Contains(out, "released") {
		t.Fatalf("the hub released without the request: %s", out)
	}
	if out := h.codexHook(t, c, "SessionStart", "s2", map[string]any{"source": "startup"}); out != "" {
		t.Fatalf("s2's start once the hub answers: %q", out)
	}
	if f := h.claimFile(t, "w1"); f == nil || f["session"] != "s2" || f["state"] != "held" {
		t.Fatalf("s2 does not hold w1: %v", f)
	}
}

// TestCodexEndHubServiceDown: the end's hook that does not reach the local
// service reaches no hub either: the claim stays held, and the next
// session is refused with the owner's command.
func TestCodexEndHubServiceDown(t *testing.T) {
	h, c := codexHubWorld(t, nil)
	down := func(string, string, any) (int, []byte, error) { return 0, nil, errors.New("connection refused") }
	h.w.checkout = c
	if out := h.w.hookCall(down, "SessionEnd", "s1", map[string]any{"cwd": c, "reason": "other"}); out != "" {
		t.Fatalf("an end without the service printed %q", out)
	}
	if f := h.claimFile(t, "w1"); f == nil || f["session"] != "s1" || f["state"] != "held" {
		t.Fatalf("an end that did not reach the service changed the claim: %v", f)
	}
	hubHeldLine(t, h.codexHook(t, c, "SessionStart", "s2", map[string]any{"source": "startup"}), "the release was lost")
}

// TestCodexEndHubNameHosts: the hub rows hold under both programs a Codex
// hook runs under; the release reads neither.
func TestCodexEndHubNameHosts(t *testing.T) {
	for _, host := range codexHosts {
		t.Run(host, func(t *testing.T) {
			h, c := codexHubWorld(t, nil)
			h.w.host = func() string { return host }
			hubHeldLine(t, h.codexHook(t, c, "SessionStart", "s2", map[string]any{"source": "startup"}), "s1 running")
			h.codexHook(t, c, "SessionEnd", "s1", codexEnd)
			if out := h.codexHook(t, c, "SessionStart", "s2", map[string]any{"source": "startup"}); out != "" {
				t.Fatalf("s2's start after s1's end: %q", out)
			}
			if f := h.claimFile(t, "w1"); f == nil || f["session"] != "s2" || f["state"] != "held" {
				t.Fatalf("s2 does not hold w1: %v", f)
			}
		})
	}
}
