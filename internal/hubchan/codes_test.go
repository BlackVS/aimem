package hubchan

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"aimem/internal/msgstore"
)

// Every code the source can answer a directory with is in DirectoryCodes,
// so a code added later fails here until it is placed. The hub's side is
// read whole, with the codes of its other routes named one by one.
func TestDirectoryCodesAreClosed(t *testing.T) {
	elsewhere := map[string]string{
		"binding":       "a line of a point; a tool answers invalid",
		"unreadable":    "a line of a point: the file is replaced by the start",
		"exists":        "the hub's registration route",
		"admin_only":    "the hub's administrator's routes",
		"page_required": "the hub's paged lists",
	}
	seen := map[string]bool{}
	scan := func(glob string, patterns ...string) {
		files, err := filepath.Glob(glob)
		if err != nil || len(files) == 0 {
			t.Fatalf("%s: %v %v", glob, files, err)
		}
		for _, f := range files {
			if strings.HasSuffix(f, "_test.go") {
				continue
			}
			src, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			for _, p := range patterns {
				for _, m := range regexp.MustCompile(p).FindAllStringSubmatch(string(src), -1) {
					seen[m[1]] = true
					if _, placed := DirectoryCodes[m[1]]; !placed && elsewhere[m[1]] == "" {
						t.Errorf("%s: the code %q is not placed in DirectoryCodes", filepath.Base(f), m[1])
					}
				}
			}
		}
	}
	const word = `"([a-z_]+)"`
	scan("*.go", `refusal\(`+word, `answer\{code: `+word, `\.lose\(t, f, `+word)
	hub := []string{`refuse\(` + word, `Kind: ` + word, `failCode\(.*` + word + `\)`, `identityRefuse\(w, ` + word}
	scan("../msgstore/hub*.go", hub...)
	scan("../msgstore/rights.go", hub...)
	scan("../server/hubnames.go", hub...)
	scan("../server/hubmessages.go", hub...)
	scan("../server/hubrights.go", hub...)
	for _, c := range lineCodes {
		if c != keyPendingCode && len(c) < 32 {
			seen[c] = true
			if _, placed := DirectoryCodes[c]; !placed && elsewhere[c] == "" {
				t.Errorf("lineCodes: the code %q is not placed in DirectoryCodes", c)
			}
		}
	}
	// The answers that say nothing about the name, named one by one.
	open := map[string]bool{"busy": true, "hub_unavailable": true, "no_directory": true}
	for c, none := range DirectoryCodes {
		if !seen[c] {
			t.Errorf("DirectoryCodes places %q, which nothing answers", c)
		}
		if none == open[c] {
			t.Errorf("DirectoryCodes places %q as %t", c, none)
		}
	}
	for c := range elsewhere {
		if !seen[c] {
			t.Errorf("elsewhere names %q, which nothing answers", c)
		}
	}
}

// The real channel's directory: a lost claim of any cause, a hub entry that
// cannot be used and the hub's own refusals are answered with a code that
// says the session acts as no name; no answer, and a hub that holds the
// claim but has no directory, are not.
func TestDirectoryAnswersByPlace(t *testing.T) {
	ask := func(t *testing.T, w *world, want string) string {
		t.Helper()
		_, err := w.ch.Directory(w.checkout, sessA)
		kind := ""
		var r *msgstore.Refusal
		if errors.As(err, &r) {
			kind = r.Kind
		}
		if err == nil || kind != want {
			t.Fatalf("code %q, want %q: %v", kind, want, err)
		}
		noSecret(t, "the refusal", err.Error())
		return err.Error()
	}
	for lost, want := range map[string]string{"key_file": "key_file", "token_missing": "token_missing", "hub_entry": "hub_entry", "hub_moved": "hub_moved",
		"no_channel": "no_channel", "credential_refused": "credential_refused", "tls_required": "tls_required", "hub_trust": "hub_trust", "refused": "refused",
		"not_found": "not_found", "held": "held", "disabled": "disabled", "key": "key", keyPendingCode: "key", "owner_only": "owner_only", "a_later_code": "refused"} {
		t.Run("lost: "+lost, func(t *testing.T) {
			w := newWorld(t, "")
			w.setFile(&claimFile{Session: sessA, State: stateLost, Lost: lost})
			text := ask(t, w, want)
			if !DirectoryCodes[want] || len(w.hub.all()) != 0 {
				t.Fatalf("placed %t, %d hub calls", DirectoryCodes[want], len(w.hub.all()))
			}
			if lost == "no_channel" && !strings.Contains(text, "has no hub channel") || lost == "a_later_code" && !strings.Contains(text, "a_later_code") {
				t.Fatalf("not its own reason: %s", text)
			}
		})
	}
	for label, c := range map[string]struct {
		r    reply
		want string
		none bool
	}{
		"401": {refused(401, "", ""), "credential_refused", true}, "owner_only": {refused(403, "owner_only", "x"), "owner_only", true},
		"not_found": {refused(404, "not_found", "x"), "not_found", true}, "not_holder": {refused(403, "not_holder", "x"), "not_holder", true},
		"no code": {refused(403, "", "x"), "refused", true}, "503": {down, "hub_unavailable", false},
		"no directory": {reply{status: 404, body: "404 page not found\n"}, "no_directory", false},
	} {
		t.Run("held, the hub answers "+label, func(t *testing.T) {
			w := newWorld(t, "")
			w.setFile(&claimFile{Session: sessA, Handle: handleA, State: stateHeld})
			w.hub.set(routeDir, c.r)
			ask(t, w, c.want)
			if none, placed := DirectoryCodes[c.want]; !placed || none != c.none {
				t.Fatalf("placed %t as %t", placed, none)
			}
		})
	}
}
