package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"time"

	"aimem/internal/clientperm"
)

const permissionsUsage = `usage: aimem permissions [--json]
       aimem permissions allow claude|codex|opencode|all
       aimem permissions revoke [--forget] claude|codex|opencode|all
       aimem permissions setup

What each agent client lets a session do with aimem's message tools, send
and find, without asking a person: a woken session has no person present,
so without it the session cannot send its reply (docs/MESSAGES.md,
"Letting a woken session reply"). This is about the clients on this
machine, not about who may use a hub (that is aimem access).

  (no verb)  show, per client, whether send and find run without asking,
             and by whose entry, and the answer recorded
  allow      write the client's documented rule for send and find in the
             user's own settings (Claude Code: permissions.allow in
             ~/.claude/settings.json; Codex: approval_mode = "approve" in
             [mcp_servers.aimem.tools.send] and .find of ~/.codex/config.toml)
  revoke     remove exactly what allow wrote; a person's own entries stay;
             --forget also drops the recorded answer (the uninstall's form)
  setup      the installers' step: with AIMEM_MESSAGE_TOOLS set
             (claude,codex,opencode, all or none) it applies that; on a
             terminal it asks once per client, default no; otherwise it
             changes nothing

OpenCode's default permissions already allow the tools: aimem writes
nothing for it.
`

// permEnv is what the permissions command reads and writes, so tests run
// it against scratch files.
type permEnv struct {
	paths    clientperm.Paths
	getenv   func(string) string
	in       io.Reader
	out      io.Writer
	terminal bool                     // in is a terminal a person answers at
	present  func(client string) bool // the client is installed
	now      func() time.Time
	wait     time.Duration // how long a question waits for its answer
	// after starts a question's wait; nil is time.After. Tests end a wait
	// on an event instead of the clock.
	after func(time.Duration) <-chan time.Time
}

// permAnswerWait is how long the installer's question waits. A terminal
// with nobody at it (a script given a terminal) gets no answer, which
// changes nothing, instead of a hung install.
const permAnswerWait = 60 * time.Second

// errPermSetup is setup's error once every client is done, when a change
// one of them needed failed, so that the installers warn.
var errPermSetup = errors.New("not every client could be set; see above")

func permissionsCmd(args []string) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	return runPermissions(args, permEnv{
		paths:    clientperm.DefaultPaths(home, stateRoot(), os.Getenv),
		getenv:   os.Getenv,
		in:       os.Stdin,
		out:      os.Stdout,
		terminal: isTerminal(os.Stdin.Fd()),
		present: func(c string) bool {
			_, err := exec.LookPath(c)
			return err == nil
		},
		now:  time.Now,
		wait: permAnswerWait,
	})
}

func runPermissions(args []string, env permEnv) error {
	if len(args) == 0 || args[0] == "--json" {
		if len(args) > 1 {
			return errors.New(permissionsUsage)
		}
		states, err := clientperm.Status(env.paths)
		if err != nil {
			return err
		}
		if len(args) == 1 {
			enc := json.NewEncoder(env.out)
			enc.SetIndent("", "  ")
			return enc.Encode(states)
		}
		for _, s := range states {
			printPermState(env.out, s)
		}
		return nil
	}
	switch args[0] {
	case "allow", "revoke":
		// revoke --forget is the uninstall's form: it also drops the
		// recorded answer, so a later install asks again.
		forget := len(args) == 3 && args[0] == "revoke" && args[1] == "--forget"
		if forget {
			args = []string{args[0], args[2]}
		}
		if len(args) != 2 {
			return errors.New(permissionsUsage)
		}
		clients, err := permClients(args[1])
		if err != nil {
			return err
		}
		change := clientperm.Allow
		if args[0] == "revoke" {
			change = clientperm.Revoke
		}
		failed := false
		for _, c := range clients {
			s, err := change(env.paths, c, env.now())
			if err != nil {
				fmt.Fprintf(env.out, "%s: %v\n", clientperm.Title(c), err)
				failed = true
				continue
			}
			if forget {
				if err := clientperm.Forget(env.paths, c); err != nil {
					return err
				}
				s.Answer, s.AnsweredAt = "", ""
			}
			fmt.Fprintln(env.out, permSummary(s))
		}
		if failed {
			return errors.New("not every client was changed; see above")
		}
		return nil
	case "setup":
		if len(args) != 1 {
			return errors.New(permissionsUsage)
		}
		return permSetup(env)
	case "help", "-h", "--help":
		fmt.Fprint(env.out, permissionsUsage)
		return nil
	}
	return errors.New(permissionsUsage)
}

