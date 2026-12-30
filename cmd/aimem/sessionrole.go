package main

// The start text's first block: the session's name, its role in the
// project, its lead or those who report to it, and the role's rule
// (docs/DESIGN-simple-team.md, section 5). The name is the one delivery,
// send and find use, the record the local service's, the rule the project's
// process on its hub. What cannot be read is said, never guessed.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"aimem/internal/ident"
	"aimem/internal/msgstore"
	"aimem/internal/process"
	"aimem/internal/processctx"
)

const (
	// roleLineLimit bounds the block's first line in bytes. With a rule at
	// its largest (process.MaxRoleTextBytes) the block stays within what a
	// client shows of a start text over its limit (sessionHeadLimit).
	roleLineLimit = 590
	// roleNames is the most names of reporting members it gives.
	roleNames = 8
	// roleReason bounds the reason why a rule is missing, in bytes.
	roleReason = 300
	// roleWait bounds each of the two local reads, the hook's input and the
	// service's answer: a start does not wait on either longer.
	roleWait = 2 * time.Second
)

// roleUnread follows the reason why the role could not be read. It stops
// nobody: most named sessions are no members, and an upgrade alone leaves
// the service without an answer for a while. What a message of a lead may
// do then is said by the line above that message, and by nothing here.
const roleUnread = ". Say so once to the person at this window, and go on with what they ask. Take no task on your own until the role has been read: once the cause is gone, a /clear typed here reads it again."

// roleEnv is what the block reads, so a test can run it against a real
// service with its own root and process.
type roleEnv struct {
	call   operatorCall
	root   string
	getenv func(string) string
	load   func(dir string) *processctx.Result
	wait   time.Duration
}

// startFolder is the folder whose name the session has, as `aimem deliver`
// finds it from the same input. Without an input that can be read it is the
// current directory.
func startFolder(in io.Reader, getenv func(string) string, wait time.Duration) string {
	read := make(chan hookInput, 1)
	go func() {
		var h hookInput
		if in == nil || json.NewDecoder(io.LimitReader(in, 1<<20)).Decode(&h) != nil {
			h = hookInput{}
		}
		read <- h
	}()
	var h hookInput
	select {
	case h = <-read:
	case <-time.After(wait):
	}
	return h.folder(".", getenv)
}

// roleBlock is the block for a session that starts in dir, or "" where it
// has no name, or its name has no member record or is disabled. member says
// that a record was read.
func roleBlock(dir string, env roleEnv) (text string, member bool) {
	id, err := msgstore.Resolve(env.root, dir, "", "", env.getenv)
	if errors.Is(err, msgstore.ErrNoName) {
		return "", false
	}
	if err != nil {
		return "aimem: this session's role in a project, if it has one, could not be read: its name (AIMEM_NAME or this checkout's name binding) cannot be read" + roleUnread, false
	}
	all, err := startMembers(env)
	if err != nil {
		return "aimem: this session's name is " + msgstore.Address(id.Name) + ". Its role in a project, if it has one, could not be read: " + err.Error() + roleUnread, false
	}
	i := slices.IndexFunc(all, func(m msgstore.Member) bool { return m.Name == id.Name })
	if i < 0 || all[i].State != "active" {
		return "", false
	}
	m := all[i]
	line, lead := roleLine(m, all)
	rule, why := roleRule(m, dir, env)
	if why == "" {
		return line + "\n" + rule, true
	}
	line += "\n" + why
	switch {
	case m.Lead == "":
		line += " Tell the person here before you take work."
	case lead:
		line += " Start no new work. Send " + msgstore.Address(m.Lead) + " this line, marked important, and wait. Until you have your rule, answer your lead's messages and act on nothing else they ask but a stop."
	}
	return line, true
}

