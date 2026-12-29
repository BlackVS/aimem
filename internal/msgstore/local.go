package msgstore

// The client side of a name: where its key lives, which name a checkout or
// a session acts under, and which client session the running process
// belongs to. None of this touches the store; the commands and, in a later
// part, the MCP server and the hooks use it.

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"aimem/internal/ident"
	"aimem/internal/privatefile"
)

// NameEnv names the session's name where the person starts the client. It
// overrides the checkout's binding, so two sessions in one checkout can act
// under two names.
const NameEnv = "AIMEM_NAME"

// KeysDir is where the operator's commands put name keys by default:
// under the state root, outside every checkout, so a key is never
// committed with a repository.
func KeysDir(root string) string { return filepath.Join(root, "names") }

// DefaultKeyFile is the default key file of name.
func DefaultKeyFile(root, name string) string { return filepath.Join(KeysDir(root), name+".key") }

// NewKey makes a new name key: 32 random bytes, URL-safe base64, with a
// prefix that tells a reader what the file holds.
func NewKey() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return KeyPrefix + base64.RawURLEncoding.EncodeToString(b), nil
}

// KeyPrefix opens every name key, so a file can be told to hold one.
const KeyPrefix = "aimem-name-key-"

// ValidKey reports whether key has the form NewKey makes: the prefix and
// 32 bytes in unpadded base64url.
func ValidKey(key string) bool {
	rest, ok := strings.CutPrefix(key, KeyPrefix)
	if !ok || len(rest) != base64.RawURLEncoding.EncodedLen(32) {
		return false
	}
	// The decoder skips line feeds and carriage returns, so a text of the
	// right length can decode to fewer bytes: only 32 bytes are a key.
	b, err := base64.RawURLEncoding.Strict().DecodeString(rest)
	return err == nil && len(b) == 32
}

// KeyTempPath is where this process writes a new key for the key file at
// path before it is renamed into place.
func KeyTempPath(path string) string { return fmt.Sprintf("%s.%d.tmp", path, os.Getpid()) }

// WriteKeyTemp writes key into a new owner-only file beside path and
// returns that file's path: the caller renames it onto path once the
// service has accepted the key's digest, or removes it. The key file is
// therefore whole or absent, and an existing key stays until the new one
// is accepted.
func WriteKeyTemp(path, key string) (string, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", err
	}
	tmp := KeyTempPath(path)
	f, err := privatefile.Create(tmp)
	if errors.Is(err, os.ErrExist) {
		return "", fmt.Errorf("a file is in the way at %s, where the new key is written first; nothing was changed: look at what it holds, then remove it", tmp)
	}
	if err != nil {
		return "", err
	}
	_, werr := f.WriteString(key + "\n")
	if werr == nil {
		werr = f.Sync()
	}
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		os.Remove(tmp)
		return "", werr
	}
	return tmp, nil
}

// ReadKey reads a key file, refusing one other local accounts can read.
// Its errors name the file, never its content.
func ReadKey(path string) (string, error) {
	if err := privatefile.Check(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("the key file %s does not exist", path)
		}
		return "", fmt.Errorf("the key file is refused: %w", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("the key file %s cannot be read", path)
	}
	key, ok := keyText(raw)
	if !ok {
		return "", fmt.Errorf("the key file %s does not hold one name key", path)
	}
	return key, nil
}

// keyText is a key file's text as a key: trimmed of surrounding white
// space, one word of at most 256 bytes; ok is false for anything else.
func keyText(raw []byte) (string, bool) {
	key := strings.TrimSpace(string(raw))
	if key == "" || strings.ContainsAny(key, " \t\r\n") || len(key) > 256 {
		return "", false
	}
	return key, true
}

// Binding is a checkout's default name and key file. It lives under the
// state root, keyed by the checkout's canonical path, never in the
// checkout: two checkouts of one repository hold different names, and no
// name is committed.
type Binding struct {
	Version  int    `json:"version"`
	Checkout string `json:"checkout"`
	Name     string `json:"name"`
	KeyFile  string `json:"key_file"`
}

// Canonical is the checkout's path as bindings key it.
func Canonical(dir string) (string, error) {
	c, _, err := resolve(dir)
	return c, err
}

// resolve is dir's absolute path with its symbolic links resolved, and
// whether they could be: they cannot for a path that does not exist, and
// then the path is the absolute one, still spelled through any link.
func resolve(dir string) (string, bool, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", false, err
	}
	if c, err := filepath.EvalSymlinks(abs); err == nil {
		return c, true, nil
	}
	return abs, false, nil
}

