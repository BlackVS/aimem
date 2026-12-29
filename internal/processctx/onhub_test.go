package processctx

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"aimem/internal/adapter"
	"aimem/internal/hubtest"
	"aimem/internal/process"
)

// The requests of SetOnHub in their order. The credential's check is made
// for a directory's own credential only.
const (
	askCredential = "the credential's check"
	askIdentity   = "the identity"
	askSelection  = "the selection"
	askSet        = "the set"
)

// failingHub answers one request of the lookup with answer and the others
// as the fake hub does; asked is every request that came, in order. Its
// server keeps no connection open, so Go's client never sends one twice.
type failingHub struct {
	*fakeHub
	own    bool
	fail   string
	answer http.HandlerFunc
	asked  []string
}

func (h *failingHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ask := askSelection
	switch {
	case r.URL.Path == "/v1/access/identity" && h.own && len(h.asked) == 0:
		ask = askCredential
	case r.URL.Path == "/v1/access/identity":
		ask = askIdentity
	case strings.HasSuffix(r.URL.Path, "/process/set"):
		ask = askSet
	}
	h.asked = append(h.asked, ask)
	if ask == h.fail {
		h.answer(w, r)
		return
	}
	h.fakeHub.ServeHTTP(w, r)
}

func status(code int) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(code)
		w.Write([]byte(`{"error":"said so"}`))
	}
}

func answer(text string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte(text)) }
}

func stateFiles(t *testing.T, root string) map[string]string {
	t.Helper()
	all := map[string]string{}
	if err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		raw, err := os.ReadFile(p)
		all[p] = string(raw)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return all
}

// onHub is a machine with two hubs, a directory bound to the first, its
// default, and the process of handbook selected on both.
type onHub struct {
	dir, root   string
	hub, second *failingHub
	servers     map[string]*httptest.Server
	ref         process.Ref
	set         *process.Bundle
}

func newOnHub(t *testing.T, own, copied bool, handbook string) *onHub {
	t.Helper()
	noGit(t)
	set := bundle(handbook)
	ref := selection
	ref.Digest = set.Digest()
	w := &onHub{ref: ref, set: set, servers: map[string]*httptest.Server{}}
	for _, h := range []**failingHub{&w.hub, &w.second} {
		*h = &failingHub{fakeHub: &fakeHub{}, own: own}
		(*h).change(func(h *fakeHub) { ready(h); h.ref, h.set = &w.ref, set })
	}
	w.dir, w.root, w.servers["hub"] = checkout(t, w.hub.fakeHub, own)
	w.servers["second"] = hubtest.NewServer(w.second)
	t.Cleanup(w.servers["second"].Close)
	hubs := map[string]*adapter.HubConfig{}
	for name, ts := range w.servers {
		hubs[name] = &adapter.HubConfig{URL: ts.URL, Pin: hubtest.Pin(ts), Token: "token-" + name}
	}
	if err := adapter.SaveHubs(w.root, hubs, "hub"); err != nil {
		t.Fatal(err)
	}
	if copied { // as a session leaves it: the kept selection and the set
		if r := Load(w.dir, w.root, ""); r.State != Ready && r.State != TooLarge {
			t.Fatalf("%+v", r)
		}
		if len(stateFiles(t, filepath.Join(w.root, "process"))) < 2 {
			t.Fatal("no copy")
		}
	}
	w.servers["hub"].Config.Handler = w.hub
	for _, ts := range w.servers {
		ts.Config.SetKeepAlivesEnabled(false)
	}
	for _, h := range []*failingHub{w.hub, w.second} {
		h.change(func(h *fakeHub) { h.bearers = nil })
	}
	return w
}

// asks runs the lookup on the hub asked for and proves that it wrote nothing
// under the state root and asked no other hub.
func (w *onHub) asks(t *testing.T, name string) (*process.Set, error) {
	t.Helper()
	asked, other := w.hub, w.second
	if name == "second" {
		asked, other = other, asked
	}
	asked.asked, other.asked = nil, nil
	before := stateFiles(t, w.root)
	set, err := SetOnHub(w.dir, w.root, "alpha", name)
	if after := stateFiles(t, w.root); !maps.Equal(before, after) {
		t.Fatalf("the state root changed:\n%v\nwas\n%v", after, before)
	}
	if len(other.asked) != 0 {
		t.Fatalf("the hub that was not asked for got %v", other.asked)
	}
	if (set == nil) != (err != nil) {
		t.Fatalf("set %v, error %v", set != nil, err)
	}
	return set, err
}

