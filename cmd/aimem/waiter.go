package main

// aimem waiter: the hook that wakes an idle Claude Code session when the
// local service says that a message may wake its name (docs/MESSAGES.md,
// "The waiter in Claude Code"; docs/DESIGN-agent-messaging.md, section 6a).
// Claude Code runs it in the background (asyncRewake) at a session's start
// and at each turn's end. It asks POST /v1/messages/wait again and again;
// on {"waits":true} it prints waiterLine and exits with code 2, which
// starts a turn, and the ordinary delivery gives the message at that
// turn's end. Everything else ends it quietly with code 0. At SessionEnd
// it removes the session's state file and ends at once.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	"aimem/internal/msgstore"
	"aimem/internal/procid"
	"aimem/internal/teamsession"
	"aimem/internal/uuidv7"
	"aimem/internal/waitstate"
	"aimem/internal/wiring"
)

// stampNow is the clock of the two times the waiter's rule compares: the
// answer's (the waiter) and the asking's (the delivery). It is the wall
// clock unless a test set stampClockOverride to one clock it steps, so that
// the order of the two does not depend on two reads of the wall clock
// falling in different ticks. The override is atomic: a waiter of an
// earlier test may still read the clock while a test sets it.
func stampNow() time.Time {
	if f := stampClockOverride.Load(); f != nil {
		return (*f)()
	}
	return time.Now()
}

var stampClockOverride atomic.Pointer[func() time.Time]

// waiterLine is the one line that wakes a session. It is fixed text: it
// carries nothing of a message and asks the model for nothing.
const waiterLine = "aimem: a message from another agent waits for this session."

// interactiveEntrypoint is CLAUDE_CODE_ENTRYPOINT in an interactive
// Claude Code session, as observed on 2.1.337 (the variable is not
// documented); a headless session, one-shot or long-lived, has `sdk-cli`.
// Any other value, or none, arms no waiter.
const interactiveEntrypoint = "cli"

// The waiter's times.
const (
	waitAsk        = 60               // wait_seconds of one request
	waiterLife     = 23 * time.Hour   // under the entry's timeout of 24 h
	waiterTick     = time.Second      // how often an open request reads the state
	waiterSettle   = 10 * time.Second // the delivery hook's timeout: its verdict on the turn is in by then
	waiterRetry    = 2 * time.Second  // between asks while the service does not answer
	waiterRetryFor = 60 * time.Second // then the waiter ends; the next turn's end arms a new one
	staleState     = 48 * time.Hour   // a state file unchanged this long is a killed session's
)

// The waits for the state's lock. Variables only so that a test can let a
// side wait for a holder the test paused; nothing else sets them.
var (
	waiterLockWait = 2 * time.Second        // the waiter's wait for the state's lock
	turnLockWait   = 100 * time.Millisecond // the delivery's: it never waits longer for the state
)

// waiterEnv is what the waiter reads from its surroundings, so a test runs
// it against a real service with short times.
type waiterEnv struct {
	wait func(ctx context.Context, body any) (int, []byte, error)
	// waitHub is the request in a checkout bound to a hub name; it answers
	// for the hub name and the local one.
	waitHub func(ctx context.Context, body any) (int, []byte, error)
	root    string
	dir     string
	getenv  func(string) string
	in      io.Reader
	self    procid.Process // this process, for the operator's list; zero: unknown
	// hostName is the program of the nearest ancestor that is not a
	// shell: `codex` arms Codex's waiter. nil: unknown.
	hostName func() string
	// checkSocket checks Codex's control socket before any use.
	checkSocket func(string) error
	clientGone  <-chan struct{} // closed when the client process is gone; nil: never
	ask         int             // wait_seconds of one request
	life        time.Duration
	tick        time.Duration
	settle      time.Duration
	retry       time.Duration
	retryFor    time.Duration
	// watchRead, set only by tests, is told when the request's watch
	// begins (true) and ends (false) a read of the session's state.
	watchRead func(begins bool)
	// now and sleepUntil, set only by tests, are the settle's clock: the
	// time the settle is judged at, and the wait until its end (false:
	// the client went away). nil: the wall clock and env.sleep.
	now        func() time.Time
	sleepUntil func(time.Time) bool
}

