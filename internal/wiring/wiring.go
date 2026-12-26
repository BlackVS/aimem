// Package wiring checks, and repairs where aimem owns the entry, the files
// that connect a project checkout to the agent clients: the SessionStart
// handoff hooks for Claude Code and Codex, the MCP registrations for Claude
// Code and OpenCode, the OpenCode instructions, and the handoff file. It
// writes the same shapes the installers write, adds only what is missing,
// never replaces an entry that differs, and never touches a key it does
// not own. It also reports which clients are on PATH and where each one
// finds a required skill.
package wiring

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"aimem/internal/confine"
	"aimem/internal/ident"
)

// Finding is one verified fact about one file or client. Level is ok,
// warn or fail; Repaired says the fact holds because this run made it so.
type Finding struct {
	File     string `json:"file"`
	Level    string `json:"level"`
	Detail   string `json:"detail"`
	Fix      string `json:"fix,omitempty"`
	Repaired bool   `json:"repaired,omitempty"`
}

// Client is an agent client found on PATH.
type Client struct {
	Name    string `json:"name"`
	Path    string `json:"path"`
	Version string `json:"version"`
}

// SkillStatus is where one required skill was found for one client, or
// that it was not.
type SkillStatus struct {
	Skill  string `json:"skill"`
	Client string `json:"client"`
	Path   string `json:"path,omitempty"` // empty when not found
	Fix    string `json:"fix,omitempty"`
}

// Report is the outcome of one Check.
type Report struct {
	Findings []Finding     `json:"findings"`
	Clients  []Client      `json:"clients"`
	Skills   []SkillStatus `json:"skills,omitempty"`
}

// Failed reports whether any finding blocks.
func (r Report) Failed() bool {
	for _, f := range r.Findings {
		if f.Level == "fail" {
			return true
		}
	}
	return false
}

// Options control one Check.
type Options struct {
	Repair                bool     // add missing aimem entries; false reports only
	AllowProjectStopHooks bool     // do not fail on project-level Stop/StopFailure/PreCompact hooks
	RequiredSkills        []string // skills the selected process requires
	Home                  string   // user home for user-level skill locations; "" skips them
	ClientVersions        bool     // run `<client> --version` (bounded) for detected clients
	Commands              bool     // also install or refresh the /join_team entry points (report only when Repair is false)
}

// sessionStartMarkers are the two spellings the installers write for the
// handoff hook; either one satisfies the check.
var sessionStartMarkers = []string{"aimem session-start", "SESSION-STATE.md"}

// sessionStartCommand is the bare spelling Codex gets: Codex splits a hook
// command on spaces and runs it without a shell, so it cannot be guarded,
// and a collaborator without aimem sees one non-fatal hook failure line.
const sessionStartCommand = "aimem session-start"

// guardedSessionStartCommand is the spelling Claude Code gets. Claude Code
// runs hook commands through sh on every platform (Git Bash on Windows), so
// a collaborator without aimem gets no hook error.
const guardedSessionStartCommand = "command -v aimem >/dev/null 2>&1 && aimem session-start || true"

// handoffHookCommand is the command a new SessionStart hook runs for client.
func handoffHookCommand(client string) string {
	if client == "Claude Code" {
		return guardedSessionStartCommand
	}
	return sessionStartCommand
}

// stopHooks at project level journal every turn twice (they belong to the
// user-level install). The message delivery's own Stop entry journals
// nothing and is not one of them.
var stopHooks = []string{"Stop", "StopFailure", "PreCompact"}

// guardedDeliverCommand is the delivery hook as Claude Code gets it,
// guarded like the handoff hook.
const guardedDeliverCommand = "command -v aimem >/dev/null 2>&1 && aimem deliver || true"

// deliverEvents are the points of delivery (docs/DESIGN-agent-messaging.md,
// section 5): a session's start, a new prompt and the end of a turn; and
// the session's end, where the same command releases the session's claim
// of the name (docs/MESSAGES.md, "The claim and the session link").
var deliverEvents = []string{"SessionStart", "UserPromptSubmit", "Stop", "SessionEnd"}

