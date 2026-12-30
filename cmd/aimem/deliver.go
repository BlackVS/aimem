package main

// aimem deliver: the hook that puts a session's waiting messages into its
// context (docs/DESIGN-agent-messaging.md, section 5). Claude Code's and
// Codex's hooks run it at the session's start, at each new prompt, after
// tool calls and at the end of each turn, with the same input and output forms;
// it reads the hook's input, asks the local service once, and prints what
// the service answers. It never blocks a session: where the service does
// not answer in time, or is not running, it prints nothing. Claude Code's
// SessionEnd runs it too, where it releases the session's claim of the
// name and prints nothing.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"
	"unicode/utf8"

	"aimem/internal/adapter"
	"aimem/internal/msgstore"
	"aimem/internal/procid"
	"aimem/internal/teamsession"
)

// hookInput is the part of a Claude Code or Codex hook's input the
// delivery reads. Codex gives no CLAUDE_PROJECT_DIR, so its cwd decides.
// AimemPoint is the OpenCode plugin's own label of its ask: "prompt" at
// the person's prompt (also when asked as a start), "context" before a
// model request of a turn already begun.
type hookInput struct {
	Event          string `json:"hook_event_name"`
	Session        string `json:"session_id"`
	Cwd            string `json:"cwd"`
	StopHookActive bool   `json:"stop_hook_active"`
	AimemPoint     string `json:"aimem_point"`
	Source         string `json:"source"`
	// Agent is set on a subagent's tool call, whose session id is its
	// parent's.
	Agent json.RawMessage `json:"agent_id"`
	// TranscriptPath is the session's transcript; Codex keeps it under its
	// home, which locates Codex's control socket for its waiter.
	TranscriptPath string `json:"transcript_path"`
}

// folder is the checkout whose name the session uses: the project directory
// the client gives its hooks, as the MCP server's working directory is.
// The input's cwd follows the session's shell, so it is the fallback; dir,
// the hook's own directory, is the last. The delivery and the start's role
// (startFolder) both take it from here.
func (in hookInput) folder(dir string, getenv func(string) string) string {
	if pd := getenv("CLAUDE_PROJECT_DIR"); pd != "" {
		return pd
	}
	if in.Cwd != "" {
		return in.Cwd
	}
	return dir
}

// deliverEnv is what the delivery reads from its surroundings, so a test
// runs it against a real service with its own root and directory.
type deliverEnv struct {
	call     operatorCall
	root     string
	dir      string
	getenv   func(string) string
	in       io.Reader
	out      io.Writer
	deadline time.Time
	// releaseBy is when the release at a session's end stops waiting for
	// the service: the client kills a SessionEnd hook soon (1.25 to 1.5 s
	// after its start, seen on Claude Code 2.1.337).
	releaseBy time.Time
	// client finds the client process that ran the hook, for the claim's
	// record.
	client func() (procid.Process, bool)
	// host names the program of the nearest ancestor that is not a shell:
	// `codex` for a hook of Codex. nil: unknown.
	host func() string
	// team: a team conversation, which uses the hub channel only: no
	// local delivery, no local claim, and no turn marks, which only a
	// waiter reads.
	team bool
}

// releaseBudget is the release's whole time from the hook's start,
// connect included.
const releaseBudget = time.Second

func deliverCmd(args []string) error {
	if len(args) > 0 {
		return fmt.Errorf("deliver takes no arguments: it reads the client's hook input")
	}
	dir, err := os.Getwd()
	if err != nil {
		return err
	}
	env := deliverEnv{
		dir: dir, getenv: os.Getenv,
		in: os.Stdin, out: os.Stdout, deadline: adapter.HookDeadline(),
		releaseBy: adapter.HookDeadline().Add(releaseBudget - adapter.HookBudget),
		client:    procid.Client,
		host:      func() string { _, name, _ := procid.Host(); return name },
	}
	if teamsession.Active() {
		team, ok := teamDeliverEnv(env)
		if !ok {
			return nil // no home's state root, or another socket: nothing
		}
		return runDeliver(team)
	}
	env.call, env.root = namesSocket, stateRoot()
	return runDeliver(env)
}

