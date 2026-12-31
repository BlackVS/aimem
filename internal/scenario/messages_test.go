//go:build scenario

package scenario

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

const messagesQuickstart = "../../docs/QUICKSTART-MESSAGES.md"

var word = regexp.MustCompile(`"[^"]*"|\S+`)

// quickstartCommands are the aimem commands of the page's sh blocks, in
// order, each as its arguments.
func quickstartCommands(t *testing.T, path string) [][]string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out [][]string
	in := false
	for _, l := range strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n") {
		switch {
		case l == "```sh":
			in = true
		case strings.HasPrefix(l, "```"):
			in = false
		case in && l != "":
			args := word.FindAllString(l, -1)
			for i := range args {
				args[i] = strings.Trim(args[i], `"`)
			}
			if args[0] != "aimem" {
				t.Fatalf("a command of another program: %q", l)
			}
			out = append(out, args[1:])
		}
	}
	return out
}

// checkoutOf is one of the page's two checkouts with the client's session
// in it, played by the test: the client's hook input and MCP calls, the
// real aimem for the rest.
type checkoutOf struct {
	w            *world
	dir, session string
	env          []string // what the client sets for its processes
	meta         any      // what the client sends with each tool call
}

func (c *checkoutOf) command(args ...string) *exec.Cmd {
	cmd := exec.Command(bin, args...)
	cmd.Dir = c.dir
	// A client that runs the suite must not lend its session or its home.
	cmd.Env = append(slices.DeleteFunc(slices.Clone(c.w.ws.env), func(kv string) bool {
		return strings.HasPrefix(kv, "CLAUDE_") || strings.HasPrefix(kv, "CODEX_")
	}), c.env...)
	return cmd
}

func (c *checkoutOf) hook(event string) string {
	in, _ := json.Marshal(map[string]string{"hook_event_name": event, "session_id": c.session, "cwd": c.dir, "source": "startup", "prompt": "go on", "turn_id": "t1"})
	cmd := c.command("deliver")
	cmd.Stdin = strings.NewReader(string(in))
	out, err := cmd.CombinedOutput()
	if err != nil {
		c.w.t.Fatalf("%s hook: %v\n%s", event, err, out)
	}
	return string(out)
}

// tool starts the checkout's MCP server, calls one tool and returns the
// answer's text.
func (c *checkoutOf) tool(name string, args map[string]any) string {
	t := c.w.t
	cmd := c.command("mcp")
	in, _ := cmd.StdinPipe()
	outPipe, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { in.Close(); cmd.Wait() }()
	stop := time.AfterFunc(time.Minute, func() { cmd.Process.Kill() })
	defer stop.Stop()
	r := bufio.NewReader(outPipe)
	ask := func(id int, method string, params any) string {
		b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
		fmt.Fprintf(in, "%s\n", b)
		line, err := r.ReadString('\n')
		if err != nil {
			t.Fatalf("%s: %v", method, err)
		}
		return line
	}
	ask(1, "initialize", map[string]any{"protocolVersion": "2025-03-26", "capabilities": map[string]any{}, "clientInfo": map[string]string{"name": "scenario", "version": "0"}})
	var out struct {
		Result struct {
			IsError bool
			Content []struct{ Text string }
		}
	}
	line := ask(2, "tools/call", map[string]any{"name": name, "arguments": args, "_meta": c.meta})
	if err := json.Unmarshal([]byte(line), &out); err != nil || out.Result.IsError || len(out.Result.Content) == 0 {
		t.Fatalf("%s: %v\n%s", name, err, line)
	}
	return out.Result.Content[0].Text
}

