//go:build scenario

package scenario

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

const cardDir = "../../docs/scenarios"

// cardName is a card's file name; README.md and other files are not cards.
var cardName = regexp.MustCompile(`^\d{2}-[a-z0-9-]+\.md$`)

// TestScenarioCards runs every card in docs/scenarios on its own hub and
// workstation.
func TestScenarioCards(t *testing.T) {
	entries, err := os.ReadDir(cardDir)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range entries {
		if !cardName.MatchString(e.Name()) {
			continue
		}
		n++
		t.Run(strings.TrimSuffix(e.Name(), ".md"), func(t *testing.T) {
			w := newWorld(t)
			if err := w.run(filepath.Join(cardDir, e.Name())); err != nil {
				if why := skipReason(err, os.Getenv("CI")); why != "" {
					t.Skip(why)
				}
				t.Fatal(err)
			}
		})
	}
	if n == 0 {
		t.Fatalf("no cards in %s", cardDir)
	}
}

// TestScenarioCardDrift runs a copy of a card with one expected line
// changed and requires the run to fail, naming the copy, the step and the
// line: a card whose expected output no longer matches the program fails
// the suite. The smoke card drifts in a command step, card 01 in an http
// step.
func TestScenarioCardDrift(t *testing.T) {
	for _, d := range []struct{ card, want, drifted, step string }{
		{"00-fixture.md", "not ready for work: tasks on, process not selected", "not ready for work: tasks off",
			"step 3 (Tasks are switched on for the project)"},
		{"01-new-project.md", `"title":"First task from the workstation"`, `"title":"Another task"`,
			"step 23 (The project's tasks list the new task)"},
	} {
		t.Run(strings.TrimSuffix(d.card, ".md"), func(t *testing.T) {
			b, err := os.ReadFile(filepath.Join(cardDir, d.card))
			if err != nil {
				t.Fatal(err)
			}
			lines := strings.Split(string(b), "\n")
			at := -1
			for i, l := range lines {
				if strings.TrimRight(l, "\r") == d.want {
					at = i // the last one
				}
			}
			if at < 0 {
				t.Fatalf("%s no longer holds %q; pick another line for the drift test", d.card, d.want)
			}
			lines[at] = d.drifted
			copied := filepath.Join(t.TempDir(), d.card)
			if err := os.WriteFile(copied, []byte(strings.Join(lines, "\n")), 0o600); err != nil {
				t.Fatal(err)
			}
			w := newWorld(t)
			err = w.run(copied)
			prefix := fmt.Sprintf("%s:%d: %s: expected line %q not in output:", copied, at+1, d.step, d.drifted)
			if err == nil || !strings.HasPrefix(err.Error(), prefix) {
				t.Fatalf("the drifted card: got %v\nwant an error starting %q", err, prefix)
			}
		})
	}
}

// TestSkillsInstallNeedsTheToolNamed runs `skills install` without --tool
// on a workstation that card 00 set up. The machines' PATH holds no agent
// client, so the command is refused on every machine, whatever clients the
// machine running the suite has installed: a card names the tool.
func TestSkillsInstallNeedsTheToolNamed(t *testing.T) {
	w := newWorld(t)
	if err := w.run(filepath.Join(cardDir, "00-fixture.md")); err != nil {
		t.Fatal(err)
	}
	out, err := w.exec(w.ws, "skills", "install", "-p", w.vars["project"])
	const want = "no agent client found on PATH; name the clients to install for with --tool"
	if err == nil || !strings.Contains(out, want) {
		t.Fatalf("skills install without --tool: got %v:\n%s\nwant a refusal containing %q", err, out, want)
	}
}

