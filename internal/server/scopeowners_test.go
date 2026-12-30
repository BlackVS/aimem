package server

// A project's scope owners (reviewgates.ScopeOwners): served and written by
// the review gates' routes, kept beside the record under keys of their own.

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"aimem/internal/access"
	"aimem/internal/reviewgates"
	"aimem/internal/store"
)

const gatesPath = "/v1/projects/alpha/review-gates"

type scopeOwnersBody struct {
	Status      string                          `json:"status"`
	ReviewGates *reviewgates.Gates              `json:"review_gates"`
	ScopeOwners *reviewgates.ScopeOwnersAnswer  `json:"scope_owners"`
	History     []reviewgates.Change            `json:"history"`
	Owners      []reviewgates.ScopeOwnersChange `json:"scope_owners_history"`
}

type putBody struct {
	Action      *string            `json:"action"`
	ReviewGates *reviewgates.Gates `json:"review_gates"`
	ScopeOwners *struct {
		Action   string                   `json:"action"`
		Now      *reviewgates.ScopeOwners `json:"now"`
		Previous *reviewgates.ScopeOwners `json:"previous"`
	} `json:"scope_owners"`
}

// ownersRig is a hub whose alpha has a repository.
type ownersRig struct{ *teamRig }

func newOwnersRig(t *testing.T) *ownersRig {
	t.Helper()
	g := &ownersRig{newTeamRig(t)}
	g.repository(t, `{"kind":"github","url":"https://github.com/example/alpha.git"}`)
	return g
}

func (g *ownersRig) repository(t *testing.T, body string) {
	t.Helper()
	if r := g.call(t, g.tls, "PUT", "/v1/projects/alpha/repository", g.env, nil, body, true); r.status != 200 {
		t.Fatalf("repository: %d %s", r.status, r.body)
	}
}

func (g *ownersRig) put(t *testing.T, body string) (identityResp, putBody) {
	t.Helper()
	r := g.call(t, g.tls, "PUT", gatesPath, g.env, nil, body, true)
	var b putBody
	json.Unmarshal(r.body, &b)
	return r, b
}

func (g *ownersRig) mustPut(t *testing.T, body string) putBody {
	t.Helper()
	r, b := g.put(t, body)
	if r.status != 200 {
		t.Fatalf("%s: %d %s", body, r.status, r.body)
	}
	return b
}

func (g *ownersRig) read(t *testing.T) scopeOwnersBody {
	t.Helper()
	r := g.call(t, g.tls, "GET", gatesPath+"?history=1", g.env, nil, "", true)
	var b scopeOwnersBody
	if r.status != 200 || json.Unmarshal(r.body, &b) != nil || b.ScopeOwners == nil {
		t.Fatalf("read: %d %s", r.status, r.body)
	}
	return b
}

// stored is everything the two records and their histories hold.
func (g *ownersRig) stored(t *testing.T) string {
	t.Helper()
	db, err := g.s.reg.OpenExisting("alpha")
	if err != nil {
		t.Fatal(err)
	}
	out := ""
	for _, k := range []string{"review_gates", "review_gates_history", "review_scope_owners", "review_scope_owners_history"} {
		v, err := db.GetMeta(k)
		if err != nil {
			t.Fatal(err)
		}
		out += k + "=" + v + "\n"
	}
	return out
}

