package msgstore

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

func open(t *testing.T) (*Store, string) {
	t.Helper()
	root := t.TempDir()
	s, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	// The flood control has its own tests (bounds_test.go); the others
	// send faster than an agent can and so run without its bounds.
	s.unbounded = true
	return s, root
}

// rollBack5 takes out what version 5 added; a test rolling a file back to
// an older version runs it before the older ones.
// rollBack7 undoes migrate7's columns; the wider CHECK of name_events
// stays, which an older version's rows meet.
// rollBack8 undoes migrate8: the reason of a wake's record and the names
// a hold refused.
// rollBack11 undoes migrate11's rights table; the wider CHECK of
// name_events stays, as rollBack7 leaves it.
// rollBack12 undoes migrate12: a hub name's origin and who disabled it.
// rollBack14 undoes migrate14: the hub names' waking settings and wakes.
const rollBack14 = rollBack15 + `DROP TABLE hub_wake_settings; DROP TABLE hub_wakes; `

// rollBack13 undoes migrate13: the rates and the record.
const rollBack13 = rollBack14 + `DROP TABLE rates; DROP TABLE bound_log; `

const rollBack12 = rollBack13 + `DROP INDEX names_team_membership; ALTER TABLE names DROP COLUMN origin; ALTER TABLE names DROP COLUMN origin_service; ALTER TABLE names DROP COLUMN origin_agent; ALTER TABLE names DROP COLUMN origin_team; ALTER TABLE names DROP COLUMN disabled_by; `

const rollBack11 = rollBack12 + `DROP TABLE rights; `

// rollBack10 undoes migrate10, and migrate11 above it: a claim's handle
// digest and its kept fetch.
const rollBack10 = rollBack11 + `ALTER TABLE claims DROP COLUMN handle_digest; ALTER TABLE claims DROP COLUMN fetch_key; ALTER TABLE claims DROP COLUMN fetch_generation; ALTER TABLE claims DROP COLUMN fetch_point; ALTER TABLE claims DROP COLUMN fetch_items; `

const rollBack8 = rollBack10 + `DROP TABLE hold_refused; ALTER TABLE wakes DROP COLUMN reason; `

const rollBack7 = rollBack8 + `ALTER TABLE claims DROP COLUMN holder_pid; ALTER TABLE claims DROP COLUMN holder_start; ALTER TABLE claims DROP COLUMN holder_exe; ALTER TABLE claims DROP COLUMN released_by; ALTER TABLE claims DROP COLUMN released_at; `

// rollBack6 undoes migrate6, and migrate7 above it.
const rollBack6 = rollBack7 + `DROP TABLE wakes; DROP TABLE wake_settings; `

const rollBack5 = `DROP TABLE due_replies; `

// rollBack4 takes out what version 4 added, so a test can roll a file
// back to an older version.
const rollBack4 = `DROP TABLE holds; DROP TABLE count_starts; DROP INDEX messages_by_sender_at; DROP INDEX messages_by_conv_at;
ALTER TABLE messages DROP COLUMN depth; DELETE FROM sqlite_sequence WHERE name = 'holds'; `

func kind(err error) string {
	var r *Refusal
	if errors.As(err, &r) {
		return r.Kind
	}
	return ""
}

func register(t *testing.T, s *Store, name, key string) {
	t.Helper()
	if _, err := s.Register(NewName{Name: name, Client: "claude-code", Role: "the architect", KeyDigest: Digest(key)}, "op", "box"); err != nil {
		t.Fatal(err)
	}
}

func actions(t *testing.T, s *Store, name string) string {
	t.Helper()
	ev, err := s.Events(name)
	if err != nil {
		t.Fatal(err)
	}
	var a []string
	for _, e := range ev {
		a = append(a, e.Action)
	}
	return strings.Join(a, ",")
}

func TestValidNameAndAddress(t *testing.T) {
	for _, ok := range []string{"a", "architect", "aimem.worker-2", strings.Repeat("x", 64)} {
		if err := ValidName(ok); err != nil {
			t.Errorf("ValidName(%q) = %v", ok, err)
		}
	}
	for _, bad := range []string{"", "all", "Arch", "-x", ".x", "a:b", "a b", "a/b", strings.Repeat("x", 65), "é"} {
		if ValidName(bad) == nil {
			t.Errorf("ValidName(%q) accepted", bad)
		}
	}
	if got := Address("arch"); got != "local:arch" {
		t.Errorf("Address = %q", got)
	}
	for in, want := range map[string]string{"arch": "arch", "local:arch": "arch"} {
		if got, err := ParseAddress(in); err != nil || got != want {
			t.Errorf("ParseAddress(%q) = %q, %v", in, got, err)
		}
	}
	if _, err := ParseAddress("hub:arch"); kind(err) != "invalid" {
		t.Errorf("a hub address is accepted in the local registry: %v", err)
	}
}

