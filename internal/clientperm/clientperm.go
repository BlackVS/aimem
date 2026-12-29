// Package clientperm reads and changes whether an agent client lets a
// session call aimem's message tools, send and find, without asking a
// person. A woken turn has no person present, so without that permission
// it cannot send its reply (docs/MESSAGES.md, "Letting a woken session
// reply").
//
// It writes only rules the client documents, in the person's user-level
// file the client documents: an allow rule per tool in Claude Code's
// settings.json, and a per-tool approval table in Codex's config.toml.
// OpenCode allows the tools by default, so nothing is written for it.
// Every write is atomic, keeps every entry it did not write, and is
// recorded, so that Revoke removes exactly what Allow wrote and nothing a
// person added. A file that does not parse, has an unexpected shape or is
// read-only is left untouched and reported.
package clientperm

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"time"

	"aimem/internal/confine"
)

// Tools are aimem's message tools, the only tools this package allows.
var Tools = []string{"send", "find"}

// Clients this package knows, in report order. Writable are the ones it
// writes to; OpenCode is reported only.
var (
	Clients  = []string{"claude", "codex", "opencode"}
	Writable = []string{"claude", "codex"}
)

// Title is a client's name as a person reads it.
func Title(client string) string {
	switch client {
	case "claude":
		return "Claude Code"
	case "codex":
		return "Codex"
	case "opencode":
		return "OpenCode"
	}
	return client
}

// The states of one tool in one client.
const (
	StateAimem  = "allowed by aimem"          // the entry aimem wrote
	StateOwn    = "allowed by your own entry" // a person's entry allows it
	StateOwnWin = "your own rule applies"     // a person's rule asks, denies or sets another mode
	// StateBoth: aimem's entry allows it, and so does one of the person's;
	// revoke removes aimem's, and the person's still allows the tool.
	StateBoth   = "allowed by aimem and by your own entry"
	StateNotSet = "not allowed" // nothing allows it: the client asks a person, or refuses where nobody can answer
)

// ToolState is one tool's state in one client.
type ToolState struct {
	Tool   string `json:"tool"`
	State  string `json:"state"`
	Detail string `json:"detail,omitempty"`
}

// ClientState is what one client lets a session do with the tools.
type ClientState struct {
	Client     string      `json:"client"`
	File       string      `json:"file,omitempty"`
	Tools      []ToolState `json:"tools,omitempty"`
	Problem    string      `json:"problem,omitempty"` // the file cannot be read or changed
	Note       string      `json:"note,omitempty"`
	Answer     string      `json:"answer,omitempty"` // yes or no, as recorded
	AnsweredAt string      `json:"answered_at,omitempty"`
}

// Allowed reports whether every tool runs without a question.
func (c ClientState) Allowed() bool {
	if c.Problem != "" || len(c.Tools) == 0 {
		return false
	}
	for _, t := range c.Tools {
		if t.State != StateAimem && t.State != StateOwn && t.State != StateBoth {
			return false
		}
	}
	return true
}

// ByAimem reports whether any tool is allowed by an entry aimem wrote.
func (c ClientState) ByAimem() bool {
	for _, t := range c.Tools {
		if t.State == StateAimem || t.State == StateBoth {
			return true
		}
	}
	return false
}

// Paths are the files this package reads and writes.
type Paths struct {
	ClaudeSettings string // Claude Code's user settings.json
	CodexConfig    string // Codex's user config.toml
	Record         string // aimem's record of the answers and the entries it wrote
}

// DefaultPaths are the files the installers use: AIMEM_CLAUDE_SETTINGS
// and AIMEM_CODEX_HOME override the user-level defaults, as they do for
// install.sh and install.ps1.
func DefaultPaths(home, stateRoot string, getenv func(string) string) Paths {
	p := Paths{
		ClaudeSettings: filepath.Join(home, ".claude", "settings.json"),
		CodexConfig:    filepath.Join(home, ".codex", "config.toml"),
		Record:         filepath.Join(stateRoot, "client-permissions.json"),
	}
	if v := getenv("AIMEM_CLAUDE_SETTINGS"); v != "" {
		p.ClaudeSettings = v
	}
	if v := getenv("AIMEM_CODEX_HOME"); v != "" {
		p.CodexConfig = filepath.Join(v, "config.toml")
	}
	return p
}