// Set, change, none named and clear, each with the values before and after,
// the record untouched, and the list readable before there is a record.
func TestScopeOwnersSetReadClear(t *testing.T) {
	g := newOwnersRig(t)
	r := g.call(t, g.tls, "GET", gatesPath, g.alice, nil, "", true)
	if r.status != 200 || !strings.Contains(string(r.body), `"scope_owners":{"status":"not_set","accounts":null,"note":"not set: unknown, ask the person; never read it as \"none named\""}`) {
		t.Fatalf("not set: %d %s", r.status, r.body)
	}
	for _, step := range []struct {
		body, action string
		before       []string // nil: not set
		after        []string
	}{
		{`{"scope_owners":[]}`, "project.scope_owners.set", nil, []string{}},
		{`{"scope_owners":["alice"]}`, "project.scope_owners.set", []string{}, []string{"alice"}},
		{`{"scope_owners":["Alice","architect-bot"]}`, "project.scope_owners.set", []string{"alice"}, []string{"Alice", "architect-bot"}},
		{`{"scope_owners":["Alice","architect-bot"]}`, "project.scope_owners.set", []string{"Alice", "architect-bot"}, []string{"Alice", "architect-bot"}},
		{`{"scope_owners":[]}`, "project.scope_owners.set", []string{"Alice", "architect-bot"}, []string{}},
		{`{"clear_scope_owners":true}`, "project.scope_owners.clear", []string{}, nil},
	} {
		b := g.mustPut(t, step.body)
		names := func(o *reviewgates.ScopeOwners) []string {
			if o == nil {
				return nil
			}
			return o.Accounts
		}
		if o := b.ScopeOwners; o == nil || o.Action != step.action || !reflect.DeepEqual(names(o.Previous), step.before) || !reflect.DeepEqual(names(o.Now), step.after) {
			t.Fatalf("%s answered %+v", step.body, o)
		}
		if b.Action != nil || b.ReviewGates != nil {
			t.Fatalf("%s answered a change of the record: %+v", step.body, b)
		}
		got := g.read(t)
		if got.Status != "not_set" || got.ReviewGates != nil || len(got.History) != 0 {
			t.Fatalf("%s changed the record: %+v", step.body, got)
		}
		if !reflect.DeepEqual(got.ScopeOwners.Accounts, step.after) || (got.ScopeOwners.Status == "not_set") != (step.after == nil) {
			t.Fatalf("after %s: %+v", step.body, got.ScopeOwners)
		}
		if len(got.Owners) == 0 {
			t.Fatalf("no history after %s", step.body)
		}
		if h := got.Owners[0]; h.Action != step.action || !reflect.DeepEqual(names(h.Old), step.before) || !reflect.DeepEqual(names(h.New), step.after) || h.By == "" || h.At == "" {
			t.Fatalf("history after %s: %+v", step.body, h)
		}
	}
	if n := len(g.read(t).Owners); n != 6 {
		t.Fatalf("%d entries of history", n)
	}
	if r, _ := g.put(t, `{"clear_scope_owners":true}`); r.status != 404 || !strings.Contains(string(r.body), "no scope owners are set for this project") {
		t.Fatalf("clear with nothing set: %d %s", r.status, r.body)
	}
	// Each half is cleared alone.
	g.mustPut(t, `{"external_review":"none","scope_owners":["alice"]}`)
	g.mustPut(t, `{"clear":true}`)
	if got := g.read(t); got.Status != "not_set" || !reflect.DeepEqual(got.ScopeOwners.Accounts, []string{"alice"}) {
		t.Fatalf("a clear of the record: %+v %+v", got, got.ScopeOwners)
	}
	g.mustPut(t, `{"external_review":"none"}`)
	g.mustPut(t, `{"clear_scope_owners":true}`)
	if got := g.read(t); got.Status != "set" || got.ScopeOwners.Status != "not_set" {
		t.Fatalf("a clear of the list: %+v %+v", got, got.ScopeOwners)
	}
	g.mustPut(t, `{"clear":true}`)
	if r, _ := g.put(t, `{"clear":true}`); r.status != 404 || !strings.Contains(string(r.body), "no review gates are set for this project") {
		t.Fatalf("clear with no record: %d %s", r.status, r.body)
	}
	// The history is an admin's and is bounded.
	if r := g.call(t, g.tls, "GET", gatesPath+"?history=1", g.alice, nil, "", true); r.status != 403 || strings.Contains(string(r.body), "scope_owners") {
		t.Fatalf("history for an ordinary token: %d %s", r.status, r.body)
	}
	if r := g.call(t, g.tls, "GET", gatesPath, g.env, nil, "", true); strings.Contains(string(r.body), "history") {
		t.Fatalf("a plain read with the history: %s", r.body)
	}
	for range 50 {
		g.mustPut(t, `{"scope_owners":["alice"]}`)
	}
	for range 2 {
		g.mustPut(t, `{"scope_owners":["bob"]}`)
		if h := g.read(t).Owners; len(h) != 50 || h[0].New.Accounts[0] != "bob" {
			t.Fatalf("the history holds %d entries, want 50 with the newest first", len(h))
		}
	}
}