// permClients expands a client argument.
func permClients(arg string) ([]string, error) {
	if arg == "all" {
		return clientperm.Clients, nil
	}
	if slices.Contains(clientperm.Clients, arg) {
		return []string{arg}, nil
	}
	return nil, fmt.Errorf("unknown client %q: claude, codex, opencode or all", arg)
}

func printPermState(w io.Writer, s clientperm.ClientState) {
	head := clientperm.Title(s.Client)
	if s.File != "" {
		head += "  " + s.File
	}
	fmt.Fprintln(w, head)
	if s.Note != "" {
		fmt.Fprintln(w, "  "+s.Note)
	}
	if s.Problem != "" {
		fmt.Fprintln(w, "  cannot read: "+s.Problem)
	}
	for _, t := range s.Tools {
		line := fmt.Sprintf("  %-5s %s", t.Tool, t.State)
		if t.Detail != "" {
			line += " (" + t.Detail + ")"
		}
		fmt.Fprintln(w, line)
	}
	if s.Answer != "" {
		fmt.Fprintf(w, "  answer: %s, %s\n", s.Answer, s.AnsweredAt)
	}
}

// permSummary is one line on a client's state after a change or at setup.
func permSummary(s clientperm.ClientState) string {
	title := clientperm.Title(s.Client)
	switch {
	case s.Client == "opencode":
		return title + ": " + s.Note
	case s.Problem != "":
		return title + ": " + s.Problem
	}
	same, ownWin := true, true
	for _, t := range s.Tools {
		same = same && t.State == s.Tools[0].State
		ownWin = ownWin && t.State == clientperm.StateOwnWin
	}
	// The combined sentences hold only where both tools have one owner: a
	// person's send beside aimem's find is said per tool, since revoke
	// takes back only aimem's.
	switch {
	case same && s.Tools[0].State == clientperm.StateAimem:
		return fmt.Sprintf("%s: a session may call aimem's send and find without asking (set by aimem; `aimem permissions revoke %s` takes it back).", title, s.Client)
	case same && s.Tools[0].State == clientperm.StateOwn:
		return fmt.Sprintf("%s: a session may call aimem's send and find without asking, by your own entries; aimem changes nothing.", title)
	case same && s.Tools[0].State == clientperm.StateBoth:
		return fmt.Sprintf("%s: a session may call aimem's send and find without asking, by aimem's entries and by your own; `aimem permissions revoke %s` removes aimem's, and yours still allow both.", title, s.Client)
	case same && ownWin:
		var own []string
		for _, t := range s.Tools {
			own = append(own, t.Tool+": "+t.Detail)
		}
		return fmt.Sprintf("%s: your own rules apply (%s), so a woken session may not be able to send its reply; aimem changes nothing.", title, strings.Join(own, "; "))
	case same:
		return permRefused(s.Client)
	}
	// The tools differ (a person's rule for one, aimem's or no entry for
	// the other): say each, so a change to one of them is not hidden.
	var parts []string
	sendAllowed, sendOwnWin := false, false
	for _, t := range s.Tools {
		part := t.Tool + ": " + t.State
		if t.Detail != "" {
			part += " (" + t.Detail + ")"
		}
		parts = append(parts, part)
		if t.Tool == "send" {
			sendAllowed = t.State == clientperm.StateAimem || t.State == clientperm.StateOwn || t.State == clientperm.StateBoth
			sendOwnWin = t.State == clientperm.StateOwnWin
		}
	}
	// A person's own rule for send may ask someone who answers, so it is
	// "may not", as in the sentence for both tools under such rules.
	then := "a woken session can send its reply"
	switch {
	case sendOwnWin:
		then = "a woken session may not be able to send its reply"
	case !sendAllowed:
		then = "a woken session cannot send its reply"
	}
	// allow writes aimem's entries only for the tools no rule decides; a
	// person's own rule, a deny included, still applies to the others.
	var open []string
	for _, t := range s.Tools {
		if t.State == clientperm.StateNotSet {
			open = append(open, t.Tool)
		}
	}
	if len(open) > 0 {
		then += fmt.Sprintf("; `aimem permissions allow %s` allows %s", s.Client, strings.Join(open, " and "))
	}
	return fmt.Sprintf("%s: %s; so %s.", title, strings.Join(parts, "; "), then)
}

// permRefused is the one sentence for a client whose session must ask.
func permRefused(client string) string {
	return fmt.Sprintf("%s: a woken session cannot send its reply: the client asks a person before aimem's send tool runs, or refuses it where nobody can answer; `aimem permissions allow %s` allows send and find without asking.",
		clientperm.Title(client), client)
}

