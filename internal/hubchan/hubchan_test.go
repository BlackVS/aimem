package hubchan

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"aimem/internal/adapter"
	"aimem/internal/msgstore"
	"aimem/internal/privatefile"
	"aimem/internal/procid"
)

const (
	testToken = "aimem_user_tokenforthehubchanneltests0000000000"
	testKey   = msgstore.KeyPrefix + "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	handleA   = msgstore.HandlePrefix + "BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB"
	handleB   = msgstore.HandlePrefix + "CCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCC"
	sessA     = "session-a"
	sessB     = "session-b"
)

// reply is one answer of the fake hub.
type reply struct {
	status int
	body   string
	// hang holds the answer until the request's context ends.
	hang bool
	// drop closes the connection after the request arrived, without an
	// answer: no answer, without waiting on any clock.
	drop bool
}

// fakeHub answers each hub route with what a test sets, and records the
// requests it got.
type fakeHub struct {
	mu      sync.Mutex
	replies map[string][]reply // by "METHOD path", consumed in order; the last repeats
	got     []got
	// arrived, when set, runs as each request arrives, before its answer.
	arrived func(route string)
}

type got struct {
	route string
	auth  string
	body  map[string]any
}

func (h *fakeHub) set(route string, r ...reply) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.replies[route] = r
}

func (h *fakeHub) requests(route string) []got {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []got
	for _, g := range h.got {
		if g.route == route {
			out = append(out, g)
		}
	}
	return out
}

// all is every request the hub got.
func (h *fakeHub) all() []got {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]got(nil), h.got...)
}

func (h *fakeHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	route := r.Method + " " + r.URL.Path
	raw, _ := io.ReadAll(r.Body)
	var body map[string]any
	json.Unmarshal(raw, &body)
	h.mu.Lock()
	h.got = append(h.got, got{route: route, auth: r.Header.Get("Authorization"), body: body})
	rs := h.replies[route]
	var rep reply
	switch {
	case len(rs) == 0:
		rep = reply{status: 404, body: "404 page not found\n"}
	case len(rs) == 1:
		rep = rs[0]
	default:
		rep, h.replies[route] = rs[0], rs[1:]
	}
	arrived := h.arrived
	h.mu.Unlock()
	if arrived != nil {
		arrived(route)
	}
	if rep.drop {
		conn, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			conn.Close()
		}
		return
	}
	if rep.hang {
		// The body is read above, so the server sees the client go.
		<-r.Context().Done()
		return
	}
	if strings.HasPrefix(rep.body, "{") {
		w.Header().Set("Content-Type", "application/json")
	}
	w.WriteHeader(rep.status)
	io.WriteString(w, rep.body)
}

const (
	routeGet     = "GET /v1/hub/names/w1"
	routeClaim   = "POST /v1/hub/names/w1/claim"
	routeRelease = "POST /v1/hub/names/w1/release"
	routeSend    = "POST /v1/hub/messages"
	routeFind    = "POST /v1/hub/messages/find"
	routeDir     = "POST /v1/hub/messages/directory"
	routeFetch   = "POST /v1/hub/messages/deliver"
)

// delivered is a fetch's answer with text; empty is one with nothing.
func delivered(text string, refuse bool) reply {
	b, _ := json.Marshal(msgstore.Delivery{Text: text, Refuse: refuse})
	return reply{status: 200, body: string(b)}
}

var empty = reply{status: 200, body: `{}`}

func claimed(handle string) reply {
	return reply{status: 200, body: `{"name":"w1","address":"hub:w1","handle":"` + handle + `"}`}
}

func refused(status int, code, text string) reply {
	b, _ := json.Marshal(map[string]string{"error": text, "code": code})
	return reply{status: status, body: string(b)}
}

func holder(h string) reply {
	return reply{status: 200, body: `{"name":"w1","address":"hub:w1","holder":"` + h + `"}`}
}

// world is one state root with a checkout bound to hub:w1 on the fake hub.
type world struct {
	t        *testing.T
	root     string
	checkout string
	hub      *fakeHub
	ch       *Channel
	claim    string
	// procs is what check says of a recorded process, by its pid.
	procs map[int64]procid.State
}

func newWorld(t *testing.T, keyFile string) *world {
	t.Helper()
	// A fetch finds nothing unless a test sets its answer.
	h := &fakeHub{replies: map[string][]reply{routeFetch: {empty}}}
	srv := httptest.NewTLSServer(h)
	t.Cleanup(srv.Close)
	root := t.TempDir()
	checkout := t.TempDir()
	base := msgstore.HubBase(srv.URL)
	if keyFile == "" {
		dir, err := msgstore.HubDir(root, "h", base)
		if err != nil {
			t.Fatal(err)
		}
		keyFile = filepath.Join(dir, "w1.key")
	}
	writePrivate(t, keyFile, msgstore.HubKeyHeader("w1", base)+"\n"+testKey+"\n")
	if _, _, err := msgstore.SaveHubBinding(root, checkout, msgstore.HubBinding{Hub: "h", Base: base, Name: "w1", KeyFile: keyFile, Client: "claude-code"}); err != nil {
		t.Fatal(err)
	}
	w := &world{t: t, root: root, checkout: checkout, hub: h, procs: map[int64]procid.State{}}
	w.ch = New(root, nil)
	w.ch.hubs = func(string) (map[string]*adapter.HubConfig, string, error) {
		return map[string]*adapter.HubConfig{"h": {URL: srv.URL, TaskToken: testToken}}, "h", nil
	}
	w.ch.client = func(*adapter.HubConfig) (*http.Client, error) { return srv.Client(), nil }
	w.ch.lookup = func(pid int64) (procid.Process, procid.State) {
		return procid.Process{PID: pid, Start: "start", Exe: "claude"}, procid.Alive
	}
	w.ch.check = func(p procid.Process) procid.State {
		if st, ok := w.procs[p.PID]; ok {
			return st
		}
		return procid.Unknown
	}
	var err error
	if w.claim, err = claimPath(root, "h", base, "w1"); err != nil {
		t.Fatal(err)
	}
	return w
}

