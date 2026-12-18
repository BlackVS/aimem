package main

import (
	"net/http"
	"strings"
	"testing"
)

// The owner's commands for the rights between owners (H4): allow,
// disallow and rights, against a hub over TLS, by credential.
func TestNamesHubRights(t *testing.T) {
	g := newHubNamesRig(t, nil)
	g.adminOK(t, "register", "w1", "--owner", "Alice", "--client", "codex", "--role", "the worker")
	g.adminOK(t, "register", "x1", "--owner", "Bob", "--client", "codex", "--role", "another owner's")

	out := g.ownerOK(t, "allow", "w1", "--from", "x1")
	if !strings.Contains(out, "hub:x1 may write to hub:w1 (given ") || !strings.Contains(out, "aimem names hub disallow w1 --from x1") {
		t.Fatalf("allow printed %q", out)
	}
	if again := g.ownerOK(t, "allow", "hub:w1", "--from", "hub:x1"); again != out {
		t.Fatalf("the rerun printed %q, the first %q", again, out)
	}
	// An unregistered sender: the same answer but the name.
	unreg := g.ownerOK(t, "allow", "w1", "--from", "nobody")
	if strings.ReplaceAll(strings.ReplaceAll(unreg, "nobody", "x1"), given(unreg), given(out)) != out {
		t.Fatalf("an unregistered sender printed %q, a registered one %q", unreg, out)
	}
	out = g.ownerOK(t, "rights", "w1")
	if !strings.Contains(out, "hub:w1  hub:nobody") || !strings.Contains(out, "hub:w1  hub:x1") {
		t.Fatalf("rights w1 printed %q", out)
	}
	if all := g.ownerOK(t, "rights"); all != out {
		t.Fatalf("rights printed %q, rights w1 %q", all, out)
	}

	// The administrator lists every right and withdraws one; its give is
	// refused before any request.
	if out := g.adminOK(t, "rights"); !strings.Contains(out, "hub:x1") {
		t.Fatalf("the administrator's rights printed %q", out)
	}
	before := g.requests.Load()
	if _, err := g.admin(t, "allow", "w1", "--from", "x1"); err == nil || !strings.Contains(err.Error(), "the hub's administrator does not give a right") {
		t.Fatalf("the administrator's allow: %v", err)
	}
	if n := g.requests.Load() - before; n != 0 {
		t.Fatalf("the administrator's allow sent %d requests", n)
	}
	for _, from := range []string{"nobody", "hub:nobody"} {
		out = g.adminOK(t, "disallow", "w1", "--from", from)
		if !strings.Contains(out, "the right of hub:nobody to write to hub:w1 is withdrawn") || !strings.Contains(out, "hub:nobody still replies in a conversation hub:w1's owner opened with it") {
			t.Fatalf("disallow --from %s printed %q", from, out)
		}
	}
	g.ownerOK(t, "disallow", "w1", "--from", "nobody")

	// Bob: Alice's name answers as one that is not registered; his own
	// list holds nothing of hers.
	g.configure(t, g.ts.URL, g.bob)
	for _, args := range [][]string{{"allow", "w1", "--from", "x1"}, {"disallow", "w1", "--from", "x1"}, {"rights", "w1"}} {
		if _, err := g.owner(t, args...); err == nil || !strings.Contains(err.Error(), "no hub name w1 is registered for you") {
			t.Fatalf("Bob's %v: %v", args, err)
		}
	}
	if out := g.ownerOK(t, "rights"); out != "no rights\n" {
		t.Fatalf("Bob's rights printed %q", out)
	}
	g.configure(t, g.ts.URL, g.alice)

	// Refused before any request.
	for label, args := range map[string][]string{
		"allow without --from":    {"allow", "w1"},
		"disallow without --from": {"disallow", "w1"},
		"a local sender":          {"allow", "w1", "--from", "local:x1"},
		"a right to itself":       {"allow", "w1", "--from", "hub:w1"},
		"a malformed sender":      {"allow", "w1", "--from", "X 1"},
		"--from on rights":        {"rights", "w1", "--from", "x1"},
		"--from on key":           {"key", "w1", "--from", "x1"},
		"two names on rights":     {"rights", "w1", "x1"},
	} {
		before := g.requests.Load()
		if _, err := g.owner(t, args...); err == nil {
			t.Errorf("%s: accepted", label)
		}
		if n := g.requests.Load() - before; n != 0 {
			t.Errorf("%s: %d requests reached the hub", label, n)
		}
	}
	for _, text := range g.outputs {
		for _, secret := range []string{g.alice, g.bob, identityAdminToken} {
			if strings.Contains(text, secret) {
				t.Fatalf("an output repeats a secret: %q", text)
			}
		}
	}
}

// given is the time an allow printed.
func given(out string) string {
	_, rest, _ := strings.Cut(out, "(given ")
	at, _, _ := strings.Cut(rest, ")")
	return at
}

// A hub of a release without the rights routes (0.26.0 and earlier): its
// mux answers the administrator a plain 404 and its gate refuses a user
// token's unknown route. Both read as a hub without rights, once.
func TestNamesHubRightsOnAnOlderHub(t *testing.T) {
	older := func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !strings.Contains(r.URL.Path, "/rights") {
				h.ServeHTTP(w, r)
				return
			}
			if r.Header.Get("Authorization") == "Bearer "+identityAdminToken {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			w.Write([]byte(`{"error":"ordinary token is not authorized for this endpoint"}` + "\n"))
		})
	}
	g := newHubNamesRig(t, older)
	g.adminOK(t, "register", "w1", "--owner", "Alice", "--client", "codex", "--role", "r")
	for label, run := range map[string]func() (string, error){
		"owner allow":    func() (string, error) { return g.owner(t, "allow", "w1", "--from", "x1") },
		"owner disallow": func() (string, error) { return g.owner(t, "disallow", "w1", "--from", "x1") },
		"owner rights":   func() (string, error) { return g.owner(t, "rights") },
		"admin rights":   func() (string, error) { return g.admin(t, "rights", "w1") },
		"admin disallow": func() (string, error) { return g.admin(t, "disallow", "w1", "--from", "x1") },
	} {
		if _, err := run(); err == nil || err.Error() != errNoHubRights.Error() {
			t.Errorf("%s: %v", label, err)
		}
	}
}