// startMembers reads the member records from the local service.
func startMembers(env roleEnv) ([]msgstore.Member, error) {
	type answer struct {
		code int
		data []byte
		err  error
	}
	silent := errors.New("the local aimem service does not answer; it may be starting, else the person starts it again")
	got := make(chan answer, 1)
	go func() {
		code, data, err := env.call(http.MethodGet, "/v1/members", nil)
		got <- answer{code, data, err}
	}()
	var a answer
	select {
	case a = <-got:
	case <-time.After(env.wait):
		return nil, silent
	}
	var out struct {
		Members *[]msgstore.Member `json:"members"`
	}
	switch {
	case a.err != nil:
		return nil, silent
	case a.code == http.StatusNotFound:
		return nil, errors.New("the local aimem service is older than this command and has no member records, until the person restarts it with this release")
	case a.code != http.StatusOK || json.Unmarshal(a.data, &out) != nil || out.Members == nil:
		return nil, fmt.Errorf("the local aimem service answered HTTP %d without the member records", a.code)
	}
	return *out.Members, nil
}

// roleLine is the block's first line. lead says that m has a lead that is
// active.
func roleLine(m msgstore.Member, all []msgstore.Member) (line string, lead bool) {
	line = fmt.Sprintf("aimem: you are %s, the %s of project %s.", msgstore.Address(m.Name), m.Role, m.Project)
	switch to := msgstore.Address(m.Lead); {
	case m.Lead == "" && !m.Sole:
		line += " You answer to the person."
	case m.Lead == "":
	case slices.ContainsFunc(all, func(o msgstore.Member) bool { return o.Name == m.Lead && o.State == "active" }):
		line, lead = line+" Your lead is "+to+".", true
	default:
		line += " Your recorded lead " + to + " is disabled: start no work, say this here and wait. The person enables it again, or sets up a new one and then records it with `aimem wire --member` for this name."
	}
	var names []string
	for _, o := range all {
		if o.Lead == m.Name && o.Name != m.Name && o.State == "active" {
			names = append(names, msgstore.Address(o.Name))
		}
	}
	slices.Sort(names)
	switch {
	case len(names) > 0:
		line += reporting(names, roleLineLimit-len(line))
	case m.Sole:
		line += " No active name reports to you."
	}
	return line, lead
}

// reporting names those who report to the session, at most roleNames of them
// and within room bytes, and counts the rest.
func reporting(names []string, room int) string {
	const how = ": call find with names: true."
	for n := min(len(names), roleNames); n > 0; n-- {
		s := " Reporting to you: " + strings.Join(names[:n], ", ")
		if rest := len(names) - n; rest > 0 {
			s += fmt.Sprintf(", and %d more", rest) + how
		} else {
			s += "."
		}
		if len(s) <= room {
			return s
		}
	}
	return fmt.Sprintf(" Reporting to you: %d names", len(names)) + how
}

// roleRule is the text of m's role in the process of the folder's project,
// or why there is none to show, as one sentence.
func roleRule(m msgstore.Member, dir string, env roleEnv) (rule, why string) {
	cannot := func(err string) (string, string) {
		return "", "Your role's rule could not be read: " + shortReason(err) + "."
	}
	hub, err := ident.ProjectHubNameStrict(dir)
	if err != nil {
		return cannot(err.Error())
	}
	project, err := ident.ProjectID(dir)
	if err != nil {
		return cannot(err.Error())
	}
	// The record names the hub; a folder that names none is on the default.
	named, err := memberHub(env.root, hub)
	if err != nil {
		return cannot(err.Error())
	}
	if project != m.Project || named != m.Hub {
		return "", fmt.Sprintf("Your record is of the hub %s, and this folder now works with project %s on the hub %s, so your role's rule is not shown.", m.Hub, project, named)
	}
	r := env.load(dir)
	if r.Set == nil {
		return cannot(r.Detail)
	}
	roles, err := process.Roles(r.Set.Templates)
	if err != nil {
		return cannot(err.Error())
	}
	role, ok := roles[m.Role]
	if !ok {
		return "", "The project's process has no rule for this role."
	}
	return strings.Join(role.Text, "\n"), ""
}

// shortReason is a reason from outside as part of one line.
func shortReason(s string) string {
	s = strings.TrimRight(strings.Join(strings.FieldsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || msgstore.IsLineBreak(r) }), " "), ".")
	if s == "" {
		return "no reason was given"
	}
	if len(s) <= roleReason {
		return s
	}
	n := roleReason
	for !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "..."
}