func writePrivate(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	os.Remove(path)
	f, err := privatefile.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString(content)
	f.Close()
}

// point asks at a point with a deadline far enough for a hub that answers,
// and gives the claim's line.
func (w *world) point(session string, pid int64, point string) string {
	w.t.Helper()
	return w.ask(msgstore.HubPointAsk{Session: session, PID: pid, Point: point}).Line
}

// ask asks at a point with the fields given; the checkout and a deadline a
// minute away are set here unless given.
func (w *world) ask(a msgstore.HubPointAsk) msgstore.HubPointAnswer {
	w.t.Helper()
	a.Checkout = w.checkout
	if a.Deadline.IsZero() {
		a.Deadline = time.Now().Add(time.Minute)
	}
	out := w.ch.Point(context.Background(), a)
	noSecret(w.t, "a point's line", out.Line)
	noSecret(w.t, "a point's text", out.Text)
	return out
}

// pointPast asks at a point whose hook deadline has already passed: a hub
// that has not answered counts as none, without waiting on any clock.
func (w *world) pointPast(session string, point string) string {
	w.t.Helper()
	return w.ch.Point(context.Background(), msgstore.HubPointAsk{Checkout: w.checkout, Session: session, PID: 7, Point: point, Deadline: time.Now().Add(-time.Second)}).Line
}

func (w *world) file() *claimFile {
	w.t.Helper()
	f, err := readClaim(w.claim)
	if err != nil {
		w.t.Fatalf("the claim file: %v", err)
	}
	return f
}

func (w *world) setFile(f *claimFile) {
	w.t.Helper()
	if err := writeClaim(w.claim, f); err != nil {
		w.t.Fatal(err)
	}
}

// noSecret fails when text carries the token, the key or a handle, or the
// prefix of any.
func noSecret(t *testing.T, what, text string) {
	t.Helper()
	for _, s := range []string{testToken, testKey, handleA, handleB, msgstore.KeyPrefix, msgstore.HandlePrefix, "aimem_user_"} {
		if strings.Contains(strings.ToLower(text), strings.ToLower(s)) {
			t.Fatalf("%s carries a secret or its prefix (%q): %q", what, s, text)
		}
	}
}

func TestStartClaimsWithoutTakeOver(t *testing.T) {
	w := newWorld(t, "")
	w.hub.set(routeClaim, claimed(handleA))
	if line := w.point(sessA, 41, PointStart); line != "" {
		t.Fatalf("a claim that succeeded gives a line: %q", line)
	}
	f := w.file()
	if f.State != stateHeld || f.Handle != handleA || f.Session != sessA || f.Process.PID != 41 {
		t.Fatalf("the claim file after a claim: %+v", f)
	}
	reqs := w.hub.requests(routeClaim)
	if len(reqs) != 1 || reqs[0].body["take_over"] != false || reqs[0].body["session"] != sessA || reqs[0].body["key"] != testKey {
		t.Fatalf("the claim sent: %+v", reqs)
	}
	if reqs[0].auth != "Bearer "+testToken {
		t.Fatal("the claim was not sent with the owner's token")
	}
	if len(w.hub.requests(routeGet)) != 0 {
		t.Fatal("a start with no earlier session read the holder")
	}
	if err := privatefile.Check(w.claim); err != nil {
		t.Fatalf("the claim file is not private: %v", err)
	}
	raw, _ := os.ReadFile(w.claim)
	if !strings.Contains(string(raw), `"fetch"`) {
		t.Fatalf("the claim file has no fetch fields for H3b: %s", raw)
	}
}

// The earlier session's process is alive, gone or unknown, and the hub's
// holder is that session, another or none (C1 with the worker's
// correction, R3).
func TestStartAfterAnEarlierSession(t *testing.T) {
	cases := []struct {
		label      string
		state      procid.State
		ending     bool
		get        reply // the hub's answer to the holder read
		wantClaim  bool
		wantTake   bool
		claimReply reply
		wantState  string // "": the earlier session's file stays as it was
		wantLine   string
	}{
		// X1: beside a live (or unknown) session only the holder decides.
		{"alive, the hub's holder is it", procid.Alive, false, holder(sessA), false, false, reply{}, "", "held by another session"},
		{"unknown, the hub's holder is it", procid.Unknown, false, holder(sessA), false, false, reply{}, "", "aimem names hub key w1"},
		{"alive, the holder read gets no answer", procid.Alive, false, down, false, false, reply{}, "", ""},
		{"alive, the holder read is refused", procid.Alive, false, refused(401, "", ""), false, false, reply{}, "", "hub user token"},
		{"alive, the hub names no holder", procid.Alive, false, holder(""), true, false, claimed(handleB), stateHeld, ""},
		{"alive, the hub names this session", procid.Alive, false, holder(sessB), true, false, claimed(handleB), stateHeld, ""},
		{"alive, no holder, the claim gets no answer", procid.Alive, false, holder(""), true, false, down, stateWanted, ""},
		{"gone, holder is it", procid.Gone, false, holder(sessA), true, true, claimed(handleB), stateHeld, ""},
		{"gone, holder is another", procid.Gone, false, holder("session-x"), true, false, refused(409, "held", "held"), stateLost, "held by another session"},
		{"gone, no holder", procid.Gone, false, holder(""), true, false, claimed(handleB), stateHeld, ""},
		{"ending with its process alive, holder is it", procid.Alive, true, holder(sessA), true, true, claimed(handleB), stateHeld, ""},
	}
	for _, tc := range cases {
		t.Run(tc.label, func(t *testing.T) {
			w := newWorld(t, "")
			w.procs[41] = tc.state
			st := stateHeld
			if tc.ending {
				st = stateEnding
			}
			w.setFile(&claimFile{Session: sessA, Process: claimProcess{PID: 41, Start: "s", Exe: "claude"}, Handle: handleA, State: st})
			w.hub.set(routeGet, tc.get)
			w.hub.set(routeClaim, tc.claimReply)
			line := w.point(sessB, 42, PointStart)
			if len(w.hub.requests(routeGet)) == 0 {
				t.Fatal("the holder was not read")
			}
			reqs := w.hub.requests(routeClaim)
			if !tc.wantClaim {
				if len(reqs) != 0 {
					t.Fatalf("a claim went out: %+v", reqs)
				}
			} else if len(reqs) != 1 || reqs[0].body["take_over"] != tc.wantTake {
				t.Fatalf("claims sent: %+v; want one with take_over %v", reqs, tc.wantTake)
			}
			f := w.file()
			if tc.wantState == "" {
				if f.Session != sessA || f.State != st || f.Handle != handleA {
					t.Fatalf("the earlier session's claim file changed: %+v", f)
				}
			} else if f.State != tc.wantState || f.Session != sessB {
				t.Fatalf("the claim file: %+v", f)
			}
			if tc.wantLine == "" && line != "" || !strings.Contains(line, tc.wantLine) {
				t.Fatalf("the line: %q, want one with %q", line, tc.wantLine)
			}
		})
	}
}