func TestRegisterValidatesAndRefusesDuplicates(t *testing.T) {
	s, _ := open(t)
	register(t, s, "arch", "k1")
	if _, err := s.Register(NewName{Name: "arch", Client: "codex", Role: "r", KeyDigest: Digest("k2")}, "op", "box"); kind(err) != "exists" {
		t.Fatalf("a second registration of one name: %v", err)
	}
	cases := []NewName{
		{Name: "x", Client: "vim", Role: "r", KeyDigest: Digest("k")},
		{Name: "x", Client: "codex", Role: " ", KeyDigest: Digest("k")},
		{Name: "x", Client: "codex", Role: "two\nlines", KeyDigest: Digest("k")},
		{Name: "x", Client: "codex", Role: "r", KeyDigest: "k"},
		{Name: "all", Client: "codex", Role: "r", KeyDigest: Digest("k")},
	}
	for _, c := range cases {
		if _, err := s.Register(c, "op", "box"); kind(err) != "invalid" {
			t.Errorf("Register(%+v) = %v, want invalid", c, err)
		}
	}
	n, err := s.Get("arch")
	if err != nil {
		t.Fatal(err)
	}
	if n.Address != "local:arch" || n.Registry != "local" || n.State != "active" || !n.HasKey || n.KeyGeneration != 1 || n.Holder != "" || n.Owner != "op" || n.Host != "box" {
		t.Fatalf("registered name = %+v", n)
	}
}

func TestClaimTakeOverAndRefusals(t *testing.T) {
	s, _ := open(t)
	register(t, s, "arch", "k1")
	if _, err := s.Claim("arch", "wrong", "s1", false); kind(err) != "key" {
		t.Fatalf("claim without the key: %v", err)
	}
	n, err := s.Claim("arch", "k1", "s1", false)
	if err != nil || n.Holder != "s1" || n.Claim != 1 {
		t.Fatalf("claim = %+v, %v", n, err)
	}
	// The same session claiming again changes nothing.
	if n, err = s.Claim("arch", "k1", "s1", false); err != nil || n.Claim != 1 {
		t.Fatalf("repeated claim = %+v, %v", n, err)
	}
	if _, err := s.Claim("arch", "k1", "s2", false); kind(err) != "held" {
		t.Fatalf("a second live claim: %v", err)
	}
	if n, err = s.Claim("arch", "k1", "s2", true); err != nil || n.Holder != "s2" || n.Claim != 2 {
		t.Fatalf("take-over = %+v, %v", n, err)
	}
	if _, err := s.Claim("ghost", "k1", "s1", false); kind(err) != "not_found" {
		t.Fatalf("claim of an unknown name: %v", err)
	}
	if _, err := s.Claim("arch", "k1", "bad id", false); kind(err) != "invalid" {
		t.Fatalf("claim with a malformed session id: %v", err)
	}
	if got := actions(t, s, "arch"); got != "registered,claim_refused,claimed,claim_refused,taken_over,claim_refused" {
		t.Fatalf("history = %s", got)
	}
	// The refused malformed session id is recorded with a fixed reason
	// that echoes nothing of the input.
	ev, _ := s.Events("arch")
	if last := ev[len(ev)-1]; last.Detail != "the session id is not valid" || strings.Contains(last.Detail, "bad id") {
		t.Fatalf("the malformed session's record = %+v", last)
	}
}

func TestDisableReissueRevokeEndTheClaim(t *testing.T) {
	s, _ := open(t)
	register(t, s, "arch", "k1")
	mustClaim := func(key, session string) {
		t.Helper()
		if _, err := s.Claim("arch", key, session, false); err != nil {
			t.Fatal(err)
		}
	}
	mustClaim("k1", "s1")
	if n, err := s.SetState("arch", "disabled"); err != nil || n.Holder != "" || n.State != "disabled" {
		t.Fatalf("disable = %+v, %v", n, err)
	}
	if _, err := s.Claim("arch", "k1", "s1", false); kind(err) != "disabled" {
		t.Fatalf("claim of a disabled name: %v", err)
	}
	if _, err := s.SetState("arch", "active"); err != nil {
		t.Fatal(err)
	}
	mustClaim("k1", "s1")
	if n, err := s.SetKey("arch", Digest("k2")); err != nil || n.Holder != "" || n.KeyGeneration != 2 {
		t.Fatalf("reissue = %+v, %v", n, err)
	}
	if _, err := s.Claim("arch", "k1", "s1", false); kind(err) != "key" {
		t.Fatalf("claim with the old key: %v", err)
	}
	mustClaim("k2", "s1")
	if n, err := s.SetKey("arch", ""); err != nil || n.HasKey || n.Holder != "" {
		t.Fatalf("revoke = %+v, %v", n, err)
	}
	if _, err := s.Claim("arch", "k2", "s1", false); kind(err) != "key" {
		t.Fatalf("claim after revocation: %v", err)
	}
	want := "registered,claimed,disabled,claim_refused,enabled,claimed,key_reissued,claim_refused,claimed,key_revoked,claim_refused"
	if got := actions(t, s, "arch"); got != want {
		t.Fatalf("history = %s\nwant      %s", got, want)
	}
	if _, err := s.SetState("ghost", "disabled"); kind(err) != "not_found" {
		t.Fatalf("disable of an unknown name: %v", err)
	}
	if _, err := s.SetKey("ghost", ""); kind(err) != "not_found" {
		t.Fatalf("revoke of an unknown name: %v", err)
	}
}

