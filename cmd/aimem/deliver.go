package main

// aimem deliver: the hook that puts a session's waiting messages into its
// context (docs/DESIGN-agent-messaging.md, section 5). Claude Code's and
// Codex's hooks run it at the session's start, at each new prompt and at
// the end of each turn, with the same input and output forms;
// it reads the hook's input, asks the local service once, and prints what
// the service answers. It never blocks a session: where the service does
// not answer in time, or is not running, it prints nothing.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"

	"aimem/internal/adapter"
	"aimem/internal/msgstore"
	"aimem/internal/teamsession"
	"aimem/internal/waitstate"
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
}

func deliverCmd(args []string) error {
	if len(args) > 0 {
		return fmt.Errorf("deliver takes no arguments: it reads the client's hook input")
	}
	dir, err := os.Getwd()
	if err != nil {
		return err
	}
	if teamsession.Active() {
		return nil // messages are not offered in a team conversation
	}
	return runDeliver(deliverEnv{
		call: namesSocket, root: stateRoot(), dir: dir, getenv: os.Getenv,
		in: os.Stdin, out: os.Stdout, deadline: adapter.HookDeadline(),
	})
}

// deliverMargin is the time the hook keeps after the service's commit to
// read the answer and print it.
const deliverMargin = 500 * time.Millisecond

// hookPoints maps the client's hook events to the points of delivery.
var hookPoints = map[string]string{
	"SessionStart":     msgstore.PointStart,
	"UserPromptSubmit": msgstore.PointPrompt,
	"Stop":             msgstore.PointStop,
}

// runDeliver prints nothing, one line, or the delivery. Its errors are
// never the session's: every failure is silence.
func runDeliver(env deliverEnv) error {
	raw, err := io.ReadAll(io.LimitReader(env.in, 1<<20))
	if err != nil {
		return nil
	}
	var in hookInput
	if json.Unmarshal(raw, &in) != nil || in.Session == "" {
		return nil
	}
	point, ok := hookPoints[in.Event]
	if !ok {
		return nil
	}
	// The checkout whose name the session uses: the project directory the
	// client gives its hooks, as the MCP server's working directory is.
	// The input's cwd follows the session's shell, so it is the fallback.
	pd := env.getenv("CLAUDE_PROJECT_DIR")
	if pd != "" {
		env.dir = pd
	} else if in.Cwd != "" {
		env.dir = in.Cwd
	}
	// Only Claude Code gives CLAUDE_PROJECT_DIR, and only Claude Code has
	// the waiter that reads the turn.
	claude := pd != ""
	if claude {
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
	text, refuse := deliverText(env, in.Session, point, turn)
	if text == "" {
		return nil
	}
	if point == msgstore.PointStop {
		if !refuse {
			return nil
		}
		if claude {
			// The refused end goes on as a turn: no waiter may wake it.
			setTurn(env, in.Session, waitstate.Running)
		}
		return json.NewEncoder(env.out).Encode(map[string]any{"decision": "block", "reason": text})
	}
	return json.NewEncoder(env.out).Encode(map[string]any{
		"hookSpecificOutput": map[string]any{
			"hookEventName":     in.Event,
			"additionalContext": text,
		},
	})
}

// deliverText is what the hook puts in, within the hook's deadline: the
// delivery, one line on why there is none, or "".
func deliverText(env deliverEnv, session, point, turn string) (string, bool) {
	type answer struct {
		text   string
		refuse bool
	}
	done := make(chan answer, 1)
	go func() {
		t, r := deliverAsk(env, session, point, turn)
		done <- answer{t, r}
	}()
	wait := time.Until(env.deadline)
	if wait <= 0 {
		return "", false
	}
	select {
	case a := <-done:
		return a.text, a.refuse
	case <-time.After(wait):
		return "", false
	}
}

func deliverAsk(env deliverEnv, session, point, turn string) (string, bool) {
	id, err := msgstore.Resolve(env.root, env.dir, "", "", env.getenv)
	if errors.Is(err, msgstore.ErrNoName) {
		return "", false // the checkout configures no name: messaging is not used here
	}
	if err != nil {
		// AIMEM_NAME or the checkout's binding cannot be read. The reason
		// carries paths and values from outside the service; the line
		// carries none of them.
		return noMessages(point, "this checkout's name (AIMEM_NAME or its name binding) cannot be read. "+helpLine), false
	}
	if msgstore.ValidSession(session) != nil {
		return noMessages(point, "the client gave this session an id that aimem does not accept, so it cannot hold a name. "+helpLine), false
	}
	if point == msgstore.PointStart {
		if line, ok := claimAtStart(env, id, session); !ok {
			return line, false
		}
	}
	// The service commits only before this time, so an answer the hook
	// would no longer wait for sets no status.
	commitBy := env.deadline.Add(-deliverMargin).UTC().Format(time.RFC3339Nano)
	req := map[string]any{"name": id.Name, "session": session, "point": point, "deadline": commitBy}
	if turn != "" {
		// Only when set: a service older than the field refuses it.
		req["turn"] = turn
	}
	code, data, err := env.call(http.MethodPost, "/v1/messages/deliver", req)
	if err != nil {
		return "", false // the service is not running: fail open
	}
	if code < 200 || code > 299 {
		e, ok := refusalOf(data)
		if !ok || code == http.StatusNotFound {
			return "", false // an older service without delivery
		}
		if e.Code == "not_holder" {
			return advise(env, id, point), false
		}
		return noMessages(point, refusedLine(e.Code)), false
	}
	var d msgstore.Delivery
	if json.Unmarshal(data, &d) != nil {
		return "", false
	}
	return d.Text, d.Refuse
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
	code, data, err := env.call(http.MethodPost, namePath(id.Name, "/claim"), map[string]any{
		"key": key, "session": session, "take_over": false,
	})
	if err != nil {
		return "", false // the service is not running: no claim, nothing printed
	}
	if code >= 200 && code <= 299 {
		return "", true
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

// advise is the line for a session the service says does not act as the
// name, from the name's record: the hook never repeats the service's text,
// and a prompt never claims.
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
// there would refuse the stop.
func noMessages(point, why string) string {
	if point == msgstore.PointStop {
		return ""
	}
	return "aimem: this session gets no messages from other agents: " + why
}