// C3: a start's claim with no answer leaves it wanted, and the next point
// completes it; a lost claim is claimed again only by a start.
func TestWantedAndLost(t *testing.T) {
	w := newWorld(t, "")
	w.hub.set(routeClaim, reply{hang: true})
	if line := w.pointPast(sessA, PointStart); line != "" {
		t.Fatalf("a claim without an answer gives a line: %q", line)
	}
	if f := w.file(); f.State != stateWanted {
		t.Fatalf("after no answer: %+v", f)
	}
	w.hub.set(routeClaim, claimed(handleA))
	w.point(sessA, 0, PointPrompt)
	if f := w.file(); f.State != stateHeld || f.Handle != handleA {
		t.Fatalf("the prompt did not complete the wanted claim: %+v", f)
	}
	// Held: a later point asks the hub nothing.
	n := len(w.hub.requests(routeClaim))
	w.point(sessA, 0, PointStop)
	if len(w.hub.requests(routeClaim)) != n {
		t.Fatal("a stop of a held claim claimed again")
	}
	// Lost: a prompt does not claim, a start does.
	w.setFile(&claimFile{Session: sessA, State: stateLost, Lost: "held"})
	w.point(sessA, 0, PointPrompt)
	if len(w.hub.requests(routeClaim)) != n {
		t.Fatal("a prompt claimed a lost name")
	}
	w.point(sessA, 0, PointStart)
	if len(w.hub.requests(routeClaim)) != n+1 {
		t.Fatal("a start did not claim a lost name again")
	}
	// Another session's point asks nothing.
	w.setFile(&claimFile{Session: sessA, State: stateWanted})
	w.point(sessB, 0, PointPrompt)
	if len(w.hub.requests(routeClaim)) != n+1 {
		t.Fatal("another session's prompt claimed")
	}
}

// R2: the take-over a start was allowed is decided again, with the holder
// read again, at the retry.
func TestTakeOverDecidedAtEachClaim(t *testing.T) {
	w := newWorld(t, "")
	w.procs[41] = procid.Gone
	w.setFile(&claimFile{Session: sessA, Process: claimProcess{PID: 41, Start: "s"}, Handle: handleA, State: stateHeld})
	w.hub.set(routeGet, reply{hang: true})
	w.pointPast(sessB, PointStart)
	if f := w.file(); f.State != stateWanted || !slices.Equal(f.TakeOverFrom, []string{sessA}) {
		t.Fatalf("after a start whose holder read got no answer: %+v", f)
	}
	if len(w.hub.requests(routeClaim)) != 0 {
		t.Fatal("a claim went out without the holder read")
	}
	// Meanwhile a session elsewhere claimed the name.
	w.hub.set(routeGet, holder("session-elsewhere"))
	w.hub.set(routeClaim, refused(409, "held", "held"))
	line := w.point(sessB, 0, PointPrompt)
	reqs := w.hub.requests(routeClaim)
	if len(reqs) != 1 || reqs[0].body["take_over"] != false {
		t.Fatalf("the retry took the name from the session elsewhere: %+v", reqs)
	}
	if f := w.file(); f.State != stateLost || !strings.Contains(line, "held by another session") {
		t.Fatalf("after the retry: %+v, line %q", f, line)
	}
}

// R4 and the rows of hub answer × start.
func TestStartAnswers(t *testing.T) {
	cases := []struct {
		label     string
		reply     reply
		wantState string
		wantLine  string
	}{
		{"5xx with a body", refused(500, "internal", "boom"), stateWanted, ""},
		{"5xx without one", reply{status: 502, body: "bad gateway"}, stateWanted, ""},
		{"disabled", refused(403, "disabled", "the hub name w1 is disabled"), stateLost, "is disabled on the hub"},
		{"key", refused(403, "key", "the key does not match"), stateLost, "aimem names hub key w1"},
		{"not registered", refused(404, "not_found", "no hub name w1 is registered for you"), stateLost, "not registered on the hub"},
		{"token refused", refused(403, "credential_refused", "this credential is not accepted"), stateLost, "aimem hub task-token"},
		{"401", reply{status: 401}, stateLost, "aimem hub task-token"},
		{"tls_required", reply{status: 403, body: `{"code":"tls_required","message":"This route requires TLS terminated by the hub."}`}, stateLost, "https URL"},
		{"another code", refused(400, "strange_code", "a text the session must not see"), stateLost, "(strange_code)"},
		{"older hub", reply{status: 404, body: "404 page not found\n"}, stateLost, "no hub channel"},
		{"older hub's gate", refused(403, "", "ordinary token is not authorized for this endpoint"), stateLost, "no hub channel"},
		{"a success without a handle", reply{status: 200, body: `{"name":"w1"}`}, stateWanted, ""},
	}
	for _, tc := range cases {
		t.Run(tc.label, func(t *testing.T) {
			w := newWorld(t, "")
			w.hub.set(routeClaim, tc.reply)
			line := w.point(sessA, 0, PointStart)
			if f := w.file(); f.State != tc.wantState {
				t.Fatalf("state %q, want %q", f.State, tc.wantState)
			}
			if tc.wantLine == "" && line != "" || !strings.Contains(line, tc.wantLine) {
				t.Fatalf("line %q, want one with %q", line, tc.wantLine)
			}
			if strings.Contains(line, "must not see") {
				t.Fatalf("the hub's text reached the line: %q", line)
			}
			// Each line once per session.
			if tc.wantLine != "" {
				if again := w.point(sessA, 0, PointStart); again != "" {
					t.Fatalf("the line was given twice: %q", again)
				}
			}
		})
	}
}

