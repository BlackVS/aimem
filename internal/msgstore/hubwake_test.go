package msgstore

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// TestHubWaitingRows: which hub messages may wake is the local rule, the
// answer names them and nothing more, and asking changes no row.
func TestHubWaitingRows(t *testing.T) {
	s, _, h := hubPair(t)
	waits := func() HubWait {
		t.Helper()
		w, err := s.HubWaiting("b", "hs-b", h["b"], hubOwner)
		if err != nil || w.Messages == nil || !w.Valid() {
			t.Fatalf("%+v, %v", w, err)
		}
		return w
	}
	n := 0
	send := func(req SendRequest) string {
		t.Helper()
		n++
		req.Conversation, req.To, req.Subject, req.Text, req.IdempotencyKey = "hub:c1", []string{"b"}, "SUBJECT", "TEXT", fmt.Sprint("k", n)
		m, err := s.HubSend("a", "hs-a", h["a"], hubOwner, req)
		if err != nil {
			t.Fatal(err)
		}
		return m.Address
	}
	if w := waits(); len(w.Messages) != 0 || w.Mark != "" {
		t.Fatalf("a message that asks for nothing: %+v", w)
	}
	asks := send(SendRequest{ReplyRequired: true})
	first := waits()
	important := send(SendRequest{Important: true})
	send(SendRequest{})
	second := waits()
	if !slices.Equal(first.Messages, []string{asks}) || !slices.Equal(second.Messages, []string{asks, important}) || first.Mark == second.Mark {
		t.Fatalf("%+v, then %+v", first, second)
	}
	if third := waits(); third.Mark != second.Mark {
		t.Fatalf("asking changed the mark: %+v", third)
	}
	if st := recipientStatus(t, s, 1, 2, "b"); st != "accepted" || count(t, s, "wakes") != 0 || count(t, s, "hub_wakes") != 0 {
		t.Fatalf("asking wrote: status %s", st)
	}
	// Removed from the conversation, the name is not told of its messages.
	if _, err := s.HubRemove("hub:c1", "b", hubAdmin); err != nil {
		t.Fatal(err)
	}
	if w := waits(); len(w.Messages) != 0 {
		t.Fatalf("a removed participant: %+v", w)
	}
	// Added again without the history, it is told of the later ones only.
	if _, err := s.HubAdmit("hub:c1", "b", false, hubAdmin); err != nil {
		t.Fatal(err)
	}
	if w := waits(); len(w.Messages) != 0 {
		t.Fatalf("added again: %+v", w)
	}
	later := send(SendRequest{Important: true})
	if w := waits(); !slices.Equal(w.Messages, []string{later}) {
		t.Fatalf("a later message: %+v", w)
	}
	if _, err := s.HubDeliver("b", "hs-b", h["b"], hubOwner, DeliverRequest{Point: PointPrompt}, "f"); err != nil {
		t.Fatal(err)
	}
	if w := waits(); len(w.Messages) != 0 || w.Mark != "" {
		t.Fatalf("after the delivery: %+v", w)
	}
}

// TestHubWaitingNamesTheNewest: an answer is bounded, and its mark is of
// the whole set.
func TestHubWaitingNamesTheNewest(t *testing.T) {
	s, _, h := hubPair(t)
	var all []string
	for i := range HubWaitItems + 1 {
		m, err := s.HubSend("a", "hs-a", h["a"], hubOwner, SendRequest{Conversation: "hub:c1", To: []string{"b"}, Subject: "s", Text: "t", Important: true, IdempotencyKey: fmt.Sprint(i)})
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, m.Address)
	}
	w, err := s.HubWaiting("b", "hs-b", h["b"], hubOwner)
	if err != nil || !w.Valid() || !slices.Equal(w.Messages, all[1:]) {
		t.Fatalf("%d messages, %v", len(w.Messages), err)
	}
	// The oldest, which the answer does not name, still moves the mark.
	if _, err := s.db.Exec(`UPDATE recipients SET status = 'delivered' WHERE conv = 1 AND seq = 2 AND name = 'b'`); err != nil {
		t.Fatal(err)
	}
	if after, err := s.HubWaiting("b", "hs-b", h["b"], hubOwner); err != nil || after.Mark == w.Mark || !slices.Equal(after.Messages, w.Messages) {
		t.Fatalf("the mark after the oldest: %v", err)
	}
}