// BindingPath is the binding file of the checkout at the canonical path.
func BindingPath(root, checkout string) string {
	sum := sha256.Sum256([]byte(checkout))
	return filepath.Join(KeysDir(root), "bindings", hex.EncodeToString(sum[:])+".json")
}

// LoadBinding reads the binding of the checkout at dir; nil when none.
func LoadBinding(root, dir string) (*Binding, error) {
	c, err := Canonical(dir)
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(BindingPath(root, c))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	var b Binding
	if json.Unmarshal(raw, &b) != nil || b.Version != 1 || b.Checkout != c || ValidName(b.Name) != nil {
		return nil, fmt.Errorf("the name binding of %s is unreadable; bind the checkout again with `aimem names bind`", c)
	}
	return &b, nil
}

// Bindings is every local name binding of this machine, in no useful order.
// A file that is not a binding of the directory it stands for is an error
// that names the file: which name it binds is not known.
func Bindings(root string) ([]Binding, error) {
	dir := filepath.Join(KeysDir(root), "bindings")
	files, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("the name bindings in %s cannot be listed: %w", dir, err)
	}
	var out []Binding
	for _, f := range files {
		if !strings.HasSuffix(f.Name(), ".json") || strings.HasSuffix(f.Name(), ".hub.json") {
			continue
		}
		path := filepath.Join(dir, f.Name())
		raw, err := os.ReadFile(path)
		var b Binding
		if err != nil || json.Unmarshal(raw, &b) != nil || b.Version != 1 || ValidName(b.Name) != nil || filepath.Base(BindingPath(root, b.Checkout)) != f.Name() {
			return nil, fmt.Errorf("the name binding %s is unreadable, so which folder it binds to which name cannot be told: look at the file; `aimem names bind` in its folder writes it again", path)
		}
		out = append(out, b)
	}
	return out, nil
}

// FindBinding is the binding that names the session's name in dir: the
// nearest binding from dir up to the top of the checkout dir is in (the
// first directory holding a .git entry, ident.CheckoutDir), or dir's own
// outside any checkout; nil when none. It walks the canonical path, so it
// never passes through a symbolic link, and it never reads above the
// checkout's top. A binding that cannot be read, met before a readable
// one, is an error: the name it would give is not known. A directory whose
// path cannot be resolved (it does not exist) has only its own binding
// read: its directories above may be reached through a link, and so lie
// in another checkout.
func FindBinding(root, dir string) (*Binding, error) {
	c, resolved, err := resolve(dir)
	if err != nil {
		return nil, err
	}
	if !resolved {
		return LoadBinding(root, dir)
	}
	top := ident.CheckoutDir(c)
	for d := c; ; {
		b, err := LoadBinding(root, d)
		if err != nil || b != nil {
			return b, err
		}
		parent := filepath.Dir(d)
		if top == "" || d == top || parent == d {
			return nil, nil
		}
		d = parent
	}
}

// SaveBinding binds the checkout at dir to name and keyFile, atomically.
func SaveBinding(root, dir, name, keyFile string) (*Binding, string, error) {
	if err := ValidName(name); err != nil {
		return nil, "", err
	}
	c, err := Canonical(dir)
	if err != nil {
		return nil, "", err
	}
	b := &Binding{Version: 1, Checkout: c, Name: name, KeyFile: keyFile}
	raw, err := json.MarshalIndent(b, "", "  ")
	if err != nil {
		return nil, "", err
	}
	path := BindingPath(root, c)
	if err := notAKeyAt(path); err != nil {
		return nil, "", err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, "", err
	}
	tmp := fmt.Sprintf("%s.%d.tmp", path, os.Getpid())
	if err := notAKeyAt(tmp); err != nil {
		return nil, "", err
	}
	if err := os.WriteFile(tmp, append(raw, '\n'), 0o600); err != nil {
		return nil, "", err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return nil, "", err
	}
	return b, path, nil
}

// notAKeyAt refuses to replace or remove the file at a binding's path
// when it holds a name key: an older aimem let a key file be registered
// there. Any other content, an unparsable binding included, is not
// refused, and a file that cannot be read is left to the write or the
// removal to succeed or fail by itself.
func notAKeyAt(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	raw, err := readBindingFile(f)
	if err != nil {
		return fmt.Errorf("the file %s, which aimem replaces or removes for this checkout's binding, cannot be read, so what it holds cannot be told; nothing was changed", path)
	}
	if key, ok := keyText(raw); ok && ValidKey(key) {
		return fmt.Errorf("the file %s, which aimem replaces or removes for this checkout's binding, holds a name key; nothing was changed: move that key file elsewhere, then run this again", path)
	}
	return nil
}

