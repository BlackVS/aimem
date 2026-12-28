package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"aimem/internal/store"
)

type messageFixture struct {
	*taskFixture
	base, peer        string
	sender, recipient store.TeamSessionHandle
}

func newMessageFixture(t *testing.T) *messageFixture {
	t.Helper()
	f := newTaskFixture(t)
	acc, err := f.s.openAccess(false)
	if err != nil {
		t.Fatal(err)
	}
	if err = acc.SetGrant("admin", f.alphaInstance, "user", f.bobUser, true); err != nil {
		t.Fatal(err)
	}
	_, peer, err := acc.Issue("admin", f.bobUser, "peer", f.alphaInstance, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	w := taskReq(t, f.h, "POST", "/v1/projects/alpha/teams", f.admin, "setup", fmt.Sprintf(`{"name":"Workers","enrollment":[{"user_id":%q,"coordinator":true},{"user_id":%q}]}`, f.aliceUser, f.bobUser))
	if w.Code != 201 {
		t.Fatal(w.Code, w.Body)
	}
	var team store.Team
	if err := json.Unmarshal(w.Body.Bytes(), &team); err != nil {
		t.Fatal(err)
	}
	m := &messageFixture{taskFixture: f, base: "/v1/projects/alpha/teams/" + team.ID, peer: peer}
	join := func(token, role, key string) store.TeamSessionHandle {
		w := taskReq(t, f.h, "POST", m.base+"/join", token, key, fmt.Sprintf(`{"role":%q,"profile":{"label":"agent","platform":"fixture","platform_version":"1"}}`, role))
		if w.Code != 201 {
			t.Fatal(w.Code, w.Body)
		}
		var out struct {
			Session teamMemberView `json:"session"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return store.TeamSessionHandle{SessionID: out.Session.ID, Generation: out.Session.Generation}
	}
	m.sender = join(f.alice, "coordinator", "join-a")
	m.recipient = join(peer, "worker", "join-b")
	return m
}

func (f *messageFixture) send(t *testing.T, key string) store.TeamMessage {
	t.Helper()
	body := fmt.Sprintf(`{"session_id":%q,"generation":1,"recipient":{"kind":"member","id":%q},"kind":"question","payload":{"text":"Which test should run?"}}`, f.sender.SessionID, f.recipient.SessionID)
	w := taskReq(t, f.h, "POST", f.base+"/messages", f.alice, key, body)
	if w.Code != 201 {
		t.Fatal(w.Code, w.Body)
	}
	var out struct {
		Message store.TeamMessage `json:"message"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out.Message
}

func (f *messageFixture) inbox() string {
	return fmt.Sprintf("%s/inbox?session_id=%s&generation=1", f.base, f.recipient.SessionID)
}

func messagePage(t *testing.T, w *httptest.ResponseRecorder) store.TeamMessagePage {
	t.Helper()
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}
	var out struct {
		Version int `json:"protocol_version"`
		store.TeamMessagePage
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || out.Version != 1 {
		t.Fatal(err, w.Body)
	}
	return out.TeamMessagePage
}

func TestMessageHTTPExchange(t *testing.T) {
	f := newMessageFixture(t)
	m := f.send(t, "send-one")
	if retry := f.send(t, "send-one"); retry.ID != m.ID || retry.Sequence != m.Sequence {
		t.Fatal("send duplicated")
	}
	if m.SenderID != f.sender.SessionID || m.SenderGeneration != 1 {
		t.Fatal("sender not derived from session")
	}
	ack := fmt.Sprintf(`{"session_id":%q,"generation":1,"message_ids":[%q]}`, f.recipient.SessionID, m.ID)
	if w := taskReq(t, f.h, "POST", f.base+"/ack", f.peer, "ack", ack); w.Code != 409 {
		t.Fatal("unseen ack", w.Code)
	}
	// History is team-visible even when routed directly; reading history is not delivery.
	page := messagePage(t, taskReq(t, f.h, "GET", strings.Replace(f.inbox(), "/inbox?", "/messages?", 1), f.peer, "", ""))
	if len(page.Messages) != 1 {
		t.Fatal(page)
	}
	if w := taskReq(t, f.h, "POST", f.base+"/ack", f.peer, "ack", ack); w.Code != 409 {
		t.Fatal("history implied delivery", w.Code)
	}
	for range 2 {
		page = messagePage(t, taskReq(t, f.h, "GET", f.inbox(), f.peer, "", ""))
		if len(page.Messages) != 1 || page.Messages[0].ID != m.ID {
			t.Fatal("lost-response retry", page)
		}
	}
	f.send(t, "send-two")
	page = messagePage(t, taskReq(t, f.h, "GET", f.inbox()+"&limit=1", f.peer, "", ""))
	if !page.HasMore || page.Next != m.Sequence {
		t.Fatal("pagination", page)
	}
	next := messagePage(t, taskReq(t, f.h, "GET", f.inbox()+fmt.Sprintf("&after=%d", page.Next), f.peer, "", ""))
	if len(next.Messages) != 1 || next.Messages[0].ID == m.ID {
		t.Fatal(next)
	}
	reply := fmt.Sprintf(`{"session_id":%q,"generation":1,"recipient":{"kind":"member","id":%q},"kind":"answer","reply_to":%q,"payload":{"text":"Run the focused suite."}}`, f.recipient.SessionID, f.sender.SessionID, m.ID)
	if w := taskReq(t, f.h, "POST", f.base+"/messages", f.peer, "answer", reply); w.Code != 201 {
		t.Fatal(w.Code, w.Body)
	}
	for range 2 {
		if w := taskReq(t, f.h, "POST", f.base+"/ack", f.peer, "ack", ack); w.Code != 200 {
			t.Fatal(w.Code, w.Body)
		}
	}
	page = messagePage(t, taskReq(t, f.h, "GET", f.inbox(), f.peer, "", ""))
	if len(page.Messages) != 1 || page.Messages[0].ID == m.ID {
		t.Fatal("ack cleared wrong messages", page)
	}
	for _, token := range []string{f.admin, f.env, f.writer, f.bob, f.alice} {
		if w := taskReq(t, f.h, "GET", f.inbox(), token, "", ""); w.Code != 403 {
			t.Fatal("wrong credential", w.Code)
		}
	}
	if w := taskReq(t, f.s.Handler(), "GET", f.inbox(), "", "", ""); w.Code != 403 {
		t.Fatal("operator session", w.Code)
	}
	for _, suffix := range []string{"&wait_seconds=26", "&wait_seconds=-1", "&limit=0", "&after=-1", "&generation=1", "&actor=x", "&after=no"} {
		if w := taskReq(t, f.h, "GET", f.inbox()+suffix, f.peer, "", ""); w.Code != 400 {
			t.Fatal(suffix, w.Code)
		}
	}
	for _, body := range []string{`null`, reply + ` {}`, strings.Replace(reply, `"kind":"answer"`, `"sender_id":"forged","kind":"answer"`, 1), strings.Replace(reply, `"text":"Run the focused suite."`, `"text":"x","extra":true`, 1)} {
		if w := taskReq(t, f.h, "POST", f.base+"/messages", f.peer, "invalid", body); w.Code != 400 {
			t.Fatal(w.Code, w.Body)
		}
	}
	// Session generation changes invalidate new reads, not accepted send receipts.
	handle := fmt.Sprintf(`{"session_id":%q,"generation":1}`, f.recipient.SessionID)
	if w := taskReq(t, f.h, "POST", f.base+"/resume", f.peer, "resume", handle); w.Code != 200 {
		t.Fatal(w.Body)
	}
	if w := taskReq(t, f.h, "GET", f.inbox(), f.peer, "", ""); w.Code != 409 {
		t.Fatal(w.Code)
	}
}

func TestMessageHTTPQuotaAndRetry(t *testing.T) {
	t.Setenv("AIMEM_TEAM_MAX_MESSAGES", "1")
	f := newMessageFixture(t)
	m := f.send(t, "one")
	if f.send(t, "one").ID != m.ID {
		t.Fatal("receipt failed at quota")
	}
	body := fmt.Sprintf(`{"session_id":%q,"generation":1,"recipient":{"kind":"team"},"kind":"note","payload":{"text":"next"}}`, f.sender.SessionID)
	if w := taskReq(t, f.h, "POST", f.base+"/messages", f.alice, "two", body); w.Code != 409 {
		t.Fatal(w.Code, w.Body)
	}
	if w := taskReq(t, f.h, "POST", f.base+"/messages", f.alice, "one", body); w.Code != 409 {
		t.Fatal("changed retry", w.Code)
	}
}

// waitingCtx is a request's context that tells the test when the inbox
// handler itself asks for Done, which it does only to wait (database/sql
// asks too, on its own account), and holds it there until the test has made
// its event. So the event always comes during the wait and before the next
// poll, however slow the machine.
type waitingCtx struct {
	context.Context
	once    sync.Once
	waiting chan struct{} // closed when the handler waits
	made    chan struct{} // closed by the test once its event is made
}

func (c *waitingCtx) Done() <-chan struct{} {
	pc, _, _, _ := runtime.Caller(1)
	if strings.HasSuffix(runtime.FuncForPC(pc).Name(), ".(*Server).teamMessages") {
		c.once.Do(func() { close(c.waiting) })
		<-c.made
	}
	return c.Context.Done()
}

func TestMessageHTTPWait(t *testing.T) {
	for _, mode := range []string{"delivery", "timeout", "grant", "token", "enrollment", "generation", "disabled", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			f := newMessageFixture(t)
			parent, cancel := context.WithCancel(context.Background())
			defer cancel()
			var (
				ctx       *waitingCtx
				w         *httptest.ResponseRecorder
				done      chan struct{}
				start     time.Time
				eventMade = func() {}
			)
			defer func() { eventMade() }()
			ask := func(wait time.Duration) {
				ctx = &waitingCtx{Context: parent, waiting: make(chan struct{}), made: make(chan struct{})}
				eventMade = sync.OnceFunc(func() { close(ctx.made) })
				req := httptest.NewRequest("GET", fmt.Sprintf("%s&wait_seconds=%d", f.inbox(), int(wait.Seconds())), nil).WithContext(ctx)
				req.Header.Set("Authorization", "Bearer "+f.peer)
				rec, ended := httptest.NewRecorder(), make(chan struct{})
				w, done = rec, ended
				start = time.Now()
				go func() { f.h.ServeHTTP(rec, req); close(ended) }()
			}
			if mode == "timeout" {
				ask(2 * time.Second)
				eventMade() // none: the wait runs to its end
				<-done
				// A slow machine only adds to the time.
				if len(messagePage(t, w).Messages) != 0 || time.Since(start) < 2*time.Second {
					t.Fatal("timeout contract")
				}
				return
			}
			const longest = 25 * time.Second // the route's own limit; the event ends the wait
			for waits := false; !waits; {
				ask(longest)
				select {
				case <-ctx.waiting:
					waits = true
				case <-done:
					// Only a request whose whole time passed before it could
					// wait may end here, on a very slow machine: ask again.
					if w.Code != 200 || time.Since(start) < longest {
						t.Fatal("the request ended without waiting", w.Code, w.Body)
					}
				}
			}
			acc, err := f.s.openAccess(false)
			if err != nil {
				t.Fatal(err)
			}
			switch mode {
			case "delivery":
				f.send(t, "wake")
			case "grant":
				if err := acc.SetGrant("admin", f.alphaInstance, "user", f.bobUser, false); err != nil {
					t.Fatal(err)
				}
			case "token":
				id, err := acc.Authenticate(f.peer)
				if err != nil {
					t.Fatal(err)
				}
				if err = acc.Revoke("admin", id.TokenID); err != nil {
					t.Fatal(err)
				}
			case "enrollment":
				body := fmt.Sprintf(`{"name":"Workers","expected_revision":1,"enrollment":[{"user_id":%q,"coordinator":true}]}`, f.aliceUser)
				if out := taskReq(t, f.h, "PUT", f.base, f.admin, "revoke", body); out.Code != 200 {
					t.Fatal(out.Body)
				}
			case "generation":
				body := fmt.Sprintf(`{"session_id":%q,"generation":1}`, f.recipient.SessionID)
				if out := taskReq(t, f.h, "POST", f.base+"/resume", f.peer, "resume", body); out.Code != 200 {
					t.Fatal(out.Body)
				}
			case "disabled":
				db, err := f.reg.OpenExisting("alpha")
				if err != nil {
					t.Fatal(err)
				}
				if err = db.SetMeta(store.TasksMetaKey, "off"); err != nil {
					t.Fatal(err)
				}
			case "cancel":
				cancel()
			}
			eventMade()
			<-done // a wait that never finishes ends at the package's limit
			switch mode {
			case "delivery":
				if len(messagePage(t, w).Messages) != 1 {
					t.Fatal("delivery missing")
				}
			case "cancel":
				// A wait that ignored it would answer an empty page at its end.
				if w.Body.Len() != 0 {
					t.Fatal("cancellation ignored", w.Code, w.Body)
				}
			case "generation":
				if w.Code != 409 {
					t.Fatal(w.Code, w.Body)
				}
			case "grant", "token":
				// The caller can no longer read the project: the unknown
				// project's answer (task 01a1dd8c-4919).
				if w.Code != http.StatusNotFound {
					t.Fatal(w.Code, w.Body)
				}
			default:
				if w.Code != http.StatusForbidden {
					t.Fatal(w.Code, w.Body)
				}
			}
		})
	}
}
