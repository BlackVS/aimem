package main

// aimem names wake on|off|bound and aimem names wakes: the operator's
// settings for waking an idle session and the record of wakes
// (docs/MESSAGES.md, "Waking an idle session").

import (
	"errors"
	"flag"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"text/tabwriter"

	"aimem/internal/msgstore"
)

func namesWake(args []string, env namesEnv) error {
	if len(args) == 0 {
		return errors.New("aimem names wake needs on, off or bound (aimem names help)")
	}
	cmd, rest := args[0], args[1:]
	fs := flag.NewFlagSet("wake "+cmd, flag.ContinueOnError)
	hub := fs.String("hub", "", "the configured hub of a hub name")
	pos, err := parseNames(fs, rest)
	if err != nil {
		return err
	}
	if *hub != "" && !isHubName(pos) {
		return errors.New("--hub goes with a hub name: hub:NAME")
	}
	var ws msgstore.WakeSetting
	var note string
	switch cmd {
	case "on", "off":
		if isHubName(pos) && len(pos) == 1 {
			return hubNamesWake(env, cmd, pos[0], *hub, 0)
		}
		name, err := oneName(pos, false)
		if err != nil {
			return err
		}
		if err := namesDo(env, http.MethodPost, namePath(name, "/wake/"+cmd), nil, &ws); err != nil {
			return err
		}
		if cmd == "on" {
			note = wakeNote(env, name)
		}
	case "bound":
		if len(pos) != 2 {
			return errors.New("give NAME and N, the wakes allowed in an hour")
		}
		n, nerr := strconv.Atoi(pos[1])
		if isHubName(pos) && nerr == nil {
			return hubNamesWake(env, cmd, pos[0], *hub, n)
		}
		name := ""
		if !isHubName(pos) {
			if name, err = oneName(pos[:1], false); err != nil {
				return err
			}
		}
		if nerr != nil {
			return fmt.Errorf("N is a whole number from 1 to %d, not %q", msgstore.WakeBoundMax, pos[1])
		}
		if err := namesDo(env, http.MethodPut, namePath(name, "/wake/bound"), map[string]int{"per_hour": n}, &ws); err != nil {
			return err
		}
	default:
		return fmt.Errorf("unknown names wake command %q (aimem names help)", cmd)
	}
	fmt.Fprintf(env.out, "%s: waking %s, at most %d wakes in an hour\n", ws.Address, onOff(ws.On), ws.PerHour)
	if note != "" {
		fmt.Fprintln(env.out, note)
	}
	return nil
}

// codexNote is codexWakeNote, replaced by tests.
var codexNote = codexWakeNote

// wakeNote is the lines that say which session of a name a message wakes,
// where the name's client has some it does not; "" for none. The setting is
// made already, so a name that cannot be read adds no line and no error.
func wakeNote(env namesEnv, name string) string {
	var n msgstore.Name
	if namesDo(env, http.MethodGet, namePath(name, ""), nil, &n) != nil || !waitsAfterFirstTurn(n.Client) {
		return ""
	}
	if n.Client == "codex" && codexNote != "" {
		return firstTurnOnly + "\n" + codexNote
	}
	return firstTurnOnly
}

func onOff(on bool) string {
	if on {
		return "on"
	}
	return "off"
}

func namesWakes(args []string, env namesEnv) error {
	fs := flag.NewFlagSet("wakes", flag.ContinueOnError)
	hub := fs.String("hub", "", "the configured hub of a hub name")
	pos, err := parseNames(fs, args)
	if err != nil {
		return err
	}
	if isHubName(pos) && len(pos) == 1 {
		return hubNamesWakes(env, pos[0], *hub)
	}
	if *hub != "" {
		return errors.New("--hub goes with a hub name: hub:NAME")
	}
	name, err := oneName(pos, true)
	if err != nil {
		return err
	}
	path := "/v1/wakes"
	if name != "" {
		path += "?name=" + url.QueryEscape(name)
	}
	var out struct {
		Settings []msgstore.WakeSetting `json:"settings"`
		Wakes    []msgstore.WakeRecord  `json:"wakes"`
	}
	if err := namesDo(env, http.MethodGet, path, nil, &out); err != nil {
		return err
	}
	if len(out.Settings) == 0 {
		fmt.Fprintln(env.out, "no names are registered; register one with `aimem names register`")
		return nil
	}
	tw := tabwriter.NewWriter(env.out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "ADDRESS\tWAKING\tPER HOUR\tCHANGED\tBY")
	for _, s := range out.Settings {
		at, by := s.UpdatedAt, s.UpdatedBy
		if at == "" {
			at, by = "-", "-"
		}
		fmt.Fprintf(tw, "%s\t%s\t%d\t%s\t%s\n", s.Address, onOff(s.On), s.PerHour, at, by)
	}
	tw.Flush()
	if name != "" {
		if line := waitingLine(env, name); line != "" {
			fmt.Fprintln(env.out, line)
		}
	}
	fmt.Fprintln(env.out)
	if len(out.Wakes) == 0 {
		fmt.Fprintln(env.out, "no wakes are recorded")
		return nil
	}
	tw = tabwriter.NewWriter(env.out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "TIME\tNAME\tCONVERSATION\tMESSAGE\tRESULT")
	for _, r := range out.Wakes {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", r.At, msgstore.Address(r.Name), r.Conversation, r.Message, wakeResult(r))
	}
	return tw.Flush()
}

// waitingLine says from when a session of a local name waits. For Claude
// Code it is "" where one waits now or that is not known; OpenCode's waiter
// keeps no state file, so for it and for Codex the line is always there.
func waitingLine(env namesEnv, name string) string {
	var n msgstore.Name
	if namesDo(env, http.MethodGet, namePath(name, ""), nil, &n) != nil {
		return ""
	}
	if waitsAfterFirstTurn(n.Client) {
		return firstTurnOnly
	}
	if n.Client != msgstore.ClaudeCode {
		return ""
	}
	switch holderWaiter(env.root, n.Holder, name).word {
	case "armed", "unknown":
		return ""
	}
	return "no idle session of this machine waits for " + n.Address + " now; " + waitsFrom(env.root, n.Holder, n.Client)
}

// wakeResult is a record's RESULT: what the message did to the name, by
// its reason. A record from a service older than the reason reads by over.
func wakeResult(r msgstore.WakeRecord) string {
	switch {
	case r.Reason == msgstore.WakeInTurn:
		return "in a turn (not counted)"
	case r.Reason == msgstore.WakeOffReason:
		return "waking off (not counted)"
	case r.Reason == msgstore.WakeOver, r.Reason == "" && r.Over:
		return "over the bound"
	}
	return "woke (wake " + strconv.FormatInt(r.Wake, 10) + ")"
}
