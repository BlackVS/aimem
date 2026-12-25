package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"aimem/internal/msgstore"
	"aimem/internal/procid"
)

// fakeHubChannel records what the routes hand the hub channel.
type fakeHubChannel struct {
	point            []string
	send             []msgstore.SendRequest
	find             []msgstore.FindRequest
	checkout, sessID string
	deadline         time.Time
	pid              int64
	ask              msgstore.HubPointAsk
	holderOf         procid.Process
	wait             func(ctx context.Context, ask msgstore.HubWaitAsk) msgstore.HubWaitAnswer
	during           func() // runs inside a point
	pointAnswer      *msgstore.HubPointAnswer
}

func (f *fakeHubChannel) Point(ask msgstore.HubPointAsk) msgstore.HubPointAnswer {
	f.point = append(f.point, ask.Point)
	f.checkout, f.sessID, f.pid, f.deadline, f.ask = ask.Checkout, ask.Session, ask.PID, ask.Deadline, ask
	if f.during != nil {
		f.during()
	}
	if f.pointAnswer != nil {
		return *f.pointAnswer
	}
	return msgstore.HubPointAnswer{Text: "the text", Refuse: true, Line: "the line"}
}

func (f *fakeHubChannel) Send(checkout, session string, req msgstore.SendRequest) (msgstore.Message, error) {
	f.send = append(f.send, req)
	f.checkout, f.sessID = checkout, session
	return msgstore.Message{Address: "hub:c1#1"}, nil
}

func (f *fakeHubChannel) Find(checkout, session string, req msgstore.FindRequest) (msgstore.Thread, error) {
	f.find = append(f.find, req)
	return msgstore.Thread{Search: true}, nil
}

func (f *fakeHubChannel) Directory(checkout, session string) ([]msgstore.DirEntry, error) {
	f.checkout, f.sessID = checkout, session
	return []msgstore.DirEntry{{Address: "hub:w2", Role: "r", Enabled: true}}, nil
}

func (f *fakeHubChannel) HolderIn(checkout string, p procid.Process) (string, error) {
	f.checkout, f.holderOf = checkout, p
	return "s-now", nil
}

// BoundName: every checkout but /local is bound to hub:w1.
func (f *fakeHubChannel) BoundName(checkout string) (string, string, error) {
	if checkout == "/local" {
		return "", "", &msgstore.Refusal{Kind: "unbound", Reason: "bound to no hub name"}
	}
	return fakeBase, "w1", nil
}

func (f *fakeHubChannel) Wait(ctx context.Context, ask msgstore.HubWaitAsk) msgstore.HubWaitAnswer {
	return f.wait(ctx, ask)
}

const fakeBase = "https://hub.test"

var hubChannelPaths = []string{"/v1/hub-channel/points/start", "/v1/hub-channel/messages", "/v1/hub-channel/messages/find", "/v1/hub-channel/directory", "/v1/hub-channel/holder", "/v1/hub-channel/wait", "/v1/hub-channel/wake/on", "/v1/hub-channel/wake/off"}

// TestHubChannelRoutesAreLocal: the hub channel's routes are served on the
// socket's handler only; the TCP listener and the route table (and so the
// OpenAPI document and its gates) do not know them.
func TestHubChannelRoutesAreLocal(t *testing.T) {
	s, _ := testServer(t)
	s.WithHubChannel(&fakeHubChannel{})
	tcp := s.TCPHandler("tcp-token", nil)
	for _, p := range hubChannelPaths {
		r := httptest.NewRequest(http.MethodPost, p, strings.NewReader(`{}`))
		r.Header.Set("Authorization", "Bearer tcp-token")
		w := httptest.NewRecorder()
		tcp.ServeHTTP(w, r)
		if w.Code != http.StatusNotFound {
			t.Errorf("%s over TCP: %d %s", p, w.Code, w.Body)
		}
	}
	for _, rt := range s.Routes() {
		if strings.HasPrefix(rt.Pattern, hubChannelPrefix) {
			t.Errorf("the route table holds %s", rt.Pattern)
		}
	}
}

