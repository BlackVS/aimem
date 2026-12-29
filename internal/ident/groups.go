package ident

// Knowledge groups: named shared memory scopes between consenting projects.
// A project opts into groups via .aimem.json in its root:
//
//	{"groups": ["webstack", "platform"]}
//
// Each group is backed by its own reserved database (project id
// "group-<name>"), so sharing is explicit and physically scoped: projects
// that declare no groups share nothing. Journal events never cross
// projects — groups apply to curated memories only.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
)

var groupNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,40}$`)

// GroupProject converts a group name into its reserved backing project id.
func GroupProject(name string) (string, error) {
	if !groupNameRe.MatchString(name) {
		return "", fmt.Errorf("invalid group name %q (want lowercase letters, digits, dashes)", name)
	}
	return "group-" + name, nil
}

type projectConfig struct {
	Project string   `json:"project"` // explicit stable project id (optional)
	Groups  []string `json:"groups"`
	Hub     string   `json:"hub"`  // named hub this project's data belongs to (optional)
	Docs    []string `json:"docs"` // extra shared-document files (docs/SESSION-STATE.md is bound by default)
	// SessionFacts opts into session-start knowledge injection: a token
	// budget of recalled facts appended to the handoff (0/absent = off).
	SessionFacts int          `json:"session_facts"`
	Collections  []ColBinding `json:"collections"` // structured collections this project uses
	// DocsBranch is the branch a bound document that git tracks is
	// published from automatically; "" takes the branch origin/HEAD names.
	DocsBranch string `json:"docs_branch"`
	// DocsAuto false turns automatic publishing of the bound documents off
	// in this checkout; absent or true keeps it on.
	DocsAuto *bool `json:"docs_auto"`
}

// ColBinding declares one structured collection a project uses
// (DESIGN-structured-docs): Scope "" = this project's partition,
// "group:<name>" = a shared knowledge-group collection; Render is the
// optional project-relative target `aimem col render` writes to (a .md
// file for one flattened document, a directory for a tree).
type ColBinding struct {
	Name   string `json:"name"`
	Scope  string `json:"scope"`
	Render string `json:"render"`
}

// DocsBranch returns the "docs_branch" field of the .aimem.json governing
// dir, or "" when it is absent or the file cannot be read.
func DocsBranch(dir string) string {
	cfg, err := readConfig(dir)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(cfg.DocsBranch)
}

// DocsAutoOff reports whether the .aimem.json governing dir sets
// "docs_auto": false.
func DocsAutoOff(dir string) bool {
	cfg, err := readConfig(dir)
	return err == nil && cfg.DocsAuto != nil && !*cfg.DocsAuto
}

// SessionFactsBudget reads the opt-in session-start recall budget;
// 0 means the feature is off. Fail-open like all config reads.
func SessionFactsBudget(dir string) int {
	cfg, err := readConfig(dir)
	if err != nil || cfg.SessionFacts < 0 {
		return 0
	}
	return cfg.SessionFacts
}

// ErrConfigUnreadable marks a .aimem.json that exists but cannot be
// parsed. Plain config reads treat such a file as absent, with one
// warning, so a checkpoint never blocks on a broken file (CHANGELOG
// v0.1.77); a caller that would ROUTE data on the answer must not take
// "absent" for "default hub", and reads through the strict variant.
var ErrConfigUnreadable = errors.New(".aimem.json exists but cannot be parsed")

// loadConfig reads and parses the config file that governs dir (see
// ProjectDir): absent is an empty config, unparseable is
// ErrConfigUnreadable.
func loadConfig(dir string) (*projectConfig, error) {
	raw, err := os.ReadFile(filepath.Join(ProjectDir(dir), ".aimem.json"))
	if os.IsNotExist(err) {
		return &projectConfig{}, nil
	}
	if err != nil {
		return nil, err
	}
	// Windows editors and PowerShell's `-Encoding UTF8` prepend a UTF-8
	// BOM, and encoding/json rejects one; a BOM would otherwise void the
	// project's hub binding and groups and quietly send its data to the
	// machine's default hub.
	raw = bytes.TrimPrefix(raw, []byte("\xef\xbb\xbf"))
	var cfg projectConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrConfigUnreadable, err)
	}
	return &cfg, nil
}

// readConfig is the fail-open read every capture path uses: an
// unparseable file is "no config", warned once, never a blocked checkpoint.
func readConfig(dir string) (*projectConfig, error) {
	cfg, err := loadConfig(dir)
	if errors.Is(err, ErrConfigUnreadable) {
		// Never silently: losing the pin, hub binding and groups is
		// exactly what the warning lets someone catch before data lands
		// under a derived id on the default hub.
		warnBadConfig.Do(func() {
			fmt.Fprintf(os.Stderr,
				"aimem: %s unreadable (%v) — treated as absent; project pin, hub binding and groups are inactive until the file is fixed\n",
				filepath.Join(ProjectDir(dir), ".aimem.json"), err)
		})
		return &projectConfig{}, nil
	}
	return cfg, err
}

// warnBadConfig keeps the malformed-config warning to one line per
// process — the submit path reads the config several times per event.
var warnBadConfig sync.Once

// projectPin returns the explicit project id from .aimem.json, "" if none.
// A malformed name in a PARSEABLE config is an error: silently falling
// back to a derived id would split the journal across machines. (An
// unparseable file is a different case — readConfig treats it as absent
// with a warning, so checkpoints never block on a broken config.)
func projectPin(dir string) (string, error) {
	cfg, err := readConfig(dir)
	if err != nil {
		return "", err
	}
	if cfg.Project == "" {
		return "", nil
	}
	if err := CheckProjectName(cfg.Project); err != nil {
		return "", fmt.Errorf(".aimem.json: %w", err)
	}
	return cfg.Project, nil
}

// ProjectPinStrict is the project the .aimem.json that governs dir names,
// "" for none, for a caller that decides on it: a file that cannot be parsed
// is ErrConfigUnreadable, not "none".
func ProjectPinStrict(dir string) (string, error) {
	cfg, err := loadConfig(dir)
	if err != nil {
		return "", err
	}
	if cfg.Project == "" {
		return "", nil
	}
	if err := CheckProjectName(cfg.Project); err != nil {
		return "", fmt.Errorf(".aimem.json: %w", err)
	}
	return cfg.Project, nil
}

// CheckProjectName reports whether name may be pinned as "project" in
// .aimem.json.
func CheckProjectName(name string) error {
	if !pinnedName.MatchString(name) || name == "user" || strings.HasPrefix(name, "group-") {
		return fmt.Errorf("invalid project name %q (want letters/digits/._- , not \"user\" or \"group-*\")", name)
	}
	return nil
}

// CheckHubName reports whether name may be bound as "hub" in .aimem.json.
func CheckHubName(name string) error {
	if !groupNameRe.MatchString(name) {
		return fmt.Errorf("invalid hub name %q (want lowercase letters, digits, dashes)", name)
	}
	return nil
}

// ProjectHubName reads the project's optional hub binding: the name of a
// hub entry in the machine's hub.json that this project's data belongs
// to. "" means the default hub. A malformed name is an error — silently
// falling back to the default hub would leak data across hubs.
func ProjectHubName(dir string) (string, error) {
	cfg, err := readConfig(dir)
	if err != nil {
		return "", err
	}
	return hubNameOf(cfg)
}

// ProjectHubNameStrict is ProjectHubName for a caller that routes data on
// the answer: a config file that exists but cannot be parsed is
// ErrConfigUnreadable, not "the default hub". The MCP task and document
// tools use it — on the fail-open answer they would send a bound
// project's traffic to the default hub, with that hub's credential.
func ProjectHubNameStrict(dir string) (string, error) {
	cfg, err := loadConfig(dir)
	if err != nil {
		return "", err
	}
	return hubNameOf(cfg)
}

func hubNameOf(cfg *projectConfig) (string, error) {
	if cfg.Hub != "" {
		if err := CheckHubName(cfg.Hub); err != nil {
			return "", fmt.Errorf(".aimem.json: %w", err)
		}
	}
	return cfg.Hub, nil
}

// ProjectGroups reads the group memberships a project has declared. A
// missing config file means no groups; a malformed one is an error (silent
// misconfiguration would silently stop sharing).
func ProjectGroups(dir string) ([]string, error) {
	cfg, err := readConfig(dir)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, g := range cfg.Groups {
		id, err := GroupProject(g)
		if err != nil {
			return nil, fmt.Errorf(".aimem.json: %w", err)
		}
		out = append(out, id)
	}
	return out, nil
}

// DefaultDocPath is bound as a shared document whenever the file exists:
// it is the file the whole handoff protocol already names, so it should
// not need declaring.
const DefaultDocPath = "docs/SESSION-STATE.md"

// HandoffName is the hub name of the project's handoff: the bound document
// whose file's base name is SESSION-STATE, however it is bound.
const HandoffName = "SESSION-STATE"

// ProjectDocs returns the project-relative paths of the files bound as
// shared documents: the default handoff when present, plus any declared in
// .aimem.json, relative to ProjectDir(dir), not to dir. Paths must stay
// inside the project — a binding is a name on the hub, and
// "../../etc/passwd" must never become one. Malformed
// config yields only the default binding (fail-open, like checkpoints).
func ProjectDocs(dir string) []string {
	cfg, err := readConfig(dir)
	if err != nil {
		cfg = &projectConfig{}
	}
	// An explicitly EMPTY list ("docs": []) opts out of all bindings,
	// default included — for checkouts that carry a handoff file which
	// must not become the shared one (an archived clone, a fork). An
	// absent field keeps the default.
	if cfg.Docs != nil && len(cfg.Docs) == 0 {
		return nil
	}
	var out []string
	if _, err := os.Stat(filepath.Join(ProjectDir(dir), filepath.FromSlash(DefaultDocPath))); err == nil {
		out = append(out, DefaultDocPath)
	}
	for _, p := range cfg.Docs {
		p, ok := checkoutRel(p)
		if !ok || p == DefaultDocPath {
			continue
		}
		out = append(out, p)
	}
	return out
}

// HandoffBound reports whether the checkout dir binds the default handoff
// once the file exists: every checkout except one whose .aimem.json opts
// out of all bindings with an empty "docs" list.
func HandoffBound(dir string) bool {
	cfg, err := readConfig(dir)
	return err != nil || cfg.Docs == nil || len(cfg.Docs) > 0
}

// checkoutRel cleans a path declared in .aimem.json to slash form and
// reports whether it names something strictly inside the checkout. Windows
// nuance: IsAbs("/x") is false (rooted, not absolute), so leading slashes
// and volume names are rejected explicitly too. Links inside the checkout
// are refused where the file is read or written (package confine).
func checkoutRel(p string) (string, bool) {
	p = filepath.ToSlash(filepath.Clean(p))
	if p == "" || p == "." || p == ".." || strings.HasPrefix(p, "../") || strings.HasPrefix(p, "/") ||
		filepath.IsAbs(p) || filepath.VolumeName(p) != "" {
		return "", false
	}
	return p, true
}

// ProjectCollections returns the structured-collection bindings declared
// in .aimem.json, with unsafe render paths dropped (same containment rule
// as ProjectDocs) and malformed config yielding none (fail-open).
func ProjectCollections(dir string) []ColBinding {
	cfg, err := readConfig(dir)
	if err != nil {
		return nil
	}
	var out []ColBinding
	for _, b := range cfg.Collections {
		if b.Name == "" {
			continue
		}
		if b.Render != "" {
			b.Render, _ = checkoutRel(b.Render)
		}
		out = append(out, b)
	}
	return out
}

// DocName derives the hub-side document name from a bound path: the base
// name without extension ("docs/SESSION-STATE.md" -> "SESSION-STATE").
func DocName(path string) string {
	base := filepath.Base(filepath.FromSlash(path))
	return strings.TrimSuffix(base, filepath.Ext(base))
}
