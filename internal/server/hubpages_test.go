package server

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"

	"aimem/internal/msgstore"
)

// hubSQL runs a statement on the hub names store beside the service.
func (g *hubRig) hubSQL(t *testing.T, q string, args ...any) {
	t.Helper()
	db, err := sql.Open("sqlite", msgstore.HubPath(g.s.reg.Root()))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(q, args...); err != nil {
		t.Fatal(err)
	}
}

// TestHubPageParameters is the table of the two reads' parameters by their
// spellings. A refused one is refused the same before the store exists, for
// a name that does not exist, and with it.
func TestHubPageParameters(t *testing.T) {
	g := newHubRig(t)
	const list, events = "/v1/hub/names", "/v1/hub/names/w1/events"
	numbers := []string{"", "0", "-1", "+5", "007", "1e2", "5.0", "0x5", "ten", "9223372036854775808", "%205", "5%20", "%D9%A5"}
	var bad []string
	for _, v := range numbers {
		bad = append(bad, list+"?limit="+v, events+"?limit="+v, events+"?limit=5&before="+v)
	}
	for _, p := range []string{list, events} {
		bad = append(bad, p+"?limit", p+"?limit=201", p+"?limit=5&limit=5", p+"?limit=5&Limit=5", p+"?limit=5&befor=3", p+"?limit=5;before=3", p+"?limit=%zz", p+"?x=1")
	}
	bad = append(bad, events+"?before=3", events+"?limit=5&before=3&before=3", events+"?limit=5&after=w1",
		list+"?after=w1", list+"?limit=5&after=", list+"?limit=5&after=a&after=b", list+"?limit=5&after=W1", list+"?limit=5&after=a%0Ab",
		list+"?limit=5&after="+strings.Repeat("a", 65), list+"?limit=5&before=3")
	refused := func(when string) {
		t.Helper()
		for _, p := range bad {
			r := g.do(t, "GET", p, g.alice, "")
			var e struct{ Error, Code string }
			if json.Unmarshal(r.body, &e); r.status != 400 || e.Code != "invalid" || len(e.Error) > 300 || strings.ContainsAny(e.Error, "\n") {
				t.Errorf("%s: %s: %d %s", when, p, r.status, r.body)
			}
		}
	}
	refused("without a store")
	if r := g.do(t, "GET", list+"?limit=5", g.alice, ""); r.status != 200 || strings.TrimSpace(string(r.body)) != `{"names":[],"next_cursor":""}` {
		t.Fatalf("a page of no store: %d %s", r.status, r.body)
	}
	if _, err := os.Stat(msgstore.HubPath(g.s.reg.Root())); err == nil {
		t.Fatal("a read created the store")
	}
	g.registered(t)
	refused("with a store")
	for _, p := range []string{list + "?limit=1", list + "?limit=200", list + "?limit=5&after=c12", list + "?limit=5&after=" + strings.Repeat("a", 64),
		events + "?limit=1", events + "?limit=200", events + "?limit=5&before=1", events + "?limit=5&before=9223372036854775807"} {
		if r := g.do(t, "GET", p, g.alice, ""); r.status != 200 || !strings.Contains(string(r.body), `"next_cursor":`) {
			t.Errorf("%s: %d %s", p, r.status, r.body)
		}
	}
	// Without limit an answer is what it was: no cursor.
	for _, p := range []string{list, events} {
		if r := g.do(t, "GET", p, g.alice, ""); r.status != 200 || strings.Contains(string(r.body), "next_cursor") {
			t.Errorf("%s: %d %s", p, r.status, r.body)
		}
	}
	g.assertNoSecretLeak(t)
}

// TestHubPageTellsNothingOfAnothersName: a page of a name the caller may
// not read is answered as the name itself is, like one that does not exist,
// and a cursor that is another owner's name as one that is nobody's.
func TestHubPageTellsNothingOfAnothersName(t *testing.T) {
	g := newHubRig(t)
	g.registered(t)
	for _, name := range []string{"w1", "nobody"} {
		show := g.do(t, "GET", "/v1/hub/names/"+name, g.bob, "")
		page := g.do(t, "GET", "/v1/hub/names/"+name+"/events?limit=5&before=3", g.bob, "")
		if show.status != 404 || page.status != 404 || string(show.body) != string(page.body) {
			t.Errorf("%s: %d %s and %d %s", name, show.status, show.body, page.status, page.body)
		}
	}
	a, b := g.do(t, "GET", "/v1/hub/names?limit=5&after=w1", g.bob, ""), g.do(t, "GET", "/v1/hub/names?limit=5&after=w0", g.bob, "")
	if a.status != 200 || string(a.body) != string(b.body) {
		t.Errorf("after another's name %s, after nobody's %s", a.body, b.body)
	}
}