const handoffTemplate = `# Session State

Updated: (date) | branch: (branch) | HEAD: (sha) | by: (client/session)

## Objective

(current objective)

## Next actions (ready)

1. (first action)

## Pick up here

(one line)
`

// Check inspects the checkout at dir.
func Check(dir string, o Options) Report {
	var r Report
	r.Findings = append(r.Findings, checkHandoff(dir, o.Repair))
	r.Findings = append(r.Findings, checkHooks(dir, filepath.Join(dir, ".claude", "settings.json"), "Claude Code", o)...)
	r.Findings = append(r.Findings, checkDeliverHooks(dir, filepath.Join(dir, ".claude", "settings.json"), o.Repair))
	r.Findings = append(r.Findings, checkStepHook(dir, filepath.Join(dir, ".claude", "settings.json"), o.Repair))
	r.Findings = append(r.Findings, checkWaiterHooks(dir, filepath.Join(dir, ".claude", "settings.json"), o.Repair))
	r.Findings = append(r.Findings, checkHooks(dir, filepath.Join(dir, ".codex", "hooks.json"), "Codex", o)...)
	r.Findings = append(r.Findings, checkMCPJSON(dir, filepath.Join(dir, ".mcp.json"), o.Repair))
	r.Findings = append(r.Findings, checkOpenCode(dir, filepath.Join(dir, "opencode.json"), o.Repair)...)
	if o.Commands {
		r.Findings = append(r.Findings, InstallCommands(dir, o.Home, o.Repair)...)
	}
	r.Clients = detectClients(o.ClientVersions)
	r.Skills = skillReport(dir, o.Home, r.Clients, o.RequiredSkills)
	return r
}

func checkHandoff(dir string, repair bool) Finding {
	path := filepath.Join(dir, "docs", "SESSION-STATE.md")
	rel := "docs/SESSION-STATE.md"
	// os.Stat follows a link, so a handoff reached through one would read
	// as present while the checkpoint publisher refuses it every time.
	// Any other error falls through to the checks below, as before.
	if err := confine.Check(dir, path); errors.Is(err, confine.ErrLink) {
		return Finding{File: rel, Level: "fail", Detail: "the handoff is not published: " + err.Error(),
			Fix: "replace the link with a real directory and file; aimem never reads or writes through a link"}
	}
	if fi, err := os.Stat(path); err == nil && fi.Mode().IsRegular() {
		return Finding{File: rel, Level: "ok", Detail: "handoff file present"}
	}
	// A checkout that binds the handoff to another file keeps it there: a
	// template at the default path would bind first and strand that file.
	for _, d := range ident.ProjectDocs(dir) {
		if d != rel && ident.DocName(d) == ident.DocName(rel) {
			return Finding{File: d, Level: "ok", Detail: "handoff bound to " + d + " in .aimem.json"}
		}
	}
	if !repair {
		return Finding{File: rel, Level: "warn", Detail: "handoff file missing", Fix: "run without --no-repair to create the template"}
	}
	if err := writeAtomic(dir, path, []byte(handoffTemplate), 0o644); err != nil {
		return Finding{File: rel, Level: "fail", Detail: "cannot write the template: " + err.Error()}
	}
	return Finding{File: rel, Level: "ok", Detail: "handoff template created", Repaired: true}
}

// object is one JSON object with its members kept as raw text, so a
// repair rewrites only the members it adds and leaves the rest as they
// were (member order follows the key order on output).
type object map[string]json.RawMessage

