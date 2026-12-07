package msgstore

import (
	"errors"
	"strings"
	"testing"
)

// world registers each name with key "k-NAME" and claims it for session
// "s-NAME".
func world(t *testing.T, names ...string) *Store {
	t.Helper()
	s, _ := open(t)
	for _, n := range names {
		register(t, s, n, "k-"+n)
		if _, err := s.Claim(n, "k-"+n, "s-"+n, false); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

func send(t *testing.T, s *Store, from string, req SendRequest) Message {
	t.Helper()
	if req.IdempotencyKey == "" {
		req.IdempotencyKey = from + "-" + req.Subject
	}
	m, err := s.Send(from, "s-"+from, req)
	if err != nil {
		t.Fatalf("send from %s: %v", from, err)
	}
	return m
}

func status(m Message, name string) string {
	for _, r := range m.Recipients {
		if r.Name == name {
			return r.Status
		}
	}
	return ""
}

func find(t *testing.T, s *Store, name string, req FindRequest) []Message {
	t.Helper()
	ms, err := s.Find(name, "s-"+name, req)
	if err != nil {
		t.Fatalf("find by %s: %v", name, err)
	}
	return ms.Messages
}

func count(t *testing.T, s *Store, table string) int {
	t.Helper()
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestAddresses(t *testing.T) {
	if got := MessageAddress(12, 3); got != "local:c12#3" {
		t.Fatalf("MessageAddress = %s", got)
	}
	for in, want := range map[string]int64{"local:c12": 12, "c7": 7} {
		if n, err := ParseConversation(in); err != nil || n != want {
			t.Errorf("ParseConversation(%q) = %d, %v", in, n, err)
		}
	}
	for _, bad := range []string{"c", "c0", "12", "local:arch", "hub:c1", "cx1"} {
		if _, err := ParseConversation(bad); kind(err) != "invalid" {
			t.Errorf("ParseConversation(%q) accepted", bad)
		}
	}
	if c, sq, err := ParseMessage("local:c4#9"); err != nil || c != 4 || sq != 9 {
		t.Fatalf("ParseMessage = %d %d %v", c, sq, err)
	}
	// A name of the form cN would read as a conversation's address.
	for _, n := range []string{"c1", "c12", "c0", "c00", "c9223372036854775808"} {
		if err := ValidName(n); kind(err) != "invalid" || !strings.Contains(err.Error(), "conversation") {
			t.Errorf("ValidName(%q) = %v", n, err)
		}
	}
	for _, n := range []string{"c", "c1x", "cc1", "c-1"} {
		if err := ValidName(n); err != nil {
			t.Errorf("ValidName(%q) = %v", n, err)
		}
	}
}

func TestConversationOfTwoWithReplyAndRead(t *testing.T) {
	s := world(t, "arch", "worker")
	m := send(t, s, "arch", SendRequest{To: []string{"local:worker"}, Subject: "take part 1b-1", Text: "the dispositions are in 775"})
	if m.Address != "local:c1#1" || m.From != "arch" || status(m, "worker") != "accepted" {
		t.Fatalf("sent = %+v", m)
	}
	got := find(t, s, "worker", FindRequest{Message: "local:c1#1"})
	if len(got) != 1 || got[0].Text != "the dispositions are in 775" || status(got[0], "worker") != "read" {
		t.Fatalf("worker's find = %+v", got)
	}
	// The sender reads its own message and sets nothing.
	if got := find(t, s, "arch", FindRequest{Conversation: "c1", Seq: 1}); status(got[0], "worker") != "read" {
		t.Fatalf("arch's find = %+v", got)
	}
	r := send(t, s, "worker", SendRequest{Conversation: "local:c1", ReplyTo: 1, Subject: "taken", Text: "starting now"})
	if r.Seq != 2 || r.ReplyTo != 1 || status(r, "arch") != "accepted" {
		t.Fatalf("reply = %+v", r)
	}
	orig := find(t, s, "arch", FindRequest{Message: "local:c1#1"})[0]
	if status(orig, "worker") != "replied" {
		t.Fatalf("the original's status after the reply = %+v", orig.Recipients)
	}
	th := find(t, s, "arch", FindRequest{Message: "local:c1#1", Thread: true})
	if len(th) != 2 || th[0].Seq != 1 || th[1].Seq != 2 {
		t.Fatalf("thread from the original = %+v", th)
	}
	th = find(t, s, "arch", FindRequest{Message: "local:c1#2", Thread: true})
	if len(th) != 2 || th[0].Seq != 1 || th[1].Seq != 2 || status(th[1], "arch") != "read" {
		t.Fatalf("thread from the reply = %+v", th)
	}
	// replied is never lowered by a later read.
	if got := find(t, s, "worker", FindRequest{Message: "local:c1#1"}); status(got[0], "worker") != "replied" {
		t.Fatalf("a read lowered replied: %+v", got[0].Recipients)
	}
}

func TestConversationOfThreeAndAll(t *testing.T) {
	s := world(t, "arch", "worker", "reviewer")
	m := send(t, s, "arch", SendRequest{To: []string{"worker", "reviewer"}, Subject: "plan", Text: "t"})
	c, _ := s.ShowConversation(m.Conversation)
	if len(c.Participants) != 3 {
		t.Fatalf("participants = %+v", c.Participants)
	}
	a := send(t, s, "worker", SendRequest{Conversation: m.Conversation, To: []string{"all"}, Subject: "to all", Text: "t"})
	if !a.ToAll || status(a, "arch") != "accepted" || status(a, "reviewer") != "accepted" || status(a, "worker") != "" {
		t.Fatalf("all = %+v", a)
	}
	// A participant not named in to reads the message and sets no status.
	p := send(t, s, "arch", SendRequest{Conversation: m.Conversation, To: []string{"worker"}, Subject: "only worker", Text: "t"})
	if got := find(t, s, "reviewer", FindRequest{Message: p.Address}); len(got[0].Recipients) != 1 || status(got[0], "worker") != "accepted" {
		t.Fatalf("a bystander's read = %+v", got[0].Recipients)
	}
}

func TestUndeliverableRecipients(t *testing.T) {
	s := world(t, "arch", "worker", "off")
	if _, err := s.SetState("off", "disabled"); err != nil {
		t.Fatal(err)
	}
	m := send(t, s, "arch", SendRequest{To: []string{"worker", "off", "ghost"}, Subject: "s", Text: "t"})
	want := map[string]string{"worker": "accepted", "off": "undeliverable", "ghost": "undeliverable"}
	for n, st := range want {
		if status(m, n) != st {
			t.Errorf("%s = %s, want %s", n, status(m, n), st)
		}
	}
	und := m.Undeliverable()
	if len(und) != 2 || !strings.Contains(und[0].Reason+und[1].Reason, "disabled") || !strings.Contains(und[0].Reason+und[1].Reason, "no name ghost") {
		t.Fatalf("undeliverable = %+v", und)
	}
	// The disabled name is admitted; the unknown one is not.
	c, _ := s.ShowConversation(m.Conversation)
	var names []string
	for _, p := range c.Participants {
		names = append(names, p.Name)
	}
	if strings.Join(names, ",") != "arch,off,worker" {
		t.Fatalf("participants = %v", names)
	}
	// With no reachable recipient nothing is stored.
	before := count(t, s, "conversations")
	if _, err := s.Send("arch", "s-arch", SendRequest{To: []string{"ghost"}, Subject: "x", Text: "t", IdempotencyKey: "k9"}); kind(err) != "undeliverable" {
		t.Fatalf("a send to nobody: %v", err)
	}
	if count(t, s, "conversations") != before || count(t, s, "messages") != 1 {
		t.Fatal("a refused send stored something")
	}
}

func TestRetryKey(t *testing.T) {
	s := world(t, "arch", "worker")
	req := SendRequest{To: []string{"worker"}, Subject: "once", Text: "t", IdempotencyKey: "retry-1"}
	first := send(t, s, "arch", req)
	again := send(t, s, "arch", req)
	if !again.Repeated || again.Address != first.Address || count(t, s, "messages") != 1 || count(t, s, "conversations") != 1 {
		t.Fatalf("a retry stored another message: %+v", again)
	}
	req.Text = "other"
	if _, err := s.Send("arch", "s-arch", req); kind(err) != "exists" {
		t.Fatalf("the same key with other content: %v", err)
	}
	// The key's scope is the sending name.
	other := send(t, s, "worker", SendRequest{To: []string{"arch"}, Subject: "once", Text: "t", IdempotencyKey: "retry-1"})
	if other.Repeated {
		t.Fatal("another name's key collided")
	}
}

func TestTheHolderActs(t *testing.T) {
	s := world(t, "arch", "worker")
	req := SendRequest{To: []string{"worker"}, Subject: "s", Text: "t", IdempotencyKey: "k"}
	for _, session := range []string{"", "s-other"} {
		if _, err := s.Send("arch", session, req); kind(err) != "not_holder" {
			t.Fatalf("send by session %q: %v", session, err)
		}
	}
	m := send(t, s, "arch", req)
	if _, err := s.Claim("worker", "k-worker", "s-new", true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Find("worker", "s-worker", FindRequest{Message: m.Address}); kind(err) != "not_holder" {
		t.Fatalf("a taken-over session reads: %v", err)
	}
	if _, err := s.Find("worker", "s-new", FindRequest{Message: m.Address}); err != nil {
		t.Fatal(err)
	}
	if count(t, s, "messages") != 1 {
		t.Fatal("a refused send stored a message")
	}
}

func TestRemovalAndLateJoiners(t *testing.T) {
	s := world(t, "arch", "worker", "late", "early")
	m := send(t, s, "arch", SendRequest{To: []string{"worker"}, Subject: "first", Text: "t"})
	reply := SendRequest{Conversation: m.Conversation, ReplyTo: 1, Subject: "ack", Text: "t", IdempotencyKey: "w-before"}
	send(t, s, "worker", reply)
	if _, err := s.Remove(m.Conversation, "worker"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Find("worker", "s-worker", FindRequest{Message: m.Address}); kind(err) != "not_admitted" {
		t.Fatalf("a removed name reads: %v", err)
	}
	if _, err := s.Send("worker", "s-worker", SendRequest{Conversation: m.Conversation, To: []string{"arch"}, Subject: "x", Text: "t", IdempotencyKey: "k"}); kind(err) != "not_admitted" {
		t.Fatalf("a removed name sends: %v", err)
	}
	// Nor does a retry of a message it sent before its removal read it back.
	if _, err := s.Send("worker", "s-worker", reply); kind(err) != "not_admitted" {
		t.Fatalf("a removed name's retry: %v", err)
	}
	if _, err := s.Admit(m.Conversation, "late", false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Admit(m.Conversation, "early", true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Find("late", "s-late", FindRequest{Message: m.Address}); kind(err) != "not_found" {
		t.Fatalf("a late joiner without history reads the past: %v", err)
	}
	if got := find(t, s, "early", FindRequest{Message: m.Address}); got[0].Text != "t" {
		t.Fatal("a joiner with history cannot read the past")
	}
	n := send(t, s, "arch", SendRequest{Conversation: m.Conversation, To: []string{"all"}, Subject: "second", Text: "t"})
	if got := find(t, s, "late", FindRequest{Message: n.Address}); status(got[0], "late") != "read" {
		t.Fatalf("the late joiner's later message = %+v", got[0].Recipients)
	}
	c, err := s.ShowConversation(m.Conversation)
	if err != nil {
		t.Fatal(err)
	}
	var acts []string
	for _, a := range c.Admissions {
		acts = append(acts, a.Name+":"+a.Action)
	}
	if strings.Join(acts, ",") != "arch:added,worker:added,worker:removed,late:added,early:added" {
		t.Fatalf("admission record = %v", acts)
	}
	if _, err := s.Admit(m.Conversation, "ghost", false); kind(err) != "not_found" {
		t.Fatalf("admit of an unknown name: %v", err)
	}
	if _, err := s.Admit(m.Conversation, "late", false); kind(err) != "exists" {
		t.Fatalf("a second admission: %v", err)
	} // Added again without history, the worker's retry of its old message
	// reads it no more than find would.
	if _, err := s.Admit(m.Conversation, "worker", false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Find("worker", "s-worker", FindRequest{Message: m.Address}); kind(err) != "not_found" {
		t.Fatalf("a name added again without history reads the past: %v", err)
	}
	if _, err := s.Send("worker", "s-worker", reply); kind(err) != "not_found" {
		t.Fatalf("a name added again without history reads its old message by a retry: %v", err)
	}
}

func TestSendRefusals(t *testing.T) {
	s := world(t, "arch", "worker")
	m := send(t, s, "arch", SendRequest{To: []string{"worker"}, Subject: "s", Text: "t"})
	cases := map[string]SendRequest{
		"a wider all":           {To: []string{"all"}, Subject: "s", Text: "t"},
		"all of a project":      {Conversation: m.Conversation, To: []string{"all:aimem"}, Subject: "s", Text: "t"},
		"all with a name":       {Conversation: m.Conversation, To: []string{"all", "worker"}, Subject: "s", Text: "t"},
		"a text over the bound": {To: []string{"worker"}, Subject: "s", Text: strings.Repeat("é", TextLimit+1)},
		"no subject":            {To: []string{"worker"}, Text: "t"},
		"a two-line subject":    {To: []string{"worker"}, Subject: "a\nb", Text: "t"},
		"no recipient":          {Subject: "s", Text: "t"},
		"a reply without conv":  {ReplyTo: 1, Subject: "s", Text: "t"},
		"to itself":             {To: []string{"arch"}, Subject: "s", Text: "t"},
		"a hub address":         {To: []string{"hub:worker"}, Subject: "s", Text: "t"},
		"reply_by alone":        {To: []string{"worker"}, Subject: "s", Text: "t", ReplyBy: "2026-12-31T00:00:00Z"},
	}
	for name, req := range cases {
		req.IdempotencyKey = name
		if _, err := s.Send("arch", "s-arch", req); kind(err) != "invalid" {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := s.Send("worker", "s-worker", SendRequest{Conversation: m.Conversation, ReplyTo: 9, Subject: "s", Text: "t", IdempotencyKey: "r9"}); kind(err) != "not_found" {
		t.Errorf("a reply to an unknown message: %v", err)
	}
	if _, err := s.Send("arch", "s-arch", SendRequest{Conversation: "local:c99", To: []string{"worker"}, Subject: "s", Text: "t", IdempotencyKey: "c99"}); kind(err) != "not_found" {
		t.Errorf("a send to an unknown conversation: %v", err)
	}
	// Exactly the bound is accepted.
	send(t, s, "arch", SendRequest{To: []string{"worker"}, Subject: "bound", Text: strings.Repeat("é", TextLimit)})
	if count(t, s, "messages") != 2 {
		t.Fatalf("messages = %d", count(t, s, "messages"))
	}
}

// A send interrupted inside its transaction stores nothing: no
// conversation without its message, no message without its recipients.
func TestInterruptedSendLeavesNothing(t *testing.T) {
	s := world(t, "arch", "worker")
	boom := errors.New("interrupted")
	s.fault = func(at string) error {
		if at == "send" {
			return boom
		}
		return nil
	}
	if _, err := s.Send("arch", "s-arch", SendRequest{To: []string{"worker"}, Subject: "s", Text: "t", IdempotencyKey: "k"}); !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
	s.fault = nil
	for _, table := range []string{"conversations", "admissions", "messages", "recipients"} {
		if n := count(t, s, table); n != 0 {
			t.Fatalf("%s holds %d rows after an interrupted send", table, n)
		}
	}
	// The retry with the same key stores the message once.
	m := send(t, s, "arch", SendRequest{To: []string{"worker"}, Subject: "s", Text: "t", IdempotencyKey: "k"})
	if m.Address != "local:c1#1" || m.Repeated {
		t.Fatalf("the retry = %+v", m)
	}
}

// A version 1 file (part 1a's) migrates to version 2 and keeps its names.
func TestMigrationFromVersion1(t *testing.T) {
	root := t.TempDir()
	s, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	register(t, s, "arch", "k-arch")
	// Roll the file back to what version 1 wrote: the names, no
	// conversation tables, user_version 1.
	if _, err := s.db.Exec(rollBack6 + rollBack5 + rollBack4 + `DROP TABLE messages_text; DROP TABLE cursors; DROP TABLE recipients; DROP TABLE messages; DROP TABLE admissions;
DROP TABLE conversations; DELETE FROM sqlite_sequence WHERE name IN ('conversations','admissions'); PRAGMA user_version = 1`); err != nil {
		t.Fatal(err)
	}
	s.Close()

	s, err = Open(root)
	if err != nil {
		t.Fatalf("open of a version 1 file: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	var v int
	s.db.QueryRow("PRAGMA user_version").Scan(&v)
	if v != schemaVersion {
		t.Fatalf("user_version = %d", v)
	}
	if _, err := s.Get("arch"); err != nil {
		t.Fatalf("the name of version 1 is gone: %v", err)
	}
	register(t, s, "worker", "k-worker")
	if _, err := s.Claim("arch", "k-arch", "s-arch", false); err != nil {
		t.Fatal(err)
	}
	if m := send(t, s, "arch", SendRequest{To: []string{"worker"}, Subject: "s", Text: "t"}); m.Address != "local:c1#1" {
		t.Fatalf("first message after the migration = %s", m.Address)
	}
}

// A thread stays within AnswerLimit: the asked message whole, then the
// nearest that fit; the rest come as rows, set no status, and the cursor
// does not pass them.
func TestThreadTextBound(t *testing.T) {
	s := world(t, "arch", "worker")
	// A text of line breaks renders each line after "| ": about 18,000
	// characters for 6,000, so two of them do not fit one answer.
	full, tall := strings.Repeat("x", TextLimit), "x"+strings.Repeat("y"+string(rune(10)), TextLimit/2-1)+"z"
	send(t, s, "arch", SendRequest{To: []string{"worker"}, Subject: "one", Text: full})
	send(t, s, "worker", SendRequest{Conversation: "local:c1", ReplyTo: 1, Subject: "two", Text: tall})
	send(t, s, "arch", SendRequest{Conversation: "local:c1", ReplyTo: 2, Subject: "three", Text: tall})

	th := find(t, s, "worker", FindRequest{Message: "local:c1#2", Thread: true})
	if len(th) != 3 || th[0].Seq != 1 || th[1].Seq != 2 || th[2].Seq != 3 {
		t.Fatalf("thread = %+v", th)
	}
	// #2 is asked; #1, the message it answers, is nearest and fits; #3 does not.
	if th[1].Text != tall || th[0].Text != full || th[0].TextWithheld || !th[2].TextWithheld || th[2].Text != "" {
		t.Fatalf("which texts came whole: #1 %v/%d, #2 %d, #3 %v/%d", th[0].TextWithheld, len(th[0].Text), len(th[1].Text), th[2].TextWithheld, len(th[2].Text))
	}
	// worker is #1's and #3's recipient: #1 stays replied, #3 keeps
	// accepted. #3 is a row: address, sender, time, subject and what it
	// answers, with no statuses.
	var kept string
	if err := s.db.QueryRow(`SELECT status FROM recipients WHERE conv = 1 AND seq = 3 AND name = 'worker'`).Scan(&kept); err != nil {
		t.Fatal(err)
	}
	if status(th[0], "worker") != "replied" || kept != "accepted" {
		t.Fatalf("statuses: #1 %s, #3 %s", status(th[0], "worker"), kept)
	}
	if r := th[2]; r.Recipients != nil || r.ID != "" || r.Address != "local:c1#3" || r.From != "arch" || r.Subject != "three" || r.ReplyTo != 2 || r.At == "" {
		t.Fatalf("the row of #3 = %+v", r)
	}
	var cursor int64
	if err := s.db.QueryRow(`SELECT seq FROM cursors WHERE conv = 1 AND name = 'worker'`).Scan(&cursor); err != nil || cursor != 2 {
		t.Fatalf("the cursor = %d, %v; want 2, not past the withheld #3", cursor, err)
	}
	// Asked directly, #3 comes whole and is read.
	if got := find(t, s, "worker", FindRequest{Message: "local:c1#3"}); got[0].TextWithheld || got[0].Text != tall || status(got[0], "worker") != "read" {
		t.Fatalf("#3 asked = withheld %v, status %s", got[0].TextWithheld, status(got[0], "worker"))
	}
}
