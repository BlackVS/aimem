package main

// The waiter that a Claude Code session's start arms, and what the start's
// delivery leaves to it (docs/MESSAGES.md, "The waiter in Claude Code").
// Both are hooks of one event, which the client runs side by side: the
// delivery claims the name and, where waking is on, looks for the waiter
// before it leaves the messages to it.

import (
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"sync"
	"time"

	"aimem/internal/msgstore"
	"aimem/internal/procid"
	"aimem/internal/waitstate"
	"aimem/internal/wiring"
)

// startFloor is the lowest Claude Code version seen on both Linux and
// Windows to run an asyncRewake hook at SessionStart in the background
// (Linux alone: 2.1.341); 2.1.337 held the start until the hook ended.
var startFloor = [3]int{2, 1, 358}

// agentVersion is AI_AGENT as Claude Code 2.1.358 gives it to its hooks,
// `claude-code_2-1-358_harness`. The variable is not documented, so
// anything of another form is a version that is not known.
var agentVersion = regexp.MustCompile(`^claude-code_(\d{1,6})-(\d{1,6})-(\d{1,6})(?:_[a-z]+)?$`)

// startsInBackground reports whether AI_AGENT names a Claude Code version
// that runs the start's waiter in the background.
func startsInBackground(agent string) bool {
	m := agentVersion.FindStringSubmatch(agent)
	if m == nil {
		return false
	}
	for i, floor := range startFloor {
		if n, _ := strconv.Atoi(m[i+1]); n != floor {
			return n > floor
		}
	}
	return true
}

// notAtStartClient is State.NotAtStart where the client's version is not
// known to run the start's waiter in the background.
const notAtStartClient = "client"

// interactiveStart reports a start of an interactive Claude Code session,
// not one after a compaction, which may come inside a turn.
func interactiveStart(in hookInput, getenv func(string) string, host func() string) bool {
	return in.Event == "SessionStart" && in.Source != "compact" && in.AimemPoint == "" &&
		getenv("CLAUDE_CODE_ENTRYPOINT") == interactiveEntrypoint && (host == nil || host() != "codex")
}

// noteNotAtStart keeps why the session's start armed no waiter, for
// `aimem names wakes`.
func noteNotAtStart(env waiterEnv, session, why string) {
	waitstate.Update(env.root, session, waiterLockWait, func(s *waitstate.State, _ bool) bool {
		s.Session, s.NotAtStart = session, why
		return true
	})
}

// startArmWait is how long the start's delivery looks for the waiter of
// the same start. A variable only so that a test can shorten it.
var startArmWait = 2 * time.Second

// startWait decides at a start whether a name's messages are left to the
// session's waiter: only where one can be armed, waking is on for the name
// and the waiter runs. In every other case the start delivers them itself.
type startWait struct {
	may   bool
	armed func() bool
}

func newStartWait(env deliverEnv, in hookInput) startWait {
	w := startWait{may: !env.team && env.getenv("CLAUDE_PROJECT_DIR") != "" && interactiveStart(in, env.getenv, env.host) &&
		startsInBackground(env.getenv("AI_AGENT")) && wiring.WaiterAtStart(env.dir)}
	w.armed = sync.OnceValue(func() bool { return startArmed(env.root, in.Session, env.deadline.Add(-deliverMargin)) })
	return w
}

// leaves is asked by the local delivery and by the hub's, each for its own
// name; on reads the name's setting.
func (w startWait) leaves(on func() bool) bool { return w.may && on() && w.armed() }

// startArmed waits until the session's start has a live waiter, at most
// startArmWait and never past by.
func startArmed(root, session string, by time.Time) bool {
	if end := time.Now().Add(startArmWait); end.Before(by) {
		by = end
	}
	for {
		s, ok, err := waitstate.Read(root, session)
		if err == nil && ok && s.Start && s.Token != "" && s.PID > 0 && s.PIDStart != "" &&
			checkProcess(procid.Process{PID: s.PID, Start: s.PIDStart}) == procid.Alive {
			return true
		}
		if !time.Now().Before(by) {
			return false
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// localWakeOn reads whether waking is on for a local name; a service that
// does not say so counts as off.
func localWakeOn(env deliverEnv, name string) bool {
	code, data, err := env.call(http.MethodGet, "/v1/wakes?name="+url.QueryEscape(name), nil)
	var a struct {
		Settings []msgstore.WakeSetting `json:"settings"`
	}
	return err == nil && code == http.StatusOK && json.Unmarshal(data, &a) == nil && len(a.Settings) == 1 && a.Settings[0].On
}

// hubWakeOn is localWakeOn for the hub name of a binding.
func hubWakeOn(env deliverEnv, b *msgstore.HubBinding) bool {
	q := url.Values{"hub_base": {b.Base}, "name": {b.Name}}
	code, data, err := env.call(http.MethodGet, "/v1/hub-channel/wakes?"+q.Encode(), nil)
	var a struct {
		Setting msgstore.WakeSetting `json:"setting"`
	}
	return err == nil && code == http.StatusOK && json.Unmarshal(data, &a) == nil && a.Setting.On
}

// firstTurnOnly is said of the clients that run no hook of aimem before
// their session's first prompt, so nothing can arm a waiter there: Codex
// (measured for a resumed session) and OpenCode (its plugin asks first with
// the first prompt).
const firstTurnOnly = "a session waits only after its first turn"

// waitsAfterFirstTurn reports such a client.
func waitsAfterFirstTurn(client string) bool { return client == "codex" || client == "opencode" }

// waitsFrom says from when a session of client waits, where none waits now:
// holder is the session that holds the name, "" when none is known.
func waitsFrom(root, holder, client string) string {
	if waitsAfterFirstTurn(client) {
		return firstTurnOnly
	}
	if holder != "" {
		if s, ok, err := waitstate.Read(root, holder); err == nil && ok && s.NotAtStart != "" {
			return "its session waits only after its first turn, since its Claude Code is not known to be " + startFloorText() + " or later"
		}
	}
	return "a session waits after its first turn; Claude Code " + startFloorText() + " or later from its start"
}

func startFloorText() string {
	return strconv.Itoa(startFloor[0]) + "." + strconv.Itoa(startFloor[1]) + "." + strconv.Itoa(startFloor[2])
}