// readObject parses path, a file inside the checkout at root, as a JSON
// object. A missing file is an empty object; a BOM is tolerated; anything
// that is not an object is an error and is never overwritten. A path
// reached through a link below root is refused (package confine).
func readObject(root, path string) (object, os.FileMode, bool, error) {
	raw, err := confine.ReadFile(root, path)
	if errors.Is(err, os.ErrNotExist) {
		return object{}, 0o644, false, nil
	}
	if err != nil {
		return nil, 0, false, err
	}
	fi, err := os.Stat(path)
	if err != nil {
		return nil, 0, false, err
	}
	raw = bytes.TrimPrefix(raw, []byte("\xef\xbb\xbf"))
	if len(bytes.TrimSpace(raw)) == 0 {
		return object{}, fi.Mode().Perm(), true, nil
	}
	var o object
	if err := json.Unmarshal(raw, &o); err != nil || o == nil {
		return nil, fi.Mode().Perm(), true, errors.New("not a JSON object")
	}
	return o, fi.Mode().Perm(), true, nil
}

// writeObject writes o indented, with &, < and > as themselves: a hook
// command such as `a >/dev/null 2>&1 && b` stays readable in the file.
func writeObject(root, path string, o object, mode os.FileMode) error {
	out, err := marshalPlain(o, "  ")
	if err != nil {
		return err
	}
	return writeAtomic(root, path, out, mode)
}

// rawPlain is a member value for an object, encoded the way writeObject
// encodes: re-encoded with json.Marshal, the user's && and > would land
// in the file as JSON escapes.
func rawPlain(v any) json.RawMessage {
	b, _ := marshalPlain(v, "")
	return bytes.TrimSuffix(b, []byte{'\n'})
}

// marshalPlain is json.MarshalIndent without HTML escaping, ending in a
// newline; indent "" gives one compact line.
func marshalPlain(v any, indent string) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", indent)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// writeAtomic replaces path, creating its directory, through a temporary
// file and a rename. A path inside a checkout is written only when no link
// below root leads to it; an empty root (a file in the user's own home,
// where linked dotfiles are normal) writes without that check.
func writeAtomic(root, path string, data []byte, mode os.FileMode) error {
	if root == "" {
		root = path
	}
	return confine.WriteFile(root, path, data, mode)
}

// hookEntry is the shape both clients use inside hooks.<Event>.
type hookEntry struct {
	Hooks []hookCommand `json:"hooks"`
}

type hookCommand struct {
	Type    string `json:"type"`
	Command string `json:"command"`
}

// checkHooks verifies the SessionStart handoff hook in a Claude Code
// settings.json or a Codex hooks.json, and refuses project-level
// checkpoint hooks.
func checkHooks(root, path, client string, o Options) []Finding {
	rel := relName(path)
	obj, mode, _, err := readObject(root, path)
	if err != nil {
		return []Finding{{File: rel, Level: "fail", Detail: "unreadable: " + err.Error(), Fix: "repair the file by hand; nothing was written"}}
	}
	var hooks object
	if raw, ok := obj["hooks"]; ok {
		if json.Unmarshal(raw, &hooks) != nil || hooks == nil {
			return []Finding{{File: rel, Level: "fail", Detail: "hooks is not a JSON object", Fix: "repair the file by hand; nothing was written"}}
		}
	} else {
		hooks = object{}
	}
	var out []Finding
	var present []string
	for _, ev := range stopHooks {
		raw, ok := hooks[ev]
		if !ok {
			continue
		}
		// Decoded, not text-matched: `[ ]`, a multi-line empty array and
		// null hold no hook. The delivery's and the waiter's entries
		// journal nothing.
		var list []hookEntry
		if json.Unmarshal(raw, &list) != nil || slices.ContainsFunc(list, func(e hookEntry) bool { return ev != "Stop" || !isDeliverEntry(e) && !isWaiterEntry(e) }) {
			present = append(present, ev)
		}
	}
	if len(present) > 0 {
		level := "fail"
		fix := "move these hooks to the user-level install (they are registered there already) or re-run with --allow-project-stop-hooks"
		if o.AllowProjectStopHooks {
			level, fix = "warn", ""
		}
		out = append(out, Finding{File: rel, Level: level, Detail: client + " project-level " + strings.Join(present, ", ") + " hook(s) would journal every turn twice", Fix: fix})
	}
	var entries []hookEntry
	if raw, ok := hooks["SessionStart"]; ok {
		if json.Unmarshal(raw, &entries) != nil {
			return append(out, Finding{File: rel, Level: "fail", Detail: "hooks.SessionStart is not an array", Fix: "repair the file by hand; nothing was written"})
		}
	}
	if hasHandoffHook(entries) {
		return append(out, Finding{File: rel, Level: "ok", Detail: client + " SessionStart handoff hook present"})
	}
	if !o.Repair {
		return append(out, Finding{File: rel, Level: "warn", Detail: client + " SessionStart handoff hook missing", Fix: "run without --no-repair to add it"})
	}
	var list []json.RawMessage
	if raw, ok := hooks["SessionStart"]; ok {
		json.Unmarshal(raw, &list)
	}
	entry, _ := marshalPlain(map[string]any{"hooks": []map[string]any{{"type": "command", "command": handoffHookCommand(client), "timeout": 10, "statusMessage": "Loading session handoff"}}}, "")
	list = append(list, entry)
	hooks["SessionStart"] = rawPlain(list)
	obj["hooks"] = rawPlain(hooks)
	if err := writeObject(root, path, obj, mode); err != nil {
		return append(out, Finding{File: rel, Level: "fail", Detail: "cannot write: " + err.Error()})
	}
	return append(out, Finding{File: rel, Level: "ok", Detail: client + " SessionStart handoff hook added", Repaired: true})
}

