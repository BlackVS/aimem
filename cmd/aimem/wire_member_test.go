package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"aimem/internal/adapter"
	"aimem/internal/clientperm"
	"aimem/internal/hubtest"
	"aimem/internal/ident"
	"aimem/internal/msgstore"
	"aimem/internal/process"
	"aimem/internal/processctx"
	"aimem/internal/server"
	"aimem/internal/taskcred"
	"aimem/internal/wiring"
)

// memberWorld is a real local service with a person at its socket, a hub
// list that names two hubs, a home of the account's clients, and a process
// whose roles the test sets.
type memberWorld struct {
	*namesWorld
	home  string
	base  string // the parent of the members' folders
	roles map[string]string
	why   error  // the process cannot be read
	hub   string // the hub the process was read from
	real  bool   // the process is read by the command's own lookup
}

func newMemberWorld(t *testing.T) *memberWorld {
	t.Helper()
	setCodexNote(t, "")
	w := &memberWorld{namesWorld: newNamesWorld(t), home: t.TempDir(), roles: map[string]string{"architect": "", "worker": "architect"}}
	var err error
	if w.base, err = msgstore.Canonical(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(server.CallerForTests(true))
	w.write(t, filepath.Join(w.root, "hub.json"), `{"hubs":{"team":{"url":"http://127.0.0.1:1","token":"t"},"second":{"url":"http://127.0.0.1:1","token":"t"}},"default":"team"}`)
	w.write(t, filepath.Join(w.home, ".codex", "config.toml"), "[mcp_servers.aimem]\ncommand = \"aimem\"\nargs = [\"mcp\"]\n")
	w.codexHooks(t, wiring.CodexAccountHooks)
	return w
}

func (w *memberWorld) write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (w *memberWorld) codexHooks(t *testing.T, hooks []wiring.CodexAccountHook) {
	t.Helper()
	events := map[string][]any{}
	for _, h := range hooks {
		events[h.Event] = append(events[h.Event], map[string]any{"hooks": []any{map[string]any{"type": "command", "command": h.Command}}})
	}
	raw, _ := json.Marshal(map[string]any{"hooks": events})
	w.write(t, filepath.Join(w.home, ".codex", "hooks.json"), string(raw))
}

// dir makes a member's folder.
func (w *memberWorld) dir(t *testing.T, name string) string {
	t.Helper()
	d := filepath.Join(w.base, name)
	if err := os.MkdirAll(d, 0o755); err != nil {
		t.Fatal(err)
	}
	return d
}

func (w *memberWorld) env(out *bytes.Buffer) memberEnv {
	return memberEnv{
		namesEnv: namesEnv{call: namesSocket, root: w.root, getenv: func(string) string { return "" }, out: out},
		home:     w.home,
		perms:    clientperm.DefaultPaths(w.home, w.root, func(string) string { return "" }),
		load: func(dir, project, hub string) (*process.Set, error) {
			w.hub = hub
			if w.real {
				own, err := newMemberEnv(out)
				if err != nil {
					w.t.Fatal(err)
				}
				return own.load(dir, project, hub)
			}
			if w.why != nil {
				return nil, w.why
			}
			set := &process.Set{Templates: map[string]json.RawMessage{"task": json.RawMessage(`{}`)}}
			for role, to := range w.roles {
				set.Templates["role-"+role] = json.RawMessage(fmt.Sprintf(`{"version":1,"role":%q,"reports_to":%q,"text":["x"]}`, role, to))
			}
			return set, nil
		},
		now: time.Now,
	}
}

func (w *memberWorld) wire(o memberOptions, values ...string) (string, error) {
	var out bytes.Buffer
	if o.project == "" {
		o.project = "demo"
	}
	err := wireMember(values, o, w.env(&out))
	fmt.Fprintf(&w.transcript, "%s%v\n", out.String(), err)
	return out.String(), err
}

func (w *memberWorld) mustWire(t *testing.T, o memberOptions, values ...string) string {
	t.Helper()
	out, err := w.wire(o, values...)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	return out
}

// both are the plain two members.
func (w *memberWorld) both(t *testing.T) (arch, work string) {
	t.Helper()
	return "architect:arch:claude-code:" + w.dir(t, "arch"), "worker:work:codex:" + w.dir(t, "work")
}

// inQuotes is a folder with a space in its name as a printed command has it,
// written out here: the command's own function would agree with itself.
func inQuotes(v string) string {
	if runtime.GOOS == "windows" {
		return `"` + v + `"`
	}
	return "'" + v + "'"
}

// files is everything the command may write: the state root, the account's
// client files and the members' folders.
func (w *memberWorld) files(t *testing.T) map[string]string {
	t.Helper()
	all := map[string]string{}
	for what, root := range map[string]string{"root": w.root, "home": w.home, "folders": w.base} {
		if _, err := os.Stat(root); err != nil {
			continue
		}
		for k, v := range rootSnapshot(t, root) {
			if !strings.HasSuffix(k, "-journal") {
				all[what+"/"+k] = v
			}
		}
	}
	return all
}

// refusedWire runs the command, as a run and as a check, and proves that
// neither wrote anything.
func (w *memberWorld) refusedWire(t *testing.T, o memberOptions, wants []string, values ...string) {
	t.Helper()
	w.ok("list") // the store's file is there before the comparison
	before := w.files(t)
	for _, check := range []bool{false, true} {
		o.check = check
		out, err := w.wire(o, values...)
		if err == nil {
			t.Fatalf("check %v: not refused\n%s", check, out)
		}
		for _, want := range wants {
			if !strings.Contains(err.Error(), want) {
				t.Fatalf("check %v: no %q in: %v", check, want, err)
			}
		}
		sameRootSnapshot(t, "after the refusal", before, w.files(t))
	}
}

func contains(t *testing.T, text string, wants ...string) {
	t.Helper()
	for _, w := range wants {
		if !strings.Contains(text, w) {
			t.Fatalf("no %q in:\n%s", w, text)
		}
	}
}

func TestWireMemberSetsUpAndASecondRunChangesNothing(t *testing.T) {
	w := newMemberWorld(t)
	arch, work := w.both(t)
	// --check first: it says what a run would write, and writes nothing.
	w.ok("list")
	before := w.files(t)
	out, err := w.wire(memberOptions{check: true}, work, arch)
	if err == nil || !strings.Contains(err.Error(), "without --check writes what is missing") {
		t.Fatalf("%v\n%s", err, out)
	}
	contains(t, out, "missing: a run would make one in", "missing: a run would register the name: project demo on the hub team, role worker, reports to local:arch",
		"missing: a run would turn it on, at most 20 wakes in an hour", "missing: a run would bind", "missing: a run would allow send and find", ".claude/settings.json")
	sameRootSnapshot(t, "--check", before, w.files(t))

	// The worker is given first; its lead is set up before it.
	out = w.mustWire(t, memberOptions{}, work, arch)
	contains(t, out, "the name is registered: project demo on the hub team, role architect, answers to the person",
		"the name is registered: project demo on the hub team, role worker, reports to local:arch", "turned on, at most 20 wakes in an hour",
		"Left for you:", "- start claude in "+w.dir(t, "arch"), "- start codex in "+w.dir(t, "work")+`; when it asks "Hooks need review", choose "Trust all and continue"`,
		`"check your messages"`, "Then check: aimem names list")
	if strings.Index(out, "local:arch") > strings.Index(out, "worker local:work") {
		t.Fatalf("the lead is not first:\n%s", out)
	}
	if w.hub != "team" {
		t.Fatalf("the process was read from the hub %q", w.hub)
	}
	for _, n := range []string{"arch", "work"} {
		if _, err := msgstore.ReadKey(msgstore.DefaultKeyFile(w.root, n)); err != nil {
			t.Fatal(err)
		}
		if b, err := msgstore.LoadBinding(w.root, w.dir(t, n)); err != nil || b == nil || b.Name != n {
			t.Fatalf("binding of %s: %+v %v", n, b, err)
		}
		contains(t, w.ok("wakes", n), "local:"+n+"  on")
		if raw, _ := os.ReadFile(filepath.Join(w.dir(t, n), ".aimem.json")); !strings.Contains(string(raw), `"project": "demo"`) || strings.Contains(string(raw), `"hub"`) {
			t.Fatalf(".aimem.json of %s: %s", n, raw)
		}
	}
	perms, err := clientperm.Status(w.env(&bytes.Buffer{}).perms)
	if err != nil || !perms[0].Allowed() || !perms[1].Allowed() {
		t.Fatalf("%+v %v", perms, err)
	}

	// Each second-run cell: every step says present and no byte changes.
	before = w.files(t)
	out = w.mustWire(t, memberOptions{}, work, arch)
	for what, n := range map[string]int{"key        present": 2, "record     present: ": 2, "waking     on as it was": 2, "wiring     present": 2, "binding    present": 2, "permission, present": 2} {
		if strings.Count(out, what) != n {
			t.Fatalf("%q is not there %d times:\n%s", what, n, out)
		}
	}
	sameRootSnapshot(t, "a second run", before, w.files(t))
	out = w.mustWire(t, memberOptions{check: true}, arch, work)
	contains(t, out, "role architect, answers to the person", "role worker, reports to local:arch")
	sameRootSnapshot(t, "--check of what is set up", before, w.files(t))
	for _, n := range []string{"arch", "work"} { // no key in any output
		key, _ := msgstore.ReadKey(msgstore.DefaultKeyFile(w.root, n))
		if strings.Contains(w.transcript.String(), key) {
			t.Fatal("a key was printed")
		}
	}
}

// Second-run cells that a person changed in between.
func TestWireMemberSecondRunCells(t *testing.T) {
	setUp := func(t *testing.T) (*memberWorld, string, string) {
		w := newMemberWorld(t)
		arch, work := w.both(t)
		w.mustWire(t, memberOptions{}, arch, work)
		return w, arch, work
	}
	t.Run("waking turned off stays off", func(t *testing.T) {
		w, arch, work := setUp(t)
		w.ok("wake", "off", "work")
		before := w.files(t)
		contains(t, w.mustWire(t, memberOptions{}, arch, work), "off as it was, last set by", "waking is off for local:work: `aimem names wake on work` turns it on")
		sameRootSnapshot(t, "the run", before, w.files(t))
	})
	t.Run("key replaced", func(t *testing.T) {
		w, arch, _ := setUp(t)
		key, _ := msgstore.NewKey()
		w.write(t, msgstore.DefaultKeyFile(w.root, "arch"), key+"\n")
		w.refusedWire(t, memberOptions{}, []string{"does not hold the current key of local:arch", "`aimem names reissue-key arch`"}, arch)
	})
	t.Run("a hook taken out is written again", func(t *testing.T) {
		w, arch, work := setUp(t)
		p := filepath.Join(w.dir(t, "work"), ".codex", "hooks.json")
		os.Remove(p)
		contains(t, w.mustWire(t, memberOptions{}, arch, work), "written: .codex/hooks.json")
	})
	t.Run("binding removed", func(t *testing.T) {
		w, arch, _ := setUp(t)
		w.ok("unbind", "--dir", w.dir(t, "arch"))
		contains(t, w.mustWire(t, memberOptions{}, arch), "binding    written: ")
	})
	t.Run("folder bound to another name", func(t *testing.T) {
		w, arch, _ := setUp(t)
		w.ok("register", "x", "--client", "codex", "--role", "r")
		w.ok("bind", "x", "--dir", w.dir(t, "arch"))
		w.refusedWire(t, memberOptions{}, []string{"is bound to local:x, not to local:arch", "`aimem names unbind --dir"}, arch)
		d := w.dir(t, "x here")
		w.ok("bind", "x", "--dir", d)
		w.refusedWire(t, memberOptions{}, []string{d + " is bound to local:x, not to local:late: `aimem names unbind --dir " + inQuotes(d) + "` ends that binding"}, "worker:late:codex:"+d)
	})
	t.Run("another folder while the first is there", func(t *testing.T) {
		w, _, _ := setUp(t)
		w.refusedWire(t, memberOptions{}, []string{"local:work is recorded with the folder " + w.dir(t, "work"), "that folder is there"}, "worker:work:codex:"+w.dir(t, "work2"))
	})
	t.Run("another folder when the first is gone", func(t *testing.T) {
		w, _, _ := setUp(t)
		gone := w.dir(t, "work")
		if err := os.Rename(gone, filepath.Join(w.base, "work2")); err != nil {
			t.Fatal(err)
		}
		v := "worker:work:codex:" + w.dir(t, "work2")
		if out, err := w.wire(memberOptions{check: true}, v); err == nil || !strings.Contains(out, "missing: a run would replace the folder "+gone+", which is gone") {
			t.Fatalf("%v\n%s", err, out)
		}
		contains(t, w.mustWire(t, memberOptions{}, v), "the folder replaces "+gone+", which is gone", "the binding of "+gone+", which is gone, is left as it is", "binding    written")
		contains(t, w.mustWire(t, memberOptions{}, v), "record     present", "binding    present")
	})
	t.Run("another client, role, project, hub", func(t *testing.T) {
		w, _, _ := setUp(t)
		w.roles["reviewer"] = "architect"
		d := w.dir(t, "work")
		w.refusedWire(t, memberOptions{}, []string{"registered for the client codex, not claude-code"}, "worker:work:claude-code:"+d)
		w.refusedWire(t, memberOptions{}, []string{"recorded as the worker of project demo, not as its reviewer"}, "reviewer:work:codex:"+d)
		w.refusedWire(t, memberOptions{project: "other"}, []string{"belongs to the project demo, by " + filepath.Join(d, ".aimem.json")}, "worker:work:codex:"+d)
		os.Remove(filepath.Join(d, ".aimem.json"))
		w.refusedWire(t, memberOptions{project: "other"}, []string{"recorded as a member of project demo"}, "worker:work:codex:"+d)
		w.refusedWire(t, memberOptions{hub: "second"}, []string{"on the hub team, not on second", "`--hub team` goes on"}, "worker:work:codex:"+d)
		// The machine's default changed since: the same command is refused,
		// and with the hub it names it goes on.
		raw, _ := os.ReadFile(filepath.Join(w.root, "hub.json"))
		w.write(t, filepath.Join(w.root, "hub.json"), strings.Replace(string(raw), `"default":"team"`, `"default":"second"`, 1))
		w.refusedWire(t, memberOptions{}, []string{"on the hub team, not on second", "`--hub team` goes on"}, "worker:work:codex:"+d)
		w.mustWire(t, memberOptions{hub: "team"}, "worker:work:codex:"+d)
	})
	t.Run("the process changed", func(t *testing.T) {
		w, _, work := setUp(t)
		w.roles["chief"], w.roles["worker"] = "", "chief"
		w.refusedWire(t, memberOptions{}, []string{"recorded with the lead local:arch", "reports to the role chief, which nobody holds"}, work)
		delete(w.roles, "worker")
		w.refusedWire(t, memberOptions{}, []string{"has no role worker, for work; it has architect, chief"}, work)
	})
}

// The table of existing names (section 4), row by row. The rows on the
// registry's own state are in internal/msgstore/members_test.go too.
func TestWireMemberAdoptsAnExistingName(t *testing.T) {
	start := func(t *testing.T, args ...string) (*memberWorld, string, string) {
		w := newMemberWorld(t)
		w.ok(append([]string{"register", "arch", "--client", "claude-code", "--role", "my own words"}, args...)...)
		d := w.dir(t, "arch")
		return w, d, "architect:arch:claude-code:" + d
	}
	t.Run("bound here, key elsewhere", func(t *testing.T) {
		key := filepath.Join(t.TempDir(), "my.key")
		w, d, v := start(t, "--key-file", key)
		w.ok("bind", "arch", "--dir", d, "--key-file", key)
		b, _ := msgstore.LoadBinding(w.root, d)
		contains(t, w.mustWire(t, memberOptions{}, v), "key        present", "the name is adopted: ", "turned on", "binding    present", "wiring     written", "permission, written")
		if after, _ := msgstore.LoadBinding(w.root, d); *after != *b {
			t.Fatalf("the binding changed: %+v", after)
		}
		contains(t, w.ok("show", "arch"), "role:     my own words", "gen 1")
		if fileExists(msgstore.DefaultKeyFile(w.root, "arch")) {
			t.Fatal("a second key file")
		}
	})
	t.Run("not bound", func(t *testing.T) {
		w, _, v := start(t)
		contains(t, w.mustWire(t, memberOptions{}, v), "the name is adopted: ", "binding    written")
	})
	t.Run("waking set before", func(t *testing.T) {
		w, _, v := start(t)
		w.ok("wake", "off", "arch")
		contains(t, w.mustWire(t, memberOptions{}, v), "off as it was", "`aimem names wake on arch`")
	})
	t.Run("bound to another folder as well", func(t *testing.T) {
		w, d, v := start(t)
		other := w.dir(t, "other place")
		w.ok("bind", "arch", "--dir", d)
		w.ok("bind", "arch", "--dir", other)
		w.refusedWire(t, memberOptions{}, []string{"local:arch is bound to another folder as well, " + other, "`aimem names unbind --dir " + inQuotes(other) + "`"}, v)
		os.RemoveAll(other) // gone: ignored and reported
		contains(t, w.mustWire(t, memberOptions{}, v), "the binding of "+other+", which is gone")
	})
	t.Run("another client", func(t *testing.T) {
		w, d, _ := start(t)
		w.refusedWire(t, memberOptions{}, []string{"registered for the client claude-code, not codex"}, "architect:arch:codex:"+d)
	})
	t.Run("disabled", func(t *testing.T) {
		w, _, v := start(t)
		w.ok("disable", "arch")
		w.refusedWire(t, memberOptions{}, []string{"`aimem names enable arch`"}, v)
	})
	t.Run("key revoked", func(t *testing.T) {
		w, _, v := start(t)
		w.ok("revoke-key", "arch")
		w.refusedWire(t, memberOptions{}, []string{"`aimem names reissue-key arch`"}, v)
	})
	t.Run("key elsewhere and no binding that says where", func(t *testing.T) {
		w, _, _ := start(t, "--key-file", filepath.Join(t.TempDir(), "my.key"))
		d := w.dir(t, "the arch")
		w.refusedWire(t, memberOptions{}, []string{"`aimem names bind arch --key-file PATH --dir " + inQuotes(d) + "` tells it", "`aimem names reissue-key arch`"}, "architect:arch:claude-code:"+d)
	})
	t.Run("not registered, a usable key file: interrupted before", func(t *testing.T) {
		w := newMemberWorld(t)
		if _, err := placeNewKey(msgstore.DefaultKeyFile(w.root, "arch")); err != nil {
			t.Fatal(err)
		}
		raw, _ := os.ReadFile(msgstore.DefaultKeyFile(w.root, "arch"))
		contains(t, w.mustWire(t, memberOptions{}, "architect:arch:claude-code:"+w.dir(t, "arch")), "key        present", "the name is registered: ")
		if after, _ := os.ReadFile(msgstore.DefaultKeyFile(w.root, "arch")); string(after) != string(raw) {
			t.Fatal("the key was replaced")
		}
	})
	t.Run("not registered, a key file that is no key or another's", func(t *testing.T) {
		w, _, _ := start(t)
		file := msgstore.DefaultKeyFile(w.root, "new")
		v := "architect:new:claude-code:" + w.dir(t, "new")
		if _, err := placeNewKey(file); err != nil { // for its access rights
			t.Fatal(err)
		}
		for text, want := range map[string]string{"notes\n": "holds no name key", "": "does not hold one name key"} {
			w.write(t, file, text)
			w.refusedWire(t, memberOptions{}, []string{want, file}, v)
		}
		raw, _ := os.ReadFile(msgstore.DefaultKeyFile(w.root, "arch"))
		w.write(t, file, string(raw))
		w.refusedWire(t, memberOptions{}, []string{"its key file holds the current key of local:arch"}, v)
	})
	t.Run("a session holds it", func(t *testing.T) {
		w, d, v := start(t)
		w.ok("bind", "arch", "--dir", d)
		w.checkout = d
		w.ok("claim", "--session", "s1")
		contains(t, w.mustWire(t, memberOptions{}, v), "restart the session that holds local:arch: this run wrote wiring into "+d+", and a running session keeps its old hooks")
		if out := w.mustWire(t, memberOptions{}, v); !strings.Contains(out, "Nothing is left for you.") {
			t.Fatalf("a second run:\n%s", out)
		}
	})
	t.Run("a session holds it in a wired folder", func(t *testing.T) {
		w, d, v := start(t)
		if _, err := wiring.Wire(d, wiring.ProjectOptions{Project: "demo", Home: w.home, StateRoot: w.root}); err != nil {
			t.Fatal(err)
		}
		w.ok("bind", "arch", "--dir", d)
		w.checkout = d
		w.ok("claim", "--session", "s1")
		out := w.mustWire(t, memberOptions{}, v)
		contains(t, out, "the name is adopted: ", "wiring     present", "Left for you:\n  - restart the session that holds local:arch, or type /clear in it: a session is told its role and its lead only at its start\n")
		if strings.Contains(out, "old hooks") {
			t.Fatalf("a reason that does not apply:\n%s", out)
		}
		contains(t, w.mustWire(t, memberOptions{}, v), "Nothing is left for you.")
	})
	t.Run("an unreadable binding file", func(t *testing.T) {
		w, _, v := start(t)
		p := filepath.Join(msgstore.KeysDir(w.root), "bindings", "zz.json")
		w.write(t, p, "{")
		w.refusedWire(t, memberOptions{}, []string{p, "cannot be told"}, v)
	})
}

// Roles, leads, hubs and folders: every refusal before the first write.
func TestWireMemberRefusesBeforeTheFirstWrite(t *testing.T) {
	w := newMemberWorld(t)
	arch, work := w.both(t)
	d := w.dir(t, "x")
	w.refusedWire(t, memberOptions{}, []string{"local:work has no lead", "--member architect:NAME:CLIENT:DIR"}, work)
	w.refusedWire(t, memberOptions{}, []string{"has no role lead, for l; it has architect, worker"}, arch, "lead:l:codex:"+d)
	w.refusedWire(t, memberOptions{}, []string{"local:arch is already the architect of project demo"}, arch, "architect:arch2:codex:"+d)
	w.refusedWire(t, memberOptions{}, []string{"the name arch is given twice"}, arch, "worker:arch:codex:"+d)
	w.refusedWire(t, memberOptions{}, []string{"arch and work have one folder"}, arch, "worker:work:codex:"+filepath.Join(w.base, "x", "..", "arch"))
	w.refusedWire(t, memberOptions{}, []string{"CLIENT is claude-code or codex, not \"opencode\""}, "architect:arch:opencode:"+d)
	w.refusedWire(t, memberOptions{}, []string{"CLIENT is claude-code or codex, not \"claude\""}, "architect:arch:claude:"+d)
	w.refusedWire(t, memberOptions{}, []string{"use lowercase letters"}, "architect:Arch:codex:"+d)
	w.refusedWire(t, memberOptions{}, []string{"is not ROLE:NAME:CLIENT:DIR"}, "architect:arch:codex")
	file := filepath.Join(w.base, "a file")
	w.write(t, file, "x")
	w.refusedWire(t, memberOptions{}, []string{file + " is not a directory"}, "architect:arch:codex:"+file)
	w.refusedWire(t, memberOptions{}, []string{"there is no directory " + filepath.Join(d, "none")}, "architect:arch:codex:"+filepath.Join(d, "none"))
	w.refusedWire(t, memberOptions{}, []string{"DIR is empty"}, "architect:arch:codex:")
	w.dir(t, "~/demo") // refused where such a directory exists as well
	t.Chdir(w.base)
	for _, d := range []string{"~", "~/demo", `~\demo`, "~/none"} {
		w.refusedWire(t, memberOptions{}, []string{"DIR is " + d + ": the shell does not replace ~ after a colon, so write the path out"}, "architect:arch:codex:"+d)
	}
	if m, err := parseMember("architect:arch:codex:./~/demo"); err != nil || m.dir != filepath.Join(w.base, "~", "demo") {
		t.Fatalf("a directory of that name: %+v %v", m, err)
	}
	w.refusedWire(t, memberOptions{}, []string{"has no ROLE"}, ":arch:codex:"+d)
	w.refusedWire(t, memberOptions{hub: "Bad"}, []string{"invalid hub name"}, arch)
	w.refusedWire(t, memberOptions{project: "user"}, []string{"invalid project name"}, arch)
	w.refusedWire(t, memberOptions{}, []string{"refusing to wire the home directory"}, "architect:arch:claude-code:"+w.home)
	w.refusedWire(t, memberOptions{}, []string{"inside aimem's state root"}, "architect:arch:claude-code:"+msgstore.Dir(w.root))

	// A role that some role reports to has one holder, with no code for its
	// name; the last level has as many as wanted.
	w.roles = map[string]string{"chief": "", "second": "chief", "hand": "second"}
	w.refusedWire(t, memberOptions{}, []string{"local:s1 is already the second of project demo"}, "second:s1:codex:"+w.dir(t, "s1"), "second:s2:codex:"+w.dir(t, "s2"), "chief:c:codex:"+w.dir(t, "c"))
	w.roles = map[string]string{"architect": "", "worker": "architect"}

	// The process.
	w.why = errors.New("said why; do this")
	w.refusedWire(t, memberOptions{}, []string{"the process of the project demo cannot be read from the hub team", "said why; do this; run the command again when the hub gives it"}, arch)
	w.why, w.roles = nil, nil
	w.refusedWire(t, memberOptions{}, []string{"has no roles"}, arch)
	w.roles = map[string]string{"architect": "nobody"}
	w.refusedWire(t, memberOptions{}, []string{"reports_to \"nobody\" is not a role"}, arch)

	// A folder that belongs elsewhere.
	w.roles = map[string]string{"architect": "", "worker": "architect"}
	for text, wants := range map[string][]string{
		`{"project":"other"}`: {"belongs to the project other"},
		`{"hub":"second"}`:    {"belongs to the hub second", "not to team"},
		`{`:                   {".aimem.json", "cannot be parsed"},
		``:                    {".aimem.json", "cannot be parsed"},
	} {
		w.write(t, filepath.Join(d, ".aimem.json"), text)
		w.refusedWire(t, memberOptions{hub: "team"}, wants, "architect:arch:codex:"+d)
	}
	w.write(t, filepath.Join(d, ".aimem.json"), `{"hub":"second"}`)
	w.refusedWire(t, memberOptions{}, []string{"the members of one command are on one hub"}, arch, "worker:work:codex:"+d)
	w.refusedWire(t, memberOptions{hub: "third"}, []string{"the hub third is not configured on this machine"}, arch)
	for list, want := range map[string]string{
		"-": "no hub is configured on this machine: add it with `aimem hub add`",
		"":  "hub list cannot be used", "{": "hub list cannot be used",
		`{"hubs":{}}`: "no hub is configured",
		`{"hubs":{"a":{"url":"http://127.0.0.1:1"},"b":{"url":"http://127.0.0.1:1"}}}`: "several hubs and no default: name the hub with --hub",
		`{"hubs":{"a":{"url":"http://127.0.0.1:1"}},"default":"gone"}`:                 "names no listed hub",
	} {
		path := filepath.Join(w.root, "hub.json")
		if w.write(t, path, list); list == "-" {
			os.Remove(path)
		}
		w.refusedWire(t, memberOptions{}, []string{want}, arch)
	}
}

func TestWireMemberTheHubOfTheFolder(t *testing.T) {
	w := newMemberWorld(t)
	d := w.dir(t, "x")
	w.write(t, filepath.Join(d, ".aimem.json"), `{"hub":"second","project":"demo"}`)
	contains(t, w.mustWire(t, memberOptions{}, "architect:arch:codex:"+d), "project demo on the hub second")
	if w.hub != "second" {
		t.Fatalf("the process was read from %q", w.hub)
	}
	// Given on the command line, it is written into a folder without one.
	y := w.dir(t, "y")
	contains(t, w.mustWire(t, memberOptions{hub: "team"}, "architect:arch2:codex:"+y), "project demo on the hub team")
	if raw, _ := os.ReadFile(filepath.Join(y, ".aimem.json")); !strings.Contains(string(raw), `"hub": "team"`) {
		t.Fatalf("%s", raw)
	}
	// A role that only this process has, with no change of code.
	w.roles["reviewer"] = "architect"
	contains(t, w.mustWire(t, memberOptions{hub: "team"}, "reviewer:rev:codex:"+w.dir(t, "z")), "role reviewer, reports to local:arch2")
}

// Each interruption between two writes: what is there stays, the second run
// completes it, and a name has one folder and one key.
func TestWireMemberInterrupted(t *testing.T) {
	for at := 1; ; at++ {
		w := newMemberWorld(t)
		arch, work := w.both(t)
		n := 0
		beforeMemberStep = func(string) error {
			if n++; n == at {
				return errors.New("interrupted")
			}
			return nil
		}
		out, err := w.wire(memberOptions{}, arch, work)
		beforeMemberStep = func(string) error { return nil }
		if n < at {
			if at != 11 { // 4 steps for each member and one permission for each client
				t.Fatalf("%d steps", at-1)
			}
			return
		}
		if err == nil || !strings.Contains(err.Error(), "interrupted") {
			t.Fatalf("step %d: %v\n%s", at, err, out)
		}
		key, _ := os.ReadFile(msgstore.DefaultKeyFile(w.root, "arch"))
		w.mustWire(t, memberOptions{}, arch, work)
		if after, _ := os.ReadFile(msgstore.DefaultKeyFile(w.root, "arch")); len(key) > 0 && string(key) != string(after) {
			t.Fatalf("step %d: a second key", at)
		}
		w.mustWire(t, memberOptions{check: true}, arch, work)
		contains(t, w.ok("show", "arch"), "gen 1")
		if raw, _ := os.ReadFile(filepath.Join(w.home, ".claude", "settings.json")); strings.Count(string(raw), "mcp__aimem__send") != 1 {
			t.Fatalf("step %d: %s", at, raw)
		}
	}
}

// An agent's session is refused before the first write, also where every
// record is there already; it may check. A service without the routes, and
// a refusal after the key was made, leave nothing either.
func TestWireMemberTheCallerAndTheService(t *testing.T) {
	w := newMemberWorld(t)
	arch, work := w.both(t)
	w.ok("list")
	before := w.files(t)
	asAgent := func(f func()) { defer server.CallerForTests(false)(); f() }
	refused := func() {
		t.Helper()
		_, err := w.wire(memberOptions{}, arch, work)
		if err == nil || !strings.Contains(err.Error(), "operator's command") || !strings.Contains(err.Error(), "`aimem wire --member` in their own terminal") {
			t.Fatalf("%v", err)
		}
	}
	asAgent(func() {
		refused()
		sameRootSnapshot(t, "an agent's run", before, w.files(t))
		if out, err := w.wire(memberOptions{check: true}, arch, work); err == nil || !strings.Contains(out, "a run would register") {
			t.Fatalf("an agent's check: %v\n%s", err, out)
		}
	})
	w.mustWire(t, memberOptions{}, arch, work)
	if _, err := clientperm.Revoke(w.env(&bytes.Buffer{}).perms, "claude", time.Now()); err != nil {
		t.Fatal(err)
	}
	before = w.files(t)
	asAgent(func() {
		refused()
		sameRootSnapshot(t, "an agent's second run", before, w.files(t))
	})

	// The write itself is guarded too: the caller changes after the check.
	x := "worker:late:codex:" + w.dir(t, "late")
	restore := func() {}
	beforeMemberStep = func(step string) error {
		if step == "record" {
			restore = server.CallerForTests(false)
		}
		return nil
	}
	_, err := w.wire(memberOptions{}, x)
	restore()
	beforeMemberStep = func(string) error { return nil }
	if err == nil || !strings.Contains(err.Error(), "operator's command") || fileExists(msgstore.DefaultKeyFile(w.root, "late")) {
		t.Fatalf("%v", err)
	}

	// A lost answer: the key file stays, for the service may have taken it.
	env := w.env(&bytes.Buffer{})
	env.call = func(method, path string, body any) (int, []byte, error) {
		if method == http.MethodPut {
			return 0, nil, errors.New("the connection was lost")
		}
		return namesSocket(method, path, body)
	}
	if err := wireMember([]string{x}, memberOptions{project: "demo"}, env); err == nil || !fileExists(msgstore.DefaultKeyFile(w.root, "late")) {
		t.Fatalf("%v", err)
	}
	w.mustWire(t, memberOptions{}, x)

	// An older service answers 404 without a reason of its own.
	env.call = func(string, string, any) (int, []byte, error) {
		return http.StatusNotFound, []byte("404 page not found\n"), nil
	}
	for _, err := range []error{wireMember([]string{x}, memberOptions{project: "demo"}, env), wireMembers(false, env)} {
		if err == nil || !strings.Contains(err.Error(), "older than this command") {
			t.Fatalf("%v", err)
		}
	}
	env.call = func(string, string, any) (int, []byte, error) { return 0, nil, errSocketUnreachable }
	if err := wireMember([]string{x}, memberOptions{project: "demo"}, env); err == nil || !strings.Contains(err.Error(), "is `aimem serve` running?") {
		t.Fatalf("%v", err)
	}
}

func TestWireMemberCodexAccount(t *testing.T) {
	w := newMemberWorld(t)
	arch, work := w.both(t)
	config := filepath.Join(w.home, ".codex", "config.toml")
	raw, _ := os.ReadFile(config)
	for text, want := range map[string]string{"model = \"x\"\n": "[mcp_servers.aimem] is not registered", "[": "does not parse as TOML"} {
		w.write(t, config, text)
		w.refusedWire(t, memberOptions{}, []string{"the permission for Codex cannot be written", want, "docs/INSTALL-CLIENT.md"}, arch, work)
	}
	os.Remove(config)
	w.refusedWire(t, memberOptions{}, []string{"does not exist", "docs/INSTALL-CLIENT.md"}, arch, work)
	w.mustWire(t, memberOptions{}, arch) // no Codex in the command: not asked for
	w.write(t, config, string(raw))

	// Hooks that are missing are left for the person, and the rest is done.
	w.codexHooks(t, wiring.CodexAccountHooks[1:])
	contains(t, w.mustWire(t, memberOptions{}, arch, work), "run the client install of aimem (docs/INSTALL-CLIENT.md): ", "has no `aimem deliver` at SessionStart, so Codex gets no message", "binding    written")
	for text, want := range map[string]string{"{": "cannot be read", "": "cannot be read"} {
		w.write(t, filepath.Join(w.home, ".codex", "hooks.json"), text)
		contains(t, w.mustWire(t, memberOptions{}, arch, work), want)
	}

	// The person's own rule stays, and an earlier no becomes a yes.
	perms := w.env(&bytes.Buffer{}).perms
	if err := clientperm.Decline(perms, "codex", time.Now()); err != nil {
		t.Fatal(err)
	}
	w.mustWire(t, memberOptions{}, work)
	if s, _ := clientperm.State(perms, "codex"); s.Answer != "yes" {
		t.Fatalf("%+v", s)
	}
	settings := filepath.Join(w.home, ".claude", "settings.json")
	w.write(t, settings, `{"permissions":{"deny":["mcp__aimem__send","mcp__aimem__find"]}}`)
	os.Remove(perms.Record)
	contains(t, w.mustWire(t, memberOptions{}, arch), "your own rules apply")
	if raw, _ := os.ReadFile(settings); strings.Contains(string(raw), "allow") {
		t.Fatalf("%s", raw)
	}
	w.write(t, settings, "{")
	w.refusedWire(t, memberOptions{}, []string{"the permission for Claude Code cannot be written", "repair that file"}, arch)
}

// A broken file of a client in the folder does not stop the other steps;
// the run ends with an error, and the same run finishes it once repaired.
func TestWireMemberABrokenFileInTheFolder(t *testing.T) {
	w := newMemberWorld(t)
	arch, _ := w.both(t)
	p := filepath.Join(w.dir(t, "arch"), ".mcp.json")
	w.write(t, p, "{")
	out, err := w.wire(memberOptions{}, arch)
	if err == nil || !strings.Contains(err.Error(), "not everything is set up") {
		t.Fatalf("%v\n%s", err, out)
	}
	contains(t, out, "fail .mcp.json: unreadable", "binding    written", "permission, written")
	if raw, _ := os.ReadFile(p); string(raw) != "{" {
		t.Fatalf("%s", raw)
	}
	os.Remove(p)
	w.mustWire(t, memberOptions{}, arch)
}

func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// Worktrees: a linked worktree is wired without a project of its own, in
// the same command as its checkout and after it; a folder inside a wired
// checkout is refused.
func TestWireMemberWorktrees(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	w := newMemberWorld(t)
	main, tree := w.dir(t, "main"), filepath.Join(w.base, "tree")
	git(t, main, "init", "-q")
	git(t, main, "commit", "-q", "--allow-empty", "-m", "x")
	git(t, main, "worktree", "add", "-q", tree)
	arch, work := "architect:arch:codex:"+main, "worker:work:codex:"+tree
	w.refusedWire(t, memberOptions{}, []string{"one inside the other in the checkout " + main}, arch, "worker:work:codex:"+w.dir(t, "main/sub"))
	for range 2 {
		w.mustWire(t, memberOptions{}, work, arch)
		if fileExists(filepath.Join(tree, ".aimem.json")) || !fileExists(filepath.Join(tree, ".codex", "hooks.json")) {
			t.Fatal("the worktree's files")
		}
	}
	w.mustWire(t, memberOptions{hub: "team", check: true}, work)
	other := filepath.Join(w.base, "tree2")
	git(t, main, "worktree", "add", "-q", other)
	w.refusedWire(t, memberOptions{project: "else"}, []string{"belongs to the project demo, by " + filepath.Join(main, ".aimem.json")}, "architect:a2:codex:"+other)
	w.refusedWire(t, memberOptions{hub: "second"}, []string{"belongs to the hub team, by"}, "architect:a2:codex:"+other)
	w.refusedWire(t, memberOptions{}, []string{"inside the wired checkout"}, "worker:w2:codex:"+w.dir(t, "main/sub"))
}

// The main checkout, once wired, governs its linked worktrees: a member
// below a worktree's top is refused beside it, and stays right when the main
// checkout or the top comes in a later run.
func TestWireMemberBelowAWorktreesTop(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	start := func(t *testing.T) (w *memberWorld, main, tree, sub string) {
		w = newMemberWorld(t)
		w.roles = map[string]string{"one": "", "two": ""}
		main, tree = w.dir(t, "main"), filepath.Join(w.base, "tree")
		git(t, main, "init", "-q")
		git(t, main, "commit", "-q", "--allow-empty", "-m", "x")
		git(t, main, "worktree", "add", "-q", tree)
		return w, main, tree, w.dir(t, "tree/packages/p")
	}
	one, two := "one:a:codex:", "two:b:codex:"
	t.Run("in one command", func(t *testing.T) {
		w, main, tree, sub := start(t)
		want := []string{"a has the main checkout " + main, "the folder of b, " + sub + ", is inside a linked worktree of it", "give b the worktree's top, " + tree}
		w.refusedWire(t, memberOptions{}, want, one+main, two+sub)
		w.refusedWire(t, memberOptions{}, want, two+sub, one+main)
		for range 2 {
			w.mustWire(t, memberOptions{}, one+main, two+tree)
		}
	})
	t.Run("another repository's main checkout", func(t *testing.T) {
		w, _, _, sub := start(t)
		other := w.dir(t, "other")
		git(t, other, "init", "-q")
		for range 2 {
			w.mustWire(t, memberOptions{}, one+other, two+sub)
		}
	})
	t.Run("the main checkout first, in a run of its own", func(t *testing.T) {
		w, main, _, sub := start(t)
		w.mustWire(t, memberOptions{}, one+main)
		w.refusedWire(t, memberOptions{}, []string{"inside the linked worktree"}, two+sub)
		w.refusedWire(t, memberOptions{}, []string{"inside the wired checkout"}, two+w.dir(t, "main/p"))
	})
	t.Run("the worktree's top first, in a run of its own", func(t *testing.T) {
		w, _, tree, sub := start(t)
		w.mustWire(t, memberOptions{}, one+tree)
		w.refusedWire(t, memberOptions{}, []string{"inside the wired checkout"}, two+sub)
	})
	for name, in := range map[string]func(main, tree, sub string) (first, later string){
		"a worktree's folder, then the main checkout": func(main, _, sub string) (string, string) { return sub, main },
		"a worktree's folder, then its top":           func(_, tree, sub string) (string, string) { return sub, tree },
		"the main checkout's folder, then its top":    func(main, _, _ string) (string, string) { return filepath.Join(main, "p"), main },
	} {
		t.Run(name, func(t *testing.T) {
			w, main, tree, sub := start(t)
			first, later := in(main, tree, sub)
			if err := os.MkdirAll(first, 0o755); err != nil {
				t.Fatal(err)
			}
			w.mustWire(t, memberOptions{}, one+first)
			w.mustWire(t, memberOptions{}, two+later)
			contains(t, w.mustWire(t, memberOptions{}, one+first), "record     present", "wiring     present", "binding    present")
			if err := wireMembers(false, w.env(&bytes.Buffer{})); err != nil {
				t.Fatal(err)
			}
			// Both are right, and stay two commands.
			w.refusedWire(t, memberOptions{}, []string{" inside "}, one+first, two+later)
		})
	}
	// Interrupted between the record and the wiring, and another command
	// wires the main checkout: refused, until the folder has a file of its
	// own, written by hand.
	t.Run("interrupted, then the main checkout", func(t *testing.T) {
		w, main, _, sub := start(t)
		beforeMemberStep = func(step string) error {
			if step == "wiring" {
				return errors.New("stop")
			}
			return nil
		}
		_, err := w.wire(memberOptions{}, one+sub)
		beforeMemberStep = func(string) error { return nil }
		if err == nil {
			t.Fatal("not interrupted")
		}
		w.mustWire(t, memberOptions{}, two+main)
		w.refusedWire(t, memberOptions{}, []string{"inside the linked worktree"}, one+sub)
		w.write(t, filepath.Join(sub, ".aimem.json"), `{"project":"demo"}`)
		w.mustWire(t, memberOptions{}, one+sub)
		contains(t, w.mustWire(t, memberOptions{}, one+sub), "record     present", "wiring     present", "binding    present")
		if err := wireMembers(false, w.env(&bytes.Buffer{})); err != nil {
			t.Fatal(err)
		}
	})
}

// roleHub is a hub that has one selected process with the given roles, and
// keeps every credential it was sent.
type roleHub struct {
	*httptest.Server
	mu      sync.Mutex
	bearers map[string]int
	about   map[string]bool  // the projects it was asked for
	fail    string           // the request that is answered by answer, once: identity, process or set
	skip    int              // how many of them are answered as usual before
	answer  http.HandlerFunc // nil: every request is answered as usual
	size    int              // bytes added to the handbook
}

func newRoleHub(t *testing.T, roles map[string]string) *roleHub {
	t.Helper()
	h := &roleHub{bearers: map[string]int{}, about: map[string]bool{}}
	h.serve(t, func() *process.Bundle { return roleSet(roles, h.size) })
	return h
}

// roleSet is a process with the given roles, as they are at each request.
func roleSet(roles map[string]string, size int) *process.Bundle {
	set := &process.Bundle{Version: 1, Manifest: "proc/manifest.json", Files: map[string][]byte{
		"proc/handbook.md": []byte("# Handbook\n\n" + strings.Repeat("word word\n", size/10)),
		"proc/ready.json":  []byte(`{"state":"READY","items":[{"id":"ready.outcome","text":"Objective and acceptance criteria are concrete."}]}`),
	}}
	templates := map[string]string{}
	for role, to := range roles {
		p := "proc/role-" + role + ".json"
		templates["role-"+role] = p
		set.Files[p] = fmt.Appendf(nil, `{"version":1,"role":%q,"reports_to":%q,"text":["- the rule of %s","- its second line"]}`, role, to, role)
	}
	set.Files[set.Manifest], _ = json.Marshal(map[string]any{"version": 1, "handbook": "proc/handbook.md", "checklists": map[string]string{"READY": "proc/ready.json"}, "templates": templates, "skills": []string{"oh-code-review"}})
	return set
}

func (h *roleHub) serve(t *testing.T, selected func() *process.Bundle) {
	h.Server = hubtest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		h.bearers[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")]++
		project := r.URL.Query().Get("project")
		if rest, ok := strings.CutPrefix(r.URL.Path, "/v1/projects/"); ok {
			project, _, _ = strings.Cut(rest, "/")
		}
		h.about[project] = true
		fails := false
		if h.answer != nil && strings.HasSuffix(r.URL.Path, "/"+h.fail) {
			fails = h.skip == 0
			h.skip--
		}
		h.mu.Unlock()
		if fails {
			h.answer(w, r)
			return
		}
		set := selected()
		ref := process.Ref{Repo: "https://127.0.0.1:1/process.git", Commit: strings.Repeat("ab", 20), Manifest: set.Manifest, Digest: set.Digest()}
		switch {
		case r.URL.Path == "/v1/access/identity":
			json.NewEncoder(w).Encode(map[string]any{"scope": "project", "task_write": true, "tasks_enabled": true})
		case strings.HasSuffix(r.URL.Path, "/process/set"):
			json.NewEncoder(w).Encode(map[string]any{"project": "demo", "set": set,
				"selection": map[string]string{"name": ref.DisplayName(), "commit": ref.Commit, "manifest": ref.Manifest, "digest": ref.Digest}})
		case strings.HasSuffix(r.URL.Path, "/process"):
			json.NewEncoder(w).Encode(map[string]any{"project": "demo", "current": ref})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	h.Config.SetKeepAlivesEnabled(false) // or Go's client sends a dropped request again
	t.Cleanup(h.Close)
}

// sent is what the hub was sent since the last call.
func (h *roleHub) sent() map[string]int {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := h.bearers
	h.bearers = map[string]int{}
	return out
}

// The command with its own lookup of the process, not the tests' one,
// against two hubs that have a project of one name.
func TestWireMemberReadsTheProcessOfItsHub(t *testing.T) {
	start := func(t *testing.T) (w *memberWorld, team, second *roleHub) {
		w = newMemberWorld(t)
		w.real = true
		team = newRoleHub(t, map[string]string{"architect": "", "worker": "architect", "reviewer": ""})
		second = newRoleHub(t, map[string]string{"architect": "", "worker": "architect"})
		if err := adapter.SaveHubs(w.root, map[string]*adapter.HubConfig{
			"team":   {URL: team.URL, Pin: hubtest.Pin(team.Server), Token: "of-team"},
			"second": {URL: second.URL, Pin: hubtest.Pin(second.Server), Token: "of-second"},
		}, "team"); err != nil {
			t.Fatal(err)
		}
		return w, team, second
	}
	t.Run("nothing is written by a check, a refusal or an agent", func(t *testing.T) {
		w, team, second := start(t)
		arch, work := w.both(t)
		w.ok("list")
		before := w.files(t)
		if out, err := w.wire(memberOptions{check: true}, arch, work); err == nil || !strings.Contains(out, "a run would register the name") {
			t.Fatalf("%v\n%s", err, out)
		}
		sameRootSnapshot(t, "a check", before, w.files(t))
		w.refusedWire(t, memberOptions{hub: "second"}, []string{"has no role reviewer, for rev; it has architect, worker"}, "reviewer:rev:codex:"+w.dir(t, "rev"))
		before = w.files(t)
		restore := server.CallerForTests(false)
		_, err := w.wire(memberOptions{}, arch, work)
		restore()
		if err == nil || !strings.Contains(err.Error(), "operator's command") {
			t.Fatalf("%v", err)
		}
		sameRootSnapshot(t, "an agent's call", before, w.files(t))
		w.mustWire(t, memberOptions{}, arch, work)
		if fileExists(filepath.Join(w.root, "process")) {
			t.Fatal("a run keeps what its lookup read")
		}
		if got := team.sent(); len(got) != 1 || got["of-team"] == 0 {
			t.Fatalf("the hub team was sent %v", got)
		}
		if got := second.sent(); len(got) != 1 || got["of-second"] == 0 {
			t.Fatalf("the hub second was sent %v", got)
		}
		if !maps.Equal(team.about, map[string]bool{"demo": true}) || !maps.Equal(second.about, team.about) {
			t.Fatalf("asked about %v and %v", team.about, second.about)
		}
	})
	// The folder with a credential of its own is the first member, whose
	// folder the process is read in, or the second.
	for _, first := range []bool{true, false} {
		own := func(t *testing.T) (w *memberWorld, team, second *roleHub, d string, members []string, set func(string) string) {
			w, team, second = start(t)
			arch, work := w.both(t)
			d, members = w.dir(t, "arch"), []string{arch, work}
			if !first {
				d = w.dir(t, "work")
			}
			w.write(t, filepath.Join(d, ".aimem.json"), `{"project":"demo"}`)
			set = func(c string) string {
				t.Helper()
				token := "aimem_user_" + strings.Repeat(c, 64)
				if err := taskcred.Set(context.Background(), d, w.root, token); err != nil {
					t.Fatal(err)
				}
				team.sent()
				second.sent()
				return token
			}
			return
		}
		usable := func(t *testing.T, w *memberWorld, d, token string) {
			t.Helper()
			if s, err := taskcred.Resolve(d, w.root); err != nil || s.Token != token {
				t.Fatalf("the folder's credential is not usable: %v", err)
			}
		}
		t.Run(fmt.Sprintf("a folder's own credential, first %v", first), func(t *testing.T) {
			w, team, second, d, members, set := own(t)
			token := set("a")
			w.refusedWire(t, memberOptions{hub: "second"}, []string{d + " requires a task credential of its own, for the project demo on the hub team", "would not work for the project demo on the hub second", "`aimem wire -p demo --hub second` and then `aimem task-token set` there"}, members...)
			if a, b := team.sent(), second.sent(); len(a)+len(b) != 0 {
				t.Fatalf("sent: %v and %v", a, b)
			}
			sender := "of-team"
			if first {
				sender = token
			}
			for _, o := range []memberOptions{{}, {hub: "team"}} { // its own hub
				w.mustWire(t, o, members...)
				if a, b := team.sent(), second.sent(); len(a) != 1 || a[sender] == 0 || len(b) != 0 {
					t.Fatalf("sent: %v and %v", a, b)
				}
				usable(t, w, d, token)
			}
		})
		t.Run(fmt.Sprintf("the way out of that refusal, first %v", first), func(t *testing.T) {
			w, team, second, d, members, set := own(t)
			set("a")
			if _, err := wiring.Wire(d, wiring.ProjectOptions{Hub: "second", Home: w.home, StateRoot: w.root}); err != nil {
				t.Fatal(err)
			}
			token := set("b")
			sender := "of-second"
			if first {
				sender = token
			}
			w.mustWire(t, memberOptions{hub: "second"}, members...)
			if a, b := team.sent(), second.sent(); len(a) != 0 || len(b) != 1 || b[sender] == 0 {
				t.Fatalf("sent: %v and %v", a, b)
			}
			usable(t, w, d, token)
		})
	}
	// A folder that names no project has a derived one, and its credential is
	// for that: another project, another hub or both are refused.
	for _, first := range []bool{true, false} {
		for _, installed := range []bool{true, false} {
			for _, hub := range []string{"", "team", "second"} {
				t.Run(fmt.Sprintf("a credential for a derived project, first %v, installed %v, hub %q", first, installed, hub), func(t *testing.T) {
					w, team, second := start(t)
					arch, work := w.both(t)
					d := w.dir(t, "arch")
					if !first {
						d = w.dir(t, "work")
					}
					token := "aimem_user_" + strings.Repeat("a", 64)
					if installed {
						if err := taskcred.Set(context.Background(), d, w.root, token); err != nil {
							t.Fatal(err)
						}
					} else {
						w.write(t, filepath.Join(d, ".aimem.json"), `{"task_credential":"local"}`)
					}
					team.sent()
					derived, err := ident.ProjectID(d)
					if err != nil {
						t.Fatal(err)
					}
					to := cmp.Or(hub, "team")
					w.refusedWire(t, memberOptions{hub: hub}, []string{"for the project " + derived + " on the hub team", "would not work for the project demo on the hub " + to, "`aimem wire -p demo --hub " + to + "`"}, arch, work)
					if a, b := team.sent(), second.sent(); len(a)+len(b) != 0 {
						t.Fatalf("sent: %v and %v", a, b)
					}
					if s, err := taskcred.Resolve(d, w.root); installed && (err != nil || s.Token != token) {
						t.Fatalf("the credential is not usable: %v", err)
					}
					// The way out.
					if _, err := wiring.Wire(d, wiring.ProjectOptions{Project: "demo", Hub: to, Home: w.home, StateRoot: w.root}); err != nil {
						t.Fatal(err)
					}
					if err := taskcred.Set(context.Background(), d, w.root, token); err != nil {
						t.Fatal(err)
					}
					w.mustWire(t, memberOptions{hub: to}, arch, work)
					if s, err := taskcred.Resolve(d, w.root); err != nil || s.Token != token {
						t.Fatalf("the credential is not usable: %v", err)
					}
				})
			}
		}
	}
	t.Run("a worktree of a checkout with a credential for a derived project", func(t *testing.T) {
		if _, err := exec.LookPath("git"); err != nil {
			t.Skip("no git")
		}
		w, team, second := start(t)
		main, tree := w.dir(t, "own"), filepath.Join(w.base, "tree")
		w.write(t, filepath.Join(main, ".aimem.json"), `{"task_credential":"local"}`)
		git(t, main, "init", "-q")
		git(t, main, "commit", "-q", "--allow-empty", "-m", "x")
		git(t, main, "worktree", "add", "-q", tree)
		plain := w.dir(t, "plain")
		for _, dirs := range [][2]string{{tree, plain}, {plain, tree}} {
			for _, hub := range []string{"", "team", "second"} {
				w.refusedWire(t, memberOptions{hub: hub}, []string{tree + " belongs to the project "}, "architect:arch:codex:"+dirs[0], "worker:work:codex:"+dirs[1])
			}
		}
		if a, b := team.sent(), second.sent(); len(a)+len(b) != 0 {
			t.Fatalf("sent: %v and %v", a, b)
		}
	})
	t.Run("a credential for a default hub that is none now", func(t *testing.T) {
		w, _, second := start(t)
		arch, work := w.both(t)
		w.write(t, filepath.Join(w.dir(t, "work"), ".aimem.json"), `{"project":"demo","task_credential":"local"}`)
		hubs, _, err := adapter.LoadHubsStrict(w.root)
		if err != nil {
			t.Fatal(err)
		}
		if err := adapter.SaveHubs(w.root, hubs, ""); err != nil {
			t.Fatal(err)
		}
		w.refusedWire(t, memberOptions{hub: "second"}, []string{"on a default hub, which this machine does not have now", "`aimem wire -p demo --hub second`"}, arch, work)
		if got := second.sent(); len(got) != 0 {
			t.Fatalf("sent %v", got)
		}
	})
	// A folder that requires a credential of its own and has none: the marker
	// alone, or a worktree of a checkout that has the marker. The first
	// member's folder reads the process, so there it is refused; no folder is
	// moved to another hub, and no other credential is used for it.
	for _, worktree := range []bool{false, true} {
		for _, first := range []bool{true, false} {
			for _, hub := range []string{"", "team", "second"} {
				t.Run(fmt.Sprintf("a required credential that is missing, worktree %v, first %v, hub %q", worktree, first, hub), func(t *testing.T) {
					w, team, second := start(t)
					marked := w.dir(t, "own")
					w.write(t, filepath.Join(marked, ".aimem.json"), `{"project":"demo","task_credential":"local"}`)
					d, missing, moved := marked, "local task credential required", "requires a task credential of its own"
					if worktree {
						if _, err := exec.LookPath("git"); err != nil {
							t.Skip("no git")
						}
						git(t, marked, "init", "-q")
						git(t, marked, "commit", "-q", "--allow-empty", "-m", "x")
						d = filepath.Join(w.base, "tree")
						git(t, marked, "worktree", "add", "-q", d)
						missing, moved = "each worktree is configured separately", "belongs to the hub team"
					}
					arch, work := d, w.dir(t, "plain")
					if !first {
						arch, work = work, arch
					}
					members := []string{"architect:arch:codex:" + arch, "worker:work:codex:" + work}
					switch {
					case hub == "second":
						w.refusedWire(t, memberOptions{hub: hub}, []string{moved}, members...)
					case first:
						w.refusedWire(t, memberOptions{hub: hub}, []string{missing}, members...)
					default:
						w.mustWire(t, memberOptions{hub: hub}, members...)
						if got := team.sent(); len(got) != 1 || got["of-team"] == 0 {
							t.Fatalf("the hub team was sent %v", got)
						}
					}
					if a, b := team.sent(), second.sent(); len(a)+len(b) != 0 {
						t.Fatalf("sent: %v and %v", a, b)
					}
				})
			}
		}
	}
}

// No copy stands in for the hub: each request of the lookup crossed with
// each answer that is not the accepted one, for a role that the copy of this
// machine has and the hub has dropped since.
func TestWireMemberTakesTheRolesOnlyFromTheHub(t *testing.T) {
	status := func(code int) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(code) }
	}
	answers := map[string]http.HandlerFunc{
		"refused": status(403), "hidden": status(404), "a server error": status(500), "a gateway's": status(503), "not modified": status(304),
		"unreadable": func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("<html>")) },
		"none": func(w http.ResponseWriter, _ *http.Request) {
			if c, _, err := http.NewResponseController(w).Hijack(); err == nil {
				c.Close()
			}
		},
	}
	for _, own := range []bool{false, true} {
		for _, copied := range []bool{false, true} {
			w := newMemberWorld(t)
			w.real = true
			roles := map[string]string{"architect": "", "reviewer": ""}
			team := newRoleHub(t, roles)
			if err := adapter.SaveHubs(w.root, map[string]*adapter.HubConfig{"team": {URL: team.URL, Pin: hubtest.Pin(team.Server), Token: "of-team"}}, "team"); err != nil {
				t.Fatal(err)
			}
			d := w.dir(t, "rev")
			w.write(t, filepath.Join(d, ".aimem.json"), `{"project":"demo"}`)
			if own {
				if err := taskcred.Set(context.Background(), d, w.root, "aimem_user_"+strings.Repeat("a", 64)); err != nil {
					t.Fatal(err)
				}
			}
			if copied {
				if r := processctx.Load(d, w.root, ""); r.State != processctx.Ready {
					t.Fatalf("%+v", r)
				}
			}
			rev, arch := "reviewer:rev:codex:"+d, "architect:arch:codex:"+d
			type request struct {
				name string
				skip int
			}
			requests := []request{{"identity", 0}, {"process", 0}, {"set", 0}}
			if own { // the credential's check is the first request for the identity
				requests = append(requests, request{"identity", 1})
			}
			for _, q := range requests {
				for name, answer := range answers {
					t.Run(fmt.Sprintf("own credential %v, copy %v, %s after %d: %s", own, copied, q.name, q.skip, name), func(t *testing.T) {
						team.fail, team.answer = q.name, answer
						for _, check := range []bool{false, true} {
							team.skip = q.skip
							before := w.files(t)
							out, err := w.wire(memberOptions{check: check}, rev)
							if err == nil || !strings.Contains(err.Error(), "cannot be read from the hub team, so its roles are not known") || !strings.HasSuffix(err.Error(), "; run the command again when the hub gives it") {
								t.Fatalf("check %v: %v\n%s", check, err, out)
							}
							sameRootSnapshot(t, "after the refusal", before, w.files(t))
						}
					})
				}
			}
			team.answer = nil
			delete(roles, "reviewer") // on the hub; the copy still has it
			w.refusedWire(t, memberOptions{}, []string{"has no role reviewer, for rev; it has architect"}, rev)
			team.size = processctx.MaxDeliveryBytes + 10
			w.refusedWire(t, memberOptions{}, []string{"has no role reviewer, for rev; it has architect"}, rev)
			contains(t, w.mustWire(t, memberOptions{}, arch), "role architect, answers to the person")
			team.Close()
			w.refusedWire(t, memberOptions{}, []string{"cannot be read from the hub team", "run the command again when the hub gives it"}, arch)
			if err := wireMembers(false, w.env(&bytes.Buffer{})); err != nil { // it asks no hub
				t.Fatal(err)
			}
		}
	}
}

