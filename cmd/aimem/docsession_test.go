package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"aimem/internal/adapter"
)

// linkedWorktree lays out a linked git worktree at wt of the main checkout
// main, as `git worktree add` leaves one.
func (w *docWorld) linkedWorktree(main, wt, cfg string) string {
	w.t.Helper()
	dir := filepath.Join(w.base, filepath.FromSlash(wt))
	gitDir := filepath.Join(main, ".git", "worktrees", filepath.Base(dir))
	if err := os.MkdirAll(gitDir, 0o755); err != nil {
		w.t.Fatal(err)
	}
	w.write(dir, ".git", "gitdir: "+filepath.ToSlash(gitDir)+"\n")
	w.write(gitDir, "commondir", "../..\n")
	if cfg != "" {
		w.write(dir, ".aimem.json", cfg)
	}
	return dir
}

// The session start's creation of a missing handoff (outcome e, task
// comment 866). Each row replaces v0.22.0's hubHandoffNotice, which created
// the handoff in every checkout with its own binding of the project.
func TestHandoffCreatedOnlyWhereNothingElseGovernsTheProject(t *testing.T) {
	const pin = `{"project":"projD"}`
	cases := []struct {
		name   string
		layout func(w *docWorld) (start, elsewhere string)
	}{
		{"a single plain clone", func(w *docWorld) (string, string) {
			return w.checkout("solo", false, "", nil), ""
		}},
		{"a second clone below no other binding", func(w *docWorld) (string, string) {
			w.checkout("first", false, "", nil)
			return w.checkout("second", false, "", nil), ""
		}},
		{"a repository with its own binding inside a directory that binds the project", func(w *docWorld) (string, string) {
			top := w.checkout("W", true, "", nil)
			return w.checkout("W/repo", false, "", nil), filepath.Join(top, "docs", "SESSION-STATE.md")
		}},
		{"a repository inside a directory that binds another project", func(w *docWorld) (string, string) {
			w.checkout("V", true, `{"project":"other"}`, nil)
			return w.checkout("V/repo", false, "", nil), ""
		}},
		{"a worktree with a copied binding, below the directory that binds the project", func(w *docWorld) (string, string) {
			w.checkout("W", true, "", nil)
			repo := w.checkout("W/repo", false, "", nil)
			return w.linkedWorktree(repo, "W/wt", pin), filepath.Join(repo, "docs", "SESSION-STATE.md")
		}},
		{"a worktree elsewhere whose main checkout binds the project", func(w *docWorld) (string, string) {
			repo := w.checkout("R", false, "", nil)
			return w.linkedWorktree(repo, "elsewhere/wt", pin), filepath.Join(repo, "docs", "SESSION-STATE.md")
		}},
		{"a worktree elsewhere whose main checkout lies in a directory that binds the project", func(w *docWorld) (string, string) {
			top := w.checkout("W", true, "", nil)
			repo := w.checkout("W/plain", false, `{"project":"other"}`, nil)
			os.Remove(filepath.Join(repo, ".aimem.json"))
			return w.linkedWorktree(repo, "elsewhere/wt", pin), filepath.Join(top, "docs", "SESSION-STATE.md")
		}},
		{"a worktree with its own binding whose main checkout binds nothing", func(w *docWorld) (string, string) {
			repo := w.checkout("R", false, "", nil)
			os.Remove(filepath.Join(repo, ".aimem.json"))
			return w.linkedWorktree(repo, "elsewhere/wt", pin), ""
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := newDocWorld(t)
			a := w.checkout("A", false, "", map[string]string{handoff: "the hub's handoff\n"})
			w.publish(a)
			start, elsewhere := tc.layout(w)
			t.Chdir(start)
			n := hubHandoffNotice()
			got := w.read(start, handoff)
			if elsewhere == "" {
				if got != "the hub's handoff\n" || !strings.Contains(n, "now holds the hub's handoff") {
					t.Fatalf("the handoff was not created: %q\n%s", got, n)
				}
				return
			}
			if !strings.HasPrefix(got, "<") {
				t.Fatalf("a handoff was created where another binding governs the project: %q", got)
			}
			if !strings.Contains(n, "none is created here") || !strings.Contains(n, elsewhere) {
				t.Fatalf("the line does not name %s:\n%s", elsewhere, n)
			}
		})
	}
}

