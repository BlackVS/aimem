package process

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestRefValidate(t *testing.T) {
	good := Ref{Repo: "https://example.com/org/process.git", Commit: strings.Repeat("a", 40), Manifest: "process/manifest.json", Ref: "main"}
	if err := good.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, repo := range []string{
		"https://example.com:8443/org/process.git",
		"https://example.com/org/a@b.git",
		"ssh://git@example.com/org/process.git",
		"ssh://git@example.com:2222/org/process.git",
		"git@example.com:org/process.git",
	} {
		r := good
		r.Repo = repo
		if err := r.Validate(); err != nil {
			t.Errorf("%s refused: %v", repo, err)
		}
	}
	bad := []Ref{
		{Repo: "ftp://x", Commit: good.Commit, Manifest: good.Manifest},
		{Repo: "-https://x", Commit: good.Commit, Manifest: good.Manifest},
		// A credential in the URL would be served to every grant holder.
		{Repo: "https://user:token@example.com/org/process.git", Commit: good.Commit, Manifest: good.Manifest},
		{Repo: "https://token@example.com/org/process.git", Commit: good.Commit, Manifest: good.Manifest},
		{Repo: "https://user:@example.com", Commit: good.Commit, Manifest: good.Manifest},
		{Repo: "ssh://git:secret@example.com/org/process.git", Commit: good.Commit, Manifest: good.Manifest},
		{Repo: good.Repo, Commit: "abc", Manifest: good.Manifest},
		{Repo: good.Repo, Commit: strings.ToUpper(good.Commit), Manifest: good.Manifest},
		{Repo: good.Repo, Commit: good.Commit, Manifest: "../x.json"},
		{Repo: good.Repo, Commit: good.Commit, Manifest: "/abs.json"},
		{Repo: good.Repo, Commit: good.Commit, Manifest: "a/../b.json"},
		{Repo: good.Repo, Commit: good.Commit, Manifest: good.Manifest, Ref: "-bad"},
		{Repo: good.Repo, Commit: good.Commit, Manifest: good.Manifest, Ref: "has space"},
	}
	for i, r := range bad {
		if err := r.Validate(); err == nil {
			t.Errorf("bad ref %d accepted: %+v", i, r)
		}
	}
}

func TestManifestAndChecklist(t *testing.T) {
	m, err := ParseManifest([]byte(`{"version":1,"handbook":"h.md","checklists":{"READY":"dor.json","DONE":"dod.json"},"templates":{"task":"t.json"},"skills":["oh-code-review"]}`))
	if err != nil || m.BudgetBytes != DefaultBudgetBytes {
		t.Fatalf("manifest: %+v %v", m, err)
	}
	for _, raw := range []string{
		`{"version":3,"handbook":"h.md"}`,
		`{"version":1}`,
		`{"version":1,"handbook":"../h.md"}`,
		`{"version":1,"handbook":"h.md","checklists":{"ready":"x"}}`,
		`{"version":1,"handbook":"h.md","skills":["Bad Name"]}`,
		`{"version":1,"handbook":"h.md","extra":1}`,
		`{"version":1,"handbook":"h.md","budget_bytes":-1}`,
	} {
		if _, err := ParseManifest([]byte(raw)); err == nil {
			t.Errorf("manifest accepted: %s", raw)
		}
	}
	if _, err := ParseChecklist("READY", []byte(`{"state":"READY","items":[{"id":"r1","text":"scoped"},{"id":"r2","text":"criteria written"}]}`)); err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{
		`{"state":"DONE","items":[{"id":"r1","text":"x"}]}`,
		`{"state":"READY","items":[]}`,
		`{"state":"READY","items":[{"id":"r1","text":"x"},{"id":"r1","text":"y"}]}`,
		`{"state":"READY","items":[{"id":"","text":"x"}]}`,
		`{"state":"READY","items":[{"id":"r1","text":"  "}]}`,
	} {
		if _, err := ParseChecklist("READY", []byte(raw)); err == nil {
			t.Errorf("checklist accepted: %s", raw)
		}
	}
}

