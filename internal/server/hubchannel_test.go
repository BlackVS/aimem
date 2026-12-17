package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"aimem/internal/msgstore"
)

// fakeHubChannel records what the routes hand the hub channel.
type fakeHubChannel struct {
	point            []string
	send             []msgstore.SendRequest
	find             []msgstore.FindRequest
	checkout, sessID string
	deadline         time.Time
	pid              int64
}

func (f *fakeHubChannel) Point(checkout, session string, pid int64, point string, deadline time.Time) string {
	f.point = append(f.point, point)
	f.checkout, f.sessID, f.pid, f.deadline = checkout, session, pid, deadline
	return "the line"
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

var hubChannelPaths = []string{"/v1/hub-channel/points/start", "/v1/hub-channel/messages", "/v1/hub-channel/messages/find"}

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
	for _, bad := range []struct{ path, body string }{
		{"/v1/hub-channel/points/other", `{"checkout":"/c","session":"s"}`},
		{"/v1/hub-channel/points/start", `{"checkout":"/c","session":"s","key_file":"/k"}`},
		{"/v1/hub-channel/points/start", `{"checkout":"/c","session":"s","deadline":"soon"}`},
		{"/v1/hub-channel/messages", `{"checkout":"/c","session":"s","from":"w9","subject":"x","text":"y","idempotency_key":"k"}`},
		{"/v1/hub-channel/messages", `{"checkout":"/c","session":"s","key_file":"/k","subject":"x","text":"y","idempotency_key":"k"}`},
		{"/v1/hub-channel/messages/find", `{"checkout":"/c","session":"s","hub":"other"}`},
	} {
		if w := req(t, local, http.MethodPost, bad.path, bad.body); w.Code != http.StatusBadRequest {
			t.Errorf("%s %s: %d %s", bad.path, bad.body, w.Code, w.Body)
		}
	}
	w = req(t, local, http.MethodPost, "/v1/hub-channel/messages", `{"checkout":"/c","session":"s","to":["hub:w2"],"subject":"x","text":"y","idempotency_key":"k"}`)
	if w.Code != 200 || len(f.send) != 1 || f.send[0].Subject != "x" || f.send[0].To[0] != "hub:w2" {
		t.Fatalf("a send: %d %s %+v", w.Code, w.Body, f.send)
	}
	w = req(t, local, http.MethodPost, "/v1/hub-channel/messages/find", `{"checkout":"/c","session":"s","status":"unread"}`)
	if w.Code != 200 || len(f.find) != 1 || f.find[0].Status != "unread" {
		t.Fatalf("a find: %d %s %+v", w.Code, w.Body, f.find)
	}
}
