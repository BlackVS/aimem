package hubchan

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"aimem/internal/msgstore"
	"aimem/internal/procid"
)

const (
	hubText  = msgstore.HubDeliveryOpening + "\naimem delivered them to hub:w1 ...\n\n| a message through the hub"
	stopText = msgstore.HubDeliveryOpening + "\naimem delivered them to hub:w1, at the end of your turn ...\n\n| please answer"
)

// held is a claim file of sessA that holds the name, with the fetch fe.
func (w *world) held(fe fetchState) {
	w.t.Helper()
	w.setFile(&claimFile{Session: sessA, Process: claimProcess{PID: 41, Start: "s", Exe: "claude"}, Handle: handleA, State: stateHeld, Fetch: fe})
}

func pendingOf(session, handle, point string) fetchState {
	return fetchState{Key: "k-old", Point: point, State: fetchPending, Session: session, Handle: handle}
}

// The first request under a key, by what it got (comment 921, the first
// three rows, and the rows with no answer).
func TestFetchFirstRequest(t *testing.T) {
	t.Run("answered and fits: done, then the text", func(t *testing.T) {
		w := newWorld(t, "")
		w.held(fetchState{})
		w.hub.set(routeFetch, delivered(hubText, false))
		a := w.ask(msgstore.HubPointAsk{Session: sessA, Point: PointPrompt, Turn: "context"})
		if a.Text != hubText || a.Refuse || a.Line != "" {
			t.Fatalf("the answer: %+v", a)
		}
		f := w.file()
		reqs := w.hub.requests(routeFetch)
		if f.Fetch.State != fetchDone || len(reqs) != 1 || reqs[0].body["fetch_key"] != f.Fetch.Key || f.Fetch.Point != PointPrompt ||
			reqs[0].body["handle"] != handleA || reqs[0].body["session"] != sessA || reqs[0].body["turn"] != "context" || reqs[0].body["limit"] != nil {
			t.Fatalf("the fetch: %+v / %+v", f.Fetch, reqs)
		}
	})
	t.Run("at a stop the text refuses it", func(t *testing.T) {
		w := newWorld(t, "")
		w.held(fetchState{})
		w.hub.set(routeFetch, delivered(stopText, true))
		a := w.ask(msgstore.HubPointAsk{Session: sessA, Point: PointStop, Turn: "context"})
		if a.Text != stopText || !a.Refuse {
			t.Fatalf("the answer: %+v", a)
		}
		if r := w.hub.requests(routeFetch); r[0].body["turn"] != nil || r[0].body["point"] != PointStop {
			t.Fatalf("a stop's fetch: %+v", r[0].body)
		}
	})
	t.Run("empty: done, nothing", func(t *testing.T) {
		w := newWorld(t, "")
		w.held(fetchState{})
		if a := w.ask(msgstore.HubPointAsk{Session: sessA, Point: PointPrompt}); a.Text != "" || a.Line != "" {
			t.Fatalf("%+v", a)
		}
		if w.file().Fetch.State != fetchDone {
			t.Fatal("an empty answer did not settle the fetch")
		}
	})
	for _, c := range []struct {
		label string
		r     reply
	}{
		{"no answer", reply{drop: true}},
		{"a 5xx", reply{status: 503, body: "down"}},
		{"an unreadable success", reply{status: 200, body: "{not json"}},
		{"larger than asked", delivered(strings.Repeat("x", msgstore.DeliveryLimit+1), false)},
	} {
		t.Run(c.label+": pending, nothing shown", func(t *testing.T) {
			w := newWorld(t, "")
			w.held(fetchState{})
			w.hub.set(routeFetch, c.r)
			ask := msgstore.HubPointAsk{Session: sessA, Point: PointPrompt}
			if a := w.ask(ask); a.Text != "" || a.Line != "" {
				t.Fatalf("%+v", a)
			}
			f := w.file()
			if !f.Fetch.pending() || f.Fetch.Session != sessA || f.Fetch.Handle != handleA || f.Fetch.Key == "" {
				t.Fatalf("the fetch after %s: %+v", c.label, f.Fetch)
			}
			if n := len(w.hub.requests(routeFetch)); n != 1 {
				t.Fatalf("the hub got %d fetches", n)
			}
		})
	}
	t.Run("a refusal settles it: nothing was marked", func(t *testing.T) {
		for _, c := range []struct {
			r         reply
			wantState string
			wantLine  string
		}{
			{refused(401, "", ""), stateHeld, "hub user token stored for this hub is refused"},
			{refused(400, "invalid", "limit is from"), stateHeld, ""},
			{refused(403, "not_holder", "x"), stateLost, "no longer holds hub:w1"},
			{refused(403, "key", "x"), stateLost, "key of hub:w1 is refused"},
			{refused(403, "disabled", "x"), stateLost, "disabled"},
			{reply{status: 404, body: "404 page not found\n"}, stateLost, "no hub channel"},
		} {
			w := newWorld(t, "")
			w.held(fetchState{})
			w.hub.set(routeFetch, c.r)
			a := w.ask(msgstore.HubPointAsk{Session: sessA, Point: PointPrompt})
			f := w.file()
			if a.Text != "" || f.Fetch.pending() || f.State != c.wantState || !strings.Contains(a.Line, c.wantLine) {
				t.Fatalf("%v: %+v / %+v", c.r, a, f)
			}
			// The next point sends a new fetch, unless the claim is lost.
			w.hub.set(routeFetch, empty)
			n := len(w.hub.requests(routeFetch))
			w.ask(msgstore.HubPointAsk{Session: sessA, Point: PointPrompt})
			if sent := len(w.hub.requests(routeFetch)) - n; (c.wantState == stateHeld) != (sent == 1) {
				t.Fatalf("%v: %d fetches at the next point", c.r, sent)
			}
		}
	})
}

