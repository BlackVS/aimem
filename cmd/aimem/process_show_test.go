package main

// `aimem process show` in a directory with no hub binding, on a machine
// with no hub configured (the hub host's admin shell, where select runs),
// prints the unit from this host's stored selection and set; whatever it
// cannot show is a named error, never an empty success.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aimem/internal/process"
	"aimem/internal/teamsession"
)

func TestProcessShowReadsThisHostsStoreWithoutABinding(t *testing.T) {
	reg := projectService(t)
	t.Chdir(t.TempDir()) // no .aimem.json: no hub binding
	for _, p := range []string{"example", "none"} {
		if _, err := reg.Open(p); err != nil {
			t.Fatal(err)
		}
	}
	const repo = "https://example.com/team/process.git"
	const manifest = "process/manifest.json"
	commit := strings.Repeat("ab", 20)
	archive, sums := exportFixture(t, repo, commit, manifest)
	if _, err := stdoutOf(t, func() error {
		return processCmd([]string{"select", repo, commit, manifest, "--commit", "--from-archive", archive, "-p", "example"})
	}); err != nil {
		t.Fatal(err)
	}
	show := func(args ...string) (string, error) {
		t.Helper()
		return stdoutOf(t, func() error { return processCmd(append([]string{"show"}, args...)) })
	}

	// The unit is the one a member receives for that selection.
	b, err := process.ReadArchiveFile(archive, sums, manifest)
	if err != nil {
		t.Fatal(err)
	}
	ref, err := currentSelection("example")
	if err != nil || ref == nil {
		t.Fatalf("selection: %v %v", ref, err)
	}
	set, err := b.Set(*ref)
	if err != nil {
		t.Fatal(err)
	}
	home, _ := os.UserHomeDir()
	want, err := process.Bootstrap(set, "example", process.SkillStateOn(".", home))
	if err != nil {
		t.Fatal(err)
	}
	out, err := show("-p", "example")
	if err != nil {
		t.Fatalf("show: %v\n%s", err, out)
	}
	if strings.TrimSpace(out) != strings.TrimSpace(want) || !strings.Contains(out, "Exported rules.") {
		t.Fatalf("show printed:\n%s\nwant:\n%s", out, want)
	}
	out, err = show("--full", "-p", "example")
	if err != nil || !strings.Contains(out, "Exported rules.") || !strings.Contains(out, "Repository (admin view, not part of the agent's context): "+repo) {
		t.Fatalf("show --full: %v\n%s", err, out)
	}
	out, err = show("--template", "task", "-p", "example")
	if err != nil || strings.TrimSpace(out) != `{"title":""}` {
		t.Fatalf("show --template: %v\n%q", err, out)
	}

	// Nothing to show is a named error, never an empty success.
	for _, c := range []struct{ project, want string }{
		{"none", "no process reference selected"},
		{"nope", "unknown project"},
	} {
		out, err := show("-p", c.project)
		if err == nil || !strings.Contains(err.Error(), c.want) || !strings.Contains(err.Error(), "no hub binding") || strings.TrimSpace(out) != "" {
			t.Fatalf("show -p %s: %v\n%q", c.project, err, out)
		}
	}

	// A checkout bound to a hub is never read from this host's store: it
	// gets what a session there gets, and here that hub is not configured.
	bound := t.TempDir()
	if err := os.WriteFile(filepath.Join(bound, ".aimem.json"), []byte(`{"hub":"other"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(bound)
	out, err = show("-p", "example")
	if err == nil || !strings.Contains(err.Error(), "no hub is configured for this checkout") || strings.TrimSpace(out) != "" {
		t.Fatalf("show in a bound checkout: %v\n%q", err, out)
	}
}

// process show reads this host's store only in a directory with no hub
// binding when the hub list does not exist; every other state of the list
// is an error that names it, or (a default hub) a read through that hub,
// and this host's selection is never printed for it. A team conversation
// decides the same way: the binding and the list only.
func TestProcessShowDecidesFromTheBindingAndTheHubList(t *testing.T) {
	reg := projectService(t)
	t.Chdir(t.TempDir())
	if _, err := reg.Open("example"); err != nil {
		t.Fatal(err)
	}
	const repo = "https://example.com/team/process.git"
	const manifest = "process/manifest.json"
	commit := strings.Repeat("ab", 20)
	archive, _ := exportFixture(t, repo, commit, manifest)
	if _, err := stdoutOf(t, func() error {
		return processCmd([]string{"select", repo, commit, manifest, "--commit", "--from-archive", archive, "-p", "example"})
	}); err != nil {
		t.Fatal(err)
	}
	show := func() (string, error) {
		t.Helper()
		return stdoutOf(t, func() error { return processCmd([]string{"show", "-p", "example"}) })
	}
	path := filepath.Join(stateRoot(), "hub.json")
	for _, team := range []bool{false, true} {
		if team {
			t.Setenv(teamsession.EnvVar, filepath.Join(t.TempDir(), "team-session.json"))
		}
		// No hub list: this host's store, as today.
		if out, err := show(); err != nil || !strings.Contains(out, "Exported rules.") {
			t.Fatalf("team=%v, no hub list: %v\n%s", team, err, out)
		}
		for list, want := range map[string]string{
			"":                           "cannot be used",
			"{not json":                  "cannot be used",
			"null":                       "lists no hub",
			`{"hubs":{}}`:                "lists no hub",
			`{"hubs":{"one":null}}`:      `hub "one" is null`,
			`{"hubs":{"one":{}}}`:        `hub "one" has no url`,
			`{"hubs":{"one":{"url":5}}}`: "cannot be used",
			`{"hubs":{"one":{"url":"https://one.example.org"}},"default":"two"}`:                         "names no listed hub",
			`{"hubs":{"one":{"url":"https://one.example.org"},"two":{"url":"https://two.example.org"}}}`: "none is the default",
			// A default hub (one hub, or a named default) is read through:
			// here it cannot be reached, which is an error too.
			`{"hubs":{"one":{"url":"https://127.0.0.1:1"}}}`:                                                     "",
			`{"hubs":{"one":{"url":"https://127.0.0.1:1"},"two":{"url":"https://127.0.0.1:2"}},"default":"two"}`: "",
		} {
			if err := os.WriteFile(path, []byte(list), 0o600); err != nil {
				t.Fatal(err)
			}
			out, err := show()
			if strings.Contains(out, "Exported rules.") {
				t.Fatalf("team=%v, hub list %q printed this host's selection: %v\n%s", team, list, err, out)
			}
			if want == "" {
				// The hub path, as a session there gets it: the hub's
				// state, here unreachable.
				if !strings.Contains(out, "process context unavailable: hub unreachable") {
					t.Fatalf("team=%v, hub list %q did not read through the hub: %v\n%s", team, list, err, out)
				}
				continue
			}
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("team=%v, hub list %q: %v\n%s", team, list, err, out)
			}
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
		if out, err := show(); err == nil || !strings.Contains(err.Error(), "cannot be used") || strings.Contains(out, "Exported rules.") {
			t.Fatalf("team=%v, a directory for the hub list: %v\n%s", team, err, out)
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
}
