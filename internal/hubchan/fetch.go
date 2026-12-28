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
//   - A point that hands on a repeat's text sends no new fetch: the text is
//     settled already, and a hook that ended during the new fetch would lose
//     it. After the line in place of its messages the new fetch goes out: it
//     begins a turn at the hub, which else would say at the turn's end that
//     their text is above.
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
	"time"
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
	asker  context.Context // of the hook's request
	ask    msgstore.HubPointAsk
	quiet  bool // the end of a turn: no line is given or marked said
	size   func(string) int
	used   int
	texts  []string
	refuse bool
	lines  []string
}

// newRun starts a point's run. A point is quiet for lines where the client
// does not show one: the end of a turn, and a prompt labelled context (the
// OpenCode plugin's ask before a model request, which puts in only a
// delivery).
func newRun(t *target, asker context.Context, ask msgstore.HubPointAsk) *pointRun {
	quiet := ask.Point == PointStop || ask.Point == PointPrompt && ask.Turn == msgstore.TurnContext
	r := &pointRun{asker: asker, ask: ask, quiet: quiet, size: utf8.RuneCountInString, used: ask.BeforeRunes}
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

// offer gives a line when the client shows one at this point, it fits in
// what is left, and the hook still waits for the answer (ask.Deadline, the
// clock check settle has for a text), and reports whether it was given.
// Every line of a claim passes here; tellRefused makes the same checks
// before it takes its entry. It is counted with the separator of a text, the
// hook's separator before the first line, which is one character more than
// the one between two lines.
func (r *pointRun) offer(l string) bool {
	if l == "" || r.quiet || !r.fits(l) {
		return false
	}
	r.line(l)
	return true
}

// line adds a line of the claim.
func (r *pointRun) line(l string) {
	r.used += r.sep() + r.size(l)
	r.lines = append(r.lines, l)
}

// gone reports that the hook has ended, so nobody reads the answer. A call
// that is out then is still waited for: dropped, it could reach the hub
// after a later fetch, and mark messages that nobody gets.
func (r *pointRun) gone() bool { return r.asker.Err() != nil }

// stopped reports that the point does nothing more for a hook that is gone.
// A start still claims, since only a start claims over the file of another
// session whose client is gone, and an end still releases: a client kills
// its SessionEnd hooks soon.
func (r *pointRun) stopped() bool {
	return r.gone() && r.ask.Point != PointStart && r.ask.Point != PointEnd
}

// fits reports whether l fits in what is left and the hook still waits for
// the answer.
func (r *pointRun) fits(l string) bool {
	return r.size(l) <= r.room() && !r.gone() && (r.ask.Deadline.IsZero() || time.Now().Before(r.ask.Deadline))
}

// tellRefused gives the session that holds the name the line of its last
// refused call, under the name's lock. The entry of a name that changed
// hands, or that nobody holds now, ends; while the claim file cannot say so
// the entry stays and nothing is said. The line comes after a delivery that
// is already made: where it does not fit it waits for a later point, since
// room kept beforehand would ask the hub for a limit, which an older hub
// refuses, and hold the messages back. At the end of a turn it goes only
// with a text that refuses the end anyway.
func (c *Channel) tellRefused(t *target, r *pointRun) {
	call, ok := c.refused.Get(t.lockID)
	if !ok {
		return
	}
	f, err := readClaim(t.claim)
	switch {
	case err != nil:
		return
	case f == nil || f.Session != call.Holder || f.State == stateLost || f.State == stateEnding:
		c.refused.EndOf(t.lockID, call.Holder)
		return
	case f.Session != r.ask.Session || f.State != stateHeld:
		return
	}
	for i, text := range r.texts {
		r.texts[i] = msgstore.WithoutHolds(text)
		r.used -= r.size(text) - r.size(r.texts[i])
	}
	stop := r.ask.Point == PointStop
	if stop && len(r.texts) == 0 || !stop && r.quiet || !r.fits(call.Line(t.addr())) {
		return
	}
	if call, ok = c.refused.Take(t.lockID, call.Holder); !ok {
		return
	}
	if line := call.Line(t.addr()); stop {
		r.give(line)
	} else {
		r.line(line)
	}
}

// say gives the line of code once per session: it is marked as said only
// when it was given, so a line held back by a quiet point or by a full
// output is given at a later point.
func (r *pointRun) say(f *claimFile, code, addr string) {
	if !f.said(code) && r.offer(lineFor(code, addr)) {
		f.Said = append(f.Said, code)
	}
}

// lineCodes are the causes lineFor names; any other code is named by
// itself, at most 32 characters (safeCode).
var lineCodes = []string{"unreadable", "binding", "held", "not_holder", "disabled", "key", keyPendingCode, "not_found",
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
// reminder at the end of a turn: after a stop's fetch, a new fetch that
// follows the line, or a claim taken over, the hub brings none back.
// find's status unanswered lists every one that asks for a reply. It opens as a
// delivery, so the journal's adapter reads it as one.
func settledText(addr string) string {
	return msgstore.HubDeliveryOpening + "\n" +
		fmt.Sprintf("Messages for %s were fetched and are not shown here; read them with `find`, whose status `unanswered` lists those that ask for a reply.", addr)
}

// advance takes a session's claim file through the order of a point: the
// pending repeat, the claim when it is wanted, a new fetch. Each step
// stops the rest when it leaves the fetch pending or the bound ends. A
// start that only claims stops before the new fetch, and so do a start whose
// hook is gone and a point that hands on the repeat's text.
func (c *Channel) advance(ctx context.Context, t *target, f *claimFile, r *pointRun) {
	if f.NoChannelAt != "" {
		return
	}
	repeated := false
	if f.Fetch.pending() {
		var settled bool
		if settled, repeated = c.repeat(ctx, t, f, r); !settled {
			return
		}
	}
	if ctx.Err() != nil {
		return
	}
	if f.State == stateWanted {
		c.claim(ctx, t, f, r)
	}
	if ctx.Err() != nil || r.ask.ClaimOnly || r.gone() || repeated {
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
// could not be written, the bound has ended or the hook is gone, so nothing
// is handed on: the fetch then stays pending in the file, and is repeated.
func (c *Channel) settle(ctx context.Context, t *target, f *claimFile, r *pointRun) bool {
	if ctx.Err() != nil || r.gone() {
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
// settled, and whether its text was given.
func (c *Channel) repeat(ctx context.Context, t *target, f *claimFile, r *pointRun) (settled, given bool) {
	if p := t.hubProblem(); p != "" {
		r.say(f, p, t.addr())
		writeClaim(t.claim, f)
		return false, false
	}
	line := settledText(t.addr())
	// The room of the repeat's text keeps one line at its longest: a
	// not_holder line beside the settling one, or the claim's after it.
	room := r.room() - r.longestLine(t.addr())
	if r.size(line) > room {
		return false, false // no room even for the settling line: it waits for a point with room
	}
	fe := f.Fetch
	a := c.call(ctx, t, http.MethodPost, fetchPath, deliverBody(t, fe, 0))
	switch {
	case a.none:
		return false, false
	case a.code == "not_holder" || a.code == "not_found":
		// The claim it was made under ended: no repeat can succeed. Its
		// messages are read at the hub.
		if fe.Session == f.Session && fe.Handle == f.Handle && f.State == stateHeld {
			f.State, f.Handle, f.Lost = stateLost, "", "not_holder"
			r.say(f, "not_holder", t.addr())
		}
		if !c.settle(ctx, t, f, r) {
			return false, false
		}
		c.log.Info("hub fetch settled", "name", t.addr(), "code", a.code)
		r.give(line)
		return true, false
	case a.old:
		r.say(f, "no_channel", t.addr())
		writeClaim(t.claim, f)
		return false, false
	case a.code != "":
		// It proves nothing of the first request, which may have been
		// marked: the fetch stays pending, and the refusal's line is given.
		r.say(f, a.code, t.addr())
		writeClaim(t.claim, f)
		return false, false
	}
	var d msgstore.Delivery
	if json.Unmarshal(a.body, &d) != nil {
		return false, false
	}
	switch {
	case d.Text == "":
		return c.settle(ctx, t, f, r), false
	case r.size(d.Text) > room:
		if !c.settle(ctx, t, f, r) {
			return false, false
		}
		c.log.Info("hub fetch settled", "name", t.addr(), "code", "too_large")
		r.give(line)
		return true, false
	}
	if !c.settle(ctx, t, f, r) {
		return false, false
	}
	r.give(d.Text)
	return true, true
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
		c.noChannel(t, f, r)
		return
	case a.code == "not_holder" || a.code == "key" || a.code == "disabled":
		f.Fetch.State = fetchDone
		c.lose(t, f, a.code, r)
		return
	case a.code == "invalid" && limit > 0:
		// A hub that does not know limit (or a limit it does not take):
		// nothing was marked, the messages wait for a point without text
		// before them, and nobody has to act, so no line is given.
		f.Fetch.State = fetchDone
		c.log.Info("hub fetch with limit refused", "name", t.addr(), "code", "invalid")
		writeClaim(t.claim, f)
		return
	case a.code != "":
		// Refused before anything was marked (a refused token, a hub
		// problem): settled; the messages wait. A refusal that still stands
		// refuses the next point's fetch too, which gives its line.
		f.Fetch.State = fetchDone
		r.say(f, a.code, t.addr())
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
	if !c.settle(ctx, t, f, r) || d.Text == "" {
		return
	}
	r.give(d.Text)
}
