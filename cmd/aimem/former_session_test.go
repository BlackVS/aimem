package main

// A name left with a session that its own client has left: one test for
// each row of the task's table and each ordering, for a local and a hub name.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"aimem/internal/hubchan"
	"aimem/internal/msgstore"
	"aimem/internal/procid"
	"aimem/internal/procid/procidtest"
	"aimem/internal/waitstate"
)

// formerWorld is one name, local:b or hub:w1, and the sessions of one
// checkout that want it.
type formerWorld struct {
	t      *testing.T
	hub    bool
	w      *namesWorld
	g      *hubNamesRig
	m      *machine // the hub name's machine
	other  *machine
	client *procidtest.Client
	sent   int
	drop   atomic.Bool // the hub's next fetch is committed and its answer lost
}

func newFormerWorld(t *testing.T, hub bool) *formerWorld {
	t.Helper()
	f := &formerWorld{t: t, hub: hub, client: procidtest.Start(t, "claude")}
	if hub {
		f.g, f.m, f.other = startHubBehind(t, func(h http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == fetchPathForTest && f.drop.CompareAndSwap(true, false) {
					h.ServeHTTP(httptest.NewRecorder(), r)
					http.Error(w, "lost", http.StatusBadGateway)
					return
				}
				h.ServeHTTP(w, r)
			})
		})
		f.w = f.m.w
	} else {
		f.w = startWorld(t)
	}
	armWait(t, time.Millisecond) // no start of these tests arms a waiter
	f.runs(f.client.Process)
	return f
}

// runs makes the hooks that follow run under p, or under no client that can
// be found when p is the zero process.
func (f *formerWorld) runs(p procid.Process) {
	f.w.client = func() (procid.Process, bool) { return p, p.PID > 0 }
}

func (f *formerWorld) call() operatorCall {
	if f.hub {
		return f.m.call
	}
	return namesSocket
}

func (f *formerWorld) hook(event, session string) string {
	f.t.Helper()
	return f.w.hookCall(f.call(), event, session, map[string]any{"source": "resume", "reason": "resume", "cwd": f.w.checkout})
}

func (f *formerWorld) start(session string) string  { return f.hook("SessionStart", session) }
func (f *formerWorld) prompt(session string) string { return f.hook("UserPromptSubmit", session) }
func (f *formerWorld) stop(session string) string   { return f.hook("Stop", session) }
func (f *formerWorld) end(session string)           { f.hook("SessionEnd", session) }

// holder is the session the name's claim records.
func (f *formerWorld) holder() string {
	f.t.Helper()
	if f.hub {
		b, err := msgstore.FindHubBinding(f.w.root, f.w.checkout)
		if err != nil || b == nil {
			f.t.Fatalf("no binding: %v", err)
		}
		// The claim file's holder has to be the hub's own too.
		h := hubchan.LocalHolder(f.w.root, *b)
		show := f.g.adminOK(f.t, "show", "w1")
		if _, claim, held := strings.Cut(show, "claim:"); h != "" && (!held || !strings.Contains(claim, "session "+h)) {
			f.t.Fatalf("the file says %s, the hub:\n%s", h, show)
		}
		return h
	}
	n, found, ok := nameRecord(deliverEnv{call: namesSocket}, "b")
	if !ok || !found {
		f.t.Fatal("no record of b")
	}
	return n.Holder
}

func (f *formerWorld) holds(want string) {
	f.t.Helper()
	if got := f.holder(); got != want {
		f.t.Fatalf("the holder is %q, want %q", got, want)
	}
}

// mail sends the name a message that may wake it, and gives its text.
func (f *formerWorld) mail() string {
	f.t.Helper()
	f.sent++
	text := fmt.Sprintf("message %d.", f.sent)
	if f.hub {
		f.other.send(f.t, "so", map[string]any{"to": []string{"hub:w1"}, "subject": "q", "text": text, "important": true, "idempotency_key": text})
	} else {
		f.w.mail(true, text)
	}
	return text
}

func (f *formerWorld) waiter(session string) waiterEnv {
	if f.hub {
		return f.m.waiter(session, nil)
	}
	return f.w.waiter("Stop", session, nil)
}

