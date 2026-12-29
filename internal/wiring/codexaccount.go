package wiring

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// CodexAccountHook is one hook the client install writes into the account's
// Codex hooks.json: the messages' delivery and the waiter.
type CodexAccountHook struct{ Event, Command string }

// CodexAccountHooks are all of them, as install.ps1 and install.sh write
// them; a test reads both scripts for the same list.
var CodexAccountHooks = []CodexAccountHook{
	{"SessionStart", "aimem deliver"},
	{"UserPromptSubmit", "aimem deliver"},
	{"Stop", "aimem deliver"},
	{"PostToolUse", "aimem deliver"},
	{"Stop", "aimem waiter"},
	{"SessionEnd", "aimem deliver"},
	{"SessionEnd", "aimem waiter"},
}

// MissingCodexHooks says which of the account's Codex hooks are not in
// codexHome's hooks.json, or that the file cannot be read; "" when all are.
// It writes nothing: only the install writes that file.
func MissingCodexHooks(codexHome string) string {
	path := filepath.Join(codexHome, "hooks.json")
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return path + " does not exist"
	}
	var f struct {
		Hooks map[string][]hookEntry `json:"hooks"`
	}
	if err == nil {
		err = json.Unmarshal([]byte(strings.TrimPrefix(string(raw), "\ufeff")), &f)
	}
	if err != nil {
		return fmt.Sprintf("%s cannot be read (%v)", path, err)
	}
	var missing []string
	for _, h := range CodexAccountHooks {
		has := func(e hookEntry) bool {
			return slices.ContainsFunc(e.Hooks, func(c hookCommand) bool { return c.Command == h.Command })
		}
		if !slices.ContainsFunc(f.Hooks[h.Event], has) {
			missing = append(missing, "`"+h.Command+"` at "+h.Event)
		}
	}
	if len(missing) == 0 {
		return ""
	}
	return path + " has no " + strings.Join(missing, ", ")
}
