package hubchan

// The fetch of a hub name's messages at a delivery point (part H3b,
// docs/MESSAGES.md, "A session on a hub name"). The rules are the task's
// closed table of pairs:
//
//   - A fetch is written pending, with its key, point, turn and the claim it
//     is made under, before its first request is sent. Any pending fetch read
//     back from the claim file counts as sent: its next request is a repeat.
//   - A pending fetch is settled only by a proof: its answer was read whole
//     and fits (done is written, then the text goes to the hook); its first
//     request was refused (nothing was marked); a repeat was answered
//     not_holder or not_found, or does not fit into what is left at its point
//     (both settled with the line that the messages were fetched and are read
//     with find). Any other end of a repeat proves nothing.
//   - No claim and no new fetch go out while a fetch is pending: a claim
//     forgets the hub's kept fetch, and a new key replaces it.
//   - At a point, within its one bound: the repeat (without limit), then the
//     claim when it is wanted, then a new fetch, with limit when any text
//     comes before it. What the bound leaves out goes on at the next point.
//   - Every text and line of a point is counted in the one budget. The
//     repeat keeps room for one line at its longest, the one the repeat
//     itself or the claim after it may give; the new fetch's limit is what
//     is left after everything before it, and a line given in place of its
//     text fits in that limit.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"unicode/utf8"

	"aimem/internal/msgstore"
	"aimem/internal/uuidv7"
)

// fetchPath is the hub's route of a hub name's fetch.
const fetchPath = "/v1/hub/messages/deliver"

// pointRun is what one point gives the hook, and the room it has left in
// the one budget of the hook's output (msgstore.DeliveryLimit), counted in
// the measure of the hub name's client.
type pointRun struct {
	ask    msgstore.HubPointAsk
	quiet  bool // the end of a turn: no line is given or marked said
	size   func(string) int
	used   int
	texts  []string
	refuse bool
	lines  []string
}

func newRun(t *target, ask msgstore.HubPointAsk) *pointRun {
	r := &pointRun{ask: ask, quiet: ask.Point == PointStop, size: utf8.RuneCountInString, used: ask.BeforeRunes}
	if t.b.Client == "codex" {
		r.size, r.used = func(s string) int { return len(s) }, ask.BeforeBytes
	}
	return r
}

// sep is the size of the separator before the next text: none when nothing
// comes before it.
func (r *pointRun) sep() int {
	if r.used > 0 {
		return 2
	}
	return 0
}

// room is what is left for the next text.
func (r *pointRun) room() int { return msgstore.DeliveryLimit - r.used - r.sep() }

// give adds a text of the delivery. At the end of a turn a text refuses
// it: a text there that refuses nothing is seen by nobody.
func (r *pointRun) give(text string) {
	r.used += r.sep() + r.size(text)
	r.texts = append(r.texts, text)
	if r.ask.Point == PointStop {
		r.refuse = true
	}
}

// line adds a claim's or a refusal's line. It is counted with the
// separator of a text, the hook's separator before the first line, which
// is one character more than the one between two lines.
func (r *pointRun) line(l string) {
	if l != "" {
		r.used += r.sep() + r.size(l)
		r.lines = append(r.lines, l)
	}
}

// lineCodes are the causes lineFor names; any other code is named by
// itself, at most 32 characters (safeCode).
var lineCodes = []string{"unreadable", "binding", "held", "not_holder", "disabled", "key", "not_found",
	"credential_refused", "token_missing", "hub_entry", "hub_moved", "tls_required", "hub_trust", "no_channel",
	strings.Repeat("x", 32)}

// longestLine is the size of the longest line this point may give for
// addr, with its separator: none at the end of a turn, where no line is
// given.
func (r *pointRun) longestLine(addr string) int {
	if r.quiet {
		return 0
	}
	n := 0
	for _, code := range lineCodes {
		n = max(n, r.size(lineFor(code, addr)))
	}
	return 2 + n
}

// settledText is what a fetch that could not be shown is settled with: its
// messages are read at the hub, and find shows them. It promises no
// reminder: the hub brings a message back at the end of a turn only when
// it was put in at a prompt of that turn under the same claim, which a
// stop's fetch, a new fetch after the line and a claim taken over all
// undo; find's status unanswered lists every one that asks for a reply. It opens as a
// delivery, so the journal's adapter reads it as one.
func settledText(addr string) string {
	return msgstore.HubDeliveryOpening + "\n" +
		fmt.Sprintf("Messages for %s were fetched and are not shown here; read them with `find`, whose status `unanswered` lists those that ask for a reply.", addr)
}

// lineOnce gives a refusal's line once per session: at the end of a turn
// it is neither given nor marked, so the next prompt gives it.
func (c *Channel) lineOnce(t *target, f *claimFile, r *pointRun, code string) {
	if r.quiet || f.said(code) {
		return
	}
	f.Said = append(f.Said, code)
	r.line(lineFor(code, t.addr()))
}

// advance takes a session's claim file through the order of a point: the
// pending repeat, the claim when it is wanted, a new fetch. Each step
// stops the rest when it leaves the fetch pending or the bound ends.
func (c *Channel) advance(ctx context.Context, t *target, f *claimFile, r *pointRun) {
	if f.NoChannelAt != "" {
		return
	}
	if f.Fetch.pending() && !c.repeat(ctx, t, f, r) {
		return
	}
	if ctx.Err() != nil {
		return
	}
	if f.State == stateWanted {
		r.line(c.claim(ctx, t, f, r.quiet))
	}
	if ctx.Err() != nil {
		return
	}
	c.fetch(ctx, t, f, r)
}