// An older hub: the session's later points do not call it again.
func TestOlderHubIsNotAskedAgain(t *testing.T) {
	w := newWorld(t, "")
	w.point(sessA, 0, PointStart)
	n := len(w.hub.got)
	w.setFile(func() *claimFile { f := w.file(); f.State = stateWanted; return f }())
	w.point(sessA, 0, PointPrompt)
	if len(w.hub.got) != n {
		t.Fatal("a prompt called a hub without the channel")
	}
}

// C5 and R3: the end writes ending before its release, removes the file
// after an answer, and keeps it when none came.
func TestEnd(t *testing.T) {
	w := newWorld(t, "")
	w.setFile(&claimFile{Session: sessA, Handle: handleA, State: stateHeld})
	w.hub.set(routeRelease, reply{hang: true})
	w.pointPast(sessA, PointEnd)
	if f := w.file(); f.State != stateEnding {
		t.Fatalf("an end whose release got no answer: %+v", f)
	}
	w.hub.set(routeRelease, reply{status: 200, body: `{"name":"w1"}`})
	w.point(sessA, 0, PointEnd)
	if _, err := os.Stat(w.claim); !os.IsNotExist(err) {
		t.Fatal("the claim file stayed after the release was answered")
	}
	// another session's end releases nothing
	w.setFile(&claimFile{Session: sessA, Handle: handleA, State: stateHeld})
	n := len(w.hub.requests(routeRelease))
	w.point(sessB, 0, PointEnd)
	if len(w.hub.requests(routeRelease)) != n {
		t.Fatal("another session's end sent a release")
	}
	// a lost claim's end only removes the file
	w.setFile(&claimFile{Session: sessA, State: stateLost, Lost: "held"})
	w.point(sessA, 0, PointEnd)
	if len(w.hub.requests(routeRelease)) != n {
		t.Fatal("a lost claim's end sent a release")
	}
	if _, err := os.Stat(w.claim); !os.IsNotExist(err) {
		t.Fatal("a lost claim's end kept the file")
	}
}

// A file that cannot be read is replaced, and the start says so once.
func TestUnreadableClaimFile(t *testing.T) {
	w := newWorld(t, "")
	writePrivate(t, w.claim, "{not json")
	os.WriteFile(w.claim+".123.tmp", []byte("x"), 0o600)
	w.hub.set(routeClaim, claimed(handleA))
	line := w.point(sessA, 0, PointStart)
	if !strings.Contains(line, "could not be read") {
		t.Fatalf("line %q", line)
	}
	if f := w.file(); f.State != stateHeld {
		t.Fatalf("%+v", f)
	}
	if _, err := os.Stat(w.claim + ".123.tmp"); !os.IsNotExist(err) {
		t.Fatal("a temp file was left")
	}
}

// C7: a point that cannot take the name's lock within its bound gives
// nothing and changes nothing.
func TestBusyName(t *testing.T) {
	w := newWorld(t, "")
	w.setFile(&claimFile{Session: sessA, State: stateWanted})
	unlock, _ := w.ch.lock(t.Context(), "h\nw1")
	defer unlock()
	if line := w.pointPast(sessA, PointPrompt); line != "" {
		t.Fatalf("line %q", line)
	}
	if len(w.hub.got) != 0 {
		t.Fatal("a point called the hub without the lock")
	}
	if f := w.file(); f.State != stateWanted {
		t.Fatalf("a busy point changed the file: %+v", f)
	}
}

// A binding with its own key file.
func TestOwnKeyFile(t *testing.T) {
	own := filepath.Join(t.TempDir(), "elsewhere", "w1.key")
	w := newWorld(t, own)
	w.hub.set(routeClaim, claimed(handleA))
	w.point(sessA, 0, PointStart)
	if f := w.file(); f.State != stateHeld {
		t.Fatalf("a claim with the binding's own key file: %+v", f)
	}
	// A key file of another name is refused before anything is sent.
	b, _ := msgstore.FindHubBinding(w.root, w.checkout)
	writePrivate(t, own, msgstore.HubKeyHeader("w2", b.Base)+"\n"+testKey+"\n")
	n := len(w.hub.requests(routeClaim))
	line := w.point(sessA, 0, PointStart) // a resume: the same session claims again
	if len(w.hub.requests(routeClaim)) != n || !strings.Contains(line, "key file") {
		t.Fatalf("a key file of another name: line %q", line)
	}
}