// Each request crossed with each answer that is not the accepted one, with
// either credential, with and without a copy on this machine: refused at
// that request, and nothing after it is asked.
func TestSetOnHubRefusesEveryOtherAnswer(t *testing.T) {
	const retry = "retry when the hub is reachable"
	unread := map[string]string{askSet: "cannot read project alpha's process set: "}
	// The hub's own answer to the request and then a fault.
	var w *onHub
	bounds := map[string]int{askCredential: 16384, askIdentity: maxAnswer, askSelection: maxAnswer, askSet: setBodyMax}
	valid := func(after func(rw http.ResponseWriter, body string)) http.HandlerFunc {
		return func(rw http.ResponseWriter, r *http.Request) {
			rec := httptest.NewRecorder()
			w.hub.fakeHub.ServeHTTP(rec, r)
			body := strings.TrimSpace(rec.Body.String())
			if rec.Code != http.StatusOK || !json.Valid([]byte(body)) {
				t.Errorf("no valid answer to put the fault after: %d %s", rec.Code, body)
			}
			after(rw, body)
		}
	}
	type cell struct {
		answer http.HandlerFunc
		want   string // in the refusal, for each request but those of only
		only   map[string]string
	}
	answers := map[string]cell{
		"401":                {answer: status(401), want: "refused"},
		"403":                {answer: status(403), want: "refused"},
		"404":                {answer: status(404), want: "the hub knows no project alpha", only: map[string]string{askSelection: "no process is selected", askSet: "the hub serves no stored set for project alpha's selection"}},
		"500":                {answer: status(500), want: retry, only: unread},
		"503":                {answer: status(503), want: retry, only: unread},
		"304, not asked for": {answer: status(304), want: retry, only: unread},
		"204, no content":    {answer: status(204), want: retry, only: unread},
		"no answer":          {answer: func(w http.ResponseWriter, _ *http.Request) { dropConn(w) }, want: retry, only: unread},
		"no JSON":            {answer: answer("<html>"), want: retry, only: unread},
		"its answer, cut one byte short": {answer: valid(func(w http.ResponseWriter, body string) {
			w.Header().Set("Content-Length", strconv.Itoa(len(body)+1))
			w.Write([]byte(body))
		}), want: retry, only: unread},
		"its answer, blanks over the bound": {answer: valid(func(rw http.ResponseWriter, body string) {
			rw.Write([]byte(body + strings.Repeat(" ", bounds[w.hub.fail]+1-len(body))))
		}), want: retry, only: unread},
		"its answer, other text after it": {answer: valid(func(w http.ResponseWriter, body string) { w.Write([]byte(body + "<html>")) }), want: retry, only: map[string]string{askSet: unread[askSet], askIdentity: "the hub did not say", askSelection: "process selection"}},
		"an empty JSON object":            {answer: answer("{}"), want: retry, only: map[string]string{askCredential: "", askIdentity: "tasks are not enabled", askSelection: "no process is selected", askSet: unread[askSet]}},
	}
	for _, own := range []bool{false, true} {
		for _, copied := range []bool{false, true} {
			w = newOnHub(t, own, copied, "# Handbook\n\nx\n")
			order := []string{askIdentity, askSelection, askSet}
			if own {
				order = append([]string{askCredential}, order...)
			}
			for i, ask := range order {
				for name, c := range answers {
					want, special := c.only[ask]
					if !special {
						want = c.want
					}
					if want == "" {
						// The check of the credential reads no more than the
						// grant, which {} does not give.
						want = "task"
					}
					t.Run(fmt.Sprintf("own credential %v, copy %v, %s: %s", own, copied, ask, name), func(t *testing.T) {
						w.hub.fail, w.hub.answer = ask, c.answer
						_, err := w.asks(t, "hub")
						if err == nil {
							t.Fatal("not refused")
						}
						if !strings.Contains(err.Error(), want) {
							t.Fatalf("no %q in: %v", want, err)
						}
						if got := w.hub.asked; !slices.Equal(got, order[:i+1]) {
							t.Fatalf("asked %v", got)
						}
					})
				}
			}
			t.Run(fmt.Sprintf("own credential %v, copy %v, the hub is down", own, copied), func(t *testing.T) {
				w.servers["hub"].Close()
				if _, err := w.asks(t, "hub"); err == nil || !strings.Contains(err.Error(), retry) {
					t.Fatalf("%v", err)
				}
			})
		}
	}
}