func TestHoldsIsTheSessionLink(t *testing.T) {
	s, _ := open(t)
	register(t, s, "arch", "k1")
	check := func(session string, want bool, reason string) {
		t.Helper()
		holds, why, err := s.Holds("arch", session)
		if err != nil || holds != want || !strings.Contains(why, reason) {
			t.Fatalf("Holds(%q) = %v %q %v, want %v containing %q", session, holds, why, err, want, reason)
		}
	}
	check("s1", false, "is not claimed")
	if _, err := s.Claim("arch", "k1", "s1", false); err != nil {
		t.Fatal(err)
	}
	check("s1", true, "")
	check("", false, "no session id")
	check("s2", false, "this process has session id s2, and the claim records session s1")
	// The hook claims again with a new session id: the MCP server that
	// still presents the old one no longer holds the name.
	if _, err := s.Claim("arch", "k1", "s2", true); err != nil {
		t.Fatal(err)
	}
	check("s1", false, "this process has session id s1, and the claim records session s2")
	check("s2", true, "")
	if holds, why, err := s.Holds("ghost", "s1"); holds || err != nil || !strings.Contains(why, "no name ghost") {
		t.Fatalf("Holds of an unknown name = %v %q %v", holds, why, err)
	}
}

// A write that fails inside its transaction leaves the last complete state:
// no half registration, no claim without its record, no key without its
// record.
func TestInterruptedWriteLeavesTheLastCompleteState(t *testing.T) {
	s, _ := open(t)
	register(t, s, "arch", "k1")
	if _, err := s.Claim("arch", "k1", "s1", false); err != nil {
		t.Fatal(err)
	}
	before, _ := s.Get("arch")
	beforeEvents := actions(t, s, "arch")
	boom := errors.New("interrupted")
	for _, step := range []string{"register", "claim", "state", "key"} {
		s.fault = func(at string) error {
			if at == step {
				return boom
			}
			return nil
		}
		var err error
		switch step {
		case "register":
			_, err = s.Register(NewName{Name: "half", Client: "codex", Role: "r", KeyDigest: Digest("k")}, "op", "box")
		case "claim":
			_, err = s.Claim("arch", "k1", "s2", true)
		case "state":
			_, err = s.SetState("arch", "disabled")
		case "key":
			_, err = s.SetKey("arch", Digest("k2"))
		}
		s.fault = nil
		if !errors.Is(err, boom) {
			t.Fatalf("%s: err = %v", step, err)
		}
	}
	if _, err := s.Get("half"); kind(err) != "not_found" {
		t.Fatalf("an interrupted registration left a name: %v", err)
	}
	after, _ := s.Get("arch")
	if after != before || actions(t, s, "arch") != beforeEvents {
		t.Fatalf("an interrupted write changed the state:\n%+v\n%+v", before, after)
	}
	if _, err := s.Claim("arch", "k1", "s1", false); err != nil {
		t.Fatalf("the store does not work after the interrupted writes: %v", err)
	}
}

// No key reaches the store: only its digest, and no refusal names a key.
func TestNoKeyInTheStore(t *testing.T) {
	s, root := open(t)
	const key = "aimem-name-key-SECRETVALUE"
	register(t, s, "arch", key)
	s.Claim("arch", "wrong-"+key, "s1", false)
	s.Claim("arch", key, "s1", false)
	s.Claim("arch", key, "s2", false)
	s.Close()
	raw, err := os.ReadFile(filepath.Join(Dir(root), "messages.db"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "SECRETVALUE") {
		t.Fatal("the messages database holds a key")
	}
	if !strings.Contains(string(raw), Digest(key)) {
		t.Fatal("the database does not hold the key's digest; the test reads the wrong file")
	}
}

func TestStoreFileIsPrivate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX modes")
	}
	_, root := open(t)
	for path, want := range map[string]os.FileMode{Dir(root): 0o700, filepath.Join(Dir(root), "messages.db"): 0o600} {
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != want {
			t.Errorf("%s has mode %o, want %o", path, fi.Mode().Perm(), want)
		}
	}
}

