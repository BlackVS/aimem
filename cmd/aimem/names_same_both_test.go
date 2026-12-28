package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aimem/internal/msgstore"
)

// sameNameWorld is a hub channel world where w1 is a local name and a hub
// name (with its key) of the same spelling.
func sameNameWorld(t *testing.T) *hubChannelWorld {
	t.Helper()
	h := newHubChannelWorld(t)
	h.adminOK(t, "register", "w1", "--owner", "Alice", "--client", "claude-code", "--role", "a worker")
	h.ownerOK(t, "key", "w1")
	h.w.ok("register", "w1", "--client", "claude-code", "--role", "a worker")
	return h
}

// checkoutWithSub is a checkout (it has a .git) with the subdirectory sub,
// and their canonical paths.
func checkoutWithSub(t *testing.T) (top, sub string) {
	t.Helper()
	top, err := msgstore.Canonical(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{".git", "sub"} {
		if err := os.MkdirAll(filepath.Join(top, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return top, filepath.Join(top, "sub")
}

// bothInForce checks that a session in dir has both names: the local
// binding of local and the hub binding of hub, each the nearest one.
func (h *hubChannelWorld) bothInForce(t *testing.T, dir, local, hub string) {
	t.Helper()
	b, err := msgstore.FindBinding(h.root, dir)
	if err != nil || b == nil || b.Name != "w1" || b.Checkout != local {
		t.Fatalf("the local binding in force at %s = %+v, %v; want local:w1 of %s", dir, b, err, local)
	}
	hb, err := msgstore.FindHubBinding(h.root, dir)
	if err != nil || hb == nil || hb.Name != "w1" || hb.Checkout != hub {
		t.Fatalf("the hub binding in force at %s = %+v, %v; want hub:w1 of %s", dir, hb, err, hub)
	}
}

func (h *hubChannelWorld) bindOK(t *testing.T, dir string, args ...string) {
	t.Helper()
	if out, err := h.bind(t, dir, args...); err != nil {
		t.Fatalf("bind %v in %s: %v\n%s", args, dir, err, out)
	}
}

// One checkout binds a local name and the same hub name in either order,
// a nested directory included (the owner's decision on task 01a284c4,
// which removed the refusal).
func TestOneNameInBothRegistries(t *testing.T) {
	t.Run("the same directory, the local name first", func(t *testing.T) {
		h := sameNameWorld(t)
		top, _ := checkoutWithSub(t)
		h.bindOK(t, top, "w1")
		h.bindOK(t, top, "hub:w1")
		h.bothInForce(t, top, top, top)
	})
	t.Run("the same directory, the hub name first", func(t *testing.T) {
		h := sameNameWorld(t)
		top, _ := checkoutWithSub(t)
		h.bindOK(t, top, "hub:w1")
		h.bindOK(t, top, "w1")
		h.bothInForce(t, top, top, top)
	})
	t.Run("the local name in a subdirectory, then the hub name at the top", func(t *testing.T) {
		h := sameNameWorld(t)
		top, sub := checkoutWithSub(t)
		h.bindOK(t, sub, "w1")
		h.bindOK(t, top, "hub:w1")
		h.bothInForce(t, sub, sub, top)
		// A session there claims the hub name as before.
		if out := h.hook(t, sub, "SessionStart", "s1"); out != "" {
			t.Fatalf("a start that claimed printed %q", out)
		}
		if f := h.claimFile(t, "w1"); f == nil || f["state"] != "held" {
			t.Fatalf("the hub claim after the start: %v", f)
		}
	})
	t.Run("the hub name in a subdirectory, then the local name at the top", func(t *testing.T) {
		h := sameNameWorld(t)
		top, sub := checkoutWithSub(t)
		h.bindOK(t, sub, "hub:w1")
		h.bindOK(t, top, "w1")
		h.bothInForce(t, sub, top, sub)
	})
}

// The two names' key files stay apart: the defaults are two paths, each
// read by its own reader, and one file given to both is refused in either
// order before any key is made.
func TestOneNameInBothRegistriesKeyFiles(t *testing.T) {
	t.Run("the default key files", func(t *testing.T) {
		h := sameNameWorld(t)
		top, _ := checkoutWithSub(t)
		h.bindOK(t, top, "w1")
		h.bindOK(t, top, "hub:w1")
		b, _ := msgstore.FindBinding(h.root, top)
		hb, _ := msgstore.FindHubBinding(h.root, top)
		local := b.KeyFile
		if local == "" {
			local = msgstore.DefaultKeyFile(h.root, "w1")
		}
		if samePath(local, hb.KeyFile) {
			t.Fatalf("the local and the hub key file are one path: %s", local)
		}
		if _, err := msgstore.ReadKey(local); err != nil {
			t.Fatalf("the local key file %s: %v", local, err)
		}
		if _, err := msgstore.ReadHubKey(hb.KeyFile, "w1", msgstore.HubBase(h.ts.URL)); err != nil {
			t.Fatalf("the hub key file %s: %v", hb.KeyFile, err)
		}
	})
	t.Run("a local key file given to the hub name", func(t *testing.T) {
		h := newHubChannelWorld(t)
		h.adminOK(t, "register", "w1", "--owner", "Alice", "--client", "claude-code", "--role", "a worker")
		shared := filepath.Join(t.TempDir(), "w1-shared.key")
		h.w.ok("register", "w1", "--client", "claude-code", "--role", "a worker", "--key-file", shared)
		before, err := os.ReadFile(shared)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := h.owner(t, "key", "w1", "--key-file", shared); err == nil || !strings.Contains(err.Error(), "is not a key file of hub:w1") {
			t.Fatalf("a hub key into the local name's key file: %v", err)
		}
		if after, _ := os.ReadFile(shared); string(after) != string(before) {
			t.Fatal("the local name's key file changed")
		}
	})
	t.Run("a hub key file given to the local name", func(t *testing.T) {
		h := newHubChannelWorld(t)
		h.adminOK(t, "register", "w1", "--owner", "Alice", "--client", "claude-code", "--role", "a worker")
		shared := filepath.Join(t.TempDir(), "w1-shared.key")
		h.ownerOK(t, "key", "w1", "--key-file", shared)
		before, err := os.ReadFile(shared)
		if err != nil {
			t.Fatal(err)
		}
		// Both local commands that write a key refuse it: register any file
		// that exists, reissue-key one that holds no local key.
		if _, err := h.w.run("register", "w1", "--client", "claude-code", "--role", "a worker", "--key-file", shared); err == nil || !strings.Contains(err.Error(), "already exists") {
			t.Fatalf("a local register into the hub name's key file: %v", err)
		}
		h.w.ok("register", "w1", "--client", "claude-code", "--role", "a worker")
		if _, err := h.w.run("reissue-key", "w1", "--key-file", shared); err == nil || !strings.Contains(err.Error(), "whose key it holds cannot be told") {
			t.Fatalf("a local reissue into the hub name's key file: %v", err)
		}
		if after, _ := os.ReadFile(shared); string(after) != string(before) {
			t.Fatal("the hub name's key file changed")
		}
	})
}