// permQuestionFor is the question for a client's state: it names only the
// tools a yes would write, the unset ones, and says what stays as it is
// for the other. With both tools unset it is permQuestion.
func permQuestionFor(s clientperm.ClientState) string {
	var open, kept []string
	for _, t := range s.Tools {
		if t.State == clientperm.StateNotSet {
			open = append(open, t.Tool)
			continue
		}
		switch t.State {
		case clientperm.StateOwnWin:
			k := "your own rule for " + t.Tool + " stays as it is"
			if t.Tool == "send" {
				k += ", so a woken session may not be able to send its reply"
			}
			kept = append(kept, k)
		default:
			kept = append(kept, t.Tool+" is already "+t.State+" and stays so")
		}
	}
	if len(kept) == 0 {
		return permQuestion(s.Client)
	}
	can := map[string]string{
		"send": "send messages under the session's name to the names it can address",
		"find": "read that name's conversations with find, which marks the messages it reads as read",
	}
	var does []string
	for _, t := range open {
		does = append(does, can[t])
	}
	return fmt.Sprintf("%s: may a session use aimem's %s without asking? With yes, a turn that nobody watches, "+
		"started by a message from another agent, can %s. Yes allows nothing else: %s; "+
		"`aimem permissions revoke %s` takes back aimem's entries. [y/N] ",
		clientperm.Title(s.Client), strings.Join(open, " and "), strings.Join(does, ", and "), strings.Join(kept, "; "), s.Client)
}

func permQuestion(client string) string {
	return fmt.Sprintf("%s: may a session use aimem's send and find without asking? With yes, a turn that nobody watches, "+
		"started by a message from another agent, can send messages under the session's name to the names it can address, "+
		"and read that name's conversations with find, which marks the messages it reads as read. Nothing else is allowed; "+
		"`aimem permissions revoke %s` takes it back. [y/N] ", clientperm.Title(client), client)
}

// permSetup is the installers' step (docs/MESSAGES.md, "Letting a woken
// session reply"). It changes a client's file only on the operator's yes
// at a terminal or on AIMEM_MESSAGE_TOOLS naming the client; an answer
// once recorded, and a client already allowed, are not asked again.
func permSetup(env permEnv) error {
	states, err := clientperm.Status(env.paths)
	if err != nil {
		return err
	}
	if spec := strings.TrimSpace(env.getenv("AIMEM_MESSAGE_TOOLS")); spec != "" {
		return permSetupSpec(env, states, spec)
	}
	var answers <-chan string
	unanswered, failed := false, false
	for _, s := range states {
		c := s.Client
		if !env.present(c) && s.Answer == "" && !s.ByAimem() {
			continue
		}
		if c == "opencode" || s.Problem != "" || s.Allowed() || s.Answer != "" || !env.terminal || !askable(s) {
			fmt.Fprintln(env.out, permSummary(s))
			continue
		}
		if unanswered {
			// A line typed for the question before, and entered after its
			// wait ended, must not become the answer to this one.
			fmt.Fprintf(env.out, "%s: not asked, since the question before had no answer; nothing changed.\n%s\n", clientperm.Title(c), permSummary(s))
			continue
		}
		if answers == nil {
			answers = readLines(env.in)
		}
		reply, ok := permAsk(env, s, answers)
		if !ok {
			unanswered = true
			fmt.Fprintf(env.out, "\n%s: no answer; nothing changed.\n%s\n", clientperm.Title(c), permSummary(s))
			continue
		}
		switch reply {
		case permYes:
			s, err := clientperm.Allow(env.paths, c, env.now())
			if err != nil {
				failed = true
				fmt.Fprintf(env.out, "%s: the answer yes could not be recorded: %v\n", clientperm.Title(c), err)
				continue
			}
			fmt.Fprintln(env.out, permSummary(s))
			continue
		case permUnread:
			fmt.Fprintf(env.out, "%s: the answer was not read as y, yes, n or no %d times; nothing changed, and the next `aimem permissions setup` at a terminal asks again.\n%s\n",
				clientperm.Title(c), permAskings, permSummary(s))
			continue
		}
		if err := clientperm.Decline(env.paths, c, env.now()); err != nil {
			failed = true
			fmt.Fprintf(env.out, "%s: the answer no could not be recorded: %v\n", clientperm.Title(c), err)
			continue
		}
		fmt.Fprintln(env.out, permSummary(s))
	}
	if failed {
		return errPermSetup
	}
	return nil
}

// termReplies matches a terminal's replies to the queries a shell, a prompt
// or a terminal library sends at start, which can land in the answer line:
// every complete control sequence (CSI with any parameter and intermediate
// bytes), string (OSC, DCS, SOS, PM, APC, ended by BEL or ST) and SS3.
var termReplies = regexp.MustCompile(`\x1b(?:\[[\x30-\x3f]*[\x20-\x2f]*[\x40-\x7e]|[\]PX^_][^\x07\x1b]*(?:\x07|\x1b\\)|O[\x40-\x7e])`)