// teamDeliverEnv is a team conversation's delivery: only the home's hub
// name, under the home's state root and through the home's local service
// (teamsession.HubChannel), never another root's; false without them.
func teamDeliverEnv(env deliverEnv) (deliverEnv, bool) {
	root, sock, err := teamsession.HubChannel(env.getenv)
	if err != nil {
		return env, false
	}
	hub := socketClient(sock)
	env.call = func(method, path string, body any) (int, []byte, error) {
		return socketRequestOn(hub, method, path, body, 0)
	}
	env.root, env.team = root, true
	return env, true
}

// deliverMargin is the time the hook keeps after the service's commit to
// read the answer and print it.
const deliverMargin = 500 * time.Millisecond

// hookPoints maps the client's hook events to the points of delivery.
var hookPoints = map[string]string{
	"SessionStart":     msgstore.PointStart,
	"UserPromptSubmit": msgstore.PointPrompt,
	"Stop":             msgstore.PointStop,
	"PostToolBatch":    msgstore.PointStep, // Claude Code
	"PostToolUse":      msgstore.PointStep, // Codex
}

// stepBudget is a step's time from the hook's start: it runs after every
// tool call, so a service that hangs costs a turn this much each time. It
// does not bound the read of the hook's input.
const stepBudget = time.Second

// runDeliver prints nothing, one line, or the delivery. Its errors are
// never the session's: every failure is silence.
func runDeliver(env deliverEnv) error {
	// Decode returns once the JSON value is complete: a client can hold the
	// pipe open after it.
	var in hookInput
	if json.NewDecoder(io.LimitReader(env.in, 1<<20)).Decode(&in) != nil || in.Session == "" {
		return nil
	}
	point, ok := hookPoints[in.Event]
	if !ok && in.Event != "SessionEnd" {
		return nil
	}
	pd := env.getenv("CLAUDE_PROJECT_DIR")
	env.dir = in.folder(env.dir, env.getenv)
	if in.Event == "SessionEnd" {
		hub := hubAtPoint(env, hubAsk{session: in.Session, point: hubPointEnd, by: env.releaseBy, wait: env.releaseBy})
		if !env.team {
			releaseAtEnd(env, in.Session)
		}
		<-hub
		return nil
	}
	if point == msgstore.PointStep {
		return stepDeliver(env, in)
	}
	// The clients whose waiter reads the turn: Claude Code, the only one
	// that gives CLAUDE_PROJECT_DIR, and Codex, whose hooks run under its
	// app server (no Codex variable reaches a hook: the lab, app server
	// 0.174.0). OpenCode's plugin keeps no turn state.
	marks := !env.team && (pd != "" || env.host != nil && env.host() == "codex")
	if marks {
		markTurn(env, in, point)
	}
	if point == msgstore.PointStop && in.StopHookActive {
		// The end of a turn already refused once goes on: a turn is
		// refused at most once.
		return nil
	}
	turn := ""
	if point != msgstore.PointStop && (in.AimemPoint == msgstore.TurnPrompt || in.AimemPoint == msgstore.TurnContext) {
		turn = in.AimemPoint
	}
	left := newStartWait(env, in)
	var text string
	var refuse bool
	var asked time.Time
	if !env.team {
		text, refuse, asked = deliverText(env, in.Session, point, turn, turnMark(in, point, marks), left)
	}
	// The hub channel after the local delivery, so its fetch knows the room
	// the local text leaves in the one output. It settles nothing after
	// the commit time, and the hook waits for it to its own deadline.
	began := stampNow()
	var hubAsked time.Time
	h := <-hubAtPoint(env, hubAsk{session: in.Session, point: point, turn: turn, before: text, left: left,
		by: env.deadline.Add(-deliverMargin), wait: env.deadline})
	if h.Text != "" {
		hubAsked = began
		if text != "" {
			text += "\n\n"
		}
		text += h.Text
		refuse = refuse || h.Refuse
	}
	if h.Line != "" && point != msgstore.PointStop {
		// The claim's line after the deliveries; none at the end of a
		// turn, where it would refuse the stop: the service gives it at
		// the next prompt.
		if text != "" {
			text += "\n\n"
		}
		text += h.Line
	}
	blocked := point == msgstore.PointStop && text != "" && refuse
	if marks {
		// Before the hook answers: when the asking began, and at a refused
		// end that the turn goes on, so no waiter wakes it.
		markAsked(env, in.Session, asked, hubAsked, blocked)
	}
	if text == "" {
		return nil
	}
	if point == msgstore.PointStop {
		if !refuse {
			return nil
		}
		return json.NewEncoder(env.out).Encode(map[string]any{"decision": "block", "reason": text})
	}
	return printContext(env, in, text)
}