func eachName(t *testing.T, run func(t *testing.T, hub bool)) {
	for _, hub := range []bool{false, true} {
		t.Run(map[bool]string{false: "local", true: "hub"}[hub], func(t *testing.T) { run(t, hub) })
	}
}

// The orderings: who holds the name after each event. local differs from
// the hub name only where a turn's end claims a hub name nobody holds, as
// before this rule.
func TestFormerSessionOrderings(t *testing.T) {
	type step struct{ event, session, holds, hubHolds string }
	for _, c := range []struct {
		name  string
		steps []step
	}{
		{"the end is lost", []step{{"start", "S1", "S1", ""}, {"start", "S2", "S2", ""}, {"prompt", "S2", "S2", ""}, {"stop", "S2", "S2", ""}}},
		{"the end comes late", []step{{"start", "S1", "S1", ""}, {"start", "S2", "S2", ""}, {"end", "S1", "S2", ""}, {"prompt", "S2", "S2", ""}}},
		{"the former start comes late", []step{{"start", "S1", "S1", ""}, {"start", "S2", "S2", ""}, {"start", "S1", "S1", ""}, {"stop", "S2", "S1", ""}, {"prompt", "S2", "S2", ""}, {"stop", "S1", "S2", ""}}},
		{"the former start and its end come late", []step{{"start", "S2", "S2", ""}, {"start", "S1", "S1", ""}, {"end", "S1", "-", ""}, {"prompt", "S2", "S2", ""}}},
		{"the former start and its end come late, a turn ends first", []step{{"start", "S2", "S2", ""}, {"start", "S1", "S1", ""}, {"end", "S1", "-", ""}, {"stop", "S2", "-", "S2"}, {"prompt", "S2", "S2", ""}}},
		{"the new start is lost", []step{{"start", "S1", "S1", ""}, {"end", "S1", "-", ""}, {"prompt", "S2", "S2", ""}}},
		{"both the end and the new start are lost", []step{{"start", "S1", "S1", ""}, {"prompt", "S2", "S2", ""}}},
		{"back to the former session, each end lost", []step{{"start", "S1", "S1", ""}, {"start", "S2", "S2", ""}, {"start", "S1", "S1", ""}, {"prompt", "S1", "S1", ""}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			eachName(t, func(t *testing.T, hub bool) {
				f := newFormerWorld(t, hub)
				text, given := f.mail(), 0
				for _, s := range c.steps {
					out := map[string]func(string) string{"start": f.start, "prompt": f.prompt, "stop": f.stop,
						"end": func(s string) string { f.end(s); return "" }}[s.event](s.session)
					given += strings.Count(out, "| "+text)
					want := s.holds
					if hub && s.hubHolds != "" {
						want = s.hubHolds
					}
					if got := f.holder(); got != strings.Trim(want, "-") {
						t.Fatalf("after the %s of %s the holder is %q, want %q; it said %q", s.event, s.session, got, want, out)
					}
				}
				if given != 1 {
					t.Fatalf("the message was given %d times", given)
				}
			})
		})
	}
}

// The claim that moved is recorded with both sessions, a refused one of a
// prompt is not, and the MCP server that still has the former id acts as the
// session the client runs now.
func TestFormerSessionRecordAndTools(t *testing.T) {
	eachName(t, func(t *testing.T, hub bool) {
		f := newFormerWorld(t, hub)
		f.start("S1")
		f.start("S2")
		var code int
		var data []byte
		if hub {
			code, data, _ = f.m.call(http.MethodPost, "/v1/hub-channel/holder", map[string]any{"checkout": f.w.checkout, "pid": f.client.Process.PID, "start": f.client.Process.Start})
		} else {
			code, data, _ = namesSocket(http.MethodGet, namePath("b", "/holder")+fmt.Sprintf("?session=S1&pid=%d&start=%s", f.client.Process.PID, url.QueryEscape(f.client.Process.Start)), nil)
		}
		if code != http.StatusOK || !strings.Contains(string(data), `"S2"`) {
			t.Fatalf("the holder in this client: %d %s", code, data)
		}
		if !hub {
			show := f.w.ok("show", "b")
			if !strings.HasSuffix(f.w.history("b"), "claimed,replaced") || !strings.Contains(show, "session S2 replaces session S1, which the same client process ") {
				t.Fatalf("show:\n%s", show)
			}
		}
	})
}