// hasHandoffHook reports whether any hook command carries one of the
// installer spellings of the handoff hook.
func hasHandoffHook(entries []hookEntry) bool {
	for _, e := range entries {
		for _, h := range e.Hooks {
			if strings.Contains(h.Command, sessionStartMarkers[0]) || strings.Contains(h.Command, sessionStartMarkers[1]) {
				return true
			}
		}
	}
	return false
}

// isDeliverEntry reports an entry that is exactly what the wiring writes
// for the delivery: one hook, of type command, with the guarded command.
// Any other spelling, argument, chained command or second hook is not.
func isDeliverEntry(e hookEntry) bool {
	return len(e.Hooks) == 1 && isDeliverHook(e.Hooks[0])
}

func isDeliverHook(h hookCommand) bool {
	return h.Type == "command" && h.Command == guardedDeliverCommand
}

func deliverEntry(timeout int) map[string]any {
	return map[string]any{"hooks": []map[string]any{{"type": "command", "command": guardedDeliverCommand, "timeout": timeout}}}
}

// checkDeliverHooks verifies the message delivery hook in Claude Code's
// settings.json at its four points and adds what is missing. The hook
// prints nothing in a checkout that configures no name.
func checkDeliverHooks(root, path string, repair bool) Finding {
	return checkMessageHooks(root, path, repair, messageHooks{what: "delivery", events: deliverEvents, is: isDeliverEntry,
		entry: func(string) map[string]any { return deliverEntry(10) }})
}

// StepFloor is the Claude Code version PostToolBatch was observed on. A
// version that does not know the event warns of it at each start, so below
// this the entry is not written: a critical message then comes at the end
// of the turn.
const StepFloor = "2.1.358"

// checkStepHook is checkDeliverHooks for the delivery after a tool call. Its
// timeout is above the hook's own limit of a second.
func checkStepHook(root, path string, repair bool) Finding {
	return checkMessageHooks(root, path, repair, messageHooks{what: "step", events: []string{"PostToolBatch"}, floor: StepFloor, is: isDeliverEntry,
		entry: func(string) map[string]any { return deliverEntry(5) }})
}

// messageHooks is one kind of the messages' hooks in Claude Code's
// settings.json: at which events, how aimem's own entry is known, what a new
// one is, and the lowest client version it is written for ("" for any).
type messageHooks struct {
	what   string
	events []string
	floor  string
	is     func(hookEntry) bool
	entry  func(event string) map[string]any
}

