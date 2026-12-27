package main

// A call that changes who holds a hub name, and whose answer the local
// service no longer waits for: the hub carries it out before the service gave
// up, or not at all, whatever came after it.

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"aimem/internal/procid/procidtest"
)

// lateCalls is a formerWorld whose hub gives no answer to one call of w1.
type lateCalls struct {
	*formerWorld
	take    atomic.Pointer[string] // the next call of w1 with this suffix has no answer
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
			if call == nil || !strings.HasSuffix(r.URL.Path, "/names/w1/"+*call) || !l.take.CompareAndSwap(call, nil) {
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
// end holds the name, gets its message, and is told nothing else.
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
				route := "claim"
				switch c.call {
				case "take-over":
					l.start("S0")
				case "release":
					l.start("S1")
					route = "release"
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
					if c.call == "release" && c.then == newer && at == last {
						want = http.StatusForbidden // not the holder: refused before anything is changed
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
