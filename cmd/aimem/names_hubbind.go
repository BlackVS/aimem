package main

// aimem names bind hub:NAME and unbind hub:NAME: a checkout's hub name
// (docs/MESSAGES.md, "A session on a hub name"). The binding names the
// configured hub, the name, its key file and its client; the local service
// reads it at a session's points and claims the name on the hub.

import (
	"errors"
	"fmt"
	"net/http"
	"path/filepath"

	"aimem/internal/msgstore"
)

func namesBindHub(env namesEnv, addr, hubFlag, keyFile, dir string) error {
	name, err := msgstore.HubReg.ParseName(addr)
	if err != nil {
		return err
	}
	if b, err := msgstore.FindBinding(env.root, dir); err == nil && b != nil && b.Name == name {
		return fmt.Errorf("this checkout is bound to the local name %s; one checkout does not hold one name in both registries: bind a hub name of another name, or `aimem names unbind` first", msgstore.Address(name))
	}
	c, err := ownerHubClient(env, hubFlag)
	if err != nil {
		return err
	}
	// The hub says the name is this owner's and which client it is
	// registered for, which tells how a tool call gives its session.
	var n msgstore.Name
	if err := c.hubCall(http.MethodGet, hubNamePath(name, ""), nil, http.StatusOK, &n); err != nil {
		return err
	}
	if !msgstore.HasSessionSource(n.Client) {
		return fmt.Errorf("%s is registered for the client %s, whose session this version cannot identify yet", msgstore.HubReg.Name(name), n.Client)
	}
	path, def, err := hubKeyFile(env, c.hub, c.base, keyFile, name)
	if err != nil {
		return err
	}
	if err := hubKeyPlace(env, name, path, def); err != nil {
		return err
	}
	b, bpath, err := msgstore.SaveHubBinding(env.root, dir, msgstore.HubBinding{
		Hub: c.hub, Base: c.base, Name: name, KeyFile: filepath.Clean(path), Client: n.Client,
	})
	if err != nil {
		return err
	}
	fmt.Fprintf(env.out, "bound %s to %s on the hub %s\nbinding: %s\nkey file: %s\n", b.Checkout, msgstore.HubReg.Name(name), c.hub, bpath, b.KeyFile)
	if _, err := msgstore.ReadHubKey(b.KeyFile, name, c.base); err != nil {
		fmt.Fprintf(env.out, "The key file holds no key of %s on this hub yet: its owner sets one with `aimem names hub key %s`.\n", msgstore.HubReg.Name(name), name)
	}
	fmt.Fprintln(env.out, "The local service claims the name at each session's start in this checkout. Messages through the hub arrive by themselves at a session's start, a new prompt and the end of a turn.")
	return nil
}

func namesUnbindHub(env namesEnv, addr, dir string) error {
	name, err := msgstore.HubReg.ParseName(addr)
	if err != nil {
		return err
	}
	b, err := msgstore.LoadHubBinding(env.root, dir)
	if err == nil && b != nil && b.Name != name {
		return fmt.Errorf("this checkout is bound to %s, not %s; nothing was changed", msgstore.HubReg.Name(b.Name), msgstore.HubReg.Name(name))
	}
	if err == nil && b == nil {
		return errors.New("this directory has no hub name binding of its own; nothing was changed")
	}
	path, err := msgstore.RemoveHubBinding(env.root, dir)
	if err != nil {
		return err
	}
	fmt.Fprintf(env.out, "this checkout has no hub name binding now (%s)\n", path)
	return nil
}