func TestHubChannelRoutes(t *testing.T) {
	s, _ := testServer(t)
	local := s.LocalHandler()
	if w := req(t, local, http.MethodPost, "/v1/hub-channel/points/start", `{"checkout":"/c","session":"s"}`); w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "no hub channel") {
		t.Fatalf("without a hub channel: %d %s", w.Code, w.Body)
	}
	f := &fakeHubChannel{}
	s.WithHubChannel(f)
	local = s.LocalHandler()
	w := req(t, local, http.MethodPost, "/v1/hub-channel/points/start", `{"checkout":"/c","session":"s","pid":7,"deadline":"2026-12-17T10:00:00Z"}`)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"line":"the line"`) || f.checkout != "/c" || f.sessID != "s" || f.pid != 7 || f.deadline.IsZero() {
		t.Fatalf("a point: %d %s %+v", w.Code, w.Body, f)
	}
	// H3b's fields: the turn and the size of the text before the hub's,
	// and the answer's text and refusal of a stop.
	w = req(t, local, http.MethodPost, "/v1/hub-channel/points/prompt", `{"checkout":"/c","session":"s","turn":"context","before_runes":5,"before_bytes":7}`)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"text":"the text","refuse":true`) || f.ask.Turn != "context" || f.ask.BeforeRunes != 5 || f.ask.BeforeBytes != 7 || f.ask.Point != "prompt" {
		t.Fatalf("a point with H3b's fields: %d %s %+v", w.Code, w.Body, f.ask)
	}
	for _, bad := range []struct{ path, body string }{
		{"/v1/hub-channel/points/other", `{"checkout":"/c","session":"s"}`},
		{"/v1/hub-channel/points/start", `{"checkout":"/c","session":"s","key_file":"/k"}`},
		{"/v1/hub-channel/points/start", `{"checkout":"/c","session":"s","deadline":"soon"}`},
		{"/v1/hub-channel/points/prompt", `{"checkout":"/c","session":"s","turn":"later"}`},
		{"/v1/hub-channel/points/prompt", `{"checkout":"/c","session":"s","before_runes":-1}`},
		{"/v1/hub-channel/points/prompt", `{"checkout":"/c","session":"s","before_bytes":"7"}`},
		{"/v1/hub-channel/points/prompt", `{"checkout":"/c","session":"s","limit":100}`},
		{"/v1/hub-channel/messages", `{"checkout":"/c","session":"s","from":"w9","subject":"x","text":"y","idempotency_key":"k"}`},
		{"/v1/hub-channel/messages", `{"checkout":"/c","session":"s","key_file":"/k","subject":"x","text":"y","idempotency_key":"k"}`},
		{"/v1/hub-channel/messages/find", `{"checkout":"/c","session":"s","hub":"other"}`},
		{"/v1/hub-channel/holder", `{"checkout":"/c","pid":"7","start":"t1"}`},
		{"/v1/hub-channel/holder", `{"checkout":"/c","pid":7,"start":"t1","exe":"claude"}`},
	} {
		if w := req(t, local, http.MethodPost, bad.path, bad.body); w.Code != http.StatusBadRequest {
			t.Errorf("%s %s: %d %s", bad.path, bad.body, w.Code, w.Body)
		}
	}
	w = req(t, local, http.MethodPost, "/v1/hub-channel/messages", `{"checkout":"/c","session":"s","to":["hub:w2"],"subject":"x","text":"y","idempotency_key":"k"}`)
	if w.Code != 200 || len(f.send) != 1 || f.send[0].Subject != "x" || f.send[0].To[0] != "hub:w2" {
		t.Fatalf("a send: %d %s %+v", w.Code, w.Body, f.send)
	}
	w = req(t, local, http.MethodPost, "/v1/hub-channel/holder", `{"checkout":"/h","pid":7,"start":"t1"}`)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"session":"s-now"`) || f.checkout != "/h" || f.holderOf != (procid.Process{PID: 7, Start: "t1"}) {
		t.Fatalf("the holder: %d %s %+v", w.Code, w.Body, f.holderOf)
	}
	w = req(t, local, http.MethodPost, "/v1/hub-channel/messages/find", `{"checkout":"/c","session":"s","status":"unread"}`)
	if w.Code != 200 || len(f.find) != 1 || f.find[0].Status != "unread" {
		t.Fatalf("a find: %d %s %+v", w.Code, w.Body, f.find)
	}
}

// TestHubPointClaimOnly: the field goes to the channel at a start, is false
// where it is absent, and is refused at every other point and in any other
// form.
func TestHubPointClaimOnly(t *testing.T) {
	for _, c := range []struct {
		point, field string
		code         int
		want         bool
	}{
		{"start", ``, 200, false},
		{"start", `,"claim_only":false`, 200, false},
		{"start", `,"claim_only":true`, 200, true},
		{"prompt", `,"claim_only":false`, 200, false},
		{"prompt", `,"claim_only":true`, 400, false},
		{"stop", `,"claim_only":true`, 400, false},
		{"end", `,"claim_only":true`, 400, false},
		{"start", `,"claim_only":"true"`, 400, false},
		{"start", `,"claim_only":1`, 400, false},
	} {
		s, _ := wakeWorld(t)
		f := &fakeHubChannel{pointAnswer: &msgstore.HubPointAnswer{}}
		s.WithHubChannel(f)
		r := local(s, "POST", "/v1/hub-channel/points/"+c.point, `{"checkout":"/c","session":"s"`+c.field+`}`)
		if r.Code != c.code || f.ask.ClaimOnly != c.want || (len(f.point) == 1) != (c.code == 200) {
			t.Errorf("%s%s: %d %s, %+v", c.point, c.field, r.Code, r.Body, f.ask)
		}
	}
}
