package main

// aimem conversations: the operator's view of the local conversations
// between named agents (docs/DESIGN-agent-messaging.md, sections 4.2 and 8;
// docs/MESSAGES.md), and the operator's admission of a name. Agents send and
// read through the MCP tools send and find; none of these commands is
// offered there. They show who wrote to whom and each recipient's status,
// never a message's text.

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"text/tabwriter"

	"aimem/internal/msgstore"
)

const conversationsUsage = `usage: aimem conversations <command>

The local conversations between named agents on this machine. Agents write
and read them with the MCP tools send and find; these commands are the
operator's. They never print a message's text.

  list                    every conversation, newest first, with its
                          participants
  show CONV               one conversation (local:cN): its admission record
                          and each message's sender, subject and statuses
  add CONV NAME [--with-history]
                          admit a registered name; it reads from the next
                          message, or from the first with --with-history
  remove CONV NAME        take a name out; it is refused both the send and
                          the read at its next call
  bounds                  the rate bounds in force: the messages per minute
                          and per hour of a sender, a conversation and a
                          pair, the critical ones per hour of a pair, and
                          who set each that is not the start value
  bound KIND WINDOW N     set a rate for every local conversation: KIND is
                          sender, conversation or pair, WINDOW is minute or
                          hour, N is 1 to 10000, or default for the start
                          value. In force from the next send. KIND critical
                          has the hour only, and also takes 0, which refuses
                          every message marked critical
  refused [--before ID]   the record: the sends refused at a bound and the
                          changes of a rate, newest first
  held                    the conversations on hold. Only a service up to
                          0.29.0 holds one; a later one only refuses a send
                          that is past a bound, with the time to wait
  release CONV            end a conversation's hold on such a service
  hub <command>           a hub's conversations over TLS: the hub
                          administrator's (aimem conversations hub help)
`

func conversationsCmd(args []string) error {
	return runConversations(args, namesEnv{call: namesSocket, root: stateRoot(), getenv: os.Getenv, out: os.Stdout})
}

func runConversations(args []string, env namesEnv) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		fmt.Fprint(env.out, conversationsUsage)
		if len(args) == 0 {
			return errors.New("aimem conversations needs a command")
		}
		return nil
	}
	cmd, rest := args[0], args[1:]
	switch cmd {
	case "list":
		return conversationsList(rest, env)
	case "show":
		return conversationsShow(rest, env)
	case "add":
		return conversationsAdd(rest, env)
	case "remove":
		return conversationsRemove(rest, env)
	case "bounds":
		return conversationsBounds(rest, env)
	case "bound":
		return conversationsBound(rest, env)
	case "refused":
		return conversationsRefused(rest, env)
	case "held":
		return conversationsHeld(rest, env)
	case "release":
		return conversationsRelease(rest, env)
	case "hub":
		return conversationsHub(rest, env)
	}
	return fmt.Errorf("unknown conversations command %q (aimem conversations help)", cmd)
}

// conversationPath is the route of a conversation given as local:cN or cN.
func conversationPath(addr, tail string) (string, error) {
	num, err := msgstore.ParseConversation(addr)
	if err != nil {
		return "", err
	}
	return "/v1/conversations/" + url.PathEscape(fmt.Sprintf("c%d", num)) + tail, nil
}

func participantNames(c msgstore.Conversation) string {
	return participantNamesIn(msgstore.LocalReg, c)
}

// participantNamesIn is the participants as the registry reg spells them.
func participantNamesIn(reg msgstore.Reg, c msgstore.Conversation) string {
	var ps []string
	for _, p := range c.Participants {
		ps = append(ps, reg.Name(p.Name))
	}
	return strings.Join(ps, ", ")
}

func conversationsList(args []string, env namesEnv) error {
	pos, err := parseNames(flag.NewFlagSet("list", flag.ContinueOnError), args)
	if err != nil {
		return err
	}
	if len(pos) != 0 {
		return errors.New("list takes no arguments")
	}
	var out struct {
		Conversations []msgstore.Conversation `json:"conversations"`
	}
	if err := namesDo(env, http.MethodGet, "/v1/conversations", nil, &out); err != nil {
		return err
	}
	if len(out.Conversations) == 0 {
		fmt.Fprintln(env.out, "no conversations yet; an agent starts one with the MCP tool send")
		return nil
	}
	tw := tabwriter.NewWriter(env.out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "CONVERSATION\tMESSAGES\tSTARTED BY\tCREATED\tPARTICIPANTS")
	for _, c := range out.Conversations {
		fmt.Fprintf(tw, "%s\t%d\t%s\t%s\t%s\n", c.Address, c.Messages, msgstore.Address(c.Creator), c.CreatedAt, participantNames(c))
	}
	return tw.Flush()
}

