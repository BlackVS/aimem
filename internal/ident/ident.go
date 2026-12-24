// Package ident derives the stable, filesystem-safe project identity used to
// key per-project journals: an explicit name pinned in .aimem.json when set,
// else normalized git remote URL when present, else the repository root
// commit, else the absolute path as the disk spells it — derived sources
// suffixed with a short content hash so distinct sources never collide after
// slugging.
package ident

import (
	"crypto/sha256"
	"encoding/hex"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

var nonSlug = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// pinnedName validates an explicit project id from .aimem.json. It is used
// verbatim (no hash suffix) — that is the point: the same name on every
// machine and checkout dir means one shared journal and memory. Reserved
// ids (the user DB, group DBs) are refused.
var pinnedName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// ProjectID computes the project identity for a directory. A directory
// inside a checkout takes the identity of the .aimem.json that governs it
// (see ProjectDir): its own, the checkout's, or a linked worktree's main
// checkout's.
func ProjectID(dir string) (string, error) {
	dir = ProjectDir(dir)
	if pin, err := projectPin(dir); err != nil {
		return "", err
	} else if pin != "" {
		return pin, nil
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	if out, err := gitOut(abs, "remote", "get-url", "origin"); err == nil && out != "" {
		source := NormalizeRemote(out)
		return derivedID(source, source), nil
	}
	if out, err := gitOut(abs, "rev-list", "--max-parents=0", "--all", "--max-count=1"); err == nil && out != "" {
		return derivedID("root-commit:"+out, out[:min(12, len(out))]), nil
	}
	path, _ := spelled(abs)
	return pathID(path), nil
}

func pathID(path string) string { return derivedID("path:"+path, filepath.Base(path)) }

func derivedID(source, label string) string {
	sum := sha256.Sum256([]byte(source))
	slug := strings.Trim(nonSlug.ReplaceAllString(label, "-"), "-.")
	if len(slug) > 40 {
		slug = slug[:40]
	}
	if slug == "" {
		slug = "project"
	}
	return slug + "-" + hex.EncodeToString(sum[:6])
}

// spelledNames is how many of a path's last names OtherSpellings tries in
// both letter cases.
const spelledNames = 12

// OtherSpellings picks from ids those that an earlier release made from
// another spelling of dir's path on Windows, where it took the path as
// typed: the spelling dir has now, and every mix of names in their own and
// in lower case, with the drive letter in either case. Such a path counts
// only when the disk spells it as dir's: Windows can hold a second
// directory that differs only in case. It returns none for a directory
// whose id is not made from its path, a pinned one included.
func OtherSpellings(dir string, ids []string) []string {
	dir = ProjectDir(dir)
	typed, err := filepath.Abs(dir)
	if err != nil {
		return nil
	}
	path, drive := spelled(typed)
	if pin, err := projectPin(dir); err != nil || pin != "" || !drive {
		return nil
	}
	own := pathID(path)
	var out []string
	for _, m := range matchSpellings(path, typed, ids) {
		if disk, _ := spelled(m.path); disk == path {
			out = append(out, m.id)
		}
	}
	if len(out) == 0 {
		return nil // before git is asked: most sessions end here
	}
	if id, err := ProjectID(dir); err != nil || id != own {
		return nil
	}
	return out
}

// spelling is a spelling of a path and the id it gives.
type spelling struct{ id, path string }

// matchSpellings finds which of ids are made from a spelling of path other
// than path itself: typed, or one of the mixes that OtherSpellings names.
func matchSpellings(path, typed string, ids []string) []spelling {
	own, earlier := pathID(path), pathID(typed)
	var out []spelling
	var rest []string
	for _, id := range ids {
		switch {
		case id == own:
		case id == earlier:
			out = append(out, spelling{id, typed})
		case len(id) == len(own) && strings.EqualFold(id[:len(id)-12], own[:len(own)-12]): // the same name before the hash
			rest = append(rest, id)
		}
	}
	if len(rest) == 0 {
		return out
	}
	names := strings.Split(path[3:], `\`)
	n := min(len(names), spelledNames)
	made := map[string]string{}
	for mix := range 1 << n {
		try := slices.Clone(names)
		for i := range n {
			if mix&(1<<i) != 0 {
				k := len(names) - 1 - i
				try[k] = strings.ToLower(try[k])
			}
		}
		tail := path[1:3] + strings.Join(try, `\`)
		for _, p := range []string{path[:1] + tail, strings.ToLower(path[:1]) + tail} {
			made[pathID(p)] = p
		}
	}
	for _, id := range rest {
		if p := made[id]; p != "" {
			out = append(out, spelling{id, p})
		}
	}
	return out
}

func gitOut(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.Output()
	return strings.TrimSpace(string(out)), err
}

// GitBranch returns the current branch of dir, or "".
func GitBranch(dir string) string {
	out, _ := gitOut(dir, "rev-parse", "--abbrev-ref", "HEAD")
	return out
}

// NormalizeRemote canonicalizes a git remote URL so HTTPS/SSH forms of the
// same repository produce the same identity.
func NormalizeRemote(u string) string {
	u = strings.TrimSpace(u)
	u = strings.TrimSuffix(u, ".git")
	if after, ok := strings.CutPrefix(u, "git@"); ok {
		u = strings.Replace(after, ":", "/", 1)
	}
	for _, p := range []string{"https://", "http://", "ssh://", "git://"} {
		u = strings.TrimPrefix(u, p)
	}
	if i := strings.Index(u, "@"); i >= 0 {
		u = u[i+1:]
	}
	return strings.ToLower(u)
}
