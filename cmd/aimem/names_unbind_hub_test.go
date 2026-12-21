package main

import (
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

// A plain unbind names the hub form whenever a hub binding holds in the
// directory, and leaves that binding in place.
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
		out := w.ok("unbind")
		mustContain(t, out, "It is still bound to the hub name hub:w1 (the binding of "+top+"); `aimem names unbind hub:w1` removes that binding.")
		if hb, err := msgstore.FindHubBinding(w.root, w.checkout); err != nil || hb == nil || hb.Name != "w1" {
			t.Fatalf("the hub binding = %+v, %v; want it kept", hb, err)
		}
	})
	t.Run("both", func(t *testing.T) {
		w := newNamesWorld(t)
		w.ok("register", "b", "--client", "claude-code", "--role", "b")
		w.ok("bind", "b")
		top := w.hubBind(w.checkout, "w1")
		out := w.ok("unbind")
		mustContain(t, out, "this checkout has no name binding now (", "It is still bound to the hub name hub:w1 (the binding of "+top+"); `aimem names unbind hub:w1` removes that binding.")
		if b, err := msgstore.FindBinding(w.root, w.checkout); err != nil || b != nil {
			t.Fatalf("the local binding = %+v, %v; want it removed", b, err)
		}
		if hb, err := msgstore.FindHubBinding(w.root, w.checkout); err != nil || hb == nil {
			t.Fatalf("the hub binding = %+v, %v; want it kept", hb, err)
		}
	})
	t.Run("hub binding above the directory", func(t *testing.T) {
		w := newNamesWorld(t)
		top := w.gitTree("sub")
		w.hubBind(top, "w1")
		out := w.ok("unbind", "--dir", filepath.Join(top, "sub"))
		mustContain(t, out, "`aimem names unbind hub:w1 --dir "+top+"` removes that binding.")
	})
}
