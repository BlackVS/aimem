package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"strings"
	"testing"
	"time"
)

// hookFrom runs a delivery hook that reads in.
func (w *namesWorld) hookFrom(in io.Reader) string {
	w.t.Helper()
	var out bytes.Buffer
	deadline := time.Now().Add(time.Hour)
	if err := hookWithin(w.t, deliverEnv{call: namesSocket, root: w.root, dir: w.checkout, getenv: func(k string) string { return w.env[k] },
		in: in, out: &out, deadline: deadline, releaseBy: deadline, client: w.client, host: w.host}); err != nil {
		w.t.Fatalf("deliver: %v", err)
	}
	return out.String()
}

// heldOpen is a pipe with text in it, which the test keeps open to its end.
func heldOpen(t *testing.T, text string) (r, w *os.File) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { w.Close(); r.Close() })
	if _, err := w.WriteString(text); err != nil {
		t.Fatal(err)
	}
	return r, w
}

// readsPast calls past when a read begins after n bytes were read.
type readsPast struct {
	io.Reader
	n    int
	past func()
}

func (r *readsPast) Read(p []byte) (int, error) {
	if r.n == 0 {
		r.past()
	}
	n, err := r.Reader.Read(p)
	r.n -= n
	return n, err
}

// inputWorlds runs f for each delivery point of each client, with a critical
// message waiting, which every point gives, and the hook's whole input.
func inputWorlds(t *testing.T, f func(t *testing.T, w *namesWorld, whole string)) {
	for client, step := range stepEvents {
		for _, ev := range []string{"SessionStart", "UserPromptSubmit", "Stop", step} {
			t.Run(client+"/"+ev, func(t *testing.T) {
				w := stepWorld(t, client)
				w.critical("now")
				raw, _ := json.Marshal(map[string]any{"hook_event_name": ev, "session_id": "S1"})
				f(t, w, string(raw))
			})
		}
	}
}

func gives(t *testing.T, w *namesWorld, in io.Reader) {
	t.Helper()
	if out := w.hookFrom(in); strings.Count(out, "| now") != 1 {
		t.Fatalf("the message is not given: %q", out)
	}
}

// givesNothing is a hook that prints nothing and leaves the message for the
// next one.
func givesNothing(t *testing.T, w *namesWorld, in io.Reader, whole string) {
	t.Helper()
	if out := w.hookFrom(in); out != "" {
		t.Fatalf("printed %q", out)
	}
	gives(t, w, strings.NewReader(whole))
}

func TestHookInputCompleteAndClosed(t *testing.T) {
	inputWorlds(t, func(t *testing.T, w *namesWorld, whole string) {
		gives(t, w, strings.NewReader(whole))
	})
}

func TestHookInputCompleteAndHeldOpen(t *testing.T) {
	inputWorlds(t, func(t *testing.T, w *namesWorld, whole string) {
		r, _ := heldOpen(t, whole)
		gives(t, w, r)
	})
}

// A session's end reads its input the same way, and releases the name.
func TestHookInputHeldOpenAtTheSessionsEnd(t *testing.T) {
	w := stepWorld(t, "claude-code")
	r, _ := heldOpen(t, `{"hook_event_name":"SessionEnd","session_id":"S1"}`)
	if out := w.hookFrom(r); out != "" {
		t.Fatalf("printed %q", out)
	}
	if _, err := w.run("status", "b", "--session", "S1"); err == nil || !strings.Contains(err.Error(), "the name b is not claimed") {
		t.Fatalf("still claimed: %v", err)
	}
}

// Input that is not complete is waited for: the hook asks for more, and
// gives the message when the rest comes, or nothing when the pipe closes.
func TestHookInputPartialAndHeldOpen(t *testing.T) {
	inputWorlds(t, func(t *testing.T, w *namesWorld, whole string) {
		cut := len(whole) - 1
		r, pipe := heldOpen(t, whole[:cut])
		givesNothing(t, w, &readsPast{r, cut, func() { pipe.Close() }}, whole)

		w.critical("then")
		r, pipe = heldOpen(t, whole[:cut])
		out := w.hookFrom(&readsPast{r, cut, func() { pipe.WriteString(whole[cut:]) }})
		if !strings.Contains(out, "| then") {
			t.Fatalf("the rest came: %q", out)
		}
	})
}

func TestHookInputEmptyAndClosed(t *testing.T) {
	inputWorlds(t, func(t *testing.T, w *namesWorld, whole string) {
		for _, in := range []string{"", " \n"} {
			if out := w.hookFrom(strings.NewReader(in)); out != "" {
				t.Fatalf("%q: %q", in, out)
			}
		}
		givesNothing(t, w, strings.NewReader(""), whole)
	})
}

func TestHookInputMalformedAndClosed(t *testing.T) {
	inputWorlds(t, func(t *testing.T, w *namesWorld, whole string) {
		for _, in := range []string{"x" + whole, whole[:len(whole)-1] + ",}", "[" + whole + "]", "null", "7", whole[:len(whole)-1] + `,"cwd":7}`} {
			if out := w.hookFrom(strings.NewReader(in)); out != "" {
				t.Fatalf("%q: %q", in, out)
			}
		}
		givesNothing(t, w, strings.NewReader(whole[:len(whole)-1]), whole)
	})
}

// Only the first value counts: what follows it is ignored.
func TestHookInputFollowedByMore(t *testing.T) {
	for _, more := range []string{"\n", " x", `{"hook_event_name":"SessionEnd","session_id":"S1"}`} {
		inputWorlds(t, func(t *testing.T, w *namesWorld, whole string) {
			gives(t, w, strings.NewReader(whole+more))
		})
	}
}

// The input's bound is 1 MiB, the value's last byte included.
func TestHookInputAtItsBound(t *testing.T) {
	inputWorlds(t, func(t *testing.T, w *namesWorld, whole string) {
		sized := func(n int) string {
			const field = `,"x":""}`
			return whole[:len(whole)-1] + `,"x":"` + strings.Repeat("a", n-len(whole)+1-len(field)) + `"}`
		}
		if n := len(sized(1 << 20)); n != 1<<20 {
			t.Fatalf("the input has %d bytes", n)
		}
		givesNothing(t, w, strings.NewReader(sized(1<<20+1)), sized(1<<20))
	})
}
