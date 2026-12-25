package wiring

import (
	"context"
	"encoding/json"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// guardedWaiterCommand is the waiter's hook as Claude Code gets it. The
// waiter wakes the session by its exit code 2, which the delivery's guard
// (`|| true`) would turn into 0, so this guard execs the waiter and exits 0
// when it does not run it. It runs it only when the aimem on PATH answers
// `aimem waiter --supported`: an older aimem ends that unknown command
// with code 2 and its usage text, which as the waiter's own exit would
// wake the session. The exec also makes the waiter the client's own child
// on Linux and macOS, which is how it sees the client end.
const guardedWaiterCommand = "command -v aimem >/dev/null 2>&1 && aimem waiter --supported >/dev/null 2>&1 && exec aimem waiter; exit 0"

// waiterTimeout is the arming entries' timeout in seconds, a day: the
// waiter ends itself after 23 hours. Claude Code documents no largest value.
const waiterTimeout = 86400

// waiterArming are the events that arm a waiter, in the background with
// asyncRewake: a session's start and a turn's end. Claude Code 2.1.337
// holds the start until an asyncRewake hook there ends, so the waiter
// itself leaves at once on a version it does not know to run it in the
// background. waiterEvents adds SessionEnd, which only removes the
// session's state file.
var (
	waiterArming = []string{"SessionStart", "Stop"}
	waiterEvents = []string{"SessionStart", "Stop", "SessionEnd"}
)

// WaiterAtStart reports whether the project at dir runs the waiter at a
// session's start in the background: its settings.json has the entry, and
// every one there has asyncRewake. One without it, a hand edit, would hold
// the start for as long as a waiter waits.
func WaiterAtStart(dir string) bool {
	obj, _, _, err := readObject(dir, filepath.Join(dir, ".claude", "settings.json"))
	if err != nil {
		return false
	}
	var hooks struct {
		SessionStart []struct {
			Hooks []struct {
				hookCommand
				AsyncRewake bool `json:"asyncRewake"`
			} `json:"hooks"`
		}
	}
	if json.Unmarshal(obj["hooks"], &hooks) != nil {
		return false
	}
	found := false
	for _, e := range hooks.SessionStart {
		for _, h := range e.Hooks {
			if h.Type != "command" || h.Command != guardedWaiterCommand {
				continue
			}
			if !h.AsyncRewake {
				return false
			}
			found = true
		}
	}
	return found
}

// WaiterFloor is the Claude Code version the waiter was observed on. The
// client documents no first version of asyncRewake, so this is an observed
// floor: below it the entries are not written.
const WaiterFloor = "2.1.286"

func waiterEntry(event string) map[string]any {
	h := map[string]any{"type": "command", "command": guardedWaiterCommand}
	if slices.Contains(waiterArming, event) {
		h["asyncRewake"] = true
		h["timeout"] = waiterTimeout
	}
	return map[string]any{"hooks": []map[string]any{h}}
}

// isWaiterEntry reports an entry whose one hook runs the waiter's command.
func isWaiterEntry(e hookEntry) bool {
	return len(e.Hooks) == 1 && e.Hooks[0].Type == "command" && e.Hooks[0].Command == guardedWaiterCommand
}

// ClaudeVersion is the version `claude --version` prints, or "" when
// claude is not on PATH or its answer cannot be read in 5 seconds. Tests
// replace it, so they never run a real client.
var ClaudeVersion = claudeVersion

func claudeVersion() string {
	p, err := exec.LookPath("claude")
	if err != nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	raw, err := exec.CommandContext(ctx, p, "--version").Output()
	if err != nil {
		return ""
	}
	return versionRE.FindString(string(raw))
}

// versionAtLeast compares dotted versions number by number; a missing
// part counts as 0.
func versionAtLeast(v, floor string) bool {
	a, b := strings.Split(v, "."), strings.Split(floor, ".")
	for i := range max(len(a), len(b)) {
		x, y := 0, 0
		if i < len(a) {
			x, _ = strconv.Atoi(a[i])
		}
		if i < len(b) {
			y, _ = strconv.Atoi(b[i])
		}
		if x != y {
			return x > y
		}
	}
	return true
}

// MessageWiring is what the checkout at dir lacks for a Claude Code session
// there to get messages by itself, to be woken and to answer: the delivery
// hook, the waiter's hook and the MCP registration, as `aimem wire --check`
// reads them. It changes nothing.
func MessageWiring(dir string) []Finding {
	settings := filepath.Join(dir, ".claude", "settings.json")
	var out []Finding
	for _, f := range []Finding{checkDeliverHooks(dir, settings, false), checkWaiterHooks(dir, settings, false), checkMCPJSON(dir, filepath.Join(dir, ".mcp.json"), false)} {
		if f.Level != "ok" {
			out = append(out, f)
		}
	}
	return out
}

// checkWaiterHooks verifies the message waiter's hooks in Claude Code's
// settings.json and adds what is missing, when the Claude Code on PATH is
// at least WaiterFloor. The hook does nothing in a checkout that
// configures no name, or for a name whose waking is off beyond one open
// request.
func checkWaiterHooks(root, path string, repair bool) Finding {
	rel := relName(path)
	obj, mode, _, err := readObject(root, path)
	if err != nil {
		return Finding{File: rel, Level: "fail", Detail: "unreadable: " + err.Error(), Fix: "repair the file by hand; nothing was written"}
	}
	hooks := object{}
	if raw, ok := obj["hooks"]; ok {
		if json.Unmarshal(raw, &hooks) != nil || hooks == nil {
			return Finding{File: rel, Level: "fail", Detail: "hooks is not a JSON object", Fix: "repair the file by hand; nothing was written"}
		}
	}
	var missing []string
	for _, ev := range waiterEvents {
		var entries []hookEntry
		if raw, ok := hooks[ev]; ok && json.Unmarshal(raw, &entries) != nil {
			return Finding{File: rel, Level: "fail", Detail: "hooks." + ev + " is not an array", Fix: "repair the file by hand; nothing was written"}
		}
		if !slices.ContainsFunc(entries, isWaiterEntry) {
			missing = append(missing, ev)
		}
	}
	if len(missing) == 0 {
		return Finding{File: rel, Level: "ok", Detail: "Claude Code message waiter hooks present"}
	}
	v := ClaudeVersion()
	switch {
	case v == "":
		return Finding{File: rel, Level: "warn", Detail: "Claude Code message waiter not added: `claude` is not on PATH or its version cannot be read; the waiter was observed on Claude Code " + WaiterFloor, Fix: "install or upgrade Claude Code, then run `aimem wire` again"}
	case !versionAtLeast(v, WaiterFloor):
		return Finding{File: rel, Level: "warn", Detail: "Claude Code message waiter not added: Claude Code " + v + " is older than " + WaiterFloor + ", the version the waiter was observed on", Fix: "upgrade Claude Code, then run `aimem wire` again"}
	}
	if !repair {
		return Finding{File: rel, Level: "warn", Detail: "Claude Code message waiter hook missing at " + strings.Join(missing, ", "), Fix: "run without --no-repair to add it"}
	}
	for _, ev := range missing {
		var list []json.RawMessage
		if raw, ok := hooks[ev]; ok {
			json.Unmarshal(raw, &list)
		}
		entry, _ := marshalPlain(waiterEntry(ev), "")
		list = append(list, entry)
		hooks[ev] = rawPlain(list)
	}
	obj["hooks"] = rawPlain(hooks)
	if err := writeObject(root, path, obj, mode); err != nil {
		return Finding{File: rel, Level: "fail", Detail: "cannot write: " + err.Error()}
	}
	return Finding{File: rel, Level: "ok", Detail: "Claude Code message waiter hook added at " + strings.Join(missing, ", "), Repaired: true}
}
