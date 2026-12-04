package main

// aimem deliver: the hook that puts a session's waiting messages into its
// context (docs/DESIGN-agent-messaging.md, section 5). Claude Code runs it
// at the session's start, at each new prompt and at the end of each turn;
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
	"strings"
	"time"

	"aimem/internal/adapter"
	"aimem/internal/msgstore"
	"aimem/internal/teamsession"
)

// hookInput is the part of a Claude Code hook's input the delivery reads.
type hookInput struct {
	Event          string `json:"hook_event_name"`
	Session        string `json:"session_id"`
	Cwd            string `json:"cwd"`
	StopHookActive bool   `json:"stop_hook_active"`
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
	if !ok || (point == msgstore.PointStop && in.StopHookActive) {
		// The end of a turn already refused once goes on: a turn is
		// refused at most once.
		return nil
	}
	// The checkout whose name the session uses: the project directory the
	// client gives its hooks, as the MCP server's working directory is.
	// The input's cwd follows the session's shell, so it is the fallback.
	if pd := env.getenv("CLAUDE_PROJECT_DIR"); pd != "" {
		env.dir = pd
	} else if in.Cwd != "" {
		env.dir = in.Cwd
	}
	text, refuse := deliverText(env, in.Session, point)
	if text == "" {
		return nil
	}
	if point == msgstore.PointStop {
		if !refuse {
			return nil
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
func deliverText(env deliverEnv, session, point string) (string, bool) {
	type answer struct {
		text   string
		refuse bool
	}
	done := make(chan answer, 1)
	go func() {
		t, r := deliverAsk(env, session, point)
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

func deliverAsk(env deliverEnv, session, point string) (string, bool) {
	id, err := msgstore.Resolve(env.root, env.dir, "", "", env.getenv)
	if errors.Is(err, msgstore.ErrNoName) {
		return "", false // the checkout configures no name: messaging is not used here
	}
	if err != nil {
		return noMessages(point, err.Error()), false
	}
	if point == msgstore.PointStart {
		if line, ok := claimAtStart(env, id, session); !ok {
			return line, false
		}
	}
	// The service commits only before this time, so an answer the hook
	// would no longer wait for sets no status.
	commitBy := env.deadline.Add(-deliverMargin).UTC().Format(time.RFC3339Nano)
	code, data, err := env.call(http.MethodPost, "/v1/messages/deliver", map[string]any{
		"name": id.Name, "session": session, "point": point, "deadline": commitBy,
	})
	if err != nil {
		return "", false // the service is not running: fail open
	}
	if code < 200 || code > 299 {
		var e struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(data, &e) != nil || e.Error == "" || code == http.StatusNotFound {
			return "", false // an older service without delivery
		}
		return noMessages(point, e.Error), false
	}
	var d msgstore.Delivery
	if json.Unmarshal(data, &d) != nil {
		return "", false
	}
	return d.Text, d.Refuse
}

// claimAtStart claims the checkout's name for this session, never taking
// it from another session. A session that holds it already changes
// nothing. When the claim is refused it gives the one line to print.
func claimAtStart(env deliverEnv, id msgstore.Identity, session string) (string, bool) {
	key, err := msgstore.ReadKey(id.KeyFile)
	if err != nil {
		why := fmt.Sprintf("the name %s cannot be claimed: %v", msgstore.Address(id.Name), err)
		if _, serr := os.Stat(id.KeyFile); errors.Is(serr, os.ErrNotExist) {
			why += ". " + reissueLine(env, id)
		}
		return noMessages(msgstore.PointStart, why), false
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
	var e struct {
		Error string `json:"error"`
		Code  string `json:"code"`
	}
	if json.Unmarshal(data, &e) != nil || e.Error == "" {
		return "", false
	}
	if e.Code == "held" {
		return noMessages(msgstore.PointStart, fmt.Sprintf(
			"the name %s is held by another session. To move it to this session, run `aimem names claim %s --session %s --take-over`",
			msgstore.Address(id.Name), id.Name, session)), false
	}
	if e.Code == "key" {
		// The service's reason may name reissue-key for the default key
		// file; the line names the one command for this checkout's file.
		why, _, _ := strings.Cut(e.Error, "; the operator")
		return noMessages(msgstore.PointStart, fmt.Sprintf("the name %s cannot be claimed: %s. %s",
			msgstore.Address(id.Name), why, reissueLine(env, id))), false
	}
	return noMessages(msgstore.PointStart, e.Error), false
}

// reissueLine names the command that gives this checkout a key the name
// accepts: reissue-key writes the default key file unless told another,
// so a binding's own key file is named.
func reissueLine(env deliverEnv, id msgstore.Identity) string {
	cmd := "aimem names reissue-key " + id.Name
	if id.KeyFile != msgstore.DefaultKeyFile(env.root, id.Name) {
		cmd += ` --key-file "` + id.KeyFile + `"`
	}
	return "The operator issues a new key into this checkout's key file with `" + cmd + "`; the next session start claims the name"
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