// readBindingFile reads what notAKeyAt classifies: enough of the file to
// hold a key with any surrounding white space. A short file and the end
// of the file are not errors; a failed read is. A test replaces it.
var readBindingFile = func(r io.Reader) ([]byte, error) {
	return io.ReadAll(io.LimitReader(r, 64<<10))
}

// RemoveBinding removes the checkout's binding; none is not an error.
func RemoveBinding(root, dir string) (string, error) {
	c, err := Canonical(dir)
	if err != nil {
		return "", err
	}
	path := BindingPath(root, c)
	if err := notAKeyAt(path); err != nil {
		return "", err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	return path, nil
}

// Identity is the name a session acts under and the key file that proves
// it, with where the name came from.
type Identity struct {
	Name    string
	KeyFile string
	Source  string // "argument", "AIMEM_NAME" or "binding"
	BoundAt string // the bound directory, when Source is "binding"
}

// Resolve finds the session's name: an explicit name first, then
// AIMEM_NAME, then the checkout's binding (FindBinding: the nearest one
// from dir up to the checkout's top). The key file is the explicit
// one, else the binding's when it binds the same name, else the default.
// ErrNoName is Resolve's answer where no name is given, set or bound: the
// checkout configures none.
var ErrNoName = errors.New("no name")

func Resolve(root, dir, name, keyFile string, getenv func(string) string) (Identity, error) {
	b, berr := FindBinding(root, dir)
	id := Identity{Name: name, Source: "argument"}
	if id.Name == "" {
		if env := getenv(NameEnv); env != "" {
			id.Name, id.Source = env, NameEnv
		}
	}
	if id.Name == "" {
		if berr != nil {
			return Identity{}, berr
		}
		if b == nil {
			return Identity{}, fmt.Errorf("%w: give one, set %s, or bind this checkout with `aimem names bind NAME`", ErrNoName, NameEnv)
		}
		id.Name, id.Source, id.BoundAt = b.Name, "binding", b.Checkout
	}
	n, err := ParseAddress(id.Name)
	if err != nil {
		return Identity{}, err
	}
	id.Name = n
	switch {
	case keyFile != "":
		id.KeyFile = keyFile
	case berr == nil && b != nil && b.Name == id.Name && b.KeyFile != "":
		id.KeyFile = b.KeyFile
	default:
		id.KeyFile = DefaultKeyFile(root, id.Name)
	}
	return id, nil
}

// sessionSources are the per-client sources of the client's session id.
// Claude Code gives its stdio MCP servers CLAUDE_CODE_SESSION_ID, equal to
// the session id of its hooks' payloads (lab probe, Claude Code 2.1.286,
// 2026-12-03). OpenCode 2.x gives it only in each tool call's _meta, under
// "ai.opencode/sessionID", equal to its plugin's sessionID (lab probe,
// OpenCode 2.4.2, 2026-12-04). Codex gives it in each tool call's _meta
// under "sessionId", equal to the session_id of its hooks' input (lab
// probe, codex-cli 0.172.0, 2026-12-05); the same id inside
// "x-codex-turn-metadata" is not read, so a Codex without the top-level
// key gets no session. The source is the one of the client the name is
// registered for, whatever else a request carries; a value that is not a
// string gives none.
var sessionSources = map[string]func(getenv func(string) string, meta map[string]any) string{
	"claude-code": func(getenv func(string) string, _ map[string]any) string { return getenv("CLAUDE_CODE_SESSION_ID") },
	"opencode": func(_ func(string) string, meta map[string]any) string {
		id, _ := meta["ai.opencode/sessionID"].(string)
		return id
	},
	"codex": func(_ func(string) string, meta map[string]any) string {
		id, _ := meta["sessionId"].(string)
		return id
	},
}

// HasSessionSource says whether this version can tell the sessions of
// client apart; a name of any other client is offered no message tools.
func HasSessionSource(client string) bool { _, ok := sessionSources[client]; return ok }

// Session is the client session a request belongs to, as its client tells
// it: from the process's environment, or from the request itself (meta is
// a tool call's _meta, nil outside one). "" when the client gives none, and
// then the session holds no name. Because the id may come with each
// request, whether a session holds a name is checked on each tool call,
// never once at the server's start.
func Session(client string, getenv func(string) string, meta map[string]any) string {
	if src, ok := sessionSources[client]; ok {
		return src(getenv, meta)
	}
	return ""
}