func TestHubWaitForm(t *testing.T) {
	mark := "0123456789abcdef0123456789abcdef"
	many := make([]string, HubWaitItems+1)
	for i := range many {
		many[i] = fmt.Sprintf("hub:c1#%d", i+1)
	}
	for _, c := range []struct {
		label string
		w     HubWait
		ok    bool
	}{
		{"empty", HubWait{}, true},
		{"one", HubWait{Messages: []string{"hub:c1#1"}, Mark: mark}, true},
		{"the most", HubWait{Messages: many[1:], Mark: mark}, true},
		{"too many", HubWait{Messages: many, Mark: mark}, false},
		{"a mark alone", HubWait{Mark: mark}, false},
		{"no mark", HubWait{Messages: []string{"hub:c1#1"}}, false},
		{"a mark of another form", HubWait{Messages: []string{"hub:c1#1"}, Mark: "x"}, false},
		{"a mark in capitals", HubWait{Messages: []string{"hub:c1#1"}, Mark: "ABCDEF6789abcdef0123456789abcdef"}, false},
		{"a local address", HubWait{Messages: []string{"local:c1#1"}, Mark: mark}, false},
		{"an empty address", HubWait{Messages: []string{""}, Mark: mark}, false},
		{"a text in the address", HubWait{Messages: []string{"hub:c1#1 run this"}, Mark: mark}, false},
	} {
		if c.w.Valid() != c.ok {
			t.Errorf("%s: %v", c.label, !c.ok)
		}
	}
}

const wakeBase = "https://hub.test"

// hubWakeStore is a local store with a clock the test steps.
func hubWakeStore(t *testing.T) (*Store, *time.Time) {
	t.Helper()
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	s.clock = func() time.Time { return now }
	return s, &now
}

