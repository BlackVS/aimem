package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"aimem/internal/msgstore"
	"aimem/internal/procid"
	"aimem/internal/waitstate"
)

// TestStartWaiterEndsWithAKilledClient: a killed client gives no SessionEnd
// and leaves its hook's process running. The real `aimem waiter`, armed by
// that client's start, ends by itself, in its pause and in an open request.
// The service here answers "nothing waits" for as long as it is asked, so
// that only the client's end can end the waiter before its 23 hours.
func TestStartWaiterEndsWithAKilledClient(t *testing.T) {
	for _, asking := range []bool{false, true} {
		t.Run(map[bool]string{false: "in its pause", true: "in an open request"}[asking], func(t *testing.T) {
			w := startWorld(t)
			asked := make(chan struct{}, 1)
			// Beside the world's own socket: this service only answers waits.
			sock := filepath.Join(os.TempDir(), fmt.Sprintf("aimem-killed-%d.sock", os.Getpid()))
			os.Remove(sock)
			ln, err := net.Listen("unix", sock)
			if err != nil {
				t.Fatal(err)
			}
			srv := &http.Server{Handler: http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
				select {
				case asked <- struct{}{}:
				default:
				}
				select {
				case <-r.Context().Done():
				case <-time.After(5 * time.Second):
				}
				rw.Write([]byte(`{"waits":false}`))
			})}
			go srv.Serve(ln)
			t.Cleanup(func() { srv.Close(); os.Remove(sock) })

			// The mark of the start's delivery, which does not run here.
			if err := waitstate.Update(w.root, "S1", hangGuard, func(s *waitstate.State, _ bool) bool {
				s.Turn, s.TurnAt = waitstate.Idle, time.Now().UTC()
				return true
			}); err != nil {
				t.Fatal(err)
			}
			client := exec.Command(os.Args[0], "-test.run=^TestStartHookHelper$")
			client.Dir, client.Env = w.checkout, append(w.hookProcessEnv("client", "b"), "AIMEM_TEST_SOCKET="+sock)
			if err := client.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { client.Process.Kill(); client.Wait() })

			var waiter procid.Process
			for end := time.Now().Add(hangGuard); waiter.PID == 0; time.Sleep(20 * time.Millisecond) {
				if s, ok, _ := waitstate.Read(w.root, "S1"); ok && s.Token != "" && s.Start {
					waiter = procid.Process{PID: s.PID, Start: s.PIDStart}
				} else if time.Now().After(end) {
					t.Fatal("the start armed no waiter")
				}
			}
			t.Cleanup(func() {
				if procid.Check(waiter) == procid.Alive { // only after a failure
					if p, err := os.FindProcess(int(waiter.PID)); err == nil {
						p.Kill()
					}
				}
			})
			if asking {
				select {
				case <-asked:
				case <-time.After(hangGuard):
					t.Fatal("the waiter did not ask")
				}
			}
			if procid.Check(waiter) != procid.Alive {
				t.Fatal("the waiter ended before its client")
			}
			killed := time.Now()
			if err := client.Process.Kill(); err != nil {
				t.Fatal(err)
			}
			client.Wait()
			for procid.Check(waiter) == procid.Alive {
				if time.Since(killed) > hangGuard {
					t.Fatal("the waiter outlived its killed client")
				}
				time.Sleep(20 * time.Millisecond)
			}
			t.Logf("the waiter ended %s after its client", time.Since(killed).Round(10*time.Millisecond))
		})
	}
}

// hookProcessEnv is the environment of a hook that runs as a process of its
// own: this test binary at TestStartHookHelper, as what and for which local
// name ("" for none).
func (w *namesWorld) hookProcessEnv(as, name string) []string {
	return append(os.Environ(), "AIMEM_TEST_HOOK="+as, "AIMEM_TEST_NAME="+name, "AIMEM_TEST_ROOT="+w.root, "AIMEM_TEST_SOCKET="+os.Getenv("AIMEM_SOCKET"),
		"CLAUDE_PROJECT_DIR="+w.checkout, "CLAUDE_CODE_ENTRYPOINT="+interactiveEntrypoint, "AI_AGENT="+thisAgent)
}

// hookProcess is that process. Outside Windows it runs through a shell in
// the wired command's form, whose exec leaves the hook as the client's own
// child.
func hookProcess(input string) *exec.Cmd {
	c := exec.Command(os.Args[0], "-test.run=^TestStartHookHelper$")
	if runtime.GOOS != "windows" {
		c = exec.Command("sh", "-c", `true && exec "$0" "$1"; exit 0`, os.Args[0], "-test.run=^TestStartHookHelper$")
	}
	c.Stdin = strings.NewReader(input)
	return c
}

// TestStartHookHelper is the client and the hooks of the tests here; it does
// nothing in a plain run.
func TestStartHookHelper(t *testing.T) {
	as := os.Getenv("AIMEM_TEST_HOOK")
	if as == "" {
		return
	}
	// TestMain cleared the inherited values of aimem's own variables.
	os.Setenv("AIMEM_STATE_DIR", os.Getenv("AIMEM_TEST_ROOT"))
	os.Setenv("AIMEM_SOCKET", os.Getenv("AIMEM_TEST_SOCKET"))
	os.Setenv(msgstore.NameEnv, os.Getenv("AIMEM_TEST_NAME"))
	switch as {
	case "client":
		hook := hookProcess(`{"hook_event_name":"SessionStart","source":"startup","session_id":"S1"}`)
		hook.Env = append(os.Environ(), "AIMEM_TEST_HOOK=waiter")
		if err := hook.Start(); err != nil {
			os.Exit(3)
		}
		time.Sleep(10 * time.Minute)
	case "waiter":
		waiterCmd(nil)
	case "deliver":
		if deliverCmd(nil) != nil {
			os.Exit(3)
		}
	}
	os.Exit(0)
}