// A disabled lead through the commands a person types: the worker's next
// run before and after a new holder is there, and `names enable` of the old.
func TestWireMemberADisabledLead(t *testing.T) {
	w := newMemberWorld(t)
	arch, _ := w.both(t)
	folder := w.dir(t, "the work")
	work := "worker:work:codex:" + folder
	w.mustWire(t, memberOptions{}, arch, work)
	w.ok("disable", "arch")
	before := w.files(t)
	contains(t, w.mustWire(t, memberOptions{}, work), "record     present: ", "reports to local:arch, which is disabled")
	sameRootSnapshot(t, "a run without another holder", before, w.files(t))
	w.refusedWire(t, memberOptions{}, []string{"`aimem names enable arch`", "is disabled"}, "worker:late:codex:"+w.dir(t, "late"))
	w.ok("enable", "arch")
	w.ok("disable", "arch")

	next := "architect:arch2:claude-code:" + w.dir(t, "arch2")
	out, err := w.wire(memberOptions{check: true}, work, next)
	if err == nil {
		t.Fatal("nothing is missing")
	}
	contains(t, out, "missing: a run would record the new lead: ", "reports to local:arch2, since local:arch is disabled")
	left := "  - local:work still has the disabled local:arch as its lead, and local:arch2 has that role now. Run `aimem wire --project demo --hub team --member " + inQuotes(work) + "`\n"
	if out, err := w.wire(memberOptions{check: true}, next); err == nil || strings.Contains(out, "still has the disabled") {
		t.Fatalf("local:arch2 is not set up yet: %v\n%s", err, out)
	}
	contains(t, w.mustWire(t, memberOptions{}, next), "role architect, answers to the person", left)
	contains(t, w.mustWire(t, memberOptions{check: true}, next), left)
	w.checkout = folder
	w.ok("claim", "--session", "s1")
	contains(t, w.mustWire(t, memberOptions{}, work), "the lead is new: ", "reports to local:arch2, since local:arch is disabled",
		"  - restart the session that holds local:work, or type /clear in it: a session is told its role and its lead only at its start\n")
	contains(t, w.mustWire(t, memberOptions{}, work), "record     present: ", "reports to local:arch2\n", "Nothing is left for you.")
	if out := w.mustWire(t, memberOptions{}, next); strings.Contains(out, "still has the disabled") {
		t.Fatal(out)
	}
	if out, err := w.run("enable", "arch"); err == nil || !strings.Contains(err.Error(), "local:arch2 is the architect of project demo") {
		t.Fatalf("enable: %v\n%s", err, out)
	}
	w.refusedWire(t, memberOptions{}, []string{"local:arch is disabled"}, arch)
	w.ok("disable", "arch2")
	w.ok("enable", "arch")
	contains(t, w.mustWire(t, memberOptions{}, work), "reports to local:arch, since local:arch2 is disabled")
}