// TestParseCardRefuses covers what a card may not hold: each case is a
// step a person could run in a shell but the runner could not, or a card
// whose shape the convention does not allow.
func TestParseCardRefuses(t *testing.T) {
	step := func(heading, cmd, text string) string {
		return "# Card\n\n" + heading + "\n\nWhy.\n\n```sh\n" + cmd + "\n```\n\n```text\n" + text + "\n```\n"
	}
	httpStep := func(block, text string) string {
		return "# Card\n\n### 1. A (workstation)\n\nWhy.\n\n```http\n" + block + "\n```\n\n```text\n" + text + "\n```\n"
	}
	folder := func(heading, line, kind, cmd string) string {
		return "# Card\n\n" + heading + "\n\nWhy.\n\n" + line + "\n\n```" + kind + "\n" + cmd + "\n```\n\n```text\nok\n```\n"
	}
	vars := map[string]string{"project": "p"}
	for _, c := range []struct{ name, card, want string }{
		{"sh and http", strings.Replace(step("### 1. A (hub)", "aimem health", "ok"), "```text", "```http\nGET /v1/health\n```\n\n```text", 1), "card.md:11: step 1: the reason line, then one sh or http block"},
		{"pipe", step("### 1. A (hub)", "aimem health | jq .status", "ok"), "card.md:8: step 1: \"|\": \"|\" is shell syntax"},
		{"redirection", step("### 1. A (hub)", "aimem health >out.json", "ok"), "is shell syntax"},
		{"variable", step("### 1. A (hub)", "aimem tasks on -p $PROJECT", "ok"), "is shell syntax"},
		{"quoting", step("### 1. A (hub)", `aimem tasks on -p "p"`, "ok"), "is shell syntax"},
		{"tilde", step("### 1. A (hub)", "aimem hub add team https://h --token-file ~/t", "ok"), `"~/t": "~" is shell syntax`},
		{"comment", step("### 1. A (hub)", "aimem health # the hub", "ok"), `"#": "#" is shell syntax`},
		{"not aimem", step("### 1. A (hub)", "curl -k https://x", "ok"), "must be an aimem command"},
		{"two commands", step("### 1. A (hub)", "aimem health\naimem projects", "ok"), "more than one command"},
		{"unknown placeholder", step("### 1. A (hub)", "aimem tasks on -p <projekt>", "ok"), "unknown placeholder <projekt>"},
		{"unknown placeholder in text", step("### 1. A (hub)", "aimem health", "<projekt>"), "card.md:12: unknown placeholder <projekt>"},
		{"no side", step("### 1. A", "aimem health", "ok"), "a step heading is"},
		{"no expected line", step("### 1. A (hub)", "aimem health", ""), "needs a reason line, an sh or http block and a text block"},
		{"numbering", step("### 2. A (hub)", "aimem health", "ok"), "step 2 follows step 0"},
		// sh would read demo\project as demoproject; the error is matched
		// without the backslash, which ToSlash would turn into a slash.
		{"backslash", step("### 1. A (hub)", `aimem tasks on -p demo\project`, "ok"), "card.md:8: step 1: "},
		{"folder line on the hub", folder("### 1. A (hub)", "In `<project>`:", "sh", "aimem health"), "card.md:7: step 1: a folder line is"},
		{"folder line twice", folder("### 1. A (workstation)", "In `<project>`:\n\nIn `<project>`:", "sh", "aimem health"), "card.md:9: step 1: a folder line is"},
		{"folder line before the reason", strings.Replace(step("### 1. A (workstation)", "aimem health", "ok"), "Why.", "In `<project>`:", 1), "card.md:5: step 1: a folder line is"},
		{"folder line after the command", strings.Replace(step("### 1. A (workstation)", "aimem health", "ok"), "```text", "In `<project>`:\n\n```text", 1), "card.md:11: step 1: a folder line is"},
		{"a literal folder", folder("### 1. A (workstation)", "In `/work/arch`:", "sh", "aimem health"), "card.md:7: step 1: one reason line, a folder line where one is needed"},
		{"a folder below a placeholder", folder("### 1. A (workstation)", "In `<project>/sub`:", "sh", "aimem health"), "card.md:7: step 1: a folder line is"},
		{"unknown folder", folder("### 1. A (workstation)", "In `<projekt>`:", "sh", "aimem health"), "card.md:7: step 1: unknown placeholder <projekt>"},
		{"folder line of a request", folder("### 1. A (workstation)", "In `<project>`:", "http", "GET /v1/health"), "card.md:9: step 1: a request runs in no folder"},
		{"unclosed fence", strings.TrimSuffix(step("### 1. A (hub)", "aimem health", "ok"), "```\n"), "card.md:11: the fenced block opened here is not closed"},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "card.md")
			if err := os.WriteFile(p, []byte(c.card), 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := ParseCard(p, vars)
			if err == nil || !strings.Contains(filepath.ToSlash(err.Error()), c.want) {
				t.Fatalf("got %v, want %q", err, c.want)
			}
		})
	}

	// A continued command is one command, and placeholders are substituted
	// in it and in the expected lines.
	p := filepath.Join(t.TempDir(), "card.md")
	os.WriteFile(p, []byte(step("### 1. A (workstation)", "aimem tasks on \\\n  -p <project>", "project \"<project>\"")), 0o600)
	c, err := ParseCard(p, vars)
	if err != nil {
		t.Fatal(err)
	}
	st := c.Steps[0]
	if strings.Join(st.Args, " ") != "aimem tasks on -p p" || st.Side != "workstation" || st.Expect[0].Text != `project "p"` || st.Line != 8 {
		t.Fatalf("parsed: %+v", st)
	}

	// A folder line is where the command runs, not its reason.
	os.WriteFile(p, []byte(folder("### 1. A (workstation)", "In `<project>`:", "sh", "aimem health")), 0o600)
	if c, err = ParseCard(p, vars); err != nil {
		t.Fatal(err)
	}
	if st := c.Steps[0]; st.Dir != "p" || st.Reason != "Why." || strings.Join(st.Args, " ") != "aimem health" {
		t.Fatalf("parsed folder line: %+v", st)
	}

	// An http step: the request line, the Token-File header naming a
	// placeholder, other headers and a JSON body, all substituted.
	httpVars := map[string]string{"project": "p", "task-token-file": `C:\fx\task.token`}
	os.WriteFile(p, []byte(httpStep("POST /v1/projects/<project>/tasks\nToken-File: <task-token-file>\nIdempotency-Key: k-<project>\n\n{\"title\": \"T <project>\"}", "201 Created")), 0o600)
	c, err = ParseCard(p, httpVars)
	if err != nil {
		t.Fatal(err)
	}
	r := c.Steps[0].HTTP
	if c.Steps[0].Args != nil || r == nil || r.Method != "POST" || r.Path != "/v1/projects/p/tasks" || r.TokenFile != httpVars["task-token-file"] ||
		len(r.Header) != 1 || r.Header[0] != [2]string{"Idempotency-Key", "k-p"} || r.Body != `{"title": "T p"}` || c.Steps[0].Line != 8 {
		t.Fatalf("parsed http step: %+v %+v", c.Steps[0], r)
	}
	for _, h := range []struct{ name, block, want string }{
		{"no token file", "GET /v1/projects/p/tasks", "needs a Token-File header"},
		{"literal token file", "GET /v1/projects/p/tasks\nToken-File: task.token", "Token-File names one placeholder"},
		{"authorization", "GET /v1/projects/p/tasks\nToken-File: <task-token-file>\nAuthorization: Bearer x", "not an Authorization line"},
		{"not v1", "GET /tasks\nToken-File: <task-token-file>", "starts with `METHOD /v1/...`"},
		{"method", "FETCH /v1/projects/p/tasks\nToken-File: <task-token-file>", "starts with `METHOD /v1/...`"},
		{"body not json", "POST /v1/projects/p/tasks\nToken-File: <task-token-file>\n\n{title: T}", "not JSON"},
		{"quote in body", "POST /v1/projects/p/tasks\nToken-File: <task-token-file>\n\n{\"title\": \"it's\"}", `"'" is shell syntax`},
		{"variable in header", "GET /v1/projects/p/tasks\nToken-File: <task-token-file>\nX-A: $HOME", `"$" is shell syntax`},
		{"unknown placeholder", "GET /v1/projects/<projekt>/tasks\nToken-File: <task-token-file>", "unknown placeholder <projekt>"},
		{"bad header", "GET /v1/projects/p/tasks\nToken-File: <task-token-file>\nnot a header", "is not a header line"},
	} {
		os.WriteFile(p, []byte(httpStep(h.block, "ok")), 0o600)
		if _, err := ParseCard(p, httpVars); err == nil || !strings.Contains(err.Error(), "card.md:8: step 1: ") || !strings.Contains(err.Error(), h.want) {
			t.Errorf("%s: got %v, want %q", h.name, err, h.want)
		}
	}

	// The backslash refusal reads the card's own words: a placeholder's
	// value, such as a Windows path, may hold backslashes.
	win := `C:\Users\runner\AppData\Local\Temp\aimem-sc1\fx\ca.pem`
	os.WriteFile(p, []byte(step("### 1. A (workstation)", "aimem hub add team https://h --ca-file <ca-file>", "ok")), 0o600)
	c, err = ParseCard(p, map[string]string{"ca-file": win})
	if err != nil {
		t.Fatal(err)
	}
	if got := c.Steps[0].Args; got[len(got)-1] != win {
		t.Fatalf("substituted path: %q", got)
	}
}