// The body's own shapes: what each writes, and what is refused before the
// store is touched.
func TestScopeOwnersBodyShapes(t *testing.T) {
	g := newOwnersRig(t)
	g.mustPut(t, `{"external_review":"none","scope_owners":["alice"]}`)
	list := func() []string { return g.read(t).ScopeOwners.Accounts }
	for _, c := range []struct {
		name, body string
		want       []string
	}{
		{"absent: the list stays", `{"external_review":"none"}`, []string{"alice"}},
		{"an escape in a name", `{"scope_owners":["\u0062ob"]}`, []string{"bob"}},
		{"named twice: the last counts", `{"scope_owners":["bob"],"scope_owners":["carol"]}`, []string{"carol"}},
		{"an empty list", `{"scope_owners":[]}`, []string{}},
		{"16 accounts", `{"scope_owners":["a1","a2","a3","a4","a5","a6","a7","a8","a9","a10","a11","a12","a13","a14","a15","a16"]}`,
			[]string{"a1", "a2", "a3", "a4", "a5", "a6", "a7", "a8", "a9", "a10", "a11", "a12", "a13", "a14", "a15", "a16"}},
	} {
		g.mustPut(t, c.body)
		if got := list(); !reflect.DeepEqual(got, c.want) {
			t.Fatalf("%s: %q", c.name, got)
		}
	}
	// The record's own key has the same two rules.
	g.mustPut(t, `{"external_review":"required","external_review":"none"}`)
	if got := g.read(t); got.ReviewGates.ExternalReview != "none" {
		t.Fatalf("external_review named twice: %+v", got.ReviewGates)
	}
	before := g.stored(t)
	for _, c := range []struct{ body, want string }{
		{`{"scope_owners":null}`, `field \"scope_owners\": must not be null`},
		{`{"scope_owners":"alice"}`, `field \"scope_owners\"`},
		{`{"scope_owners":7}`, `field \"scope_owners\"`},
		{`{"scope_owners":{"accounts":["alice"]}}`, `field \"scope_owners\"`},
		{`{"scope_owners":["alice",7]}`, `field \"scope_owners\"`},
		{`{"scope_owners":["alice",null]}`, "scope owner 2 is empty"},
		{`{"scope_owners":[""]}`, "scope owner 1 is empty"},
		{`{"scope_owners":["@alice"]}`, "without the leading @"},
		{`{"scope_owners":["alice","ALICE"]}`, "a second time"},
		{`{"Scope_Owners":["mallory"]}`, `field \"Scope_Owners\": unknown field`},
		{`{"External_Review":"none"}`, `field \"External_Review\": unknown field`},
		{`{"scope_owners":["mallory"],"external_reviewer":"mallory"}`, "external_reviewer needs external_review"},
		{`{"scope_owners":["mallory"],"external_review":"optional"}`, "external_review must be one of"},
		{`{"external_review":"none","scope_owners":["mallory","-"]}`, "scope owner 2 must be a forge account name"},
		{`{"clear":true,"scope_owners":[]}`, "clear takes no other field"},
		{`{"clear":true,"clear_scope_owners":true}`, "takes no other field"},
		{`{"clear_scope_owners":true,"scope_owners":["mallory"]}`, "clear_scope_owners takes no other field"},
		{`{"clear_scope_owners":true,"external_review":"none"}`, "clear_scope_owners takes no other field"},
		{`{"clear_scope_owners":false}`, `field \"clear_scope_owners\": must be true`},
		{`{"clear_scope_owners":null}`, `field \"clear_scope_owners\"`},
		{`{}`, "is required"},
	} {
		r, _ := g.put(t, c.body)
		if r.status != 400 || !strings.Contains(string(r.body), c.want) || strings.Contains(string(r.body), "mallory") {
			t.Errorf("%s: %d %s, want %q", c.body, r.status, r.body, c.want)
		}
		if after := g.stored(t); after != before {
			t.Fatalf("the refused %s wrote:\n%s", c.body, after)
		}
	}
}