// Entry is the record of one client: the operator's answer and exactly
// what aimem wrote, which is all that Revoke removes.
type Entry struct {
	Answer string `json:"answer"` // yes or no
	At     string `json:"at"`
	File   string `json:"file,omitempty"`
	// Wrote lists what aimem added: Claude Code's rule strings, or the
	// Codex tools whose tables it appended.
	Wrote []string `json:"wrote,omitempty"`
	// Claude Code: the keys aimem created ("permissions",
	// "permissions.allow"), and what the file was before aimem created
	// or filled it ("absent" or "empty").
	Created []string `json:"created_keys,omitempty"`
	Prior   string   `json:"prior,omitempty"`
	// Codex: the exact text blocks aimem appended.
	Blocks []string `json:"blocks,omitempty"`
}

// Record is the file of answers, one entry per client.
type Record struct {
	Clients map[string]*Entry `json:"clients"`
}

// ReadRecord reads the record; a missing file is an empty record.
func ReadRecord(path string) (*Record, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return &Record{Clients: map[string]*Entry{}}, nil
	}
	if err != nil {
		return nil, err
	}
	var r Record
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, fmt.Errorf("%s: not aimem's record of permissions: %v", path, err)
	}
	if r.Clients == nil {
		r.Clients = map[string]*Entry{}
	}
	return &r, nil
}

func writeRecord(path string, r *Record) error {
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	return confine.WriteFile(path, path, append(b, '\n'), 0o600)
}

// Status reads every client's state.
func Status(p Paths) ([]ClientState, error) {
	rec, err := ReadRecord(p.Record)
	if err != nil {
		return nil, err
	}
	var out []ClientState
	for _, c := range Clients {
		out = append(out, state(p, c, rec.Clients[c]))
	}
	return out, nil
}

// State reads one client's state.
func State(p Paths, client string) (ClientState, error) {
	rec, err := ReadRecord(p.Record)
	if err != nil {
		return ClientState{}, err
	}
	return state(p, client, rec.Clients[client]), nil
}

const openCodeNote = "aimem writes nothing; OpenCode's default permissions allow aimem_send and aimem_find, " +
	"and a rule of your own that asks or denies them still applies"

func state(p Paths, client string, e *Entry) ClientState {
	var s ClientState
	switch client {
	case "claude":
		s = claudeState(p.ClaudeSettings, e)
	case "codex":
		s = codexState(p.CodexConfig, e)
	case "opencode":
		s = ClientState{Client: "opencode", Note: openCodeNote}
	default:
		s = ClientState{Client: client, Problem: "unknown client"}
	}
	if e != nil {
		s.Answer, s.AnsweredAt = e.Answer, e.At
	}
	return s
}

// Allow writes the entries that let a session call the tools without a
// question, where nothing allows them yet, and records the answer yes.
// It is idempotent: entries that already allow a tool, aimem's or a
// person's, are left as they are and nothing is written twice.
func Allow(p Paths, client string, now time.Time) (ClientState, error) {
	return change(p, client, now, true)
}

// Pending reports whether Allow would change anything for client, and the
// error it would fail with. It writes nothing.
func Pending(p Paths, client string) (bool, error) {
	rec, err := ReadRecord(p.Record)
	if err != nil {
		return false, err
	}
	old := rec.Clients[client]
	_, ed, err := planAllow(p, client, old)
	return ed != nil || old == nil || old.Answer != "yes", err
}

// Revoke removes exactly the entries aimem wrote for client and records
// the answer no. A person's entries stay.
func Revoke(p Paths, client string, now time.Time) (ClientState, error) {
	return change(p, client, now, false)
}

// Decline records the answer no without changing the client's files.
func Decline(p Paths, client string, now time.Time) error {
	rec, err := ReadRecord(p.Record)
	if err != nil {
		return err
	}
	e := rec.Clients[client]
	if e == nil {
		e = &Entry{}
		rec.Clients[client] = e
	}
	e.Answer, e.At = "no", now.UTC().Format(time.RFC3339)
	return writeRecord(p.Record, rec)
}

