package main

// aimem conversations hub: the hub's administrator's view of the hub's
// conversations (docs/DESIGN-agent-messaging.md, sections 4, 6 and 10,
// part H2), and its admission of a hub name and release of a hold. They
// speak to the hub over TLS only, with the admin credential in a file, as
// the administrator's `aimem names hub` commands do. Agents send and read
// through the hub with their session's claim; none of these commands is
// theirs. They never print a message's text.

import (
	"errors"
	"flag"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"text/tabwriter"

	"aimem/internal/msgstore"
)

const conversationsHubUsage = `usage: aimem conversations hub <command> --hub https://HOST:PORT --admin-token-file PATH [--hub-ca-file PATH | --hub-pin sha256-BASE64]

The hub's conversations between hub names. Hub names write and read them
through the hub with their session's claim; these commands are the hub
administrator's. They never print a message's text.

  list                    every hub conversation, newest first, with its
                          participants
  show CONV               one conversation (hub:cN): its admission record
                          and each message's sender, subject and statuses
  add CONV NAME [--with-history]
                          admit a hub name of the conversation's owner; it
                          reads from the next message, or from the first
                          with --with-history
  remove CONV NAME        take a name out; it is refused both the send and
                          the read at its next call
  bounds                  the hub's rate bounds in force, and who set each
                          that is not the start value
  bound KIND WINDOW N     set a rate for every hub conversation: KIND is
                          sender, conversation or pair, WINDOW is minute or
                          hour, N is 1 to 10000, or default for the start
                          value. In force from the next send
  refused [--before ID]   the hub's record: the sends refused at a bound and
                          the changes of a rate, newest first
  held                    the hub conversations on hold, with each hold's
                          number. Only a hub up to 0.29.0 holds one; a later
                          one only refuses a send that is past a bound
  release CONV --hold N   end the hold numbered N on such a hub, as held
                          shows it, and no other
`

// errNoHubConversations is a hub of a release without the hub's
// conversation routes.
var errNoHubConversations = errors.New("this hub's release has no hub conversations: upgrade the hub to a release with them")

func conversationsHub(args []string, env namesEnv) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		fmt.Fprint(env.out, conversationsHubUsage)
		if len(args) == 0 {
			return errors.New("aimem conversations hub needs a command")
		}
		return nil
	}
	cmd, rest := args[0], args[1:]
	fs := flag.NewFlagSet("conversations hub "+cmd, flag.ContinueOnError)
	hub := fs.String("hub", "", "")
	tokenFile := fs.String("admin-token-file", "", "")
	caFile := fs.String("hub-ca-file", "", "")
	pin := fs.String("hub-pin", "", "")
	history := fs.Bool("with-history", false, "")
	hold := fs.Int64("hold", 0, "")
	before := fs.String("before", "", "")
	if cmd == "bound" && slices.ContainsFunc(rest, func(a string) bool { return len(a) > 1 && a[0] == '-' && a[1] >= '0' && a[1] <= '9' }) {
		// A negative number would be read as a flag, and repeated.
		_, err := msgstore.StartRates(msgstore.HubReg)[0].ParseRate("")
		return err
	}
	pos, err := parseNames(fs, rest)
	if err != nil && cmd == "bound" {
		// The parser's error repeats what stands in place of the rate.
		return errors.New("give KIND WINDOW N, and no options but --hub, --admin-token-file, --hub-ca-file and --hub-pin, each with its value")
	}
	if err != nil {
		return err
	}
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	args1 := map[string]int{"list": 0, "show": 1, "add": 2, "remove": 2, "held": 0, "release": 1, "bounds": 0, "bound": 3, "refused": 0}
	want, known := args1[cmd]
	if !known {
		return fmt.Errorf("unknown conversations hub command %q (aimem conversations hub help)", cmd)
	}
	if set["with-history"] && cmd != "add" {
		return fmt.Errorf("conversations hub %s does not take --with-history", cmd)
	}
	if set["hold"] && cmd != "release" {
		return fmt.Errorf("conversations hub %s does not take --hold", cmd)
	}
	if set["before"] && cmd != "refused" {
		return fmt.Errorf("conversations hub %s does not take --before", cmd)
	}
	var tail, query string
	var body any
	switch cmd {
	case "bound":
		if tail, body, err = rateArguments(msgstore.HubReg, pos); err != nil {
			return err
		}
	case "refused":
		if query, err = recordQuery(*before, set["before"]); err != nil {
			return err
		}
	}
	if len(pos) != want {
		switch want {
		case 0:
			return fmt.Errorf("conversations hub %s takes no arguments", cmd)
		case 1:
			return errors.New("give one conversation, such as hub:c1")
		}
		return errors.New("give a conversation and a name, such as hub:c1 hub:reviewer")
	}
	var conv, name string
	var num int64
	if want == 1 || want == 2 {
		if num, err = msgstore.HubReg.ParseConv(pos[0]); err != nil {
			return err
		}
		conv = fmt.Sprintf("c%d", num)
	}
	if want == 2 {
		if name, err = msgstore.HubReg.ParseName(pos[1]); err != nil {
			return err
		}
	}
	// The number is never looked up here: a command repeated after a lost
	// answer would then end the hold that came after the one it meant.
	if cmd == "release" && *hold <= 0 {
		return errors.New("give the number of the hold to release with --hold N; `aimem conversations hub held` shows it")
	}
	if *tokenFile == "" {
		return fmt.Errorf("conversations hub %s is the hub administrator's: give --hub https://HOST:PORT and --admin-token-file PATH", cmd)
	}
	ic, err := newIdentityClient(*hub, *tokenFile, *caFile, *pin)
	if err != nil {
		return err
	}
	c := &hubNamesClient{identityClient: ic, admin: true, noRoutes: errNoHubConversations}
	path := "/v1/hub/conversations/" + url.PathEscape(conv)
	switch cmd {
	case "list":
		return c.listConversations(env)
	case "show":
		var out msgstore.Conversation
		if err := c.hubCall(http.MethodGet, path, nil, http.StatusOK, &out); err != nil {
			return err
		}
		printConversationIn(env, msgstore.HubReg, out)
		return nil
	case "add":
		// The answer is the whole conversation, which may be larger than
		// the client reads: the status says the change was made, and the
		// answer is not read.
		if err := c.hubCall(http.MethodPost, path+"/participants", map[string]any{"name": name, "history": *history}, http.StatusOK, nil); err != nil {
			return err
		}
		from := "the next message"
		if *history {
			from = "the first message"
		}
		fmt.Fprintf(env.out, "added %s to %s; it reads from %s\n", msgstore.HubReg.Name(name), msgstore.HubReg.Conv(num), from)
		return nil
	case "remove":
		if err := c.hubCall(http.MethodDelete, path+"/participants/"+url.PathEscape(name), nil, http.StatusOK, nil); err != nil {
			return err
		}
		fmt.Fprintf(env.out, "removed %s from %s; its next send or read there is refused\n", msgstore.HubReg.Name(name), msgstore.HubReg.Conv(num))
		return nil
	case "bounds", "bound", "refused":
		c.noRoutes = errNoHubRates
		return c.rates(env, cmd, tail, query, body)
	case "held":
		return c.heldConversations(env)
	case "release":
		var h msgstore.Hold
		if err := c.hubCall(http.MethodPost, path+"/release", map[string]int64{"hold": *hold}, http.StatusOK, &h); err != nil {
			return err
		}
		fmt.Fprintf(env.out, "released the hold %d of %s, held at the bound %s (%d) since %s; sends refused while held: %d\n", h.Number, h.Conversation, h.Bound, h.Limit, h.HeldAt, h.Refused)
		fmt.Fprintln(env.out, hubReleaseNext)
		return nil
	}
	return nil
}