// Who waits for a new lead: an active member of this project whose recorded
// lead is disabled and whose lead's role the command has just given.
func TestWireMemberNamesWhoWaitsForALead(t *testing.T) {
	w := newMemberWorld(t)
	w.roles["reviewer"] = ""
	arch, work := w.both(t)
	w.mustWire(t, memberOptions{}, arch, work, "worker:gone:codex:"+w.dir(t, "gone"))
	other := memberOptions{project: "other"}
	w.mustWire(t, other, "architect:oarch:claude-code:"+w.dir(t, "oarch"), "worker:owork:codex:"+w.dir(t, "owork"))
	w.ok("disable", "arch")
	w.ok("disable", "gone")
	w.ok("disable", "oarch")
	const waits = " still has the disabled "
	if out := w.mustWire(t, memberOptions{}, "reviewer:rev:claude-code:"+w.dir(t, "rev")); strings.Contains(out, waits) {
		t.Fatalf("a holder of another role:\n%s", out)
	}
	out := w.mustWire(t, memberOptions{}, "architect:arch2:claude-code:"+w.dir(t, "arch2"))
	contains(t, out, "  - local:work"+waits+"local:arch as its lead, and local:arch2 has that role now. Run `aimem wire ")
	if strings.Count(out, waits) != 1 {
		t.Fatalf("a disabled member, or one of another project:\n%s", out)
	}

	// The process changes, so the role may have a second holder while the
	// recorded lead is still active.
	w = newMemberWorld(t)
	arch, work = w.both(t)
	w.mustWire(t, memberOptions{}, arch, work)
	w.roles["chief"], w.roles["worker"] = "", "chief"
	if out := w.mustWire(t, memberOptions{}, "architect:arch2:claude-code:"+w.dir(t, "arch2")); strings.Contains(out, waits) {
		t.Fatalf("an active lead called disabled:\n%s", out)
	}
}

