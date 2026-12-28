package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aimem/internal/msgstore"
	"aimem/internal/privatefile"
)

// showJSON is what `names hub show --json` prints, read strictly: one
// object on one line, no field more or less.
type showJSONOut struct {
	Address string `json:"address"`
	Owner   string `json:"owner"`
	Client  string `json:"client"`
	State   string `json:"state"`
	Key     struct {
		State      string `json:"state"`
		Generation *int64 `json:"generation"`
	} `json:"key"`
}

func readShowJSON(t *testing.T, out string) showJSONOut {
	t.Helper()
	if strings.Count(out, "\n") != 1 || !strings.HasSuffix(out, "\n") {
		t.Fatalf("not one line: %q", out)
	}
	dec := json.NewDecoder(strings.NewReader(out))
	dec.DisallowUnknownFields()
	var v showJSONOut
	if err := dec.Decode(&v); err != nil {
		t.Fatalf("%v: %q", err, out)
	}
	if v.Key.Generation == nil {
		t.Fatalf("no generation: %q", out)
	}
	if !strings.Contains(out, `"generation":`) || strings.Contains(out, `"generation":"`) {
		t.Fatalf("the generation is not a number: %q", out)
	}
	return v
}

// The key states of a hub name, each in the JSON form and in the text form
// for a person, whose lines up to the key are held byte for byte (aicrew's
// launcher matches the key line exactly).
func TestNamesHubShowKeyStates(t *testing.T) {
	g := newHubNamesRig(t, nil)
	g.adminOK(t, "register", "w1", "--owner", "Alice", "--client", "codex", "--role", "the worker")
	check := func(label, state, keyText, keyState string, gen int64) {
		t.Helper()
		text := g.ownerOK(t, "show", "w1")
		head := "hub:w1\n  owner:   " + g.aliceID + "\n  client:  codex\n  role:    the worker\n  state:   " + state + "\n  key:     " + keyText + "\n  claim:   "
		if !strings.HasPrefix(text, head) || !strings.Contains(text, "\n  origin:  operator\nhistory:\n") {
			t.Fatalf("%s: the text form changed:\n%s", label, text)
		}
		v := readShowJSON(t, g.ownerOK(t, "show", "w1", "--json"))
		if v.Address != "hub:w1" || v.Owner != g.aliceID || v.Client != "codex" || v.State != state || v.Key.State != keyState || *v.Key.Generation != gen {
			t.Fatalf("%s: %+v, generation %d", label, v, *v.Key.Generation)
		}
		// The administrator reads the same.
		if a := readShowJSON(t, g.adminOK(t, "show", "w1", "--json")); a.Key.State != keyState || *a.Key.Generation != gen || a.State != state {
			t.Fatalf("%s: the administrator's: %+v", label, a)
		}
	}
	check("none", "active", "none", "none", 0)
	g.ownerOK(t, "key", "w1")
	check("keyed", "active", "gen 1", "keyed", 1)
	g.ownerOK(t, "key", "w1")
	check("keyed again", "active", "gen 2", "keyed", 2)
	g.adminOK(t, "disable", "w1")
	check("disabled", "disabled", "gen 2", "keyed", 2)
	g.adminOK(t, "enable", "w1")
	g.adminOK(t, "revoke-key", "w1")
	check("revoked", "active", "revoked", "revoked", 3)

	// A name the hub does not show this owner, and a hub that does not
	// answer: nothing on standard output, the error, a nonzero exit.
	g.configure(t, g.ts.URL, g.bob)
	out, err := g.owner(t, "show", "w1", "--json")
	if err == nil || out != "" || !strings.Contains(err.Error(), "no hub name w1 is registered for you") {
		t.Fatalf("Bob's show --json: %q, %v", out, err)
	}
	g.configure(t, "https://127.0.0.1:1", g.alice)
	if out, err := g.owner(t, "show", "w1", "--json"); err == nil || out != "" {
		t.Fatalf("a hub that does not answer: %q, %v", out, err)
	}
	// No NAME, or an empty one: refused before any request, nothing written.
	g.configure(t, g.ts.URL, g.alice)
	for _, args := range [][]string{{"show", "--json"}, {"show", "", "--json"}} {
		if out, err := g.owner(t, args...); err == nil || out != "" {
			t.Fatalf("%q: %q, %v", args, out, err)
		}
	}
	// --json goes with show only.
	g.configure(t, g.ts.URL, g.alice)
	if _, err := g.owner(t, "list", "--json"); err == nil || !strings.Contains(err.Error(), "does not take --json") {
		t.Fatalf("list --json: %v", err)
	}
}

// otherTemp is a key command's temporary file of another process than
// this one: its pid is never this test's, whose own path only the reuse
// row uses.
func otherTemp(path string, n int) string {
	return fmt.Sprintf("%s.%d.tmp", path, os.Getpid()+n)
}

