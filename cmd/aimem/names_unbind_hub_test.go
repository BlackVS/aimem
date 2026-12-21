package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aimem/internal/msgstore"
)

// hubBind writes a hub binding of name for dir, as `aimem names bind
// hub:NAME` saves it, and returns the binding's checkout.
func (w *namesWorld) hubBind(dir, name string) string {
	w.t.Helper()
	b, _, err := msgstore.SaveHubBinding(w.root, dir, msgstore.HubBinding{
		Hub: "h1", Base: "https://hub.test", Name: name, KeyFile: filepath.Join(w.root, name+".key"), Client: "claude-code",
	})
	if err != nil {
		w.t.Fatal(err)
	}
	return b.Checkout
}

// hubHint is the line a plain unbind prints for a hub binding of name held
// by the directory holder.
func hubHint(name, holder string) string {
	return "It is still bound to the hub name hub:" + name + " (the binding of " + holder + "); run in that directory, `aimem names unbind hub:" + name + "` removes that binding."
}

// followHint runs the hint's command where the hint says, and checks that
// it removed holder's hub binding.
func (w *namesWorld) followHint(name, holder string) {
	w.t.Helper()
	w.checkout = holder
	w.ok("unbind", "hub:"+name)
	if hb, err := msgstore.LoadHubBinding(w.root, holder); err != nil || hb != nil {
		w.t.Fatalf("the hub binding of %s after the hint = %+v, %v; want it removed", holder, hb, err)
	}
}

func (w *namesWorld) hubBound(dir, name string) {
	w.t.Helper()
	if hb, err := msgstore.LoadHubBinding(w.root, dir); err != nil || hb == nil || hb.Name != name {
		w.t.Fatalf("the hub binding of %s = %+v, %v; want hub:%s kept", dir, hb, err, name)
	}
}

// A plain unbind names a hub binding it leaves: the directory that holds it,
// and a command without a path to run there. Each row follows the hint.
func TestUnbindNamesTheHubBinding(t *testing.T) {
	const hubLine = "It is still bound to the hub name"
	t.Run("local binding only", func(t *testing.T) {
		w := newNamesWorld(t)
		w.ok("register", "b", "--client", "claude-code", "--role", "b")
		w.ok("bind", "b")
		out := w.ok("unbind")
		mustContain(t, out, "this checkout has no name binding now (")
		if strings.Contains(out, hubLine) {
			t.Fatalf("a hub line without a hub binding:\n%s", out)
		}
	})
	t.Run("hub binding only", func(t *testing.T) {
		w := newNamesWorld(t)
		top := w.hubBind(w.checkout, "w1")
		mustContain(t, w.ok("unbind"), hubHint("w1", top))
		w.hubBound(top, "w1")
		w.followHint("w1", top)
	})
	t.Run("both", func(t *testing.T) {
		w := newNamesWorld(t)
		w.ok("register", "b", "--client", "claude-code", "--role", "b")
		w.ok("bind", "b")
		top := w.hubBind(w.checkout, "w1")
		mustContain(t, w.ok("unbind"), "this checkout has no name binding now (", hubHint("w1", top))
		if b, err := msgstore.FindBinding(w.root, w.checkout); err != nil || b != nil {
			t.Fatalf("the local binding = %+v, %v; want it removed", b, err)
		}
		w.hubBound(top, "w1")
		w.followHint("w1", top)
	})
	t.Run("hub binding above the directory", func(t *testing.T) {
		w := newNamesWorld(t)
		top := w.gitTree("sub")
		w.hubBind(top, "w1")
		sub := filepath.Join(top, "sub")
		mustContain(t, w.ok("unbind", "--dir", sub), hubHint("w1", top))
		w.followHint("w1", top)
	})
	t.Run("--dir names another checkout bound to the same hub name", func(t *testing.T) {
		w := newNamesWorld(t)
		a := w.hubBind(w.checkout, "w1")
		b := w.hubBind(t.TempDir(), "w1")
		mustContain(t, w.ok("unbind", "--dir", b), hubHint("w1", b))
		w.followHint("w1", b)
		w.hubBound(a, "w1")
	})
	t.Run("a directory with a space", func(t *testing.T) {
		w := newNamesWorld(t)
		dir := filepath.Join(t.TempDir(), "my repo")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		holder := w.hubBind(dir, "w1")
		if !strings.Contains(holder, " ") {
			t.Fatalf("the binding's checkout %q lost its space", holder)
		}
		mustContain(t, w.ok("unbind", "--dir", dir), hubHint("w1", holder))
		w.followHint("w1", holder)
	})
}