// errNoHubRates is a hub of a release whose rates are constants, which does
// not list them and keeps no record.
var errNoHubRates = errors.New("this hub's release has fixed rates, does not list them and keeps no record of refused sends: upgrade the hub")

func (c *hubNamesClient) rates(env namesEnv, cmd, tail, query string, body any) error {
	const path = "/v1/hub/bounds"
	switch cmd {
	case "bound":
		var ch msgstore.RateChange
		if err := c.hubCall(http.MethodPut, path+tail, body, http.StatusOK, &ch); err != nil {
			return err
		}
		printRate(env, ch)
		return nil
	case "refused":
		var out recordAnswer
		if err := c.hubCall(http.MethodGet, path+"/record"+query, nil, http.StatusOK, &out); err != nil {
			return err
		}
		return printRecord(env, out, query != "")
	}
	var out []msgstore.Bound
	if err := c.hubCall(http.MethodGet, path, nil, http.StatusOK, &out); err != nil {
		return err
	}
	return printBounds(env, out)
}

// hubReleaseNext is the sentence a hub release prints on what happens next
// for the names whose sends the hold refused. Waking through the hub is not
// offered, so the notice waits for the session's next fetch.
const hubReleaseNext = "Each name whose send was refused while the conversation was held, and that is still a participant, is sent the hub's notice of the release: its session reads it at its next fetch."

func (c *hubNamesClient) listConversations(env namesEnv) error {
	var out struct {
		Conversations []msgstore.Conversation `json:"conversations"`
	}
	if err := c.hubCall(http.MethodGet, "/v1/hub/conversations", nil, http.StatusOK, &out); err != nil {
		return err
	}
	if len(out.Conversations) == 0 {
		fmt.Fprintln(env.out, "no hub conversations yet; a session that holds a hub name starts one with a send")
		return nil
	}
	tw := tabwriter.NewWriter(env.out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "CONVERSATION\tMESSAGES\tSTARTED BY\tCREATED\tPARTICIPANTS")
	for _, cv := range out.Conversations {
		fmt.Fprintf(tw, "%s\t%d\t%s\t%s\t%s\n", cv.Address, cv.Messages, msgstore.HubReg.Name(cv.Creator), cv.CreatedAt, participantNamesIn(msgstore.HubReg, cv))
	}
	return tw.Flush()
}

func (c *hubNamesClient) heldConversations(env namesEnv) error {
	var out []msgstore.Hold
	if err := c.hubCall(http.MethodGet, "/v1/hub/holds", nil, http.StatusOK, &out); err != nil {
		return err
	}
	if len(out) == 0 {
		fmt.Fprintln(env.out, "no hub conversation is held")
		return nil
	}
	tw := tabwriter.NewWriter(env.out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "HOLD\tCONVERSATION\tBOUND\tREACHED BY\tHELD AT\tREFUSED\tLAST REFUSED")
	for _, h := range out {
		fmt.Fprintf(tw, "%d\t%s\t%s (%d)\t%s\t%s\t%d\t%s\n", h.Number, h.Conversation, h.Bound, h.Limit, h.By, h.HeldAt, h.Refused, h.LastRefused)
	}
	return tw.Flush()
}
