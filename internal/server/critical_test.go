package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"aimem/internal/msgstore"
)

// The mark on the wire: only the two booleans and null, and a value of
// another type is refused before anything is stored.
func TestCriticalSpellings(t *testing.T) {
	s, _ := wakeWorld(t)
	send := func(key, mark string) *httptest.ResponseRecorder {
		return local(s, "POST", "/v1/messages", `{"name":"a","session":"s-a","to":["b"],"subject":"s","text":"t","reply_required":true,"idempotency_key":"`+key+`"`+mark+`}`)
	}
	for _, v := range []string{`"true"`, `1`, `0`, `[]`, `{}`} {
		if w := send("bad", `,"critical":`+v); w.Code != 400 {
			t.Fatalf("%s: %d %s", v, w.Code, w.Body)
		}
	}
	for key, c := range map[string]struct {
		mark string
		want bool
	}{"k1": {`,"critical":true`, true}, "k2": {`,"critical":false`, false}, "k3": {`,"critical":null`, false}, "k4": {``, false}} {
		w := send(key, c.mark)
		var m msgstore.Message
		if json.Unmarshal(w.Body.Bytes(), &m); w.Code != 200 || m.Critical != c.want || m.Important != c.want || strings.Contains(w.Body.String(), `"critical"`) != c.want {
			t.Fatalf("%s: %d %s", c.mark, w.Code, w.Body)
		}
	}
}

// The local service refuses a critical message for the hub itself: a hub
// older than the mark would refuse the field without saying what to do.
func TestCriticalThroughTheHub(t *testing.T) {
	s, _ := testServer(t)
	f := &fakeHubChannel{}
	s.WithHubChannel(f)
	const body = `{"checkout":"/c","session":"s","to":["hub:w2"],"subject":"x","text":"y","reply_required":true,"idempotency_key":"k"`
	w := local(s, http.MethodPost, "/v1/hub-channel/messages", body+`,"critical":true}`)
	if w.Code != 400 || len(f.send) != 0 || !strings.Contains(w.Body.String(), "the hub does not take the mark yet, so send it as important") {
		t.Fatalf("%d %s, sent %d", w.Code, w.Body, len(f.send))
	}
	if w := local(s, http.MethodPost, "/v1/hub-channel/messages", body+`,"critical":false}`); w.Code != 200 || len(f.send) != 1 {
		t.Fatalf("%d %s, sent %d", w.Code, w.Body, len(f.send))
	}
}

// The critical rate is the local service's alone, and the one that takes 0.
func TestHubHasNoCriticalRate(t *testing.T) {
	g := newHubRig(t)
	if r := g.do(t, "PUT", "/v1/hub/bounds/critical/hour", g.env, `{"limit":1}`); r.status != 400 || errorText(r.body) != boundsList {
		t.Fatalf("%d %s", r.status, r.body)
	}
	if b := string(g.mustDo(t, "GET", "/v1/hub/bounds", g.env, "", 200)); strings.Contains(b, "critical") {
		t.Fatalf("the hub lists it: %s", b)
	}
	if w := local(g.s, "GET", "/v1/bounds", ""); !strings.Contains(w.Body.String(), `"name":"critical pair per hour","kind":"critical","limit":3,"per":"hour"`) {
		t.Fatalf("the local service does not: %s", w.Body)
	}
	if w := asPerson(g.s, "PUT", "/v1/bounds/critical/hour", `{"limit":0}`); w.Code != 200 || !strings.Contains(w.Body.String(), `"limit":0`) || !strings.Contains(w.Body.String(), `"was":3`) {
		t.Fatalf("0: %d %s", w.Code, w.Body)
	}
	for _, v := range []string{`{"limit":-1}`, `{"limit":00}`, `{"limit":"0"}`, `{"limit":0.0}`, `{}`} {
		if w := asPerson(g.s, "PUT", "/v1/bounds/critical/hour", v); w.Code != 400 {
			t.Fatalf("%s: %d %s", v, w.Code, w.Body)
		}
	}
}
