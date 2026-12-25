package main

// aimem names wake and aimem names wakes for a hub name (docs/MESSAGES.md,
// "Waking through the hub"): this machine's setting, bound and record of a
// hub name whose session runs here, kept by the hub's address and the name.

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"aimem/internal/adapter"
	"aimem/internal/hubchan"
	"aimem/internal/msgstore"
	"aimem/internal/wiring"
)

// isHubName says whether a command's NAME is a hub name.
func isHubName(pos []string) bool { return len(pos) > 0 && strings.HasPrefix(pos[0], "hub:") }

// hubWakeTarget is the hub name a wake command is about: its hub's entry
// and address, and the checkouts of this machine bound to it there.
type hubWakeTarget struct {
	name  string
	hub   string
	base  string
	entry *adapter.HubConfig // nil: the hub is no longer configured
	bound []msgstore.HubBinding
}

func (t hubWakeTarget) addr() string { return msgstore.HubReg.Name(t.name) }

// findHubWake resolves the hub: the one --hub names, else the one hub on
// which a checkout of this machine is bound to the name, else the default.
func findHubWake(env namesEnv, addr, hubFlag string) (hubWakeTarget, error) {
	t := hubWakeTarget{}
	var err error
	if t.name, err = msgstore.HubReg.ParseName(addr); err != nil {
		return t, err
	}
	hubs, def, herr := adapter.LoadHubsStrict(env.root)
	bound, unread := msgstore.HubBindings(env.root, t.name)
	if unread > 0 {
		fmt.Fprintf(env.out, "%d hub name binding file(s) of this machine cannot be read and are left out\n", unread)
	}
	switch {
	case hubFlag != "":
		t.hub = hubFlag
	case len(bound) > 0:
		t.hub, t.base = bound[0].Hub, bound[0].Base
		if slices.ContainsFunc(bound, func(b msgstore.HubBinding) bool { return b.Base != t.base }) {
			return t, fmt.Errorf("checkouts of this machine are bound to %s on more than one hub: name one with --hub HUB", t.addr())
		}
	case herr != nil:
		return t, fmt.Errorf("no configured hub to use (%v): add one with `aimem hub add`", herr)
	case def == "":
		return t, errors.New("several hubs are configured and none is the default: name one with --hub HUB")
	default:
		t.hub = def
	}
	if h, ok := hubs[t.hub]; herr == nil && ok {
		t.entry = h
	}
	if t.base == "" {
		if t.entry == nil {
			return t, fmt.Errorf("no hub %s is configured (aimem hub list)", msgstore.Quote(t.hub))
		}
		if t.base, err = hubBase(t.entry.URL); err != nil {
			return t, err
		}
	}
	for _, b := range bound {
		if b.Base == t.base {
			t.bound = append(t.bound, b)
		}
	}
	return t, nil
}

// hubWakeDo is namesDo for the hub names' routes: a service without them is
// an older one.
func hubWakeDo(env namesEnv, method, path string, body, v any) error {
	err := namesDo(env, method, path, body, v)
	if err != nil && strings.Contains(err.Error(), "does not know the names routes") {
		return errors.New("the local aimem service cannot wake for a hub name yet: upgrade it and restart `aimem serve`")
	}
	return err
}

func hubNamesWake(env namesEnv, cmd, addr, hubFlag string, perHour int) error {
	t, err := findHubWake(env, addr, hubFlag)
	if err != nil {
		return err
	}
	body := map[string]any{"hub_base": t.base, "name": t.name}
	method := http.MethodPost
	if cmd == "bound" {
		method, body["per_hour"] = http.MethodPut, perHour
	}
	var ws msgstore.WakeSetting
	if err := hubWakeDo(env, method, "/v1/hub-channel/wake/"+cmd, body, &ws); err != nil {
		return err
	}
	fmt.Fprintf(env.out, "%s on the hub %s: waking its session on this machine is %s, at most %d wakes in an hour\n", ws.Address, t.hub, onOff(ws.On), ws.PerHour)
	if cmd != "on" {
		return nil
	}
	if len(t.bound) == 0 {
		fmt.Fprintf(env.out, "No checkout of this machine is bound to %s on this hub, so no session here is woken yet: bind one with `aimem names bind %s`.\n", t.addr(), t.addr())
	}
	for _, b := range t.bound {
		printMessageWiring(env, b)
	}
	if slices.ContainsFunc(t.bound, func(b msgstore.HubBinding) bool { return waitsAfterFirstTurn(b.Client) }) {
		fmt.Fprintln(env.out, firstTurnNote(t.bound))
	}
	if codexNote != "" && slices.ContainsFunc(t.bound, func(b msgstore.HubBinding) bool { return b.Client == "codex" }) {
		fmt.Fprintln(env.out, codexNote)
	}
	return nil
}