func printConversation(env namesEnv, c msgstore.Conversation) {
	printConversationIn(env, msgstore.LocalReg, c)
}

// printConversationIn prints a conversation with its names as the registry
// reg spells them.
func printConversationIn(env namesEnv, reg msgstore.Reg, c msgstore.Conversation) {
	fmt.Fprintf(env.out, "%s, started by %s at %s, %d messages\n", c.Address, reg.Name(c.Creator), c.CreatedAt, c.Messages)
	fmt.Fprintln(env.out, "participants:")
	for _, p := range c.Participants {
		fmt.Fprintf(env.out, "  %s  reads from #%d, cursor #%d\n", reg.Name(p.Name), p.FromSeq, p.Cursor)
	}
	fmt.Fprintln(env.out, "admissions:")
	for _, a := range c.Admissions {
		fmt.Fprintf(env.out, "  %s  %-7s %s by %s (from #%d)\n", a.At, a.Action, reg.Name(a.Name), a.Actor, a.FromSeq)
	}
	if len(c.History) == 0 {
		return
	}
	fmt.Fprintln(env.out, "messages:")
	for _, m := range c.History {
		head := fmt.Sprintf("  #%d  %s  from %s", m.Seq, m.At, reg.Name(m.From))
		if m.ReplyTo > 0 {
			head += fmt.Sprintf(", reply to #%d", m.ReplyTo)
		}
		fmt.Fprintf(env.out, "%s: %s\n", head, m.Subject)
		var st []string
		for _, r := range m.Recipients {
			s := reg.Name(r.Name) + " " + r.Status
			if r.Reason != "" {
				s += " (" + r.Reason + ")"
			}
			st = append(st, s)
		}
		fmt.Fprintf(env.out, "       %s\n", strings.Join(st, ", "))
	}
}

func conversationsShow(args []string, env namesEnv) error {
	pos, err := parseNames(flag.NewFlagSet("show", flag.ContinueOnError), args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return errors.New("give one conversation, such as local:c1")
	}
	path, err := conversationPath(pos[0], "")
	if err != nil {
		return err
	}
	var c msgstore.Conversation
	if err := namesDo(env, http.MethodGet, path, nil, &c); err != nil {
		return err
	}
	printConversation(env, c)
	return nil
}

