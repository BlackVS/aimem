package main

// aimem conversations: the operator's view of the local conversations
// between named agents (docs/DESIGN-agent-messaging.md, sections 4.2 and 8;
// docs/MESSAGES.md), and the operator's admission of a name. Agents send and
// read through the MCP tools send and find; none of these commands is
// offered there. They show who wrote to whom and each recipient's status,
// never a message's text.

import (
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
  bounds                  the flood control's bounds: the messages per minute
                          and per hour of a sender, a conversation and a
                          pair
  held                    the conversations on hold, with the bound that
                          held each and the sends refused since
  release CONV            end a conversation's hold; the count that held
                          it starts again from now. A loop that goes on can
                          be held again, at the same or another bound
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
	tw := tabwriter.NewWriter(env.out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "BOUND\tLIMIT")
	for _, b := range out {
		// Only a service up to 0.28.0 has a bound without a window: the
		// depth of a chain of replies.
		limit := fmt.Sprintf("%d replies deep", b.Limit)
		if b.Per != "" {
			limit = fmt.Sprintf("%d messages per %s", b.Limit, b.Per)
		}
		fmt.Fprintf(tw, "%s\t%s\n", b.Name, limit)
	}
	return tw.Flush()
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