// TestRunStepRepeatsOnlyAnUnreadRole: a session-start step runs again only
// while its output says that the role or its rule could not be read, and at
// most startRuns times. Everything else fails at once.
func TestRunStepRepeatsOnlyAnUnreadRole(t *testing.T) {
	const unread = `{"additionalContext":"aimem: this session's name is local:work. Its role in a project, if it has one, could not be read: no answer."}`
	const noRule = `{"additionalContext":"aimem: you are local:work. Your role's rule could not be read: no answer."}`
	const good = "Your lead is local:arch."
	for _, c := range []struct {
		name, command string
		outs          []string
		fail          bool // the command exits with an error
		runs          int
		want          string // "" is a step that passes
	}{
		{"read at once", "session-start", []string{good}, false, 1, ""},
		{"read the second time", "session-start", []string{unread, good}, false, 2, ""},
		{"its rule read the last time", "session-start", []string{noRule, unread, good}, false, 3, ""},
		{"never read", "session-start", []string{unread, unread, unread, good}, false, 3, "could not be read: no answer"},
		{"another role", "session-start", []string{"Your lead is local:other.", good}, false, 1, "expected line"},
		{"unread, then another role", "session-start", []string{unread, "Your lead is local:other.", good}, false, 2, "local:other"},
		{"another command", "health", []string{unread, good}, false, 1, "expected line"},
		{"an error exit", "session-start", []string{unread, good}, true, 1, "exit status 1"},
	} {
		t.Run(c.name, func(t *testing.T) {
			runs, logged := 0, 0
			st := Step{N: 1, Title: "A", Side: "workstation", Args: []string{"aimem", c.command}, Expect: []Expect{{7, good}}}
			err := runStep("card.md", st, func() (string, error) {
				runs++
				if c.fail {
					return c.outs[runs-1], errors.New("exit status 1")
				}
				return c.outs[runs-1], nil
			}, func(string, ...any) { logged++ })
			if runs != c.runs || logged != c.runs-1 {
				t.Errorf("%d runs and %d logged repeats, want %d and %d", runs, logged, c.runs, c.runs-1)
			}
			if (err == nil) != (c.want == "") || err != nil && !strings.Contains(err.Error(), c.want) {
				t.Errorf("got %v, want %q", err, c.want)
			}
		})
	}
}