// A pending fetch read back from the file is repeated: the same key, its
// own point, turn, session and handle, no limit (comment 921, note 1).
func TestFetchRepeat(t *testing.T) {
	cases := []struct {
		label     string
		r         reply
		point     string // the point it is repeated at
		before    int
		wantText  string
		refuse    bool
		pending   bool
		wantState string
		wantLine  string
	}{
		{"answered and fits", delivered(hubText, false), PointPrompt, 0, hubText, false, false, stateHeld, ""},
		{"a start's fetch repeated at a stop refuses it (S3)", delivered(hubText, false), PointStop, 0, hubText, true, false, stateHeld, ""},
		{"does not fit beside the local text: settled with the line (S2)", delivered(strings.Repeat("y", 5000), false), PointPrompt, 5000, "were fetched and are not shown here", false, false, stateHeld, ""},
		{"does not fit, at a stop: the line refuses it once", delivered(strings.Repeat("y", 9600), false), PointStop, 0, "were fetched and are not shown here", true, false, stateHeld, ""},
		{"not_holder: settled with the line, the claim lost", refused(403, "not_holder", "x"), PointPrompt, 0, "were fetched and are not shown here", false, false, stateLost, "no longer holds"},
		{"not_found: settled with the line", refused(404, "not_found", "no hub name"), PointPrompt, 0, "were fetched and are not shown here", false, false, stateLost, "no longer holds"},
		{"a refused token proves nothing", refused(401, "", ""), PointPrompt, 0, "", false, true, stateHeld, "token stored for this hub is refused"},
		{"tls_required proves nothing", refused(403, "tls_required", "x"), PointPrompt, 0, "", false, true, stateHeld, "https URL"},
		{"429 proves nothing", refused(429, "rate_limited", "x"), PointPrompt, 0, "", false, true, stateHeld, "rate_limited"},
		{"an older hub proves nothing", reply{status: 404, body: "404 page not found\n"}, PointPrompt, 0, "", false, true, stateHeld, "no hub channel"},
		{"a 5xx proves nothing", reply{status: 502, body: "x"}, PointPrompt, 0, "", false, true, stateHeld, ""},
	}
	for _, c := range cases {
		t.Run(c.label, func(t *testing.T) {
			w := newWorld(t, "")
			fe := pendingOf(sessA, handleA, PointStart)
			fe.Turn = "prompt"
			w.held(fe)
			w.hub.set(routeFetch, c.r, empty)
			a := w.ask(msgstore.HubPointAsk{Session: sessA, Point: c.point, BeforeRunes: c.before, BeforeBytes: c.before})
			reqs := w.hub.requests(routeFetch)
			b := reqs[0].body
			if b["fetch_key"] != "k-old" || b["point"] != PointStart || b["turn"] != "prompt" || b["handle"] != handleA || b["session"] != sessA || b["limit"] != nil {
				t.Fatalf("the repeat sent: %+v", b)
			}
			if !strings.Contains(a.Text, c.wantText) || (c.wantText == "") != (a.Text == "") || a.Refuse != c.refuse {
				t.Fatalf("the answer: %+v", a)
			}
			if c.point == PointStop && a.Line != "" {
				t.Fatalf("a line at a stop: %q", a.Line)
			}
			if c.point != PointStop && !strings.Contains(a.Line, c.wantLine) {
				t.Fatalf("the line: %q, want %q", a.Line, c.wantLine)
			}
			f := w.file()
			if f.Fetch.pending() != c.pending || f.State != c.wantState {
				t.Fatalf("after: %+v", f)
			}
			if c.pending && len(reqs) != 1 {
				t.Fatalf("a new fetch went out while one is pending: %d", len(reqs))
			}
			// The repeat's text goes alone; after the line in place of its
			// messages a new fetch goes out.
			if want := map[bool]int{true: 1, false: 2}[c.wantText == hubText]; !c.pending && c.wantState == stateHeld && len(reqs) != want {
				t.Fatalf("%d fetches after the repeat settled, want %d", len(reqs), want)
			}
			if a.Text != "" && msgstore.DeliveryLimit < c.before+2+utf8.RuneCountInString(a.Text) {
				t.Fatalf("the output passes the budget: %d + %d", c.before, utf8.RuneCountInString(a.Text))
			}
		})
	}
	t.Run("a stop's fetch repeated at a prompt is shown and refuses nothing", func(t *testing.T) {
		w := newWorld(t, "")
		w.held(pendingOf(sessA, handleA, PointStop))
		w.hub.set(routeFetch, delivered(stopText, true), empty)
		if a := w.ask(msgstore.HubPointAsk{Session: sessA, Point: PointPrompt}); a.Text != stopText || a.Refuse {
			t.Fatalf("%+v", a)
		}
	})
	t.Run("no room even for the line: it waits, nothing goes out", func(t *testing.T) {
		w := newWorld(t, "")
		w.held(pendingOf(sessA, handleA, PointPrompt))
		a := w.ask(msgstore.HubPointAsk{Session: sessA, Point: PointPrompt, BeforeRunes: msgstore.DeliveryLimit - 10})
		if a.Text != "" || len(w.hub.requests(routeFetch)) != 0 || !w.file().Fetch.pending() {
			t.Fatalf("%+v", a)
		}
	})
}