// Named accounts need the repository, none named does not, and a repository
// that is changed or cleared later leaves the list as it is for every
// reader.
func TestScopeOwnersAndTheRepository(t *testing.T) {
	g := &ownersRig{newTeamRig(t)}
	for _, body := range []string{`{"scope_owners":["alice"]}`, `{"external_review":"none","scope_owners":["alice"]}`} {
		if r, _ := g.put(t, body); r.status != 409 || !strings.Contains(string(r.body), "naming scope owners needs the project's repository") || !strings.Contains(string(r.body), "aimem project repo set") {
			t.Fatalf("%s without a repository: %d %s", body, r.status, r.body)
		}
		if got := g.read(t); got.Status != "not_set" || got.ScopeOwners.Status != "not_set" || len(got.History)+len(got.Owners) != 0 {
			t.Fatalf("the refused %s wrote: %+v", body, got)
		}
	}
	g.mustPut(t, `{"scope_owners":[]}`)
	g.repository(t, `{"kind":"github","url":"https://github.com/example/alpha.git"}`)
	g.mustPut(t, `{"scope_owners":["alice"]}`)
	for _, repo := range []string{`{"kind":"gitea","url":"https://forge.example.org/team/alpha.git"}`, `{"clear":true}`} {
		g.repository(t, repo)
		for who, r := range map[string]identityResp{
			"ordinary token": g.call(t, g.tls, "GET", gatesPath, g.alice, nil, "", true),
			"team session":   g.team(t, "GET", gatesPath),
		} {
			if r.status != 200 || !strings.Contains(string(r.body), `"scope_owners":{"status":"set","accounts":["alice"]`) {
				t.Fatalf("%s after %s: %d %s", who, repo, r.status, r.body)
			}
		}
	}
}

