package msgstore

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// memberReq is a request that differs from the plain one by edit: a worker
// in Codex, or an architect in Claude Code, of the project demo.
func memberReq(t *testing.T, role, name string, edit ...func(*MemberRequest)) MemberRequest {
	t.Helper()
	r := MemberRequest{Name: name, Client: "codex", Project: "demo", Hub: "team", Dir: filepath.Join(t.TempDir(), name), Role: role, ReportsTo: "architect", KeyDigest: Digest("k-" + name)}
	if role == "architect" {
		r.Client, r.ReportsTo, r.Sole = "claude-code", "", true
	}
	for _, e := range edit {
		e(&r)
	}
	return r
}

func putMember(t *testing.T, s *Store, r MemberRequest) MemberResult {
	t.Helper()
	out, err := s.PutMember(r, "op", "box")
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// refusedMember runs the request as a check and as a write: both refuse with
// the same words, and neither changes a row.
func refusedMember(t *testing.T, s *Store, r MemberRequest, kind string, wants ...string) {
	t.Helper()
	before := memberRows(t, s)
	res, err := s.CheckMembers([]MemberRequest{r}, "op", "box")
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.PutMember(r, "op", "box")
	var ref *Refusal
	if !errors.As(err, &ref) || ref.Kind != kind || res[0].Refused != ref.Reason || res[0].Kind != kind {
		t.Fatalf("write: %v\ncheck: %+v\nwant the kind %s", err, res[0], kind)
	}
	for _, w := range wants {
		if !strings.Contains(ref.Reason, w) {
			t.Fatalf("no %q in: %s", w, ref.Reason)
		}
	}
	if after := memberRows(t, s); after != before {
		t.Fatalf("a refusal changed the store:\n%s\nwas\n%s", after, before)
	}
}

// memberRows is every row the command may write, as text.
func memberRows(t *testing.T, s *Store) string {
	t.Helper()
	var b strings.Builder
	for _, q := range []string{
		`SELECT name||'|'||client||'|'||checkout||'|'||role||'|'||state||'|'||key_digest||'|'||updated_at FROM names ORDER BY name`,
		`SELECT name||'|'||holder||'|'||generation FROM claims ORDER BY name`,
		`SELECT name||'|'||action||'|'||detail FROM name_events ORDER BY id`,
		`SELECT name||'|'||enabled||'|'||per_hour||'|'||updated_at||'|'||updated_by FROM wake_settings ORDER BY name`,
		`SELECT name||'|'||project||'|'||hub||'|'||dir||'|'||role||'|'||lead||'|'||sole||'|'||recorded_at||'|'||recorded_by||'|'||updated_at FROM members ORDER BY name`,
	} {
		rows, err := s.db.Query(q)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var v string
			if err := rows.Scan(&v); err != nil {
				t.Fatal(err)
			}
			b.WriteString(v + "\n")
		}
		rows.Close()
		b.WriteString("--\n")
	}
	return b.String()
}