// A worker is named only when the new holder is on its hub and its role
// reports to that role by the process now.
func TestWireMemberNamesOnlyWhomTheStoreTakes(t *testing.T) {
	const waits = " still has the disabled "
	for name, c := range map[string]struct {
		change  func(w *memberWorld)
		on      string // the hub of the worker and its lead, the default when ""
		hub     string // the hub the command gives
		role    string // the role the command gives, architect when ""
		named   bool
		refused string // what the worker's own run says then
	}{
		"the same hub and process":             {named: true},
		"another hub":                          {hub: "second"},
		"both on another hub than the default": {on: "second", hub: "second", named: true},
		"its role reports to another role": {change: func(w *memberWorld) {
			w.roles["chief"], w.roles["worker"], w.roles["reviewer"] = "", "chief", "architect"
		}, refused: "a recorded lead is changed only when it is disabled"},
		"the command gives the role it reports to now": {change: func(w *memberWorld) {
			w.roles["chief"], w.roles["worker"] = "", "chief"
		}, role: "chief", refused: "a recorded lead is changed only when it is disabled"},
		"its role answers to the person": {change: func(w *memberWorld) {
			w.roles["worker"], w.roles["reviewer"] = "", "architect"
		}, refused: "a recorded lead is changed only when it is disabled"},
		"the process has its role no more": {change: func(w *memberWorld) {
			delete(w.roles, "worker")
			w.roles["reviewer"] = "architect"
		}, refused: "has no role worker, for work"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newMemberWorld(t)
			arch, work := w.both(t)
			w.mustWire(t, memberOptions{hub: c.on}, arch, work)
			w.ok("disable", "arch")
			if c.change != nil {
				c.change(w)
			}
			if c.role == "" {
				c.role = "architect"
			}
			out := w.mustWire(t, memberOptions{hub: c.hub}, c.role+":arch2:claude-code:"+w.dir(t, "arch2"))
			if strings.Contains(out, waits) != c.named {
				t.Fatalf("named, want %v:\n%s", c.named, out)
			}
			switch {
			case c.named:
				on := c.on
				if on == "" {
					on = "team"
				}
				o, values := printed(t, out)
				if len(values) != 1 || values[0] != work || o[0] != (memberOptions{project: "demo", hub: on}) {
					t.Fatalf("printed: %+v %q", o, values)
				}
				contains(t, w.mustWire(t, o[0], values[0]), "the lead is new: project demo on the hub "+on+", role worker, reports to local:arch2, since local:arch is disabled")
			case c.refused != "":
				w.refusedWire(t, memberOptions{}, []string{c.refused}, work)
			default: // on its own hub the role has no holder yet
				contains(t, w.mustWire(t, memberOptions{}, work), "reports to local:arch, which is disabled")
				contains(t, w.mustWire(t, memberOptions{}, "architect:arch3:claude-code:"+w.dir(t, "arch3")), "local:work"+waits+"local:arch as its lead")
			}
		})
	}
}

