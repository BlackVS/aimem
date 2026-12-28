// Package hubchan is the local service's client of the hub channel
// (docs/MESSAGES.md, "A session on a hub name"): it claims a checkout's
// hub name on the hub when a session starts, completes a claim that got no
// answer at the session's next point, releases it at the session's end,
// and sends and finds messages under it. The service alone reads the
// owner's hub user token (hub.json), the name's key file and the claim
// file with its handle; a hook and the MCP server name only the checkout
// and the session, and get back fixed texts that carry none of the three.
package hubchan

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"aimem/internal/adapter"
	"aimem/internal/msgstore"
	"aimem/internal/procid"
)

// The points a hook asks at.
const (
	PointStart  = msgstore.PointStart
	PointPrompt = msgstore.PointPrompt
	PointStop   = msgstore.PointStop
	PointEnd    = "end"
)

// PointBound is the most the hub calls of one delivery point take
// together: the start's read of the holder and its claim, or a later
// point's claim again. Less when less is left before the hook's deadline.
const PointBound = 2 * time.Second

// ToolBound is the most a send or a find through the hub waits for it:
// the bound of every other call to a hub (adapter.PushTimeout).
const ToolBound = 5 * time.Second

// answerLimit is the most of a hub's answer the service reads; a longer
// one counts as no answer.
const answerLimit = 4 << 20

// Channel is the hub channel of one state root.
type Channel struct {
	root string
	log  *slog.Logger

	// hubs reads the configured hubs (adapter.LoadHubsStrict).
	hubs func(root string) (map[string]*adapter.HubConfig, string, error)
	// client is the HTTP client for a hub entry (its strict client).
	client func(h *adapter.HubConfig) (*http.Client, error)
	// lookup reads a client process now; check looks at a recorded one.
	lookup func(pid int64) (procid.Process, procid.State)
	check  func(procid.Process) procid.State
	// bound is a point's PointBound, in nanoseconds (SetPointBound).
	bound atomic.Int64

	mu    sync.Mutex
	locks map[string]chan struct{}

	// refused is the calls of send and find refused since their name's
	// holder was last told, by the name's lockID.
	refused msgstore.RefusedCalls
}