// deliverBody is a fetch's request.
func deliverBody(t *target, fe fetchState, limit int) map[string]any {
	body := map[string]any{"name": t.b.Name, "session": fe.Session, "handle": fe.Handle, "fetch_key": fe.Key, "point": fe.Point}
	if fe.Turn != "" {
		body["turn"] = fe.Turn
	}
	if limit > 0 {
		body["limit"] = limit
	}
	return body
}

// settle records the fetch as settled. It reports false when the file
// could not be written or the bound has ended, so nothing is handed on:
// the fetch then stays pending in the file, and is repeated.
func (c *Channel) settle(ctx context.Context, t *target, f *claimFile) bool {
	if ctx.Err() != nil {
		return false
	}
	f.Fetch.State = fetchDone
	if err := writeClaim(t.claim, f); err != nil {
		f.Fetch.State = fetchPending
		c.log.Warn("hub claim file not written", "name", t.addr())
		return false
	}
	return true
}

// repeat asks the pending fetch again, at its own point, under its key and
// the claim it was made under, without limit, and reports whether it is
// settled.
func (c *Channel) repeat(ctx context.Context, t *target, f *claimFile, r *pointRun) bool {
	if p := t.hubProblem(); p != "" {
		c.lineOnce(t, f, r, p)
		writeClaim(t.claim, f)
		return false
	}
	settled := settledText(t.addr())
	// The room of the repeat's text keeps one line at its longest: a
	// not_holder line beside the settling one, or the claim's after it.
	room := r.room() - r.longestLine(t.addr())
	if r.size(settled) > room {
		return false // no room even for the settling line: it waits for a point with room
	}
	fe := f.Fetch
	a := c.call(ctx, t, http.MethodPost, fetchPath, deliverBody(t, fe, 0))
	switch {
	case a.none:
		return false
	case a.code == "not_holder" || a.code == "not_found":
		// The claim it was made under ended: no repeat can succeed. Its
		// messages are read at the hub.
		if fe.Session == f.Session && fe.Handle == f.Handle && f.State == stateHeld {
			f.State, f.Handle, f.Lost = stateLost, "", "not_holder"
			c.lineOnce(t, f, r, "not_holder")
		}
		if !c.settle(ctx, t, f) {
			return false
		}
		c.log.Info("hub fetch settled", "name", t.addr(), "code", a.code)
		r.give(settled)
		return true
	case a.old:
		c.lineOnce(t, f, r, "no_channel")
		writeClaim(t.claim, f)
		return false
	case a.code != "":
		// It proves nothing of the first request, which may have been
		// marked: the fetch stays pending, and the refusal's line is given.
		c.lineOnce(t, f, r, a.code)
		writeClaim(t.claim, f)
		return false
	}
	var d msgstore.Delivery
	if json.Unmarshal(a.body, &d) != nil {
		return false
	}
	switch {
	case d.Text == "":
		return c.settle(ctx, t, f)
	case r.size(d.Text) > room:
		if !c.settle(ctx, t, f) {
			return false
		}
		c.log.Info("hub fetch settled", "name", t.addr(), "code", "too_large")
		r.give(settled)
		return true
	}
	if !c.settle(ctx, t, f) {
		return false
	}
	r.give(d.Text)
	return true
}

// fetch sends a new fetch for the session that holds the claim. It is
// written pending before its request, with limit when any text comes
// before it at this point.
func (c *Channel) fetch(ctx context.Context, t *target, f *claimFile, r *pointRun) {
	if f.State != stateHeld || f.Handle == "" || f.NoChannelAt != "" || t.hubProblem() != "" {
		return
	}
	turn := r.ask.Turn
	if r.ask.Point == PointStop {
		turn = ""
	}
	limit := 0
	if r.used > 0 {
		limit = r.room()
		req := msgstore.DeliverRequest{Point: r.ask.Point, Turn: turn}
		// A refusal's line in place of the text fits too: a delivery's least
		// room is larger than the longest line (TestFetchCountsTheLines).
		if limit < msgstore.MinDeliveryLimit(msgstore.HubReg, t.b.Name, req, t.b.Client) {
			return // no room for a delivery here: the messages wait
		}
	}
	f.Fetch = fetchState{Key: uuidv7.New(), Point: r.ask.Point, Turn: turn, State: fetchPending, Session: f.Session, Handle: f.Handle}
	if err := writeClaim(t.claim, f); err != nil {
		c.log.Warn("hub claim file not written", "name", t.addr())
		return
	}
	a := c.call(ctx, t, http.MethodPost, fetchPath, deliverBody(t, f.Fetch, limit))
	switch {
	case a.none:
		return
	case a.old:
		// The first request refused: nothing was marked.
		f.Fetch.State = fetchDone
		r.line(c.noChannel(t, f, r.quiet))
		return
	case a.code == "not_holder" || a.code == "key" || a.code == "disabled":
		f.Fetch.State = fetchDone
		r.line(c.lose(t, f, a.code, r.quiet))
		return
	case a.code != "":
		// Refused before anything was marked (an older hub's unknown
		// limit, a refused token): settled; the messages wait.
		f.Fetch.State = fetchDone
		c.lineOnce(t, f, r, a.code)
		writeClaim(t.claim, f)
		return
	}
	var d msgstore.Delivery
	if json.Unmarshal(a.body, &d) != nil {
		return
	}
	room := msgstore.DeliveryLimit
	if limit > 0 {
		room = limit
	}
	if r.size(d.Text) > room {
		return // more than was asked for: a hub fault, repeated as no answer
	}
	if !c.settle(ctx, t, f) || d.Text == "" {
		return
	}
	r.give(d.Text)
}
