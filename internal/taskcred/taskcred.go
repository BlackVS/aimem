// Package taskcred resolves required local task credentials without fallback.
package taskcred

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"aimem/internal/adapter"
	"aimem/internal/ident"
)

type Selection struct {
	Source  string             `json:"source"`
	Repo    string             `json:"repo"`
	Project string             `json:"project"`
	HubName string             `json:"hub"`
	Hub     *adapter.HubConfig `json:"-"`
	Token   string             `json:"-"`
	// Meta is the label, scope and expiry recorded when the credential was
	// stored; nil for a binding recorded before they were.
	Meta *adapter.TokenMeta `json:"token_meta,omitempty"`
}

type credential struct {
	Version int                `json:"version"`
	Repo    string             `json:"repo"`
	Project string             `json:"project"`
	Hub     string             `json:"hub"`
	URL     string             `json:"url"`
	Token   string             `json:"token"`
	Meta    *adapter.TokenMeta `json:"meta,omitempty"`
}

// Class says why a credential could not be used, so a caller names the
// next step without parsing the message. A missing credential is
// installed and a malformed or rebound one reinstalled, but one this
// process cannot read or decrypt belongs to another OS account (a
// sandboxed shell under the checkout owner's credential, another user's
// DPAPI key) and is not replaced: the fix is to run as that account.
type Class string

const (
	ClassMissing   Class = "missing"   // nothing is installed for this checkout or hub
	ClassDenied    Class = "denied"    // the credential exists but this process may not read it
	ClassDecrypt   Class = "decrypt"   // protected for another OS account, or not written on this machine
	ClassMalformed Class = "malformed" // not a credential aimem can use as written; reinstalling fixes it
	ClassRebound   Class = "rebound"   // the checkout, project or hub behind it changed; reinstalling fixes it
	ClassConfig    Class = "config"    // the credential location itself is unusable (symlink, wrong mode, inside the checkout)
)

// Failure is a Resolve error that carries its class. The message is the
// one callers printed before classes existed; the cause is kept for
// errors.Is.
type Failure struct {
	Class Class
	Msg   string
	Cause error
}

func (f *Failure) Error() string { return f.Msg }
func (f *Failure) Unwrap() error { return f.Cause }

// Classify returns the class of a Resolve error, or "" for an error that
// is not about the credential (an unusable checkout binding, for one).
func Classify(err error) Class {
	var f *Failure
	if errors.As(err, &f) {
		return f.Class
	}
	return ""
}

// Rejected is the answer when the hub refused the selected credential: a
// denial, which callers must not treat as an outage. Credential names the
// token and its binding, Fix the step that replaces it; neither holds a
// secret.
type Rejected struct {
	Status     int
	Credential string
	Fix        string
}

func (r *Rejected) Error() string {
	return fmt.Sprintf("the hub refused %s (HTTP %d); no other credential is used; replace it: %s", r.Credential, r.Status, r.Fix)
}

// Rejected names this credential in a refusal with the hub's status.
func (s *Selection) Rejected(status int) *Rejected {
	return &Rejected{Status: status, Credential: s.Describe(), Fix: s.Fix()}
}

// Describe names the credential without its secret: its label, scope and
// expiry as recorded when it was stored, and where it is bound.
func (s *Selection) Describe() string {
	what := "task credential (label unknown: not recorded when it was stored)"
	if m := s.Meta; m != nil && m.Label != "" {
		what = fmt.Sprintf("task credential %q", m.Label)
		var parts []string
		if m.Scope != "" {
			parts = append(parts, "scope "+m.Scope)
		}
		if m.ExpiresAt != "" {
			parts = append(parts, "expires "+m.ExpiresAt)
		}
		if len(parts) > 0 {
			what += " (" + strings.Join(parts, ", ") + ")"
		}
	}
	if s.Source == "project-local" {
		return fmt.Sprintf("the %s bound project-locally to this checkout (%s, project %s, hub %s)", what, s.Repo, s.Project, s.HubName)
	}
	return fmt.Sprintf("the %s stored for hub %s", what, s.HubName)
}

// Fix is the step that replaces this credential.
func (s *Selection) Fix() string {
	if s.Source == "project-local" {
		return "an admin issues a new project token (aimem access token-issue --project " + s.Project + "), then run aimem task-token set --token-file FILE in this checkout"
	}
	return "an admin issues a new user token (aimem access token-issue-user), then run aimem hub task-token " + s.HubName + " --token-file FILE"
}

func failure(class Class, msg string, cause error) error {
	return &Failure{Class: class, Msg: msg, Cause: cause}
}

