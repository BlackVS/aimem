package server

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"aimem/internal/msgstore"
)

const (
	rateRange   = "a rate is a whole number from 1 to 10000, or the word default for the start value"
	boundsList  = "the bounds are: sender minute, sender hour, conversation minute, conversation hour, pair minute, pair hour"
	localBounds = boundsList + ", critical hour"
)

// badRates are bodies that set no rate, each with a mark no refusal repeats.
var badRates = []string{`{}`, `{"limit":null}`, `{"limit":0}`, `{"limit":-77}`, `{"limit":10001}`, `{"limit":77.5}`, `{"limit":7.7e1}`,
	`{"limit":"77"}`, `{"limit":"Default"}`, `{"limit":[77]}`, `{"limit":99999999999999999977}`, `{"limit":""}`}

// TestLocalRates: a rate is set by a person alone, from the next send on,
// and the setting and each refused send are in the record.
func TestLocalRates(t *testing.T) {
	s, db := wakeWorld(t)
	conn, other := net.Pipe()
	defer conn.Close()
	defer other.Close()
	agent := fakeProcs{peer: 10, procs: with(person(), 9, func(p *proc) { p.names = []string{"claude"} })}
	for name, c := range map[string]struct {
		src  procReader
		conn net.Conn
	}{"an agent's session": {agent, conn}, "a caller the service cannot read": {osProcs{}, nil}} {
		for _, body := range []string{`{"limit":3}`, "not json 77"} {
			old := callerProcs
			callerProcs = c.src
			r := httptest.NewRequest("PUT", "/v1/bounds/pair/hour", strings.NewReader(body))
			if c.conn != nil {
				r = r.WithContext(withConn(context.Background(), c.conn))
			}
			w := httptest.NewRecorder()
			s.LocalHandler().ServeHTTP(w, r)
			callerProcs = old
			if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "setting a rate bound is the operator's command") || !strings.Contains(w.Body.String(), "`aimem conversations bound KIND WINDOW N`") || strings.Contains(w.Body.String(), "77") {
				t.Fatalf("%s: %d %s", name, w.Code, w.Body)
			}
		}
	}
	for _, body := range badRates {
		w := asPerson(s, "PUT", "/v1/bounds/pair/hour", body)
		if w.Code != 400 || strings.Contains(w.Body.String(), "77") || !strings.Contains(w.Body.String(), rateRange) {
			t.Fatalf("%s: %d %s", body, w.Code, w.Body)
		}
	}
	for _, body := range []string{"", "not json 77", `{"limit":3,"x77":1}`, `{"limit":3}{"limit":4}`} {
		if w := asPerson(s, "PUT", "/v1/bounds/pair/hour", body); w.Code != 400 {
			t.Fatalf("%s: %d %s", body, w.Code, w.Body)
		}
	}
	for _, path := range []string{"/v1/bounds/chain/depth", "/v1/bounds/Pair/hour", "/v1/bounds/pair/day77"} {
		if w := asPerson(s, "PUT", path, `{"limit":3}`); w.Code != 400 || !strings.Contains(w.Body.String(), localBounds) || strings.Contains(w.Body.String(), "77") {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body)
		}
	}
	if w := local(s, "GET", "/v1/bounds/record", ""); w.Code != 200 || w.Body.String() != "{\"entries\":[],\"next_cursor\":0}\n" {
		t.Fatalf("a refused setting is in the record: %d %s", w.Code, w.Body)
	}

	w := asPerson(s, "PUT", "/v1/bounds/pair/minute", `{"limit":1}`)
	var ch msgstore.RateChange
	if json.Unmarshal(w.Body.Bytes(), &ch); w.Code != 200 || ch.Name != "pair per minute" || ch.Limit != 1 || ch.Was != 4 || ch.Start != 4 || ch.SetBy != localOwner() {
		t.Fatalf("set: %d %s", w.Code, w.Body)
	}
	if w := local(s, "GET", "/v1/bounds", ""); !strings.Contains(w.Body.String(), `"name":"pair per minute","kind":"pair","limit":1,"per":"minute","start":4,"set_at":`) {
		t.Fatalf("bounds: %s", w.Body)
	}
	send := func(key string) *httptest.ResponseRecorder {
		return local(s, "POST", "/v1/messages", `{"name":"a","session":"s-a","to":["b"],"subject":"the subject","text":"the text","idempotency_key":"`+key+`"}`)
	}
	if w := send("k1"); w.Code != 200 {
		t.Fatalf("first: %d %s", w.Code, w.Body)
	}
	if w := send("k2"); w.Code != http.StatusTooManyRequests || !strings.Contains(w.Body.String(), `"code":"bound"`) || !strings.Contains(w.Body.String(), "(1 messages per minute to local:b)") {
		t.Fatalf("second: %d %s", w.Code, w.Body)
	}
	if h, err := db.Held(); err != nil || len(h) != 0 {
		t.Fatalf("held: %+v, %v", h, err)
	}
	var rec struct {
		Entries []msgstore.BoundEntry
		Next    int64 `json:"next_cursor"`
	}
	w = local(s, "GET", "/v1/bounds/record?limit=1", "")
	if json.Unmarshal(w.Body.Bytes(), &rec); w.Code != 200 || len(rec.Entries) != 1 || rec.Entries[0].Kind != "refused" || rec.Entries[0].By != "local:a" || rec.Next != rec.Entries[0].ID || strings.Contains(w.Body.String(), "the subject") || strings.Contains(w.Body.String(), "the text") {
		t.Fatalf("record: %d %s", w.Code, w.Body)
	}
	w = local(s, "GET", "/v1/bounds/record?limit=1&before="+jsonNumber(rec.Next), "")
	if rec.Entries = nil; json.Unmarshal(w.Body.Bytes(), &rec) != nil || len(rec.Entries) != 1 || rec.Entries[0].Kind != "rate" || rec.Next != 0 {
		t.Fatalf("the older page: %d %s", w.Code, w.Body)
	}
	for _, q := range []string{"limit=0", "limit=x77", "before=-77", "before=077", "cursor=77"} {
		if w := local(s, "GET", "/v1/bounds/record?"+q, ""); w.Code != 400 {
			t.Fatalf("%s: %d %s", q, w.Code, w.Body)
		}
	}
	if w := asPerson(s, "PUT", "/v1/bounds/pair/minute", `{"limit":"default"}`); w.Code != 200 || !strings.Contains(w.Body.String(), `"limit":4`) || strings.Contains(w.Body.String(), "set_by") {
		t.Fatalf("default: %d %s", w.Code, w.Body)
	}
	if w := send("k2"); w.Code != 200 {
		t.Fatalf("after the default: %d %s", w.Code, w.Body)
	}
}