func waiterCmd(args []string) error {
	if len(args) == 1 && args[0] == waiterSupported {
		return nil // the hook's guard asks this before it runs the waiter
	}
	if len(args) == 1 && args[0] == waiterOnce {
		return waiterOnceCmd() // the OpenCode plugin's one request
	}
	if len(args) > 0 {
		// main ends with code 1 on an error, never 2: no wake.
		return fmt.Errorf("waiter takes no arguments: it reads the client's hook input")
	}
	if teamsession.Active() {
		return nil // messages are not offered in a team conversation
	}
	dir, err := os.Getwd()
	if err != nil {
		return nil
	}
	env := waiterEnv{
		wait: socketWait, waitHub: socketHubWait, root: stateRoot(), dir: dir, getenv: os.Getenv, in: os.Stdin,
		ask: waitAsk, life: waiterLife, tick: waiterTick, settle: waiterSettle, retry: waiterRetry, retryFor: waiterRetryFor,
	}
	if p, st := procid.Lookup(int64(os.Getpid())); st == procid.Alive {
		env.self = p
	}
	host, hostName, _ := procid.Host()
	env.hostName = func() string { return hostName }
	env.checkSocket = checkCodexSocket
	if hostName == "codex" {
		// Codex runs its hooks from its shared app server: the waiter ends
		// with that process, whichever process is its parent.
		env.clientGone = watchProcess(host)
	} else {
		env.clientGone = watchClient()
	}
	os.Exit(waiterExit(env, os.Stderr))
	return nil
}

// waiterSupported is the argument the hook's guard runs first: this
// binary answers 0, and an aimem without the waiter ends with code 2 on
// the unknown command, which the guard turns into a quiet 0 instead of a
// wake with its usage text.
const waiterSupported = "--supported"

// waiterExit runs the waiter and gives its exit code. Code 2 wakes the
// session, so it is given only for a wake: a panic, which the Go runtime
// would end with code 2 and its trace on stderr, ends it with 0 here.
func waiterExit(env waiterEnv, stderr io.Writer) (code int) {
	defer func() {
		if recover() != nil {
			code = 0
		}
	}()
	wake, codex := runWaiterFor(env)
	switch {
	case !wake:
		return 0
	case codex != nil:
		// Codex's async hook is not read: the wake is a turn on its socket.
		codexWake(env, codex)
		return 0
	}
	fmt.Fprintln(stderr, waiterLine)
	return 2
}

// waiterQuit ends the process quietly; tests replace it.
var waiterQuit = func() { os.Exit(0) }

// quietOnPanic, deferred first in every goroutine the waiter starts, ends
// the process with code 0 on a panic there, which waiterExit cannot see.
func quietOnPanic() {
	if recover() != nil {
		waiterQuit()
	}
}

// runWaiter reports whether to wake the session. Its errors are never the
// session's: every failure ends it quietly.
func runWaiter(env waiterEnv) bool {
	wake, _ := runWaiterFor(env)
	return wake
}