func TestTools(t *testing.T) {
	send := msgstore.SendRequest{To: []string{"hub:w2"}, Subject: "s", Text: "t", IdempotencyKey: "k"}
	t.Run("no claim", func(t *testing.T) {
		w := newWorld(t, "")
		_, err := w.ch.Send(w.checkout, sessA, send)
		if err == nil || !strings.Contains(err.Error(), "holds no claim of hub:w1") {
			t.Fatalf("%v", err)
		}
	})
	t.Run("wanted, lost: the reason each time", func(t *testing.T) {
		w := newWorld(t, "")
		w.setFile(&claimFile{Session: sessA, State: stateWanted})
		if _, err := w.ch.Find(w.checkout, sessA, msgstore.FindRequest{}); err == nil || !strings.Contains(err.Error(), "next prompt claims it again") {
			t.Fatalf("%v", err)
		}
		w.setFile(&claimFile{Session: sessA, State: stateLost, Lost: "disabled", Said: []string{"disabled"}})
		for range 2 {
			if _, err := w.ch.Find(w.checkout, sessA, msgstore.FindRequest{}); err == nil || !strings.Contains(err.Error(), "is disabled on the hub") {
				t.Fatalf("%v", err)
			}
		}
	})
	t.Run("held: the service adds name, session and handle", func(t *testing.T) {
		w := newWorld(t, "")
		w.setFile(&claimFile{Session: sessA, Handle: handleA, State: stateHeld})
		w.hub.set(routeSend, reply{status: 200, body: `{"address":"hub:c1#1","conversation":"hub:c1","seq":1,"from":"w1","subject":"s","at":"t"}`})
		m, err := w.ch.Send(w.checkout, sessA, send)
		if err != nil || m.Address != "hub:c1#1" {
			t.Fatalf("%+v %v", m, err)
		}
		r := w.hub.requests(routeSend)[0]
		if r.body["name"] != "w1" || r.body["session"] != sessA || r.body["handle"] != handleA || r.body["subject"] != "s" {
			t.Fatalf("%+v", r.body)
		}
	})
	t.Run("not_holder ends the claim", func(t *testing.T) {
		w := newWorld(t, "")
		w.setFile(&claimFile{Session: sessA, Handle: handleA, State: stateHeld})
		w.hub.set(routeFind, refused(403, "not_holder", "this session does not hold"))
		if _, err := w.ch.Find(w.checkout, sessA, msgstore.FindRequest{}); err == nil || !strings.Contains(err.Error(), "no longer holds hub:w1") {
			t.Fatalf("%v", err)
		}
		if f := w.file(); f.State != stateLost || f.Handle != "" {
			t.Fatalf("%+v", f)
		}
	})
	t.Run("no answer", func(t *testing.T) {
		w := newWorld(t, "")
		w.setFile(&claimFile{Session: sessA, Handle: handleA, State: stateHeld})
		w.hub.set(routeSend, reply{status: 503, body: "busy"})
		if _, err := w.ch.Send(w.checkout, sessA, send); err == nil || !strings.Contains(err.Error(), "same idempotency_key stores it once") {
			t.Fatalf("%v", err)
		}
	})
	t.Run("a message's refusal is passed on; one with a secret is not", func(t *testing.T) {
		w := newWorld(t, "")
		w.setFile(&claimFile{Session: sessA, Handle: handleA, State: stateHeld})
		w.hub.set(routeFind, refused(404, "not_found", "no conversation hub:c9"))
		if _, err := w.ch.Find(w.checkout, sessA, msgstore.FindRequest{Conversation: "hub:c9", Seq: 1}); err == nil || !strings.Contains(err.Error(), "no conversation hub:c9") {
			t.Fatalf("%v", err)
		}
		w.hub.set(routeFind, refused(400, "invalid", "a text with "+handleA))
		_, err := w.ch.Find(w.checkout, sessA, msgstore.FindRequest{})
		if err == nil {
			t.Fatal("no refusal")
		}
		noSecret(t, "a refusal", err.Error())
	})
	t.Run("directory: the hub's names, with name, session and handle added", func(t *testing.T) {
		w := newWorld(t, "")
		w.setFile(&claimFile{Session: sessA, Handle: handleA, State: stateHeld})
		w.hub.set(routeDir, reply{status: 200, body: `{"names":[{"address":"hub:w2","role":"r","enabled":true}]}`})
		d, err := w.ch.Directory(w.checkout, sessA)
		if err != nil || len(d) != 1 || d[0] != (msgstore.DirEntry{Address: "hub:w2", Role: "r", Enabled: true}) {
			t.Fatalf("%+v %v", d, err)
		}
		r := w.hub.requests(routeDir)[0]
		if r.body["name"] != "w1" || r.body["session"] != sessA || r.body["handle"] != handleA || len(r.body) != 3 {
			t.Fatalf("%+v", r.body)
		}
		// A hub of 0.26.0 has no directory route: its gate's 404.
		w.hub.set(routeDir, reply{status: 404, body: "404 page not found\n"})
		if _, err := w.ch.Directory(w.checkout, sessA); err == nil || err.Error() != "the hub's release lists no names: upgrade the hub to a release with the directory" {
			t.Fatalf("an older hub: %v", err)
		}
	})
	t.Run("unbound", func(t *testing.T) {
		w := newWorld(t, "")
		if _, err := w.ch.Send(t.TempDir(), sessA, send); err != ErrUnbound {
			t.Fatalf("%v", err)
		}
	})
}

// C6: a point's hub calls end at PointBound, or at the hook's deadline
// when that comes first.
func TestPointBound(t *testing.T) {
	ctx, cancel := boundFor(time.Time{}, PointBound)
	defer cancel()
	if d, ok := ctx.Deadline(); !ok || time.Until(d) > PointBound {
		t.Fatalf("no deadline within the bound: %v", d)
	}
	// A deadline already past is earlier than any bound, however long
	// the run took to get here.
	early := time.Now().Add(-time.Second)
	ctx2, cancel2 := boundFor(early, PointBound)
	defer cancel2()
	if d, _ := ctx2.Deadline(); !d.Equal(early) {
		t.Fatalf("the hook's earlier deadline was not kept: %v", d)
	}
	// A channel's points take PointBound unless a test sets another.
	ch := New(t.TempDir(), nil)
	if b := time.Duration(ch.bound.Load()); b != PointBound {
		t.Fatalf("a new channel's bound: %v", b)
	}
	ch.SetPointBound(time.Minute)
	if b := time.Duration(ch.bound.Load()); b != time.Minute {
		t.Fatalf("the bound set: %v", b)
	}
}

// A hub entry whose trust does not load is told so, not told to use an
// https URL; one that is no https entry is told that.
func TestClientRefusals(t *testing.T) {
	for _, tc := range []struct {
		label string
		entry adapter.HubConfig
		want  string
	}{
		{"missing CA file", adapter.HubConfig{CAFile: filepath.Join(t.TempDir(), "none.pem")}, "CA file or pin"},
		{"insecure entry", adapter.HubConfig{Insecure: true}, "https URL"},
	} {
		t.Run(tc.label, func(t *testing.T) {
			w := newWorld(t, "")
			e := tc.entry
			w.ch.client = func(h *adapter.HubConfig) (*http.Client, error) {
				h2 := *h
				h2.CAFile, h2.Insecure = e.CAFile, e.Insecure
				return h2.StrictClient(ToolBound)
			}
			if line := w.point(sessA, 41, PointStart); !strings.Contains(line, tc.want) {
				t.Fatalf("the line: %q, want one with %q", line, tc.want)
			}
			if len(w.hub.requests(routeClaim)) != 0 {
				t.Fatal("a claim was sent")
			}
		})
	}
}