// Answers with status 200 that are no set for the selection, and a project
// that has no process to give.
func TestSetOnHubRefusesAWrongSet(t *testing.T) {
	for _, copied := range []bool{false, true} {
		for name, c := range map[string]struct {
			change func(w *onHub, h *fakeHub)
			want   string
		}{
			"other files than the digest":  {func(w *onHub, h *fakeHub) { h.set, h.setDigest = bundle("# Another\n\ny\n"), w.ref.Digest }, "digest mismatch"},
			"another digest":               {func(_ *onHub, h *fakeHub) { h.setDigest = strings.Repeat("cd", 32) }, "not the selection's"},
			"cut short":                    {func(_ *onHub, h *fakeHub) { h.setCut = true }, "not a complete set"},
			"a selection without a digest": {func(w *onHub, h *fakeHub) { h.ref = &selection }, "predates stored sets"},
			"no selection":                 {func(_ *onHub, h *fakeHub) { h.ref = nil }, "no process is selected"},
			"tasks off":                    {func(_ *onHub, h *fakeHub) { h.tasksEnabled = false }, "tasks are not enabled for project alpha"},
			"a set that does not parse": {func(w *onHub, h *fakeHub) {
				bad := bundle("x")
				bad.Files["proc/ready.json"] = []byte("{")
				ref := w.ref
				ref.Digest = bad.Digest()
				h.ref, h.set = &ref, bad
			}, "does not parse"},
		} {
			t.Run(fmt.Sprintf("copy %v, %s", copied, name), func(t *testing.T) {
				w := newOnHub(t, false, copied, "# Handbook\n\nx\n")
				w.hub.change(func(h *fakeHub) { c.change(w, h) })
				if _, err := w.asks(t, "hub"); err == nil || !strings.Contains(err.Error(), c.want) {
					t.Fatalf("no %q in: %v", c.want, err)
				}
			})
		}
	}
}

// Every request accepted: the set is taken, whatever its size and whatever
// this machine has, from the hub asked for and with one credential.
func TestSetOnHubTakesTheHubsSet(t *testing.T) {
	for _, own := range []bool{false, true} {
		for _, copied := range []bool{false, true} {
			for _, size := range []int{10, MaxDeliveryBytes + 10} {
				t.Run(fmt.Sprintf("own credential %v, copy %v, %d bytes", own, copied, size), func(t *testing.T) {
					w := newOnHub(t, own, copied, "# Handbook\n\n"+strings.Repeat("word word\n", size/10))
					tmp := t.TempDir()
					for _, v := range []string{"TMPDIR", "TMP", "TEMP"} {
						t.Setenv(v, tmp)
					}
					if copied { // a newer process than the copy
						next := bundle("# Next\n\n" + strings.Repeat("word word\n", size/10))
						ref := w.ref
						ref.Digest = next.Digest()
						w.hub.change(func(h *fakeHub) { h.ref, h.set = &ref, next })
						w.set = next
					}
					set, err := w.asks(t, "hub")
					if err != nil {
						t.Fatal(err)
					}
					if set.Handbook != string(w.set.Files["proc/handbook.md"]) || set.Dir != "" || len(set.Templates) != 1 {
						t.Fatalf("%+v", set)
					}
					bearer := "Bearer token-hub"
					if own {
						bearer = "Bearer " + projectSecret
					}
					if got := w.hub.bearers; len(got) != 1 || !got[bearer] {
						t.Fatalf("sent %v", got)
					}
					if w.hub.setIfNoneMatch != "" {
						t.Fatal("a conditional read")
					}
					if left, _ := os.ReadDir(tmp); len(left) != 0 {
						t.Fatalf("left in the temporary folder: %v", left)
					}
				})
			}
		}
	}
}

// Another hub than the directory's: with that hub's credential, and refused
// before anything is sent for a directory that has its own.
func TestSetOnHubOfAnotherHub(t *testing.T) {
	for _, bound := range []bool{false, true} {
		for _, own := range []bool{false, true} {
			w := newOnHub(t, own, true, "# Handbook\n\nx\n")
			if bound {
				raw, _ := os.ReadFile(filepath.Join(w.dir, ".aimem.json"))
				var file map[string]string
				if err := json.Unmarshal(raw, &file); err != nil {
					t.Fatal(err)
				}
				file["hub"] = "hub"
				raw, _ = json.Marshal(file)
				if err := os.WriteFile(filepath.Join(w.dir, ".aimem.json"), raw, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			set, err := w.asks(t, "second")
			if own {
				if err == nil || !strings.Contains(err.Error(), "never sent to another hub, here second") || len(w.second.asked) != 0 {
					t.Fatalf("%v, asked %v", err, w.second.asked)
				}
				continue
			}
			if err != nil || set == nil || len(w.second.bearers) != 1 || !w.second.bearers["Bearer token-second"] {
				t.Fatalf("%v, sent %v", err, w.second.bearers)
			}
		}
	}
}