// runWaiterFor runs the waiter and says whether to wake the session, and,
// for a Codex session, where.
func runWaiterFor(env waiterEnv) (bool, *codexTarget) {
	raw, err := io.ReadAll(io.LimitReader(env.in, 1<<20))
	if err != nil {
		return false, nil
	}
	var in hookInput
	var client string
	var codex *codexTarget
	atStart := false
	if json.Unmarshal(raw, &in) != nil || msgstore.ValidSession(in.Session) != nil {
		return false, nil
	}
	switch in.Event {
	case "SessionEnd":
		waitstate.Remove(env.root, in.Session, waiterLockWait)
		return false, nil
	case "Stop":
		switch {
		case env.hostName != nil && env.hostName() == "codex":
			// Codex runs its hooks from its shared app server; a session
			// the app server holds is armed, one it does not (`codex exec`,
			// a terminal started outside it) is not (codexArm). It is
			// asked first: an app server started from a Claude Code
			// terminal inherits CLAUDE_CODE_ENTRYPOINT, while a Claude Code
			// hook's host is always Claude Code itself.
			client = "codex"
		case env.getenv("CLAUDE_CODE_ENTRYPOINT") == interactiveEntrypoint:
			client = "claude"
		default:
			// Only an interactive Claude Code session is armed: a
			// print-mode client (`claude -p`) waits for a background hook
			// before it exits, so a waiter would hold every one-shot for
			// its life.
			return false, nil
		}
	case "SessionStart":
		if !interactiveStart(in, env.getenv, env.hostName) {
			return false, nil
		}
		client, atStart = "claude", true
	default:
		return false, nil
	}
	if pd := env.getenv("CLAUDE_PROJECT_DIR"); pd != "" {
		env.dir = pd
	} else if in.Cwd != "" {
		env.dir = in.Cwd
	}
	names, ok := namesHere(env.root, env.dir, env.getenv)
	if env.waitHub == nil {
		names.checkout = ""
	}
	if !ok || names.local == "" && names.checkout == "" {
		return false, nil // no name here, or none that can be read: nothing to wait for
	}
	if atStart {
		switch {
		case !startsInBackground(env.getenv("AI_AGENT")):
			// Claude Code 2.1.337 holds the start until this hook ends.
			noteNotAtStart(env, in.Session, notAtStartClient)
			return false, nil
		case !wiring.WaiterAtStart(env.dir):
			return false, nil // not run in the background: a hand edit
		}
	}
	if client == "codex" {
		var why string
		if codex, why = codexArm(env, in); codex == nil {
			noteNoWaiter(env, in.Session, names.local, why)
			return false, nil
		}
	}
	token := uuidv7.New()
	start := time.Now()
	var owed, hubOwed time.Time
	if waitstate.Update(env.root, in.Session, waiterLockWait, func(s *waitstate.State, _ bool) bool {
		s.Token, s.ArmedAt = token, start.UTC()
		s.Session, s.Name, s.Client = in.Session, names.local, client
		// Codex's status at arming is not kept: arming runs inside Codex's
		// Stop, while the turn still counts as running. The view shows the
		// status read at a wake check (noteCodexStatus).
		s.CodexStatus, s.CodexStatusAt = "", time.Time{}
		s.NoWaiter, s.NoWaiterAt = "", time.Time{}
		s.PID, s.PIDStart = env.self.PID, env.self.Start
		s.Start, s.NotAtStart = atStart, ""
		owed, hubOwed = s.OwedAt, s.HubOwedAt
		return true
	}) != nil {
		return false, nil
	}
	waitstate.Prune(env.root, start.Add(-staleState), waiterLockWait)
	if atStart {
		if !env.settlePast(start) {
			return false, nil
		}
		// A read that fails here is made again by watchOpen.
		if s, _, err := waitstate.Read(env.root, in.Session); err == nil && env.unmarked(s) {
			return false, nil
		}
	}
	// A wake the service recorded while a turn ran, and that no delivery
	// has given since (the end of a refused end's continuation does not
	// ask): this waiter gives it first, if it is still owed then.
	var gave channels
	if !owed.IsZero() || !hubOwed.IsZero() {
		gave = giveOwed(env, in.Session, owed, hubOwed)
	}
	if !gave.any() {
		gave = waitLoop(env, names, in.Session, token, start.Add(env.life))
	}
	if codex != nil {
		codex.gave = gave
	}
	return gave.any(), codex
}

// channels says which of a session's two names a wake is for.
type channels struct{ local, hub bool }

func (c channels) any() bool { return c.local || c.hub }

// checkoutNames are the names a session of a checkout may be woken for: the
// local name, "" for none, and the checkout when it is bound to a hub name.
type checkoutNames struct{ local, checkout string }

// namesHere reads them; false when there is neither. A binding that cannot
// be read counts as none for its own channel.
func namesHere(root, dir string, getenv func(string) string) (checkoutNames, bool) {
	var n checkoutNames
	if id, err := msgstore.Resolve(root, dir, "", "", getenv); err == nil {
		n.local = id.Name
	}
	if abs, err := filepath.Abs(dir); err == nil {
		if b, err := msgstore.FindHubBinding(root, abs); err == nil && b != nil {
			n.checkout = abs
		}
	}
	return n, n != checkoutNames{}
}