// The cells that stay refused, and the free name of another client: what a
// start, a prompt and a turn's end do and say, and what the views show.
func TestFormerSessionRefusedCells(t *testing.T) {
	const localHeld, hubHeld = "the name local:b is held by another session", "hub:w1 is held by another session"
	for _, c := range []struct {
		name          string
		holder, asker string // the process: claude, claude2, node or none
	}{
		{"another process, alive", "claude2", "claude"},
		{"no process recorded for the holder", "none", "claude"},
		{"no process found for the asker", "claude", "none"},
		{"a client that runs as node", "node", "node"},
	} {
		t.Run(c.name, func(t *testing.T) {
			eachName(t, func(t *testing.T, hub bool) {
				f := newFormerWorld(t, hub)
				procs := map[string]procid.Process{"claude": f.client.Process, "none": {}}
				for _, n := range []string{c.holder, c.asker} {
					if _, ok := procs[n]; !ok {
						procs[n] = procidtest.Start(t, strings.TrimRight(n, "2")).Process
					}
				}
				f.runs(procs[c.holder])
				f.start("S1")
				f.holds("S1")
				f.runs(procs[c.asker])
				text := f.mail()
				held := map[bool]string{false: localHeld, true: hubHeld}[hub]
				for range 2 {
					if out := f.start("S2"); !strings.Contains(out, held) || strings.Contains(out, text) {
						t.Fatalf("the start: %q", out)
					}
					f.holds("S1")
					// A hub name's prompt says nothing: the start's line did.
					if out := f.prompt("S2"); hub && out != "" || !hub && !strings.Contains(out, localHeld) {
						t.Fatalf("the prompt: %q", out)
					}
					if out := f.stop("S2"); out != "" {
						t.Fatalf("the turn's end: %q", out)
					}
					f.holds("S1")
				}
				if !hub && strings.Count(f.w.history("b"), "claim_refused") != 2 {
					t.Fatalf("only the two starts are recorded as refused: %s", f.w.history("b"))
				}
				ch := armed(f.waiter("S2"))
				if hub {
					f.m.asking(t, "w1", "the session that waits here holds no claim of hub:w1; its next start claims it or says why")
					runWaiter(f.w.waiter("SessionEnd", "S2", nil))
				}
				if answer(t, ch) {
					t.Fatal("a session without the name was woken")
				}
				if !hub && !strings.Contains(f.w.claimLine("b"), "since ") {
					t.Fatalf("the list: %s", f.w.claimLine("b"))
				}
				if f.runs(procs[c.holder]); !strings.Contains(f.prompt("S1"), text) {
					t.Fatal("the holder did not get its message")
				}
				// What the guide tells the person to do works in each state.
				f.runs(procs[c.asker])
				text = f.mail()
				if hub {
					f.g.ownerOK(t, "key", "w1")
					if out := f.start("S2"); !strings.Contains(out, text) {
						t.Fatalf("the start after the new key: %q", out)
					}
				} else {
					f.w.ok("claim", "b", "--session", "S2", "--take-over")
					if out := f.prompt("S2"); !strings.Contains(out, text) {
						t.Fatalf("the prompt after the take-over: %q", out)
					}
				}
				f.holds("S2")
			})
		})
	}
}

// A free name whose last session ran in another client, or that no session
// has held, is not claimed by a prompt of a local name; a hub name's is, as
// before.
func TestFormerSessionFreeNameOfOthers(t *testing.T) {
	for _, held := range []bool{true, false} {
		t.Run(map[bool]string{true: "released by another client", false: "never held"}[held], func(t *testing.T) {
			eachName(t, func(t *testing.T, hub bool) {
				f := newFormerWorld(t, hub)
				if held {
					f.runs(procidtest.Start(t, "claude").Process)
					f.start("S1")
					f.end("S1")
					f.runs(f.client.Process)
				}
				out := f.prompt("S2")
				if hub {
					f.holds("S2")
					return
				}
				f.holds("")
				if !strings.Contains(out, "is not claimed by this session; a session start claims it or says why") {
					t.Fatalf("the prompt: %q", out)
				}
				f.start("S2")
				f.holds("S2")
			})
		})
	}
}