const sessC = "session-c"

var down = reply{status: 503, body: `{"error":"down"}`}

// outage is session A holding the name, its end without an answer, and
// session B's start without an answer: the state every form of F1 starts
// from. A's client process is pid 41, B's 42; both alive.
func outage(t *testing.T) *world {
	t.Helper()
	w := newWorld(t, "")
	w.procs[41], w.procs[42] = procid.Alive, procid.Alive
	w.hub.set(routeClaim, claimed(handleA))
	w.point(sessA, 41, PointStart)
	w.hub.set(routeRelease, down)
	w.point(sessA, 41, PointEnd)
	w.hub.set(routeGet, down)
	w.hub.set(routeClaim, down)
	w.point(sessB, 42, PointStart)
	if f := w.file(); f.Session != sessB || f.State != stateWanted || !slices.Equal(f.TakeOverFrom, []string{sessA}) {
		t.Fatalf("after the outage: %+v", f)
	}
	return w
}

// back is the hub answering again with A as the holder.
func back(w *world) {
	w.hub.set(routeGet, holder(sessA))
	w.hub.set(routeClaim, claimed(handleB))
	w.hub.set(routeRelease, refused(403, "not_holder", "not the holder"))
}

// tookOver checks that the last claim went out with take_over and that
// session holds the name with an empty list.
func tookOver(t *testing.T, w *world, session string) {
	t.Helper()
	reqs := w.hub.requests(routeClaim)
	if last := reqs[len(reqs)-1]; last.body["take_over"] != true || last.body["session"] != session {
		t.Fatalf("the last claim: %+v", last.body)
	}
	if f := w.file(); f.Session != session || f.State != stateHeld || len(f.TakeOverFrom) != 0 {
		t.Fatalf("the claim file: %+v", f)
	}
}

// F1: an outage across two sessions leaves no name with a dead session.
func TestOutageAcrossSessions(t *testing.T) {
	t.Run("B ended while the hub was down", func(t *testing.T) {
		w := outage(t)
		w.point(sessB, 42, PointEnd)
		back(w)
		if line := w.point(sessC, 43, PointStart); line != "" {
			t.Fatalf("the line: %q", line)
		}
		tookOver(t, w, sessC)
	})
	t.Run("B ended after the hub came back", func(t *testing.T) {
		w := outage(t)
		back(w)
		w.point(sessB, 42, PointEnd)
		if f := w.file(); f == nil || f.State != stateEnding || !slices.Equal(f.TakeOverFrom, []string{sessA}) {
			t.Fatalf("an end with an unsettled list: %+v", f)
		}
		w.point(sessC, 43, PointStart)
		tookOver(t, w, sessC)
	})
	t.Run("B's client gone without an end", func(t *testing.T) {
		w := outage(t)
		w.procs[42] = procid.Gone
		back(w)
		w.point(sessC, 43, PointStart)
		tookOver(t, w, sessC)
	})
	t.Run("B resumed after its end", func(t *testing.T) {
		w := outage(t)
		w.point(sessB, 42, PointEnd)
		back(w)
		w.point(sessB, 42, PointStart)
		tookOver(t, w, sessB)
	})
	t.Run("a refused token across two sessions", func(t *testing.T) {
		w := newWorld(t, "")
		w.procs[41], w.procs[42] = procid.Alive, procid.Alive
		w.hub.set(routeClaim, claimed(handleA))
		w.point(sessA, 41, PointStart)
		w.hub.set(routeRelease, refused(401, "", ""))
		w.point(sessA, 41, PointEnd)
		w.hub.set(routeGet, refused(401, "", ""))
		if line := w.point(sessB, 42, PointStart); !strings.Contains(line, "hub user token") {
			t.Fatalf("the line: %q", line)
		}
		if f := w.file(); f.State != stateLost || !slices.Equal(f.TakeOverFrom, []string{sessA}) {
			t.Fatalf("a refusal dropped the list: %+v", f)
		}
		w.point(sessB, 42, PointEnd)
		// The operator stores a new token.
		back(w)
		w.point(sessC, 43, PointStart)
		tookOver(t, w, sessC)
	})
	t.Run("a holder that is none of them settles the list", func(t *testing.T) {
		w := outage(t)
		w.hub.set(routeGet, holder("session-elsewhere"))
		w.hub.set(routeClaim, refused(409, "held", "held"))
		w.point(sessB, 42, PointPrompt)
		if f := w.file(); f.State != stateLost || len(f.TakeOverFrom) != 0 {
			t.Fatalf("%+v", f)
		}
		w.point(sessB, 42, PointEnd)
		if f, _ := readClaim(w.claim); f != nil {
			t.Fatalf("a settled lost claim's end left %+v", f)
		}
	})
}

// The list keeps its first entry and the newest after it.
func TestTakeOverListBound(t *testing.T) {
	var list []string
	for i := range 12 {
		list = takeOverList(list, fmt.Sprintf("s%02d", i), "me")
	}
	want := []string{"s00", "s05", "s06", "s07", "s08", "s09", "s10", "s11"}
	if !slices.Equal(list, want) {
		t.Fatalf("%v, want %v", list, want)
	}
	if l := takeOverList([]string{"a", "me"}, "a", "me"); !slices.Equal(l, []string{"a"}) {
		t.Fatalf("%v", l)
	}
}