// No claim goes out while a fetch is pending; a start that writes over a
// file carries its pending fetch with the session and handle it was made
// under (S4), and the end keeps it (C5).
func TestPendingFetchKeepsTheClaimBack(t *testing.T) {
	t.Run("a resume repeats before its claim", func(t *testing.T) {
		w := newWorld(t, "")
		w.held(pendingOf(sessA, handleA, PointPrompt))
		w.hub.set(routeFetch, reply{status: 503})
		w.hub.set(routeClaim, claimed(handleB))
		w.point(sessA, 41, PointStart)
		if len(w.hub.requests(routeClaim)) != 0 {
			t.Fatal("a claim went out while a fetch is pending")
		}
		f := w.file()
		if f.State != stateWanted || !f.Fetch.pending() || f.Fetch.Handle != handleA {
			t.Fatalf("%+v", f)
		}
		// The next point: the repeat settles, then the claim. The new fetch
		// goes out at the point after it, under the new claim.
		w.hub.set(routeFetch, delivered(hubText, false), empty)
		a := w.ask(msgstore.HubPointAsk{Session: sessA, Point: PointPrompt})
		reqs := w.hub.requests(routeFetch)
		if a.Text != hubText || len(w.hub.requests(routeClaim)) != 1 || len(reqs) != 2 {
			t.Fatalf("the order at the next point: %+v, %d claims, %+v", a, len(w.hub.requests(routeClaim)), reqs)
		}
		w.point(sessA, 41, PointStop)
		if reqs = w.hub.requests(routeFetch); len(reqs) != 3 || reqs[2].body["handle"] != handleB || reqs[2].body["limit"] != nil {
			t.Fatalf("the new fetch: %+v", reqs)
		}
	})
	for _, c := range []struct {
		label  string
		state  string
		gone   bool
		holder reply
	}{
		{"ending", stateEnding, false, holder(sessA)},
		{"gone", stateHeld, true, holder(sessA)},
		{"lost, its session alive", stateLost, false, holder(sessA)},
		{"alive, the hub names no holder", stateHeld, false, holder("")},
	} {
		t.Run("a start over another session's file, "+c.label+", carries its fetch", func(t *testing.T) {
			w := newWorld(t, "")
			if c.gone {
				w.procs[41] = procid.Gone
			}
			w.setFile(&claimFile{Session: sessA, Process: claimProcess{PID: 41, Start: "s", Exe: "claude"}, Handle: handleA, State: c.state, Lost: "credential_refused",
				Fetch: pendingOf(sessA, handleA, PointPrompt)})
			w.hub.set(routeGet, c.holder)
			w.hub.set(routeFetch, delivered(hubText, false), empty)
			w.hub.set(routeClaim, claimed(handleB))
			a := w.ask(msgstore.HubPointAsk{Session: sessB, PID: 42, Point: PointStart})
			reqs := w.hub.requests(routeFetch)
			if len(reqs) == 0 || reqs[0].body["session"] != sessA || reqs[0].body["handle"] != handleA || reqs[0].body["point"] != PointPrompt {
				t.Fatalf("the carried repeat: %+v", reqs)
			}
			if a.Text != hubText || len(w.hub.requests(routeClaim)) != 1 {
				t.Fatalf("%+v, %d claims", a, len(w.hub.requests(routeClaim)))
			}
			if f := w.file(); f.Session != sessB || f.Fetch.pending() {
				t.Fatalf("%+v", f)
			}
		})
	}
	t.Run("the end with a pending fetch neither releases nor deletes", func(t *testing.T) {
		w := newWorld(t, "")
		w.held(pendingOf(sessA, handleA, PointPrompt))
		w.point(sessA, 0, PointEnd)
		f := w.file()
		if len(w.hub.requests(routeRelease)) != 0 || f.State != stateEnding || !f.Fetch.pending() {
			t.Fatalf("%+v", f)
		}
		// A lost claim whose code proves nothing held keeps it too.
		w.setFile(&claimFile{Session: sessA, State: stateLost, Lost: "held", Fetch: pendingOf(sessA, handleA, PointPrompt)})
		w.point(sessA, 0, PointEnd)
		if f := w.file(); f == nil || !f.Fetch.pending() {
			t.Fatalf("%+v", f)
		}
	})
}