// TestStartWakeEndToEnd: with a real service, a real TLS hub and each hook a
// process of its own, a session that has had no turn is woken by a local
// message and by one through the hub. What waited at the start comes with
// it in the woken turn, once. The waiter's own 10 seconds pass here.
func TestStartWakeEndToEnd(t *testing.T) {
	for _, c := range []struct{ channel, source, name string }{{"local", "startup", "b"}, {"hub", "resume", ""}} {
		t.Run("a "+c.channel+" message, "+c.source, func(t *testing.T) {
			h := newHubChannelWorldWrapped(t, nil)
			w, dir := h.w, t.TempDir()
			var send func(text string, important bool)
			if c.channel == "local" {
				w.agent("a")
				w.ok("register", "b", "--client", "claude-code", "--role", "test b")
				w.setWake(true)
				send = func(text string, important bool) { w.mail(important, text) }
			} else {
				for _, n := range []string{"w1", "w2"} {
					h.adminOK(t, "register", n, "--owner", "Alice", "--client", "claude-code", "--role", "r")
					h.ownerOK(t, "key", n)
				}
				from := t.TempDir()
				h.bind(t, from, "hub:w2")
				h.hook(t, from, "SessionStart", "so")
				h.bind(t, dir, "hub:w1")
				w.checkout = dir
				(&machine{w: w}).wakeHub(t, "w1", true)
				send = func(text string, important bool) {
					if code, body := h.tool(t, "/v1/hub-channel/messages", map[string]any{"checkout": from, "session": "so", "to": []string{"hub:w1"}, "subject": "s", "text": text, "important": important, "idempotency_key": text}, nil); code != 200 {
						t.Fatalf("send: %d %s", code, body)
					}
				}
			}
			w.checkout = dir
			wireStart(t, dir, w.env)
			start := func(as, event string) (*exec.Cmd, *bytes.Buffer, *bytes.Buffer) {
				in, _ := json.Marshal(map[string]any{"hook_event_name": event, "source": c.source, "session_id": "S1", "cwd": dir})
				p, out, errs := hookProcess(string(in)), &bytes.Buffer{}, &bytes.Buffer{}
				p.Dir, p.Env, p.Stdout, p.Stderr = dir, w.hookProcessEnv(as, c.name), out, errs
				if err := p.Start(); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { p.Process.Kill() })
				return p, out, errs
			}
			deliver := func(event string) string {
				p, out, errs := start("deliver", event)
				if err := p.Wait(); err != nil {
					t.Fatalf("%s: %v %s", event, err, errs)
				}
				return out.String()
			}

			send("ordinary text", false)
			waiter, _, line := start("waiter", "SessionStart")
			if out := deliver("SessionStart"); out != "" {
				t.Fatalf("the start gave %q", out)
			}
			send("wake text", true)
			woken := make(chan error, 1)
			go func() { woken <- waiter.Wait() }()
			select {
			case err := <-woken:
				var exit *exec.ExitError
				if !errors.As(err, &exit) || exit.ExitCode() != 2 || strings.TrimSpace(line.String()) != waiterLine {
					t.Fatalf("the waiter: %v %q", err, line)
				}
			case <-time.After(hangGuard):
				t.Fatal("the session was not woken")
			}
			out := deliver("UserPromptSubmit")
			for _, text := range []string{"| wake text", "| ordinary text"} {
				if strings.Count(out, text) != 1 {
					t.Fatalf("the woken turn: %q", out)
				}
			}
			if out := deliver("Stop"); out != "" {
				t.Fatalf("given again: %q", out)
			}
		})
	}
}

// A wake recorded for a client that was killed wakes no later session: the
// resumed one's waiter is told that nothing waits, and its first prompt
// gives the message.
func TestStartAfterAWakeNobodyGot(t *testing.T) {
	w := startWorld(t)
	_, ch := w.begin("S1", "startup")
	w.mail(true, "wake text")
	if !answer(t, ch) {
		t.Fatal("no wake")
	}
	env := w.startEnv("S1", "resume")
	wait, told := env.wait, make(chan string, 100)
	env.wait = func(ctx context.Context, body any) (int, []byte, error) {
		code, data, err := wait(ctx, body)
		select {
		case told <- string(data):
		default:
		}
		return code, data, err
	}
	ch, claimed := armedAtStart(t, env)
	if text := w.startText("S1", "resume"); text != "" {
		t.Fatalf("the start gave %q", text)
	}
	claimed()
	select {
	case a := <-told:
		if !strings.Contains(a, `"waits":false`) {
			t.Fatalf("the service: %s", a)
		}
	case <-time.After(hangGuard):
		t.Fatal("the waiter did not ask")
	}
	if got := w.prompt("S1"); strings.Count(got, "| wake text") != 1 {
		t.Fatalf("the prompt: %q", got)
	}
	w.ends("S1", ch)
	if r := w.wakes(); len(r) != 1 {
		t.Fatalf("wakes: %+v", r)
	}
}