// classOf maps a filesystem error on the credential path to its class:
// absent is missing, refused is denied, anything else is the location.
func classOf(err error) Class {
	switch {
	case errors.Is(err, os.ErrNotExist):
		return ClassMissing
	case errors.Is(err, os.ErrPermission):
		return ClassDenied
	}
	return ClassConfig
}

func canonical(dir string) (string, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(abs)
}

func config(dir string) (map[string]json.RawMessage, bool, error) {
	path := filepath.Join(dir, ".aimem.json")
	fi, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]json.RawMessage{}, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		fi, err = os.Stat(path)
		if err != nil {
			return nil, false, err
		}
	}
	if !fi.Mode().IsRegular() {
		return nil, false, errors.New("task config must resolve to a regular file")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, false, err
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(bytes.TrimPrefix(raw, []byte("\xef\xbb\xbf")), &fields) != nil || fields == nil {
		return nil, false, errors.New("task tools refused: invalid .aimem.json")
	}
	value, exists := fields["task_credential"]
	if exists {
		var mode string
		if json.Unmarshal(value, &mode) != nil || mode != "local" {
			return nil, false, errors.New("task_credential must be local when configured")
		}
	}
	return fields, exists, nil
}

// LocalRequired lets read-only bootstrap paths honor an explicit requirement
// while retaining their existing behavior when no override is configured.
// The requirement is read from the .aimem.json that governs dir, so a
// worktree inheriting a marked configuration reports it (and Resolve then
// refuses there).
func LocalRequired(dir string) (bool, error) {
	cfgDir, _ := ident.ConfigDir(dir)
	_, local, err := config(cfgDir)
	return local, err
}

// checkout returns the directory a credential binds for dir, and the
// configuration directory a linked worktree inherits ("" when none). A
// subdirectory binds the checkout whose .aimem.json governs it. A linked
// worktree that takes its project from the main checkout is still a
// separate checkout (DESIGN-access-control: configure each clone or
// worktree separately): it binds itself and inherits no local credential.
func checkout(dir string) (repo, inherited string, err error) {
	cfgDir, viaWorktree := ident.ConfigDir(dir)
	if viaWorktree {
		inherited = cfgDir
	} else {
		dir = cfgDir
	}
	repo, err = canonical(dir)
	return repo, inherited, err
}

func binding(dir, root string) (*Selection, bool, error) {
	repo, inherited, err := checkout(dir)
	if err != nil {
		return nil, false, err
	}
	_, local, err := config(repo)
	if err != nil {
		return nil, false, err
	}
	if inherited != "" {
		// The main checkout's marker forbids any fallback; a worktree
		// that has no credential of its own must not reach for the
		// per-hub one either.
		if _, required, err := config(inherited); err != nil {
			return nil, false, err
		} else if required {
			return nil, false, failure(ClassMissing, fmt.Sprintf("this worktree takes its project configuration from %s, which requires a local task credential; "+
				"each worktree is configured separately: copy that .aimem.json into the worktree, then run aimem task-token set there",
				filepath.Join(inherited, ".aimem.json")), nil)
		}
	}
	name, err := ident.ProjectHubNameStrict(repo)
	if err != nil {
		return nil, false, err
	}
	project, err := ident.ProjectID(repo)
	if err != nil {
		return nil, false, err
	}
	name, hub := adapter.ResolveHub(root, name)
	if hub == nil {
		return nil, false, fmt.Errorf("no hub configured for this project (binding %q); configure it with aimem hub add", name)
	}
	return &Selection{Repo: repo, Project: project, HubName: name, Hub: hub}, local, nil
}