// TestAnOlderHubsHoldIsAConflict: a hub up to 0.29.0 refuses a send to a
// conversation it holds, and the local service passes that on as before.
func TestAnOlderHubsHoldIsAConflict(t *testing.T) {
	s, _ := wakeWorld(t)
	w := httptest.NewRecorder()
	s.nameError(w, &msgstore.Refusal{Kind: "on_hold", Reason: "the hub's words"})
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"code":"on_hold"`) || !strings.Contains(w.Body.String(), "the hub's words") {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

func jsonNumber(n int64) string { b, _ := json.Marshal(n); return string(b) }

// TestHubRates: the hub's administrator alone reads and sets the hub's
// rates and reads the record; a setting before the first hub name creates
// the store.
func TestHubRates(t *testing.T) {
	g := newHubRig(t)
	routes := [][3]string{{"GET", "/v1/hub/bounds", ""}, {"PUT", "/v1/hub/bounds/pair/minute", `{"limit":1}`}, {"GET", "/v1/hub/bounds/record", ""}}
	for _, rt := range routes {
		if r := g.do(t, rt[0], rt[1], g.alice, rt[2]); r.status != 403 || r.code() != "admin_only" {
			t.Fatalf("%s %s by a hub user: %d %s", rt[0], rt[1], r.status, r.body)
		}
	}
	for _, body := range badRates {
		if r := g.do(t, "PUT", "/v1/hub/bounds/pair/hour", g.env, body); r.status != 400 || errorText(r.body) != rateRange {
			t.Fatalf("%s: %d %s", body, r.status, r.body)
		}
	}
	if r := g.do(t, "PUT", "/v1/hub/bounds/pair/day", g.env, `{"limit":1}`); r.status != 400 || errorText(r.body) != boundsList {
		t.Fatalf("an unknown bound: %d %s", r.status, r.body)
	}
	if _, err := os.Lstat(msgstore.HubPath(g.s.reg.Root())); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a refused setting created hub.db: %v", err)
	}
	var ch msgstore.RateChange
	json.Unmarshal(g.mustDo(t, "PUT", "/v1/hub/bounds/pair/minute", g.env, `{"limit":1}`, 200), &ch)
	if ch.Limit != 1 || ch.Was != 4 || !strings.HasPrefix(ch.SetBy, "admin ") {
		t.Fatalf("set: %+v", ch)
	}
	var b []msgstore.Bound
	json.Unmarshal(g.mustDo(t, "GET", "/v1/hub/bounds", g.env, "", 200), &b)
	if len(b) != 6 || b[4].Limit != 1 || b[4].SetBy != ch.SetBy || b[5].Limit != 40 || b[5].SetBy != "" {
		t.Fatalf("bounds: %+v", b)
	}
	var rec struct{ Entries []msgstore.BoundEntry }
	json.Unmarshal(g.mustDo(t, "GET", "/v1/hub/bounds/record", g.env, "", 200), &rec)
	if len(rec.Entries) != 1 || rec.Entries[0].Kind != "rate" || rec.Entries[0].By != ch.SetBy {
		t.Fatalf("record: %+v", rec)
	}
	// The local service's rates are its own store's.
	if w := local(g.s, "GET", "/v1/bounds", ""); w.Code != 200 || strings.Contains(w.Body.String(), "set_at") {
		t.Fatalf("the local rates after the hub's change: %d %s", w.Code, w.Body)
	}
}