// F2: a line due at the end of a turn waits for the next prompt, which
// sends nothing; a loss a tool call found is said there too.
func TestLineAfterAStop(t *testing.T) {
	w := newWorld(t, "")
	w.hub.set(routeClaim, down)
	w.point(sessA, 41, PointStart)
	w.hub.set(routeClaim, refused(403, "disabled", "disabled"))
	if line := w.point(sessA, 0, PointStop); line != "" {
		t.Fatalf("a stop gave %q", line)
	}
	n := len(w.hub.requests(routeClaim))
	if line := w.point(sessA, 0, PointPrompt); !strings.Contains(line, "is disabled on the hub") {
		t.Fatalf("the next prompt gave %q", line)
	}
	if line := w.point(sessA, 0, PointPrompt); line != "" {
		t.Fatalf("a second prompt gave %q", line)
	}
	if len(w.hub.requests(routeClaim)) != n {
		t.Fatal("a prompt of a lost claim sent a request")
	}

	w = newWorld(t, "")
	w.setFile(&claimFile{Session: sessA, Handle: handleA, State: stateHeld})
	w.hub.set(routeFind, refused(403, "not_holder", "not the holder"))
	if _, err := w.ch.Find(w.checkout, sessA, msgstore.FindRequest{}); err == nil {
		t.Fatal("a find after the claim ended passed")
	}
	if line := w.point(sessA, 0, PointPrompt); !strings.Contains(line, "no longer holds hub:w1") {
		t.Fatalf("the prompt after a tool's loss gave %q", line)
	}
}

// F4: a refusal that proves nothing about A's claim never makes A
// forgotten. A holds the name; its token stops working; A is compacted (a
// start of the same session) and its claim is refused. Then A ends, goes
// without an end, or still runs; the operator stores a new token; B's
// start takes the name over.
func TestRefusalThatProvesNothing(t *testing.T) {
	for _, refusal := range []struct {
		label string
		r     reply
	}{
		{"401", refused(401, "", "")},
		{"429", refused(429, "rate_limited", "slow down")},
	} {
		for _, after := range []string{"ended", "gone without an end", "alive"} {
			t.Run(refusal.label+", A "+after, func(t *testing.T) {
				w := newWorld(t, "")
				w.procs[41] = procid.Alive
				w.hub.set(routeClaim, claimed(handleA))
				w.point(sessA, 41, PointStart)
				w.hub.set(routeClaim, refusal.r)
				w.hub.set(routeRelease, refusal.r)
				w.point(sessA, 41, PointStart)
				if f := w.file(); f.State != stateLost {
					t.Fatalf("after the refused claim: %+v", f)
				}
				switch after {
				case "ended":
					w.point(sessA, 41, PointEnd)
					if f := w.file(); f == nil || f.State != stateEnding || f.Session != sessA {
						t.Fatalf("an end whose release proved nothing: %+v", f)
					}
				case "gone without an end":
					w.procs[41] = procid.Gone
				}
				back(w)
				w.point(sessB, 42, PointStart)
				tookOver(t, w, sessB)
			})
		}
	}
	t.Run("key_file", func(t *testing.T) {
		w := newWorld(t, "")
		b, err := msgstore.FindHubBinding(w.root, w.checkout)
		if err != nil || b == nil {
			t.Fatal(err)
		}
		good, _ := os.ReadFile(b.KeyFile)
		w.hub.set(routeClaim, claimed(handleA))
		w.point(sessA, 41, PointStart)
		os.Remove(b.KeyFile)
		writePrivate(t, b.KeyFile, "not a key file\n")
		w.point(sessA, 41, PointStart)
		if f := w.file(); f.State != stateLost || f.Lost != "key_file" {
			t.Fatalf("%+v", f)
		}
		w.point(sessA, 41, PointEnd)
		if f := w.file(); f == nil || f.State != stateEnding {
			t.Fatalf("an end without a usable key removed the file: %+v", f)
		}
		os.Remove(b.KeyFile)
		writePrivate(t, b.KeyFile, string(good))
		back(w)
		w.point(sessB, 42, PointStart)
		tookOver(t, w, sessB)
	})
}

// X2: only the answers that prove a session holds nothing end with its
// file gone: a claim's held and disabled, a release granted and
// not_holder. Every other answer keeps it, and a lost claim whose code
// proves nothing is released at its end.
func TestProofsOfNothingHeld(t *testing.T) {
	for _, code := range []string{"held", "disabled"} {
		t.Run("lost with "+code, func(t *testing.T) {
			w := newWorld(t, "")
			w.setFile(&claimFile{Session: sessA, State: stateLost, Lost: code})
			w.point(sessA, 0, PointEnd)
			if len(w.hub.requests(routeRelease)) != 0 {
				t.Fatal("a release was sent after a proof")
			}
			if f, _ := readClaim(w.claim); f != nil {
				t.Fatalf("the file stayed: %+v", f)
			}
		})
	}
	for _, code := range []string{"not_found", "key", "not_holder", "credential_refused", "key_file", "refused"} {
		t.Run("lost with "+code+" is released", func(t *testing.T) {
			w := newWorld(t, "")
			w.setFile(&claimFile{Session: sessA, State: stateLost, Lost: code})
			w.hub.set(routeRelease, down)
			w.point(sessA, 0, PointEnd)
			if len(w.hub.requests(routeRelease)) != 1 {
				t.Fatal("no release was sent")
			}
			if f, _ := readClaim(w.claim); f == nil || f.State != stateEnding {
				t.Fatalf("%+v", f)
			}
		})
	}
	for label, r := range map[string]reply{
		"released": {status: 200, body: `{"name":"w1"}`}, "not_holder": refused(403, "not_holder", "x"),
	} {
		t.Run("release answered "+label, func(t *testing.T) {
			w := newWorld(t, "")
			w.setFile(&claimFile{Session: sessA, Handle: handleA, State: stateHeld})
			w.hub.set(routeRelease, r)
			w.point(sessA, 0, PointEnd)
			if f, _ := readClaim(w.claim); f != nil {
				t.Fatalf("the file stayed: %+v", f)
			}
		})
	}
	for label, r := range map[string]reply{
		"not_found": refused(404, "not_found", "x"), "key": refused(403, "key", "x"),
		"401": refused(401, "", ""), "429": refused(429, "rate_limited", "x"), "503": down,
		"an older hub": {status: 404, body: "404 page not found\n"}, "tls_required": refused(403, "tls_required", "x"),
	} {
		t.Run("release answered "+label, func(t *testing.T) {
			w := newWorld(t, "")
			w.setFile(&claimFile{Session: sessA, Handle: handleA, State: stateHeld})
			w.hub.set(routeRelease, r)
			w.point(sessA, 0, PointEnd)
			if f, _ := readClaim(w.claim); f == nil || f.State != stateEnding {
				t.Fatalf("a release that proved nothing: %+v", f)
			}
		})
	}
	for _, code := range []string{"not_found", "key", "not_holder", "credential_refused", "refused", "tls_required", "hub_trust", "key_file", "token_missing", "hub_entry", "hub_moved", "no_channel"} {
		if proves(callClaim, code) {
			t.Errorf("a claim's %s proves nothing held", code)
		}
	}
	for _, code := range []string{"not_found", "key", "held", "disabled", "credential_refused"} {
		if proves(callRelease, code) {
			t.Errorf("a release's %s proves nothing held", code)
		}
	}
}

