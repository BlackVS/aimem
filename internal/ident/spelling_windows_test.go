package ident

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func lowerDrive(p string) string { return strings.ToLower(p[:1]) + p[1:] }

func lowerNames(p string) string { return p[:3] + strings.ToLower(p[3:]) }

func shortPath(t *testing.T, p string) string {
	t.Helper()
	u, err := windows.UTF16PtrFromString(p)
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]uint16, windows.MAX_LONG_PATH)
	n, err := windows.GetShortPathName(u, &buf[0], uint32(len(buf)))
	if err != nil {
		t.Fatal(err)
	}
	return windows.UTF16ToString(buf[:n])
}

func run(t *testing.T, name string, args ...string) {
	t.Helper()
	if out, err := exec.Command(name, args...).CombinedOutput(); err != nil {
		t.Fatalf("%s %v: %v %s", name, args, err, out)
	}
}

func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	if out, err := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...).CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
}

// Every spelling of one directory gives one id, the one its path as the
// disk spells it had before, for each kind of directory whose id is made
// from the path.
func TestOneIDForEverySpelling(t *testing.T) {
	top := tempDir(t)
	kinds := map[string]string{}
	kinds["no repository"] = mkdir(t, top, "Plain", "Long-Project-Name")
	kinds["a repository without a commit"] = mkdir(t, top, "Empty", "Long-Project-Name")
	git(t, kinds["a repository without a commit"], "init", "-q")
	kinds["a configuration without a project"] = mkdir(t, top, "Hub-Only", "Long-Project-Name")
	writeConfig(t, kinds["a configuration without a project"], `{"hub":"h1"}`)
	repo := mkdir(t, top, "Below", "Repo")
	git(t, repo, "init", "-q")
	kinds["below a repository without a commit"] = mkdir(t, repo, "Long-Project-Name")
	for kind, dir := range kinds {
		t.Run(kind, func(t *testing.T) {
			short := shortPath(t, dir)
			if strings.EqualFold(short, dir) {
				t.Log("this volume makes no short names")
			}
			want := asTyped(dir)
			for name, spelling := range map[string]string{
				"the disk's own":             dir,
				"the drive in lower case":    lowerDrive(dir),
				"the names in lower case":    lowerNames(dir),
				"everything in lower case":   strings.ToLower(dir),
				"the names in upper case":    strings.ToUpper(dir),
				"the last name in lower":     filepath.Join(filepath.Dir(dir), strings.ToLower(filepath.Base(dir))),
				"short names":                short,
				"a trailing separator":       dir + `\`,
				"forward slashes":            filepath.ToSlash(dir),
				`the \\?\ prefix`:            `\\?\` + dir,
				`the \\?\ prefix, lower`:     `\\?\` + strings.ToLower(dir),
				"segments that lead nowhere": dir + `\.\..\` + filepath.Base(dir),
			} {
				if got := idOf(t, spelling); got != want {
					t.Errorf("%s: %s, want %s", name, got, want)
				}
			}
			t.Chdir(strings.ToLower(dir))
			for _, here := range []string{".", ""} {
				if got := idOf(t, here); got != want {
					t.Errorf("standing in it, %q: %s, want %s", here, got, want)
				}
			}
		})
	}
}

// A path through a junction keeps the id it had, and its other spellings
// give that id too.
func TestJunctionKeepsItsID(t *testing.T) {
	top := tempDir(t)
	dir := mkdir(t, top, "Real", "Proj")
	link := filepath.Join(top, "Junction")
	run(t, "cmd", "/c", "mklink", "/J", link, filepath.Join(top, "Real"))
	through := filepath.Join(link, "Proj")
	if a, b := idOf(t, through), idOf(t, dir); a != asTyped(through) || a == b {
		t.Fatalf("through the junction %s, directly %s", a, b)
	}
	if got := idOf(t, strings.ToLower(through)); got != asTyped(through) {
		t.Errorf("in lower case: %s, want %s", got, asTyped(through))
	}
}

// Two directories that differ only in case are two projects, and neither
// is told of the other's data, also when both have a store.
func TestTwoDirectoriesThatDifferInCase(t *testing.T) {
	top := tempDir(t)
	if out, err := exec.Command("fsutil", "file", "setCaseSensitiveInfo", top, "enable").CombinedOutput(); err != nil {
		t.Skipf("no case-sensitive directory here: %v %s", err, out)
	}
	upper := mkdir(t, top, "Proj")
	if err := os.Mkdir(filepath.Join(top, "proj"), 0o700); err != nil {
		t.Skipf("no case-sensitive directory here: %v", err)
	}
	lower := filepath.Join(top, "proj")
	for _, dir := range []string{upper, lower} {
		if got := idOf(t, dir); got != asTyped(dir) {
			t.Errorf("%s: %s, want %s", dir, got, asTyped(dir))
		}
		for _, ids := range [][]string{{asTyped(upper)}, {asTyped(lower)}, {asTyped(upper), asTyped(lower)}} {
			if got := OtherSpellings(dir, ids); got != nil {
				t.Errorf("%s: %v is named", dir, got)
			}
		}
		// Only the names above are free to be spelled in another way.
		above := filepath.Join(strings.ToLower(top), filepath.Base(dir))
		if got := OtherSpellings(dir, []string{asTyped(upper), asTyped(lower), asTyped(above)}); !slices.Equal(got, []string{asTyped(above)}) {
			t.Errorf("%s: %v, want %s", dir, got, asTyped(above))
		}
	}
}

// Where Windows does not say how a name is spelled, it stays as typed.
func TestSpellingWindowsDoesNotTell(t *testing.T) {
	top := tempDir(t)
	closed := mkdir(t, top, "Closed")
	mkdir(t, closed, "Proj")
	run(t, "icacls", closed, "/deny", "*S-1-1-0:(RD)")
	t.Cleanup(func() { run(t, "icacls", closed, "/remove:d", "*S-1-1-0") })
	long := mkdir(t, `\\?\`+top, strings.Repeat("L", 200), strings.Repeat("M", 200))
	for _, c := range []struct{ name, in, want string }{
		{"a directory that is gone", lowerNames(top) + `\gone\Proj`, top + `\gone\Proj`},
		{"below a directory that may not be listed", lowerNames(closed) + `\proj`, closed + `\proj`},
		{"a wildcard names no other directory", top + `\Clos*`, top + `\Clos*`},
		{"a wildcard behind the prefix", `\\?\` + top + `\Clos<`, top + `\Clos<`},
		{"a last dot, which counts behind the prefix", `\\?\` + top + `\Closed.`, top + `\Closed.`},
		{"a path longer than 260", strings.ToLower(long), strings.TrimPrefix(long, `\\?\`)},
		{"the top of a drive", lowerDrive(top[:3]), top[:3]},
		{"a share", `\\Host\Share\Dir`, `\\Host\Share\Dir`},
		{"a share behind the prefix", `\\?\UNC\Host\Share\Dir`, `\\?\UNC\Host\Share\Dir`},
		{"a device", `\\.\pipe\x`, `\\.\pipe\x`},
		{"an empty path", "", ""},
		{"a drive alone", "c:", "c:"},
	} {
		if got, _ := spelled(c.in); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}

	// Below such a directory another spelling may be another directory: only
	// the one that is typed now is named.
	proj := filepath.Join(closed, "Proj")
	ids := []string{asTyped(filepath.Join(closed, "proj")), asTyped(lowerDrive(proj))}
	if got := OtherSpellings(proj, ids); !slices.Equal(got, ids[1:]) {
		t.Errorf("below a directory that may not be listed: %v, want %v", got, ids[1:])
	}
}

func TestOtherSpellings(t *testing.T) {
	top := tempDir(t)
	dir := mkdir(t, top, "Team", "Proj")
	other := mkdir(t, top, "Other", "Proj")
	mixed := filepath.Join(top, "team", "Proj")
	stores := map[string]string{
		"own":                        asTyped(dir),
		"one name in lower case":     asTyped(mixed),
		"the drive in lower case":    asTyped(lowerDrive(dir)),
		"everything in lower case":   asTyped(strings.ToLower(dir)),
		"another directory":          asTyped(other),
		"another directory, in case": asTyped(strings.ToLower(other)),
		"in upper case":              asTyped(strings.ToUpper(dir)),
		"a share, in lower case":     asTyped(`\\Host\share\proj`),
		"another name":               "docs-0123456789ab",
		"not an id":                  "x",
	}
	var ids []string
	for _, id := range stores {
		ids = append(ids, id)
	}
	check := func(what, dir string, want ...string) {
		t.Helper()
		got := OtherSpellings(dir, ids)
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("%s: %v, want %v", what, got, want)
		}
	}
	three := []string{stores["one name in lower case"], stores["the drive in lower case"], stores["everything in lower case"]}
	check("from its own spelling", dir, three...)
	check("from another spelling", mixed, three...)
	check("from upper case, which is tried only when typed", strings.ToUpper(dir), append(three, stores["in upper case"])...)
	check("a share", `\\Host\Share\Proj`)

	writeConfig(t, dir, `{"project":"pinned"}`)
	check("once pinned", dir)
	writeConfig(t, dir, `{"project":"`+stores["own"]+`"}`)
	check("once pinned to its own id", dir)
	git(t, other, "init", "-q")
	git(t, other, "commit", "-q", "--allow-empty", "-m", "x")
	check("a repository with a commit", other)
}

// The search at its edges, before the disk is asked about what it found.
func TestOtherSpellingsEdges(t *testing.T) {
	const twelve = `Q:\Aa\Bb\Cc\Dd\Ee\Ff\Gg\Hh\Ii\Jj\Kk\Proj`
	root := func(path string) string { return pathID(path) } // no last name: the id begins with "project"
	for _, c := range []struct {
		name, dir string
		ids, want []string
	}{
		{"the top of a drive", `Q:\`, []string{root(`Q:\`), root(`q:\`)}, []string{root(`q:\`)}},
		{"one name", `Q:\Proj`, []string{asTyped(`Q:\Proj`), asTyped(`Q:\proj`), asTyped(`q:\Proj`), asTyped(`q:\proj`)},
			[]string{asTyped(`Q:\proj`), asTyped(`q:\Proj`), asTyped(`q:\proj`)}},
		{"names without letters", `Q:\1\2-3`, []string{asTyped(`Q:\1\2-3`), asTyped(`q:\1\2-3`)}, []string{asTyped(`q:\1\2-3`)}},
		{"the first of twelve names", twelve, []string{asTyped(`Q:\aa` + twelve[5:])}, []string{asTyped(`Q:\aa` + twelve[5:])}},
		{"all of twelve names", twelve, []string{asTyped(strings.ToLower(twelve))}, []string{asTyped(strings.ToLower(twelve))}},
		{"the second of thirteen", `Q:\Xx` + twelve[2:], []string{asTyped(`Q:\Xx\aa` + twelve[5:])}, []string{asTyped(`Q:\Xx\aa` + twelve[5:])}},
		{"the first of thirteen is not tried", `Q:\Xx` + twelve[2:], []string{asTyped(`Q:\xx` + twelve[2:])}, nil},
		{"the first of thirteen, typed", `Q:\xx` + twelve[2:], []string{asTyped(`q:\xx` + twelve[2:])}, []string{asTyped(`q:\xx` + twelve[2:])}},
		{"an empty store", twelve, nil, nil},
	} {
		path, _ := spelled(c.dir)
		var got []string
		for _, m := range matchSpellings(path, c.dir, c.ids) {
			got = append(got, m.id)
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}