// New is the hub channel of the state root root.
func New(root string, log *slog.Logger) *Channel {
	if log == nil {
		log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	c := &Channel{
		root: root, log: log,
		hubs:   adapter.LoadHubsStrict,
		client: func(h *adapter.HubConfig) (*http.Client, error) { return h.StrictClient(ToolBound) },
		lookup: procid.Lookup,
		check:  procid.Check,
		locks:  map[string]chan struct{}{},
	}
	c.bound.Store(int64(PointBound))
	return c
}

// SetPointBound sets the bound of the points that begin after it in
// place of PointBound. Only tests set it: a test's hub on a loaded runner
// may take longer than PointBound, and a test of the bound sets a short one.
func (c *Channel) SetPointBound(d time.Duration) { c.bound.Store(int64(d)) }

// lock takes the one lock of a hub name, waiting no longer than ctx
// allows: one claim, release or delivery per name at a time.
func (c *Channel) lock(ctx context.Context, key string) (func(), bool) {
	c.mu.Lock()
	l, ok := c.locks[key]
	if !ok {
		l = make(chan struct{}, 1)
		c.locks[key] = l
	}
	c.mu.Unlock()
	// A free lock is taken also when ctx has ended: the caller's own
	// steps then decide, and the outcome never depends on which of two
	// ready cases a select picks.
	select {
	case l <- struct{}{}:
		return func() { <-l }, true
	default:
	}
	select {
	case l <- struct{}{}:
		return func() { <-l }, true
	case <-ctx.Done():
		return nil, false
	}
}

// refusal is a refusal of a tool call, with a fixed text.
func refusal(kind, format string, a ...any) error {
	return &msgstore.Refusal{Kind: kind, Reason: fmt.Sprintf(format, a...)}
}

// target is a bound checkout's hub name, its hub entry and its files.
type target struct {
	b      *msgstore.HubBinding
	hub    *adapter.HubConfig
	claim  string // the claim file's path
	lockID string
}

func (t *target) addr() string { return msgstore.HubReg.Name(t.b.Name) }

// errUnbound: the checkout names no hub name.
var errUnbound = errors.New("unbound")

// resolve finds the checkout's hub binding and the hub it names. The
// binding alone says which name and which key file: a caller names only
// the checkout.
func (c *Channel) resolve(checkout string) (*target, error) {
	if !filepath.IsAbs(checkout) {
		return nil, refusal("invalid", "the checkout is not an absolute path")
	}
	b, err := msgstore.FindHubBinding(c.root, checkout)
	if err != nil {
		return nil, refusal("invalid", "this checkout's hub name binding cannot be read; bind it again with `aimem names bind hub:NAME`")
	}
	if b == nil {
		return nil, errUnbound
	}
	path, err := claimPath(c.root, b.Hub, b.Base, b.Name)
	if err != nil {
		return nil, refusal("invalid", "the hub of %s has a name that is no path part; bind the checkout to a hub whose name is lowercase letters, digits and dashes", msgstore.HubReg.Name(b.Name))
	}
	t := &target{b: b, claim: path, lockID: b.Hub + "\n" + b.Name}
	hubs, _, err := c.hubs(c.root)
	if err == nil {
		t.hub = hubs[b.Hub]
	}
	return t, nil
}

// hubProblem says what is wrong with the binding's hub entry, "" when it
// can be used: there, holding a hub user token, at the bound address.
func (t *target) hubProblem() string {
	switch {
	case t.hub == nil:
		return "hub_entry"
	case t.hub.TaskToken == "":
		return "token_missing"
	case msgstore.HubBase(t.hub.URL) != t.b.Base:
		return "hub_moved"
	}
	return ""
}

// answer is a hub's answer as the channel reads it.
type answer struct {
	// none: no answer the service may use: a failed or timed-out
	// request, a 5xx, a cut or too large body, an unreadable success.
	none bool
	// old: a hub of a release without the hub channel.
	old bool
	// code is a refusal's code; "" for a success.
	code   string
	status int
	// text is a refusal's own text, for a message-level refusal only.
	text string
	body []byte
}

// call sends one request to the hub with the owner's token, within ctx.
func (c *Channel) call(ctx context.Context, t *target, method, path string, body any) answer {
	return c.callWithin(ctx, t, method, path, body, 0)
}

// callWithin is call with the client's own bound replaced by within; 0
// keeps it (ToolBound).
func (c *Channel) callWithin(ctx context.Context, t *target, method, path string, body any, within time.Duration) answer {
	hc, err := c.client(t.hub)
	if err != nil {
		// The entry's CA file or pin did not load (the error carries that
		// cause); otherwise it is no https entry, or one that skips the
		// certificate's check.
		if errors.Unwrap(err) != nil {
			return answer{code: "hub_trust"}
		}
		return answer{code: "tls_required"}
	}
	var rd io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return answer{none: true}
		}
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, t.b.Base+path, rd)
	if err != nil {
		return answer{none: true}
	}
	req.Header.Set("Authorization", "Bearer "+t.hub.TaskToken)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if within > 0 {
		own := *hc
		own.Timeout, hc = within, &own
	}
	resp, err := hc.Do(req)
	if err != nil {
		return answer{none: true}
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, answerLimit+1))
	if err != nil || len(data) > answerLimit {
		return answer{none: true}
	}
	return classify(resp.StatusCode, data)
}