// An operator's command and a person's take-over are not undone by a
// session of the same client.
func TestFormerSessionAfterACommand(t *testing.T) {
	f := newFormerWorld(t, false)
	f.start("S1")
	f.w.ok("claim", "b", "--session", "S9", "--take-over")
	f.start("S2")
	f.prompt("S2")
	f.holds("S9")
	f.end("S9") // releases, with no process on record
	f.prompt("S2")
	f.holds("")
	f.start("S1")
	f.w.ok("disable", "b")
	refused := strings.Count(f.w.history("b"), "claim_refused")
	f.prompt("S2")
	f.prompt("S2")
	if n := strings.Count(f.w.history("b"), "claim_refused"); n != refused {
		t.Fatalf("the prompts were recorded: %s", f.w.history("b"))
	}
	f.w.ok("enable", "b")
	f.prompt("S2")
	f.holds("")
}

// The prompt that takes the name back gives what waits, itself.
func TestFormerSessionPromptGives(t *testing.T) {
	eachName(t, func(t *testing.T, hub bool) {
		f := newFormerWorld(t, hub)
		f.start("S2")
		f.start("S1")
		text := f.mail()
		if out := f.prompt("S2"); strings.Count(out, "| "+text) != 1 {
			t.Fatalf("the prompt: %q", out)
		}
	})
}

// A message that comes before the late start of a session the client has
// left is seen exactly once, by the session the client runs: that start
// takes the name and gives nothing.
func TestFormerSessionMessageBeforeALateStart(t *testing.T) {
	eachName(t, func(t *testing.T, hub bool) {
		f := newFormerWorld(t, hub)
		f.start("S2")
		text := f.mail()
		if out := f.start("S1"); out != "" {
			t.Fatalf("the late start: %q", out)
		}
		f.holds("S1")
		if out := f.stop("S2"); out != "" {
			t.Fatalf("the turn's end: %q", out)
		}
		if out := f.prompt("S2"); strings.Count(out, "| "+text) != 1 {
			t.Fatalf("the prompt: %q", out)
		}
		if out := f.prompt("S2") + f.start("S2") + f.start("S1"); strings.Contains(out, text) {
			t.Fatalf("given again: %q", out)
		}
	})
}

// lostFetch sends the hub name a message that session's prompt fetches,
// marked read at the hub, with the answer lost.
func (f *formerWorld) lostFetch(session string) string {
	f.t.Helper()
	text := f.mail()
	f.drop.Store(true)
	if out := f.prompt(session); out != "" || f.drop.Load() {
		f.t.Fatalf("the prompt whose answer was lost: %q", out)
	}
	return text
}

// The late start of a session the client has left does not take the name
// over a fetch whose answer was lost: that message is marked read at the
// hub, and is seen exactly once, by the session the client runs.
func TestFormerSessionLateStartBesideALostFetch(t *testing.T) {
	f := newFormerWorld(t, true)
	f.start("S2")
	text := f.lostFetch("S2")
	for range 2 {
		if out := f.start("S1"); out != "" {
			t.Fatalf("the late start: %q", out)
		}
		f.holds("S2")
	}
	if out := f.prompt("S2"); strings.Count(out, "| "+text) != 1 {
		t.Fatalf("the prompt: %q", out)
	}
	if out := f.prompt("S2") + f.start("S2"); strings.Contains(out, text) {
		t.Fatalf("given again: %q", out)
	}
	f.start("S1") // no fetch is pending now: the start takes the name
	f.holds("S1")
}

