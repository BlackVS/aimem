package main

// A call that changes who holds a hub name, and whose answer the local
// service no longer waits for: the hub carries a claim out before the service
// gave up, or not at all, whatever came after it. A release is carried out.

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"aimem/internal/msgstore"
	"aimem/internal/procid/procidtest"
	"aimem/internal/server"
	"aimem/internal/store"
)

// lateCalls is a formerWorld whose hub gives no answer to one call of w1.
type lateCalls struct {
	*formerWorld
	take    atomic.Pointer[string] // the next call with this end of its path has no answer
	carried bool                   // the hub carries it out before its caller gives up
	aside   func() int             // the hub comes to it after that; the answer's code
}

// bodyRead is a request body that says when it is read.
type bodyRead struct {
	io.Reader
	read func()
}

func (b *bodyRead) Read(p []byte) (int, error) {
	b.read()
	return b.Reader.Read(p)
}

func newLateCalls(t *testing.T) *lateCalls {
	t.Helper()
	l := &lateCalls{}
	f := &formerWorld{t: t, hub: true, client: procidtest.Start(t, "claude")}
	f.g, f.m, f.other = startHubBehind(t, func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			call := l.take.Load()
			if call == nil || !strings.HasSuffix(r.URL.Path, *call) || !l.take.CompareAndSwap(call, nil) {
				h.ServeHTTP(w, r)
				return
			}
			raw, _ := io.ReadAll(r.Body)
			ctx, giveUp := context.WithCancel(context.WithoutCancel(r.Context()))
			kept := r.Clone(ctx)
			run := func(read func()) int {
				kept.Body = io.NopCloser(&bodyRead{bytes.NewReader(raw), read})
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, kept)
				return rec.Code
			}
			if l.carried {
				if code := run(func() {}); code != http.StatusOK {
					t.Errorf("the call carried out in time: %d", code)
				}
			}
			// The credential is checked while the caller waits; the connection
			// has ended when the call comes to the store.
			l.aside = func() int { return run(giveUp) }
			panic(http.ErrAbortHandler) // the caller has no answer
		})
	})
	f.w = f.m.w
	armWait(t, time.Millisecond)
	f.runs(f.client.Process)
	l.formerWorld = f
	return l
}