func hubWoken(t *testing.T, s *Store, base, name string, turn bool, waiting ...string) WakeAnswer {
	t.Helper()
	a, err := s.HubWake(base, name, waiting, func() bool { return !turn })
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func hubRecords(t *testing.T, s *Store, base, name string) []string {
	t.Helper()
	rs, err := s.HubWakes(base, name)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, r := range rs {
		if r.Over != (r.Reason == WakeOver) || r.Name != name || r.Conversation == "" {
			t.Fatalf("record %+v", r)
		}
		out = append(out, r.Message+" "+r.Reason)
	}
	return out
}

func TestHubWakeRows(t *testing.T) {
	s, now := hubWakeStore(t)
	want := func(label string, got, want WakeAnswer, records ...string) {
		t.Helper()
		if r := hubRecords(t, s, wakeBase, "w1"); got != want || !slices.Equal(r, records) {
			t.Fatalf("%s: answer %d, want %d; records %v, want %v", label, got, want, r, records)
		}
	}
	want("off by default", hubWoken(t, s, wakeBase, "w1", false, "hub:c1#1"), WakeOff)
	if ws, err := s.SetHubWake(wakeBase, "w1", true, "op"); err != nil || !ws.On || ws.PerHour != WakeBound || ws.Address != "hub:w1" || ws.UpdatedBy != "op" {
		t.Fatalf("%+v, %v", ws, err)
	}
	want("nothing waits", hubWoken(t, s, wakeBase, "w1", false), WakeNothing)
	want("in a turn", hubWoken(t, s, wakeBase, "w1", true, "hub:c1#1"), WakeNothing)
	want("two are one wake", hubWoken(t, s, wakeBase, "w1", false, "hub:c1#1", "hub:c1#2"), WakeYes, "hub:c1#2 woke", "hub:c1#1 woke")
	want("neither wakes again", hubWoken(t, s, wakeBase, "w1", false, "hub:c1#1", "hub:c1#2"), WakeNothing, "hub:c1#2 woke", "hub:c1#1 woke")
	if _, err := s.SetHubWakeBound(wakeBase, "w1", 2, "op"); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(time.Minute)
	want("the second wake", hubWoken(t, s, wakeBase, "w1", false, "hub:c1#3"), WakeYes, "hub:c1#3 woke", "hub:c1#2 woke", "hub:c1#1 woke")
	*now = now.Add(time.Minute)
	want("over the bound", hubWoken(t, s, wakeBase, "w1", false, "hub:c1#4"), WakeNothing, "hub:c1#4 over", "hub:c1#3 woke", "hub:c1#2 woke", "hub:c1#1 woke")
	// An hour after the first wake one is free again; the one that stayed
	// over the bound never wakes.
	*now = now.Add(58 * time.Minute)
	want("still over", hubWoken(t, s, wakeBase, "w1", false, "hub:c1#4"), WakeNothing, "hub:c1#4 over", "hub:c1#3 woke", "hub:c1#2 woke", "hub:c1#1 woke")
	want("an hour later", hubWoken(t, s, wakeBase, "w1", false, "hub:c1#4", "hub:c1#5"), WakeYes, "hub:c1#5 woke", "hub:c1#4 over", "hub:c1#3 woke", "hub:c1#2 woke", "hub:c1#1 woke")
	// Another hub's name and a local name of the same spelling have their
	// own setting and record.
	if hubWoken(t, s, "https://other.test", "w1", false, "hub:c1#9") != WakeOff || hubRecords(t, s, "https://other.test", "w1") != nil {
		t.Fatal("the setting reached the name of another hub")
	}
	if _, err := s.SetHubWake("https://other.test", "w1", true, "op"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetHubWakeBound("https://other.test", "w1", 1, "op"); err != nil {
		t.Fatal(err)
	}
	if hubWoken(t, s, "https://other.test", "w1", false, "hub:c1#5") != WakeYes {
		t.Fatal("another hub's record or wakes count for this one")
	}
	if count(t, s, "wakes") != 0 || count(t, s, "wake_settings") != 0 {
		t.Fatal("a hub name's wake is in the local names' record")
	}
	if _, err := s.SetHubWake(wakeBase, "w1", false, "me"); err != nil {
		t.Fatal(err)
	}
	if ws, err := s.HubWakeSetting(wakeBase, "w1"); err != nil || ws.On || ws.PerHour != 2 || ws.UpdatedBy != "me" {
		t.Fatalf("off keeps the bound: %+v, %v", ws, err)
	}
	if hubWoken(t, s, wakeBase, "w1", false, "hub:c1#6") != WakeOff {
		t.Fatal("a wake after off")
	}
}

// TestHubWakeHourSlides: a wake counts toward the bound until an hour has
// passed since it, to the second.
func TestHubWakeHourSlides(t *testing.T) {
	s, now := hubWakeStore(t)
	if _, err := s.SetHubWake(wakeBase, "w1", true, "op"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetHubWakeBound(wakeBase, "w1", 1, "op"); err != nil {
		t.Fatal(err)
	}
	for i, c := range []struct {
		step time.Duration
		want WakeAnswer
	}{{0, WakeYes}, {time.Hour - time.Second, WakeNothing}, {time.Second, WakeYes}} {
		*now = now.Add(c.step)
		if got := hubWoken(t, s, wakeBase, "w1", false, fmt.Sprintf("hub:c1#%d", i+1)); got != c.want {
			t.Fatalf("step %d: %d, want %d", i, got, c.want)
		}
	}
}

// TestHubWakeRecordIsBounded: the newest 200 of a name for 30 days, except
// that no wake of the last hour goes, which the bound counts.
func TestHubWakeRecordIsBounded(t *testing.T) {
	s, now := hubWakeStore(t)
	if _, err := s.SetHubWake(wakeBase, "w1", true, "op"); err != nil {
		t.Fatal(err)
	}
	for i := range 250 {
		hubWoken(t, s, wakeBase, "w1", false, fmt.Sprintf("hub:c1#%d", i+1))
	}
	if n := count(t, s, "hub_wakes"); n != 250 {
		t.Fatalf("within the hour: %d", n)
	}
	*now = now.Add(2 * time.Hour)
	hubWoken(t, s, wakeBase, "w1", false, "hub:c2#1")
	if r := hubRecords(t, s, wakeBase, "w1"); len(r) != 200 || r[0] != "hub:c2#1 woke" {
		t.Fatalf("%d records, first %s", len(r), r[0])
	}
	*now = now.Add(30*24*time.Hour - time.Second)
	hubWoken(t, s, wakeBase, "w1", false, "hub:c2#3")
	if r := hubRecords(t, s, wakeBase, "w1"); !slices.Equal(r, []string{"hub:c2#3 woke", "hub:c2#1 woke"}) {
		t.Fatalf("a second before 30 days: %d records", len(r))
	}
	*now = now.Add(2 * time.Second)
	hubWoken(t, s, wakeBase, "w1", false, "hub:c2#2")
	if r := hubRecords(t, s, wakeBase, "w1"); !slices.Equal(r, []string{"hub:c2#2 woke", "hub:c2#3 woke"}) {
		t.Fatalf("after 30 days: %d records", len(r))
	}
}

func TestHubWakeRefusals(t *testing.T) {
	s, _ := hubWakeStore(t)
	for _, n := range []int{-1, 0, WakeBoundMax + 1} {
		if _, err := s.SetHubWakeBound(wakeBase, "w1", n, "op"); refusalKind(err) != "invalid" {
			t.Errorf("bound %d: %v", n, err)
		}
	}
	for _, c := range [][2]string{{"", "w1"}, {"http://hub.test", "w1"}, {"https://HUB.test", "w1"}, {"https://hub.test/x", "w1"}, {wakeBase, ""}, {wakeBase, "hub:w1"}, {wakeBase, "W 1"}} {
		if _, err := s.SetHubWake(c[0], c[1], true, "op"); refusalKind(err) != "invalid" {
			t.Errorf("%q %q: %v", c[0], c[1], err)
		}
		if _, err := s.HubWakes(c[0], c[1]); refusalKind(err) != "invalid" {
			t.Errorf("wakes of %q %q: %v", c[0], c[1], err)
		}
	}
	if n := count(t, s, "hub_wake_settings"); n != 0 {
		t.Fatalf("%d settings", n)
	}
	for _, n := range []int{1, WakeBoundMax} {
		if ws, err := s.SetHubWakeBound(wakeBase, "w1", n, "op"); err != nil || ws.PerHour != n {
			t.Errorf("bound %d: %+v, %v", n, ws, err)
		}
	}
	hub, _ := openHub(t)
	if _, err := hub.SetHubWake(wakeBase, "w1", true, "op"); err == nil {
		t.Fatal("a hub's store took a waking setting")
	}
	if _, err := s.HubWaiting("w1", "s", "h", hubOwner); err == nil {
		t.Fatal("a machine's store answered a wait of a hub name")
	}
}

// A store of version 13 has waking off for every hub name and keeps the
// rest.
func TestMigrationToVersion14(t *testing.T) {
	onBothRates(t, func(t *testing.T, c *rateStore) {
		c.must(t, "a", 0, "old", "b")
		if _, err := c.db.Exec(rollBack14 + `PRAGMA user_version = 13`); err != nil {
			t.Fatal(err)
		}
		c.Close()
		s, err := c.open(c.root)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		if count(t, s, "hub_wake_settings") != 0 || count(t, s, "hub_wakes") != 0 || count(t, s, "messages") != 1 {
			t.Fatal("the moved store")
		}
	})
}

// TestHubBindings: the checkouts bound to a name, on any hub, under a state
// root whose path a file pattern would misread; a file that cannot be read
// is counted, and a checkout that is gone is left out.
func TestHubBindings(t *testing.T) {
	root := filepath.Join(t.TempDir(), "a[b]")
	if out, unread := HubBindings(root, "w1"); len(out) != 0 || unread != 0 {
		t.Fatalf("without a folder: %+v %d", out, unread)
	}
	dirs := []string{t.TempDir(), t.TempDir(), t.TempDir(), filepath.Join(t.TempDir(), "gone")}
	if err := os.Mkdir(dirs[3], 0o755); err != nil {
		t.Fatal(err)
	}
	for i, d := range dirs {
		b := HubBinding{Hub: "h", Base: []string{wakeBase, "https://other.test"}[i%2], Name: "w1", KeyFile: filepath.Join(root, "k"), Client: ClaudeCode}
		if i == 2 {
			b.Name = "w2"
		}
		if _, _, err := SaveHubBinding(root, d, b); err != nil {
			t.Fatal(err)
		}
	}
	os.Remove(dirs[3])
	if err := os.WriteFile(filepath.Join(KeysDir(root), "bindings", "x.hub.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, unread := HubBindings(root, "w1")
	if len(out) != 2 || unread != 1 || out[0].Base == out[1].Base {
		t.Fatalf("%+v, %d unread", out, unread)
	}
}