// The new session's own start over the former session's lost fetch leaves
// the name too: its waiter wakes nobody, and its first prompt takes the name
// and gives that message; the one that came since comes at that turn's end.
// A prompt whose start was lost does the same.
func TestFormerSessionTakesOverALostFetch(t *testing.T) {
	for _, started := range []bool{true, false} {
		t.Run(map[bool]string{true: "after its start", false: "its start is lost"}[started], func(t *testing.T) {
			f := newFormerWorld(t, true)
			f.start("S1")
			first, second := f.lostFetch("S1"), ""
			if started {
				if out := f.start("S2"); out != "" {
					t.Fatalf("the start: %q", out)
				}
				f.holds("S1")
				ch := armed(f.waiter("S2"))
				f.m.asking(t, "w1", "the session that waits here holds no claim of hub:w1; its next start claims it or says why")
				second = f.mail() // comes while it waits
				runWaiter(f.w.waiter("SessionEnd", "S2", nil))
				if answer(t, ch) {
					t.Fatal("woken without the name")
				}
			}
			if second == "" {
				second = f.mail()
			}
			if out := f.prompt("S2"); strings.Count(out, "| "+first) != 1 || strings.Contains(out, second) {
				t.Fatalf("the prompt: %q", out)
			}
			f.holds("S2")
			if out := f.stop("S2"); strings.Count(out, "| "+second) != 1 || strings.Contains(out, first) {
				t.Fatalf("the turn's end: %q", out)
			}
			if out := f.prompt("S2"); strings.Contains(out, first) || strings.Contains(out, second) {
				t.Fatalf("given again: %q", out)
			}
		})
	}
}

// Every other start delivers as before: the holder's own, of each kind and
// after its own end, and one that finds the name free or its holder gone.
func TestFormerSessionOtherStartsDeliver(t *testing.T) {
	for _, c := range []struct {
		name, source string
		before       func(f *formerWorld)
	}{
		{"a compaction of the holder", "compact", func(f *formerWorld) { f.start("S2") }},
		{"a resume of the holder", "resume", func(f *formerWorld) { f.start("S2") }},
		{"a clear that keeps the id", "clear", func(f *formerWorld) { f.start("S2") }},
		{"a resume after its own end", "resume", func(f *formerWorld) { f.start("S2"); f.end("S2") }},
		{"a compaction after it took the name at a start", "compact", func(f *formerWorld) { f.start("S1"); f.start("S2") }},
		{"a compaction after it took the name at a prompt", "compact", func(f *formerWorld) { f.start("S1"); f.prompt("S2") }},
		{"a clear whose former session has ended", "clear", func(f *formerWorld) { f.start("S1"); f.end("S1") }},
		{"a first start", "startup", func(*formerWorld) {}},
	} {
		t.Run(c.name, func(t *testing.T) {
			eachName(t, func(t *testing.T, hub bool) {
				f := newFormerWorld(t, hub)
				c.before(f)
				text := f.mail()
				out := f.w.hookCall(f.call(), "SessionStart", "S2", map[string]any{"source": c.source, "cwd": f.w.checkout})
				if strings.Count(out, "| "+text) != 1 {
					t.Fatalf("the start: %q", out)
				}
				f.holds("S2")
			})
		})
	}
	t.Run("the holder's client is gone", func(t *testing.T) {
		eachName(t, func(t *testing.T, hub bool) {
			f := newFormerWorld(t, hub)
			former := procidtest.Start(t, "claude")
			f.runs(former.Process)
			f.start("S1")
			former.Stop()
			f.runs(f.client.Process)
			text := f.mail()
			if out := f.start("S2"); strings.Count(out, "| "+text) != 1 {
				t.Fatalf("the start: %q", out)
			}
		})
	})
}

// A prompt never replaces a holder whose client is gone; a start does.
func TestFormerSessionPromptBesideAGoneHolder(t *testing.T) {
	eachName(t, func(t *testing.T, hub bool) {
		f := newFormerWorld(t, hub)
		former := procidtest.Start(t, "claude")
		f.runs(former.Process)
		f.start("S1")
		former.Stop()
		f.runs(f.client.Process)
		text := f.mail()
		if out := f.prompt("S2"); strings.Contains(out, text) || hub != (out == "") {
			t.Fatalf("the prompt: %q", out)
		}
		f.holds("S1")
		if out := f.start("S2"); strings.Count(out, "| "+text) != 1 {
			t.Fatalf("the start: %q", out)
		}
	})
}

