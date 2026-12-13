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

// gitTimeout bounds each git call the gate makes.
const gitTimeout = 2 * time.Second

// errNoGit is the gate's answer where git cannot be run.
var errNoGit = errors.New("git cannot be run")

// gitOut runs git in dir and returns its trimmed output; tests replace it.
var gitOut = func(dir string, args ...string) (string, int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.Output()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return strings.TrimSpace(string(out)), exit.ExitCode(), nil
	}
	if err != nil {
		return "", -1, errNoGit
	}
	return strings.TrimSpace(string(out)), 0, nil
}

// branchState is what the gate learned about one git checkout in a run.
type branchState struct {
	branch string // "" for a detached HEAD
	docs   string // the documents branch; "" when it cannot be told
	err    error  // errNoGit, or nil
}

// docGate holds the gate's answers for one run of an automatic writer.
type docGate struct {
	checkouts map[string]branchState
	noGit     bool // git could not be run for a file inside a checkout
}

// gateFor returns the client's gate, made on first use in this run.
func (c *Client) gateFor() *docGate {
	if c.gate == nil {
		c.gate = &docGate{checkouts: map[string]branchState{}}
	}
	return c.gate
}

// autoGate says why an automatic writer leaves the bound file rel of the
// checkout projectDir alone ("git tracks it, and ... not the documents
// branch ..."), or "" when it may move it. Only a file that git tracks in
// its own checkout is gated; the hand commands never ask.
func (c *Client) autoGate(projectDir, rel string) string {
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
	_, code, err := gitOut(top, "ls-files", "--error-unmatch", "--", filepath.ToSlash(inTop))
	if err != nil {
		g.noGit = true
		return "" // without git: as before, said once (noteNoGitOnce)
	}
	if code != 0 {
		return "" // untracked or ignored: as before
	}
	st, ok := g.checkouts[top]
	if !ok {
		st = branchOf(top, ident.DocsBranch(projectDir))
		g.checkouts[top] = st
	}
	switch {
	case st.err != nil:
		g.noGit = true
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

// AutoGate is autoGate for the session start's creation of a missing
// handoff.
func (c *Client) AutoGate(projectDir, rel string) string { return c.autoGate(projectDir, rel) }

// DocGateError is a bound document an automatic writer did not publish
// because git tracks it off the documents branch (autoGate).
type DocGateError struct{ Name, Reason string }

func (e *DocGateError) Error() string {
	return fmt.Sprintf("%s; `aimem docs push %s` publishes it by hand", e.Reason, e.Name)
}

// branchOf reads the checked-out branch of the git checkout top and its
// documents branch: field, else the branch origin/HEAD names.
func branchOf(top, field string) branchState {
	head, code, err := gitOut(top, "symbolic-ref", "-q", "--short", "HEAD")
	if err != nil {
		return branchState{err: err}
	}
	st := branchState{docs: field}
	if code == 0 {
		st.branch = head
	}
	if st.docs == "" {
		ref, code, err := gitOut(top, "symbolic-ref", "-q", "--short", "refs/remotes/origin/HEAD")
		if err != nil {
			return branchState{err: err}
		}
		if code == 0 {
			st.docs = strings.TrimPrefix(ref, "origin/")
		}
	}
	return st
}

// noGitLine is the one line for a run that could not tell a tracked file
// from an untracked one because git could not be run: the documents moved
// as before.
func (c *Client) noGitLine() string {
	if c.gate == nil || !c.gate.noGit {
		return ""
	}
	return "aimem: git cannot be run here, so the shared documents move between the hub and this checkout on any branch, as before; a draft that git tracks on a feature branch is published too"
}

// noteNoGitOnce notes NoGitLine once per session: a marker file under the
// state root names the session. Without a session it notes every run.
func (c *Client) noteNoGitOnce(projectID, session string) {
	line := c.noGitLine()
	if line == "" {
		return
	}
	if session != "" {
		d := filepath.Join(recordDir(c.root, projectID), "told-nogit")
		p := filepath.Join(d, hashBody([]byte(session))[:16])
		if _, err := os.Stat(p); err == nil {
			return
		}
		if os.MkdirAll(d, 0o700) == nil {
			_ = os.WriteFile(p, nil, 0o600)
		}
	}
	c.note("%s", line)
}