// classify reads a hub's answer. Only the code of a refusal is kept for a
// name's refusals; a message-level refusal keeps its text for the tool.
func classify(status int, data []byte) answer {
	switch {
	case status >= 200 && status <= 299:
		return answer{status: status, body: data}
	case status >= 500:
		return answer{none: true}
	case status == http.StatusUnauthorized:
		return answer{code: "credential_refused", status: status}
	}
	var e struct {
		Error string `json:"error"`
		Code  string `json:"code"`
	}
	decoded := json.Unmarshal(data, &e) == nil
	switch {
	case status == http.StatusNotFound && (!decoded || (e.Error == "" && e.Code == "")):
		return answer{old: true}
	case status == http.StatusForbidden && decoded && e.Error == "ordinary token is not authorized for this endpoint":
		return answer{old: true}
	case !decoded || e.Code == "":
		return answer{code: "refused", status: status}
	}
	return answer{code: e.Code, status: status, text: e.Error}
}

func hubPath(name, tail string) string { return "/v1/hub/names/" + url.PathEscape(name) + tail }

// boundFor is a point's context: bound, and no later than deadline.
func boundFor(deadline time.Time, bound time.Duration) (context.Context, context.CancelFunc) {
	by := time.Now().Add(bound)
	if !deadline.IsZero() && deadline.Before(by) {
		by = deadline
	}
	return context.WithDeadline(context.Background(), by)
}

// Point is what a hook asks at a point of a session: at its start the
// claim, at each delivery point the fetch of its messages (fetch.go), a
// claim again at a later point where the start's got no answer, the
// release at its end. It returns the delivery's text, whether it refuses
// the end of a turn, and the claim's lines, which never refuse one and are
// held at the end of a turn. Nothing is settled past ask.Deadline, nor once
// asker, the context of the hook's request, has ended: the hook is gone.
func (c *Channel) Point(asker context.Context, ask msgstore.HubPointAsk) msgstore.HubPointAnswer {
	if msgstore.ValidSession(ask.Session) != nil {
		return msgstore.HubPointAnswer{}
	}
	t, err := c.resolve(ask.Checkout)
	if err != nil {
		if errors.Is(err, errUnbound) || ask.Point != PointStart {
			return msgstore.HubPointAnswer{}
		}
		// The client is not known without the binding: the line is
		// measured against the larger of the two sizes before it.
		l := lineFor("binding", "")
		before := max(ask.BeforeRunes, ask.BeforeBytes)
		if before > 0 {
			before += 2
		}
		if before+len(l) > msgstore.DeliveryLimit {
			return msgstore.HubPointAnswer{}
		}
		return msgstore.HubPointAnswer{Line: l}
	}
	ctx, cancel := boundFor(ask.Deadline, time.Duration(c.bound.Load()))
	defer cancel()
	unlock, ok := c.lock(ctx, t.lockID)
	if !ok {
		return msgstore.HubPointAnswer{}
	}
	defer unlock()
	r := newRun(t, asker, ask)
	if r.stopped() {
		return msgstore.HubPointAnswer{} // the claim file stays as it is
	}
	switch ask.Point {
	case PointStart:
		c.start(ctx, t, r)
	case PointPrompt, PointStop:
		c.later(ctx, t, r)
	case PointEnd:
		c.end(ctx, t, ask.Session)
	}
	c.tellRefused(t, r)
	return msgstore.HubPointAnswer{Text: strings.Join(r.texts, "\n\n"), Refuse: r.refuse, Line: strings.Join(r.lines, "\n")}
}