// makeRepo builds a local process repository with one commit and returns
// its path and commit id.
func makeRepo(t *testing.T, files map[string]string) (string, string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	dir := t.TempDir()
	run := func(args ...string) string {
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@x", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@x")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run("init", "-q", "-b", "main")
	for p, body := range files {
		fp := filepath.Join(dir, filepath.FromSlash(p))
		os.MkdirAll(filepath.Dir(fp), 0o700)
		os.WriteFile(fp, []byte(body), 0o600)
	}
	run("add", "-A")
	run("commit", "-q", "-m", "process set")
	return dir, run("rev-parse", "HEAD")
}

const manifestJSON = `{"version":1,"handbook":"process/HANDBOOK.md","checklists":{"READY":"process/dor.json","DONE":"process/dod.json"},"templates":{"task":"process/task.json"},"skills":["oh-code-review","never-installed-skill"],"budget_bytes":4096}`

func fixtureFiles() map[string]string {
	return map[string]string{
		"process/manifest.json": manifestJSON,
		"process/HANDBOOK.md":   "# Handbook\n\nStates and who moves them.\n",
		"process/dor.json":      `{"state":"READY","items":[{"id":"dor-1","text":"objective written"},{"id":"dor-2","text":"acceptance criteria written"}]}`,
		"process/dod.json":      `{"state":"DONE","items":[{"id":"dod-1","text":"merged with evidence"}]}`,
		"process/task.json":     `{"fields":["title","objective","acceptance_criteria"]}`,
	}
}

func TestFetchCachesAndFallsBackToRef(t *testing.T) {
	repo, sha := makeRepo(t, fixtureFiles())
	root := t.TempDir()
	// A hub selection must be https, ssh or git@; the test drives the same
	// fetch path against a local repository through file://, which
	// Validate refuses and fetchNoValidate skips.
	ref := Ref{Repo: "file://" + filepath.ToSlash(repo), Commit: sha, Manifest: "process/manifest.json", Ref: "main"}
	if err := ref.Validate(); err == nil {
		t.Fatal("file:// must not validate for a hub selection")
	}
	res := fetchNoValidate(context.Background(), root, ref)
	if res.Status != StatusFetched || res.Set == nil {
		t.Fatalf("first fetch: %s %v", res.Status, res.Err)
	}
	if res.Set.Handbook == "" || len(res.Set.Checklists) != 2 || len(res.Set.Templates) != 1 {
		t.Fatalf("set incomplete: %+v", res.Set)
	}
	if _, err := os.Stat(filepath.Join(CacheDir(root, ref), completeMarker)); err != nil {
		t.Fatal("complete marker missing")
	}
	// The repository can vanish: the cache entry is the commit.
	os.RemoveAll(repo)
	res2 := fetchNoValidate(context.Background(), root, ref)
	if res2.Status != StatusCached || !res2.Set.FromCache {
		t.Fatalf("second fetch must be served from cache: %s %v", res2.Status, res2.Err)
	}
	// A commit the ref does not hold is unavailable, never a wrong version.
	other := ref
	other.Commit = strings.Repeat("b", 40)
	if res3 := fetchNoValidate(context.Background(), root, other); res3.Status != StatusUnavailable || res3.Set != nil {
		t.Fatalf("missing commit: %s %v", res3.Status, res3.Err)
	}
	// A repository whose path holds "403" is unavailable when it is gone,
	// never denied: the classifier reads git's status, not the path.
	gone := other
	gone.Repo = "file://" + filepath.ToSlash(filepath.Join(t.TempDir(), "repo-403", "gone"))
	if res4 := fetchNoValidate(context.Background(), root, gone); res4.Status != StatusUnavailable || res4.Set != nil {
		t.Fatalf("a missing repository with 403 in its path: %s %v", res4.Status, res4.Err)
	}
	// A leftover temporary directory is never a cache entry.
	tmp := filepath.Join(filepath.Dir(CacheDir(root, other)), ".tmp-"+other.Commit[:12]+"-x")
	os.MkdirAll(tmp, 0o700)
	os.WriteFile(filepath.Join(tmp, "process", "manifest.json"), []byte(manifestJSON), 0o600)
	if _, err := loadSet(CacheDir(root, other), other); err == nil {
		t.Fatal("an unpromoted directory must not load as a set")
	}
	// An entry fetched for another manifest path is not this selection's.
	wrongManifest := ref
	wrongManifest.Manifest = "process/other.json"
	if _, err := loadSet(CacheDir(root, ref), wrongManifest); err == nil {
		t.Fatal("cache entry for a different manifest must not load")
	}
}