// checkMessageHooks finds the events without the entry and, with repair,
// adds it there after the entries already present.
func checkMessageHooks(root, path string, repair bool, h messageHooks) Finding {
	rel, what := relName(path), "Claude Code message "+h.what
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
	for _, ev := range h.events {
		var entries []hookEntry
		if raw, ok := hooks[ev]; ok && json.Unmarshal(raw, &entries) != nil {
			return Finding{File: rel, Level: "fail", Detail: "hooks." + ev + " is not an array", Fix: "repair the file by hand; nothing was written"}
		}
		if !slices.ContainsFunc(entries, h.is) {
			missing = append(missing, ev)
		}
	}
	if len(missing) == 0 {
		return Finding{File: rel, Level: "ok", Detail: what + " hooks present"}
	}
	if h.floor != "" {
		v := ClaudeVersion()
		switch {
		case v == "":
			return Finding{File: rel, Level: "warn", Detail: what + " not added: `claude` is not on PATH or its version cannot be read; the " + h.what + " was observed on Claude Code " + h.floor, Fix: "install or upgrade Claude Code, then run `aimem wire` again"}
		case !versionAtLeast(v, h.floor):
			return Finding{File: rel, Level: "warn", Detail: what + " not added: Claude Code " + v + " is older than " + h.floor + ", the version the " + h.what + " was observed on", Fix: "upgrade Claude Code, then run `aimem wire` again"}
		}
	}
	if !repair {
		return Finding{File: rel, Level: "warn", Detail: what + " hook missing at " + strings.Join(missing, ", "), Fix: "run without --no-repair to add it"}
	}
	for _, ev := range missing {
		var list []json.RawMessage
		if raw, ok := hooks[ev]; ok {
			json.Unmarshal(raw, &list)
		}
		entry, _ := marshalPlain(h.entry(ev), "")
		list = append(list, entry)
		hooks[ev] = rawPlain(list)
	}
	obj["hooks"] = rawPlain(hooks)
	if err := writeObject(root, path, obj, mode); err != nil {
		return Finding{File: rel, Level: "fail", Detail: "cannot write: " + err.Error()}
	}
	return Finding{File: rel, Level: "ok", Detail: what + " hook added at " + strings.Join(missing, ", "), Repaired: true}
}

// checkMCPJSON verifies mcpServers.aimem in Claude Code's .mcp.json.
func checkMCPJSON(root, path string, repair bool) Finding {
	rel := relName(path)
	obj, mode, _, err := readObject(root, path)
	if err != nil {
		return Finding{File: rel, Level: "fail", Detail: "unreadable: " + err.Error(), Fix: "repair the file by hand; nothing was written"}
	}
	servers := object{}
	if raw, ok := obj["mcpServers"]; ok {
		if json.Unmarshal(raw, &servers) != nil || servers == nil {
			return Finding{File: rel, Level: "fail", Detail: "mcpServers is not a JSON object", Fix: "repair the file by hand; nothing was written"}
		}
	}
	want := map[string]any{"command": "aimem", "args": []string{"mcp"}}
	if raw, ok := servers["aimem"]; ok {
		if sameJSON(raw, want) {
			return Finding{File: rel, Level: "ok", Detail: "Claude Code MCP registration present"}
		}
		return Finding{File: rel, Level: "warn", Detail: "mcpServers.aimem differs from the installed shape; left as is", Fix: `expected {"command":"aimem","args":["mcp"]}`}
	}
	if !repair {
		return Finding{File: rel, Level: "warn", Detail: "Claude Code MCP registration missing", Fix: "run without --no-repair to add it"}
	}
	servers["aimem"] = rawPlain(want)
	obj["mcpServers"] = rawPlain(servers)
	if err := writeObject(root, path, obj, mode); err != nil {
		return Finding{File: rel, Level: "fail", Detail: "cannot write: " + err.Error()}
	}
	return Finding{File: rel, Level: "ok", Detail: "Claude Code MCP registration added", Repaired: true}
}