func printContext(env deliverEnv, in hookInput, text string) error {
	return json.NewEncoder(env.out).Encode(map[string]any{
		"hookSpecificOutput": map[string]any{
			"hookEventName":     in.Event,
			"additionalContext": text,
		},
	})
}

// stepDeliver gives the critical messages that wait for the session's local
// name, after a tool call. It has nothing else to say: no reason why there
// is none, no claim, no turn mark, and it never asks the hub, whose channel
// takes no critical message. A subagent's call gives nothing, since the
// text would go into the subagent's context and count as read.
func stepDeliver(env deliverEnv, in hookInput) error {
	if env.team || in.subagent() {
		return nil
	}
	env.deadline = env.deadline.Add(stepBudget - adapter.HookBudget)
	text, _, _ := deliverText(env, in.Session, msgstore.PointStep, "", "", startWait{})
	if text == "" {
		return nil
	}
	return printContext(env, in, text)
}

func (in hookInput) subagent() bool {
	switch string(in.Agent) {
	case "", "null", `""`:
		return false
	}
	return true
}

// hubPointEnd is the hub channel's point at a session's end.
const hubPointEnd = "end"

// hubAsk is one ask of the hub channel: by is when the service stops,
// wait when the hook stops waiting for its answer. before is the text the
// hook puts before the hub's, left the start's decision to leave messages
// to the waiter.
type hubAsk struct {
	session, point, turn, before string
	left                         startWait
	by, wait                     time.Time
}

// hubAtPoint asks the local service's hub channel at a point of the
// session, when the checkout is bound to a hub name: it claims the name at
// the start, fetches its messages at each delivery point, completes a
// claim that got no answer at a later point, and releases it at the end.
// The service reads the binding, the key and the token; the hook names
// only the checkout and the session. The channel gives the answer, or the
// empty one once ask.wait has passed.
func hubAtPoint(env deliverEnv, ask hubAsk) <-chan msgstore.HubPointAnswer {
	out := make(chan msgstore.HubPointAnswer, 1)
	dir, err := filepath.Abs(env.dir)
	if err != nil || msgstore.ValidSession(ask.session) != nil {
		out <- msgstore.HubPointAnswer{}
		return out
	}
	b, err := msgstore.FindHubBinding(env.root, dir)
	if err == nil && b == nil {
		out <- msgstore.HubPointAnswer{} // no hub name here: nothing to ask
		return out
	}
	req := map[string]any{"checkout": dir, "session": ask.session, "deadline": ask.by.UTC().Format(time.RFC3339Nano)}
	// The client's process at every point: a later point may do what a
	// start that did not arrive does, and its file then names the process
	// a later session's start checks.
	if env.client != nil {
		if p, ok := env.client(); ok {
			req["pid"] = p.PID
		}
	}
	if ask.turn != "" {
		req["turn"] = ask.turn
	}
	if ask.before != "" {
		req["before_runes"] = utf8.RuneCountInString(ask.before)
		req["before_bytes"] = len(ask.before)
	}
	done := make(chan msgstore.HubPointAnswer, 1)
	go func() {
		if b != nil && ask.left.leaves(func() bool { return hubWakeOn(env, b) }) {
			req["claim_only"] = true
		}
		code, data, err := env.call(http.MethodPost, "/v1/hub-channel/points/"+ask.point, req)
		if _, sent := req["claim_only"]; sent && err == nil && code == http.StatusBadRequest {
			// A service older than the field refuses it as unknown: the
			// start fetches, as that service knows it.
			delete(req, "claim_only")
			code, data, err = env.call(http.MethodPost, "/v1/hub-channel/points/"+ask.point, req)
		}
		var a msgstore.HubPointAnswer
		if err != nil || code != http.StatusOK || json.Unmarshal(data, &a) != nil {
			done <- msgstore.HubPointAnswer{} // an older service, or none running: nothing
			return
		}
		done <- a
	}()
	go func() {
		wait := time.Until(ask.wait)
		if wait <= 0 {
			out <- msgstore.HubPointAnswer{}
			return
		}
		select {
		case a := <-done:
			out <- a
		case <-time.After(wait):
			out <- msgstore.HubPointAnswer{}
		}
	}()
	return out
}