// TestSkipOnlyUnderAnAgentOutsideCI: the refusal of an operator's command
// to an agent's session skips a card outside CI and nothing else does.
func TestSkipOnlyUnderAnAgentOutsideCI(t *testing.T) {
	const refused = "aimem: refused: setting up a project's members is the operator's command, and this request comes from an agent's session (process 10 runs under claude (process 9))."
	for _, c := range []struct {
		name, side, out, ci string
		exit, skip          bool
	}{
		{"refused on a workstation", "workstation", refused, "", true, true},
		{"the same in CI", "workstation", refused, "true", true, false},
		{"another refusal", "workstation", "aimem: refused: the hub does not answer", "", true, false},
		{"a caller that cannot be read", "workstation", "aimem: refused: the service could not tell who called (x), so it counts the request as an agent's session", "", true, false},
		{"a hub step", "hub", refused, "", true, false},
		{"the text of a command that succeeds", "workstation", refused, "", false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			st := Step{N: 1, Title: "A", Side: c.side, Args: []string{"aimem", "wire"}, Expect: []Expect{{7, "ok"}}}
			err := runStep("card.md", st, func() (string, error) {
				if c.exit {
					return c.out, errors.New("exit status 1")
				}
				return c.out, nil
			}, t.Logf)
			if err == nil {
				t.Fatal("the step passed")
			}
			if why := skipReason(err, c.ci); (why != "") != c.skip || c.skip && !strings.Contains(why, refused) {
				t.Fatalf("skip reason %q for %v", why, err)
			}
		})
	}
}