// start claims the name for a session at its start (C1, R2, R3). The
// take-over list of an earlier session of this checkout is carried on,
// with that session added when its claim may still stand on the hub and
// nobody uses it (its end began, its client process is gone, or that
// process runs this session now).
func (c *Channel) start(ctx context.Context, t *target, r *pointRun) {
	session, pid := r.ask.Session, r.ask.PID
	removeTemps(t.claim)
	old, err := readClaim(t.claim)
	f := &claimFile{Session: session, State: stateWanted}
	if pid > 0 {
		if p, st := c.lookup(pid); st == procid.Alive {
			f.Process = claimProcess{PID: p.PID, Start: p.Start, Exe: p.Exe}
		}
	}
	if err != nil {
		// This start replaces the file, so the line belongs to it alone:
		// without room it is logged and dropped.
		r.say(f, "unreadable", t.addr())
		if !f.said("unreadable") {
			c.log.Warn("hub claim file unreadable; replaced", "name", t.addr())
		}
	}
	switch {
	case old == nil:
	case old.Session == session:
		// The same session again (a resume or a compact): its lines are
		// said, and the sessions it may take over from stay so.
		f.Said = old.Said
		f.TakeOverFrom = takeOverList(old.TakeOverFrom, "", session)
	case old.State == stateEnding || c.check(old.Process.proc()) == procid.Gone:
		f.TakeOverFrom = takeOverList(old.TakeOverFrom, old.Session, session)
	case old.State == stateLost:
		// By its own file that session no longer uses the name, and only a
		// start of its own claims it again. It is forgotten only when the
		// hub's answer proved it holds nothing.
		add := old.Session
		if proves(callClaim, old.Lost) {
			add = ""
		}
		f.TakeOverFrom = takeOverList(old.TakeOverFrom, add, session)
	case c.sameClient(t, old, f.Process.proc()):
		if r.ask.Point == PointStart {
			// It may be the late start of a session the client has left,
			// whose output nobody reads (msgstore.Name.InClient): it gives
			// nothing. A pending fetch would be repeated here, and a claim
			// makes the hub forget it, so that file waits for a prompt.
			if old.Fetch.pending() {
				return
			}
			r.ask.ClaimOnly = true
		}
		f.TakeOverFrom = takeOverList(old.TakeOverFrom, old.Session, session)
	default:
		// Another session of this machine holds or wants the name and may
		// still use it. Only the hub's holder decides: when it names
		// nobody, or this session, that session holds nothing and this one
		// takes the file. Any other holder, a refusal or no answer leaves
		// the file as it is and sends no claim; with no answer nothing
		// changed on the hub, and this session claims at its next start
		// (a later point leaves a live or unknown session's file to it).
		line, free := c.holderFree(ctx, t, session)
		if !free {
			r.offer(line) // given at each start, never marked
			return
		}
		f.TakeOverFrom = takeOverList(old.TakeOverFrom, "", session)
	}
	// Whenever the start writes over a file, a pending fetch in it is
	// carried, with the session and the handle it was made under: it is
	// repeated before this session's claim, which would forget it on the
	// hub.
	if old != nil && old.Fetch.pending() {
		f.Fetch = old.Fetch
	}
	if werr := writeClaim(t.claim, f); werr != nil {
		c.log.Warn("hub claim file not written", "name", t.addr())
		return
	}
	c.advance(ctx, t, f, r)
}

// sameClient reports that f records another session of exactly the live
// Claude Code process proc, which that process has left: it runs one
// session at a time (msgstore's rule for a local name).
func (c *Channel) sameClient(t *target, f *claimFile, proc procid.Process) bool {
	return t.b.Client == msgstore.ClaudeCode && procid.SameClaude(f.Process.proc(), proc, c.check)
}

// leftInClient reports that a prompt finds the claim file of a session its
// own client has left: that session's end, or a start of it that came after
// this session's, was lost or late.
func (c *Channel) leftInClient(t *target, f *claimFile, ask msgstore.HubPointAsk) bool {
	if ask.Point != PointPrompt || ask.PID <= 0 || f == nil || f.Session == ask.Session {
		return false
	}
	p, st := c.lookup(ask.PID)
	return st == procid.Alive && c.sameClient(t, f, p)
}

// holderFree reads the name's holder on the hub for a start beside a
// live session: free when the hub names nobody or this session. Otherwise
// it gives the line to show, or none when the hub did not answer.
func (c *Channel) holderFree(ctx context.Context, t *target, session string) (string, bool) {
	if p := t.hubProblem(); p != "" {
		return lineFor(p, t.addr()), false
	}
	a := c.call(ctx, t, http.MethodGet, hubPath(t.b.Name, ""), nil)
	switch {
	case a.none:
		return "", false
	case a.old:
		return lineFor("no_channel", t.addr()), false
	case a.code != "":
		return lineFor(a.code, t.addr()), false
	}
	var n msgstore.Name
	if json.Unmarshal(a.body, &n) != nil {
		return "", false
	}
	if n.Holder == "" || n.Holder == session {
		return "", true
	}
	return lineFor("held", t.addr()), false
}