// A start that only claims sends no new fetch: the next point's brings the
// messages. A fetch left pending is repeated before the claim as at any
// start, since its messages may be marked, and its text is given.
func TestStartThatOnlyClaims(t *testing.T) {
	for _, resumed := range []bool{false, true} {
		w := newWorld(t, "")
		if resumed {
			w.held(fetchState{})
		}
		w.hub.set(routeClaim, claimed(handleA))
		w.hub.set(routeFetch, delivered(hubText, false))
		a := w.ask(msgstore.HubPointAsk{Session: sessA, PID: 41, Point: PointStart, ClaimOnly: true})
		if a != (msgstore.HubPointAnswer{}) || len(w.hub.requests(routeClaim)) != 1 || len(w.hub.requests(routeFetch)) != 0 {
			t.Fatalf("resumed %v: %+v, %+v", resumed, a, w.hub.all())
		}
		if f := w.file(); f.State != stateHeld || f.Fetch.pending() {
			t.Fatalf("resumed %v: %+v", resumed, f)
		}
		if a := w.ask(msgstore.HubPointAsk{Session: sessA, Point: PointPrompt}); a.Text != hubText || len(w.hub.requests(routeFetch)) != 1 {
			t.Fatalf("resumed %v, the prompt: %+v", resumed, a)
		}
	}
	t.Run("a refused claim gives its line and no fetch", func(t *testing.T) {
		w := newWorld(t, "")
		w.hub.set(routeClaim, refused(409, "held", "x"))
		a := w.ask(msgstore.HubPointAsk{Session: sessA, PID: 41, Point: PointStart, ClaimOnly: true})
		if a.Text != "" || a.Line != lineFor("held", "hub:w1") || len(w.hub.requests(routeFetch)) != 0 {
			t.Fatalf("%+v", a)
		}
	})
	t.Run("a pending fetch", func(t *testing.T) {
		w := newWorld(t, "")
		w.held(pendingOf(sessA, handleA, PointPrompt))
		w.hub.set(routeFetch, delivered(hubText, false))
		w.hub.set(routeClaim, claimed(handleB))
		a := w.ask(msgstore.HubPointAsk{Session: sessA, PID: 41, Point: PointStart, ClaimOnly: true})
		if a.Text != hubText || len(w.hub.requests(routeFetch)) != 1 || len(w.hub.requests(routeClaim)) != 1 {
			t.Fatalf("%+v, %+v", a, w.hub.all())
		}
	})
}

// S6: the order within the point's bound; what the bound leaves goes on at
// the next point. A new fetch carries limit only when a text comes before
// it, and is not sent when even a delivery's opening has no room.
func TestFetchOrderAndLimit(t *testing.T) {
	t.Run("the bound ends before the claim", func(t *testing.T) {
		w := newWorld(t, "")
		w.setFile(&claimFile{Session: sessA, State: stateWanted, Fetch: pendingOf(sessA, handleA, PointPrompt)})
		w.hub.set(routeFetch, reply{hang: true})
		// The hook's deadline has passed: the bound has ended, on no clock.
		w.ask(msgstore.HubPointAsk{Session: sessA, Point: PointPrompt, Deadline: time.Now().Add(-time.Second)})
		if len(w.hub.requests(routeClaim)) != 0 || !w.file().Fetch.pending() {
			t.Fatal("the claim went out after the bound ended")
		}
	})
	t.Run("limit: the room after the local text, in the client's measure", func(t *testing.T) {
		for _, client := range []string{"claude-code", "codex"} {
			w := newWorld(t, "")
			if client == "codex" {
				b, _ := msgstore.FindHubBinding(w.root, w.checkout)
				b.Client = "codex"
				if _, _, err := msgstore.SaveHubBinding(w.root, w.checkout, *b); err != nil {
					t.Fatal(err)
				}
			}
			w.held(fetchState{})
			w.ask(msgstore.HubPointAsk{Session: sessA, Point: PointPrompt, BeforeRunes: 1000, BeforeBytes: 3000})
			want := msgstore.DeliveryLimit - 1000 - 2
			if client == "codex" {
				want = msgstore.DeliveryLimit - 3000 - 2
			}
			if lim, _ := w.hub.requests(routeFetch)[0].body["limit"].(float64); int(lim) != want {
				t.Fatalf("%s: limit %v, want %d", client, lim, want)
			}
		}
	})
	t.Run("no room for a delivery: no fetch, nothing pending", func(t *testing.T) {
		w := newWorld(t, "")
		w.held(fetchState{})
		w.ask(msgstore.HubPointAsk{Session: sessA, Point: PointPrompt, BeforeRunes: msgstore.DeliveryLimit - 500})
		if len(w.hub.requests(routeFetch)) != 0 || w.file().Fetch.pending() {
			t.Fatal("a fetch went out without room")
		}
	})
	t.Run("a hub without limit refuses it: settled, the messages wait", func(t *testing.T) {
		w := newWorld(t, "")
		w.held(fetchState{})
		w.hub.set(routeFetch, refused(400, "invalid", `json: unknown field "limit"`))
		a := w.ask(msgstore.HubPointAsk{Session: sessA, Point: PointPrompt, BeforeRunes: 100})
		if a.Text != "" || w.file().Fetch.pending() || w.file().State != stateHeld {
			t.Fatalf("%+v %+v", a, w.file())
		}
		// At a point without local text the fetch goes without limit.
		w.hub.set(routeFetch, delivered(hubText, false))
		if a := w.ask(msgstore.HubPointAsk{Session: sessA, Point: PointPrompt}); a.Text != hubText {
			t.Fatalf("%+v", a)
		}
	})
	t.Run("written pending before the request", func(t *testing.T) {
		w := newWorld(t, "")
		w.held(fetchState{})
		seen := make(chan *claimFile, 1)
		w.hub.arrived = func(route string) {
			if route == routeFetch {
				f, _ := readClaim(w.claim)
				seen <- f
			}
		}
		w.hub.set(routeFetch, reply{status: 503})
		w.ask(msgstore.HubPointAsk{Session: sessA, Point: PointPrompt})
		atRequest := <-seen
		if atRequest == nil || !atRequest.Fetch.pending() || atRequest.Fetch.Key != w.file().Fetch.Key {
			t.Fatalf("the file as the request arrived: %+v", atRequest)
		}
	})
}