// turnMark is what a delivery point says of the session's turn, for the
// service's reading of it (docs/MESSAGES.md, "Waking an idle session"). For
// Claude Code and Codex (marks) it is what markTurn writes into the
// waiter's own state; for OpenCode's plugin, whose asks are labelled, a
// prompt or a context ask begins or goes on with a turn. Every stop ends
// one; a stop that refuses the end, the service leaves unmarked. Anything
// else says nothing.
func turnMark(in hookInput, point string, marks bool) string {
	labelled := in.AimemPoint == msgstore.TurnPrompt || in.AimemPoint == msgstore.TurnContext
	switch {
	case point == msgstore.PointStop:
		return msgstore.MarkIdle
	case labelled:
		return msgstore.MarkRunning
	case !marks:
		return ""
	case point == msgstore.PointPrompt:
		return msgstore.MarkRunning
	case point == msgstore.PointStart && in.Source != "compact":
		return msgstore.MarkIdle
	}
	return ""
}

// deliverText is what the hook puts in, within the hook's deadline: the
// delivery, one line on why there is none, or "". asked is when the
// asking that the service answered began, zero when none was answered in
// time.
func deliverText(env deliverEnv, session, point, turn, mark string, left startWait) (string, bool, time.Time) {
	type answer struct {
		text   string
		refuse bool
		asked  time.Time
	}
	done := make(chan answer, 1)
	go func() {
		t, r, at := deliverAsk(env, session, point, turn, mark, left)
		done <- answer{t, r, at}
	}()
	wait := time.Until(env.deadline)
	if wait <= 0 {
		return "", false, time.Time{}
	}
	select {
	case a := <-done:
		return a.text, a.refuse, a.asked
	case <-time.After(wait):
		return "", false, time.Time{}
	}
}

func deliverAsk(env deliverEnv, session, point, turn, mark string, left startWait) (string, bool, time.Time) {
	id, err := msgstore.Resolve(env.root, env.dir, "", "", env.getenv)
	if errors.Is(err, msgstore.ErrNoName) {
		return "", false, time.Time{} // the checkout configures no name: messaging is not used here
	}
	if err != nil {
		// AIMEM_NAME or the checkout's binding cannot be read. The reason
		// carries paths and values from outside the service; the line
		// carries none of them.
		return noMessages(point, "this checkout's name (AIMEM_NAME or its name binding) cannot be read. "+helpLine), false, time.Time{}
	}
	if msgstore.ValidSession(session) != nil {
		return noMessages(point, "the client gave this session an id that aimem does not accept, so it cannot hold a name. "+helpLine), false, time.Time{}
	}
	if point == msgstore.PointStart {
		if line, ok := claimAtStart(env, id, session); !ok {
			return line, false, time.Time{}
		}
		if left.leaves(func() bool { return localWakeOn(env, id.Name) }) {
			return "", false, time.Time{} // the woken turn or the first prompt gives them
		}
	}
	return deliverLocal(env, id, session, point, turn, mark, false)
}

// deliverLocal asks the service for the local name's messages. A prompt
// that does not hold the name claims it once from a session its own client
// has left, and asks again.
func deliverLocal(env deliverEnv, id msgstore.Identity, session, point, turn, mark string, again bool) (string, bool, time.Time) {
	// The service commits only before this time, so an answer the hook
	// would no longer wait for sets no status.
	commitBy := env.deadline.Add(-deliverMargin).UTC().Format(time.RFC3339Nano)
	req := map[string]any{"name": id.Name, "session": session, "point": point, "deadline": commitBy}
	if turn != "" {
		// Only when set: a service older than the field refuses it.
		req["turn"] = turn
	}
	if mark != "" {
		req["mark"] = mark
	}
	began := stampNow()
	code, data, err := env.call(http.MethodPost, "/v1/messages/deliver", req)
	if err != nil {
		return "", false, time.Time{} // the service is not running: fail open
	}
	if code < 200 || code > 299 {
		e, ok := refusalOf(data)
		if !ok || code == http.StatusNotFound {
			return "", false, time.Time{} // an older service without delivery
		}
		if point == msgstore.PointStep {
			return "", false, time.Time{} // no second request for the reason; an older service does not know the point
		}
		if e.Code == "not_holder" {
			if point == msgstore.PointPrompt && !again && claimInClient(env, id, session) {
				return deliverLocal(env, id, session, point, turn, mark, true)
			}
			return advise(env, id, point), false, time.Time{}
		}
		return noMessages(point, refusedLine(e.Code)), false, time.Time{}
	}
	var d msgstore.Delivery
	if json.Unmarshal(data, &d) != nil {
		return "", false, time.Time{}
	}
	if d.Text == "" {
		// Nothing given: an empty answer may be a delivery the service
		// rolled back at its deadline, so it records no asking (EB5).
		return "", d.Refuse, time.Time{}
	}
	return d.Text, d.Refuse, began
}