// maxTakeOver bounds the take-over list. When it is full, the oldest
// entry after the first goes: the first is the session whose claim this
// checkout last saw stand, the others sessions whose claims got no answer.
const maxTakeOver = 8

// takeOverList is list with add appended (when not empty and not there
// yet), without self, bounded by maxTakeOver.
func takeOverList(list []string, add, self string) []string {
	var out []string
	for _, s := range append(slices.Clone(list), add) {
		if s != "" && s != self && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	for len(out) > maxTakeOver {
		out = slices.Delete(out, 1, 2)
	}
	return out
}

// later is a session's prompt or end of a turn. A claim the start wanted
// and got no answer for is sent again; a lost claim's line that was not
// given yet is given at a prompt, without a request. quiet: a point whose
// output nobody reads (the end of a turn) gives no line and marks none said.
func (c *Channel) later(ctx context.Context, t *target, r *pointRun) {
	f, err := readClaim(t.claim)
	if startsLater(f, err) || err == nil && c.leftInClient(t, f, r.ask) {
		// This session's start did not arrive or was undone, and nobody
		// else uses the name: the point does what the start does (return 3
		// of #504).
		c.start(ctx, t, r)
		return
	}
	if err != nil || f == nil || f.Session != r.ask.Session {
		return
	}
	if f.State == stateLost && f.Lost != "" && !f.said(f.Lost) {
		// A lost claim's line waits in the file until a point gives it.
		if r.say(f, f.Lost, t.addr()); f.said(f.Lost) {
			writeClaim(t.claim, f)
		}
	}
	c.advance(ctx, t, f, r)
}

// startsLater reports a claim file that shows this session's start did
// not arrive while nobody else uses the name, so a prompt or the end of a
// turn does what the start does: no file, or a file in ending, another
// session's or this session's own (a resume whose start did not arrive).
// Any other file of another session, its client process gone included, and
// a file that cannot be read, are left to a start: a gone process proves
// nothing about a holder that resumed under a new one and has not yet
// written it (return 4 of #504).
func startsLater(f *claimFile, err error) bool {
	switch {
	case err != nil:
		return false
	case f == nil:
		return true
	}
	return f.State == stateEnding
}

// claim sends the claim of f's session and records its outcome in the
// claim file. It returns the line to give, once per session for each.
func (c *Channel) claim(ctx context.Context, t *target, f *claimFile, r *pointRun) {
	if p := t.hubProblem(); p != "" {
		c.lose(t, f, p, r)
		return
	}
	key, err := msgstore.ReadHubKey(t.b.KeyFile, t.b.Name, t.b.Base)
	if err != nil {
		c.lose(t, f, "key_file", r)
		return
	}
	takeOver := false
	if len(f.TakeOverFrom) > 0 {
		a := c.call(ctx, t, http.MethodGet, hubPath(t.b.Name, ""), nil)
		switch {
		case a.none:
			return // still wanted: the next point reads the holder again
		case a.old:
			c.noChannel(t, f, r)
			return
		case a.code != "":
			c.lose(t, f, a.code, r)
			return
		}
		var n msgstore.Name
		if json.Unmarshal(a.body, &n) != nil {
			return
		}
		takeOver = n.Holder != "" && slices.Contains(f.TakeOverFrom, n.Holder)
		if !takeOver {
			// The hub's holder is none of them: their claims are settled.
			f.TakeOverFrom = nil
		}
	}
	a := c.call(ctx, t, http.MethodPost, hubPath(t.b.Name, "/claim"), map[string]any{"key": key, "session": f.Session, "take_over": takeOver})
	switch {
	case a.none:
		writeClaim(t.claim, f)
		return
	case a.old:
		c.noChannel(t, f, r)
		return
	case a.code == "key" && len(msgstore.PendingHubKeys(t.b.KeyFile, t.b.Name, t.b.Base)) > 0:
		c.lose(t, f, keyPendingCode, r)
		return
	case a.code != "":
		c.lose(t, f, a.code, r)
		return
	}
	var n msgstore.Name
	if json.Unmarshal(a.body, &n) != nil || !strings.HasPrefix(n.Handle, msgstore.HandlePrefix) {
		return // an answer without a handle is no answer: still wanted
	}
	f.State, f.Handle, f.TakeOverFrom, f.Lost = stateHeld, n.Handle, nil, ""
	if err := writeClaim(t.claim, f); err != nil {
		c.log.Warn("hub claim file not written", "name", t.addr())
		return
	}
	c.log.Info("hub name claimed", "name", t.addr(), "taken_over", takeOver)
}

// lose records a claim the hub refused (or one that cannot be sent) and
// gives its line once; where the point does not show it, or it does not
// fit, the line waits in the file for a later point (later). The take-over
// list stays: the refusal settles none of it.
func (c *Channel) lose(t *target, f *claimFile, code string, r *pointRun) {
	f.State, f.Handle, f.Lost = stateLost, "", code
	r.say(f, code, t.addr())
	c.log.Info("hub name not claimed", "name", t.addr(), "code", safeCode(code))
	if err := writeClaim(t.claim, f); err != nil {
		c.log.Warn("hub claim file not written", "name", t.addr())
	}
}

// noChannel records a hub of a release without the hub channel: the
// session's later points call it no more. The line is given once.
func (c *Channel) noChannel(t *target, f *claimFile, r *pointRun) {
	f.NoChannelAt = time.Now().UTC().Format(time.RFC3339)
	c.lose(t, f, "no_channel", r)
}

// releasedCode is the code end gives a release the hub granted, for
// proves.
const releasedCode = "released"

// The hub calls whose answers can prove that a session holds nothing.
const (
	callClaim   = "claim"
	callRelease = "release"
)

// proves says whether the hub's answer code to a session's own call
// proves that the session holds nothing on the hub. It follows from where
// the hub gives each refusal relative to its check of the holder
// (msgstore.HubClaim, HubRelease):
//   - a claim: held, given only after the owner and the key were right,
//     and disabled, because a disable ends the claim in the same write;
//   - a release: the release granted, and not_holder.
//
// Nothing else proves it: not_found (the hub answers it for any name the
// caller may not see, before the holder), key (before the holder), a tool
// call's not_holder (the handle is not valid, which says nothing of the
// holder), a refused token, any other refusal, or no answer. A lost
// claim's code is read as a claim's answer: of the codes a tool call
// records, only disabled is one of them, and it holds the same there.
func proves(call, code string) bool {
	switch call {
	case callClaim:
		return code == "held" || code == "disabled"
	case callRelease:
		return code == releasedCode || code == "not_holder"
	}
	return false
}

// end releases the session's claim at its end (C5, R3): it writes ending
// before it sends, and removes the file only when the hub's answer proved
// the session holds nothing and no earlier session's claim may still
// stand. Otherwise the file stays, and the next start takes over whatever
// is left.
func (c *Channel) end(ctx context.Context, t *target, session string) {
	f, err := readClaim(t.claim)
	if err != nil || f == nil || f.Session != session {
		return
	}
	if f.Fetch.pending() {
		// A release would end the claim the pending fetch was made under,
		// and with it the fetch's repeat: the next start repeats it.
		f.State = stateEnding
		writeClaim(t.claim, f)
		return
	}
	settled := len(f.TakeOverFrom) == 0
	if f.State == stateLost && proves(callClaim, f.Lost) {
		// The hub already said this session holds nothing.
		if settled {
			os.Remove(t.claim)
		} else {
			f.State = stateEnding
			writeClaim(t.claim, f)
		}
		return
	}
	// Any other claim, a lost one whose refusal proved nothing included,
	// is released: the token or the hub may work again by now.
	f.State = stateEnding
	if writeClaim(t.claim, f) != nil || t.hubProblem() != "" {
		return
	}
	key, err := msgstore.ReadHubKey(t.b.KeyFile, t.b.Name, t.b.Base)
	if err != nil {
		return
	}
	a := c.call(ctx, t, http.MethodPost, hubPath(t.b.Name, "/release"), map[string]any{"key": key, "session": session})
	if a.none || a.old {
		return
	}
	code := a.code
	if code == "" {
		code = releasedCode
	}
	if !proves(callRelease, code) {
		return
	}
	c.log.Info("hub name released", "name", t.addr())
	if settled {
		os.Remove(t.claim)
	}
}

// keyPendingCode is the hub's key refusal of a claim while a key command's
// temporary file beside the key file holds this name's key: the command
// stopped after the hub took that key and before its rename (or it runs
// now), so the key file holds an earlier key. A tool reports it as key.
const keyPendingCode = "key_pending"

// safeCode is a refusal's code as a log line or a text carries it: one of
// the hub's identifiers, never its text.
func safeCode(code string) string {
	if code == "" || len(code) > 32 || carriesPrefix(code) {
		return "refused"
	}
	for _, r := range code {
		if !(r >= 'a' && r <= 'z' || r == '_') {
			return "refused"
		}
	}
	return code
}

// lineFor is the one line for a session whose hub name is not claimed, by
// its cause. It names the commands that help, never a path, a key or a
// token.
func lineFor(code, addr string) string {
	why := ""
	switch code {
	case "unreadable":
		why = fmt.Sprintf("the claim file of %s could not be read, so it was replaced; a claim it recorded is not known", addr)
		return "aimem: " + why + "."
	case "binding":
		why = "this checkout's hub name binding cannot be read: bind it again with `aimem names bind hub:NAME`"
	case "held":
		why = fmt.Sprintf("%s is held by another session. If no session should hold it, its owner ends the claim with `aimem names hub key %s` on this machine, and the next start claims it", addr, strings.TrimPrefix(addr, "hub:"))
	case "not_holder":
		why = fmt.Sprintf("this session no longer holds %s; the next session start claims it", addr)
	case "disabled":
		why = fmt.Sprintf("%s is disabled on the hub; the hub's administrator enables it", addr)
	case keyPendingCode:
		why = fmt.Sprintf("a key command for %s did not finish after the hub took its new key (or is running now), so the key file holds the earlier key: its owner runs `aimem names hub key %s` again", addr, strings.TrimPrefix(addr, "hub:"))
	case "key", "key_file":
		why = fmt.Sprintf("the key of %s is refused or its key file cannot be used: its owner sets a new one with `aimem names hub key %s`", addr, strings.TrimPrefix(addr, "hub:"))
	case "not_found":
		why = fmt.Sprintf("%s is not registered on the hub for this machine's hub user", addr)
	case "credential_refused":
		why = "the hub user token stored for this hub is refused: store a valid one with `aimem hub task-token`"
	case "token_missing":
		why = "no hub user token is stored for the bound hub: store one with `aimem hub task-token`"
	case "hub_entry":
		why = "the hub this checkout is bound to is no longer configured (`aimem hub list`): bind the checkout again with `aimem names bind hub:NAME`"
	case "hub_moved":
		why = "the bound hub's entry now names another address: bind the checkout again with `aimem names bind hub:NAME`"
	case "tls_required":
		why = "the hub's address must be an https URL the hub itself serves (`aimem hub list`)"
	case "hub_trust":
		why = "the CA file or pin of the bound hub's entry cannot be loaded (`aimem hub list` shows each entry's trust)"
	case "no_channel":
		why = "this hub's release has no hub channel: its administrator upgrades it"
	default:
		why = fmt.Sprintf("the hub refused the claim of %s (%s)", addr, safeCode(code))
	}
	return "aimem: this session gets no messages through the hub: " + why + "."
}
