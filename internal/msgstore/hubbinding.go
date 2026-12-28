package msgstore

// A checkout's hub name: the binding that names it, and the reading of its
// key file (docs/MESSAGES.md, "A session on a hub name"). A hub binding is
// a file of its own beside the local one, <sha>.hub.json, so an aimem that
// knows only local names never reads it and behaves as before. The local
// service alone reads the key file and the hub's token; a hook and the MCP
// server name only the checkout.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"aimem/internal/ident"
	"aimem/internal/privatefile"
)

// HubBinding binds a checkout to a hub name: the configured hub (its name
// in hub.json), the address its owner's commands reach it at (HubBase), the
// hub name, the name's key file and the client the hub registered the name
// for, which tells how a tool call gives its session.
type HubBinding struct {
	Version  int    `json:"version"`
	Checkout string `json:"checkout"`
	Hub      string `json:"hub"`
	Base     string `json:"base"`
	Name     string `json:"name"`
	KeyFile  string `json:"key_file"`
	Client   string `json:"client"`
}

// HubBindingPath is the hub binding file of the checkout at the canonical
// path: the local binding's path with .hub.json for .json.
func HubBindingPath(root, checkout string) string {
	sum := sha256.Sum256([]byte(checkout))
	return filepath.Join(KeysDir(root), "bindings", hex.EncodeToString(sum[:])+".hub.json")
}

// errHubBinding is the one refusal for a hub binding that cannot be used.
// It names the checkout and the command, never what the file holds.
func errHubBinding(c string) error {
	return fmt.Errorf("the hub name binding of %s is unreadable; bind the checkout again with `aimem names bind hub:NAME`", c)
}

// LoadHubBinding reads the hub binding of the checkout at dir; nil when
// none. A file that other accounts can read is refused as unreadable: the
// binding names the key file the service reads.
func LoadHubBinding(root, dir string) (*HubBinding, error) {
	c, err := Canonical(dir)
	if err != nil {
		return nil, err
	}
	path := HubBindingPath(root, c)
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, errHubBinding(c)
	}
	if privatefile.Check(path) != nil {
		return nil, errHubBinding(c)
	}
	var b HubBinding
	if json.Unmarshal(raw, &b) != nil || b.Version != 1 || b.Checkout != c || HubReg.ValidName(b.Name) != nil ||
		b.Hub == "" || b.KeyFile == "" || !filepath.IsAbs(b.KeyFile) || HubBase(b.Base) != b.Base {
		return nil, errHubBinding(c)
	}
	return &b, nil
}

// FindHubBinding is the hub binding that names the session's hub name in
// dir, found as FindBinding finds a local one: the nearest from dir up to
// the top of its checkout, never through a link and never above the top.
func FindHubBinding(root, dir string) (*HubBinding, error) {
	c, resolved, err := resolve(dir)
	if err != nil {
		return nil, err
	}
	if !resolved {
		return LoadHubBinding(root, dir)
	}
	top := ident.CheckoutDir(c)
	for d := c; ; {
		b, err := LoadHubBinding(root, d)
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

// HubBindings is the bindings of this machine's checkouts to the hub name
// name, on any hub, by checkout, and how many hub binding files could not be
// read, whatever name they hold.
func HubBindings(root, name string) (out []HubBinding, unread int) {
	dir := filepath.Join(KeysDir(root), "bindings")
	files, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, 1
	}
	for _, f := range files {
		if !strings.HasSuffix(f.Name(), ".hub.json") {
			continue
		}
		p := filepath.Join(dir, f.Name())
		var at struct {
			Checkout string `json:"checkout"`
		}
		raw, err := os.ReadFile(p)
		if err != nil || json.Unmarshal(raw, &at) != nil || HubBindingPath(root, at.Checkout) != p {
			unread++
			continue
		}
		if _, err := os.Stat(at.Checkout); errors.Is(err, os.ErrNotExist) {
			continue // the checkout was removed: no session runs there
		}
		b, err := LoadHubBinding(root, at.Checkout)
		switch {
		case err != nil || b == nil:
			unread++
		case b.Name == name:
			out = append(out, *b)
		}
	}
	slices.SortFunc(out, func(a, b HubBinding) int { return strings.Compare(a.Checkout, b.Checkout) })
	return out, unread
}

// SaveHubBinding binds the checkout at dir to the hub name, atomically,
// in a file only its owner reads. b's Checkout and Version are set here.
func SaveHubBinding(root, dir string, b HubBinding) (*HubBinding, string, error) {
	if err := HubReg.ValidName(b.Name); err != nil {
		return nil, "", err
	}
	c, err := Canonical(dir)
	if err != nil {
		return nil, "", err
	}
	b.Version, b.Checkout = 1, c
	raw, err := json.MarshalIndent(b, "", "  ")
	if err != nil {
		return nil, "", err
	}
	path := HubBindingPath(root, c)
	if err := notAKeyAt(path); err != nil {
		return nil, "", err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, "", err
	}
	tmp := fmt.Sprintf("%s.%d.tmp", path, os.Getpid())
	os.Remove(tmp)
	f, err := privatefile.Create(tmp)
	if err != nil {
		return nil, "", err
	}
	_, werr := f.Write(append(raw, '\n'))
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		os.Remove(tmp)
		return nil, "", werr
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return nil, "", err
	}
	return &b, path, nil
}

// RemoveHubBinding removes the checkout's hub binding; none is not an
// error.
func RemoveHubBinding(root, dir string) (string, error) {
	c, err := Canonical(dir)
	if err != nil {
		return "", err
	}
	path := HubBindingPath(root, c)
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	return path, nil
}