// Every text and line of a point is counted in the one budget (the
// architect's answer on the H3b draft): the repeat keeps room for one line
// at its longest, and the new fetch's limit is what is left after every
// text and line before it.
func TestFetchCountsTheLines(t *testing.T) {
	longest := 0
	for _, code := range lineCodes {
		longest = max(longest, utf8.RuneCountInString(lineFor(code, "hub:w1")))
	}
	// The hook's output: the local text, the texts, then the lines.
	output := func(before int, a msgstore.HubPointAnswer, stop bool) int {
		n := before
		for _, s := range []string{a.Text, a.Line} {
			if s == "" || stop && s == a.Line {
				continue
			}
			if n > 0 {
				n += 2
			}
			n += utf8.RuneCountInString(s)
		}
		return n
	}
	t.Run("a repeat that leaves no room for a line is settled with the line", func(t *testing.T) {
		before := 1000
		text := strings.Repeat("y", msgstore.DeliveryLimit-before-2-longest) // fits without the line's room
		w := newWorld(t, "")
		w.held(pendingOf(sessA, handleA, PointPrompt))
		w.hub.set(routeFetch, delivered(text, false), empty)
		a := w.ask(msgstore.HubPointAsk{Session: sessA, Point: PointPrompt, BeforeRunes: before})
		if !strings.Contains(a.Text, "were fetched and are not shown here") {
			t.Fatalf("shown: %d characters", utf8.RuneCountInString(a.Text))
		}
		// At the end of a turn no line is given, so it is shown.
		w = newWorld(t, "")
		w.held(pendingOf(sessA, handleA, PointPrompt))
		w.hub.set(routeFetch, delivered(text, false), empty)
		if a := w.ask(msgstore.HubPointAsk{Session: sessA, Point: PointStop, BeforeRunes: before}); a.Text != text || !a.Refuse {
			t.Fatalf("at a stop: %d characters, refuse %v", utf8.RuneCountInString(a.Text), a.Refuse)
		}
	})
	t.Run("a repeat at its largest with the claim's line stays within the budget", func(t *testing.T) {
		before := 1000
		text := strings.Repeat("y", msgstore.DeliveryLimit-before-2-longest-2)
		w := newWorld(t, "")
		w.setFile(&claimFile{Session: sessA, State: stateWanted, Fetch: pendingOf(sessA, handleA, PointPrompt)})
		w.hub.set(routeFetch, delivered(text, false))
		w.hub.set(routeClaim, refused(403, "disabled", "x"))
		a := w.ask(msgstore.HubPointAsk{Session: sessA, Point: PointPrompt, BeforeRunes: before})
		if a.Text != text || a.Line == "" {
			t.Fatalf("%d characters, line %q", utf8.RuneCountInString(a.Text), a.Line)
		}
		if n := output(before, a, false); n > msgstore.DeliveryLimit {
			t.Fatalf("the output is %d, over %d", n, msgstore.DeliveryLimit)
		}
	})
	t.Run("the new fetch's limit leaves out the line before it", func(t *testing.T) {
		w := newWorld(t, "")
		writePrivate(t, w.claim, "{not json")
		w.hub.set(routeClaim, claimed(handleA))
		a := w.ask(msgstore.HubPointAsk{Session: sessA, Point: PointStart, BeforeRunes: 100})
		line := lineFor("unreadable", "hub:w1")
		if a.Line != line {
			t.Fatalf("line %q", a.Line)
		}
		want := msgstore.DeliveryLimit - 100 - 2 - utf8.RuneCountInString(line) - 2
		if lim, _ := w.hub.requests(routeFetch)[0].body["limit"].(float64); int(lim) != want {
			t.Fatalf("limit %v, want %d", lim, want)
		}
	})
	t.Run("a refusal's line fits wherever a delivery fits", func(t *testing.T) {
		// The new fetch's limit is never below a delivery's least room, so a
		// line given in place of its text fits in it: in each measure, at
		// each point, with a name at its longest.
		name := strings.Repeat("n", 64)
		for _, client := range []string{"claude-code", "codex"} {
			size := utf8.RuneCountInString
			if client == "codex" {
				size = func(s string) int { return len(s) }
			}
			line := 0
			for _, code := range lineCodes {
				line = max(line, size(lineFor(code, "hub:"+name)))
			}
			for _, p := range []string{PointStart, PointPrompt, PointStop} {
				if low := msgstore.MinDeliveryLimit(msgstore.HubReg, name, msgstore.DeliverRequest{Point: p}, client); low < line {
					t.Fatalf("%s at %s: a delivery's least room %d is below the longest line %d", client, p, low, line)
				}
			}
		}
	})
}