// The claim's answer to a start: only in_client true keeps the messages for
// the prompt. Any other value, no field (a service older than it) and an
// answer that cannot be read deliver as before.
func TestClaimAnswerInClientValues(t *testing.T) {
	for _, c := range []struct {
		answer string
		gives  bool
	}{
		{`{"name":"b","in_client":true}`, false},
		{`{"name":"b","in_client":false}`, true},
		{`{"name":"b","in_client":null}`, true},
		{`{"name":"b"}`, true},
		{`{"name":"b","in_client":"true"}`, true},
		{`{"name":"b","in_client":1}`, true},
		{`{"name":"b","in_client":[]}`, true},
		{`{"name":"b","in_client":{}}`, true},
		{`{"name":"b",`, true},
		{``, true},
	} {
		t.Run(c.answer, func(t *testing.T) {
			f := newFormerWorld(t, false)
			f.start("S1")
			text := f.mail()
			out := f.w.hookCall(func(method, path string, body any) (int, []byte, error) {
				code, data, err := namesSocket(method, path, body)
				if strings.HasSuffix(path, "/claim") && code == http.StatusOK {
					data = []byte(c.answer)
				}
				return code, data, err
			}, "SessionStart", "S2", nil)
			if strings.Contains(out, "| "+text) != c.gives {
				t.Fatalf("gives %v: %q", !c.gives, out)
			}
			f.holds("S2")
		})
	}
}

// The service sends in_client only for a claim that replaced a session of
// the same live client.
func TestClaimAnswerSaysInClient(t *testing.T) {
	f := newFormerWorld(t, false)
	claim := func(session string, more map[string]any) bool {
		body := map[string]any{"key": f.w.key("b"), "session": session, "pid": f.client.Process.PID}
		for k, v := range more {
			body[k] = v
		}
		code, data, err := namesSocket(http.MethodPost, namePath("b", "/claim"), body)
		if err != nil || code != http.StatusOK {
			t.Fatalf("%d %s %v", code, data, err)
		}
		return strings.Contains(string(data), `"in_client":true`)
	}
	for _, c := range []struct {
		name, session string
		more          map[string]any
		want          bool
	}{
		{"free", "S1", nil, false},
		{"the holder again", "S1", nil, false},
		{"another session", "S2", nil, true},
		{"a person's take-over", "S1", map[string]any{"take_over": true}, false},
		{"a prompt", "S2", map[string]any{"in_client": true}, true},
	} {
		if got := claim(c.session, c.more); got != c.want {
			t.Fatalf("%s: %v", c.name, got)
		}
	}
	if show := f.w.ok("show", "b"); strings.Contains(show, "in_client") {
		t.Fatalf("show:\n%s", show)
	}
}

// What such a start leaves, a wake announces.
func TestFormerSessionWokenAfterItsStart(t *testing.T) {
	eachName(t, func(t *testing.T, hub bool) {
		f := newFormerWorld(t, hub)
		f.start("S1")
		text := f.mail()
		if out := f.start("S2"); out != "" {
			t.Fatalf("the start: %q", out)
		}
		if !answer(t, armed(f.waiter("S2"))) {
			t.Fatal("the session was not woken")
		}
		if out := f.prompt("S2"); strings.Count(out, "| "+text) != 1 {
			t.Fatalf("the prompt: %q", out)
		}
	})
}

// The rule is Claude Code's: a name registered for another client is not
// moved, though both claims name one claude process.
func TestFormerSessionOfAnotherClientsName(t *testing.T) {
	f := newFormerWorld(t, false)
	f.w.ok("register", "c", "--client", "codex", "--role", "r")
	claim := func(session string, inClient bool) int {
		code, _, err := namesSocket(http.MethodPost, namePath("c", "/claim"), map[string]any{"key": f.w.key("c"), "session": session, "pid": f.client.Process.PID, "in_client": inClient})
		if err != nil {
			t.Fatal(err)
		}
		return code
	}
	if code := claim("S1", false); code != http.StatusOK {
		t.Fatalf("the first claim: %d", code)
	}
	if start, prompt := claim("S2", false), claim("S2", true); start != http.StatusConflict || prompt != http.StatusForbidden {
		t.Fatalf("a start %d, a prompt %d", start, prompt)
	}
}