// printed are the arguments of the commands that out gives for the workers
// that wait for a lead, as a shell passes them on.
func printed(t *testing.T, out string) (o []memberOptions, values []string) {
	t.Helper()
	for _, c := range regexp.MustCompile("(?m)^  - local:\\S+ still has the disabled .* Run `aimem wire --project (\\S+) --hub (\\S+) --member (.+)`$").FindAllStringSubmatch(out, -1) {
		o, values = append(o, memberOptions{project: c[1], hub: c[2]}), append(values, strings.Trim(c[3], `"'`))
	}
	return o, values
}

// What a printed command says when it is run later. It names the recorded
// hub, so another default changes nothing; a rule that it then meets gives
// its own reason.
func TestWireMemberThePrintedCommandLater(t *testing.T) {
	replaced := func(t *testing.T, before func(w *memberWorld)) (*memberWorld, []memberOptions, []string) {
		w := newMemberWorld(t)
		arch, work := w.both(t)
		w.mustWire(t, memberOptions{}, arch, work)
		if before != nil {
			before(w)
		}
		w.ok("disable", "arch")
		o, values := printed(t, w.mustWire(t, memberOptions{hub: "team"}, "architect:arch2:claude-code:"+w.dir(t, "arch2")))
		return w, o, values
	}
	other := func(w *memberWorld) {
		p := filepath.Join(w.root, "hub.json")
		raw, _ := os.ReadFile(p)
		w.write(t, p, strings.Replace(string(raw), `"default":"team"`, `"default":"second"`, 1))
	}
	for name, change := range map[string][2]func(w *memberWorld){
		"the default hub changed before the lead was replaced": {other, nil},
		"the default hub changed after it":                     {nil, other},
	} {
		t.Run(name, func(t *testing.T) {
			w, o, values := replaced(t, change[0])
			if change[1] != nil {
				change[1](w)
			}
			if len(values) != 1 {
				t.Fatalf("printed: %q", values)
			}
			w.refusedWire(t, memberOptions{}, []string{"on the hub team, not on second"}, values[0])
			contains(t, w.mustWire(t, o[0], values[0]), "the lead is new: project demo on the hub team, role worker, reports to local:arch2, since local:arch is disabled")
			if raw, _ := os.ReadFile(filepath.Join(w.dir(t, "work"), ".aimem.json")); !strings.Contains(string(raw), `"hub": "team"`) {
				t.Fatalf("the folder's file: %s", raw)
			}
		})
	}
	t.Run("the role has one holder now and two hold it", func(t *testing.T) {
		w, o, values := replaced(t, func(w *memberWorld) {
			w.mustWire(t, memberOptions{}, "worker:two:codex:"+w.dir(t, "two"))
			w.roles["helper"] = "worker"
		})
		if len(values) != 2 {
			t.Fatalf("printed: %q", values)
		}
		for i, v := range values {
			w.refusedWire(t, o[i], []string{"is already the worker of project demo", "a role that others report to has one holder", "nothing was written"}, v)
		}
	})
	t.Run("the new holder is disabled again", func(t *testing.T) {
		w, o, values := replaced(t, nil)
		if len(values) != 1 {
			t.Fatalf("printed: %q", values)
		}
		w.ok("disable", "arch2")
		contains(t, w.mustWire(t, o[0], values[0]), "present: project demo on the hub team, role worker, reports to local:arch, which is disabled")
	})
}

