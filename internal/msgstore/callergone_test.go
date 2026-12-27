package msgstore

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

// everything is every row of every table of the store.
func everything(t *testing.T, s *Store) string {
	t.Helper()
	rows, err := s.db.Query(`SELECT name FROM sqlite_master WHERE type = 'table' ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	var tables []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		tables = append(tables, n)
	}
	rows.Close()
	var out strings.Builder
	for _, n := range tables {
		rows, err := s.db.Query(`SELECT * FROM "` + n + `" ORDER BY 1, 2`)
		if err != nil {
			t.Fatal(n, err)
		}
		cols, _ := rows.Columns()
		for rows.Next() {
			vals, ptrs := make([]any, len(cols)), make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				t.Fatal(err)
			}
			fmt.Fprintln(&out, n, vals)
		}
		rows.Close()
	}
	return out.String()
}

// goneOwner is the owner's token whose request has ended.
func goneOwner() HubActor {
	by := hubOwner
	by.Gone = func() bool { return true }
	return by
}

func TestACallerThatIsGoneChangesNothing(t *testing.T) {
	s, _, h := hubPair(t)
	calls := map[string]func(by HubActor) error{
		"claim again": func(by HubActor) error { _, err := s.HubClaim("b", hubKey, "hs-b", false, by); return err },
		"take-over":   func(by HubActor) error { _, err := s.HubClaim("b", hubKey, "other", true, by); return err },
		// Refused, which is recorded for a caller that waits.
		"a held name": func(by HubActor) error { _, err := s.HubClaim("b", hubKey, "other", false, by); return err },
		"fetch": func(by HubActor) error {
			_, err := s.HubDeliver("b", "hs-b", h["b"], by, DeliverRequest{Point: PointPrompt}, "K")
			return err
		},
		"find": func(by HubActor) error {
			_, err := s.HubFind("b", "hs-b", h["b"], by, FindRequest{Message: "hub:c1#1"})
			return err
		},
		"find a thread": func(by HubActor) error {
			_, err := s.HubFind("b", "hs-b", h["b"], by, FindRequest{Message: "hub:c1#1", Thread: true})
			return err
		},
	}
	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			before := everything(t, s)
			if err := call(goneOwner()); !errors.Is(err, ErrCallerGone) {
				t.Fatalf("%v", err)
			}
			if after := everything(t, s); after != before {
				t.Fatalf("before:\n%s\nafter:\n%s", before, after)
			}
		})
	}
}

// A fetch given up on, that the hub comes to after two later ones, takes no
// message away and does not replace the last fetch, which is still repeated.
func TestALateFetchTakesNoMessage(t *testing.T) {
	s, _, h := hubPair(t)
	mail := func(k string) {
		t.Helper()
		if _, err := s.HubSend("a", "hs-a", h["a"], hubOwner, SendRequest{To: []string{"b"}, Subject: k, Text: "text " + k, IdempotencyKey: k}); err != nil {
			t.Fatal(err)
		}
	}
	fetch := func(k string) string {
		t.Helper()
		d, err := s.HubDeliver("b", "hs-b", h["b"], hubOwner, DeliverRequest{Point: PointPrompt}, k)
		if err != nil || len(d.Read) != 1 {
			t.Fatalf("%s: %+v %v", k, d, err)
		}
		return d.Read[0]
	}
	fetch("K1")
	mail("m2")
	second := fetch("K2")
	mail("m3")
	if _, err := s.HubDeliver("b", "hs-b", h["b"], goneOwner(), DeliverRequest{Point: PointPrompt}, "K1"); !errors.Is(err, ErrCallerGone) {
		t.Fatal(err)
	}
	if got := fetch("K2"); got != second {
		t.Fatalf("the last fetch again gives %s, want %s", got, second)
	}
	if got := fetch("K3"); got == second {
		t.Fatalf("the third message did not come: %s", got)
	}
}

// A fetch that was dropped gives its messages once when its key is repeated.
func TestADroppedFetchIsRepeated(t *testing.T) {
	s, _, h := hubPair(t)
	fetch := func(by HubActor, key string) (int, error) {
		d, err := s.HubDeliver("b", "hs-b", h["b"], by, DeliverRequest{Point: PointPrompt}, key)
		return len(d.Read), err
	}
	if n, err := fetch(goneOwner(), "K"); n != 0 || !errors.Is(err, ErrCallerGone) {
		t.Fatal(n, err)
	}
	if n, err := fetch(hubOwner, "K"); n != 1 || err != nil {
		t.Fatal(n, err)
	}
	if n, err := fetch(hubOwner, "K2"); n != 0 || err != nil {
		t.Fatal(n, err)
	}
}

// A release does not ask: it frees the name although its caller is gone.
func TestAReleaseOfACallerThatIsGone(t *testing.T) {
	s, _, _ := hubPair(t)
	if n, err := s.HubRelease("b", hubKey, "hs-b", goneOwner()); err != nil || n.Holder != "" {
		t.Fatalf("%+v %v", n, err)
	}
}

// A caller that is there when the work begins and gone at the last step before
// the commit: nothing of the call stands. The caller of a claim or a fetch
// gives up while it is written, the caller of a find when the work is done.
func TestACallerThatGivesUpDuringTheWork(t *testing.T) {
	for _, c := range []struct {
		name, step string
		call       func(s *Store, handle string, by HubActor) error
	}{
		{"claim", "claim", func(s *Store, _ string, by HubActor) error {
			_, err := s.HubClaim("b", hubKey, "hs-b", false, by)
			return err
		}},
		{"take-over", "claim", func(s *Store, _ string, by HubActor) error {
			_, err := s.HubClaim("b", hubKey, "other", true, by)
			return err
		}},
		{"fetch", "deliver", func(s *Store, h string, by HubActor) error {
			_, err := s.HubDeliver("b", "hs-b", h, by, DeliverRequest{Point: PointPrompt}, "K")
			return err
		}},
		{"find", "asked", func(s *Store, h string, by HubActor) error {
			_, err := s.HubFind("b", "hs-b", h, by, FindRequest{Message: "hub:c1#1"})
			return err
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, _, h := hubPair(t)
			before := everything(t, s)
			gone := false
			by := hubOwner
			by.Gone = func() bool { return gone }
			s.fault = func(at string) error {
				gone = gone || at == c.step
				return nil
			}
			err := c.call(s, h["b"], by)
			s.fault = nil
			if !gone {
				t.Fatalf("the call did not come to the step %q", c.step)
			}
			if !errors.Is(err, ErrCallerGone) {
				t.Fatalf("%v", err)
			}
			if after := everything(t, s); after != before {
				t.Fatalf("before:\n%s\nafter:\n%s", before, after)
			}
		})
	}
}

// A caller that gives up between the check and the commit: its call stands,
// and its next one is carried out after it, so the newer handle is the one
// that holds.
func TestACallerThatGivesUpAfterTheCheck(t *testing.T) {
	type result struct {
		n   Name
		err error
	}
	for _, c := range []struct {
		name string
		call func(s *Store, by HubActor) error
	}{
		{"claim", func(s *Store, by HubActor) error { _, err := s.HubClaim("b", hubKey, "hs-b", false, by); return err }},
		{"take-over", func(s *Store, by HubActor) error { _, err := s.HubClaim("b", hubKey, "hs-b2", true, by); return err }},
	} {
		for _, next := range []string{"hs-b", "hs-b2", "hs-b3"} {
			t.Run(c.name+", then "+next, func(t *testing.T) {
				s, _, _ := hubPair(t)
				newer := make(chan result, 1)
				asked := false
				by := hubOwner
				by.Gone = func() bool {
					asked = true
					go func() {
						n, err := s.HubClaim("b", hubKey, next, true, hubOwner)
						newer <- result{n, err}
					}()
					return false
				}
				if err := c.call(s, by); err != nil {
					t.Fatal(err)
				}
				if !asked {
					t.Fatal("the call was committed without the question, so nothing follows it")
				}
				r := <-newer
				if r.err != nil || r.n.Holder != next {
					t.Fatalf("%+v %v", r.n, r.err)
				}
				if _, err := s.HubDeliver("b", next, r.n.Handle, hubOwner, DeliverRequest{Point: PointPrompt}, "K"); err != nil {
					t.Fatal("the newer claim does not hold:", err)
				}
			})
		}
	}
}

// A fetch whose caller gives up after the check stands, and its repeat, which
// comes after it, gives the message.
func TestAFetchGivenUpAfterTheCheck(t *testing.T) {
	s, _, h := hubPair(t)
	fetch := func(by HubActor, key string) Delivery {
		t.Helper()
		d, err := s.HubDeliver("b", "hs-b", h["b"], by, DeliverRequest{Point: PointPrompt}, key)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	asked := false
	by := hubOwner
	by.Gone = func() bool { asked = true; return false }
	if d := fetch(by, "K"); !asked || len(d.Read) != 1 {
		t.Fatalf("asked %v, %+v", asked, d)
	}
	if d := fetch(hubOwner, "K"); !strings.Contains(d.Text, "first") {
		t.Fatalf("the repeat: %+v", d)
	}
	if d := fetch(hubOwner, "K2"); d.Text != "" {
		t.Fatalf("the next: %+v", d)
	}
}