// A service older than the field refuses it: the prompt says what it said
// before, and the hook asks once.
func TestFormerSessionWithAnOlderService(t *testing.T) {
	f := newFormerWorld(t, false)
	f.start("S1")
	asked := 0
	older := func(method, path string, body any) (int, []byte, error) {
		if b, ok := body.(map[string]any); ok && b["in_client"] != nil {
			asked++
			return http.StatusBadRequest, []byte(`{"error":"the request body is not valid: json: unknown field \"in_client\"","code":"invalid"}`), nil
		}
		return namesSocket(method, path, body)
	}
	if out := f.w.hookCall(older, "UserPromptSubmit", "S2", nil); !strings.Contains(out, "is held by another session") || asked != 1 {
		t.Fatalf("asked %d times: %q", asked, out)
	}
	f.holds("S1")
}

// The field's values, each at the claim route: only true is a prompt's
// claim, false and null are as no field, and no other kind is accepted.
func TestClaimInClientValues(t *testing.T) {
	for _, c := range []struct {
		value, takeOver string
		same            bool // the asker runs in the holder's client
		code            int
		holds           string
	}{
		{"true", "false", true, 200, "S2"},
		{"true", "false", false, 403, "S1"},
		{"true", "true", true, 400, "S1"},
		{"true", "true", false, 400, "S1"},
		{"false", "false", true, 200, "S2"},
		{"false", "false", false, 409, "S1"},
		{"false", "true", false, 200, "S2"},
		{"null", "false", true, 200, "S2"},
		{"null", "false", false, 409, "S1"},
		{`"true"`, "false", true, 400, "S1"},
		{"1", "false", true, 400, "S1"},
		{"[]", "false", true, 400, "S1"},
		{"{}", "false", true, 400, "S1"},
	} {
		t.Run(fmt.Sprintf("%s, take_over %s, same client %v", c.value, c.takeOver, c.same), func(t *testing.T) {
			f := newFormerWorld(t, false)
			f.start("S1")
			pid := f.client.Process.PID
			if !c.same {
				pid = procidtest.Start(t, "claude").Process.PID
			}
			body := json.RawMessage(fmt.Sprintf(`{"key":%q,"session":"S2","pid":%d,"take_over":%s,"in_client":%s}`, f.w.key("b"), pid, c.takeOver, c.value))
			code, data, err := namesSocket(http.MethodPost, namePath("b", "/claim"), body)
			if err != nil || code != c.code {
				t.Fatalf("%d %s %v, want %d", code, data, err, c.code)
			}
			f.holds(c.holds)
		})
	}
}

// S2's prompt while S1's late start is handled: either comes first, the
// message is given once, and S2's next prompt has the name.
func TestFormerSessionPromptBesideALateStart(t *testing.T) {
	eachName(t, func(t *testing.T, hub bool) {
		f := newFormerWorld(t, hub)
		f.start("S2")
		for range 4 { // the bound of a pair is four messages a minute
			text := f.mail()
			var outs [2]string
			var wg sync.WaitGroup
			wg.Add(2)
			go func() { defer wg.Done(); outs[0] = f.start("S1") }()
			go func() { defer wg.Done(); outs[1] = f.prompt("S2") }()
			wg.Wait()
			if h := f.holder(); h == "" {
				t.Fatal("nobody holds the name")
			}
			all := outs[0] + outs[1] + f.prompt("S2")
			f.holds("S2")
			if n := strings.Count(all, "| "+text); n != 1 {
				t.Fatalf("given %d times: %q", n, all)
			}
		}
	})
}

// S2's waiter armed while S1 holds the name for that gap wakes nobody; the
// one armed after S2's next turn wakes it.
func TestFormerSessionWaiterInTheGap(t *testing.T) {
	eachName(t, func(t *testing.T, hub bool) {
		f := newFormerWorld(t, hub)
		f.start("S2")
		f.start("S1")
		f.stop("S2")
		first := armed(f.waiter("S2"))
		if hub {
			f.m.asking(t, "w1", "holds no claim of hub:w1")
		} else if answer(t, first) {
			t.Fatal("woken without the name")
		}
		f.prompt("S2")
		f.holds("S2")
		f.stop("S2")
		second := armed(f.waiter("S2"))
		if hub {
			f.m.asking(t, "w1", openAtHub)
		} else {
			f.w.armedAt("S2", "")
			time.Sleep(testSettle)
		}
		f.mail()
		if hub {
			// The older request finishes and either of the two wakes, once.
			got := 0
			for range 2 {
				select {
				case v := <-first:
					first = nil
					if v {
						got++
					}
				case v := <-second:
					second = nil
					if v {
						got++
					}
				case <-time.After(hangGuard):
					t.Fatal("a waiter hangs")
				}
			}
			if got != 1 {
				t.Fatalf("woken %d times", got)
			}
		} else if !answer(t, second) {
			t.Fatal("the session was not woken")
		}
	})
}