// The records alone decide, whatever the store let through: a lead that is
// active is not called disabled.
func TestWithoutLeadReadsTheLeadsState(t *testing.T) {
	for state, want := range map[string]int{"disabled": 1, "active": 0} {
		recs, _ := json.Marshal(map[string]any{"members": []msgstore.Member{
			{Name: "arch", Address: "local:arch", Project: "demo", Hub: "team", Role: "architect", State: state},
			{Name: "work", Address: "local:work", Project: "demo", Hub: "team", Role: "worker", Lead: "arch", State: "active"},
		}})
		env := memberEnv{namesEnv: namesEnv{call: func(string, string, any) (int, []byte, error) { return 200, recs, nil }}}
		got := withoutLead([]*member{{role: "architect", name: "arch2", hub: "team", reporters: []string{"worker"}}}, memberOptions{project: "demo"}, env)
		if len(got) != want {
			t.Fatalf("%s: %q", state, got)
		}
	}
}

// Only the last read of the records fails, after everything is set up: the
// command says that it cannot tell who waits, and never that nothing is left.
func TestWireMemberSaysWhenItCannotTellWhoWaits(t *testing.T) {
	w := newMemberWorld(t)
	arch, work := w.both(t)
	w.mustWire(t, memberOptions{}, arch, work)
	w.ok("disable", "arch")
	next := "architect:arch2:claude-code:" + w.dir(t, "arch2")
	w.mustWire(t, memberOptions{}, next)
	w.checkout = w.dir(t, "arch2")
	w.ok("claim", "--session", "s1")

	reads := 0
	run := func(check bool, fail int, answer func() (int, []byte, error)) string {
		t.Helper()
		var out bytes.Buffer
		env := w.env(&out)
		call := env.call
		reads = 0
		env.call = func(method, path string, body any) (int, []byte, error) {
			if method == http.MethodGet && path == "/v1/members" {
				if reads++; reads == fail {
					return answer()
				}
			}
			return call(method, path, body)
		}
		if err := wireMember([]string{next}, memberOptions{project: "demo", check: check}, env); err != nil {
			t.Fatalf("%v\n%s", err, out.String())
		}
		return out.String()
	}
	for _, check := range []bool{false, true} {
		contains(t, run(check, 0, nil), "Left for you:\n  - local:work still has the disabled local:arch as its lead, and local:arch2 has that role now. Run `aimem wire ")
		last := reads
		for why, answer := range map[string]func() (int, []byte, error){
			"the disk is full":                          func() (int, []byte, error) { return 500, []byte(`{"error":"the disk is full"}`), nil },
			"the local aimem service answered HTTP 502": func() (int, []byte, error) { return 502, nil, nil },
			"is `aimem serve` running?":                 func() (int, []byte, error) { return 0, nil, errSocketUnreachable },
			"unexpected end of JSON input":              func() (int, []byte, error) { return 200, nil, nil },
		} {
			out := run(check, last, answer)
			if reads != last {
				t.Fatalf("%d reads, not %d: another one failed", reads, last)
			}
			contains(t, out, "Left for you:\n  - run the same command again: it could not be read whether workers still wait for a lead: ", why+"\n")
			if strings.Contains(out, "Nothing is left for you") {
				t.Fatal(out)
			}
		}
	}
}

