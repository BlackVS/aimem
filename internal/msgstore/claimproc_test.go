package msgstore

import (
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"

	"aimem/internal/procid"
)

// client is a recorded client process for the tests; its state is what
// the fake look answers.
var client = procid.Process{PID: 4242, Start: "t1", Exe: "claude"}

// look makes the store's look at a recorded process answer st, and counts
// the looks.
func look(s *Store, st procid.State) *int {
	n := 0
	s.checkProcess = func(procid.Process) procid.State { n++; return st }
	return &n
}

func claimGen(t *testing.T, s *Store, name string) int64 {
	t.Helper()
	n, err := s.Get(name)
	if err != nil {
		t.Fatal(err)
	}
	return n.Claim
}

func lastEvent(t *testing.T, s *Store, name string) Event {
	t.Helper()
	ev, err := s.Events(name)
	if err != nil || len(ev) == 0 {
		t.Fatalf("events: %v %v", ev, err)
	}
	return ev[len(ev)-1]
}

// Criterion 1: the clean end of the holding session releases the claim and
// records it; the generation stays.
func TestEndClaimReleases(t *testing.T) {
	s, _ := open(t)
	register(t, s, "a", "k")
	if _, err := s.ClaimAs("a", "k", "s1", false, client); err != nil {
		t.Fatal(err)
	}
	gen := claimGen(t, s, "a")
	n, err := s.EndClaim("a", "k", "s1")
	if err != nil {
		t.Fatal(err)
	}
	if n.Holder != "" || n.ClaimedAt != "" || n.HolderProcess != "" || n.ReleasedBy != "s1" || n.ReleasedAt == "" || n.Claim != gen {
		t.Fatalf("after the end: %+v", n)
	}
	if e := lastEvent(t, s, "a"); e.Action != "released" || e.Detail != "session s1 ended" {
		t.Fatalf("recorded %+v", e)
	}
	if ok, _, _ := s.Holds("a", "s1"); ok {
		t.Fatal("the ended session still holds the name")
	}
}