// A turn's end's waiter whose hook ran only after its session had ended
// leaves, for a claim that was released and for one that was not; the
// session its client runs next is not touched.
func TestStopWaiterArmedAfterTheEnd(t *testing.T) {
	for _, released := range []bool{true, false} {
		t.Run(map[bool]string{true: "released", false: "the release is lost"}[released], func(t *testing.T) {
			eachName(t, func(t *testing.T, hub bool) {
				f := newFormerWorld(t, hub)
				f.start("S1")
				f.prompt("S1")
				f.stop("S1")
				runWaiter(f.w.waiter("SessionEnd", "S1", nil))
				if released {
					f.end("S1")
				}
				if answer(t, armed(f.waiter("S1"))) {
					t.Fatal("an ended session was woken")
				}
			})
		})
	}
}

// A turn's end marks its turn before it asks anything, with either hook
// writing first, so its waiter stays.
func TestStopMarksTheTurn(t *testing.T) {
	for _, first := range []string{"delivery", "waiter"} {
		t.Run("the "+first+" first", func(t *testing.T) {
			eachName(t, func(t *testing.T, hub bool) {
				f := newFormerWorld(t, hub)
				f.start("S1")
				waitstate.Remove(f.w.root, "S1", hangGuard) // no mark of an earlier point
				var ch <-chan bool
				var settled atomic.Bool
				began := time.Now()
				arm := func() {
					env := f.waiter("S1")
					env.tick = time.Millisecond
					env.now = func() time.Time { // no settle passes before the delivery's mark
						if settled.Load() {
							return time.Now()
						}
						return began
					}
					ch = armed(env)
					f.w.armedAt("S1", "")
					time.Sleep(100 * time.Millisecond) // many looks at the file
				}
				if first == "waiter" {
					arm()
				}
				marked := false
				f.w.hookCall(func(method, path string, body any) (int, []byte, error) {
					if s, ok, err := waitstate.Read(f.w.root, "S1"); err == nil && ok && s.Turn == waitstate.Idle {
						marked = true
					} else if !marked {
						t.Errorf("%s was asked before the mark", path)
					}
					return f.call()(method, path, body)
				}, "Stop", "S1", map[string]any{"cwd": f.w.checkout})
				if first == "delivery" {
					arm()
				}
				settled.Store(true)
				time.Sleep(testSettle + 100*time.Millisecond) // looks past the settle
				f.mail()
				if !answer(t, ch) {
					t.Fatal("the session was not woken")
				}
			})
		})
	}
}

// A start's waiter whose own look at the mark was missed leaves at the next
// tick of its open request.
func TestWaiterWithoutAMarkLeavesTheOpenRequest(t *testing.T) {
	eachName(t, func(t *testing.T, hub bool) {
		f := newFormerWorld(t, hub)
		f.start("S1")
		asked := make(chan struct{})
		env := f.waiter("S1")
		var once sync.Once
		env.wait = func(ctx context.Context, body any) (int, []byte, error) {
			once.Do(func() { close(asked) })
			return untilCancelled(ctx, body)
		}
		env.waitHub = env.wait
		ch := armed(env)
		select {
		case <-asked:
		case <-time.After(hangGuard):
			t.Fatal("the waiter never asked")
		}
		if err := waitstate.Update(f.w.root, "S1", hangGuard, func(s *waitstate.State, _ bool) bool { s.Turn = ""; return true }); err != nil {
			t.Fatal(err)
		}
		if answer(t, ch) {
			t.Fatal("woken")
		}
	})
}
