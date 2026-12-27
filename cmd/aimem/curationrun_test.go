package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"aimem/internal/curate"
	"aimem/internal/curation"
	"aimem/internal/store"
)

// fakeProvider answers every call as set; block, when set, is called before
// the answer.
type fakeProvider struct {
	mu     sync.Mutex
	status int
	body   string
	block  func()
	calls  int
}

const noFacts = `{"choices":[{"message":{"content":"[]"}}],"usage":{"prompt_tokens":10,"completion_tokens":2}}`

func (f *fakeProvider) set(status int, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status, f.body = status, body
}

func (f *fakeProvider) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	f.mu.Lock()
	f.calls++
	status, body, block := f.status, f.body, f.block
	f.mu.Unlock()
	if block != nil {
		block()
	}
	w.WriteHeader(status)
	fmt.Fprint(w, body)
}

// hubRun is a scratch hub whose schedule a test runs by hand.
type hubRun struct {
	t     *testing.T
	state string
	env   []string
	p     *fakeProvider
	n     int // events written
}

func newHubRun(t *testing.T, projects ...string) *hubRun {
	p := &fakeProvider{status: 200, body: noFacts}
	ts := httptest.NewServer(p)
	t.Cleanup(ts.Close)
	h := &hubRun{t: t, state: t.TempDir(), p: p}
	h.env = []string{"AIMEM_CURATE_MODEL=fake", "AIMEM_OPENAI_BASE_URL=" + ts.URL, "AIMEM_OPENAI_API_KEY=k",
		"AIMEM_EMBED_MODEL=", "AIMEM_LLM_INTERVAL=0", "AIMEM_LLM_RETRIES=0", "AIMEM_CURATE_INTERVAL=", "AIMEM_HUB_NAME=",
		"AIMEM_PRICE_IN=", "AIMEM_PRICE_OUT="}
	for _, id := range projects {
		h.event(id)
	}
	return h
}

func (h *hubRun) with(project string, fn func(*store.DB)) {
	h.t.Helper()
	reg, err := store.NewRegistry(h.state)
	if err != nil {
		h.t.Fatal(err)
	}
	defer reg.Close()
	db, err := reg.Open(project)
	if err != nil {
		h.t.Fatal(err)
	}
	fn(db)
}

func (h *hubRun) event(project string) {
	h.n++
	h.with(project, func(db *store.DB) { seedEvent(h.t, db, fmt.Sprint(project, "-", h.n)) })
}

// aimem runs one command and returns its exit status and standard error.
func (h *hubRun) aimem(env []string, args ...string) (int, string) {
	h.t.Helper()
	// The spacing a block earned slows the next run; it is not tested here.
	os.Remove(filepath.Join(h.state, "llmrate.json"))
	_, errOut, err := runAimemEnv(h.t, h.t.TempDir(), h.state, "", append(append([]string{}, h.env...), env...), args...)
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode(), errOut
	} else if err != nil {
		h.t.Fatal(err)
	}
	return 0, errOut
}

func (h *hubRun) curate(env ...string) (int, string) {
	h.t.Helper()
	return h.aimem(env, "curate", "--backend", "openai", "--all")
}

func (h *hubRun) look() curation.View {
	return curation.Look(h.state, time.Now(), time.Now())
}

func (h *hubRun) raw() string {
	b, _ := os.ReadFile(curation.Path(h.state))
	return string(b)
}