func TestClassify(t *testing.T) {
	cases := map[string]Status{
		"fatal: Authentication failed for 'https://x/'":                             StatusDenied,
		"remote: Repository not found.":                                             StatusDenied,
		"fatal: could not read Username for 'https://x': terminal prompts disabled": StatusDenied,
		"fatal: couldn't find remote ref deadbeef":                                  StatusUnavailable,
		"fatal: unable to access 'https://x/': Could not resolve host: x":           StatusUnavailable,
		"something else entirely":                                                   StatusUnavailable,
		// 403 is a denial only as the HTTP status, never as digits of the
		// repository's path or URL (task 01a0ee8a).
		"fatal: unable to access 'https://x/': The requested URL returned error: 403":                               StatusDenied,
		"fatal: '/tmp/TestFetchCachesAndFallsBackToRef4036054531/001' does not appear to be a git repository":       StatusUnavailable,
		"fatal: unable to access 'https://git.example.com:4403/r403.git/': Could not resolve host: git.example.com": StatusUnavailable,
	}
	for line, want := range cases {
		if st, err := classify([]byte(line), os.ErrNotExist); st != want || err == nil {
			t.Errorf("%q: %s %v (want %s)", line, st, err, want)
		}
	}
	if st, err := classify([]byte("fatal: Authentication failed"), nil); st != StatusDenied || !strings.Contains(err.Error(), "denied") {
		t.Fatalf("denial wording: %s %v", st, err)
	}
	if st, err := classify([]byte("fatal: unable to access 'https://x/': Could not resolve host"), nil); st != StatusUnavailable || !strings.Contains(err.Error(), "unreachable") {
		t.Fatalf("offline wording: %s %v", st, err)
	}
}

func TestBootstrapBudgetAndSkills(t *testing.T) {
	set := &Set{
		Ref:      Ref{Repo: "https://example.com/p.git", Commit: strings.Repeat("c", 40), Manifest: "m.json"},
		Manifest: Manifest{Version: 1, Handbook: "h.md", Skills: []SkillPin{{Name: "oh-code-review"}, {Name: "missing-one"}}, BudgetBytes: 4096},
		Handbook: "# Handbook\nRules.\n",
		Checklists: map[string]Checklist{
			"READY": {State: "READY", Items: []ChecklistItem{{ID: "dor-1", Text: "scoped"}}},
			"DONE":  {State: "DONE", Items: []ChecklistItem{{ID: "dod-1", Text: "merged"}}},
		},
		Templates: map[string]json.RawMessage{"task": json.RawMessage(`{}`)},
	}
	installed := func(n string) SkillState { return SkillState{Installed: n == "oh-code-review"} }
	text, err := Bootstrap(set, "alpha", installed)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Tasks (Kanban) are ON for project alpha", "list_tasks", "cccccccccccc", "oh-code-review (installed, not from the hub)", "missing-one (NOT FOUND", "Templates in the process set", "task", "--- Process handbook ---", "Rules.", "Checklist gating DONE", "[dor-1] scoped", "[dod-1] merged"} {
		if !strings.Contains(text, want) {
			t.Fatalf("bootstrap lacks %q:\n%s", want, text)
		}
	}
	if strings.Index(text, "Checklist gating DONE") > strings.Index(text, "Checklist gating READY") {
		t.Fatal("checklists must be in a stable order")
	}
	set.Manifest.BudgetBytes = 64
	if _, err := Bootstrap(set, "alpha", installed); err == nil || !strings.Contains(err.Error(), "over the manifest's budget") || !strings.Contains(err.Error(), "aimem process show --full") {
		t.Fatalf("over budget must refuse with the retrieval path: %v", err)
	}
	// The path the notice names returns the whole unit and leaves the
	// budget as it was.
	if full := BootstrapFull(set, "alpha", installed); !strings.Contains(full, "[dod-1] merged") || set.Manifest.BudgetBytes != 64 {
		t.Fatalf("full read: %q budget=%d", full, set.Manifest.BudgetBytes)
	}
	home := t.TempDir()
	os.MkdirAll(filepath.Join(home, ".claude", "skills", "oh-code-review"), 0o700)
	os.WriteFile(filepath.Join(home, ".claude", "skills", "oh-code-review", "SKILL.md"), []byte("---\nname: oh-code-review\n---\n"), 0o600)
	is := SkillStateOn(t.TempDir(), home)
	if st := is("oh-code-review"); !st.Installed || st.Version != "" {
		t.Fatalf("skill without a record: %+v", st)
	}
	if is("nope").Installed || is("Bad Name").Installed {
		t.Fatal("skill detection")
	}
	// A directory without SKILL.md is not a skill.
	os.MkdirAll(filepath.Join(home, ".claude", "skills", "empty-dir"), 0o700)
	if is("empty-dir").Installed {
		t.Fatal("a directory without SKILL.md counted as installed")
	}
	// The installers' record beside it gives the version; a hub install's
	// per-skill entries win over the record's one version.
	os.WriteFile(filepath.Join(home, ".claude", "skills", InstalledRecordName), []byte(`{"version":"1.33.13","skills":["oh-code-review"],"installed_at":"2026-10-18T00:00:00Z"}`), 0o600)
	if st := is("oh-code-review"); st.Version != "1.33.13" || st.Source != "" {
		t.Fatalf("record version: %+v", st)
	}
	os.WriteFile(filepath.Join(home, ".claude", "skills", InstalledRecordName), []byte(`{"version":"1.33.13","skills":["oh-code-review"],"installed_at":"2026-10-18T00:00:00Z","versions":{"oh-code-review":"2.0"},"sources":{"oh-code-review":"instance"}}`), 0o600)
	if st := is("oh-code-review"); st.Version != "2.0" || st.Source != "instance" {
		t.Fatalf("per-skill record: %+v", st)
	}
}