// waitLoop asks until a message may wake the name, and then decides by
// the turn. A waiter whose token was replaced finishes its open request
// and asks no more.
func waitLoop(env waiterEnv, names checkoutNames, session, token string, end time.Time) channels {
	none := channels{}
	var failing time.Time
	// The open request's cancel, also on a panic out of env.wait: its watch
	// would read the state file on every tick for the rest of the process.
	cancel := context.CancelFunc(func() {})
	defer func() { cancel() }()
	for time.Now().Before(end) {
		s, ok, err := waitstate.Read(env.root, session)
		if err != nil || !ok || s.Token != token {
			return none
		}
		ask := min(env.ask, int(time.Until(end)/time.Second))
		if ask < 1 {
			return none
		}
		ctx, c := context.WithCancel(context.Background())
		cancel = c
		stopped := make(chan bool, 1)
		go func() {
			defer quietOnPanic()
			watchOpen(ctx, env, session, c, stopped)
		}()
		body := map[string]any{"session": session, "wait_seconds": ask}
		if names.local != "" {
			body["name"] = names.local
		}
		wait := env.wait
		if names.checkout != "" {
			body["checkout"] = names.checkout
			wait = env.waitHub
		}
		if s.Turn == waitstate.Idle || s.Turn == waitstate.Running {
			// The session's turn as its state says at this asking: the
			// service reads a session in a turn as not to be woken, and
			// an idle one clears a turn whose end it did not hear.
			body["turn"] = s.Turn
		}
		code, data, err := wait(ctx, body)
		// The answer's time, before the watch is waited for: the watch's
		// read may hold it up to the lock's wait, and a delivery that began
		// meanwhile came after the answer (EB7).
		answered := stampNow()
		cancel()
		if <-stopped {
			return none // the session ended, or its client is gone
		}
		if err != nil || code >= 500 {
			// The service restarts or is not running: ask again for a while.
			if failing.IsZero() {
				failing = time.Now()
			}
			if time.Since(failing) >= env.retryFor || !env.sleep(env.retry) {
				return none
			}
			continue
		}
		failing = time.Time{}
		if code != http.StatusOK && names.checkout != "" && names.local != "" {
			// A service without the hub names' route, or a binding it
			// refuses: the local name is waited for as in a checkout
			// without a hub name.
			names.checkout = ""
			continue
		}
		if code != http.StatusOK {
			return none // refused (the claim, the name, the store) or a service without the route
		}
		var a struct {
			Waits *bool `json:"waits"`
			Local bool  `json:"local"`
			Hub   bool  `json:"hub"`
		}
		if json.Unmarshal(data, &a) != nil || a.Waits == nil {
			return none
		}
		if *a.Waits {
			from := channels{local: a.Local, hub: a.Hub}
			if names.checkout == "" {
				from = channels{local: true} // its route answers for one name
			}
			return fire(env, session, answered, from)
		}
	}
	return none
}

// unmarked reports a Claude Code session's file without a turn mark when
// the settle after its arming has passed. The delivery writes the mark at
// every start, prompt and turn's end before it asks the service anything,
// and an arming keeps it, so the waiter was armed after its session's end
// removed the file, or the mark could not be written. Either way it could
// wake nobody (settled).
func (env waiterEnv) unmarked(s waitstate.State) bool {
	return s.Client == "claude" && s.Turn == "" && !env.settleNow().Before(s.ArmedAt.Add(env.settle))
}

// watchOpen cancels the open request when the session's file is gone or
// the client is, and reports which happened on stopped once ctx ends.
func watchOpen(ctx context.Context, env waiterEnv, session string, cancel func(), stopped chan<- bool) {
	t := time.NewTicker(env.tick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			stopped <- false
			return
		case <-env.clientGone:
			cancel()
			stopped <- true
			return
		case <-t.C:
			// Only a missing file, or one that no turn was marked in, ends
			// the waiter. Any other error, a lock not had in time included,
			// is read again at the next tick: a cancel would lose a wake the
			// service may have recorded.
			if env.watchRead != nil {
				env.watchRead(true)
			}
			s, ok, err := waitstate.Read(env.root, session)
			if env.watchRead != nil {
				env.watchRead(false)
			}
			if err == nil && (!ok || env.unmarked(s)) {
				cancel()
				stopped <- true
				return
			}
		}
	}
}