// The hub's refusal codes reach no output with a secret's prefix.
func TestSafeCodeRefusesPrefixes(t *testing.T) {
	for _, c := range []string{"aimem_user_x", "AIMEM_USER_X"} {
		if got := safeCode(c); got != "refused" {
			t.Errorf("safeCode(%q) = %q", c, got)
		}
	}
	if got := safeCode("held"); got != "held" {
		t.Errorf("held became %q", got)
	}
}

// X5: a loss is recorded within the tool call's own bound. When that has
// ended, nothing is recorded and the next call gets the same answer from
// the hub; no fresh bound starts.
func TestLossWithinTheCallsBound(t *testing.T) {
	w := newWorld(t, "")
	w.setFile(&claimFile{Session: sessA, Handle: handleA, State: stateHeld})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	b, _ := w.ch.resolve(w.checkout)
	w.ch.lost(ctx, b, sessA, handleA, "not_holder")
	if f := w.file(); f.State != stateHeld {
		t.Fatalf("a loss was recorded after the call's bound ended: %+v", f)
	}
	w.ch.lost(context.Background(), b, sessA, handleA, "not_holder")
	if f := w.file(); f.State != stateLost {
		t.Fatalf("a loss within the bound was not recorded: %+v", f)
	}
}

// HolderIn on a hub name: the session of the claim file, for exactly the
// live process the file records (task 01a29ddf, the hub's rows).
func TestHubHolderIn(t *testing.T) {
	rec := claimProcess{PID: 7, Start: "t1", Exe: "claude"}
	asked := procid.Process{PID: 7, Start: "t1"}
	for name, c := range map[string]struct {
		file  *claimFile
		asked procid.Process
		look  procid.State
		want  string
	}{
		"held":                      {&claimFile{Session: sessA, Handle: handleA, State: stateHeld, Process: rec}, asked, procid.Alive, sessA},
		"wanted":                    {&claimFile{Session: sessA, State: stateWanted, Process: rec}, asked, procid.Alive, sessA},
		"lost":                      {&claimFile{Session: sessA, State: stateLost, Lost: "disabled", Process: rec}, asked, procid.Alive, sessA},
		"ending":                    {&claimFile{Session: sessA, State: stateEnding, Process: rec}, asked, procid.Alive, sessA},
		"another process":           {&claimFile{Session: sessA, State: stateHeld, Process: rec}, procid.Process{PID: 8, Start: "t1"}, procid.Alive, ""},
		"the number reused":         {&claimFile{Session: sessA, State: stateHeld, Process: rec}, procid.Process{PID: 7, Start: "t2"}, procid.Alive, ""},
		"gone":                      {&claimFile{Session: sessA, State: stateHeld, Process: rec}, asked, procid.Gone, ""},
		"the look failed":           {&claimFile{Session: sessA, State: stateHeld, Process: rec}, asked, procid.Unknown, ""},
		"no process on either side": {&claimFile{Session: sessA, State: stateHeld}, procid.Process{}, procid.Alive, ""},
		"no file":                   {nil, asked, procid.Alive, ""},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, "")
			w.procs[7], w.procs[8], w.procs[0] = c.look, c.look, c.look
			if c.file != nil {
				w.setFile(c.file)
			}
			if got, err := w.ch.HolderIn(w.checkout, c.asked); err != nil || got != c.want {
				t.Fatalf("%q %v, want %q", got, err, c.want)
			}
		})
	}
	w := newWorld(t, "")
	if _, err := w.ch.HolderIn(t.TempDir(), asked); err != ErrUnbound {
		t.Fatalf("unbound: %v", err)
	}
	// A name of another client has no such holder.
	w.setFile(&claimFile{Session: sessA, State: stateHeld, Process: rec})
	w.procs[7] = procid.Alive
	b, err := msgstore.FindHubBinding(w.root, w.checkout)
	if err != nil {
		t.Fatal(err)
	}
	b.Client = "opencode"
	if _, _, err := msgstore.SaveHubBinding(w.root, w.checkout, *b); err != nil {
		t.Fatal(err)
	}
	if got, err := w.ch.HolderIn(w.checkout, asked); err != nil || got != "" {
		t.Fatalf("an OpenCode name: %q %v", got, err)
	}
}

// Another session of this machine holds the hub name: a Claude Code
// session is told both ids and the step, and the hub is not called.
func TestHubOtherSessionRefusal(t *testing.T) {
	for _, state := range []string{stateHeld, stateWanted} {
		w := newWorld(t, "")
		w.setFile(&claimFile{Session: sessA, Handle: handleA, State: state})
		_, err := w.ch.Send(w.checkout, sessB, msgstore.SendRequest{To: []string{"hub:w2"}, Subject: "s", Text: "t", IdempotencyKey: "k"})
		want := "this session does not act as hub:w1: this process has session id " + sessB + ", and the claim records session " + sessA + ".\n" + msgstore.ReconnectStep
		if err == nil || err.Error() != want || len(w.hub.all()) != 0 {
			t.Fatalf("%s: %v, %d hub calls", state, err, len(w.hub.all()))
		}
		noSecret(t, "the refusal", err.Error())
		// Without an id that a claim could record, nothing is named.
		for _, own := range []string{"", "a b"} {
			_, err = w.ch.Find(w.checkout, own, msgstore.FindRequest{})
			if err == nil || err.Error() != "the client gave this session no id that aimem accepts, so it holds no hub name" {
				t.Fatalf("%s, own id %q: %v", state, own, err)
			}
		}
	}
}