func TestNewerSchemaIsRefused(t *testing.T) {
	s, root := open(t)
	if _, err := s.db.Exec("PRAGMA user_version = 99"); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if _, err := Open(root); err == nil || !strings.Contains(err.Error(), "newer") {
		t.Fatalf("Open of a newer schema = %v", err)
	}
}

// ReissueKey refuses, in its write, a destination that holds another
// name's current key, and accepts the name's own key, nobody's key, no
// file, and a request that does not say (an older client).
func TestReissueKeyChecksTheReplacedKey(t *testing.T) {
	s, _ := open(t)
	register(t, s, "arch", "ka")
	register(t, s, "work", "kw")
	ptr := func(v string) *string { return &v }
	if _, err := s.ReissueKey("arch", Digest("ka2"), ptr(Digest("kw"))); kind(err) != "other_key" || !strings.Contains(err.Error(), "local:work") {
		t.Fatalf("over another name's key: %v", err)
	}
	if n, _ := s.Claim("arch", "ka", "s1", false); n.KeyGeneration != 1 {
		t.Fatalf("a refused reissue changed the key: %+v", n)
	}
	if _, err := s.ReissueKey("arch", Digest("ka2"), ptr("XY")); kind(err) != "invalid" {
		t.Fatalf("a malformed replaced digest: %v", err)
	}
	for i, replaces := range []*string{ptr(Digest("ka")), ptr(Digest("ka")), ptr(""), nil} {
		if i == 1 {
			replaces = ptr(Digest("stale")) // nobody's key
		}
		if _, err := s.ReissueKey("arch", Digest("n"+strconv.Itoa(i)), replaces); err != nil {
			t.Fatalf("case %d: %v", i, err)
		}
	}
	if _, err := s.Claim("work", "kw", "s2", false); err != nil {
		t.Fatal(err)
	}
}

// notAKeyAt, for bind (SaveBinding) and unbind (RemoveBinding): a read
// that fails after the file opened is refused with nothing changed; a key
// with white space around it, as ReadKey reads it, is a key; a short file
// that is no key is replaced and removed as before.
func TestBindingWritersKeepWhatTheyCannotRead(t *testing.T) {
	root, dir := t.TempDir(), t.TempDir()
	c, err := Canonical(dir)
	if err != nil {
		t.Fatal(err)
	}
	bp := BindingPath(root, c)
	if err := os.MkdirAll(filepath.Dir(bp), 0o700); err != nil {
		t.Fatal(err)
	}
	key, _ := NewKey()
	put := func(text string) []byte {
		t.Helper()
		if err := os.WriteFile(bp, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return []byte(text)
	}
	same := func(want []byte) {
		t.Helper()
		if b, err := os.ReadFile(bp); err != nil || string(b) != string(want) {
			t.Fatalf("the file at the binding path changed: %q %v", b, err)
		}
	}
	want := put(key + "\n")
	real := readBindingFile
	t.Cleanup(func() { readBindingFile = real })
	readBindingFile = func(io.Reader) ([]byte, error) { return nil, errors.New("injected read failure") }
	if _, _, err := SaveBinding(root, dir, "arch", ""); err == nil || !strings.Contains(err.Error(), "cannot be read") {
		t.Fatalf("bind over an unreadable file: %v", err)
	}
	if _, err := RemoveBinding(root, dir); err == nil || !strings.Contains(err.Error(), "cannot be read") {
		t.Fatalf("unbind of an unreadable file: %v", err)
	}
	readBindingFile = real
	same(want)
	want = put("  \t" + key + " \r\n\n")
	for _, err := range []error{func() error { _, _, err := SaveBinding(root, dir, "arch", ""); return err }(), func() error { _, err := RemoveBinding(root, dir); return err }()} {
		if err == nil || !strings.Contains(err.Error(), "holds a name key") {
			t.Fatalf("a key with white space around it: %v", err)
		}
	}
	same(want)
	put("x")
	if _, _, err := SaveBinding(root, dir, "arch", ""); err != nil {
		t.Fatalf("bind over a short file that is no key: %v", err)
	}
	if _, err := RemoveBinding(root, dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(bp); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unbind left the binding: %v", err)
	}
}

// rollBack15 takes step 15 out: the mark of a critical message.
const rollBack15 = rollBack16 + `ALTER TABLE messages DROP COLUMN critical; `

// rollBack16 takes step 16 out: the member records.
const rollBack16 = `DROP TABLE members; `