// "docs_auto": false creates no handoff at session start.
func TestHandoffNotCreatedWhenDocsAutoIsOff(t *testing.T) {
	w := newDocWorld(t)
	a := w.checkout("A", false, "", map[string]string{handoff: "the hub's handoff\n"})
	w.publish(a)
	g := w.checkout("G", false, `{"project":"projD","docs_auto":false}`, nil)
	t.Chdir(g)
	hubHandoffNotice()
	if got := w.read(g, handoff); !strings.HasPrefix(got, "<") {
		t.Fatalf("docs_auto false created the handoff: %q", got)
	}
}

// The reported case (task 01a26ee4): a main checkout on the documents
// branch and a linked worktree on a feature branch, both binding the
// project, with the bound document tracked by git. The worktree's draft
// is edited before or after its first sync; then checkpoints of both and
// periodic syncs alternate. v0.19.0 wrote 13 revisions and v0.22.0 up to
// 8; now the hub keeps the one published from the documents branch, the
// main checkout keeps its text and the draft stays the branch's.
func TestReportedCaseFeatureWorktreeWritesNoRevision(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	for _, editFirst := range []bool{true, false} {
		t.Run(map[bool]string{true: "edit before the first sync", false: "edit after the first sync"}[editFirst], func(t *testing.T) {
			w := newDocWorld(t)
			git := func(dir string, args ...string) {
				t.Helper()
				cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@e", "-c", "core.autocrlf=false", "-C", dir}, args...)...)
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("git %v: %v\n%s", args, err, out)
				}
			}
			const bind = `{"project":"projD","hub":"h","docs":["docs/DESIGN.md"]}`
			src := filepath.Join(w.base, "src")
			w.write(src, "docs/DESIGN.md", "v1\n")
			w.write(src, ".gitignore", ".aimem.json\n")
			git(src, "init", "-q", "-b", "main")
			git(src, "add", "-A")
			git(src, "commit", "-q", "-m", "one")
			origin := filepath.Join(w.base, "origin.git")
			git(w.base, "clone", "-q", "--bare", src, origin)
			main := filepath.Join(w.base, "repo")
			git(w.base, "clone", "-q", origin, main)
			w.write(main, ".aimem.json", bind)
			wt := filepath.Join(w.base, "wt")
			git(main, "worktree", "add", "-q", "-b", "feat", wt)
			w.write(wt, ".aimem.json", bind)

			auto := func(dir, who string) {
				c := adapter.NewClient(w.root)
				for _, r := range c.PublishDocsAuto(dir, docProject, "h", who) {
					// Held back, and never written: off the documents
					// branch, or a never-synced draft held as the
					// checkout's own copy (v0.22.0's answer, unchanged).
					if r.Err != nil && !errors.As(r.Err, new(*adapter.DocGateError)) &&
						!errors.As(r.Err, new(*adapter.OwnCopyError)) && !errors.As(r.Err, new(*adapter.OwnCopyWaitingError)) {
						t.Fatalf("%s: %+v", who, r)
					}
				}
			}
			sync := func() {
				c := adapter.NewClient(w.root)
				for _, dir := range c.ReconcileDocs(w.hub, "h", docProject) {
					c.PublishDocsAuto(dir, docProject, "h", "sync")
				}
			}
			auto(main, "checkpoint main") // rev 1 from the documents branch
			if editFirst {
				w.write(wt, "docs/DESIGN.md", "a draft on feat\n")
				auto(wt, "checkpoint wt")
			} else {
				auto(wt, "checkpoint wt")
				sync()
				w.write(wt, "docs/DESIGN.md", "a draft on feat\n")
			}
			for i := 0; i < 5; i++ {
				auto(wt, "checkpoint wt")
				sync()
				auto(main, "checkpoint main")
				sync()
			}
			if d := w.hubDoc("DESIGN"); d.Rev != 1 || d.Body != "v1\n" {
				t.Fatalf("the hub moved: rev %d %q", d.Rev, d.Body)
			}
			if got := w.read(main, "docs/DESIGN.md"); got != "v1\n" {
				t.Fatalf("the main checkout's file: %q", got)
			}
			if got := w.read(wt, "docs/DESIGN.md"); got != "a draft on feat\n" {
				t.Fatalf("the draft: %q", got)
			}
		})
	}
}