// checkOpenCode verifies opencode.json: the handoff in instructions and
// mcp.aimem. $schema is added with the registration when the file is new.
func checkOpenCode(root, path string, repair bool) []Finding {
	rel := relName(path)
	obj, mode, existed, err := readObject(root, path)
	if err != nil {
		return []Finding{{File: rel, Level: "fail", Detail: "unreadable: " + err.Error(), Fix: "repair the file by hand; nothing was written"}}
	}
	// Both members are validated before any finding is drafted, so a claim
	// of repair is made only for a write that then happens.
	var instructions []string
	if raw, ok := obj["instructions"]; ok {
		if json.Unmarshal(raw, &instructions) != nil {
			return []Finding{{File: rel, Level: "fail", Detail: "instructions is not an array of strings", Fix: "repair the file by hand; nothing was written"}}
		}
	}
	mcp := object{}
	if raw, ok := obj["mcp"]; ok {
		if json.Unmarshal(raw, &mcp) != nil || mcp == nil {
			return []Finding{{File: rel, Level: "fail", Detail: "mcp is not a JSON object", Fix: "repair the file by hand; nothing was written"}}
		}
	}
	var out []Finding
	changed := false
	hasHandoff := false
	for _, i := range instructions {
		if i == "docs/SESSION-STATE.md" {
			hasHandoff = true
		}
	}
	switch {
	case hasHandoff:
		out = append(out, Finding{File: rel, Level: "ok", Detail: "OpenCode handoff instruction present"})
	case !repair:
		out = append(out, Finding{File: rel, Level: "warn", Detail: "OpenCode handoff instruction missing", Fix: "run without --no-repair to add it"})
	default:
		instructions = append(instructions, "docs/SESSION-STATE.md")
		obj["instructions"] = rawPlain(instructions)
		changed = true
		out = append(out, Finding{File: rel, Level: "ok", Detail: "OpenCode handoff instruction added", Repaired: true})
	}
	want := map[string]any{"type": "local", "command": []string{"aimem", "mcp"}, "enabled": true}
	switch raw, ok := mcp["aimem"]; {
	case ok && sameJSON(raw, want):
		out = append(out, Finding{File: rel, Level: "ok", Detail: "OpenCode MCP registration present"})
	case ok:
		out = append(out, Finding{File: rel, Level: "warn", Detail: "mcp.aimem differs from the installed shape; left as is", Fix: `expected {"type":"local","command":["aimem","mcp"],"enabled":true}`})
	case !repair:
		out = append(out, Finding{File: rel, Level: "warn", Detail: "OpenCode MCP registration missing", Fix: "run without --no-repair to add it"})
	default:
		mcp["aimem"] = rawPlain(want)
		obj["mcp"] = rawPlain(mcp)
		changed = true
		out = append(out, Finding{File: rel, Level: "ok", Detail: "OpenCode MCP registration added", Repaired: true})
	}
	if changed {
		if _, ok := obj["$schema"]; !ok && !existed {
			obj["$schema"] = rawPlain("https://opencode.ai/config.json")
		}
		if err := writeObject(root, path, obj, mode); err != nil {
			// Nothing landed: no repair happened, whatever was drafted above.
			return []Finding{{File: rel, Level: "fail", Detail: "cannot write: " + err.Error(), Fix: "make the file writable and re-run; nothing was changed"}}
		}
	}
	return out
}

// sameJSON compares decoded JSON values structurally: a string "[mcp]" is
// not the array ["mcp"], and "true" is not true.
func sameJSON(raw json.RawMessage, want any) bool {
	var a, b any
	wb, _ := json.Marshal(want)
	return json.Unmarshal(raw, &a) == nil && json.Unmarshal(wb, &b) == nil && reflect.DeepEqual(a, b)
}

func relName(path string) string {
	parts := strings.Split(filepath.ToSlash(path), "/")
	if len(parts) >= 2 && strings.HasPrefix(parts[len(parts)-2], ".") {
		return parts[len(parts)-2] + "/" + parts[len(parts)-1]
	}
	return parts[len(parts)-1]
}

// clientNames are the agent clients this checker knows, in report order.
var clientNames = []string{"claude", "codex", "opencode"}

// DetectClients reports the agent clients on PATH, without their versions.
func DetectClients() []Client { return detectClients(false) }