// fire decides, after the service recorded a wake, whether to wake the
// session. The record is made: a message it covers never wakes again. So
// the waiter leaves only while a turn runs, whose end delivers the
// message. Until the delivery's verdict on the latest turn's end is in
// (the settle after the latest arming, or after the turn's idle mark when
// that is later: an older waiter is not armed at this turn's end) it waits;
// then it wakes an idle session and marks it running, so no second waiter
// wakes it again.
//
// An asking of the delivery that carried a message and began after the
// answer gave every message that waited then, this one included: the
// waiter leaves, idle or not, and records nothing (EB6). Otherwise an idle
// session is woken, and a waiter that leaves a running turn records the
// wake as owed: the latest asking may have missed the message, and the
// end of a refused end's continuation does not ask again. Equal times
// count as an answer after the asking, toward a wake: one wake too many,
// never one too few.
//
// from is the channels the service recorded a wake for. Each is judged by
// the deliveries of its own: one of the local name gives nothing that waits
// at the hub.
func fire(env waiterEnv, session string, answered time.Time, from channels) channels {
	return settled(env, session, func(s *waitstate.State) (left channels, write bool) {
		left.local = from.local && !s.AskedAt.After(answered)
		left.hub = from.hub && !s.HubAskedAt.After(answered)
		if s.Turn == waitstate.Idle {
			return left, false
		}
		return channels{}, owe(s, left, answered)
	})
}

// owe records a wake of each channel of c as owed since at, and says
// whether it changed the state.
func owe(s *waitstate.State, c channels, at time.Time) (changed bool) {
	if c.local && at.After(s.OwedAt) {
		s.OwedAt, changed = at.UTC(), true
	}
	if c.hub && at.After(s.HubOwedAt) {
		s.HubOwedAt, changed = at.UTC(), true
	}
	return changed
}

// giveOwed gives a wake owed since owed, or since hubOwed for the hub name,
// the values read at arming, by the same rule. The decision is made from
// the owed time as the state holds it then: one that a delivery cleared, a later waiter replaced or another
// waiter gave is no longer this one, and gives no wake here.
func giveOwed(env waiterEnv, session string, owed, hubOwed time.Time) channels {
	return settled(env, session, func(s *waitstate.State) (wake channels, write bool) {
		if s.Turn == waitstate.Idle {
			wake.local = !owed.IsZero() && s.OwedAt.Equal(owed)
			wake.hub = !hubOwed.IsZero() && s.HubOwedAt.Equal(hubOwed)
		}
		return wake, false
	})
}

// settled waits until 10 seconds have passed since the later of the
// latest arming and the turn's idle mark, and then lets decide judge the
// state under the lock. A wake marks the turn running and clears an owed
// wake in the same write; otherwise the waiter leaves, keeping decide's
// own change when write is set. A missing state file leaves at once.
func settled(env waiterEnv, session string, decide func(*waitstate.State) (wake channels, write bool)) channels {
	for {
		var wake channels
		var leave bool
		var due time.Time
		err := waitstate.Update(env.root, session, waiterLockWait, func(s *waitstate.State, ok bool) bool {
			if !ok {
				leave = true
				return false
			}
			from := s.ArmedAt
			if s.Turn == waitstate.Idle && s.TurnAt.After(from) {
				from = s.TurnAt
			}
			if d := from.Add(env.settle); env.settleNow().Before(d) {
				due = d
				return false
			}
			var write bool
			if wake, write = decide(s); !wake.any() {
				leave = true
				return write
			}
			s.Turn, s.TurnAt = waitstate.Running, time.Now().UTC()
			s.OwedAt, s.HubOwedAt = time.Time{}, time.Time{}
			return true
		})
		if err != nil || leave {
			return channels{}
		}
		if wake.any() {
			return wake
		}
		if !env.settleSleep(due) {
			return channels{}
		}
	}
}

// settleNow is the time the settle is judged at.
func (env waiterEnv) settleNow() time.Time {
	if env.now != nil {
		return env.now()
	}
	return time.Now()
}

