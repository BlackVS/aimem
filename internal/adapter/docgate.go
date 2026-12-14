package adapter

// The documents branch (task 01a26ee4). A bound document that git tracks
// moves between the hub and a checkout automatically only while the git
// checkout holding the file has the documents branch checked out: the
// "docs_branch" field of the binding, else the branch origin/HEAD names. A
// draft on a feature branch is neither published by a checkpoint nor
// overwritten by the sync. A file git does not track (a session handoff)
// and a file outside any git checkout move as before, and the hand
// commands are not gated at all.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"aimem/internal/ident"
)

// gitTimeout bounds each git call the gate makes; tests shorten it.
var gitTimeout = 2 * time.Second

// errNoGit is the gate's answer where the git program cannot be started.
var errNoGit = errors.New("git cannot be run")

// gitResult is git's answer: its output, exit code and first error line.
type gitResult struct {
	Out, Stderr string
	Code        int
}

// gitUnclearError is a git call that gave no answer the gate can read: it
// did not finish within gitTimeout, or exited with a code the call does
// not define as yes or no.
type gitUnclearError struct{ What string }

func (e *gitUnclearError) Error() string { return e.What }

// gitOut runs git in dir; tests replace it. A call killed at the timeout
// is an error, never an exit code: on Windows a killed process reports 1,
// which ls-files would mean as "not tracked".
var gitOut = func(dir string, args ...string) (gitResult, error) {
	ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return gitResult{}, &gitUnclearError{fmt.Sprintf("git %s did not answer within %s", args[0], gitTimeout)}
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		line, _, _ := strings.Cut(strings.TrimSpace(string(exit.Stderr)), "\n")
		return gitResult{Out: strings.TrimSpace(string(out)), Stderr: strings.TrimSpace(line), Code: exit.ExitCode()}, nil
	}
	if err != nil {
		return gitResult{}, errNoGit
	}
	return gitResult{Out: strings.TrimSpace(string(out))}, nil
}

// unclear describes a git answer the gate cannot read as yes or no.
func unclear(args string, r gitResult) error {
	what := fmt.Sprintf("git %s exited %d", args, r.Code)
	if r.Stderr != "" {
		what += ": " + r.Stderr
	}
	return &gitUnclearError{what}
}

// branchState is what the gate learned about one git checkout in a run.
type branchState struct {
	branch string // "" for a detached HEAD
	docs   string // the documents branch; "" when it cannot be told
	err    error  // errNoGit or a *gitUnclearError: git could not tell
}

// docGate holds the gate's answers for one run of an automatic writer.
type docGate struct {
	checkouts map[string]branchState // by git top and documents-branch field
	icase     map[string]bool        // by git top: core.ignorecase
	lines     []string               // what the run could not tell, to say
}

// gateFor returns the client's gate, made on first use in this run.
func (c *Client) gateFor() *docGate {
	if c.gate == nil {
		c.gate = &docGate{checkouts: map[string]branchState{}, icase: map[string]bool{}}
	}
	return c.gate
}

// freshGate forgets what the gate learned about branches, so a phase of a
// run reads them afresh: a checkout may switch branch between the sync's
// receive and publish phases. The lines still to be said are kept.
func (c *Client) freshGate() {
	if c.gate != nil {
		c.gate.checkouts = map[string]branchState{}
		c.gate.icase = map[string]bool{}
	}
}

// couldNotTell keeps the line for a file whose place git could not tell:
// it moves as before, and the run says so (NoteGateLines).
func (g *docGate) couldNotTell(top, rel string, err error) {
	line := "aimem: git cannot be run here, so the shared documents move between the hub and this checkout on any branch, as before; a draft that git tracks on a feature branch is published too"
	if !errors.Is(err, errNoGit) {
		line = fmt.Sprintf("aimem: git could not tell whether %s in %s is tracked, or which branch is checked out (%v), so it moves between the hub and this checkout as before, on any branch", rel, top, err)
	}
	for _, l := range g.lines {
		if l == line {
			return
		}
	}
	g.lines = append(g.lines, line)
}

