package mcp

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aimem/internal/procid"
	"aimem/internal/procid/procidtest"
)

// A Claude Code client whose program's file was renamed while it ran, as
// its own update does on Windows. hook is the claim of a session start (a
// compaction is one too) with the client process that a hook of the client
// finds; the MCP server's client is found in the same way.
func TestRenamedClientKeepsItsName(t *testing.T) {
	type world struct {
		*messaging
		c      *procidtest.Client
		server procid.Process // the client process the MCP server found at its start
	}
	hook := func(w *world, session string) { w.start("arch", session, w.c.Look().Client) }
	change := func(w *world) { w.end("arch", "s-old"); hook(w, "s-new") }
	rename := func(w *world) { w.c.Rename(filepath.Base(w.c.File) + ".old.1798085260303.37340") }
	for name, c := range map[string]struct {
		do      func(w *world)
		own     string // the id the MCP server got at its start
		refused bool
	}{
		"1: renamed, then a compaction": {func(w *world) { rename(w); hook(w, "s-old") }, "s-old", false},
		"2: a clear, renamed, then a compaction": {func(w *world) {
			change(w)
			hook(w, "s-new")
			rename(w)
			hook(w, "s-new")
		}, "s-old", false},
		"3: renamed, then a clear": {func(w *world) { rename(w); change(w) }, "s-old", false},
		"4: renamed, the server reconnected, then a clear": {func(w *world) {
			rename(w)
			w.server = w.c.Look().Client
			change(w)
		}, "s-old", false},
		"5: renamed twice with a new file in place, then a clear": {func(w *world) {
			first := w.c.File
			rename(w)
			if err := os.WriteFile(first, []byte("new"), 0o700); err != nil {
				w.t.Fatal(err)
			}
			w.c.Rename("zz.tmp")
			change(w)
		}, "s-old", false},
		"6: an earlier hook recorded no process, before the next start": {func(w *world) {
			change(w)
			rename(w)
			w.start("arch", "s-new", procid.Process{})
		}, "s-old", true},
		"6: an earlier hook recorded no process, after the next start": {func(w *world) {
			change(w)
			rename(w)
			w.start("arch", "s-new", procid.Process{})
			hook(w, "s-new")
		}, "s-old", false},
	} {
		t.Run(name, func(t *testing.T) {
			w := &world{messaging: newMessaging(t), c: procidtest.Start(t, "claude")}
			w.named("worker")
			w.register("arch", "claude-code")
			w.server = w.c.Look().Client
			hook(w, "s-old")
			c.do(w)
			s := w.messaging.server("arch", c.own, w.server)
			text, isErr := call(t, s, "send", sendTo("worker", "k"))
			dir, _ := call(t, s, "find", map[string]any{"names": true})
			if c.refused {
				if !isErr || !strings.Contains(text, "this process has session id s-old, and the claim records session s-new") {
					t.Fatalf("send: %v %s", isErr, text)
				}
				return
			}
			if isErr || !strings.Contains(text, "from local:arch") || !strings.HasPrefix(dir, "You act as local:arch.\n") {
				t.Fatalf("send: %v %s\nfind: %s", isErr, text, dir)
			}
		})
	}
}
