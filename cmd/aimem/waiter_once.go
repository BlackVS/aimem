package main

// aimem waiter --once: one wait request for the OpenCode plugin's waiter
// (docs/MESSAGES.md, "The waiter in OpenCode"). The plugin runs it as a
// child, gives it one JSON line {"session_id","cwd","turn"} on stdin and
// keeps stdin open; "turn", the session's status as the plugin read it from
// OpenCode, is optional. It asks POST /v1/messages/wait once, with the turn
// running only when the plugin read running and idle otherwise, and prints
// one word:
//
//	waits        the service answered true and recorded the wake
//	none         the service answered false
//	refused      the service refused the request (the claim, the name,
//	             the request itself), or the checkout's name could not be
//	             read; the plugin arms again at the next ask answered as
//	             the name
//	unsupported  no such route, an answer that is not the route's, no name
//	             in this checkout, or a team conversation; the plugin arms
//	             no more
//	unavailable  no service, a 5xx, a 429 or a timeout; the plugin asks
//	             again after a backoff
//
// When stdin ends or fails, the plugin is gone or stopped the waiter: the
// request is cancelled and nothing is printed. Bad input ends with code 2
// and prints nothing. Every other end is code 0 with one word.

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"

	"aimem/internal/msgstore"
	"aimem/internal/teamsession"
)

const waiterOnce = "--once"

// onceInputMax bounds the input line: a session id and a checkout path.
const onceInputMax = 64 << 10

// The words of `aimem waiter --once`.
const (
	onceWaits       = "waits"
	onceNone        = "none"
	onceRefused     = "refused"
	onceUnsupported = "unsupported"
	onceUnavailable = "unavailable"
)

// onceEnv is what one request reads from its surroundings.
type onceEnv struct {
	wait   func(ctx context.Context, body any) (int, []byte, error)
	root   string
	getenv func(string) string
	in     io.Reader
	ask    int // wait_seconds
}

func waiterOnceCmd() error {
	env := onceEnv{wait: socketWait, root: stateRoot(), getenv: os.Getenv, in: os.Stdin, ask: waitAsk}
	word, code := runWaiterOnce(env)
	if word != "" {
		fmt.Println(word)
	}
	os.Exit(code)
	return nil
}

// runWaiterOnce gives the word to print ("" for none) and the exit code.
func runWaiterOnce(env onceEnv) (word string, code int) {
	defer func() {
		if recover() != nil {
			word, code = onceUnavailable, 0
		}
	}()
	in := bufio.NewReaderSize(env.in, onceInputMax) // the line holds a checkout path, which may pass 4 KiB
	line, err := in.ReadSlice('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", 2
	}
	var req struct {
		Session string `json:"session_id"`
		Cwd     string `json:"cwd"`
		// Turn is the plugin's reading of OpenCode's own status of the
		// session. Only running is passed on as running; idle, none (a
		// failed read, a missing field, an older plugin) or any other value
		// is sent as idle. The labelled asks mark the session running and
		// an OpenCode turn that fails sends no stop, so an asking that
		// carried nothing would leave the idle session read as in a turn;
		// idle gives v0.18.0's counted yes instead.
		Turn any `json:"turn"`
	}
	if json.Unmarshal(line, &req) != nil || msgstore.ValidSession(req.Session) != nil || req.Cwd == "" {
		return "", 2
	}
	if teamsession.Active() {
		return onceUnsupported, 0 // messages are not offered in a team conversation
	}
	id, err := msgstore.Resolve(env.root, req.Cwd, "", "", env.getenv)
	if errors.Is(err, msgstore.ErrNoName) {
		// The checkout configures no name, so messaging is not used here.
		// The delivery's ask answers such a checkout with nothing, which
		// arms the waiter at every ask: only unsupported stops that.
		return onceUnsupported, 0
	}
	if err != nil {
		// AIMEM_NAME or the binding could not be read this time; the
		// delivery's ask answers with a line meanwhile, which arms
		// nothing, and the next ask answered as the name arms it again.
		return onceRefused, 0
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	gone := make(chan struct{})
	go func() {
		defer quietOnPanic()
		io.Copy(io.Discard, in) // until stdin ends or fails: the plugin let go
		close(gone)
		cancel()
	}()
	body := map[string]any{"name": id.Name, "session": req.Session, "wait_seconds": env.ask, "turn": msgstore.MarkIdle}
	if t, ok := req.Turn.(string); ok && t == msgstore.MarkRunning {
		body["turn"] = t
	}
	status, data, err := env.wait(ctx, body)
	select {
	case <-gone:
		return "", 0
	default:
	}
	return onceWord(status, data, err), 0
}

// onceWord maps the wait route's answer to a word. The route answers 200
// with {"waits":bool}; 400 for a request it does not accept and 403 for a
// session that does not hold the name (not_holder, also a disabled name or
// a changed key), both from nameError; 503 while the service stops and 500
// for a store that failed. A service without the route answers 404, and a
// service with the route never does. 429 is not an answer of this route
// today; it is asked again, so a later bound on the route never ends the
// waiter.
func onceWord(status int, data []byte, err error) string {
	switch {
	case err != nil, status >= 500, status == http.StatusTooManyRequests:
		return onceUnavailable
	case status == http.StatusOK:
		var a struct {
			Waits *bool `json:"waits"`
		}
		if json.Unmarshal(data, &a) != nil || a.Waits == nil {
			return onceUnsupported
		}
		if *a.Waits {
			return onceWaits
		}
		return onceNone
	case status == http.StatusNotFound:
		return onceUnsupported
	case status == http.StatusBadRequest, status == http.StatusForbidden:
		return onceRefused
	}
	// Any other status is not one this route gives: asked again after the
	// backoff, never the end of the waiter.
	return onceUnavailable
}