// One request's writes are one step: a write that fails at any of the four
// keys leaves all of them as they were.
func TestScopeOwnersOneStep(t *testing.T) {
	g := newOwnersRig(t)
	g.mustPut(t, `{"external_review":"none","scope_owners":["alice"]}`)
	db, err := sql.Open("sqlite", filepath.Join(g.s.reg.Root(), "projects", "alpha", "journal.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	before := g.stored(t)
	const both = `{"external_review":"required","external_reviewer":"review-bot","scope_owners":["bob"]}`
	for _, key := range []string{"review_gates", "review_gates_history", "review_scope_owners", "review_scope_owners_history"} {
		if _, err := db.Exec(fmt.Sprintf(`CREATE TRIGGER stop BEFORE INSERT ON meta WHEN NEW.key='%s' BEGIN SELECT RAISE(ABORT,'stopped here'); END`, key)); err != nil {
			t.Fatal(err)
		}
		if r, _ := g.put(t, both); r.status != 500 || !strings.Contains(string(r.body), "stopped here") {
			t.Fatalf("stopped at %s: %d %s", key, r.status, r.body)
		}
		if after := g.stored(t); after != before {
			t.Fatalf("stopped at %s, and written:\n%s", key, after)
		}
		if _, err := db.Exec(`DROP TRIGGER stop`); err != nil {
			t.Fatal(err)
		}
	}
	g.mustPut(t, both)
	if got := g.read(t); got.ReviewGates.ExternalReviewer != "review-bot" || !reflect.DeepEqual(got.ScopeOwners.Accounts, []string{"bob"}) {
		t.Fatalf("with nothing in the way: %+v %+v", got.ReviewGates, got.ScopeOwners)
	}
}

// A stored record or list that is not JSON, has a wrong type or that no set
// could store fails the read, and an admin's set replaces a malformed list.
func TestScopeOwnersDamagedInTheStore(t *testing.T) {
	g := newOwnersRig(t)
	g.mustPut(t, `{"external_review":"none"}`)
	db, err := g.s.reg.OpenExisting("alpha")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		key, words string
		values     []string
	}{
		{"review_gates", "stored review gates are", []string{`{}`, `null`, `{"external_review":"required"}`, `{"external_review":7}`, `{not json`, `{"external_review":"none"}{}`}},
		{"review_scope_owners", "stored scope owners are", []string{`{}`, `null`, `{"accounts":null}`, `{"accounts":["@alice"]}`, `{"accounts":["alice","ALICE"]}`, `{"accounts":7}`, `{not json`, `{"accounts":[]}{}`}},
	} {
		for _, stored := range c.values {
			if err := db.SetMeta(c.key, stored); err != nil {
				t.Fatal(err)
			}
			r := g.call(t, g.tls, "GET", gatesPath, g.alice, nil, "", true)
			if r.status != 500 || !strings.Contains(string(r.body), c.words) || strings.Contains(string(r.body), `"status"`) {
				t.Fatalf("%s holds %s: %d %s", c.key, stored, r.status, r.body)
			}
		}
		if err := db.SetMeta(c.key, ""); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.SetMeta("review_scope_owners", `{"accounts":["@alice"]}`); err != nil {
		t.Fatal(err)
	}
	g.mustPut(t, `{"scope_owners":["alice"]}`)
	if got := g.read(t); !reflect.DeepEqual(got.ScopeOwners.Accounts, []string{"alice"}) {
		t.Fatalf("after the repair: %+v", got.ScopeOwners)
	}
}

// Nobody but an admin writes the list.
func TestScopeOwnersRefusedWriters(t *testing.T) {
	g := newOwnersRig(t)
	g.mustPut(t, `{"scope_owners":["alice"]}`)
	before := g.stored(t)
	_, readOnly, err := g.db.IssueScoped("admin", g.aliceID, "reader", access.ScopeReadOnly, "", time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	writer, digest, _ := NewTokenSecret()
	if err := SaveTokens(g.s.reg.Root(), []TokenEntry{{Name: "old-writer", Role: "writer", SHA256: digest}}); err != nil {
		t.Fatal(err)
	}
	handle := validHandle(t)
	g.secrets = append(g.secrets, readOnly, writer, handle)
	for _, w := range []struct {
		name, bearer string
		headers      map[string]string
		status       int
		code         string
	}{
		{"ordinary token", g.alice, nil, 403, ""},
		{"project token", g.project, nil, 403, ""},
		{"read-only token", readOnly, nil, 403, ""},
		{"legacy writer token", writer, nil, 403, ""},
		{"no token", "", nil, 401, ""},
		{"an unknown token", "aimem_user_nobody", nil, 401, ""},
		{"team session", g.alice, teamHeader(handle), 0, "team_operation_unsupported"},
	} {
		for _, body := range []string{`{"scope_owners":["mallory"]}`, `{"clear_scope_owners":true}`} {
			r := g.call(t, g.tls, "PUT", gatesPath, w.bearer, w.headers, body, true)
			if r.status == 200 || w.status != 0 && r.status != w.status || w.code != "" && r.code() != w.code {
				t.Errorf("%s with %s: %d %s", w.name, body, r.status, r.body)
			}
			if after := g.stored(t); after != before {
				t.Fatalf("%s with %s wrote:\n%s", w.name, body, after)
			}
		}
	}
	// The generic metadata route takes only listed keys, from an admin too.
	for _, key := range []string{"review_scope_owners", "review_scope_owners_history"} {
		for name, bearer := range map[string]string{"legacy writer token": writer, "admin": g.env} {
			for _, method := range []string{"PUT", "GET"} {
				r := g.call(t, g.tls, method, "/v1/projects/alpha/meta/"+key, bearer, nil, `{"value":"{\"accounts\":[\"mallory\"]}"}`, true)
				if r.status != 403 || !strings.Contains(string(r.body), "is not exposed") {
					t.Errorf("%s, %s of %s: %d %s", name, method, key, r.status, r.body)
				}
			}
		}
		// Another hub's configuration does not carry it either, for a
		// project or for a group.
		for _, p := range []string{"alpha", "group-example"} {
			res := store.ImportGroupConfigRecord(g.s.reg, store.ConfigRecord{Project: p, Key: key, Value: `{"accounts":["mallory"]}`, TS: "2030-01-01T00:00:00Z"})
			if res != (store.ConfigResult{}) {
				t.Errorf("a config record of %s with %s was taken: %+v", p, key, res)
			}
		}
	}
	if after := g.stored(t); after != before {
		t.Fatalf("written:\n%s", after)
	}
	g.assertNoSecretLeak(t)
}

// team.read carries the list beside the record in every state, no peer
// credential writes it, and a damaged list refuses the whole read.
func TestTeamReadCarriesTheScopeOwners(t *testing.T) {
	g := newBoardRig(t)
	lists := func() map[string]string {
		t.Helper()
		r := g.readAll(t, g.teamRegRig.read)
		var v struct {
			Teams []struct {
				Projects []struct {
					Project     string          `json:"project"`
					ScopeOwners json.RawMessage `json:"scope_owners"`
				} `json:"projects"`
			} `json:"teams"`
		}
		if r.status != 200 || json.Unmarshal(r.body, &v) != nil {
			t.Fatalf("team.read: %d %s", r.status, r.body)
		}
		out := map[string]string{}
		for _, tm := range v.Teams {
			for _, p := range tm.Projects {
				out[p.Project] = string(p.ScopeOwners)
			}
		}
		return out
	}
	if r := g.admin(t, "PUT", "/v1/projects/alpha/repository", `{"kind":"github","url":"https://github.com/example/alpha.git"}`); r.status != 200 {
		t.Fatalf("repository: %d %s", r.status, r.body)
	}
	for project, body := range map[string]string{"alpha": `{"scope_owners":["alice","Architect-Bot"]}`, "beta": `{"scope_owners":[]}`} {
		if r := g.admin(t, "PUT", "/v1/projects/"+project+"/review-gates", body); r.status != 200 {
			t.Fatalf("set %s: %d %s", project, r.status, r.body)
		}
	}
	want := map[string]string{
		"alpha": `{"status":"set","accounts":["alice","Architect-Bot"]}`,
		"beta":  `{"status":"set","accounts":[]}`,
		"gamma": `{"status":"not_set","accounts":null}`,
	}
	if got := lists(); !reflect.DeepEqual(got, want) {
		t.Fatalf("team.read: %v", got)
	}
	for name, bearer := range map[string]string{"team.read": g.teamRegRig.read, "team.register": g.register, "redeem": g.redeem, "board.read": g.board} {
		if r := g.call(t, g.tls, "PUT", gatesPath, bearer, v1, `{"scope_owners":["mallory"]}`, true); r.status < 400 || r.status >= 500 {
			t.Errorf("the peer credential for %s: %d %s", name, r.status, r.body)
		}
	}
	if got := lists(); !reflect.DeepEqual(got, want) {
		t.Fatalf("after the refused writes: %v", got)
	}
	gamma, err := g.s.reg.OpenExisting("gamma")
	if err != nil {
		t.Fatal(err)
	}
	if err := gamma.SetMeta("review_scope_owners", `{"accounts":["@alice"]}`); err != nil {
		t.Fatal(err)
	}
	if r := g.readAll(t, g.teamRegRig.read); r.status == 200 || strings.Contains(string(r.body), "scope_owners") {
		t.Fatalf("a damaged list was answered: %d %s", r.status, r.body)
	}
	g.assertNoSecretLeak(t)
}

// A stored value that names a field twice is damaged, for the list and for
// the record, at the gates route and at team.read: Go's decoder would keep
// the last of the two. Each second value is one that a set could store. A
// set or a clear still replaces it.
func TestStoredReviewGatesNamedTwice(t *testing.T) {
	g := newBoardRig(t)
	for _, project := range []string{"alpha", "beta"} {
		if r := g.admin(t, "PUT", "/v1/projects/"+project+"/repository", `{"kind":"github","url":"https://github.com/example/`+project+`.git"}`); r.status != 200 {
			t.Fatalf("repository: %d %s", r.status, r.body)
		}
	}
	db, err := g.s.reg.OpenExisting("alpha")
	if err != nil {
		t.Fatal(err)
	}
	const good = `{"external_review":"required","external_reviewer":"review-bot","scope_owners":["alice"]}`
	read := func(when string, want int, words string) {
		t.Helper()
		if r := g.call(t, g.tls, "GET", gatesPath, g.env, nil, "", true); r.status != want || !strings.Contains(string(r.body), words) || want != 200 && strings.Contains(string(r.body), `"status"`) {
			t.Errorf("%s, the gates route: %d %s", when, r.status, r.body)
		}
		r := g.readAll(t, g.teamRegRig.read)
		if (r.status == 200) != (want == 200) || want != 200 && (r.code() != "identity_unavailable" || strings.Contains(string(r.body), "scope_owners")) {
			t.Errorf("%s, team.read: %d %s", when, r.status, r.body)
		}
	}
	const list, record = `{"accounts":["alice"],"set_by":"admin"`, `{"external_review":"required","external_reviewer":"review-bot","set_by":"admin"`
	for _, c := range []struct{ name, key, value, words string }{
		{"the list, same name", scopeOwnersMetaKey, list + `,"accounts":[]}`, "stored scope owners are malformed: an object names a field twice"},
		{"the list, other case", scopeOwnersMetaKey, list + `,"Accounts":[]}`, "stored scope owners are malformed: an object names a field twice"},
		{"the list, escape", scopeOwnersMetaKey, list + `,"\u0061ccounts":["mallory"]}`, "stored scope owners are malformed: an object names a field twice"},
		{"the list, long s", scopeOwnersMetaKey, list + `,"accountſ":[]}`, "stored scope owners are malformed: an object names a field twice"},
		{"the record, same name", reviewGatesMetaKey, record + `,"external_review":"none","external_reviewer":""}`, "stored review gates are malformed: an object names a field twice"},
		{"the record, other case", reviewGatesMetaKey, record + `,"External_Review":"none","External_Reviewer":""}`, "stored review gates are malformed: an object names a field twice"},
		{"the record, escape", reviewGatesMetaKey, record + `,"\u0065xternal_reviewer":"mallory"}`, "stored review gates are malformed: an object names a field twice"},
		{"the record, long s", reviewGatesMetaKey, record + `,"ſet_by":"mallory"}`, "stored review gates are malformed: an object names a field twice"},
	} {
		if r := g.admin(t, "PUT", gatesPath, good); r.status != 200 {
			t.Fatalf("%s: set: %d %s", c.name, r.status, r.body)
		}
		read(c.name+", before", 200, `"alice"`)
		if err := db.SetMeta(c.key, c.value); err != nil {
			t.Fatal(err)
		}
		read(c.name, 500, c.words)
	}
	// The record is damaged now. A clear replaces it, and a set the list.
	if r := g.admin(t, "PUT", gatesPath, `{"clear":true}`); r.status != 200 {
		t.Fatalf("clear a damaged record: %d %s", r.status, r.body)
	}
	if err := db.SetMeta(scopeOwnersMetaKey, list+`,"Accounts":[]}`); err != nil {
		t.Fatal(err)
	}
	r := g.admin(t, "PUT", gatesPath, `{"scope_owners":["bob"]}`)
	if r.status != 200 || !strings.Contains(string(r.body), `"previous":{"accounts":[]`) {
		t.Fatalf("set over a damaged list: %d %s", r.status, r.body)
	}
	read("after the repair", 200, `"bob"`)
	// An empty stored value is not set.
	for _, key := range []string{scopeOwnersMetaKey, reviewGatesMetaKey} {
		if err := db.SetMeta(key, ""); err != nil {
			t.Fatal(err)
		}
	}
	read("empty values", 200, `"status":"not_set"`)
}