// hubHolder is the session that holds w1 by the hub's own answer.
func (l *lateCalls) hubHolder() string {
	l.t.Helper()
	req, err := http.NewRequest(http.MethodGet, l.g.ts.URL+"/v1/hub/names/w1", nil)
	if err != nil {
		l.t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+l.g.alice)
	resp, err := l.g.ts.Client().Do(req)
	if err != nil {
		l.t.Fatal(err)
	}
	defer resp.Body.Close()
	var n struct {
		Holder string `json:"holder"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&n); err != nil || resp.StatusCode != http.StatusOK {
		l.t.Fatal(resp.StatusCode, err)
	}
	return n.Holder
}

// Each call that changes the holder, each thing that can come after it, and
// each time at which the hub can come to it: the session that is there in the
// end holds the name, gets its message, and is told nothing else. The one
// exception is a release that the hub comes to after the same session claimed
// again: it frees the name until the session's next start.
func TestACallTheServiceGaveUpOn(t *testing.T) {
	const (
		again = "the session claims again"
		ends  = "the session ends"
		newer = "a newer session claims"

		carried = "carried out, its answer lost"
		first   = "reached before what follows"
		last    = "reached after what follows"
	)
	for _, c := range []struct{ call, then string }{
		{"claim", again}, {"claim", ends}, {"claim", newer},
		{"take-over", again}, {"take-over", ends}, {"take-over", newer},
		{"release", again}, {"release", newer},
	} {
		for _, when := range []string{carried, first, last} {
			t.Run(c.call+", "+c.then+", "+when, func(t *testing.T) {
				l := newLateCalls(t)
				l.carried = when == carried
				route := "/names/w1/claim"
				switch c.call {
				case "take-over":
					l.start("S0")
				case "release":
					l.start("S1")
					route = "/names/w1/release"
				}
				l.take.Store(&route)
				if c.call == "release" {
					l.end("S1")
				} else {
					l.start("S1")
				}
				if l.aside == nil {
					t.Fatal("the call never came")
				}
				reach := func(at string) {
					if when != at {
						return
					}
					want := http.StatusServiceUnavailable
					if c.call == "release" {
						want = http.StatusOK
						if c.then == newer && at == last {
							want = http.StatusForbidden // not the holder
						}
					}
					if code := l.aside(); code != want {
						t.Fatalf("the hub's answer to a caller that is gone: %d, want %d", code, want)
					}
				}
				reach(first)
				session, told := "S1", ""
				switch {
				case c.then == ends:
					l.end("S1")
					reach(last)
					session = "S2"
					told = l.start("S2")
				case c.then == newer:
					session = "S2"
					told = l.start("S2")
					reach(last)
				case c.call == "release":
					told = l.start("S1")
					reach(last)
				default:
					told = l.prompt("S1")
					reach(last)
				}
				if c.call == "release" && c.then == again && when == last {
					if holder := l.hubHolder(); holder != "" {
						t.Fatalf("%s holds the name", holder)
					}
					if out := l.prompt("S1"); !strings.Contains(out, "this session no longer holds hub:w1; the next session start claims it") {
						t.Fatalf("%q", out)
					}
					told = l.start("S1")
				}
				if holder := l.hubHolder(); holder != session {
					t.Fatalf("%s holds the name, want %s", holder, session)
				}
				text := l.mail()
				out := l.prompt(session)
				if !strings.Contains(out, text) {
					t.Fatalf("the message did not come: %q", out)
				}
				for _, line := range []string{"no longer holds", "held by another session"} {
					if strings.Contains(told+out, line) {
						t.Fatalf("%s is told %q: %q", session, line, told+out)
					}
				}
			})
		}
	}
}

// elsewhere is a checkout on another machine bound to w1 with the same key.
func (l *lateCalls) elsewhere() func(event, session string) string {
	l.t.Helper()
	b, err := msgstore.FindHubBinding(l.w.root, l.w.checkout)
	if err != nil {
		l.t.Fatal(err)
	}
	root := l.g.otherRoot(l.t).root
	reg, err := store.NewRegistry(root)
	if err != nil {
		l.t.Fatal(err)
	}
	log := slog.New(slog.DiscardHandler)
	srv := server.New(reg, log).WithHubChannel(newTestHubChannel(root, log))
	l.t.Cleanup(func() { srv.Close(); reg.Close() })
	call := handlerCall(srv.LocalHandler())
	w := &namesWorld{t: l.t, root: root, checkout: l.t.TempDir(), env: map[string]string{}, client: l.w.client}
	w.env["CLAUDE_PROJECT_DIR"] = w.checkout
	var out bytes.Buffer
	if err := runNames([]string{"bind", "hub:w1", "--key-file", b.KeyFile}, namesEnv{call: call, root: root, dir: w.checkout, getenv: func(string) string { return "" }, out: &out}); err != nil {
		l.t.Fatalf("bind: %v %s", err, out.String())
	}
	return func(event, session string) string {
		return w.hookCall(call, event, session, map[string]any{"source": "startup", "cwd": w.checkout})
	}
}

// A session on another machine starts after a call was given up and the
// session here has ended: what it finds, by the time the hub came to the call.
func TestAnotherMachineAfterACallGivenUp(t *testing.T) {
	for _, c := range []struct {
		call string
		when string // the hub comes to the call before or after the session's end
		gets bool
	}{
		{"claim", "before", true},
		{"claim", "after", true},
		{"take-over", "before", false}, // S0 never gave the name up
		{"take-over", "after", false},
		{"release", "after", true},
	} {
		t.Run(c.call+", reached "+c.when+" the end", func(t *testing.T) {
			l := newLateCalls(t)
			route := "/names/w1/claim"
			switch c.call {
			case "take-over":
				l.start("S0")
			case "release":
				l.start("S1")
				route = "/names/w1/release"
			}
			l.take.Store(&route)
			if c.call != "release" {
				l.start("S1")
			}
			if c.when == "before" {
				l.aside()
			}
			l.end("S1")
			if c.when == "after" {
				l.aside()
			}
			text := l.mail()
			out := l.elsewhere()("SessionStart", "S3")
			if got := strings.Contains(out, text); got != c.gets || got != (l.hubHolder() == "S3") || got == strings.Contains(out, "is held by another session") {
				t.Fatalf("the message came: %v; %s holds the name; %q", got, l.hubHolder(), out)
			}
		})
	}
}

// A session on another machine claims while a claim here was given up: the
// name is its own, as if the claim here had never been sent.
func TestAnotherMachineClaimsAfterADroppedClaim(t *testing.T) {
	l := newLateCalls(t)
	route := "/names/w1/claim"
	l.take.Store(&route)
	l.start("S1")
	l.aside()
	text := l.mail()
	if out := l.elsewhere()("SessionStart", "S3"); !strings.Contains(out, text) || l.hubHolder() != "S3" {
		t.Fatalf("%s holds the name; %q", l.hubHolder(), out)
	}
	if out := l.prompt("S1"); !strings.Contains(out, "is held by another session") || l.hubHolder() != "S3" {
		t.Fatalf("%s holds the name; %q", l.hubHolder(), out)
	}
}

// A fetch that was given up, and its session ends: the next session here gets
// the message once. The end keeps the claim for the fetch's repeat, so a
// session on another machine is refused, as before.
func TestAFetchGivenUpAndTheSessionEnds(t *testing.T) {
	for _, when := range []string{"before", "after"} {
		for _, next := range []string{"here", "on another machine"} {
			t.Run("reached "+when+" the end, the next session "+next, func(t *testing.T) {
				l := newLateCalls(t)
				l.start("S1")
				text := l.mail()
				route := fetchPathForTest
				l.take.Store(&route)
				if out := l.prompt("S1"); l.aside == nil || strings.Contains(out, text) {
					t.Fatalf("%q", out)
				}
				if when == "before" {
					l.aside()
				}
				l.end("S1")
				if when == "after" {
					l.aside()
				}
				if next == "on another machine" {
					if out := l.elsewhere()("SessionStart", "S3"); !strings.Contains(out, "is held by another session") || l.hubHolder() != "S1" {
						t.Fatalf("%s holds the name; %q", l.hubHolder(), out)
					}
				}
				if out := l.start("S2") + l.prompt("S2") + l.stop("S2"); strings.Count(out, text) != 1 || l.hubHolder() != "S2" {
					t.Fatalf("%s holds the name; %q", l.hubHolder(), out)
				}
			})
		}
	}
}