func change(p Paths, client string, now time.Time, allow bool) (ClientState, error) {
	if client == "opencode" {
		return state(p, client, nil), nil
	}
	if !slices.Contains(Writable, client) {
		return ClientState{}, fmt.Errorf("unknown client %q (claude, codex or opencode)", client)
	}
	rec, err := ReadRecord(p.Record)
	if err != nil {
		return ClientState{}, err
	}
	old := rec.Clients[client]
	plan := planRevoke
	if allow {
		plan = planAllow
	}
	e, ed, err := plan(p, client, old)
	if err != nil {
		return state(p, client, old), err
	}
	e.At = now.UTC().Format(time.RFC3339)
	if err := commit(p, client, rec, old, e, ed); err != nil {
		return state(p, client, old), err
	}
	return state(p, client, e), nil
}

// edit is a planned change of one client's file: the bytes to write, or
// remove to delete the file aimem created.
type edit struct {
	path   string
	data   []byte
	mode   fs.FileMode
	remove bool
}

func planAllow(p Paths, client string, old *Entry) (*Entry, *edit, error) {
	if client == "claude" {
		return claudeAllow(p.ClaudeSettings, old)
	}
	return codexAllow(p.CodexConfig, old)
}

func planRevoke(p Paths, client string, old *Entry) (*Entry, *edit, error) {
	if client == "claude" {
		return claudeRevoke(p.ClaudeSettings, old)
	}
	return codexRevoke(p.CodexConfig, old)
}

// commit writes the record and the client's file in the order that keeps
// Revoke able to find what Allow wrote: on allow the record first (an
// interruption then leaves a record of entries not yet written, which a
// later revoke finds absent and skips), on revoke the file first (an
// interruption then leaves a record of entries already gone). A failed
// file write after the record's puts the old record back.
func commit(p Paths, client string, rec *Record, old, e *Entry, ed *edit) error {
	rec.Clients[client] = e
	if e.Answer == "yes" {
		if err := writeRecord(p.Record, rec); err != nil {
			return err
		}
		if err := apply(ed); err != nil {
			if old == nil {
				delete(rec.Clients, client)
			} else {
				rec.Clients[client] = old
			}
			if rerr := writeRecord(p.Record, rec); rerr != nil {
				return fmt.Errorf("%v (and the record could not be put back: %v)", err, rerr)
			}
			return err
		}
		return nil
	}
	if err := apply(ed); err != nil {
		return err
	}
	return writeRecord(p.Record, rec)
}

func apply(ed *edit) error {
	if ed == nil {
		return nil
	}
	if ed.remove {
		return os.Remove(ed.path)
	}
	// A settings file that is a link (dotfiles kept in a repository) is
	// written where it leads: the rename would otherwise put a plain file
	// in the link's place.
	target := ed.path
	if real, err := filepath.EvalSymlinks(ed.path); err == nil {
		target = real
	}
	return confine.WriteFile(target, target, ed.data, ed.mode)
}

// Forget drops the record of client's answer, so that the next install
// asks again. The uninstall calls it after Revoke; it changes no file of
// the client.
func Forget(p Paths, client string) error {
	rec, err := ReadRecord(p.Record)
	if err != nil {
		return err
	}
	if _, ok := rec.Clients[client]; !ok {
		return nil
	}
	delete(rec.Clients, client)
	return writeRecord(p.Record, rec)
}

// readFile reads a client file for a change: absent is not an error; a
// file whose owner may not write it is refused, as the person's sign that
// it is not to be changed.
func readFile(path string) (raw []byte, mode fs.FileMode, absent bool, err error) {
	fi, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, 0o600, true, nil
	}
	if err != nil {
		return nil, 0, false, err
	}
	if !fi.Mode().IsRegular() {
		return nil, 0, false, fmt.Errorf("%s is not a regular file; left untouched", path)
	}
	raw, err = os.ReadFile(path)
	if err != nil {
		return nil, 0, false, err
	}
	return raw, fi.Mode().Perm(), false, nil
}

func readOnly(mode fs.FileMode) bool { return mode&0o200 == 0 }

func union(a, b []string) []string {
	out := slices.Clone(a)
	for _, s := range b {
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}