// Resolve reads local configuration only. A configured override is mandatory.
func Resolve(dir, root string) (*Selection, error) {
	s, local, err := binding(dir, root)
	if err != nil {
		return nil, err
	}
	if !local {
		s.Source, s.Token, s.Meta = "user-hub", s.Hub.TaskToken, s.Hub.TaskTokenMeta
		if s.Token == "" {
			return nil, failure(ClassMissing, fmt.Sprintf("hub %q has no task credential: aimem hub task-token %s <ordinary-token>", s.HubName, s.HubName), nil)
		}
		return s, nil
	}
	s.Source = "project-local"
	path, err := credentialPath(root, s.Repo, false)
	if err != nil {
		return nil, failure(classOf(err), "local task credential required: "+err.Error(), err)
	}
	fi, err := os.Lstat(path)
	if err != nil {
		return nil, failure(classOf(err), "local task credential required: "+err.Error(), err)
	}
	if !fi.Mode().IsRegular() {
		return nil, failure(ClassConfig, "local task credential must be a regular file", nil)
	}
	if err := checkPrivate(fi); err != nil {
		return nil, failure(ClassMalformed, err.Error(), err)
	}
	if fi.Size() > 16384 {
		return nil, failure(ClassMalformed, "local task credential is too large", nil)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		// Whatever refused the read, this process does not hold the
		// credential; a reinstall would make a second copy, not fix it.
		return nil, failure(ClassDenied, "cannot read required local task credential", err)
	}
	raw, err = unprotect(raw)
	if err != nil {
		// On Windows, DPAPI refuses a blob protected by another account
		// exactly as it refuses bytes it never wrote; both are this class.
		return nil, failure(ClassDecrypt, "cannot decrypt required local task credential", err)
	}
	var c credential
	if json.Unmarshal(raw, &c) != nil || c.Version != 1 || !validToken(c.Token) {
		return nil, failure(ClassMalformed, "malformed local task credential; run aimem task-token set", nil)
	}
	if c.Repo != s.Repo || c.Project != s.Project || c.Hub != s.HubName || c.URL != s.Hub.URL {
		return nil, failure(ClassRebound, "local task credential binding changed; run aimem task-token set", nil)
	}
	s.Token, s.Meta = c.Token, c.Meta
	return s, nil
}

func validToken(token string) bool {
	raw, ok := strings.CutPrefix(token, "aimem_user_")
	if !ok || len(raw) != 64 {
		return false
	}
	_, err := hex.DecodeString(raw)
	return err == nil
}

// ClientTimeout bounds each request of Client. It is a var only so that
// test mains whose loopback fakes answer it can raise it; nothing else
// changes it.
var ClientTimeout = 30 * time.Second

// Client is the hub's strict client: every selection carries an
// individual credential, project-local or the hub entry's own. A refusal
// names the hub and wraps adapter.ErrUntrustedHub.
func (s *Selection) Client() (*http.Client, error) {
	c, err := s.Hub.StrictClient(ClientTimeout)
	if err != nil {
		return nil, fmt.Errorf("hub %q: %w", s.HubName, err)
	}
	return c, nil
}

// Validate uses only the selected credential. Legacy per-hub credentials
// retain their existing behavior.
func (s *Selection) Validate(ctx context.Context) error {
	if s.Source != "project-local" {
		return nil
	}
	id, err := s.Identity(ctx)
	if err != nil {
		return err
	}
	return id.projectWrite()
}

// Identity is the hub's identity answer for a task credential.
type Identity struct {
	Name      string `json:"name"`
	UserID    string `json:"user_id"`
	TokenID   string `json:"token_id"`
	Scope     string `json:"scope"`
	TaskWrite bool   `json:"task_write"`
	Label     string `json:"label"`
	ExpiresAt string `json:"expires_at"`
}

// Meta is what a binding records from the identity answer.
func (id Identity) Meta() *adapter.TokenMeta {
	return &adapter.TokenMeta{Label: id.Label, Scope: id.Scope, ExpiresAt: id.ExpiresAt}
}

func (id Identity) projectWrite() error {
	if id.Scope != "project" || !id.TaskWrite {
		return errors.New("local task credential must be project-scoped with current write access to this project; no fallback")
	}
	return nil
}

// ErrProjectHidden is the identity check's 404: the hub knows no such
// project, or this credential may not read it, which a hub answers alike.
var ErrProjectHidden = errors.New("project unknown or not granted")

// maxIdentity bounds the hub's identity answer.
const maxIdentity = 16384

// Identity asks the hub who the selected credential is, for this project:
// a *Rejected when the hub refuses it, another error when it cannot ask.
func (s *Selection) Identity(ctx context.Context) (Identity, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", strings.TrimRight(s.Hub.URL, "/")+"/v1/access/identity?project="+url.QueryEscape(s.Project), nil)
	if err != nil {
		return Identity{}, errors.New("invalid hub URL for the task credential")
	}
	client, err := s.Client()
	if err != nil {
		return Identity{}, err
	}
	req.Header.Set("Authorization", "Bearer "+s.Token)
	resp, err := client.Do(req)
	if err != nil {
		return Identity{}, fmt.Errorf("cannot validate the task credential: %w", err)
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized, http.StatusForbidden:
		return Identity{}, s.Rejected(resp.StatusCode)
	case http.StatusNotFound:
		// The hub answers a project this credential may not read exactly as
		// one it does not know.
		return Identity{}, fmt.Errorf("%w: the hub knows no project %s, or this credential may not read it (no grant, or a token scoped to another project); check the project, or an operator grants it with `aimem access grant add`", ErrProjectHidden, s.Project)
	default:
		return Identity{}, fmt.Errorf("the hub answered HTTP %d to the task credential check", resp.StatusCode)
	}
	// The whole answer counts: one cut short, over the bound or followed by
	// something else is not the hub's, though it may begin with a grant.
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxIdentity+1))
	var id Identity
	if err != nil || len(raw) > maxIdentity || json.Unmarshal(raw, &id) != nil {
		return Identity{}, errors.New("the hub's identity answer is not readable")
	}
	return id, nil
}