// firstTurnNote is the line of `wake on` for a hub name with a checkout of
// Codex or OpenCode; it names the client where another one is bound too.
func firstTurnNote(bound []msgstore.HubBinding) string {
	var after []string
	other := false
	for _, b := range bound {
		if !waitsAfterFirstTurn(b.Client) {
			other = true
		} else if c := clientTitle(b.Client); !slices.Contains(after, c) {
			after = append(after, c)
		}
	}
	if !other {
		return firstTurnOnly
	}
	return strings.Join(after, " and ") + ": " + firstTurnOnly
}

func clientTitle(client string) string {
	if client == "codex" {
		return "Codex"
	}
	return "OpenCode"
}

// printMessageWiring says what the bound checkout lacks for its session to
// get the hub name's messages and to be woken. It changes nothing. Codex's
// hooks are the user's, not the checkout's.
func printMessageWiring(env namesEnv, b msgstore.HubBinding) {
	if b.Client != msgstore.ClaudeCode {
		return
	}
	missing := wiring.MessageWiring(b.Checkout)
	if len(missing) == 0 {
		return
	}
	fmt.Fprintf(env.out, "The checkout %s is not fully wired for messages:\n", b.Checkout)
	for _, f := range missing {
		fmt.Fprintf(env.out, "  %s: %s\n", f.File, f.Detail)
	}
	fmt.Fprintln(env.out, "Run `aimem wire` in that directory, then start its session again.")
}

func hubNamesWakes(env namesEnv, addr, hubFlag string) error {
	t, err := findHubWake(env, addr, hubFlag)
	if err != nil {
		return err
	}
	var out struct {
		Setting msgstore.WakeSetting  `json:"setting"`
		Wakes   []msgstore.WakeRecord `json:"wakes"`
		Asking  hubAsking             `json:"asking"`
	}
	q := url.Values{"hub_base": {t.base}, "name": {t.name}}
	if err := hubWakeDo(env, http.MethodGet, "/v1/hub-channel/wakes?"+q.Encode(), nil, &out); err != nil {
		return err
	}
	s := out.Setting
	fmt.Fprintf(env.out, "%s on the hub %s: waking %s, at most %d wakes in an hour", t.addr(), t.hub, onOff(s.On), s.PerHour)
	if s.UpdatedAt == "" {
		fmt.Fprintln(env.out, " (never set on this machine)")
	} else {
		fmt.Fprintf(env.out, " (set %s by %s)\n", s.UpdatedAt, s.UpdatedBy)
	}
	if len(t.bound) == 0 {
		fmt.Fprintf(env.out, "no checkout of this machine is bound to %s on this hub\n", t.addr())
	}
	fmt.Fprintln(env.out, askingLine(env.root, t, out.Asking))
	if len(out.Wakes) == 0 {
		fmt.Fprintln(env.out, "no wakes are recorded")
		return nil
	}
	tw := tabwriter.NewWriter(env.out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "TIME\tCONVERSATION\tMESSAGE\tRESULT")
	for _, r := range out.Wakes {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", r.At, r.Conversation, r.Message, wakeResult(r))
	}
	return tw.Flush()
}

// hubAsking is how the service's asking at the hub goes.
type hubAsking struct {
	State string `json:"state"`
	Code  string `json:"code"`
	Since string `json:"since"`
}

// askingLine says it in one line, with what to do. That no token is stored
// is read here, when the command runs: it holds also while nobody asks.
func askingLine(root string, t hubWakeTarget, a hubAsking) string {
	if t.entry != nil && t.entry.TaskToken == "" {
		return "not asking: " + hubchan.Reason("token_missing", t.addr())
	}
	since := ""
	if at, err := time.Parse(time.RFC3339, a.Since); err == nil {
		since = " since " + at.Local().Format(time.DateTime)
	}
	switch a.State {
	case "waiting":
		return "asking: an idle session's request is open at the hub" + since
	case "in_turn":
		return "not asking: the session is in a turn" + since + "; its end gives what waits"
	case "off":
		return "not asking: waking is off; an operator turns it on with `aimem names wake on " + t.addr() + "`"
	case msgstore.HubWaitNoAnswer:
		return "asking: the hub does not answer" + since + "; it is asked again at most a minute later"
	case msgstore.HubWaitOldHub:
		return "asking: this hub's release cannot wake" + since + ": its administrator upgrades it"
	case msgstore.HubWaitRefused:
		return "asking: the hub cannot be used" + since + ": " + hubchan.Reason(a.Code, t.addr())
	case msgstore.HubWaitUnclaimed:
		return "not asking: the session that waits here holds no claim of " + t.addr() + "; it claims at its next prompt or start"
	}
	holder, client := "", ""
	for _, b := range t.bound {
		if h := hubchan.LocalHolder(root, b); h != "" {
			holder, client = h, b.Client
			break
		}
		if client == "" || waitsAfterFirstTurn(client) {
			client = b.Client // with no holder, what holds for all of them
		}
	}
	return "not asking: no idle session of this machine waits for " + t.addr() + " now; " + waitsFrom(root, holder, client)
}