type refusal struct {
	Error string `json:"error"`
	Code  string `json:"code"`
}

func refusalOf(data []byte) (refusal, bool) {
	var e refusal
	if json.Unmarshal(data, &e) != nil || e.Error == "" {
		return refusal{}, false
	}
	return e, true
}

// refusedLine is the line for a refusal the hook has no advice for. It
// carries the refusal's code only when the code is one of the service's
// identifiers, never the service's text.
func refusedLine(code string) string {
	for _, r := range code {
		if !(r >= 'a' && r <= 'z' || r == '_') {
			code = ""
			break
		}
	}
	if code == "" || len(code) > 32 {
		return "the local service refused this session's request. " + helpLine
	}
	return "the local service refused this session's request (" + code + "). " + helpLine
}

// helpLine ends every line for a session that cannot use its name. It is
// the one command the hook names: it runs as printed and writes nothing.
// The hook names no command that writes, replaces or claims: which one is
// safe depends on whose key a file holds, which the hook cannot know.
const helpLine = "`aimem names help` lists the commands that register, bind and claim a name"

// releaseAtEnd ends this session's claim of the checkout's name at the
// session's end, so the next session in the checkout claims it at its
// start. It prints nothing and waits for the service until releaseBy at
// most: a request the client kills meanwhile has released the name or
// left it held, both of which are safe. The service releases only a claim
// this session id holds.
func releaseAtEnd(env deliverEnv, session string) {
	if msgstore.ValidSession(session) != nil {
		return
	}
	id, err := msgstore.Resolve(env.root, env.dir, "", "", env.getenv)
	if err != nil {
		return
	}
	key, err := msgstore.ReadKey(id.KeyFile)
	if err != nil {
		return
	}
	// Reads that took the whole budget send nothing: a request begun so
	// late would be killed with the client in any case.
	wait := time.Until(env.releaseBy)
	if wait <= 0 {
		return
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		env.call(http.MethodPost, namePath(id.Name, "/release"), map[string]any{"key": key, "session": session})
	}()
	select {
	case <-done:
	case <-time.After(wait):
	}
}

// claimAtStart claims the checkout's name for this session, never taking
// it from another session. A session that holds it already changes
// nothing. When the claim is refused it gives the one line to print.
func claimAtStart(env deliverEnv, id msgstore.Identity, session string) (string, bool) {
	key, err := msgstore.ReadKey(id.KeyFile)
	if err != nil {
		n, found, ok := nameRecord(env, id.Name)
		switch {
		case !ok:
			return "", false // the service is not running: no claim, nothing printed
		case !found:
			return notRegistered(id, msgstore.PointStart), false
		case n.State != "active":
			// as the claim decides: the state before the key
			return noMessages(msgstore.PointStart, disabledLine(id)), false
		}
		return noMessages(msgstore.PointStart, fmt.Sprintf("the name %s cannot be claimed: %s. %s",
			msgstore.Address(id.Name), keyFileState(id), helpLine)), false
	}
	req := map[string]any{"key": key, "session": session, "take_over": false}
	if env.client != nil {
		// The client's process, which the service records so that a later
		// session can take the name once this one's client is gone.
		if p, ok := env.client(); ok {
			req["pid"] = p.PID
		}
	}
	code, data, err := env.call(http.MethodPost, namePath(id.Name, "/claim"), req)
	if _, sent := req["pid"]; sent && err == nil && code == http.StatusBadRequest {
		// A service older than the field refuses it as unknown (it runs
		// until restarted after an upgrade): the claim as it knows it.
		delete(req, "pid")
		code, data, err = env.call(http.MethodPost, namePath(id.Name, "/claim"), req)
	}
	if err != nil {
		return "", false // the service is not running: no claim, nothing printed
	}
	if code >= 200 && code <= 299 {
		var n msgstore.Name
		return "", json.Unmarshal(data, &n) != nil || !n.InClient
	}
	e, ok := refusalOf(data)
	if !ok {
		return "", false
	}
	switch e.Code {
	case "held":
		return noMessages(msgstore.PointStart, fmt.Sprintf("the name %s is held by another session. %s",
			msgstore.Address(id.Name), helpLine)), false
	case "key":
		n, found, ok := nameRecord(env, id.Name)
		why := "the key in this checkout's key file is not the name's"
		if ok && found && !n.HasKey {
			why = "the name's key was revoked"
		}
		return noMessages(msgstore.PointStart, fmt.Sprintf("the name %s cannot be claimed: %s. %s",
			msgstore.Address(id.Name), why, helpLine)), false
	case "not_found":
		return notRegistered(id, msgstore.PointStart), false
	case "disabled":
		return noMessages(msgstore.PointStart, disabledLine(id)), false
	}
	return noMessages(msgstore.PointStart, refusedLine(e.Code)), false
}

