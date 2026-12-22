package msgstore

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// fill adds n events to a name's history and returns every event ID of the
// name, newest first.
func (s *Store) fill(t *testing.T, name string, n int, detail string) []int64 {
	t.Helper()
	if _, err := s.db.Exec(`WITH RECURSIVE c(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM c WHERE i < ?)
INSERT INTO name_events(name, at, actor, action, detail) SELECT ?, '2026-12-22T00:00:00Z', 'user u', 'claimed', ? || i FROM c WHERE ? > 0`, n, name, detail, n); err != nil {
		t.Fatal(err)
	}
	rows, err := s.db.Query(`SELECT id FROM name_events WHERE name = ? ORDER BY id DESC`, name)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	return ids
}

// TestHubEventPages: every size of a history against a page, with another
// name's events between. The pages give every event once, newest first, and
// only the last one has no cursor.
func TestHubEventPages(t *testing.T) {
	for _, total := range []int{0, 1, 4, 5, 6, 10, 11} {
		s, _ := openHub(t)
		keyedHub(t, s, "w1")
		keyedHub(t, s, "w2")
		if _, err := s.db.Exec(`DELETE FROM name_events`); err != nil {
			t.Fatal(err)
		}
		var want []string
		for i := range total {
			s.fill(t, "w1", 1, fmt.Sprintf("event %d-", i))
			s.fill(t, "w2", 1, "other")
			want = append([]string{fmt.Sprintf("event %d-1", i)}, want...)
		}
		var got []string
		page := HubPage{Rows: 5}
		for pages := 1; ; pages++ {
			ev, next, err := s.HubEvents("w1", hubOwner, page)
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range ev {
				got = append(got, e.Detail)
			}
			if next == 0 {
				if wantPages := max(1, (total+4)/5); pages != wantPages {
					t.Fatalf("%d events: %d pages, want %d", total, pages, wantPages)
				}
				break
			}
			if len(ev) != 5 || pages > 3 {
				t.Fatalf("%d events: page %d has %d events and a cursor", total, pages, len(ev))
			}
			page.Before = next
		}
		if !slices.Equal(got, want) {
			t.Fatalf("%d events: %v, want %v", total, got, want)
		}
	}
}

// TestHubEventCursor: a cursor is a position, whether an event has that ID.
func TestHubEventCursor(t *testing.T) {
	s, _ := openHub(t)
	keyedHub(t, s, "w1")
	ids := s.fill(t, "w1", 3, "e")
	for label, c := range map[string]struct {
		before int64
		want   int
	}{"above the newest": {ids[0] + 1000, len(ids)}, "the oldest": {ids[len(ids)-1], 0}, "the newest": {ids[0], len(ids) - 1}} {
		ev, next, err := s.HubEvents("w1", hubOwner, HubPage{Rows: 200, Before: c.before})
		if err != nil || len(ev) != c.want || next != 0 {
			t.Errorf("%s: %d events, next %d, %v; want %d", label, len(ev), next, err, c.want)
		}
	}
}

// TestHubPageBytes: a page ends at its bytes when its rows are large, and a
// whole answer above its bound is refused.
func TestHubPageBytes(t *testing.T) {
	s, _ := openHub(t)
	keyedHub(t, s, "w1")
	ids := s.fill(t, "w1", 150, strings.Repeat("x", 10_000))
	seen := 0
	page := HubPage{Rows: HubPageRows}
	for range len(ids) {
		ev, next, err := s.HubEvents("w1", hubOwner, page)
		if err != nil || len(ev) == 0 {
			t.Fatal(len(ev), err)
		}
		if raw, _ := json.Marshal(ev); len(raw) > HubPageBytes+2 {
			t.Fatalf("a page of %d bytes", len(raw))
		}
		seen += len(ev)
		if page.Before = next; next == 0 {
			break
		}
	}
	if seen != len(ids) {
		t.Fatalf("the pages gave %d of %d events", seen, len(ids))
	}
	if ev, _, err := s.HubEvents("w1", hubOwner, HubPage{}); !errors.Is(err, ErrHubTooLarge) || ev != nil {
		t.Fatalf("the whole history: %d events, %v", len(ev), err)
	}
	// One row above the bound is still a page, so the pages go on.
	s.fill(t, "w1", 1, strings.Repeat("y", HubPageBytes+10))
	if ev, next, err := s.HubEvents("w1", hubOwner, page); err != nil || len(ev) != 1 || next == 0 {
		t.Fatalf("a large row: %d events, next %d, %v", len(ev), next, err)
	}
}

// TestHubListPages: the pages of the list by who reads them. Another
// owner's names between never shorten a page, and a cursor nobody may read,
// or that no register accepts, is a position like another.
func TestHubListPages(t *testing.T) {
	s, _ := openHub(t)
	var own, all []string
	for i := range 12 {
		name, owner := fmt.Sprintf("n%02d", i), hubOwner.UserID
		if i%2 == 1 {
			owner = hubOther.UserID
		} else {
			own = append(own, name)
		}
		all = append(all, name)
		if _, err := s.HubRegister(name, "codex", "r", owner, hubAdmin); err != nil {
			t.Fatal(err)
		}
	}
	for label, c := range map[string]struct {
		by   HubActor
		rows int
		want []string
	}{"owner, two full pages": {hubOwner, 3, own}, "owner, one page": {hubOwner, 6, own}, "owner, a short last page": {hubOwner, 4, own}, "admin": {hubAdmin, 5, all}, "nobody": {HubActor{}, 5, nil}} {
		var got []string
		page := HubPage{Rows: c.rows}
		for range 10 {
			names, next, err := s.HubList(c.by, page)
			if err != nil {
				t.Fatal(err)
			}
			for _, n := range names {
				got = append(got, n.Name)
			}
			if next == "" {
				break
			}
			if len(names) != c.rows {
				t.Fatalf("%s: a page of %d with a cursor", label, len(names))
			}
			page.After = next
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, want %v", label, got, c.want)
		}
	}
	for _, after := range []string{"n01", "n01x"} {
		names, _, err := s.HubList(hubOwner, HubPage{Rows: 1, After: after})
		if err != nil || len(names) != 1 || names[0].Name != "n02" {
			t.Errorf("after %s: %v %v", after, names, err)
		}
	}
	for v, ok := range map[string]bool{"w1": true, "c12": true, "all": true, "": false, "W1": false, "a b": false, strings.Repeat("a", 64): true, strings.Repeat("a", 65): false} {
		if err := ValidHubAfter(v); (err == nil) != ok {
			t.Errorf("after %q: %v", v, err)
		}
	}
}