// TestMessagesQuickstart follows docs/QUICKSTART-MESSAGES.md: every command
// of the page in its order, read from the page, and between them what the
// two clients do at the points the page names.
func TestMessagesQuickstart(t *testing.T) {
	w := newWorld(t)
	arch := &checkoutOf{w: w, dir: t.TempDir(), session: "session-arch"}
	arch.env = []string{"CLAUDE_CODE_SESSION_ID=" + arch.session, "CLAUDE_PROJECT_DIR=" + arch.dir}
	work := &checkoutOf{w: w, dir: t.TempDir(), session: "session-work", meta: map[string]string{"sessionId": "session-work"}}

	want := map[string][]string{ // the command, and what its answer holds
		"names register arch":      {"registered local:arch"},
		"names register work":      {"registered local:work"},
		"names bind arch":          {"to local:arch"},
		"names bind work":          {"to local:work"},
		"permissions allow claude": {"without asking"},
		"permissions allow codex":  {"without asking"},
		"names list":               {"local:arch", "local:work", "since "},
		"conversations list":       {"local:c1", "local:arch, local:work"},
		"conversations show c1":    {"local:work replied", "local:arch read"},
		"names wake on arch":       {"local:arch: waking on, at most 20 wakes in an hour"},
		"names wake on work":       {"local:work: waking on, at most 20 wakes in an hour"},
	}
	did := map[string]bool{}
	var unproven []string
	for _, args := range quickstartCommands(t, messagesQuickstart) {
		cmd := strings.Join(args, " ")
		key := ""
		for k := range want {
			if cmd == k || strings.HasPrefix(cmd, k+" --") {
				key = k
			}
		}
		if key == "" || did[key] {
			t.Fatalf("the page has a command this test does not follow: aimem %s", cmd)
		}
		did[key] = true
		switch key { // what the clients and the person do before this command
		case "names list":
			if out, _ := arch.command("names", "list").CombinedOutput(); !strings.Contains(string(out), "No session holds local:arch, local:work. ") {
				t.Fatalf("before the sessions start the list says nothing of it:\n%s", out)
			}
			arch.hook("SessionStart")
			work.hook("SessionStart")
		case "conversations list":
			if out := arch.tool("find", map[string]any{"names": true}); !strings.Contains(out, "You act as local:arch.") || !strings.Contains(out, "local:work") {
				t.Fatalf("the names: %s", out)
			}
			arch.tool("send", map[string]any{"to": []string{"work"}, "subject": "Port", "text": "Which port does the test server use?", "reply_required": true, "idempotency_key": "k1"})
			if out := work.hook("UserPromptSubmit"); !strings.Contains(out, "Which port does the test server use?") {
				t.Fatalf("the prompt brought no message: %s", out)
			}
			work.tool("send", map[string]any{"conversation": "local:c1", "reply_to": 1, "subject": "Port", "text": "8147", "important": true, "idempotency_key": "k2"})
			if out := arch.hook("UserPromptSubmit"); !strings.Contains(out, "8147") {
				t.Fatalf("the prompt brought no answer: %s", out)
			}
		}
		c := arch
		if key == "names bind work" {
			c = work
		}
		run := c.command(args...)
		if strings.HasPrefix(key, "names wake on") { // the operator's command
			if os.Getenv("CI") == "" {
				if why := agentAround(os.Environ(), ancestors); why != "" {
					unproven = append(unproven, "aimem "+cmd+" was not run: "+why)
					continue
				}
			}
			done, err := onTerminal(run)
			if err != nil {
				t.Fatal(err)
			}
			defer done()
		}
		out, err := run.CombinedOutput()
		if os.Getenv("CI") == "" && err != nil && strings.Contains(string(out), agentSession) {
			unproven = append(unproven, "aimem "+cmd+" was refused: "+string(out))
			continue
		}
		if err != nil {
			t.Fatalf("aimem %s: %v\n%s", cmd, err, out)
		}
		for _, part := range want[key] {
			if !strings.Contains(string(out), part) {
				t.Fatalf("aimem %s: %q is not in\n%s", cmd, part, out)
			}
		}
	}
	for k := range want {
		if !did[k] {
			t.Errorf("the page no longer has: aimem %s", k)
		}
	}
	// Outside CI an agent client around the suite leaves the operator's
	// commands out: then the page as a whole is not proven here.
	if len(unproven) > 0 {
		t.Skipf("the other commands of the page ran; not proven here, and a failure in CI:\n%s", strings.Join(unproven, "\n"))
	}
}