// hubTooLarge is the refusal of a whole answer above its bound, as a
// command of an earlier release shows it after "hub answered 400: ".
const hubTooLarge = "the whole answer is larger than the 1 MiB the hub gives at once. A newer aimem reads it in pages: upgrade aimem on the machine this command ran on (a program gives the parameter limit)"

// TestHubWholeAnswerBound: without limit an answer is given up to 1 MiB,
// to the byte, and refused above it; the pages still give every row.
func TestHubWholeAnswerBound(t *testing.T) {
	g := newHubRig(t)
	g.registered(t)
	const events = "/v1/hub/names/w1/events"
	add := func(n int, detail string) {
		g.hubSQL(t, `WITH RECURSIVE c(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM c WHERE i < ?)
INSERT INTO name_events(name, at, actor, action, detail) SELECT 'w1', '2026-12-22T00:00:00Z', 'user u', 'claimed', ? FROM c`, n, detail)
	}
	add(4000, strings.Repeat("d", 150))
	size := len(g.mustDo(t, "GET", events, g.alice, "", 200))
	add(1, "")
	row := len(g.mustDo(t, "GET", events, g.alice, "", 200)) - size
	add(1, strings.Repeat("d", msgstore.HubAnswerBytes-size-2*row))
	if n := len(g.mustDo(t, "GET", events, g.alice, "", 200)); n != msgstore.HubAnswerBytes {
		t.Fatalf("the answer at the bound is %d bytes", n)
	}
	g.hubSQL(t, `UPDATE name_events SET detail = detail || 'd' WHERE id = (SELECT max(id) FROM name_events)`)
	refusal := func(path string) {
		t.Helper()
		r := g.do(t, "GET", path, g.alice, "")
		var e struct{ Error, Code string }
		if json.Unmarshal(r.body, &e); r.status != 400 || e.Code != "page_required" || e.Error != hubTooLarge {
			t.Fatalf("%s above the bound: %d %.400s", path, r.status, r.body)
		}
	}
	refusal(events)

	g.hubSQL(t, `WITH RECURSIVE c(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM c WHERE i < 3000)
INSERT INTO names SELECT printf('x%05d', i), n.registry, n.owner, n.client, n.host, n.checkout, n.role, n.state, n.key_digest, n.key_generation, n.created_at, n.updated_at`+hubNameTail(t, g)+` FROM c, names n WHERE n.name = 'w1'`)
	g.hubSQL(t, `INSERT INTO claims(name, holder, generation, claimed_at) SELECT name, '', 0, '' FROM names WHERE name <> 'w1'`)
	refusal("/v1/hub/names")

	for path, want := range map[string]int{events + "?limit=200": 4004, "/v1/hub/names?limit=200": 3001} {
		seen, cursor := map[string]bool{}, ""
		for range 100 {
			var p struct {
				Names  []struct{ Name string }
				Events []json.RawMessage
				Next   any `json:"next_cursor"`
			}
			dec := json.NewDecoder(strings.NewReader(string(g.mustDo(t, "GET", path+cursor, g.alice, "", 200))))
			dec.UseNumber()
			if err := dec.Decode(&p); err != nil {
				t.Fatal(err)
			}
			for range p.Events {
				seen[fmt.Sprint("event ", len(seen))] = true
			}
			for _, n := range p.Names {
				seen[n.Name] = true
			}
			next := fmt.Sprint(p.Next)
			if next == "" || next == "0" {
				break
			}
			if cursor = "&after=" + url.QueryEscape(next); p.Events != nil {
				cursor = "&before=" + next
			}
		}
		if len(seen) != want {
			t.Errorf("%s: %d rows, want %d", path, len(seen), want)
		}
	}
}

// hubNameTail is the columns of names after updated_at, as a copy of a row
// selects them.
func hubNameTail(t *testing.T, g *hubRig) string {
	t.Helper()
	db, err := sql.Open("sqlite", msgstore.HubPath(g.s.reg.Root()))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows, err := db.Query(`SELECT name FROM pragma_table_info('names') ORDER BY cid`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	tail, on := "", false
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			t.Fatal(err)
		}
		if on {
			tail += ", n." + c
		}
		on = on || c == "updated_at"
	}
	return tail
}