// InstallDir is the directory `aimem skills install` writes a client's
// skills to, the same the aiskills installers use: the project checkout's
// (default) or the user's. The second value is false for a client it
// does not know.
func InstallDir(dir, home, client string, user bool) (string, bool) {
	project := map[string][]string{
		"claude":    {".claude", "skills"},
		"codex":     {".agents", "skills"},
		"opencode":  {".opencode", "skills"},
		"openhands": {".openhands", "skills"},
	}
	userDirs := map[string][]string{
		"claude":    {".claude", "skills"},
		"codex":     {".agents", "skills"},
		"opencode":  {".config", "opencode", "skills"},
		"openhands": {".openhands", "skills"},
	}
	rel, ok := project[client]
	base := dir
	if user {
		rel, ok = userDirs[client]
		base = home
	}
	if !ok || base == "" {
		return "", false
	}
	return filepath.Join(append([]string{base}, rel...)...), true
}

// InstallClients lists the clients InstallDir knows, in report order.
var InstallClients = []string{"claude", "codex", "opencode", "openhands"}

var versionRE = regexp.MustCompile(`\d+\.\d+(\.\d+)?`)

func detectClients(versions bool) []Client {
	var out []Client
	for _, name := range clientNames {
		p, err := exec.LookPath(name)
		if err != nil {
			continue
		}
		c := Client{Name: name, Path: p, Version: "unknown"}
		if versions {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			raw, err := exec.CommandContext(ctx, p, "--version").Output()
			cancel()
			if err == nil {
				if m := versionRE.FindString(string(raw)); m != "" {
					c.Version = m
				}
			}
		}
		out = append(out, c)
	}
	return out
}

// skillDirs lists, per client, where it reads skills from: project
// locations first, then user-level ones when home is known.
func skillDirs(dir, home, client string) []string {
	var dirs []string
	switch client {
	case "claude":
		dirs = append(dirs, filepath.Join(dir, ".claude", "skills"))
		if home != "" {
			dirs = append(dirs, filepath.Join(home, ".claude", "skills"))
		}
	case "codex":
		dirs = append(dirs, filepath.Join(dir, ".agents", "skills"))
		if home != "" {
			dirs = append(dirs, filepath.Join(home, ".agents", "skills"), filepath.Join(home, ".codex", "skills"))
		}
	case "opencode":
		dirs = append(dirs, filepath.Join(dir, ".claude", "skills"), filepath.Join(dir, ".opencode", "skills"), filepath.Join(dir, ".agents", "skills"))
		if home != "" {
			dirs = append(dirs, filepath.Join(home, ".config", "opencode", "skills"), filepath.Join(home, ".claude", "skills"))
		}
	}
	return dirs
}

var skillRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)

// Skills looks for each required skill (a directory holding SKILL.md) in
// every given client's locations; the caller decides the clients and the
// skills (the selected process names them after the hub is reached).
func Skills(dir, home string, clients []Client, required []string) []SkillStatus {
	return skillReport(dir, home, clients, required)
}

// skillReport looks for each required skill (a directory holding SKILL.md)
// in every detected client's locations.
func skillReport(dir, home string, clients []Client, required []string) []SkillStatus {
	var out []SkillStatus
	names := append([]string(nil), required...)
	sort.Strings(names)
	for _, skill := range names {
		for _, c := range clients {
			st := SkillStatus{Skill: skill, Client: c.Name}
			if skillRE.MatchString(skill) {
				for _, d := range skillDirs(dir, home, c.Name) {
					if fi, err := os.Stat(filepath.Join(d, skill, "SKILL.md")); err == nil && fi.Mode().IsRegular() {
						st.Path = filepath.Join(d, skill)
						break
					}
				}
			}
			if st.Path == "" {
				dirs := skillDirs(dir, home, c.Name)
				st.Fix = "run `aimem skills install` in the checkout (it writes the skill under " + strings.Join(dirs[:1], "") + ", which " + c.Name + " reads)"
			}
			out = append(out, st)
		}
	}
	return out
}