// permAskings is how many times one client's question is asked when its
// lines are not read as an answer.
const permAskings = 3

// permAsk asks the question for s until a line is read as an answer, at
// most permAskings times, each asking with its own wait. ok is false when
// a wait ends without a line or the input ends. The lines' bytes are never
// echoed: they may hold a terminal's control sequences.
func permAsk(env permEnv, s clientperm.ClientState, answers <-chan string) (reply permReply, ok bool) {
	after := env.after
	if after == nil {
		after = time.After
	}
	for k := 1; k <= permAskings; k++ {
		if k > 1 {
			fmt.Fprintf(env.out, "%s: the answer was not read as y, yes, n or no; asked again (%d of %d).\n", clientperm.Title(s.Client), k, permAskings)
		}
		fmt.Fprint(env.out, permQuestionFor(s))
		line := ""
		select {
		case line, ok = <-answers:
		case <-after(env.wait):
			ok = false
		}
		if !ok {
			return permUnread, false
		}
		if reply = permAnswer(line); reply != permUnread {
			return reply, true
		}
	}
	return permUnread, true
}

type permReply int

const (
	permUnread permReply = iota
	permYes
	permNo
)

// permAnswer reads a typed line. Only y, yes, n, no (ASCII letters in any
// case, with spaces, CR and LF around) and an empty line are answers; an
// empty line is no only when no terminal reply was removed from it, since a
// cut reply ending in "ESC [" or "ESC O" takes the typed letter as its final
// byte. Anything else, any other control or non-ASCII byte included, is not
// read as an answer: only those three bytes are trimmed and only A to Z are
// lowered, so no other byte can turn into an answer.
func permAnswer(line string) permReply {
	rest := termReplies.ReplaceAllString(line, "")
	lower := func(r rune) rune {
		if 'A' <= r && r <= 'Z' {
			return r + 'a' - 'A'
		}
		return r
	}
	switch a := strings.Map(lower, strings.Trim(rest, " \r\n")); {
	case a == "y" || a == "yes":
		return permYes
	case a == "n" || a == "no":
		return permNo
	case a == "" && rest == line:
		return permNo
	}
	return permUnread
}

// readLines reads in line by line in the background; the channel closes
// at the end of the input. Its reader may stay blocked on a terminal when
// setup returns: the process ends right after.
func readLines(in io.Reader) <-chan string {
	ch := make(chan string)
	go func() {
		defer close(ch)
		r := bufio.NewReader(in)
		for {
			line, err := r.ReadString('\n')
			if line != "" {
				ch <- line
			}
			if err != nil {
				return
			}
		}
	}()
	return ch
}

// askable: some tool asks and nothing of the person's decides it.
func askable(s clientperm.ClientState) bool {
	for _, t := range s.Tools {
		if t.State == clientperm.StateNotSet {
			return true
		}
	}
	return false
}

// permSetupSpec applies AIMEM_MESSAGE_TOOLS: the clients it names are
// allowed; "none" records the answer no where none is recorded; a client
// it does not name is left as it is.
func permSetupSpec(env permEnv, states []clientperm.ClientState, spec string) error {
	named := map[string]bool{}
	for _, f := range strings.FieldsFunc(spec, func(r rune) bool { return r == ',' || r == ' ' }) {
		switch {
		case f == "all":
			for _, c := range clientperm.Clients {
				named[c] = true
			}
		case f == "none" || slices.Contains(clientperm.Clients, f):
			named[f] = true
		default:
			fmt.Fprintf(env.out, "warning: AIMEM_MESSAGE_TOOLS names %q, which is not claude, codex, opencode, all or none; ignored\n", f)
		}
	}
	none, failed := named["none"], false
	if none && len(named) > 1 {
		fmt.Fprintln(env.out, "warning: AIMEM_MESSAGE_TOOLS gives none with client names; nothing is allowed")
	}
	for _, s := range states {
		c := s.Client
		switch {
		case named[c] && !none:
			s2, err := clientperm.Allow(env.paths, c, env.now())
			if err != nil {
				failed = true
				fmt.Fprintf(env.out, "%s: %v\n", clientperm.Title(c), err)
				continue
			}
			fmt.Fprintln(env.out, permSummary(s2))
		case none && c != "opencode" && s.Answer == "" && s.Problem == "" && !s.Allowed():
			if err := clientperm.Decline(env.paths, c, env.now()); err != nil {
				failed = true
				fmt.Fprintf(env.out, "%s: the answer no could not be recorded: %v\n", clientperm.Title(c), err)
				continue
			}
			fmt.Fprintln(env.out, permSummary(s))
		case env.present(c) || s.Answer != "" || s.ByAimem():
			fmt.Fprintln(env.out, permSummary(s))
		}
	}
	if failed {
		return errPermSetup
	}
	return nil
}