// Version 2 of the manifest pins each skill's version and source; version
// 1 names skills only. (An aimem from before version 2 refuses a version 2
// manifest by a decoding error on the skill objects; from this release on,
// an unknown version is refused by a message naming it.)
func TestManifestVersion2PinsSkills(t *testing.T) {
	v2 := `{"version":2,"handbook":"h.md","skills":[{"name":"oh-code-review","version":"1.33.13","source":"release"},{"name":"house-style","version":"3","source":"instance"}]}`
	m, err := ParseManifest([]byte(v2))
	if err != nil {
		t.Fatal(err)
	}
	if !m.Pinned() || len(m.Skills) != 2 || !m.Skills[0].Pinned() || m.Skills[1].Source != "instance" || strings.Join(m.SkillNames(), ",") != "oh-code-review,house-style" {
		t.Fatalf("pins: %+v", m.Skills)
	}
	// Round trip: the shortest form that holds each pin.
	out, _ := json.Marshal(m.Skills)
	if string(out) != `[{"name":"oh-code-review","version":"1.33.13","source":"release"},{"name":"house-style","version":"3","source":"instance"}]` {
		t.Fatalf("marshal: %s", out)
	}
	out, _ = json.Marshal([]SkillPin{{Name: "x"}})
	if string(out) != `["x"]` {
		t.Fatalf("marshal v1 form: %s", out)
	}
	for _, c := range []struct{ name, manifest, want string }{
		{"v1 names", `{"version":1,"handbook":"h.md","skills":["oh-code-review"]}`, ""},
		{"v1 with a pin", `{"version":1,"handbook":"h.md","skills":[{"name":"a","version":"1","source":"release"}]}`, "needs manifest version 2"},
		{"v2 without a pin", `{"version":2,"handbook":"h.md","skills":["a"]}`, "must name its version and source"},
		{"v2 bad source", `{"version":2,"handbook":"h.md","skills":[{"name":"a","version":"1","source":"github"}]}`, "not release or instance"},
		{"v2 bad version", `{"version":2,"handbook":"h.md","skills":[{"name":"a","version":"1 2","source":"release"}]}`, "not one plain word"},
		{"twice", `{"version":2,"handbook":"h.md","skills":[{"name":"a","version":"1","source":"release"},{"name":"a","version":"2","source":"instance"}]}`, "named twice"},
		{"unknown pin field", `{"version":2,"handbook":"h.md","skills":[{"name":"a","version":"1","source":"release","url":"x"}]}`, "unknown field"},
		{"v3", `{"version":3,"handbook":"h.md"}`, "version 3 is not supported"},
	} {
		_, err := ParseManifest([]byte(c.manifest))
		if c.want == "" && err != nil {
			t.Errorf("%s: %v", c.name, err)
		} else if c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%s: got %v, want %q", c.name, err, c.want)
		}
	}
	// The bootstrap line per pin: version and source, what this machine
	// has, and the command for a missing or outdated skill; no URL.
	pin := SkillPin{Name: "oh-code-review", Version: "1.33.13", Source: "release"}
	for _, c := range []struct {
		st   SkillState
		want string
	}{
		{SkillState{}, "oh-code-review 1.33.13 (release; NOT FOUND, run `aimem skills install`)"},
		{SkillState{Installed: true}, "oh-code-review 1.33.13 (release; installed, not from the hub)"},
		{SkillState{Installed: true, Version: "1.33.13"}, "oh-code-review 1.33.13 (release; installed 1.33.13, not from the hub)"},
		{SkillState{Installed: true, Version: "1.33.12"}, "oh-code-review 1.33.13 (release; installed 1.33.12, not from the hub, run `aimem skills install`)"},
		// The same version from the other source is another skill.
		{SkillState{Installed: true, Version: "1.33.13", Source: "instance"}, "oh-code-review 1.33.13 (release; installed 1.33.13 from the hub (instance), run `aimem skills install`)"},
		{SkillState{Installed: true, Source: "instance"}, "oh-code-review 1.33.13 (release; installed from the hub (instance), run `aimem skills install`)"},
		{SkillState{Installed: true, Version: "1.33.13", Source: "release"}, "oh-code-review 1.33.13 (release; installed 1.33.13 from the hub (release))"},
	} {
		if got := SkillLine(pin, c.st); got != c.want {
			t.Errorf("SkillLine(%+v) = %q, want %q", c.st, got, c.want)
		}
	}
	if got := SkillLine(SkillPin{Name: "x"}, SkillState{}); got != "x (NOT FOUND on this machine; run `aimem skills install`)" {
		t.Errorf("v1 line: %q", got)
	}
}