// claimInClient claims the name for a session whose prompt found that it
// does not hold it, when its own client process ran the session that holds
// the name or released it last: that session's end, or this one's start, was
// lost or late. The service decides; one older than the field refuses it.
func claimInClient(env deliverEnv, id msgstore.Identity, session string) bool {
	if env.client == nil {
		return false
	}
	p, ok := env.client()
	if !ok {
		return false
	}
	key, err := msgstore.ReadKey(id.KeyFile)
	if err != nil {
		return false
	}
	code, _, err := env.call(http.MethodPost, namePath(id.Name, "/claim"),
		map[string]any{"key": key, "session": session, "pid": p.PID, "in_client": true})
	return err == nil && code >= 200 && code <= 299
}

// advise is the line for a session the service says does not act as the
// name, from the name's record: the hook never repeats the service's text.
func advise(env deliverEnv, id msgstore.Identity, point string) string {
	n, found, ok := nameRecord(env, id.Name)
	switch {
	case !ok:
		return ""
	case !found:
		return notRegistered(id, point)
	case n.State != "active":
		return noMessages(point, disabledLine(id))
	case !n.HasKey:
		return noMessages(point, fmt.Sprintf("the name %s cannot be claimed: the name's key was revoked. %s",
			msgstore.Address(id.Name), helpLine))
	case n.Holder == "":
		return noMessages(point, fmt.Sprintf("the name %s is not claimed by this session; a session start claims it or says why. %s",
			msgstore.Address(id.Name), helpLine))
	}
	return noMessages(point, fmt.Sprintf("the name %s is held by another session. %s", msgstore.Address(id.Name), helpLine))
}

// nameRecord reads the name's record from the local service: found is
// false when no such name is registered, ok false when the service did not
// answer.
func nameRecord(env deliverEnv, name string) (msgstore.Name, bool, bool) {
	code, data, err := env.call(http.MethodGet, namePath(name, ""), nil)
	if err != nil {
		return msgstore.Name{}, false, false
	}
	if code == http.StatusNotFound {
		return msgstore.Name{}, false, true
	}
	var n msgstore.Name
	if code < 200 || code > 299 || json.Unmarshal(data, &n) != nil {
		return msgstore.Name{}, false, false
	}
	return n, true, true
}

func notRegistered(id msgstore.Identity, point string) string {
	return noMessages(point, fmt.Sprintf("no name %s is registered on this machine. %s", msgstore.Address(id.Name), helpLine))
}

func disabledLine(id msgstore.Identity) string {
	return fmt.Sprintf("the name %s is disabled. %s", msgstore.Address(id.Name), helpLine)
}

// keyFileState says what is wrong with this checkout's key file, without
// its path.
func keyFileState(id msgstore.Identity) string {
	if _, err := os.Stat(id.KeyFile); errors.Is(err, os.ErrNotExist) {
		return "this checkout's key file does not exist"
	}
	return "this checkout's key file holds no key that aimem can use"
}

// noMessages is the one line for a session that gets no messages although
// its checkout configures a name. The end of a turn prints none: a line
// there would refuse the stop. Nor does a step, which would repeat it after
// every tool call.
func noMessages(point, why string) string {
	if point == msgstore.PointStop || point == msgstore.PointStep {
		return ""
	}
	return "aimem: this session gets no messages from other agents: " + why
}