func credentialPath(root, repo string, create bool) (string, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	if create {
		if err := os.MkdirAll(abs, 0700); err != nil {
			return "", err
		}
	}
	abs, err = filepath.EvalSymlinks(abs)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(repo, abs)
	if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", errors.New("task credential state directory must be outside the checkout")
	}
	dir := filepath.Join(abs, "task-credentials")
	if create {
		if err := os.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return "", err
		}
	}
	fi, err := os.Lstat(dir)
	if err != nil {
		return "", err
	}
	if !fi.IsDir() || fi.Mode()&os.ModeSymlink != 0 {
		return "", errors.New("task credential directory must not be a symlink")
	}
	if err := checkPrivate(fi); err != nil {
		return "", err
	}
	key := sha256.Sum256([]byte(repo))
	return filepath.Join(dir, hex.EncodeToString(key[:])+".json"), nil
}

// Set validates first, writes the protected secret, then the nonsecret
// requirement. An unsuccessful rotation never truncates the previous secret.
func Set(ctx context.Context, dir, root, token string) error {
	if !validToken(token) {
		return errors.New("expected a complete ordinary project token on stdin")
	}
	if _, inherited, err := checkout(dir); err != nil {
		return err
	} else if inherited != "" {
		// Writing the marker would create the worktree's own .aimem.json
		// holding nothing else, which would then govern the worktree and
		// drop the project pin and hub binding it inherits.
		return fmt.Errorf("this worktree takes its project configuration from %s; copy that file into the worktree first, then run aimem task-token set again",
			filepath.Join(inherited, ".aimem.json"))
	}
	s, _, err := binding(dir, root)
	if err != nil {
		return err
	}
	s.Source, s.Token = "project-local", token
	id, err := s.Identity(ctx)
	var rejected *Rejected
	if errors.As(err, &rejected) {
		return fmt.Errorf("the hub refused this token (HTTP %d); nothing was stored", rejected.Status)
	}
	if err != nil {
		return err
	}
	if err := id.projectWrite(); err != nil {
		return err
	}
	path, err := credentialPath(root, s.Repo, true)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(credential{Version: 1, Repo: s.Repo, Project: s.Project, Hub: s.HubName, URL: s.Hub.URL, Token: token, Meta: id.Meta()})
	if err != nil {
		return err
	}
	raw, err = protect(raw)
	if err != nil {
		return errors.New("cannot protect local task credential")
	}
	if err := atomicWrite(path, raw, 0600); err != nil {
		return err
	}
	fields, _, err := config(s.Repo)
	if err != nil {
		return err
	}
	fields["task_credential"] = json.RawMessage(`"local"`)
	return writeConfig(s.Repo, fields)
}

func Clear(dir, root string) error {
	repo, _, err := checkout(dir)
	if err != nil {
		return err
	}
	fields, local, err := config(repo)
	if err != nil {
		return err
	}
	if !local {
		return nil
	}
	path, err := credentialPath(root, repo, false)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	// Remove the requirement only on this explicit command, never on read error.
	delete(fields, "task_credential")
	if err := writeConfig(repo, fields); err != nil {
		return err
	}
	if path != "" {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

func writeConfig(repo string, fields map[string]json.RawMessage) error {
	raw, err := json.MarshalIndent(fields, "", "  ")
	if err != nil {
		return err
	}
	mode := os.FileMode(0644)
	if fi, err := os.Lstat(filepath.Join(repo, ".aimem.json")); err == nil {
		mode = fi.Mode().Perm()
	}
	return atomicWrite(filepath.Join(repo, ".aimem.json"), append(raw, '\n'), mode)
}

func atomicWrite(path string, raw []byte, mode os.FileMode) error {
	if fi, err := os.Lstat(path); err == nil && !fi.Mode().IsRegular() {
		return errors.New("refusing to replace a non-regular credential/config file")
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".task-credential-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err = f.Chmod(mode); err == nil {
		_, err = f.Write(raw)
	}
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), path)
}