// A disabled member's folder given to another one, by the commands a person
// types.
func TestWireMemberTheFolderOfADisabledOne(t *testing.T) {
	w := newMemberWorld(t)
	arch, work := w.both(t)
	w.mustWire(t, memberOptions{}, arch, work)
	w.ok("disable", "work")
	w.ok("unbind", "--dir", w.dir(t, "work"))
	next := "worker:next:codex:" + w.dir(t, "work")
	w.mustWire(t, memberOptions{}, next)
	if out, err := w.run("enable", "work"); err == nil || !strings.Contains(err.Error(), "is the folder of the member local:next") || !strings.Contains(err.Error(), "`aimem names disable next` ends that first, or take another name") {
		t.Fatalf("enable: %v\n%s", err, out)
	}
	before := w.files(t)
	w.mustWire(t, memberOptions{}, next)
	sameRootSnapshot(t, "the new member's second run", before, w.files(t))
	w.ok("disable", "next")
	w.ok("enable", "work")
	w.refusedWire(t, memberOptions{}, []string{"local:next is disabled"}, next)
}

// A path that is not one line is refused, and no refusal repeats it raw.
func TestWireMemberAPathThatIsNoLine(t *testing.T) {
	w := newMemberWorld(t)
	bad := map[string]string{"a line separator": "x\u2028y", "a control character of Windows too": "x\u0085y",
		"more than 1024 bytes": strings.Repeat(strings.Repeat("d", 200)+"/", 6)}
	if runtime.GOOS != "windows" {
		bad["ESC"], bad["a line break"], bad["no UTF-8"] = "x\x1b[31mRED\x1b[0m", "x\ny", "x\xffy"
	}
	if runtime.GOOS == "darwin" {
		// The system makes no such folder: names are UTF-8 there, and a path
		// ends at 1024 bytes.
		delete(bad, "no UTF-8")
		delete(bad, "more than 1024 bytes")
	}
	refused := func(t *testing.T, want string, values ...string) {
		t.Helper()
		w.refusedWire(t, memberOptions{}, []string{want}, values...)
		_, err := w.wire(memberOptions{}, values...)
		if msg := strings.TrimSuffix(err.Error(), "\nnothing was written"); len(msg) > 2000 || strings.ContainsFunc(msg, func(r rune) bool { return msgstore.IsLineBreak(r) || r == '\ufffd' }) {
			t.Fatalf("the refusal repeats it raw: %q", msg)
		}
	}
	const want = "is not one line of text of at most 1024 bytes"
	for name, part := range bad {
		t.Run(name, func(t *testing.T) {
			d := w.dir(t, part)
			refused(t, want, "architect:arch:claude-code:"+d)
			refused(t, want, "architect:arch:claude-code:"+d, "worker:work:codex:"+d)
			// The same path behind a plain spelling of it.
			link := filepath.Join(t.TempDir(), "link")
			if os.Symlink(d, link) == nil {
				refused(t, want, "architect:arch:claude-code:"+link)
			}
		})
	}
	// A path that the system refuses to look at, which its error repeats.
	refused(t, "cannot be looked at", "architect:arch:claude-code:"+filepath.Join(w.base, "\x1b[31m"+strings.Repeat("a", 300)))

	// A linked worktree whose main checkout has such a path.
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	main, tree := w.dir(t, "main\u2028checkout"), filepath.Join(w.base, "tree")
	git(t, main, "init", "-q")
	git(t, main, "commit", "-q", "--allow-empty", "-m", "x")
	git(t, main, "worktree", "add", "-q", tree)
	w.write(t, filepath.Join(main, ".aimem.json"), `{"project":"other"}`)
	refused(t, want, "architect:arch:claude-code:"+tree)
}