func TestMemberNewAndAgain(t *testing.T) {
	s := memberStore(t)
	arch, work := memberReq(t, "architect", "arch"), memberReq(t, "worker", "work")
	res, err := s.CheckMembers([]MemberRequest{func() MemberRequest { r := arch; r.KeyDigest = ""; return r }(), work}, "op", "box")
	if err != nil {
		t.Fatal(err)
	}
	// A check sees the lead that the same command brings, and writes nothing.
	if !res[0].Registered || res[1].Refused != "" || res[1].Member.Lead != "arch" || strings.Contains(memberRows(t, s), "arch") {
		t.Fatalf("%+v\n%s", res, memberRows(t, s))
	}
	if r := putMember(t, s, arch); !r.Registered || !r.Recorded || !r.WakeSet || !r.Wake.On || r.Wake.PerHour != WakeBound || r.Member.Lead != "" || r.Member.RecordedBy != "op" {
		t.Fatalf("%+v", r)
	}
	if r := putMember(t, s, work); r.Member.Lead != "arch" || r.Member.State != "active" || r.Member.Client != "codex" {
		t.Fatalf("%+v", r)
	}
	n, err := s.Get("work")
	if err != nil || n.Role != "the worker of project demo" || n.Checkout != work.Dir {
		t.Fatalf("%+v %v", n, err)
	}
	// A second run writes nothing: waking a person turned off stays off, and
	// a bound they set stays.
	if _, err := s.SetWakeBound("work", 7, "op"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetWake("work", false, "op"); err != nil {
		t.Fatal(err)
	}
	before := memberRows(t, s)
	for _, q := range []MemberRequest{arch, work} {
		if r := putMember(t, s, q); r.Registered || r.Recorded || r.Moved || r.WakeSet {
			t.Fatalf("a second run: %+v", r)
		}
	}
	if after := memberRows(t, s); after != before {
		t.Fatalf("a second run changed:\n%s\nwas\n%s", after, before)
	}
	if r := putMember(t, s, work); r.Wake.On || r.Wake.PerHour != 7 {
		t.Fatalf("waking: %+v", r.Wake)
	}
	// The members are the messages' names: the worker reaches its lead.
	if ms, err := s.Members(); err != nil || len(ms) != 2 || ms[1].Address != "local:work" {
		t.Fatalf("%+v %v", ms, err)
	}
}

func memberStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

// A name registered by hand: what is adopted and what refuses it.
func TestMemberOfAnExistingName(t *testing.T) {
	byHand := func(t *testing.T) *Store {
		s := memberStore(t)
		if _, err := s.Register(NewName{Name: "arch", Client: "claude-code", Role: "my own words", Checkout: "/elsewhere", KeyDigest: Digest("k-arch")}, "op", "box"); err != nil {
			t.Fatal(err)
		}
		return s
	}
	t.Run("adopted, held, waking never set", func(t *testing.T) {
		s := byHand(t)
		if _, err := s.Claim("arch", "k-arch", "s1", false); err != nil {
			t.Fatal(err)
		}
		r := putMember(t, s, memberReq(t, "architect", "arch"))
		if r.Registered || !r.Recorded || !r.WakeSet || !r.Wake.On || r.Holder != "s1" {
			t.Fatalf("%+v", r)
		}
		if n, _ := s.Get("arch"); n.Role != "my own words" || n.Checkout != "/elsewhere" || n.KeyGeneration != 1 || n.Holder != "s1" {
			t.Fatalf("the registration changed: %+v", n)
		}
	})
	t.Run("waking set before stays", func(t *testing.T) {
		for _, set := range []func(*Store) error{
			func(s *Store) error { _, err := s.SetWake("arch", false, "op"); return err },
			func(s *Store) error { _, err := s.SetWakeBound("arch", 3, "op"); return err }, // the bound alone
			func(s *Store) error { _, err := s.SetWake("arch", true, "op"); return err },
		} {
			s := byHand(t)
			if err := set(s); err != nil {
				t.Fatal(err)
			}
			was, _ := s.WakeSettings("arch")
			if r := putMember(t, s, memberReq(t, "architect", "arch")); r.WakeSet || r.Wake != was[0] {
				t.Fatalf("%+v, was %+v", r.Wake, was[0])
			}
		}
	})
	for name, c := range map[string]struct {
		before func(*Store) error
		edit   func(*MemberRequest)
		kind   string
		wants  []string
	}{
		"another client":          {nil, func(r *MemberRequest) { r.Client = "codex" }, "exists", []string{"local:arch is registered for the client claude-code, not codex", "take another name"}},
		"disabled":                {func(s *Store) error { _, err := s.SetState("arch", "disabled"); return err }, nil, "disabled", []string{"`aimem names enable arch`"}},
		"key missing":             {nil, func(r *MemberRequest) { r.KeyDigest = "" }, "key", []string{"`aimem names reissue-key arch`"}},
		"key wrong":               {nil, func(r *MemberRequest) { r.KeyDigest = Digest("other") }, "key", []string{"does not hold the current key", "`aimem names reissue-key arch`"}},
		"key revoked":             {func(s *Store) error { _, err := s.SetKey("arch", ""); return err }, nil, "key", []string{"is revoked", "`aimem names reissue-key arch`"}},
		"key revoked and no file": {func(s *Store) error { _, err := s.SetKey("arch", ""); return err }, func(r *MemberRequest) { r.KeyDigest = "" }, "key", []string{"is revoked"}},
	} {
		t.Run(name, func(t *testing.T) {
			s := byHand(t)
			if c.before != nil {
				if err := c.before(s); err != nil {
					t.Fatal(err)
				}
			}
			r := memberReq(t, "architect", "arch")
			if c.edit != nil {
				c.edit(&r)
			}
			refusedMember(t, s, r, c.kind, c.wants...)
		})
	}
	t.Run("a new name with another name's key", func(t *testing.T) {
		s := byHand(t)
		refusedMember(t, s, memberReq(t, "architect", "new", func(r *MemberRequest) { r.KeyDigest = Digest("k-arch") }), "other_key", "current key of local:arch")
	})
}

// A recorded member against a request that differs from its record, by the
// command line or by a process that changed since.
func TestMemberAgainstItsRecord(t *testing.T) {
	setUp := func(t *testing.T) (*Store, MemberRequest, MemberRequest) {
		s := memberStore(t)
		a, w := memberReq(t, "architect", "arch"), memberReq(t, "worker", "work")
		putMember(t, s, a)
		putMember(t, s, w)
		return s, a, w
	}
	for name, c := range map[string]struct {
		edit  func(*MemberRequest)
		kind  string
		wants []string
	}{
		"another project":        {func(r *MemberRequest) { r.Project = "other" }, "exists", []string{"member of project demo on the hub team, not of other on team"}},
		"the project of a hub":   {func(r *MemberRequest) { r.Hub = "second" }, "exists", []string{"project demo on the hub team, not on second", "`--hub team`"}},
		"another role":           {func(r *MemberRequest) { r.Role = "reviewer" }, "exists", []string{"as the worker of project demo, not as its reviewer"}},
		"now answers to nobody":  {func(r *MemberRequest) { r.ReportsTo = "" }, "exists", []string{"with the lead local:arch", "reports to the person"}},
		"now reports to another": {func(r *MemberRequest) { r.ReportsTo = "chief" }, "exists", []string{"with the lead local:arch", "the role chief, which nobody holds"}},
		"another folder":         {func(r *MemberRequest) { r.Dir += "2" }, "exists", []string{"is recorded with the folder"}},
		"a folder said to be gone that is not the recorded one": {func(r *MemberRequest) { r.Dir += "2"; r.WasDir = r.Dir + "3" }, "exists", []string{"is recorded with the folder"}},
	} {
		t.Run(name, func(t *testing.T) {
			s, _, w := setUp(t)
			c.edit(&w)
			refusedMember(t, s, w, c.kind, c.wants...)
		})
	}
	t.Run("the architect now has a lead", func(t *testing.T) {
		s, a, _ := setUp(t)
		a.ReportsTo = "chief"
		refusedMember(t, s, a, "exists", "with the lead the person")
	})
	t.Run("the recorded folder is gone", func(t *testing.T) {
		s, _, w := setUp(t)
		w.WasDir, w.Dir = w.Dir, w.Dir+"2"
		if r := putMember(t, s, w); !r.Moved || r.Recorded || r.WakeSet || r.Member.Dir != w.Dir || r.Member.Lead != "arch" {
			t.Fatalf("%+v", r)
		}
	})
}

// The role's holder, the lead and the folder among the other members.
func TestMemberAmongOthers(t *testing.T) {
	s := memberStore(t)
	refusedMember(t, s, memberReq(t, "worker", "work"), "not_found", "local:work has no lead", "reports to architect", "--member architect:NAME:CLIENT:DIR")
	arch := memberReq(t, "architect", "arch")
	putMember(t, s, arch)
	refusedMember(t, s, memberReq(t, "architect", "arch2"), "exists", "local:arch is already the architect of project demo", arch.Dir, "one holder")
	refusedMember(t, s, memberReq(t, "worker", "work", func(r *MemberRequest) { r.Dir = arch.Dir }), "exists", "is the folder of the member local:arch")
	// The project's name on another hub is another project: its worker has no
	// lead here, and its architect is no second one.
	refusedMember(t, s, memberReq(t, "worker", "work", func(r *MemberRequest) { r.Hub = "second" }), "not_found", "has no lead")
	putMember(t, s, memberReq(t, "architect", "arch2", func(r *MemberRequest) { r.Hub = "second" }))
	// So is another project on the same hub.
	refusedMember(t, s, memberReq(t, "worker", "work", func(r *MemberRequest) { r.Project = "other" }), "not_found", "no member of project other")
	putMember(t, s, memberReq(t, "architect", "arch3", func(r *MemberRequest) { r.Project = "other" }))
	// Any other role has as many holders as wanted, and needs no code: the
	// role reviewer is only in this test.
	for _, n := range []string{"w1", "w2"} {
		putMember(t, s, memberReq(t, "worker", n))
	}
	for _, n := range []string{"r1", "r2"} {
		if r := putMember(t, s, memberReq(t, "reviewer", n)); r.Member.Lead != "arch" {
			t.Fatalf("%+v", r)
		}
	}
	// A role that got a second level later has two holders already.
	refusedMember(t, s, memberReq(t, "junior", "j", func(r *MemberRequest) { r.ReportsTo = "reviewer" }), "exists", "more than one lead", "local:r1 and local:r2")
	// The folder of a disabled member is free for another.
	if _, err := s.SetState("w1", "disabled"); err != nil {
		t.Fatal(err)
	}
	ms, _ := s.Members()
	putMember(t, s, memberReq(t, "worker", "w3", func(r *MemberRequest) {
		for _, m := range ms {
			if m.Name == "w1" {
				r.Dir = m.Dir
			}
		}
	}))
}

func TestMemberRequestFields(t *testing.T) {
	s := memberStore(t)
	// A write of a new name needs its key; a check does not.
	for _, digest := range []string{"", "short"} {
		_, err := s.PutMember(memberReq(t, "architect", "arch", func(r *MemberRequest) { r.KeyDigest = digest }), "op", "box")
		var ref *Refusal
		if !errors.As(err, &ref) || ref.Kind != "key" || !strings.Contains(ref.Reason, "is not registered and has no key") {
			t.Fatalf("the digest %q: %v", digest, err)
		}
	}
	for name, edit := range map[string]func(*MemberRequest){
		"name":          func(r *MemberRequest) { r.Name = "Arch" },
		"client":        func(r *MemberRequest) { r.Client = "opencode" },
		"no project":    func(r *MemberRequest) { r.Project = "" },
		"no hub":        func(r *MemberRequest) { r.Hub = "" },
		"no role":       func(r *MemberRequest) { r.Role = "" },
		"long role":     func(r *MemberRequest) { r.Role = strings.Repeat("r", 33) },
		"no folder":     func(r *MemberRequest) { r.Dir = "" },
		"relative":      func(r *MemberRequest) { r.Dir = "demo" },
		"two lines":     func(r *MemberRequest) { r.Dir += "\nx" },
		"a long folder": func(r *MemberRequest) { r.Dir += strings.Repeat("x", 1024) },
	} {
		t.Run(name, func(t *testing.T) { refusedMember(t, s, memberReq(t, "architect", "arch", edit), "invalid") })
	}
	// The registration checks a new name's folder too; a name that is there
	// has only the member's own check.
	putMember(t, s, memberReq(t, "architect", "arch"))
	for _, tail := range []string{"\nx", "\x1b[31m", "\u2028", "\xff", strings.Repeat("x", 1024)} {
		refusedMember(t, s, memberReq(t, "architect", "arch", func(r *MemberRequest) { r.Dir += tail }), "invalid", "is not one line of text of at most 1024 bytes")
	}
}

// Registration, record and waking are one write: a stop at any of its steps
// leaves none of them.
func TestMemberIsOneWrite(t *testing.T) {
	for _, at := range []string{"register", "member", "waking"} {
		s := memberStore(t)
		before := memberRows(t, s)
		s.fault = func(step string) error {
			if step == at {
				return errors.New("stopped")
			}
			return nil
		}
		if _, err := s.PutMember(memberReq(t, "architect", "arch"), "op", "box"); err == nil || err.Error() != "stopped" {
			t.Fatalf("%s: %v", at, err)
		}
		if after := memberRows(t, s); after != before {
			t.Fatalf("%s left:\n%s", at, after)
		}
		s.fault = nil
		putMember(t, s, memberReq(t, "architect", "arch"))
	}
}

// Step 16 on both stores: a stop before its commit leaves the file as it
// was, and the names keep their rows.
func TestMigrationToVersion16(t *testing.T) {
	for file, open := range map[string]func(string) (*Store, error){localFile: Open, hubFile: OpenHub} {
		root := t.TempDir()
		s, err := open(root)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.Exec(rollBack16 + `PRAGMA user_version = 15`); err != nil {
			t.Fatal(err)
		}
		s.Close()
		path := filepath.Join(Dir(root), file)
		before, _ := os.ReadFile(path)
		beforeMigrateCommit = func() error { return errors.New("stopped before the commit") }
		_, err = open(root)
		beforeMigrateCommit = nil
		if err == nil || !strings.Contains(err.Error(), "stopped before the commit") {
			t.Fatalf("%s: %v", file, err)
		}
		if after, _ := os.ReadFile(path); string(after) != string(before) {
			t.Fatalf("%s: a stop changed the file", file)
		}
		if s, err = open(root); err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		var v, n int
		s.db.QueryRow(`PRAGMA user_version`).Scan(&v)
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM members`).Scan(&n); err != nil || v != 16 || n != 0 {
			t.Fatalf("%s: version %d, %d members, %v", file, v, n, err)
		}
		s.Close()
	}
}

// Bindings lists every local binding and refuses a file it cannot place.
func TestBindingsOfTheMachine(t *testing.T) {
	root := t.TempDir()
	if b, err := Bindings(root); err != nil || len(b) != 0 {
		t.Fatalf("%v %v", b, err)
	}
	a, b := t.TempDir(), t.TempDir()
	for d, n := range map[string]string{a: "arch", b: "work"} {
		if _, _, err := SaveBinding(root, d, n, ""); err != nil {
			t.Fatal(err)
		}
	}
	dir := filepath.Join(KeysDir(root), "bindings")
	for _, other := range []string{"x.hub.json", "y.json.12.tmp"} { // not local bindings
		if err := os.WriteFile(filepath.Join(dir, other), []byte("?"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if bs, err := Bindings(root); err != nil || len(bs) != 2 {
		t.Fatalf("%v %v", bs, err)
	}
	c, _ := Canonical(a)
	good, _ := os.ReadFile(BindingPath(root, c))
	for name, text := range map[string]string{"empty.json": "", "broken.json": "{", "moved.json": string(good)} {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Bindings(root); err == nil || !strings.Contains(err.Error(), p) {
			t.Fatalf("%s: %v", name, err)
		}
		os.Remove(p)
	}
}

// A disabled holder (the owner's decision of 2026-12-29), through the
// states in turn: disabled with nobody else in the role, a new one active,
// the old one enabled in each of those, and two workers of which one is
// run again and the other is not.
func TestMemberWhoseLeadIsDisabled(t *testing.T) {
	setUp := func(t *testing.T) (s *Store, w1, w2, next MemberRequest) {
		s = memberStore(t)
		w1, w2 = memberReq(t, "worker", "w1"), memberReq(t, "worker", "w2")
		for _, r := range []MemberRequest{memberReq(t, "architect", "old"), w1, w2} {
			putMember(t, s, r)
		}
		state(t, s, "old", "disabled")
		return s, w1, w2, memberReq(t, "architect", "new")
	}
	leads := func(t *testing.T, s *Store, want string) {
		t.Helper()
		ms, err := s.Members()
		if err != nil {
			t.Fatal(err)
		}
		got := ""
		for _, m := range ms {
			if m.Role == "worker" {
				got += m.Name + ":" + m.Lead + " "
			}
		}
		if got != want {
			t.Fatalf("leads %q, want %q", got, want)
		}
	}
	same := func(t *testing.T, s *Store, r MemberRequest, off bool) {
		t.Helper()
		before := memberRows(t, s)
		if got := putMember(t, s, r); got.LeadOff != off || got.FormerLead != "" || got.Moved || got.Recorded || got.WakeSet {
			t.Fatalf("%+v", got)
		}
		if memberRows(t, s) != before {
			t.Fatal("the run wrote something")
		}
	}
	t.Run("nobody else active: a recorded worker stays, a new one is refused", func(t *testing.T) {
		s, w1, _, _ := setUp(t)
		same(t, s, w1, true)
		refusedMember(t, s, memberReq(t, "worker", "w3"), "not_found", "local:w3 has no lead", "local:old, which has that role in project demo, is disabled", "`aimem names enable old`", "--member architect:NAME:CLIENT:DIR")
		state(t, s, "old", "active")
		same(t, s, w1, false)
		leads(t, s, "w1:old w2:old ")
	})
	t.Run("a new holder: one worker is run again, one is not", func(t *testing.T) {
		s, w1, w2, next := setUp(t)
		putMember(t, s, next)
		leads(t, s, "w1:old w2:old ")
		res, err := s.CheckMembers([]MemberRequest{w1}, "op", "box")
		if err != nil || res[0].FormerLead != "old" || res[0].Member.Lead != "new" {
			t.Fatalf("%+v %v", res, err)
		}
		leads(t, s, "w1:old w2:old ")
		if r := putMember(t, s, w1); r.FormerLead != "old" || r.Member.Lead != "new" || r.LeadOff || r.Moved || r.WakeSet {
			t.Fatalf("%+v", r)
		}
		leads(t, s, "w1:new w2:old ")
		same(t, s, w1, false)
		if r := putMember(t, s, memberReq(t, "worker", "w3")); r.Member.Lead != "new" {
			t.Fatalf("a new worker: %+v", r)
		}
		// The old one is not enabled beside it, for the worker that still
		// names it either.
		before := memberRows(t, s)
		_, err = s.SetState("old", "active")
		var ref *Refusal
		if !errors.As(err, &ref) || ref.Kind != "exists" || !strings.Contains(ref.Reason, "local:old stays disabled: local:new is the architect of project demo") || !strings.Contains(ref.Reason, "`aimem names disable new`") {
			t.Fatalf("enable: %v", err)
		}
		if memberRows(t, s) != before {
			t.Fatal("the refused enable wrote something")
		}
		// With the new one disabled in turn, the old one comes back, and the
		// worker that was run again follows it.
		state(t, s, "new", "disabled")
		state(t, s, "old", "active")
		same(t, s, w2, false)
		if r := putMember(t, s, w1); r.FormerLead != "new" || r.Member.Lead != "old" {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("a folder and a lead in one run", func(t *testing.T) {
		s, w1, _, next := setUp(t)
		putMember(t, s, next)
		w1.WasDir, w1.Dir = w1.Dir, w1.Dir+"2"
		if r := putMember(t, s, w1); !r.Moved || r.FormerLead != "old" || r.Member.Dir != w1.Dir || r.Member.Lead != "new" {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("the process names another role since", func(t *testing.T) {
		s, w1, _, _ := setUp(t)
		// A disabled holder of the new role is not the worker's lead.
		for _, n := range []string{"boss0", "boss"} {
			putMember(t, s, memberReq(t, "chief", n, func(r *MemberRequest) { r.ReportsTo, r.Sole = "", true }))
			if n == "boss0" {
				state(t, s, n, "disabled")
			}
		}
		w1.ReportsTo = "chief"
		refusedMember(t, s, w1, "exists", "with the lead local:old", "reports to local:boss", "only when it is disabled")
	})
}

func state(t *testing.T, s *Store, name, state string) {
	t.Helper()
	if _, err := s.SetState(name, state); err != nil {
		t.Fatal(err)
	}
}

// Which names `aimem names enable` takes while another name is active.
func TestEnableAMember(t *testing.T) {
	type edit = func(*MemberRequest)
	for name, c := range map[string]struct {
		old, now edit // of the disabled one, and of the active one
		role     string
		refused  bool
	}{
		"one role that others report to": {role: "architect", refused: true},
		"by the newer record alone":      {role: "architect", old: func(r *MemberRequest) { r.Sole = false }, refused: true},
		"by the older record alone":      {role: "architect", now: func(r *MemberRequest) { r.Sole = false }, refused: true},
		"a role with as many as wanted":  {role: "architect", old: func(r *MemberRequest) { r.Sole = false }, now: func(r *MemberRequest) { r.Sole = false }},
		"another project":                {role: "architect", now: func(r *MemberRequest) { r.Project = "other" }},
		"another hub":                    {role: "architect", now: func(r *MemberRequest) { r.Hub = "second" }},
		"another role":                   {role: "architect", now: func(r *MemberRequest) { r.Role = "chief" }},
	} {
		t.Run(name, func(t *testing.T) {
			s := memberStore(t)
			none := func(*MemberRequest) {}
			if c.old == nil {
				c.old = none
			}
			if c.now == nil {
				c.now = none
			}
			putMember(t, s, memberReq(t, c.role, "old", c.old))
			state(t, s, "old", "disabled")
			putMember(t, s, memberReq(t, c.role, "now", c.now))
			_, err := s.SetState("old", "active")
			if (err != nil) != c.refused {
				t.Fatalf("enable: %v", err)
			}
			state(t, s, "now", "active") // an active name is no question
			state(t, s, "now", "disabled")
			state(t, s, "old", "active")
		})
	}
	t.Run("the folder of another one", func(t *testing.T) {
		s := memberStore(t)
		a := memberReq(t, "worker", "a", func(r *MemberRequest) { r.ReportsTo = "" })
		b := memberReq(t, "helper", "b", func(r *MemberRequest) { r.ReportsTo, r.Project, r.Dir = "", "other", a.Dir })
		enable := func(name string, wants ...string) {
			t.Helper()
			before := memberRows(t, s)
			_, err := s.SetState(name, "active")
			for _, w := range append(wants, "or take another name") {
				if err == nil || !strings.Contains(err.Error(), w) {
					t.Fatalf("enable %s: %v, not %q", name, err, w)
				}
			}
			if after := memberRows(t, s); after != before {
				t.Fatalf("the refusal changed the store:\n%s", after)
			}
		}
		putMember(t, s, a)
		state(t, s, "a", "disabled")
		putMember(t, s, b)
		enable("a", "local:a stays disabled", a.Dir, "local:b (helper of project other)", "`aimem names disable b`")
		if out := putMember(t, s, b); out.Moved || out.Recorded {
			t.Fatalf("the other one's next run: %+v", out)
		}
		// Both disabled: the first one enabled has the folder.
		state(t, s, "b", "disabled")
		state(t, s, "a", "active")
		enable("b", "local:a (worker of project demo)")
		state(t, s, "a", "disabled")
		state(t, s, "b", "active")
		// The folder is gone and the other one has moved.
		moved := b
		moved.Dir, moved.WasDir = b.Dir+"-new", b.Dir
		putMember(t, s, moved)
		state(t, s, "a", "active")
		again := a
		again.Dir, again.WasDir = a.Dir+"-own", a.Dir
		if out := putMember(t, s, again); !out.Moved {
			t.Fatalf("the first one's new folder: %+v", out)
		}
	})
	// A name without a record is enabled as before.
	s := memberStore(t)
	putMember(t, s, memberReq(t, "architect", "arch"))
	if _, err := s.Register(NewName{Name: "plain", Client: "codex", Role: "r", KeyDigest: Digest("p")}, "op", "box"); err != nil {
		t.Fatal(err)
	}
	state(t, s, "plain", "disabled")
	state(t, s, "plain", "active")
}
