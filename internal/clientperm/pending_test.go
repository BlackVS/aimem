package clientperm

import (
	"testing"
)

// Pending says before Allow what Allow would do, and writes nothing.
func TestPending(t *testing.T) {
	const codex = "[mcp_servers.aimem]\ncommand = \"aimem\"\n"
	for name, c := range map[string]struct {
		client, file string
		absent, fail bool
	}{
		"claude, no file":             {client: "claude", absent: true},
		"claude, a person's settings": {client: "claude", file: claudePerson},
		"claude, broken":              {client: "claude", file: "{", fail: true},
		"codex":                       {client: "codex", file: codex},
		"codex, no file":              {client: "codex", absent: true, fail: true},
		"codex, no server":            {client: "codex", file: "model = \"x\"\n", fail: true},
	} {
		t.Run(name, func(t *testing.T) {
			p := scratch(t)
			path := p.ClaudeSettings
			if c.client == "codex" {
				path = p.CodexConfig
			}
			if !c.absent {
				put(t, path, []byte(c.file))
			}
			pending, err := Pending(p, c.client)
			if (err != nil) != c.fail || err == nil && !pending {
				t.Fatalf("%v %v", pending, err)
			}
			if string(read(t, path)) != c.file || read(t, p.Record) != nil {
				t.Fatal("something was written")
			}
			_, aerr := Allow(p, c.client, now)
			if (aerr != nil) != c.fail || aerr != nil && aerr.Error() != err.Error() {
				t.Fatalf("Allow: %v\nPending: %v", aerr, err)
			}
			if c.fail {
				return
			}
			if pending, err := Pending(p, c.client); err != nil || pending {
				t.Fatalf("after Allow: %v %v", pending, err)
			}
			// The answer is yes, and the entries were taken out by hand.
			allowed := read(t, path)
			put(t, path, []byte(c.file))
			if c.absent {
				put(t, path, []byte("{}"))
			}
			if pending, err := Pending(p, c.client); err != nil || !pending {
				t.Fatalf("the entries are gone: %v %v", pending, err)
			}
			put(t, path, allowed)
			if _, err := Revoke(p, c.client, now); err != nil {
				t.Fatal(err)
			}
			if pending, err := Pending(p, c.client); err != nil || !pending {
				t.Fatalf("after Revoke: %v %v", pending, err)
			}
		})
	}
	// The person's own entries give the permission: the answer is missing,
	// so the first Allow records it and the next has nothing to do.
	p := scratch(t)
	put(t, p.ClaudeSettings, []byte(`{"permissions":{"allow":["mcp__aimem__send","mcp__aimem__find"]}}`))
	for _, want := range []bool{true, false} {
		if pending, err := Pending(p, "claude"); err != nil || pending != want {
			t.Fatalf("%v %v", pending, err)
		}
		if _, err := Allow(p, "claude", now); err != nil {
			t.Fatal(err)
		}
	}
	put(t, p.Record, []byte("{"))
	if _, err := Pending(p, "claude"); err == nil {
		t.Fatal("a broken record")
	}
}