// TestRunnerStandsBackUnderAnAgent: outside CI no workstation step of a card
// with an operator's command starts under an agent client, and every other
// card runs.
func TestRunnerStandsBackUnderAnAgent(t *testing.T) {
	member := []string{"aimem", "wire", "-p", "p", "--member", "worker:w:codex:d"}
	for _, c := range []struct {
		name  string
		args  []string
		ci    string
		env   []string
		above []string
		want  string
	}{
		{"a person", member, "", []string{"PATH=x", "CLAUDE_CODE_USE_BEDROCK=1"}, []string{"bash", "sshd"}, ""},
		{"Claude Code's variable", member, "", []string{"CLAUDECODE=1"}, nil, "CLAUDECODE"},
		{"Codex's variable", member, "", []string{"CODEX_THREAD_ID=t"}, nil, "CODEX_THREAD_ID"},
		{"OpenCode's variable", member, "", []string{"OPENCODE=1"}, nil, "OPENCODE"},
		{"a client above", member, "", nil, []string{"go.exe", "bash.exe", "Claude.exe"}, "under claude"},
		{"a client's path above", member, "", nil, []string{"go", "/usr/local/bin/codex"}, "under codex"},
		{"a name that only begins so", member, "", nil, []string{"claude-helper"}, ""},
		{"in CI", member, "true", []string{"CLAUDECODE=1"}, []string{"claude"}, ""},
		{"waking on", []string{"aimem", "names", "wake", "on", "w"}, "", []string{"CLAUDECODE=1"}, nil, "CLAUDECODE"},
		{"the bound of wakes", []string{"aimem", "names", "wake", "bound", "w", "5"}, "", []string{"CLAUDECODE=1"}, nil, "CLAUDECODE"},
		{"a release", []string{"aimem", "conversations", "release", "local:c1"}, "", []string{"CLAUDECODE=1"}, nil, "CLAUDECODE"},
		{"a rate bound", []string{"aimem", "conversations", "bound", "pair", "hour", "5"}, "", []string{"CLAUDECODE=1"}, nil, "CLAUDECODE"},
		{"the members wired again", []string{"aimem", "wire", "--members"}, "", []string{"CLAUDECODE=1"}, []string{"claude"}, ""},
		{"no operator's command", []string{"aimem", "health"}, "", []string{"CLAUDECODE=1"}, []string{"claude"}, ""},
	} {
		card := &Card{Steps: []Step{{Side: "hub", Args: []string{"aimem", "health"}}, {Side: "workstation", Args: c.args}}}
		got := standsBack(card, c.ci, c.env, func() []string { return c.above })
		if (got == "") != (c.want == "") || !strings.Contains(got, c.want) {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
	if names := ancestors(); len(names) == 0 {
		t.Error("the runner reads no process above it")
	}
}

// TestRunnerStartsNoStepUnderAnAgent: the runner asks before the first
// workstation step. The world has no machines, so a step that started would
// fail otherwise; its command would only print the health.
func TestRunnerStartsNoStepUnderAnAgent(t *testing.T) {
	p := filepath.Join(t.TempDir(), "card.md")
	if err := os.WriteFile(p, []byte("# Card\n\n### 1. A (workstation)\n\nWhy.\n\n```sh\naimem health wire --member\n```\n\n```text\nok\n```\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CI", "")
	t.Setenv("CLAUDECODE", "1")
	err := (&world{t: t, ws: &machine{dir: filepath.Join(t.TempDir(), "gone")}}).run(p)
	if err == nil || !strings.Contains(err.Error(), "step 1 (A) and those after it did not run") || skipReason(err, "") == "" {
		t.Fatalf("got %v", err)
	}
	t.Setenv("CI", "true")
	err = (&world{t: t, ws: &machine{dir: filepath.Join(t.TempDir(), "gone")}}).run(p)
	if err == nil || errors.Is(err, errAgentSession) {
		t.Fatalf("in CI the step starts, and here it fails for its missing folder: got %v", err)
	}
}

// TestRunnersTextsAreTheProducts: the runner knows some answers of aimem and
// its signs of a client by their text, so a change in the product fails here.
func TestRunnersTextsAreTheProducts(t *testing.T) {
	for file, texts := range map[string][]string{
		"../../cmd/aimem/sessionrole.go": unreadRole,
		"../server/caller.go": {agentSession,
			`clientMarkers = []string{"` + strings.Join(clientMarkers, `", "`) + `"}`,
			`clientNames = []string{"` + strings.Join(clientNames, `", "`) + `"}`},
	} {
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range texts {
			if !strings.Contains(string(b), s) {
				t.Errorf("%s no longer holds %q", file, s)
			}
		}
	}
}