// Every line passes one gate (return 1 of #504, B3, and the sibling of
// B1): a point that does not show it, a line already said, and no room
// all hold it back unmarked, so a later point gives it.
func TestLinesPassOneGate(t *testing.T) {
	refusedClaim := func(w *world) {
		w.setFile(&claimFile{Session: sessA, State: stateWanted})
		w.hub.set(routeClaim, refused(403, "disabled", "x"))
	}
	t.Run("a context ask is quiet for lines; the next prompt gives it", func(t *testing.T) {
		w := newWorld(t, "")
		refusedClaim(w)
		if a := w.ask(msgstore.HubPointAsk{Session: sessA, Point: PointPrompt, Turn: msgstore.TurnContext}); a.Line != "" {
			t.Fatalf("a line at a context ask: %q", a.Line)
		}
		if f := w.file(); f.State != stateLost || f.said("disabled") {
			t.Fatalf("%+v", f)
		}
		if a := w.ask(msgstore.HubPointAsk{Session: sessA, Point: PointPrompt, Turn: msgstore.TurnPrompt}); !strings.Contains(a.Line, "disabled") {
			t.Fatalf("the next prompt: %q", a.Line)
		}
	})
	t.Run("a start labelled context gives its line", func(t *testing.T) {
		w := newWorld(t, "")
		w.hub.set(routeClaim, refused(403, "disabled", "x"))
		if a := w.ask(msgstore.HubPointAsk{Session: sessA, Point: PointStart, Turn: msgstore.TurnContext}); !strings.Contains(a.Line, "disabled") {
			t.Fatalf("%q", a.Line)
		}
	})
	t.Run("no room: the lost claim's line waits, in both measures", func(t *testing.T) {
		for _, client := range []string{"claude-code", "codex"} {
			w := newWorld(t, "")
			if client == "codex" {
				b, _ := msgstore.FindHubBinding(w.root, w.checkout)
				b.Client = "codex"
				msgstore.SaveHubBinding(w.root, w.checkout, *b)
			}
			w.setFile(&claimFile{Session: sessA, State: stateLost, Lost: "disabled"})
			full := msgstore.HubPointAsk{Session: sessA, Point: PointPrompt}
			if client == "codex" {
				full.BeforeBytes = msgstore.DeliveryLimit - 10
			} else {
				full.BeforeRunes = msgstore.DeliveryLimit - 10
			}
			if a := w.ask(full); a.Line != "" || w.file().said("disabled") {
				t.Fatalf("%s: a line without room: %q", client, a.Line)
			}
			if a := w.ask(msgstore.HubPointAsk{Session: sessA, Point: PointPrompt}); !strings.Contains(a.Line, "disabled") || !w.file().said("disabled") {
				t.Fatalf("%s: the next prompt with room: %q", client, a.Line)
			}
			if a := w.ask(msgstore.HubPointAsk{Session: sessA, Point: PointPrompt}); a.Line != "" {
				t.Fatalf("%s: said twice: %q", client, a.Line)
			}
		}
	})
	t.Run("a line that just fits is given; one character more holds it back", func(t *testing.T) {
		line := lineFor("disabled", "hub:w1")
		for _, before := range []int{msgstore.DeliveryLimit - 2 - utf8.RuneCountInString(line), msgstore.DeliveryLimit - 1 - utf8.RuneCountInString(line)} {
			w := newWorld(t, "")
			w.setFile(&claimFile{Session: sessA, State: stateLost, Lost: "disabled"})
			a := w.ask(msgstore.HubPointAsk{Session: sessA, Point: PointPrompt, BeforeRunes: before})
			if fits := before+2+utf8.RuneCountInString(line) <= msgstore.DeliveryLimit; (a.Line != "") != fits {
				t.Fatalf("before %d: line %q", before, a.Line)
			}
		}
	})
	t.Run("an unreadable claim file's line without room is dropped", func(t *testing.T) {
		w := newWorld(t, "")
		writePrivate(t, w.claim, "{not json")
		w.hub.set(routeClaim, claimed(handleA))
		if a := w.ask(msgstore.HubPointAsk{Session: sessA, Point: PointStart, BeforeRunes: msgstore.DeliveryLimit - 10}); a.Line != "" {
			t.Fatalf("%q", a.Line)
		}
		if a := w.ask(msgstore.HubPointAsk{Session: sessA, Point: PointPrompt}); strings.Contains(a.Line, "could not be read") {
			t.Fatalf("given at a later point: %q", a.Line)
		}
	})
	t.Run("the binding's line is measured by the larger size", func(t *testing.T) {
		w := newWorld(t, "")
		// The binding saved by newWorld, found by its file: a path built
		// from an 8.3 temporary directory names another file.
		found, _ := filepath.Glob(filepath.Join(filepath.Dir(msgstore.HubBindingPath(w.root, w.checkout)), "*.hub.json"))
		if len(found) != 1 {
			t.Fatalf("bindings: %v", found)
		}
		writePrivate(t, found[0], "{not json")
		line := lineFor("binding", "")
		room := msgstore.DeliveryLimit - 2 - len(line)
		if a := w.ask(msgstore.HubPointAsk{Session: sessA, Point: PointStart, BeforeRunes: room, BeforeBytes: room}); a.Line != line {
			t.Fatalf("with room: %q", a.Line)
		}
		if a := w.ask(msgstore.HubPointAsk{Session: sessA, Point: PointStart, BeforeRunes: room - 100, BeforeBytes: room + 1}); a.Line != "" {
			t.Fatalf("the bytes leave no room: %q", a.Line)
		}
	})
}