// Criterion 3: an end releases only its own session's claim, and a wrong
// key or a name not claimed releases nothing; none of them is recorded.
func TestEndClaimOnlyByTheHolder(t *testing.T) {
	s, _ := open(t)
	register(t, s, "a", "k")
	if _, err := s.EndClaim("a", "k", "s1"); kind(err) != "not_holder" {
		t.Fatalf("not claimed: %v", err)
	}
	s.Claim("a", "k", "s1", false)
	s.Claim("a", "k", "s2", true) // a take-over
	before := actions(t, s, "a")
	if _, err := s.EndClaim("a", "k", "s1"); kind(err) != "not_holder" {
		t.Fatalf("the replaced session's end: %v", err)
	}
	if _, err := s.EndClaim("a", "wrong", "s2"); kind(err) != "key" {
		t.Fatalf("a wrong key: %v", err)
	}
	if _, err := s.EndClaim("nope", "k", "s2"); kind(err) != "not_found" {
		t.Fatalf("no such name: %v", err)
	}
	if n, _ := s.Get("a"); n.Holder != "s2" || n.ReleasedBy != "" {
		t.Fatalf("the holder changed: %+v", n)
	}
	if got := actions(t, s, "a"); got != before {
		t.Fatalf("recorded %s, was %s", got, before)
	}
	// After an automatic replacement the same holds.
	if _, err := s.ClaimAs("a", "k", "s3", true, client); err != nil {
		t.Fatal(err)
	}
	look(s, procid.Gone)
	if _, err := s.Claim("a", "k", "s4", false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.EndClaim("a", "k", "s3"); kind(err) != "not_holder" {
		t.Fatalf("the replaced session's end: %v", err)
	}
	if n, _ := s.Get("a"); n.Holder != "s4" {
		t.Fatalf("the holder changed: %+v", n)
	}
}

// A disabled name or a revoked key has no claim to end.
func TestEndClaimDisabledOrRevoked(t *testing.T) {
	s, _ := open(t)
	register(t, s, "a", "k")
	s.Claim("a", "k", "s1", false)
	s.SetState("a", "disabled")
	if _, err := s.EndClaim("a", "k", "s1"); kind(err) != "not_holder" {
		t.Fatalf("disabled: %v", err)
	}
	s.SetState("a", "active")
	s.Claim("a", "k", "s1", false)
	s.SetKey("a", "")
	if _, err := s.EndClaim("a", "k", "s1"); kind(err) != "key" {
		t.Fatalf("revoked: %v", err)
	}
}

// The blocker of the tables: a session that ends and comes back with its
// own id (`claude -p --resume`, `claude --resume` after /exit), with no
// claim between, takes its claim back with the same generation, so the
// mark of its unfinished turn is still brought back.
func TestTakeBackKeepsTheGeneration(t *testing.T) {
	s := world(t, "a", "b")
	m := ask(t, s, "a", "b", "q")
	deliver(t, s, "b", PointPrompt) // the turn's end never came
	gen := claimGen(t, s, "b")
	if _, err := s.EndClaim("b", "k-b", "s-b"); err != nil {
		t.Fatal(err)
	}
	n, err := s.ClaimAs("b", "k-b", "s-b", false, client)
	if err != nil {
		t.Fatal(err)
	}
	if n.Claim != gen || n.Holder != "s-b" || n.ReleasedBy != "" || n.HolderProcess != "claude, process 4242" {
		t.Fatalf("taken back as %+v, generation was %d", n, gen)
	}
	if e := lastEvent(t, s, "b"); e.Action != "claimed" || e.Detail != "session s-b takes back the claim it released" {
		t.Fatalf("recorded %+v", e)
	}
	repeated(t, deliver(t, s, "b", PointStop), m)
}

// Every writer of the holder between a session's end and its return
// clears released_by, so the returning id gets a new generation and the
// marks of the turn before are not brought back.
func TestTakeBackClearedByEveryOtherWriter(t *testing.T) {
	cases := map[string]func(t *testing.T, s *Store){
		"another session's claim": func(t *testing.T, s *Store) {
			if _, err := s.Claim("b", "k-b", "s-x", false); err != nil {
				t.Fatal(err)
			}
			if _, err := s.EndClaim("b", "k-b", "s-x"); err != nil {
				t.Fatal(err)
			}
		},
		"another session's claim with --take-over": func(t *testing.T, s *Store) {
			if _, err := s.Claim("b", "k-b", "s-x", true); err != nil {
				t.Fatal(err)
			}
		},
		"an automatic replacement": func(t *testing.T, s *Store) {
			if _, err := s.ClaimAs("b", "k-b", "s-x", false, client); err != nil {
				t.Fatal(err)
			}
			look(s, procid.Gone)
			if _, err := s.Claim("b", "k-b", "s-y", false); err != nil {
				t.Fatal(err)
			}
			if e := lastEvent(t, s, "b"); e.Action != "replaced" {
				t.Fatalf("recorded %+v", e)
			}
		},
		"disable and enable": func(t *testing.T, s *Store) {
			s.SetState("b", "disabled")
			s.SetState("b", "active")
		},
		"a key reissue": func(t *testing.T, s *Store) {
			s.SetKey("b", Digest("k-b"))
		},
		"a key revocation and reissue": func(t *testing.T, s *Store) {
			s.SetKey("b", "")
			s.SetKey("b", Digest("k-b"))
		},
	}
	for name, between := range cases {
		t.Run(name, func(t *testing.T) {
			s := world(t, "a", "b")
			ask(t, s, "a", "b", "q")
			deliver(t, s, "b", PointPrompt)
			gen := claimGen(t, s, "b")
			if _, err := s.EndClaim("b", "k-b", "s-b"); err != nil {
				t.Fatal(err)
			}
			between(t, s)
			if n, _ := s.Get("b"); n.ReleasedBy == "s-b" {
				t.Fatalf("released_by stayed: %+v", n)
			}
			if _, err := s.Claim("b", "k-b", "s-b", true); err != nil {
				t.Fatal(err)
			}
			if got := claimGen(t, s, "b"); got <= gen {
				t.Fatalf("the returning session kept generation %d (was %d)", got, gen)
			}
			if e := lastEvent(t, s, "b"); strings.Contains(e.Detail, "takes back") {
				t.Fatalf("recorded a take-back: %+v", e)
			}
			nothingAtEnd(t, s, "b")
		})
	}
}

// Table 2, the start hook's claim (a process sent) and a person's claim
// (none sent), against each state of the holder.
func TestClaimAgainstTheHolderProcess(t *testing.T) {
	held := "the name a is held by another session; claim it with --take-over to take it over"
	for _, st := range []procid.State{procid.Alive, procid.Unknown, procid.Gone} {
		for _, proc := range []procid.Process{{PID: 7, Start: "t7", Exe: "claude"}, {}} {
			s, _ := open(t)
			register(t, s, "a", "k")
			if _, err := s.ClaimAs("a", "k", "s1", false, client); err != nil {
				t.Fatal(err)
			}
			gen := claimGen(t, s, "a")
			looks := look(s, st)
			n, err := s.ClaimAs("a", "k", "s2", false, proc)
			if *looks != 1 {
				t.Fatalf("%v: %d looks", st, *looks)
			}
			if st != procid.Gone {
				if kind(err) != "held" || err.Error() != held {
					t.Fatalf("%v: %v", st, err)
				}
				if e := lastEvent(t, s, "a"); e.Action != "claim_refused" {
					t.Fatalf("%v: recorded %+v", st, e)
				}
				if h, _ := s.Get("a"); h.Holder != "s1" || h.HolderProcess != "claude, process 4242" {
					t.Fatalf("%v: the holder changed: %+v", st, h)
				}
				continue
			}
			if err != nil || n.Holder != "s2" || n.Claim != gen+1 {
				t.Fatalf("gone: %+v %v", n, err)
			}
			want := ""
			if proc.PID > 0 {
				want = "claude, process 7"
			}
			if n.HolderProcess != want {
				t.Fatalf("recorded process %q, want %q", n.HolderProcess, want)
			}
			if e := lastEvent(t, s, "a"); e.Action != "replaced" || e.Detail != "session s2 replaces session s1, whose client process claude (4242) is gone" {
				t.Fatalf("recorded %+v", e)
			}
		}
	}
}

// A holder with no process recorded (a person's claim, or one made before
// version 7) is never looked at and never replaced automatically; a
// take-over still replaces it, as today.
func TestClaimNoProcessRecorded(t *testing.T) {
	s, _ := open(t)
	register(t, s, "a", "k")
	s.Claim("a", "k", "s1", false)
	looks := look(s, procid.Gone)
	if _, err := s.ClaimAs("a", "k", "s2", false, client); kind(err) != "held" {
		t.Fatalf("got %v", err)
	}
	if *looks != 0 {
		t.Fatalf("looked %d times at no process", *looks)
	}
	if _, err := s.Claim("a", "k", "s2", true); err != nil {
		t.Fatal(err)
	}
	if e := lastEvent(t, s, "a"); e.Action != "taken_over" {
		t.Fatalf("recorded %+v", e)
	}
}

// A repeated claim by the holder's own session moves the record to the
// process it sends (a session resumed in a new client) and is recorded as
// nothing.
func TestRepeatedClaimRefreshesTheProcess(t *testing.T) {
	s, _ := open(t)
	register(t, s, "a", "k")
	s.ClaimAs("a", "k", "s1", false, client)
	gen, before := claimGen(t, s, "a"), actions(t, s, "a")
	n, err := s.ClaimAs("a", "k", "s1", false, procid.Process{PID: 9, Start: "t9", Exe: "node"})
	if err != nil || n.HolderProcess != "node, process 9" || n.Claim != gen {
		t.Fatalf("%+v %v", n, err)
	}
	if got := actions(t, s, "a"); got != before {
		t.Fatalf("recorded %s", got)
	}
	// The look now goes to the new process.
	var seen procid.Process
	s.checkProcess = func(p procid.Process) procid.State { seen = p; return procid.Alive }
	s.ClaimAs("a", "k", "s2", false, client)
	if seen.PID != 9 || seen.Start != "t9" {
		t.Fatalf("looked at %+v", seen)
	}
}

// A repeated claim that brings no process clears the record: a session
// resumed where its client cannot be found keeps its claim, and no earlier
// client's process can read as gone and hand the name to another session.
func TestRepeatedClaimWithoutProcessClearsTheRecord(t *testing.T) {
	s, _ := open(t)
	register(t, s, "a", "k")
	s.ClaimAs("a", "k", "s1", false, client)
	s.checkProcess = func(procid.Process) procid.State { return procid.Gone }
	gen := claimGen(t, s, "a")
	for _, how := range []string{"a start that found no client", "a person's command"} {
		var n Name
		var err error
		if how == "a person's command" {
			s.ClaimAs("a", "k", "s1", false, client)
			n, err = s.Claim("a", "k", "s1", false)
		} else {
			n, err = s.ClaimAs("a", "k", "s1", false, procid.Process{})
		}
		if err != nil || n.HolderProcess != "" || n.Claim != gen {
			t.Fatalf("%s: %+v %v", how, n, err)
		}
		if _, err := s.ClaimAs("a", "k", "s2", false, client); kind(err) != "held" {
			t.Fatalf("%s: another session's claim: %v", how, err)
		}
		if n, _ := s.Get("a"); n.Holder != "s1" || n.Claim != gen {
			t.Fatalf("%s: the claim moved: %+v", how, n)
		}
	}
}

// The store's own look, without a fake: a holder whose recorded process
// is this test is alive; one whose process exited is replaced.
func TestClaimRealProcessLook(t *testing.T) {
	switch runtime.GOOS {
	case "linux", "darwin", "windows":
	default:
		t.Skip("no process lookup on " + runtime.GOOS)
	}
	self, st := procid.Lookup(int64(os.Getpid()))
	if st != procid.Alive {
		t.Fatalf("this process reads as %v", st)
	}
	s, _ := open(t)
	register(t, s, "a", "k")
	s.ClaimAs("a", "k", "s1", false, self)
	if _, err := s.Claim("a", "k", "s2", false); kind(err) != "held" {
		t.Fatalf("a living holder: %v", err)
	}
	// A child that runs until its input closes.
	c := exec.Command(os.Args[0], "-test.run=^TestProcessHelper$")
	c.Env = append(os.Environ(), "AIMEM_MSGSTORE_HELPER=wait")
	in, err := c.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	dead, st := procid.Lookup(int64(c.Process.Pid))
	in.Close()
	c.Wait()
	if st != procid.Alive {
		t.Fatalf("the child read as %v", st)
	}
	s.Claim("a", "k", "s3", true)
	s.ClaimAs("a", "k", "s3", false, dead)
	if n, err := s.Claim("a", "k", "s4", false); err != nil || n.Holder != "s4" {
		t.Fatalf("a gone holder: %+v %v", n, err)
	}
}

// Migration 7 from a version 6 store that holds a claim and its events:
// an interrupted run leaves version 6 whole; the next open keeps every
// event with its id, the index and the claim, which has no process and is
// never replaced automatically.
func TestMigrationToVersion7(t *testing.T) {
	s, root := open(t)
	register(t, s, "a", "k")
	s.Claim("a", "k", "s1", false)
	s.Claim("a", "k", "s2", false) // refused, recorded
	before, err := s.Events("a")
	if err != nil {
		t.Fatal(err)
	}
	const v6events = `CREATE TABLE name_events_v6(
 id INTEGER PRIMARY KEY AUTOINCREMENT,
 name TEXT NOT NULL,
 at TEXT NOT NULL,
 actor TEXT NOT NULL,
 action TEXT NOT NULL CHECK(action IN ('registered','disabled','enabled','key_reissued','key_revoked','claimed','taken_over','claim_refused')),
 detail TEXT NOT NULL
);
INSERT INTO name_events_v6 SELECT * FROM name_events; DROP TABLE name_events; ALTER TABLE name_events_v6 RENAME TO name_events;
CREATE INDEX name_events_by_name ON name_events(name, id); `
	if _, err := s.db.Exec(rollBack7 + v6events + `PRAGMA user_version = 6`); err != nil {
		t.Fatal(err)
	}
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := migrate7(tx); err != nil {
		t.Fatal(err)
	}
	tx.Rollback()
	var v, cols int
	var ddl string
	s.db.QueryRow("PRAGMA user_version").Scan(&v)
	s.db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('claims') WHERE name IN ('holder_pid','released_by')`).Scan(&cols)
	s.db.QueryRow(`SELECT sql FROM sqlite_master WHERE name = 'name_events'`).Scan(&ddl)
	if v != 6 || cols != 0 || strings.Contains(ddl, "released") {
		t.Fatalf("after the interrupted run: version %d, %d columns, %s", v, cols, ddl)
	}
	s.Close()
	s, err = Open(root)
	if err != nil {
		t.Fatalf("open of a version 6 file: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	s.db.QueryRow("PRAGMA user_version").Scan(&v)
	var idx int
	s.db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = 'name_events_by_name' AND tbl_name = 'name_events'`).Scan(&idx)
	if v != schemaVersion || idx != 1 {
		t.Fatalf("version %d, index %d", v, idx)
	}
	after, err := s.Events("a")
	if err != nil || len(after) != len(before) {
		t.Fatalf("events %v %v", after, err)
	}
	for i := range before {
		if before[i] != after[i] {
			t.Fatalf("event %d: %+v, was %+v", i, after[i], before[i])
		}
	}
	n, err := s.Get("a")
	if err != nil || n.Holder != "s1" || n.HolderProcess != "" || n.ReleasedBy != "" {
		t.Fatalf("the claim: %+v %v", n, err)
	}
	look(s, procid.Gone)
	if _, err := s.ClaimAs("a", "k", "s3", false, client); kind(err) != "held" {
		t.Fatalf("a claim from version 6: %v", err)
	}
	// The new records fit the rebuilt table.
	if _, err := s.EndClaim("a", "k", "s1"); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(actions(t, s, "a"), "claim_refused,released") {
		t.Fatalf("recorded %s", actions(t, s, "a"))
	}
}