// settlePast waits until the settle after from has passed; false when the
// client went away meanwhile. A start's waiter asks nothing before it: the
// start's delivery, which claims the name, runs beside it, and a refusal
// before that claim would end the waiter for good.
func (env waiterEnv) settlePast(from time.Time) bool {
	for due := from.Add(env.settle); env.settleNow().Before(due); {
		if !env.settleSleep(due) {
			return false
		}
	}
	return true
}

// settleSleep waits until due; false when the client went away meanwhile.
func (env waiterEnv) settleSleep(due time.Time) bool {
	if env.sleepUntil != nil {
		return env.sleepUntil(due)
	}
	return env.sleep(time.Until(due))
}

// sleep waits d; false when the client went away meanwhile.
func (env waiterEnv) sleep(d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-env.clientGone:
		return false
	}
}

// socketWait is the waiter's request to the local service. The client's
// usual 30 s bound would end a request of 60 s, so this one is bounded by
// the request's own time and a margin.
func socketWait(ctx context.Context, body any) (int, []byte, error) {
	return socketWaitAt(ctx, "/v1/messages/wait", body)
}

// socketHubWait is socketWait in a checkout bound to a hub name.
func socketHubWait(ctx context.Context, body any) (int, []byte, error) {
	return socketWaitAt(ctx, "/v1/hub-channel/wait", body)
}

func socketWaitAt(ctx context.Context, path string, body any) (int, []byte, error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return 0, nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, (waitAsk+30)*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://aimem"+path, bytes.NewReader(raw))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	c := client()
	c.Timeout = 0
	resp, err := c.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	return resp.StatusCode, data, err
}

// markTurn records, for the waiter, what the delivery's point says of the
// turn. A start after a compaction says nothing: it may come inside a turn.
func markTurn(env deliverEnv, in hookInput, point string) {
	switch point {
	case msgstore.PointStart:
		if in.Source != "compact" {
			setTurn(env, in.Session, waitstate.Idle)
		}
	case msgstore.PointPrompt:
		setTurn(env, in.Session, waitstate.Running)
	case msgstore.PointStop:
		setTurn(env, in.Session, waitstate.Idle)
	}
}

// markAsked records, after an asking of the delivery that carried a
// message, the time that asking began, and clears a wake owed from before
// it: the asking gave every message that waited then. An empty answer,
// in time or rolled back at the service's deadline, records nothing. At a
// refused end it also marks the turn running, in the same write, before
// the hook answers. hubAsked is the same time of the hub name's delivery.
func markAsked(env deliverEnv, session string, asked, hubAsked time.Time, blocked bool) {
	if asked.IsZero() && hubAsked.IsZero() && !blocked {
		return
	}
	if msgstore.ValidSession(session) != nil {
		return
	}
	if _, ok := namesHere(env.root, env.dir, env.getenv); !ok {
		return
	}
	waitstate.Update(env.root, session, turnLockWait, func(s *waitstate.State, _ bool) bool {
		if blocked {
			s.Turn, s.TurnAt = waitstate.Running, time.Now().UTC()
		}
		gaveAll(asked, &s.AskedAt, &s.OwedAt)
		gaveAll(hubAsked, &s.HubAskedAt, &s.HubOwedAt)
		return true
	})
}

// gaveAll notes in one channel's two times a delivery whose asking began at
// asked; the zero time is no delivery.
func gaveAll(asked time.Time, last, owed *time.Time) {
	if asked.IsZero() {
		return
	}
	if asked.After(*last) {
		*last = asked.UTC()
	}
	if owed.Before(asked) {
		*owed = time.Time{}
	}
}

// setTurn writes the session's turn for a checkout with a name. It never
// fails the delivery and waits for the lock at most turnLockWait.
func setTurn(env deliverEnv, session, turn string) {
	if msgstore.ValidSession(session) != nil {
		return
	}
	if _, ok := namesHere(env.root, env.dir, env.getenv); !ok {
		return
	}
	waitstate.Update(env.root, session, turnLockWait, func(s *waitstate.State, _ bool) bool {
		s.Turn, s.TurnAt = turn, time.Now().UTC()
		return true
	})
}