// A first request that carried limit and is refused invalid gives no line
// at any point (return 1 of #504, B4): the messages wait for a point
// without text before them. A refusal that still stands gives its line at
// the next prompt, whose fetch it refuses too.
func TestFetchRefusedAtAStop(t *testing.T) {
	t.Run("invalid for a limit: no line, the next prompt brings the message", func(t *testing.T) {
		for _, point := range []string{PointStop, PointPrompt} {
			w := newWorld(t, "")
			w.held(fetchState{})
			w.hub.set(routeFetch, refused(400, "invalid", `json: unknown field "limit"`), delivered(hubText, false))
			if a := w.ask(msgstore.HubPointAsk{Session: sessA, Point: point, BeforeRunes: 100}); a.Text != "" || a.Line != "" {
				t.Fatalf("%s: %+v", point, a)
			}
			if f := w.file(); f.Fetch.pending() || f.State != stateHeld || f.said("invalid") {
				t.Fatalf("%s: %+v", point, f)
			}
			if a := w.ask(msgstore.HubPointAsk{Session: sessA, Point: PointPrompt}); a.Text != hubText || a.Line != "" {
				t.Fatalf("%s, then a prompt: %+v", point, a)
			}
		}
	})
	t.Run("a refusal that still stands gives its line at the next prompt", func(t *testing.T) {
		w := newWorld(t, "")
		w.held(fetchState{})
		w.hub.set(routeFetch, refused(401, "", ""))
		if a := w.ask(msgstore.HubPointAsk{Session: sessA, Point: PointStop, BeforeRunes: 100}); a.Line != "" || w.file().said("credential_refused") {
			t.Fatalf("at the stop: %+v", a)
		}
		if a := w.ask(msgstore.HubPointAsk{Session: sessA, Point: PointPrompt}); !strings.Contains(a.Line, "token stored for this hub is refused") {
			t.Fatalf("the next prompt: %+v", a)
		}
	})
}

// A line is given only while the hook still waits for the answer (return 2
// of #504): once ask.Deadline has passed, offer gives none and say marks
// none, the clock check settle has for a text.
func TestNoLineAfterTheDeadline(t *testing.T) {
	passed := time.Now().Add(-time.Second)
	t.Run("a lost claim's line waits for a prompt in time, then is given once", func(t *testing.T) {
		w := newWorld(t, "")
		w.setFile(&claimFile{Session: sessA, State: stateLost, Lost: "not_holder"})
		if a := w.ask(msgstore.HubPointAsk{Session: sessA, Point: PointPrompt, Deadline: passed}); a.Line != "" || w.file().said("not_holder") {
			t.Fatalf("past the deadline: %q", a.Line)
		}
		if a := w.ask(msgstore.HubPointAsk{Session: sessA, Point: PointPrompt}); !strings.Contains(a.Line, "no longer holds") || !w.file().said("not_holder") {
			t.Fatalf("in time: %q", a.Line)
		}
		if a := w.ask(msgstore.HubPointAsk{Session: sessA, Point: PointPrompt}); a.Line != "" {
			t.Fatalf("given twice: %q", a.Line)
		}
	})
	t.Run("a start past the deadline writes wanted and gives no line; the next prompt claims", func(t *testing.T) {
		w := newWorld(t, "")
		w.hub.set(routeClaim, refused(403, "disabled", "x"))
		if a := w.ask(msgstore.HubPointAsk{Session: sessA, Point: PointStart, Deadline: passed}); a.Line != "" || a.Text != "" {
			t.Fatalf("past the deadline: %+v", a)
		}
		f := w.file()
		if f == nil || f.State != stateWanted || len(f.Said) != 0 {
			t.Fatalf("the file: %+v", f)
		}
		w.hub.set(routeClaim, claimed(handleA))
		w.ask(msgstore.HubPointAsk{Session: sessA, Point: PointPrompt})
		if f := w.file(); f.State != stateHeld || f.Handle != handleA {
			t.Fatalf("the next prompt did not claim: %+v", f)
		}
	})
}