// `aimem docs log NAME` lists every revision the hub kept, `-n N` the N
// newest, and each line names the writer with its checkout and session.
func TestDocsLogCountAndWriter(t *testing.T) {
	w := newDocWorld(t)
	a := w.checkout("A", false, "", map[string]string{handoff: "r1\n"})
	for i := 1; i <= 4; i++ {
		w.write(a, handoff, strings.Repeat("x", i)+"\n")
		w.c.PublishDocs(a, docProject, "", adapter.Writer("host", "claude-code", a, "0123456789"))
	}
	t.Chdir(a)
	lines := func(args ...string) []string {
		t.Helper()
		out, err := stdoutOf(t, func() error { return docsCmd(append([]string{"log", "SESSION-STATE"}, args...)) })
		if err != nil {
			t.Fatal(err)
		}
		return strings.Split(strings.TrimSpace(out), "\n")
	}
	if got := lines(); len(got) != 4 || !strings.Contains(got[0], "s:01234567") || !strings.Contains(got[0], "host/claude-code @") {
		t.Fatalf("docs log: %q", got)
	}
	if got := lines("-n", "2"); len(got) != 2 || !strings.HasPrefix(got[0], "rev 4 ") || !strings.HasPrefix(got[1], "rev 3 ") {
		t.Fatalf("docs log -n 2: %q", got)
	}
	if got := lines("-n", "2", "--all"); len(got) != 4 {
		t.Fatalf("docs log -n 2 --all: %q", got)
	}
	if err := docsCmd([]string{"log", "SESSION-STATE", "-n", "0"}); err == nil {
		t.Fatal("-n 0 accepted")
	}
}

// `aimem docs sync` run by a person reports the full state on every run
// (the owner's decision of 2026-12-14, external review return 1, B3 and
// B4): every document it holds back, in either direction, is listed each
// time, and it never says "in sync" while one is held. "Said once" binds
// the automatic writers only.
func TestDocsSyncByHandListsWhatItHoldsOnEveryRun(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	w := newDocWorld(t)
	git := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@e", "-c", "core.autocrlf=false", "-C", dir}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	const bind = `{"project":"projD","hub":"h","docs":["docs/DESIGN.md"]}`
	src := filepath.Join(w.base, "src")
	w.write(src, "docs/DESIGN.md", "v1\n")
	w.write(src, ".gitignore", ".aimem.json\n")
	git(src, "init", "-q", "-b", "main")
	git(src, "add", "-A")
	git(src, "commit", "-q", "-m", "one")
	origin := filepath.Join(w.base, "origin.git")
	git(w.base, "clone", "-q", "--bare", src, origin)
	main := filepath.Join(w.base, "repo")
	git(w.base, "clone", "-q", origin, main)
	w.write(main, ".aimem.json", bind)
	wt := filepath.Join(w.base, "wt")
	git(main, "worktree", "add", "-q", "-b", "feat", wt)
	w.write(wt, ".aimem.json", bind)
	c := adapter.NewClient(w.root)
	c.PublishDocsAuto(main, docProject, "h", "main")                     // rev 1
	adapter.NewClient(w.root).PublishDocsAuto(wt, docProject, "h", "wt") // adopts rev 1
	w.write(main, "docs/DESIGN.md", "v2 from main\n")
	adapter.NewClient(w.root).PublishDocsAuto(main, docProject, "h", "main") // rev 2

	t.Chdir(wt)
	run := func() (string, string) {
		t.Helper()
		var errOut string
		out, err := stdoutOf(t, func() error {
			e, err := stderrOf(t, func() error { return docsCmd([]string{"sync"}) })
			errOut = e
			return err
		})
		if err != nil {
			t.Fatalf("docs sync: %v\n%s%s", err, out, errOut)
		}
		return out, errOut
	}
	for i := 1; i <= 2; i++ { // the hub's rev 2 held back, the file unchanged
		out, errOut := run()
		if strings.Contains(out, "in sync") || !strings.Contains(errOut, "not updated from the hub's rev 2") {
			t.Fatalf("run %d, held receive:\nstdout %q\nstderr %q", i, out, errOut)
		}
	}
	w.write(wt, "docs/DESIGN.md", "a draft on feat\n")
	for i := 3; i <= 4; i++ { // and a draft held back from the hub
		out, errOut := run()
		if strings.Contains(out, "in sync") || !strings.Contains(errOut, "not updated from the hub's rev 2") ||
			!strings.Contains(errOut, "DESIGN not published") {
			t.Fatalf("run %d, held both ways:\nstdout %q\nstderr %q", i, out, errOut)
		}
	}
	if d := w.hubDoc("DESIGN"); d.Rev != 2 {
		t.Fatalf("the hub moved: rev %d", d.Rev)
	}
}