func conversationsAdd(args []string, env namesEnv) error {
	fs := flag.NewFlagSet("add", flag.ContinueOnError)
	history := fs.Bool("with-history", false, "")
	pos, err := parseNames(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 2 {
		return errors.New("give a conversation and a name, such as local:c1 local:reviewer")
	}
	path, err := conversationPath(pos[0], "/participants")
	if err != nil {
		return err
	}
	name, err := msgstore.ParseAddress(pos[1])
	if err != nil {
		return err
	}
	var c msgstore.Conversation
	if err := namesDo(env, http.MethodPost, path, map[string]any{"name": name, "history": *history}, &c); err != nil {
		return err
	}
	from := "the next message"
	if *history {
		from = "the first message"
	}
	fmt.Fprintf(env.out, "added %s to %s; it reads from %s\n", msgstore.Address(name), c.Address, from)
	return nil
}

func conversationsRemove(args []string, env namesEnv) error {
	pos, err := parseNames(flag.NewFlagSet("remove", flag.ContinueOnError), args)
	if err != nil {
		return err
	}
	if len(pos) != 2 {
		return errors.New("give a conversation and a name, such as local:c1 local:reviewer")
	}
	name, err := msgstore.ParseAddress(pos[1])
	if err != nil {
		return err
	}
	path, err := conversationPath(pos[0], "/participants/"+url.PathEscape(name))
	if err != nil {
		return err
	}
	var c msgstore.Conversation
	if err := namesDo(env, http.MethodDelete, path, nil, &c); err != nil {
		return err
	}
	fmt.Fprintf(env.out, "removed %s from %s; its next send or read there is refused\n", msgstore.Address(name), c.Address)
	return nil
}

func noArguments(name string, args []string) error {
	pos, err := parseNames(flag.NewFlagSet(name, flag.ContinueOnError), args)
	if err != nil {
		return err
	}
	if len(pos) != 0 {
		return fmt.Errorf("%s takes no arguments", name)
	}
	return nil
}

func conversationsBounds(args []string, env namesEnv) error {
	if err := noArguments("bounds", args); err != nil {
		return err
	}
	var out []msgstore.Bound
	if err := namesDo(env, http.MethodGet, "/v1/bounds", nil, &out); err != nil {
		return err
	}
	return printBounds(env, out)
}

func printBounds(env namesEnv, out []msgstore.Bound) error {
	tw := tabwriter.NewWriter(env.out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "BOUND\tLIMIT\tSET")
	for _, b := range out {
		// Only a service up to 0.28.0 has a bound without a window: the
		// depth of a chain of replies.
		limit := fmt.Sprintf("%d replies deep", b.Limit)
		if b.Per != "" {
			limit = fmt.Sprintf("%d messages per %s", b.Limit, b.Per)
		}
		// A service up to 0.29.0 says nothing of a start value.
		set := "start value"
		if b.SetAt != "" {
			set = fmt.Sprintf("%s by %s; start value %d", b.SetAt, b.SetBy, b.Start)
		} else if b.Start == 0 {
			set = "fixed in this version"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\n", b.Name, limit, set)
	}
	return tw.Flush()
}

// errFixedRates and errNoRecord are a service of a release whose rates are
// constants and which keeps no record.
var (
	errFixedRates = errors.New("the rates of the running local service are fixed: upgrade it and restart `aimem serve`, then set them")
	errNoRecord   = errors.New("the running local service keeps no record of refused sends: upgrade it and restart `aimem serve`")
)

// boundsDo is namesDo with old as the answer of a service that does not
// know the route.
func boundsDo(env namesEnv, method, path string, body, v any, old error) error {
	return namesDo(namesEnv{call: func(method, path string, body any) (int, []byte, error) {
		code, data, err := env.call(method, path, body)
		var e struct {
			Error string `json:"error"`
		}
		if err == nil && code == http.StatusNotFound && (json.Unmarshal(data, &e) != nil || e.Error == "") {
			err = old
		}
		return code, data, err
	}}, method, path, body, v)
}

// rateArguments checks KIND WINDOW N and gives the route's tail and body.
// It reads no flags first, so a negative number is refused with the range.
func rateArguments(reg msgstore.Reg, args []string) (tail string, body any, err error) {
	if len(args) != 3 {
		return "", nil, errors.New("give KIND WINDOW N, such as: pair hour 20; or default in place of N for the start value")
	}
	b, err := msgstore.ParseBound(reg, args[0], args[1])
	if err != nil {
		return "", nil, err
	}
	n, err := b.ParseRate(args[2])
	if err != nil {
		return "", nil, err
	}
	body = map[string]int{"limit": n}
	if n == msgstore.RateStart {
		body = map[string]string{"limit": msgstore.RateDefault}
	}
	return "/" + b.Kind + "/" + b.Per, body, nil
}

func conversationsBound(args []string, env namesEnv) error {
	tail, body, err := rateArguments(msgstore.LocalReg, args)
	if err != nil {
		return err
	}
	var c msgstore.RateChange
	if err := boundsDo(env, http.MethodPut, "/v1/bounds"+tail, body, &c, errFixedRates); err != nil {
		return err
	}
	printRate(env, c)
	return nil
}

func printRate(env namesEnv, c msgstore.RateChange) {
	start := fmt.Sprintf("the start value is %d", c.Start)
	if c.SetAt == "" {
		start = "the start value"
	}
	fmt.Fprintf(env.out, "%s: %d messages per %s (%s), was %d. In force from the next send.\n", c.Name, c.Limit, c.Per, start, c.Was)
	if c.Limit == 0 {
		fmt.Fprintln(env.out, "Every message marked critical is refused; any other is sent as before.")
	}
	if c.Decides != "" {
		fmt.Fprintf(env.out, "The minute's rate is above the hour's, so %s decides.\n", c.Decides)
	}
}

// recordAnswer is a page of the record, a local service's or a hub's.
type recordAnswer struct {
	Entries []msgstore.BoundEntry `json:"entries"`
	Next    int64                 `json:"next_cursor"`
}

// recordQuery is the query of --before, "" for the newest page.
func recordQuery(before string, given bool) (string, error) {
	if !given {
		return "", nil
	}
	n, ok := msgstore.PositiveNumber(before)
	if !ok {
		return "", errors.New("--before takes the ID that this command gave for the older entries")
	}
	return fmt.Sprintf("?limit=50&before=%d", n), nil
}

func conversationsRefused(args []string, env namesEnv) error {
	fs := flag.NewFlagSet("refused", flag.ContinueOnError)
	before := fs.String("before", "", "")
	pos, err := parseNames(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 0 {
		return errors.New("refused takes no arguments but --before ID")
	}
	given := false
	fs.Visit(func(*flag.Flag) { given = true })
	q, err := recordQuery(*before, given)
	if err != nil {
		return err
	}
	var out recordAnswer
	if err := boundsDo(env, http.MethodGet, "/v1/bounds/record"+q, nil, &out, errNoRecord); err != nil {
		return err
	}
	return printRecord(env, out, q != "")
}

// printRecord prints a page; older says that it was asked for with --before.
func printRecord(env namesEnv, out recordAnswer, older bool) error {
	if len(out.Entries) == 0 && older {
		fmt.Fprintln(env.out, "no older entries")
		return nil
	}
	if len(out.Entries) == 0 {
		fmt.Fprintln(env.out, "no send was refused at a bound and no rate was changed in the last 30 days")
		return nil
	}
	tw := tabwriter.NewWriter(env.out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tFIRST\tLAST\tBOUND\tBY\tWHAT")
	for _, e := range out.Entries {
		what := ""
		if e.Kind == "rate" {
			mark := func(n int, start bool) string {
				if start {
					return fmt.Sprintf("%d (start value)", n)
				}
				return fmt.Sprint(n)
			}
			what = "rate set to " + mark(e.Limit, e.LimitStart) + ", was " + mark(e.Was, e.WasStart)
		} else {
			conv := e.Conversation
			if conv == "" {
				conv = "a new conversation"
			}
			to := strings.Join(e.To, ", ")
			if e.Reached > len(e.To) {
				to += fmt.Sprintf(" and %d more", e.Reached-len(e.To))
			}
			if to == "" {
				to = "no deliverable recipients" // every one was disabled
			}
			what = fmt.Sprintf("refused %d at the limit %d, in %s to %s", e.Count, e.Limit, conv, to)
			if e.FreeAt != "" {
				what += "; free at " + e.FreeAt
			}
		}
		fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\t%s\n", e.ID, e.First, e.Last, e.Bound, e.By, what)
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	if out.Next > 0 {
		fmt.Fprintf(env.out, "older entries: run this command again with --before %d\n", out.Next)
	}
	return nil
}

func conversationsHeld(args []string, env namesEnv) error {
	if err := noArguments("held", args); err != nil {
		return err
	}
	var out []msgstore.Hold
	if err := namesDo(env, http.MethodGet, "/v1/holds", nil, &out); err != nil {
		return err
	}
	if len(out) == 0 {
		fmt.Fprintln(env.out, "no conversation is held")
		return nil
	}
	return printHolds(env, out)
}

// printHolds is the local listing of holds. The hub's listing
// (heldConversations) adds each hold's number.
func printHolds(env namesEnv, out []msgstore.Hold) error {
	tw := tabwriter.NewWriter(env.out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "CONVERSATION\tBOUND\tREACHED BY\tHELD AT\tREFUSED\tLAST REFUSED")
	for _, h := range out {
		fmt.Fprintf(tw, "%s\t%s (%d)\t%s\t%s\t%d\t%s\n", h.Conversation, h.Bound, h.Limit, h.By, h.HeldAt, h.Refused, h.LastRefused)
	}
	return tw.Flush()
}

// releaseNext is the sentence a release prints on what happens next for
// the names whose sends the hold refused.
const releaseNext = "Each name whose send was refused while the conversation was held, and that is still a participant, is sent the service's notice of the release: it reads it at its next start or prompt, or, with waking on, the notice wakes it once when it is idle first, and that wake counts within its bound."

func conversationsRelease(args []string, env namesEnv) error {
	pos, err := parseNames(flag.NewFlagSet("release", flag.ContinueOnError), args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return errors.New("give a conversation, such as local:c1")
	}
	path, err := conversationPath(pos[0], "/release")
	if err != nil {
		return err
	}
	var h msgstore.Hold
	if err := namesDo(env, http.MethodPost, path, nil, &h); err != nil {
		return err
	}
	fmt.Fprintf(env.out, "released %s, held at the bound %s (%d) since %s; sends refused while held: %d\n", h.Conversation, h.Bound, h.Limit, h.HeldAt, h.Refused)
	fmt.Fprintln(env.out, releaseNext)
	return nil
}