// Two manifests at one commit are two sets: each fetches into its own
// entry and each serves from its own cache afterwards.
func TestFetchTwoManifestsAtOneCommit(t *testing.T) {
	files := fixtureFiles()
	files["process/other.json"] = `{"version":1,"handbook":"process/HANDBOOK.md","budget_bytes":4096}`
	repo, sha := makeRepo(t, files)
	root := t.TempDir()
	a := Ref{Repo: "file://" + filepath.ToSlash(repo), Commit: sha, Manifest: "process/manifest.json", Ref: "main"}
	b := a
	b.Manifest = "process/other.json"
	if res := fetchNoValidate(context.Background(), root, a); res.Status != StatusFetched {
		t.Fatalf("first manifest: %s %v", res.Status, res.Err)
	}
	if res := fetchNoValidate(context.Background(), root, b); res.Status != StatusFetched || len(res.Set.Checklists) != 0 {
		t.Fatalf("second manifest at the same commit: %s %v", res.Status, res.Err)
	}
	if CacheDir(root, a) == CacheDir(root, b) {
		t.Fatal("cache entries must differ per manifest")
	}
	os.RemoveAll(repo)
	for _, r := range []Ref{a, b} {
		if res := fetchNoValidate(context.Background(), root, r); res.Status != StatusCached {
			t.Fatalf("%s must serve from its own cache: %s %v", r.Manifest, res.Status, res.Err)
		}
	}
}