// autoGate says why an automatic writer leaves the bound file rel of the
// checkout projectDir alone ("git tracks it, and ... not the documents
// branch ..."), or "" when it may move it. Only a file that git tracks in
// its own checkout, other than the handoff, is gated; the hand commands
// never ask. Where git gives
// no answer it can read, the file moves as before, and that is said.
func (c *Client) autoGate(projectDir, rel string) string {
	// The handoff is session state, not a document reviewed on a branch: it
	// moves on any branch, tracked or not (the owner's decision, task
	// comment 868).
	if ident.DocName(rel) == ident.HandoffName {
		return ""
	}
	// The commands pass "." for the current checkout: an absolute path,
	// or the file could not be placed in its git checkout below.
	abs, err := filepath.Abs(filepath.Join(projectDir, filepath.FromSlash(rel)))
	if err != nil {
		return ""
	}
	top := ident.CheckoutDir(filepath.Dir(abs))
	if top == "" {
		return "" // not in git: as before
	}
	inTop, err := filepath.Rel(top, abs)
	if err != nil {
		return ""
	}
	g := c.gateFor()
	// On a checkout whose filesystem ignores case (core.ignorecase, set by
	// git itself on Windows and macOS), a binding may name the file in
	// another case than git tracks it: matched without case there, as the
	// filesystem matches it.
	icase, ok := g.icase[top]
	if !ok {
		r, err := gitOut(top, "config", "--bool", "core.ignorecase")
		switch {
		case err != nil:
			g.couldNotTell(top, rel, err)
			return ""
		case r.Code != 0 && r.Code != 1:
			g.couldNotTell(top, rel, unclear("config core.ignorecase", r))
			return ""
		}
		icase = r.Code == 0 && r.Out == "true"
		g.icase[top] = icase
	}
	spec := filepath.ToSlash(inTop)
	if icase {
		spec = ":(icase)" + spec
	}
	r, err := gitOut(top, "ls-files", "--error-unmatch", "--", spec)
	switch {
	case err != nil:
		g.couldNotTell(top, rel, err)
		return ""
	case r.Code == 1:
		return "" // not tracked: as before
	case r.Code != 0:
		g.couldNotTell(top, rel, unclear("ls-files", r))
		return ""
	}
	field := ident.DocsBranch(projectDir)
	key := top + "\x00" + field
	st, ok := g.checkouts[key]
	if !ok {
		st = branchOf(top, field)
		g.checkouts[key] = st
	}
	switch {
	case st.err != nil:
		g.couldNotTell(top, rel, st.err)
		return ""
	case st.branch == "":
		return fmt.Sprintf("git tracks %s, and %s has no branch checked out (detached HEAD)", rel, top)
	case st.docs == "":
		return fmt.Sprintf("git tracks %s, and the documents branch of %s cannot be told (no \"docs_branch\" in .aimem.json and no origin/HEAD)", rel, top)
	case st.branch != st.docs:
		return fmt.Sprintf("git tracks %s, and %s has branch %s checked out, not the documents branch %s", rel, top, st.branch, st.docs)
	}
	return ""
}

// DocGateError is a bound document an automatic writer did not publish
// because git tracks it off the documents branch (autoGate).
type DocGateError struct{ Name, Reason string }

func (e *DocGateError) Error() string {
	return fmt.Sprintf("%s; `aimem docs push %s` publishes it by hand", e.Reason, e.Name)
}

// branchOf reads the checked-out branch of the git checkout top and its
// documents branch: field, else the branch origin/HEAD names. With -q,
// symbolic-ref exits 1 for a ref that is not symbolic (a detached HEAD, no
// origin/HEAD); any other answer is git failing to tell.
func branchOf(top, field string) branchState {
	r, err := gitOut(top, "symbolic-ref", "-q", "--short", "HEAD")
	switch {
	case err != nil:
		return branchState{err: err}
	case r.Code != 0 && r.Code != 1:
		return branchState{err: unclear("symbolic-ref HEAD", r)}
	}
	st := branchState{docs: field}
	if r.Code == 0 {
		st.branch = r.Out
	}
	if st.docs == "" {
		r, err := gitOut(top, "symbolic-ref", "-q", "--short", "refs/remotes/origin/HEAD")
		switch {
		case err != nil:
			return branchState{err: err}
		case r.Code != 0 && r.Code != 1:
			return branchState{err: unclear("symbolic-ref origin/HEAD", r)}
		case r.Code == 0:
			st.docs = strings.TrimPrefix(r.Out, "origin/")
		}
	}
	return st
}

// GateLines is what this run could not tell, as lines to say.
func (c *Client) GateLines() []string {
	if c.gate == nil {
		return nil
	}
	return c.gate.lines
}

// NoteGateLines notes GateLines, each once: once per session where there
// is one, else once a day (the periodic sync, the session start).
func (c *Client) NoteGateLines(projectID, session string) {
	for _, line := range c.GateLines() {
		key := session
		if key == "" {
			key = "day " + docNow().UTC().Format("2006-01-02")
		}
		d := filepath.Join(recordDir(c.root, projectID), "told-nogit")
		p := filepath.Join(d, hashBody([]byte(key + "\x00" + line))[:16])
		if _, err := os.Stat(p); err == nil {
			continue
		}
		if os.MkdirAll(d, 0o700) == nil {
			_ = os.WriteFile(p, nil, 0o600)
		}
		c.note("%s", line)
	}
	if c.gate != nil {
		c.gate.lines = nil
	}
}

// toldOnce reports whether the line about value (a text's hash, a hub
// revision) for the document name of checkout dir, of the given kind, was
// said already, and records it as said. It is kept beside the checkout's
// record, never in it, so a skip changes nothing the sync later reads.
func (c *Client) toldOnce(projectID, dir, name, kind, value string) bool {
	if c.toldAlready(projectID, dir, name, kind, value) {
		return true
	}
	if p := c.toldPath(projectID, dir, name, kind); p != "" && os.MkdirAll(filepath.Dir(p), 0o700) == nil {
		_ = os.WriteFile(p, []byte(value), 0o600)
	}
	return false
}

// toldAlready is toldOnce without recording.
func (c *Client) toldAlready(projectID, dir, name, kind, value string) bool {
	p := c.toldPath(projectID, dir, name, kind)
	if p == "" {
		return false
	}
	b, err := os.ReadFile(p)
	return err == nil && string(b) == value
}

func (c *Client) toldPath(projectID, dir, name, kind string) string {
	if !docNamePattern.MatchString(name) {
		return ""
	}
	return filepath.Join(recordDir(c.root, projectID), checkoutKey(dir)+".told."+name+"."+kind)
}