// A start that never arrived is completed by the session's next prompt or
// end of a turn (return 3 of #504), by the claim file: the point does what
// the start does when no file is there, or when the file is ending, another
// session's or this session's own. Any other file of another session, its
// process gone included (return 4), and a file that cannot be read, are
// left to a start.
func TestALaterPointDoesWhatTheStartDid(t *testing.T) {
	other := func(state string, pid int64) *claimFile {
		return &claimFile{Session: sessB, Process: claimProcess{PID: pid, Start: "s", Exe: "claude"}, Handle: handleB, State: state}
	}
	rows := []struct {
		label  string
		file   *claimFile
		gone   bool
		raw    string // written as the file when set
		starts bool
	}{
		{"none", nil, false, "", true},
		{"another session, ending", other(stateEnding, 50), false, "", true},
		{"another session, its process gone", other(stateHeld, 50), true, "", false},
		{"another session lost, its process gone", other(stateLost, 50), true, "", false},
		{"this session, ending", &claimFile{Session: sessA, State: stateEnding, Said: []string{"x"}}, false, "", true},
		{"another session alive, held", other(stateHeld, 51), false, "", false},
		{"another session alive, wanted", other(stateWanted, 51), false, "", false},
		{"another session alive, lost", other(stateLost, 51), false, "", false},
		{"another session unknown, held", other(stateHeld, 0), false, "", false},
		{"cannot be read", nil, false, "{not json", false},
	}
	for _, point := range []string{PointPrompt, PointStop} {
		for _, row := range rows {
			t.Run(point+"/"+row.label, func(t *testing.T) {
				w := newWorld(t, "")
				w.procs[51] = procid.Alive
				if row.gone {
					w.procs[50] = procid.Gone
				}
				switch {
				case row.raw != "":
					writePrivate(t, w.claim, row.raw)
				case row.file != nil:
					w.setFile(row.file)
				}
				w.hub.set(routeGet, holder(sessB))
				w.hub.set(routeClaim, claimed(handleA))
				w.hub.set(routeFetch, delivered(hubText, false))
				a := w.ask(msgstore.HubPointAsk{Session: sessA, PID: 77, Point: point})
				claims := len(w.hub.requests(routeClaim))
				if row.starts != (claims == 1) {
					t.Fatalf("claims: %d", claims)
				}
				if !row.starts {
					if n := len(w.hub.all()); n != 0 {
						t.Fatalf("%d requests to the hub", n)
					}
					return
				}
				f := w.file()
				if f.Session != sessA || f.State != stateHeld || f.Process.PID != 77 {
					t.Fatalf("the file: %+v", f)
				}
				if a.Text != hubText {
					t.Fatalf("no fetch after the claim: %+v", a)
				}
				// The take-over list names the earlier session whose end
				// began.
				if row.file != nil && row.file.Session == sessB {
					if b := w.hub.requests(routeClaim)[0].body; b["take_over"] != true {
						t.Fatalf("no take-over of %s: %v", sessB, b)
					}
				}
			})
		}
	}
	t.Run("this session's own held, wanted and lost files are as before", func(t *testing.T) {
		for _, state := range []string{stateHeld, stateWanted, stateLost} {
			w := newWorld(t, "")
			w.setFile(&claimFile{Session: sessA, State: state, Handle: map[bool]string{true: handleA}[state == stateHeld], Lost: map[bool]string{true: "disabled"}[state == stateLost]})
			w.hub.set(routeClaim, claimed(handleA))
			w.ask(msgstore.HubPointAsk{Session: sessA, PID: 77, Point: PointPrompt})
			want := map[string]int{stateHeld: 0, stateWanted: 1, stateLost: 0}[state]
			if n := len(w.hub.requests(routeClaim)); n != want {
				t.Fatalf("%s: %d claims, want %d", state, n, want)
			}
		}
	})
}

// A guest's prompt beside a holder's held file whose recorded process is
// gone (return 4 of #504): the holder may have resumed under a new process
// whose start was lost, so the guest leaves the file alone and sends
// nothing to the hub, whether the holder prompts first or the guest does.
func TestAGuestLeavesAHeldFileWithAGoneProcess(t *testing.T) {
	for _, holderFirst := range []bool{true, false} {
		t.Run(map[bool]string{true: "the holder prompts first", false: "the guest prompts first"}[holderFirst], func(t *testing.T) {
			w := newWorld(t, "")
			w.procs[50] = procid.Gone
			held := &claimFile{Session: sessB, Process: claimProcess{PID: 50, Start: "s", Exe: "claude"}, Handle: handleB, State: stateHeld}
			w.setFile(held)
			w.hub.set(routeGet, holder(sessB))
			w.hub.set(routeClaim, claimed(handleA))
			w.hub.set(routeFetch, delivered(hubText, false))
			guest := func() {
				before := len(w.hub.all())
				w.ask(msgstore.HubPointAsk{Session: sessA, PID: 88, Point: PointPrompt})
				if n := len(w.hub.all()) - before; n != 0 {
					t.Fatalf("the guest sent %d requests to the hub", n)
				}
				if f := w.file(); f.Session != sessB || f.State != stateHeld {
					t.Fatalf("the guest changed the holder's file: %+v", f)
				}
			}
			if !holderFirst {
				guest()
			}
			a := w.ask(msgstore.HubPointAsk{Session: sessB, PID: 77, Point: PointPrompt})
			if a.Text != hubText {
				t.Fatalf("the holder's prompt: %+v", a)
			}
			guest()
			if n := len(w.hub.requests(routeClaim)); n != 0 {
				t.Fatalf("%d claims", n)
			}
		})
	}
}
