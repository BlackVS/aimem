package adapter

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// LoadHubsStrict answers every state of the hub list from one read, and
// forgives nothing that LoadHubs forgives.
func TestLoadHubsStrict(t *testing.T) {
	root := t.TempDir()
	if _, _, err := LoadHubsStrict(root); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("absent: %v", err)
	}
	path := filepath.Join(root, "hub.json")
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, _, err := LoadHubsStrict(root); err == nil || errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a directory in its place: %v", err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	for list, want := range map[string]string{
		``:                           "does not decode",
		`{not json`:                  "does not decode",
		`[]`:                         "does not decode",
		`null`:                       "",
		`{"hubs":[]}`:                "does not decode",
		`{"hubs":{"one":5}}`:         "does not decode",
		`{"hubs":{"one":{"url":5}}}`: "does not decode",
		`{"default":7}`:              "does not decode",
		`{"hubs":{"one":null}}`:      `hub "one" is null`,
		`{"hubs":{"one":{}}}`:        `hub "one" has no url`,
		`{"hubs":{"one":{"url":"https://a"}},"default":"two"}`: `the default "two" names no listed hub`,
	} {
		if err := os.WriteFile(path, []byte(list), 0o600); err != nil {
			t.Fatal(err)
		}
		hubs, def, err := LoadHubsStrict(root)
		if want == "" {
			if err != nil || len(hubs) != 0 || def != "" {
				t.Fatalf("%q: %v %q %v", list, hubs, def, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), want) || errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("%q: %v %q %v (want %q)", list, hubs, def, err, want)
		}
	}
	for list, want := range map[string]struct {
		n   int
		def string
	}{
		`{}`:                                   {0, ""},
		`{"hubs":{}}`:                          {0, ""},
		`{"hubs":{"one":{"url":"https://a"}}}`: {1, "one"},
		`{"hubs":{"one":{"url":"https://a"},"two":{"url":"https://b"}},"default":"two"}`: {2, "two"},
		`{"hubs":{"one":{"url":"https://a"},"two":{"url":"https://b"}}}`:                 {2, ""},
		`{"url":"https://legacy"}`: {1, DefaultHubName},
	} {
		if err := os.WriteFile(path, []byte(list), 0o600); err != nil {
			t.Fatal(err)
		}
		hubs, def, err := LoadHubsStrict(root)
		if err != nil || len(hubs) != want.n || def != want.def {
			t.Fatalf("%q: %d hubs, default %q, %v (want %d, %q)", list, len(hubs), def, err, want.n, want.def)
		}
	}
}
