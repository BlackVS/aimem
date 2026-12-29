package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aimem/internal/process"
)

// The whole command line in a process of its own, against `aimem serve` in
// another: the documents' commands, with aimem's own process set and its
// roles. The hub is not reachable, so the set is this machine's copy.
func TestWireMemberCommandLine(t *testing.T) {
	root, home, base := t.TempDir(), t.TempDir(), t.TempDir()
	put := func(path, text string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	put(filepath.Join(root, "hub.json"), `{"hubs":{"team":{"url":"http://127.0.0.1:1","token":"t"}},"default":"team"}`)
	put(filepath.Join(home, ".codex", "config.toml"), "[mcp_servers.aimem]\ncommand = \"aimem\"\nargs = [\"mcp\"]\n")
	ref := process.Ref{Repo: "https://127.0.0.1:1/process.git", Commit: strings.Repeat("ab", 20), Manifest: "processes/aimem/manifest.json"}
	set := filepath.Join("..", "..", "processes", "aimem")
	files, err := os.ReadDir(set)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		raw, err := os.ReadFile(filepath.Join(set, f.Name()))
		if err != nil {
			t.Fatal(err)
		}
		put(filepath.Join(process.CacheDir(root, ref), "processes", "aimem", f.Name()), string(raw))
	}
	put(filepath.Join(process.CacheDir(root, ref), ".complete"), ref.Manifest+"\n")
	last, _ := json.Marshal(map[string]any{"ref": ref, "observed_at": "2026-12-29T00:00:00Z", "hub": "team", "hub_url": "http://127.0.0.1:1"})
	put(filepath.Join(root, "process", "last-orders.json"), string(last))
	arch, work := filepath.Join(base, "orders-arch"), filepath.Join(base, "orders-work")
	for _, d := range []string{arch, work} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	sock := shortSocket(t)
	env := childEnvHome(t, home, root, sock, "v9.9.9", "AIMEM_TEST_PERSON=1")
	startServe(t, env, sock)
	run := func(code int, args ...string) string {
		t.Helper()
		r := runChild(t, env, args...)
		t.Logf("$ aimem %s\n%s%s(exit %d)", strings.Join(args, " "), r.stdout, r.stderr, r.code)
		if r.code != code {
			t.Fatalf("aimem %v: exit %d, want %d", args, r.code, code)
		}
		return r.stdout + r.stderr
	}
	members := []string{"wire", "-p", "orders", "--hub", "team", "--member", "architect:arch:claude-code:" + arch, "--member", "worker:work:codex:" + work}
	contains(t, run(1, append(members, "--check")...), "a run would register the name", "without --check writes what is missing")
	contains(t, run(0, members...), "this machine's copy of the process", "role architect, answers to the person", "role worker, reports to local:arch", "Left for you:")
	contains(t, run(0, members...), "record     present: ", "permission, present")
	run(0, append(members, "--check")...)
	contains(t, run(0, "wire", "--members", "--check"), "local:work (worker of project orders, active)")
	contains(t, run(0, "wire", "--members"), "wiring     present")
	contains(t, run(0, "names", "list"), "local:arch", "the architect of project orders")
	contains(t, run(1, "wire", "-p", "orders", "--member", "reviewer:rev:codex:"+base), "has no role reviewer, for rev; it has architect, worker")
	contains(t, run(0, "names", "disable", "work"), "work")
	contains(t, run(0, "names", "unbind", "--dir", work), "has no name binding now")
	contains(t, run(0, "names", "wake", "off", "work"), "work")
	contains(t, run(0, "names", "revoke-key", "work"), "work")
	contains(t, run(0, "permissions", "revoke", "codex"), "Codex")
}