// A killed git whose descendant still holds the output pipes must not
// hold the caller: the wait is bounded by PipeDrainDelay. The test binary
// plays both the parent (killed once the grandchild runs) and the
// grandchild, which keeps stderr and never ends by itself. Nothing here
// races the clock: the kill follows the grandchild's start, and without
// the bound runBounded would never return, so the package's limit would
// stop the test and name it.
func TestRunBoundedReturnsDespiteHeldPipes(t *testing.T) {
	if os.Getenv("PROCESS_TEST_HELPER") == "parent" {
		child := exec.Command(os.Args[0], "-test.run=TestRunBoundedReturnsDespiteHeldPipes")
		child.Env = append(os.Environ(), "PROCESS_TEST_HELPER=grandchild")
		child.Stdout, child.Stderr = os.Stdout, os.Stderr // inherit the pipes and hold them
		if err := child.Start(); err != nil {
			os.Exit(3)
		}
		child.Wait() // killed by the test's cancel, unless the grandchild failed
		os.Exit(3)
	}
	if os.Getenv("PROCESS_TEST_HELPER") == "grandchild" {
		// Record the pid, which is also the test's signal that the pipes
		// are held, so that the test can end this process afterwards: it
		// would otherwise outlive the package and hold the test binary.
		// Without it the test would wait for a signal that never comes. The
		// newline ends the pid: readPid takes no pid without it.
		if err := os.WriteFile(os.Getenv("PROCESS_TEST_PIDFILE"), []byte(strconv.Itoa(os.Getpid())+"\n"), 0o600); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(4)
		}
		time.Sleep(time.Hour) // ended by the test's cleanup
		os.Exit(0)
	}
	pidfile := filepath.Join(t.TempDir(), "grandchild.pid")
	// readPid is the pid of a whole file, or 0: a write cut short may leave
	// the start of the number, which names another process.
	readPid := func() int {
		b, _ := os.ReadFile(pidfile)
		s, whole := strings.CutSuffix(string(b), "\n")
		if !whole {
			return 0
		}
		pid, _ := strconv.Atoi(s)
		return pid
	}
	t.Cleanup(func() {
		if pid := readPid(); pid > 0 {
			if pr, err := os.FindProcess(pid); err == nil {
				pr.Kill()
			}
		}
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		for readPid() == 0 {
			select {
			case <-ctx.Done(): // the test ended first
				return
			case <-time.After(10 * time.Millisecond):
			}
		}
		cancel()
	}()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=TestRunBoundedReturnsDespiteHeldPipes")
	cmd.Env = append(os.Environ(), "PROCESS_TEST_HELPER=parent", "PROCESS_TEST_PIDFILE="+pidfile)
	out, err := runBounded(cmd)
	if err == nil {
		t.Fatal("the cancel must end the command with an error")
	}
	if readPid() == 0 {
		t.Fatalf("the command ended before the grandchild held the pipes: %v: %s", err, out)
	}
}

// expiringCtx is a deadline the test controls: Done closes when the test
// says, and Err then reports context.DeadlineExceeded, as a real deadline
// does. The product's kill and its reading of ctx.Err() run unchanged.
type expiringCtx struct {
	context.Context
	done chan struct{}
	once sync.Once
}

func newExpiringCtx() *expiringCtx {
	return &expiringCtx{Context: context.Background(), done: make(chan struct{})}
}

func (c *expiringCtx) Done() <-chan struct{} { return c.done }

func (c *expiringCtx) Err() error {
	select {
	case <-c.done:
		return context.DeadlineExceeded
	default:
		return nil
	}
}

func (c *expiringCtx) expire() { c.once.Do(func() { close(c.done) }) }

// A git child its deadline killed is reported as stopped by the
// deadline, not by the exit status the kill left (1 on Windows, with no
// output), which read as git's own failure. The test binary plays the
// child, which never answers. The deadline expires only once the child
// runs (it writes a marker), so the kill is always what ends it, however
// slow the machine; a child that never starts holds the test until the
// package's limit names it.
func TestKilledChildNamesTheDeadline(t *testing.T) {
	if os.Getenv("PROCESS_TEST_HELPER") == "sleeper" {
		if err := os.WriteFile(os.Getenv("PROCESS_TEST_MARKER"), []byte("running"), 0o600); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(4) // no marker, no deadline: end at once, and the test says so
		}
		time.Sleep(time.Hour) // a git that never answers: only the deadline ends it
		os.Exit(0)
	}
	marker := filepath.Join(t.TempDir(), "child.started")
	started := func() bool { _, err := os.Stat(marker); return err == nil }
	ctx := newExpiringCtx()
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		for !started() {
			select {
			case <-stop: // the test ended first
				return
			case <-time.After(10 * time.Millisecond):
			}
		}
		ctx.expire()
	}()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=TestKilledChildNamesTheDeadline")
	cmd.Env = append(os.Environ(), "PROCESS_TEST_HELPER=sleeper", "PROCESS_TEST_MARKER="+marker)
	out, err := runUntil(ctx, cmd)
	if !started() || cmd.ProcessState == nil {
		t.Fatalf("the child must have run and been reaped (started %v, state %v): %v: %s", started(), cmd.ProcessState, err, out)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a child killed at the deadline must report the deadline, got %v", err)
	}
	if line := firstLine(out, err); !strings.Contains(line, "deadline exceeded") {
		t.Fatalf("the reported line must name the deadline: %q", line)
	}
	if st, _ := classify(out, err); st != StatusUnavailable {
		t.Fatalf("a deadline is unavailability, not %s", st)
	}
}