// Each way a run of all projects ends, as the record says it. The exit
// status is the one it had before there was a record.
func TestCurateAllRecordsItsEnd(t *testing.T) {
	const secret = "sk-secret-9XYZ"
	monthly := func(tokens int64) func(*store.DB) {
		return func(db *store.DB) {
			if err := curate.SaveBudget(db, &curate.Budget{Monthly: &curate.Cap{Tokens: tokens}}); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, c := range []struct {
		name                           string
		prepare                        func(*hubRun)
		env                            []string
		exit                           int
		state, class, call, window     string
		status, projects, read, failed int
		waiting                        int64
		mark                           string
	}{
		{name: "read", state: "ok", projects: 2, read: 2, mark: "ok"},
		{name: "a refused key", prepare: func(h *hubRun) { h.p.set(401, `{"error":{"message":"key `+secret+`"}}`) },
			exit: 6, state: "failed", class: "key_refused", call: "completions", status: 401, projects: 1, failed: 1, waiting: 2, mark: "failed"},
		{name: "no credit", prepare: func(h *hubRun) { h.p.set(429, `{"error":{"type":"insufficient_quota","message":"`+secret+`"}}`) },
			exit: 6, state: "failed", class: "no_credit", call: "completions", status: 429, projects: 1, failed: 1, waiting: 2, mark: "failed"},
		{name: "a server error", prepare: func(h *hubRun) { h.p.set(503, secret) },
			state: "failed", class: "provider_error", status: 503, projects: 2, failed: 2, waiting: 2, mark: "failed"},
		{name: "unreachable", env: []string{"AIMEM_OPENAI_BASE_URL=http://user:" + secret + "@127.0.0.1:1"},
			state: "failed", class: "unreachable", projects: 2, failed: 2, waiting: 2, mark: "failed"},
		{name: "the hub's budget is spent", prepare: func(h *hubRun) { h.with("user", monthly(1000)) },
			state: "failed", class: "budget", window: "monthly", projects: 2, failed: 2, waiting: 2, mark: "failed"},
		{name: "a cap in USD without prices", prepare: func(h *hubRun) {
			h.with("user", func(db *store.DB) { curate.SaveBudget(db, &curate.Budget{Daily: &curate.Cap{USD: 5}}) })
		}, state: "failed", class: "budget_unpriced", window: "daily", projects: 2, failed: 2, waiting: 2, mark: "failed"},
		{name: "one project's own cap", prepare: func(h *hubRun) { h.with("store-one", monthly(1000)) },
			state: "partly", class: "project_budget", window: "monthly", projects: 2, read: 1, failed: 1, waiting: 1, mark: "partly"},
		{name: "one broken store", prepare: func(h *hubRun) {
			h.with("store-one", func(db *store.DB) { db.SetMeta("budget", "{cut") })
		}, state: "partly", class: "other", projects: 2, read: 1, failed: 1, waiting: 1, mark: "partly"},
		{name: "no key", env: []string{"AIMEM_OPENAI_API_KEY="}, exit: 1, state: "off", mark: "ok"},
		{name: "no model", env: []string{"AIMEM_CURATE_MODEL="}, exit: 1, state: "off", mark: "ok"},
		{name: "an unreadable provider file", prepare: func(h *hubRun) {
			os.WriteFile(filepath.Join(h.state, "providers.json"), []byte("{cut"), 0o600)
		}, exit: 1, state: "failed", class: "not_configured", mark: "failed"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			h := newHubRun(t, "store-one", "store-two")
			if c.prepare != nil {
				c.prepare(h)
			}
			exit, errOut := h.curate(c.env...)
			v := h.look()
			e := v.Runs
			if exit != c.exit || e.State != c.state || e.Class != c.class || e.Call != c.call || e.Window != c.window || e.Status != c.status ||
				e.Projects != c.projects || e.Read != c.read || e.Failed != c.failed || e.Waiting != c.waiting || v.Mark != c.mark {
				t.Fatalf("exit %d, %+v with the mark %q\n%s", exit, e, v.Mark, errOut)
			}
			for _, s := range []string{secret, "store-one", "store-two", "insufficient", "127.0.0.1"} {
				if strings.Contains(h.raw(), s) {
					t.Fatalf("the record holds %q:\n%s", s, h.raw())
				}
			}
		})
	}
}

// A run with nothing to read keeps an earlier failure; the run that reads
// again clears it. A cap that was raised is read again as well.
func TestCurateAllRecovers(t *testing.T) {
	h := newHubRun(t, "store-one")
	h.p.set(401, "")
	h.curate()
	if v := h.look(); v.Runs.Class != "key_refused" {
		t.Fatalf("got %+v", v)
	}
	since := h.look().Runs.FailingSince
	h.p.set(200, noFacts)
	// A person clears the backlog of the one project by hand.
	if exit, errOut := h.aimem(nil, "curate", "--backend", "openai", "-p", "store-one"); exit != 0 {
		t.Fatal(errOut)
	}
	if v := h.look(); v.Runs.Class != "key_refused" || v.Runs.NoCallSince {
		t.Fatalf("a run of one project wrote the record: %+v", v)
	}
	h.curate()
	if v := h.look(); v.Runs.State != "failed" || !v.Runs.NoCallSince || v.Runs.FailingSince != since {
		t.Fatalf("a run that called nobody: %+v", v)
	}
	h.event("store-one")
	h.curate()
	if v := h.look(); v.Runs.State != "ok" || v.Mark != "ok" || v.Runs.LastSuccess == "" {
		t.Fatalf("after the provider answered: %+v", v)
	}
}

// Credit that runs out after the first project fails the run: the next one
// gets no further.
func TestARefusalAfterAReadProjectFailsTheRun(t *testing.T) {
	h := newHubRun(t, "store-one", "store-two", "store-xyz")
	n := 0
	h.p.block = func() {
		if n++; n == 1 {
			h.p.set(402, "")
		}
	}
	exit, _ := h.curate()
	e := h.look().Runs
	if exit != 6 || e.State != "failed" || e.Class != "no_credit" || e.Projects != 2 || e.Read != 1 || e.Failed != 1 || e.Waiting != 2 {
		t.Fatalf("exit %d, %+v", exit, e)
	}
}

// Nothing but a real run of all projects writes the record.
func TestOtherCommandsWriteNoRecord(t *testing.T) {
	h := newHubRun(t, "store-one")
	for _, args := range [][]string{
		{"curate", "--backend", "openai", "--all", "--dry-run"},
		{"curate", "--backend", "openai", "-p", "store-one"},
		{"curate", "-p", "store-one", "--rewind", "start"},
		{"curate", "--all", "--rewind", "start"},
		{"curate", "--all", "--no-such-flag"},
		{"embed", "-p", "store-one"},
		{"embed", "--all", "--keys"},
		{"embed", "--all", "--drop", "x"},
		{"embed", "--all", "--dry-run"},
		{"dedup", "--all"},
		{"doc", "--all", "--backend", "openai"},
		{"budget"},
	} {
		h.aimem(nil, args...)
		if h.raw() != "" {
			t.Fatalf("aimem %v wrote a record:\n%s", args, h.raw())
		}
	}
}

// `aimem embed --all`: a refusal, a backfill, nothing to do, and no model.
func TestEmbedAllRecordsItsEnd(t *testing.T) {
	h := newHubRun(t)
	remember := func(fact string) {
		t.Helper()
		h.with("store-one", func(db *store.DB) {
			if _, _, err := db.Remember(fact, "tester", store.RememberOpts{Kind: "fact"}); err != nil {
				t.Fatal(err)
			}
		})
	}
	remember("a fact of some length")
	model := "AIMEM_EMBED_MODEL=em"
	h.p.set(401, "sk-secret-9XYZ")
	exit, _ := h.aimem([]string{model}, "embed", "--all")
	if e := h.look().Embeddings; exit != 6 || e.State != "failed" || e.Class != "key_refused" || e.Call != "embeddings" || e.Status != 401 {
		t.Fatalf("exit %d, %+v", exit, e)
	}
	// An answer without the vector, or with a null for a number of it, stores
	// nothing, so a later run asks again.
	for _, item := range []string{`{"index":0}`, `{"index":0,"embedding":[null]}`} {
		h.p.set(200, `{"data":[`+item+`]}`)
		if exit, _ := h.aimem([]string{model}, "embed", "--all"); exit != 1 || h.look().Embeddings.State != "failed" || h.look().Embeddings.Class != "other" || h.look().Embeddings.Status != 0 {
			t.Fatalf("%s: exit %d, %+v", item, exit, h.look().Embeddings)
		}
		h.with("store-one", func(db *store.DB) {
			if keys, err := db.EmbedKeys(); err != nil || len(keys) != 0 {
				t.Fatalf("%s: stored vectors: %v (%v)", item, keys, err)
			}
		})
	}
	h.p.set(200, `{"data":[{"index":0,"embedding":[0.1,0.2]}],"usage":{"total_tokens":3}}`)
	if exit, errOut := h.aimem([]string{model}, "embed", "--all"); exit != 0 || h.look().Embeddings.State != "ok" {
		t.Fatalf("exit %d, %+v\n%s", exit, h.look().Embeddings, errOut)
	}
	h.aimem([]string{model}, "embed", "--all")
	if e := h.look().Embeddings; e.State != "idle" || e.LastSuccess == "" {
		t.Fatalf("nothing to embed: %+v", e)
	}
	if exit, _ := h.aimem([]string{model, "AIMEM_OPENAI_API_KEY="}, "embed", "--all"); exit != 1 || h.look().Embeddings.Class != "not_configured" {
		t.Fatalf("a model without a key: exit %d, %+v", exit, h.look().Embeddings)
	}
	// The first run of a hub without a key is no failure; one with a binding
	// that names no provider is.
	first := newHubRun(t)
	if exit, _ := first.aimem([]string{model, "AIMEM_OPENAI_API_KEY="}, "embed", "--all"); exit != 1 || first.look().Embeddings.State != "off" || first.look().Mark != "ok" {
		t.Fatalf("a first run without a key: exit %d, %+v", exit, first.look())
	}
	bound := newHubRun(t)
	if err := os.WriteFile(filepath.Join(bound.state, "providers.json"), []byte(`{"providers":{},"models":{"em":{"provider":"gone"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if exit, errOut := bound.aimem([]string{model}, "embed", "--all"); exit != 1 || bound.look().Embeddings.State != "failed" || bound.look().Embeddings.Class != "not_configured" {
		t.Fatalf("a wrong binding on a first run: exit %d, %+v\n%s", exit, bound.look(), errOut)
	}
	// The model is taken away: the schedule then runs curate alone.
	h.curate()
	if v := h.look(); v.Embeddings.State != "off" || v.Mark != "ok" {
		t.Fatalf("after the model was removed: %+v", v)
	}
	// So does `aimem embed --all` by hand without a model, after a success.
	remember("another fact, unlike the first")
	if exit, errOut := h.aimem([]string{model}, "embed", "--all"); exit != 0 || h.look().Embeddings.State != "ok" {
		t.Fatalf("exit %d, %+v\n%s", exit, h.look().Embeddings, errOut)
	}
	if exit, _ := h.aimem([]string{"AIMEM_EMBED_MODEL="}, "embed", "--all"); exit != 1 || h.look().Embeddings.State != "off" || h.look().Mark != "ok" {
		t.Fatalf("without a model: exit %d, %+v", exit, h.look())
	}
}

// A run that is killed leaves the record as it was.
func TestAKilledRunWritesNothing(t *testing.T) {
	h := newHubRun(t, "store-one")
	h.curate("AIMEM_CURATE_INTERVAL=3600")
	before := h.raw()
	h.event("store-one")
	asked, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	var once sync.Once
	h.p.mu.Lock()
	h.p.block = func() { once.Do(func() { close(asked) }); <-release }
	h.p.mu.Unlock()
	home := t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperMain$")
	cmd.Dir = home
	cmd.Env = append(append(os.Environ(), "AIMEM_TEST_MAIN=1", "AIMEM_TEST_ARGS="+strings.Join([]string{"curate", "--backend", "openai", "--all"}, "\x1f"),
		"AIMEM_STATE_DIR="+h.state, "XDG_STATE_HOME="+h.state, "HOME="+home, "USERPROFILE="+home, "AIMEM_SOCKET="), h.env...)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-asked:
	case <-time.After(hangGuard):
		t.Error("the run asked no provider")
	}
	cmd.Process.Kill()
	cmd.Wait()
	if h.raw() != before {
		t.Fatalf("the record changed:\n%s\n%s", before, h.raw())
	}
	var r curation.Record
	if err := json.Unmarshal([]byte(before), &r); err != nil {
		t.Fatal(err)
	}
	ended, _ := time.Parse(time.RFC3339, r.Curate.EndedAt)
	if v := curation.Look(h.state, ended.Add(3*time.Hour+time.Second), ended.Add(-time.Hour)); !v.Runs.Overdue || v.Runs.State != "ok" || v.Mark != "failed" {
		t.Fatalf("three intervals later: %+v", v)
	}
}

// The interval as the schedule states it; a wrong one is said and left out.
func TestTheRunRecordsItsInterval(t *testing.T) {
	h := newHubRun(t)
	for _, c := range []struct {
		value string
		want  int64
		said  bool
	}{{"3600", 3600, false}, {"", 3600, false}, {"abc", 3600, true}, {"59", 3600, true}, {"7200", 7200, false}, {"0", 0, false}} {
		_, errOut := h.curate("AIMEM_CURATE_INTERVAL=" + c.value)
		if got := h.look().Runs.IntervalS; got != c.want || strings.Contains(errOut, "AIMEM_CURATE_INTERVAL wants") != c.said {
			t.Fatalf("%q: %d\n%s", c.value, got, errOut)
		}
	}
}

// A record that cannot be written is said, and the run ends as it would.
func TestARunWhoseRecordCannotBeWritten(t *testing.T) {
	h := newHubRun(t, "store-one")
	if err := os.Mkdir(curation.Path(h.state), 0o700); err != nil {
		t.Fatal(err)
	}
	exit, errOut := h.curate()
	if exit != 0 || !strings.Contains(errOut, "is not recorded for the health view") {
		t.Fatalf("exit %d\n%s", exit, errOut)
	}
}
