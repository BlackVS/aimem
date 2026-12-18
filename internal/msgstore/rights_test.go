package msgstore

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

var hubThird = HubActor{UserID: "u-third", TokenID: "t-third"}

// rightsHub is a hub store with t1 and t2 of hubOwner and x of hubOther,
// none claimed.
func rightsHub(t *testing.T) *Store {
	t.Helper()
	s, _ := openHub(t)
	for _, n := range []string{"t1", "t2"} {
		if _, err := s.HubRegister(n, "codex", "role of "+n, hubOwner.UserID, hubAdmin); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.HubRegister("x", "codex", "role of x", hubOther.UserID, hubAdmin); err != nil {
		t.Fatal(err)
	}
	return s
}

func countEvents(t *testing.T, s *Store, name, action string) int {
	t.Helper()
	var n int
	if err := s.db.QueryRow(`SELECT count(*) FROM name_events WHERE name = ? AND action = ?`, name, action).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// Table 1 of comment 924, in the store: who gives, withdraws and lists a
// right on t1 (hubOwner's).
func TestRightsByCaller(t *testing.T) {
	s := rightsHub(t)
	unknown := func(err error) bool {
		var r *Refusal
		return errors.As(err, &r) && r.Kind == "not_found" && r.Reason == "no hub name t1 is registered for you"
	}

	// The owner gives, lists and withdraws.
	r, err := s.HubAllow("t1", "x", hubOwner)
	if err != nil || r.Name != "hub:t1" || r.Sender != "hub:x" || r.GivenAt == "" {
		t.Fatalf("the owner's allow: %+v, %v", r, err)
	}
	if rs, err := s.HubRights("t1", hubOwner); err != nil || len(rs) != 1 || rs[0] != r {
		t.Fatalf("the owner's rights: %+v, %v", rs, err)
	}

	// Another hub user: the answer for a name that is not there, for each
	// call, and nothing changes.
	if _, err := s.HubAllow("t1", "y", hubOther); !unknown(err) {
		t.Fatalf("another user's allow: %v", err)
	}
	if err := s.HubDisallow("t1", "x", hubOther); !unknown(err) {
		t.Fatalf("another user's disallow: %v", err)
	}
	if _, err := s.HubRights("t1", hubOther); !unknown(err) {
		t.Fatalf("another user's rights: %v", err)
	}
	if _, err := s.HubAllow("nope", "x", hubOther); err == nil || err.Error() != strings.Replace(errHubUnknown("t1").Error(), "t1", "nope", 1) {
		t.Fatalf("a name that is not there: %v", err)
	}
	if rs, _ := s.HubRights("", hubOther); len(rs) != 0 {
		t.Fatalf("another user lists %+v", rs)
	}

	// The administrator: refused a give, lists every right, withdraws.
	if _, err := s.HubAllow("t1", "y", hubAdmin); refusalKind(err) != "owner_only" {
		t.Fatalf("the administrator's allow: %v", err)
	}
	if _, err := s.HubAllow("x", "t1", hubOther); err != nil {
		t.Fatal(err)
	}
	if rs, err := s.HubRights("", hubAdmin); err != nil || len(rs) != 2 {
		t.Fatalf("the administrator's rights: %+v, %v", rs, err)
	}
	if rs, err := s.HubRights("", hubOwner); err != nil || len(rs) != 1 || rs[0].Name != "hub:t1" {
		t.Fatalf("the owner lists only the rights on their names: %+v, %v", rs, err)
	}
	if err := s.HubDisallow("t1", "x", hubAdmin); err != nil {
		t.Fatalf("the administrator's disallow: %v", err)
	}
	if rs, _ := s.HubRights("t1", hubOwner); len(rs) != 0 {
		t.Fatalf("after the administrator's disallow: %+v", rs)
	}
	if countEvents(t, s, "t1", "allowed") != 1 || countEvents(t, s, "t1", "disallowed") != 1 {
		t.Fatal("the history does not hold one allow and one disallow")
	}
	var actor string
	s.db.QueryRow(`SELECT actor FROM name_events WHERE name = 't1' AND action = 'disallowed'`).Scan(&actor)
	if actor != "admin env" {
		t.Fatalf("the disallow is recorded for %q", actor)
	}

	// Malformed names and a right to itself are refused before the store.
	for _, c := range [][2]string{{"T 1", "x"}, {"t1", "x y"}, {"t1", "local:x"}, {"t1", "t1"}, {"t1", "hub:t1"}} {
		if _, err := s.HubAllow(c[0], c[1], hubOwner); refusalKind(err) != "invalid" {
			t.Errorf("allow %q from %q: %v", c[0], c[1], err)
		}
	}
}

// Giving tells the giver nothing about the sender: an unregistered name,
// another owner's and the giver's own answer alike, field for field but
// the sender (Q3 of comment 924).
func TestAllowSaysNothingOfTheSender(t *testing.T) {
	s := rightsHub(t)
	at := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	s.clock = func() time.Time { return at }
	var shapes []string
	for _, sender := range []string{"never-registered", "x", "t2"} {
		r, err := s.HubAllow("t1", sender, hubOwner)
		if err != nil {
			t.Fatalf("allow from %s: %v", sender, err)
		}
		r.Sender = "S"
		b, _ := json.Marshal(r)
		shapes = append(shapes, string(b))
	}
	if shapes[0] != shapes[1] || shapes[1] != shapes[2] {
		t.Fatalf("the answers differ by the sender:\n%s", strings.Join(shapes, "\n"))
	}
}

// A rerun of a give or a withdraw completes it and changes nothing; a
// stopped one leaves no right and no record (the fault model).
func TestRightRerunAndInterruption(t *testing.T) {
	s := rightsHub(t)
	first, err := s.HubAllow("t1", "x", hubOwner)
	if err != nil {
		t.Fatal(err)
	}
	again, err := s.HubAllow("t1", "hub:x", hubOwner)
	if err != nil || again != first {
		t.Fatalf("the rerun: %+v, %v; first %+v", again, err, first)
	}
	if countEvents(t, s, "t1", "allowed") != 1 {
		t.Fatal("a rerun recorded a second give")
	}
	for range 2 {
		if err := s.HubDisallow("t1", "x", hubOwner); err != nil {
			t.Fatal(err)
		}
	}
	if countEvents(t, s, "t1", "disallowed") != 1 {
		t.Fatal("a rerun recorded a second withdrawal")
	}

	stop := func(step string) {
		s.fault = func(at string) error {
			if at == step {
				return errors.New("stopped")
			}
			return nil
		}
	}
	stop("allow")
	if _, err := s.HubAllow("t1", "x", hubOwner); err == nil {
		t.Fatal("the stopped allow succeeded")
	}
	s.fault = nil
	if rs, _ := s.HubRights("t1", hubOwner); len(rs) != 0 || countEvents(t, s, "t1", "allowed") != 1 {
		t.Fatalf("a stopped allow left %+v", rs)
	}
	if _, err := s.HubAllow("t1", "x", hubOwner); err != nil {
		t.Fatal(err)
	}
	stop("disallow")
	if err := s.HubDisallow("t1", "x", hubOwner); err == nil {
		t.Fatal("the stopped disallow succeeded")
	}
	s.fault = nil
	if rs, _ := s.HubRights("t1", hubOwner); len(rs) != 1 || countEvents(t, s, "t1", "disallowed") != 1 {
		t.Fatalf("a stopped disallow changed %+v", rs)
	}
	if err := s.HubDisallow("t1", "x", hubOwner); err != nil {
		t.Fatal(err)
	}
	if rs, _ := s.HubRights("t1", hubOwner); len(rs) != 0 {
		t.Fatalf("the rerun of a stopped disallow left %+v", rs)
	}
}

// A3 of comment 925: a right given to a name that is not registered, which
// the administrator later registers for a third user, shows the same row
// before and after.
func TestRightToANameRegisteredLater(t *testing.T) {
	s := rightsHub(t)
	if _, err := s.HubAllow("t1", "late", hubOwner); err != nil {
		t.Fatal(err)
	}
	before, err := s.HubRights("t1", hubOwner)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.HubRegister("late", "codex", "r", hubThird.UserID, hubAdmin); err != nil {
		t.Fatal(err)
	}
	after, err := s.HubRights("t1", hubOwner)
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatalf("rights changed with the registration: %+v then %+v, %v", before, after, err)
	}
	b, _ := json.Marshal(after)
	for _, word := range []string{hubThird.UserID, "codex", "active", "state", "owner"} {
		if strings.Contains(string(b), word) {
			t.Fatalf("rights shows %q: %s", word, b)
		}
	}
}

// A failed read of the rights table is an error, never an empty list.
func TestRightsReadFailureIsAnError(t *testing.T) {
	s := rightsHub(t)
	if _, err := s.db.Exec(`DROP TABLE rights`); err != nil {
		t.Fatal(err)
	}
	if rs, err := s.HubRights("t1", hubOwner); err == nil {
		t.Fatalf("a failed read answered %+v", rs)
	}
	if rs, err := s.HubRights("", hubAdmin); err == nil {
		t.Fatalf("a failed read answered %+v", rs)
	}
	if _, err := s.HubAllow("t1", "x", hubOwner); err == nil {
		t.Fatal("a give succeeded without its table")
	}
	if err := s.HubDisallow("t1", "x", hubOwner); err == nil {
		t.Fatal("a withdrawal succeeded without its table")
	}
}

// The directory with a live claim on a store whose rights cannot be read
// is an error, never a shorter list (the external review of return 1: no
// test reached it).
func TestDirectoryReadFailureIsAnError(t *testing.T) {
	s, h := hubOwners(t)
	if d, err := s.HubDirectory("a", "hs-a", h["a"], hubOwner); err != nil || len(d) == 0 {
		t.Fatalf("the directory before: %+v %v", d, err)
	}
	if _, err := s.db.Exec(`DROP TABLE rights`); err != nil {
		t.Fatal(err)
	}
	if d, err := s.HubDirectory("a", "hs-a", h["a"], hubOwner); err == nil {
		t.Fatalf("a failed read answered %+v", d)
	}
}

// The directory's own-owner part (A2 of comment 925): the other names of
// the session's owner, each by its address, role and whether it is enabled,
// and nothing of another owner's. Only the session that holds the name
// with its handle reads it.
func TestDirectory(t *testing.T) {
	s, h := hubOwners(t)
	if _, err := s.HubRegister("c", "claude-code", "role of c", hubOwner.UserID, hubAdmin); err != nil {
		t.Fatal(err)
	}
	if _, err := s.HubSetState("c", "disabled", hubAdmin); err != nil {
		t.Fatal(err)
	}
	if _, err := s.HubAllow("a", "x", hubOwner); err != nil {
		t.Fatal(err)
	}
	if _, err := s.HubAllow("x", "a", hubOther); err != nil {
		t.Fatal(err)
	}
	d, err := s.HubDirectory("a", "hs-a", h["a"], hubOwner)
	if err != nil {
		t.Fatal(err)
	}
	// a's own owner's names, and x, whose owner gave a the right.
	want := []DirEntry{{Address: "hub:b", Role: "the worker", Enabled: true}, {Address: "hub:c", Role: "role of c", Enabled: false},
		{Address: "hub:x", Role: "another owner's agent", Enabled: true}}
	if !reflect.DeepEqual(d, want) {
		t.Fatalf("the directory: %+v", d)
	}
	b, _ := json.Marshal(d[0])
	var fields map[string]any
	json.Unmarshal(b, &fields)
	keys := []string{}
	for k := range fields {
		keys = append(keys, k)
	}
	if len(keys) != 3 || fields["address"] == nil || fields["role"] == nil || fields["enabled"] == nil {
		t.Fatalf("a directory entry holds %v", keys)
	}

	// x's directory: of hubOwner's names only a, which gave x the right;
	// after the withdrawal nothing.
	if d, err := s.HubDirectory("x", "hs-x", h["x"], hubOther); err != nil || !reflect.DeepEqual(d, []DirEntry{{Address: "hub:a", Role: "the worker", Enabled: true}}) {
		t.Fatalf("x's directory: %+v, %v", d, err)
	}
	if err := s.HubDisallow("a", "x", hubOwner); err != nil {
		t.Fatal(err)
	}
	if d, err := s.HubDirectory("x", "hs-x", h["x"], hubOther); err != nil || len(d) != 0 {
		t.Fatalf("x's directory after the withdrawal: %+v, %v", d, err)
	}

	// Only the holder with its handle; the administrator and another user
	// are answered as for a name that is not theirs.
	for _, c := range []struct {
		session, handle string
		by              HubActor
		kind            string
	}{
		{"hs-a", "aimem-claim-handle-wrong", hubOwner, "not_holder"},
		{"hs-other", h["a"], hubOwner, "not_holder"},
		{"hs-a", h["a"], hubOther, "not_found"},
		{"hs-a", h["a"], hubAdmin, "not_found"},
	} {
		if _, err := s.HubDirectory("a", c.session, c.handle, c.by); refusalKind(err) != c.kind {
			t.Errorf("%+v: %v", c, err)
		}
	}
}

// Step 11 keeps every record of a name's history and takes the new ones.
func TestMigrate11KeepsTheHistory(t *testing.T) {
	s := rightsHub(t)
	var before int
	s.db.QueryRow(`SELECT count(*) FROM name_events`).Scan(&before)
	if _, err := s.db.Exec(rollBack11 + `PRAGMA user_version = 10`); err != nil {
		t.Fatal(err)
	}
	if err := s.migrate(); err != nil {
		t.Fatal(err)
	}
	var after int
	s.db.QueryRow(`SELECT count(*) FROM name_events`).Scan(&after)
	if after != before || before == 0 {
		t.Fatalf("%d records before the step, %d after", before, after)
	}
	if _, err := s.HubAllow("t1", "x", hubOwner); err != nil {
		t.Fatalf("an allow after the step: %v", err)
	}
}