// A key command stopped after the hub took its new key and before the
// rename (stop 2), rebuilt from what the command wrote: the earlier key in
// the key file and the new one in <key file>.<pid>.tmp. The next key
// command removes this name's temporary files, leaves every other file,
// and sets a key the hub holds.
func TestNamesHubKeyInterrupted(t *testing.T) {
	g := newHubNamesRig(t, nil)
	g.adminOK(t, "register", "w1", "--owner", "Alice", "--client", "codex", "--role", "r")
	g.ownerOK(t, "key", "w1")
	path := g.defaultKey(t, "h1", g.ts.URL, "w1")
	earlier, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var tmp string
	var pending []byte
	beforeKeyRename = func() {
		m, _ := filepath.Glob(path + ".*.tmp")
		if len(m) != 1 {
			t.Fatalf("temporary files at the rename: %v", m)
		}
		tmp = m[0]
		pending, _ = os.ReadFile(tmp)
	}
	t.Cleanup(func() { beforeKeyRename = func() {} })
	g.ownerOK(t, "key", "w1")
	beforeKeyRename = func() {}
	put := func(p string, content []byte) {
		t.Helper()
		os.Remove(p)
		f, err := privatefile.Create(p)
		if err != nil {
			t.Fatal(err)
		}
		f.Write(content)
		f.Close()
	}
	// As another process left it: a stopped command's pid is not this one.
	os.Remove(tmp)
	tmp = otherTemp(path, 1)
	put(path, earlier)
	put(tmp, pending)
	base, _ := hubBase(g.ts.URL)
	// The state stop 2 leaves: the hub refuses the key file's key and
	// holds the temporary file's.
	if code := g.claimWith(t, readKey(t, path), "s1"); code != 403 {
		t.Fatalf("the earlier key: %d", code)
	}
	if code := g.claimWith(t, readKey(t, tmp), "s1"); code != 200 {
		t.Fatalf("the pending key: %d", code)
	}
	// Beside it: a second of this name's, and files that are not.
	second := otherTemp(path, 2)
	put(second, pending)
	others := map[string][]byte{
		otherTemp(path, 3): []byte(msgstore.HubKeyHeader("w2", base) + "\n" + readKey(t, tmp) + "\n"),
		otherTemp(path, 4): []byte(""),
		otherTemp(path, 5): []byte(msgstore.HubKeyHeader("w1", base) + "\n"),
		path + ".x.tmp":    pending,
		path + ".11.other": pending,
	}
	for p, c := range others {
		put(p, c)
	}
	if got := msgstore.PendingHubKeys(path, "w1", base); len(got) != 2 {
		t.Fatalf("pending: %v", got)
	}
	// A key set the hub refuses keeps them: they are what a start reports.
	g.adminOK(t, "disable", "w1")
	if _, err := g.owner(t, "key", "w1"); err == nil || !strings.Contains(err.Error(), "disabled") {
		t.Fatalf("key while disabled: %v", err)
	}
	if got := msgstore.PendingHubKeys(path, "w1", base); len(got) != 2 {
		t.Fatalf("pending after a refused key set: %v", got)
	}
	g.adminOK(t, "enable", "w1")
	// The next key command: success, with a key the hub holds.
	out := g.ownerOK(t, "key", "w1")
	if !strings.Contains(out, "key set for hub:w1 (key generation 3)") {
		t.Fatalf("key printed %q", out)
	}
	if code := g.claimWith(t, readKey(t, path), "s2"); code != 200 {
		t.Fatalf("the key file after the repair: %d", code)
	}
	for _, p := range []string{tmp, second} {
		if _, err := os.Lstat(p); err == nil {
			t.Fatalf("%s stayed", filepath.Base(p))
		}
	}
	for p, c := range others {
		if got, err := os.ReadFile(p); err != nil || !bytes.Equal(got, c) {
			t.Fatalf("%s changed: %v", filepath.Base(p), err)
		}
	}
	if got := msgstore.PendingHubKeys(path, "w1", base); len(got) != 0 {
		t.Fatalf("pending after the repair: %v", got)
	}
	// The pid reused: this name's key left where this process writes its
	// own does not stop the next key command.
	put(msgstore.KeyTempPath(path), pending)
	if out := g.ownerOK(t, "key", "w1"); !strings.Contains(out, "key set for hub:w1") {
		t.Fatalf("key with a leftover at its own path: %q", out)
	}
	if code := g.claimWith(t, readKey(t, path), "s3"); code != 200 {
		t.Fatalf("the key file after the reused pid: %d", code)
	}
	if _, err := os.Lstat(msgstore.KeyTempPath(path)); err == nil {
		t.Fatal("the leftover at the command's own path stayed")
	}
}