// TestProcessHelper is the child of TestClaimRealProcessLook; a plain run
// does nothing.
func TestProcessHelper(t *testing.T) {
	if os.Getenv("AIMEM_MSGSTORE_HELPER") == "wait" {
		io.Copy(io.Discard, os.Stdin)
		os.Exit(0)
	}
}

// HolderIn gives the holder only for the live process its claim records,
// and only for a Claude Code name (task 01a29ddf, rows 2, 3 and 5 to 12).
func TestHolderIn(t *testing.T) {
	asked := procid.Process{PID: client.PID, Start: client.Start}
	is := func(s *Store, name string, p procid.Process, want string) {
		t.Helper()
		if got, err := s.HolderIn(name, p); err != nil || got != want {
			t.Fatalf("HolderIn(%s, %+v) = %q %v, want %q", name, p, got, err, want)
		}
	}
	s, _ := open(t)
	register(t, s, "a", "k")
	look(s, procid.Alive)
	is(s, "a", asked, "") // not claimed
	is(s, "ghost", asked, "")
	if _, err := s.ClaimAs("a", "k", "s1", false, client); err != nil {
		t.Fatal(err)
	}
	is(s, "a", asked, "s1")
	is(s, "a", procid.Process{PID: 4243, Start: "t1"}, "")
	is(s, "a", procid.Process{PID: 4242, Start: "t2"}, "")
	is(s, "a", procid.Process{}, "")
	for _, st := range []procid.State{procid.Gone, procid.Unknown} {
		look(s, st)
		is(s, "a", asked, "")
	}
	look(s, procid.Alive)
	// Resumed in a second client: the record moves, the first is nobody's.
	second := procid.Process{PID: 5000, Start: "t9", Exe: "claude"}
	if _, err := s.ClaimAs("a", "k", "s1", false, second); err != nil {
		t.Fatal(err)
	}
	is(s, "a", asked, "")
	is(s, "a", second, "s1")
	// A person's take-over records no process.
	if _, err := s.Claim("a", "k", "s2", true); err != nil {
		t.Fatal(err)
	}
	is(s, "a", second, "")
	if _, err := s.Register(NewName{Name: "cx", Client: "codex", Role: "r", KeyDigest: Digest("k")}, "op", "box"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ClaimAs("cx", "k", "s1", false, client); err != nil {
		t.Fatal(err)
	}
	is(s, "cx", asked, "")
}

// The refusal of another session names both ids and the step; an id no
// claim could record is never repeated. Another client's text is as before.
func TestOtherSessionRefusal(t *testing.T) {
	s, _ := open(t)
	register(t, s, "a", "k")
	longest := strings.Repeat("h", 128)
	if _, err := s.Claim("a", "k", longest, false); err != nil {
		t.Fatal(err)
	}
	req := SendRequest{To: []string{"a"}, Subject: "s", Text: "t", IdempotencyKey: "k"}
	_, err := s.Send("a", "s1", req)
	want := "this session does not act as local:a: this process has session id s1, and the claim records session " + longest + ".\n" + ReconnectStep
	if err == nil || err.Error() != want {
		t.Fatalf("%v\nwant %s", err, want)
	}
	if ok, why, _ := s.Holds("a", "s1"); ok || strings.Contains(why, "\n") || !strings.HasSuffix(why, longest) {
		t.Fatalf("the status reason: %q", why)
	}
	for _, own := range []string{strings.Repeat("x", 129), "a\nb", "a b"} {
		_, err := s.Send("a", own, req)
		if err == nil || strings.Contains(err.Error(), own) || !strings.Contains(err.Error(), "a session id that aimem does not accept") {
			t.Fatalf("%q: %v", own, err)
		}
	}
	// A name key is an id by its form, in either position, and is never
	// repeated: whole, in another case, or inside a longer id.
	key, err := NewKey()
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{key, strings.ToUpper(key), "s:" + key} {
		if ValidSession(id) != nil {
			t.Fatalf("not an id by its form, so it tests nothing: %d characters", len(id))
		}
		_, err := s.Send("a", id, req)
		if _, why, _ := s.Holds("a", id); err == nil || strings.Contains(err.Error()+why, id) || !strings.Contains(err.Error(), "a session id that holds a name key, and the claim records session "+longest) {
			t.Fatalf("a key as this process's id: repeated %t", err != nil && strings.Contains(err.Error()+why, id))
		}
		if _, err := s.Claim("a", "k", id, true); err != nil {
			t.Fatal(err)
		}
		_, err = s.Send("a", "s1", req)
		if _, why, _ := s.Holds("a", "s1"); err == nil || strings.Contains(err.Error()+why, id) || !strings.Contains(err.Error(), "has session id s1, and the claim records a session id that holds a name key") {
			t.Fatalf("a key as the claim's id: repeated %t", err != nil && strings.Contains(err.Error()+why, id))
		}
		if _, err := s.Claim("a", "k", longest, true); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Register(NewName{Name: "cx", Client: "codex", Role: "r", KeyDigest: Digest("k")}, "op", "box"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Claim("cx", "k", "s1", false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Send("cx", "s2", req); err == nil || err.Error() != "this session does not act as local:cx: the name cx is held by another session: this session's id is not the one the claim recorded" {
		t.Fatalf("a codex name: %v", err)
	}
}