// HubBase is the address the owner's commands and the local service send a
// hub's calls to: https and the configured URL's host, in lower case, with
// its port when it has one; "" for a URL that cannot be read.
func HubBase(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return ""
	}
	return "https://" + strings.ToLower(u.Host)
}

// hubWindowsDevices are the names Windows takes for devices in any
// directory: no path part.
var hubWindowsDevices = map[string]bool{"con": true, "prn": true, "aux": true, "nul": true,
	"com1": true, "com2": true, "com3": true, "com4": true, "com5": true, "com6": true, "com7": true, "com8": true, "com9": true,
	"lpt1": true, "lpt2": true, "lpt3": true, "lpt4": true, "lpt5": true, "lpt6": true, "lpt7": true, "lpt8": true, "lpt9": true}

// HubKeysDir is the directory of the hub names' files, beside the local
// names' keys and apart from them.
func HubKeysDir(root string) string { return filepath.Join(KeysDir(root), "hub") }

// HubDir is the directory of one configured hub's names' files, their
// default key files and their claim files: <state root>/names/hub/HUB-ID,
// ID being the first 12 hex digits of base's SHA-256. The folder names the
// hub itself, not only the entry: an entry removed and added again for
// another hub has another folder. A hub's name that is not lowercase
// letters, digits and dashes, or that Windows takes for a device, is no
// path part.
func HubDir(root, hub, base string) (string, error) {
	if _, err := ident.GroupProject(hub); err != nil || hubWindowsDevices[hub] {
		return "", fmt.Errorf("the configured hub's name %s cannot be part of a file path", quote(hub))
	}
	sum := sha256.Sum256([]byte(base))
	return filepath.Join(HubKeysDir(root), hub+"-"+hex.EncodeToString(sum[:6])), nil
}

// HubKeyHeader is the first line of a hub name's key file: whose key the
// file holds, the hub name and the address of its hub (HubBase). The key
// follows on its own line. ReadKey reads a key file as one word, so it
// refuses this file.
func HubKeyHeader(name, base string) string {
	return "aimem-hub-name-key-file hub:" + name + " " + base
}

// ErrHubKeyFile is ReadHubKey's one answer: it names neither the path nor
// what the file holds.
var ErrHubKeyFile = errors.New("the hub name's key file is missing, readable by other accounts, or not this name's on this hub")

// ReadHubKey reads the key of the hub name name on the hub at base from
// path: a private regular file of exactly two lines, the header of this
// name on this hub and a well-formed key.
func ReadHubKey(path, name, base string) (string, error) {
	if privatefile.Check(path) != nil {
		return "", ErrHubKeyFile
	}
	f, err := os.Open(path)
	if err != nil {
		return "", ErrHubKeyFile
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, 4096))
	if err != nil {
		return "", ErrHubKeyFile
	}
	lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	if len(lines) != 2 || lines[0] != HubKeyHeader(name, base) || !ValidKey(lines[1]) {
		return "", ErrHubKeyFile
	}
	return lines[1], nil
}

// PendingHubKeys are the temporary files that a key command left beside a
// hub name's key file at path (WriteKeyTemp names them <path>.<pid>.tmp),
// counting only those that hold this name's key on this hub. Such a file
// is left when a command stopped after writing it and before its rename;
// once the hub took its key, the key file holds an earlier one. A file of
// another shape there, or one that cannot be read, is none of them, and so
// is everything when the directory cannot be read.
func PendingHubKeys(path, name, base string) []string {
	dir, file := filepath.Dir(path), filepath.Base(path)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		rest, ok := strings.CutPrefix(e.Name(), file+".")
		if !ok {
			continue
		}
		pid, ok := strings.CutSuffix(rest, ".tmp")
		if !ok || !allDigits(pid) || !e.Type().IsRegular() {
			continue
		}
		p := filepath.Join(dir, e.Name())
		if _, err := ReadHubKey(p, name, base); err == nil {
			out = append(out, p)
		}
	}
	return out
}

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// NameIn is how a message's text names a participant of its conversation:
// with the registry of the message's address.
func (m Message) NameIn(name string) string { return regOf(m.Address).Name(name) }

// HubPointAsk is a hook's ask of the local service's hub channel at a
// point of a session (docs/MESSAGES.md, "A session on a hub name"). The
// hook names the checkout and the session; the service reads the binding,
// the key, the token and the claim itself.
type HubPointAsk struct {
	Checkout string
	Session  string
	// PID is the client process, at a start.
	PID   int64
	Point string
	// Turn is the OpenCode plugin's label of its ask, as DeliverRequest's.
	Turn string
	// BeforeRunes and BeforeBytes are the size of the text the hook puts
	// before the hub's in the same output, in both measures: the service
	// counts it in the measure of the hub name's client.
	BeforeRunes, BeforeBytes int
	// ClaimOnly, at a start, leaves the messages for a later point: no new
	// fetch goes out. One left pending is still repeated, since its messages
	// may be marked already.
	ClaimOnly bool
	// Deadline is when the service stops: nothing is settled past it.
	Deadline time.Time
}

// HubPointAnswer is what the hub channel gives a hook at a point: the
// delivery's text (messages from the hub, or the line that settled a fetch
// in their place), whether it refuses the end of a turn, and one line of
// the claim's own, which never refuses one.
type HubPointAnswer struct {
	Text   string `json:"text,omitempty"`
	Refuse bool   `json:"refuse,omitempty"`
	Line   string `json:"line"`
}