// One folder in two spellings is one folder.
func TestWireMemberOneFolderTwoSpellings(t *testing.T) {
	w := newMemberWorld(t)
	arch, _ := w.both(t)
	link := filepath.Join(t.TempDir(), "link")
	if runtime.GOOS == "windows" {
		if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, w.dir(t, "arch")).CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
		w.refusedWire(t, memberOptions{}, []string{"have one folder"}, arch, "worker:work:codex:"+strings.ToUpper(w.dir(t, "arch")))
	} else if err := os.Symlink(w.dir(t, "arch"), link); err != nil {
		t.Fatal(err)
	}
	w.refusedWire(t, memberOptions{}, []string{"have one folder"}, arch, "worker:work:codex:"+link)
	w.mustWire(t, memberOptions{}, arch)
	before := w.files(t)
	contains(t, w.mustWire(t, memberOptions{}, "architect:arch:claude-code:"+link), "record     present", "binding    present")
	sameRootSnapshot(t, "the other spelling", before, w.files(t))
	w.refusedWire(t, memberOptions{}, []string{"is bound to local:arch, not to local:work"}, "worker:work:codex:"+link)
	w.ok("unbind", "--dir", w.dir(t, "arch"))
	w.refusedWire(t, memberOptions{}, []string{"is the folder of the member local:arch"}, "worker:work:codex:"+link)
}

func TestWireMembersOverTheRecords(t *testing.T) {
	w := newMemberWorld(t)
	members := func(check bool) (string, error) {
		var out bytes.Buffer
		err := wireMembers(check, w.env(&out))
		return out.String(), err
	}
	if out, err := members(false); err != nil || !strings.Contains(out, "no members are recorded") {
		t.Fatalf("%v %s", err, out)
	}
	arch, work := w.both(t)
	w.mustWire(t, memberOptions{}, arch, work, "worker:work2:codex:"+w.dir(t, "work2"))
	// A disabled member's folder can have a second record: it is wired once.
	w.ok("disable", "work2")
	w.ok("unbind", "--dir", w.dir(t, "work2"))
	w.mustWire(t, memberOptions{}, "worker:work3:codex:"+w.dir(t, "work2"))
	// Never the operator's guard: it writes what `aimem wire` writes.
	t.Cleanup(server.CallerForTests(false))
	before := w.files(t)
	for _, check := range []bool{true, false} {
		out, err := members(check)
		if err != nil || strings.Count(out, "wiring     present") != 3 {
			t.Fatalf("check %v: %v\n%s", check, err, out)
		}
		contains(t, out, "local:work2 (worker of project demo, disabled), local:work3 (worker of project demo, active)")
		sameRootSnapshot(t, "--members", before, w.files(t))
	}
	// An aimem hook taken out, one of the person's own hooks and a command
	// file of the person's.
	settings := filepath.Join(w.dir(t, "arch"), ".claude", "settings.json")
	w.write(t, settings, `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"mine"}]}]}}`)
	own := filepath.Join(w.dir(t, "arch"), ".claude", "commands", "aimem-analyze.md")
	w.write(t, own, "my command\n")
	if out, err := members(true); err == nil || !strings.Contains(err.Error(), "1 of 3 folders are not fully wired") || !strings.Contains(out, "missing: .claude/settings.json") {
		t.Fatalf("%v\n%s", err, out)
	}
	out, err := members(false)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	contains(t, out, "written: .claude/settings.json", "not managed by aimem; left as is", "keeps its old hooks until it is restarted")
	if raw, _ := os.ReadFile(settings); !strings.Contains(string(raw), `"mine"`) || !strings.Contains(string(raw), "aimem session-start") {
		t.Fatalf("%s", raw)
	}
	if raw, _ := os.ReadFile(own); string(raw) != "my command\n" {
		t.Fatalf("%s", raw)
	}
	// Broken JSON, and a folder that is gone: the others go on.
	w.write(t, settings, "{")
	os.RemoveAll(w.dir(t, "work"))
	out, err = members(false)
	if err == nil || !strings.Contains(err.Error(), "2 of 3 folders are not wired") || strings.Count(out, "wiring     present") != 1 {
		t.Fatalf("%v\n%s", err, out)
	}
	contains(t, out, "the folder is gone; the record stays", "fail .claude/settings.json: unreadable", "fix: repair the file by hand")
	if raw, _ := os.ReadFile(settings); string(raw) != "{" {
		t.Fatalf("%s", raw)
	}
	contains(t, w.ok("list"), "local:work ")
	// The gone folder of a disabled member is no failure.
	os.WriteFile(settings, []byte("{}"), 0o600)
	w.ok("disable", "work")
	if out, err = members(false); err != nil || !strings.Contains(out, "the folder is gone") {
		t.Fatalf("%v\n%s", err, out)
	}
}

// `aimem names bind` goes through and says what it contradicts.
func TestNamesBindSaysWhatItContradicts(t *testing.T) {
	w := newMemberWorld(t)
	arch, work := w.both(t)
	w.mustWire(t, memberOptions{}, arch, work)
	free := w.dir(t, "free")
	w.ok("register", "x", "--client", "codex", "--role", "r")
	if out := w.ok("bind", "x", "--dir", free); strings.Contains(out, "recorded member") {
		t.Fatalf("%s", out)
	}
	if out := w.ok("bind", "work", "--dir", w.dir(t, "work")); strings.Contains(out, "recorded member") {
		t.Fatalf("%s", out)
	}
	contains(t, w.ok("bind", "work", "--dir", free), "bound "+free, "local:work is a recorded member, worker of project demo, and its folder is "+w.dir(t, "work"))
	contains(t, w.ok("bind", "x", "--dir", w.dir(t, "arch")), "local:arch is a recorded member, architect of project demo, and this is its folder", "now acts under local:x")
	if out := w.ok("bind", "work", "--dir", w.dir(t, "arch")); strings.Count(out, "is a recorded member") != 2 {
		t.Fatalf("both directions:\n%s", out)
	}
	w.ok("disable", "arch")
	if out := w.ok("bind", "x", "--dir", w.dir(t, "arch")); strings.Contains(out, "is a recorded member") {
		t.Fatalf("a disabled member's folder:\n%s", out)
	}
	var out bytes.Buffer
	err := runNames([]string{"bind", "x", "--dir", free}, namesEnv{root: w.root, dir: free, out: &out, call: func(string, string, any) (int, []byte, error) { return 0, nil, errSocketUnreachable }})
	if err != nil || !strings.Contains(out.String(), "The member records could not be read") {
		t.Fatalf("%v %s", err, out.String())
	}
}

func TestWireRefusesOptionsThatDoNotGoTogether(t *testing.T) {
	d := t.TempDir()
	t.Setenv("AIMEM_STATE_DIR", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", t.TempDir())
	m := "worker:w:codex:" + d
	for _, c := range []struct {
		want string
		args []string
	}{
		{"give one of the two", []string{"--members", "--member", m}},
		{"it takes no directory", []string{"--members", d}},
		{"leave out --project", []string{"--members", "-p", "demo"}},
		{"leave out --project", []string{"--members", "--project", "demo"}},
		{"leave out --project", []string{"--members", "--hub", "team"}},
		{"leave out --project", []string{"--members", "--groups", ""}},
		{"a separate directory is refused: " + d, []string{"-p", "demo", "--member", m, d}},
		{"--groups does not go with --member", []string{"-p", "demo", "--member", m, "--groups", "a"}},
		{"--member needs the project", []string{"--member", m}},
		{"usage: aimem wire", []string{"--member"}},
	} {
		var out bytes.Buffer
		if err := wireCmd(c.args, &out); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%v: %v, want %q", c.args, err, c.want)
		}
	}
	if e, _ := os.ReadDir(d); len(e) != 0 {
		t.Fatal("something was written")
	}
}

// The list of Codex's account hooks is the one both installers write.
func TestCodexAccountHooksAreTheInstallers(t *testing.T) {
	for file, names := range map[string]map[string]string{
		"install.ps1": {"Add-ExactAgentHook $codexHooks": "", "$CodexDeliverCmd": "aimem deliver", "$CodexWaiterCmd": "aimem waiter"},
		"install.sh":  {`add_exact_agent_hook "$codex_hooks"`: "", `"$CODEX_DELIVER_CMD"`: "aimem deliver", `"$CODEX_WAITER_CMD"`: "aimem waiter"},
	} {
		raw, err := os.ReadFile(filepath.Join("..", "..", file))
		if err != nil {
			t.Fatal(err)
		}
		var call string
		for k, v := range names {
			if v == "" {
				call = k
			}
		}
		var got []wiring.CodexAccountHook
		for _, line := range strings.Split(string(raw), "\n") {
			rest, ok := strings.CutPrefix(strings.TrimSpace(line), call)
			if !ok {
				continue
			}
			f := strings.Fields(rest)
			got = append(got, wiring.CodexAccountHook{Event: strings.Trim(f[0], "'"), Command: names[f[1]]})
		}
		if !slices.Equal(got, wiring.CodexAccountHooks) {
			t.Errorf("%s writes %v\nthe check has %v", file, got, wiring.CodexAccountHooks)
		}
	}
}

// `aimem names list` with the member records, and when they cannot be read.
func TestNamesListShowsTheMembers(t *testing.T) {
	w := newMemberWorld(t)
	arch, work := w.both(t)
	w.mustWire(t, memberOptions{}, arch, work)
	w.ok("register", "byhand", "--client", "codex", "--role", "the worker of project demo")
	table := func(out string) map[string][]string {
		rows := map[string][]string{}
		for _, l := range strings.Split(out, "\n") {
			if f := regexp.MustCompile(`  +`).Split(strings.TrimSpace(l), -1); len(f) == 10 {
				rows[f[0]] = f[6:]
			}
		}
		return rows
	}
	want := map[string][]string{
		"ADDRESS":      {"PROJECT", "MEMBER ROLE", "LEAD", "DESCRIPTION"},
		"local:arch":   {"demo", "architect", "-", "the architect of project demo"},
		"local:work":   {"demo", "worker", "local:arch", "the worker of project demo"},
		"local:byhand": {"-", "-", "-", "the worker of project demo"},
	}
	out := w.ok("list")
	if got := table(out); !maps.EqualFunc(got, want, slices.Equal) || strings.Contains(out, "could not be read") {
		t.Fatalf("%v\n%s", got, out)
	}
	var b bytes.Buffer
	env := w.env(&b).namesEnv
	env.call = func(method, path string, body any) (int, []byte, error) {
		if path == "/v1/members" {
			return 404, []byte("404 page not found"), nil
		}
		return namesSocket(method, path, body)
	}
	if err := namesList(nil, env); err != nil {
		t.Fatal(err)
	}
	contains(t, b.String(), "\nThe member records could not be read, so PROJECT, MEMBER ROLE and LEAD are not known: ")
	if got := table(b.String())["local:work"]; !slices.Equal(got, []string{"-", "-", "-", "the worker of project demo"}) {
		t.Fatalf("%v", got)
	}
}