// The batch-mode ssh default must never replace an ssh command the
// machine configured — through GIT_SSH_COMMAND, GIT_SSH or
// core.sshCommand — because that configuration is how a private
// repository is reached at all.
func TestSSHDefaultYieldsToConfiguredCommand(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	dir := t.TempDir()
	if out, err := exec.Command("git", "init", "-q", "--bare", dir).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	cfg := filepath.Join(t.TempDir(), "gitconfig")
	os.WriteFile(cfg, []byte("[user]\n\tname = t\n"), 0o600)
	t.Setenv("GIT_CONFIG_GLOBAL", cfg)
	t.Setenv("GIT_CONFIG_SYSTEM", filepath.Join(t.TempDir(), "none"))
	t.Setenv("GIT_SSH_COMMAND", "")
	t.Setenv("GIT_SSH", "")
	ctx := context.Background()
	if sshCommandConfigured(ctx, dir) {
		t.Fatal("nothing configured must report false")
	}
	t.Setenv("GIT_SSH", "/usr/local/bin/my-ssh")
	if !sshCommandConfigured(ctx, dir) {
		t.Fatal("GIT_SSH must be honoured")
	}
	t.Setenv("GIT_SSH", "")
	t.Setenv("GIT_SSH_COMMAND", "ssh -i /keys/id")
	if !sshCommandConfigured(ctx, dir) {
		t.Fatal("GIT_SSH_COMMAND must be honoured")
	}
	t.Setenv("GIT_SSH_COMMAND", "")
	os.WriteFile(cfg, []byte("[core]\n\tsshCommand = ssh -i /keys/id\n"), 0o600)
	if !sshCommandConfigured(ctx, dir) {
		t.Fatal("core.sshCommand in the global config must be honoured")
	}
}

// A set file larger than MaxFileBytes is refused by its size, asked of Git
// before the blob is read (audit A-16); the fetch is unavailable and caches
// nothing.
func TestFetchRefusesASetFileLargerThanTheLimit(t *testing.T) {
	files := fixtureFiles()
	files["process/HANDBOOK.md"] = strings.Repeat("x", MaxFileBytes+1)
	repo, sha := makeRepo(t, files)
	root := t.TempDir()
	ref := Ref{Repo: "file://" + filepath.ToSlash(repo), Commit: sha, Manifest: "process/manifest.json", Ref: "main"}
	res := fetchNoValidate(context.Background(), root, ref)
	if res.Status != StatusUnavailable || res.Set != nil || res.Err == nil ||
		!strings.Contains(res.Err.Error(), fmt.Sprintf("process/HANDBOOK.md at %s: larger than %d bytes", sha[:12], MaxFileBytes)) {
		t.Fatalf("an oversized handbook: %s %v", res.Status, res.Err)
	}
	if _, err := os.Stat(filepath.Join(CacheDir(root, ref), completeMarker)); err == nil {
		t.Fatal("an oversized set was cached")
	}
	// At the limit it is read.
	files["process/HANDBOOK.md"] = strings.Repeat("x", MaxFileBytes)
	repo, sha = makeRepo(t, files)
	ref.Repo, ref.Commit = "file://"+filepath.ToSlash(repo), sha
	if res := fetchNoValidate(context.Background(), t.TempDir(), ref); res.Status != StatusFetched {
		t.Fatalf("a handbook at the limit: %s %v", res.Status, res.Err)
	}
}
