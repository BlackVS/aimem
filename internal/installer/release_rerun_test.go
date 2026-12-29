package installer

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

const rerunStep = "Re-run the failed jobs of a run that got no runner"

func rerunWorkflow(t *testing.T) string {
	return read(t, filepath.Join(".github", "workflows", "release-rerun.yml"))
}

// The workflow that re-runs a release holds one permission, runs no code
// but its own step, and listens to the end of the release workflow alone.
func TestReleaseRerunHoldsOnePermissionAndRunsNoOtherCode(t *testing.T) {
	wf := rerunWorkflow(t)
	perms := regexp.MustCompile(`(?m)^ *permissions:.*\n((?: +.*\n)*)`).FindAllStringSubmatch(wf, -1)
	if len(perms) != 1 || strings.TrimSpace(perms[0][1]) != "actions: write" {
		t.Errorf("the permissions are not actions: write alone: %q", perms)
	}
	if strings.Contains(wf, "uses:") {
		t.Error("the workflow uses an action")
	}
	if n := strings.Count(wf, "run: |\n"); n != 1 {
		t.Errorf("%d run steps, want 1", n)
	}
	if !strings.Contains(wf, "\non:\n  workflow_run:\n    workflows: [Release]\n    types: [completed]\n\n") {
		t.Error("the workflow does not listen to the end of Release alone")
	}
	if rel := read(t, filepath.Join(".github", "workflows", "release.yml")); !strings.HasPrefix(rel, "name: Release\n") {
		t.Error("release.yml is not named Release: its end would start no re-run")
	}
	for name, v := range map[string]string{"WAIT_MINUTES": "15", "MAX_RERUNS": "3"} {
		if m := regexp.MustCompile(`(?m)^  `+name+`: (\S+)`).FindAllStringSubmatch(wf, -1); len(m) != 1 || m[0][1] != v {
			t.Errorf("%s is not named once as %s: %q", name, v, m)
		}
	}
	// The script gets the event's two numbers through its environment, and no
	// text of the event is written into it.
	if s := stepRun(t, workflowJobs(t, wf)["rerun"], rerunStep); strings.Contains(s, "${{") {
		t.Error("the script holds an expression")
	}
}

type obj = map[string]any

// What the API answers for a job, in the shapes seen on this repository's
// release runs.
func rerunJob(name, conclusion string, steps int, runner any) obj {
	s := []obj{}
	for i := range steps {
		s = append(s, obj{"number": i + 1, "status": "completed"})
	}
	return obj{"name": name, "status": "completed", "conclusion": conclusion, "steps": s, "runner_id": runner}
}

// Each row of the table of what is re-run and what is not: the step runs as
// the workflow has it, with a gh that gives the answers of the row.
func TestReleaseRerunDecides(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the step runs on the ubuntu runner")
	}
	// On the CI runner a skip would leave the job green with no case run.
	missing := t.Skipf
	if os.Getenv("GITHUB_ACTIONS") == "true" {
		missing = t.Fatalf
	}
	bash, err := exec.LookPath("bash")
	if err != nil {
		missing("no bash: %v", err)
	}
	if _, err := exec.LookPath("jq"); err != nil {
		missing("no jq: %v", err)
	}
	script := stepRun(t, workflowJobs(t, rerunWorkflow(t))["rerun"], rerunStep)

	const repo = "owner/repo"
	run := func(change obj) obj {
		r := obj{"path": ".github/workflows/release.yml", "event": "push", "head_repository": obj{"full_name": repo},
			"run_attempt": 1, "status": "completed", "conclusion": "failure"}
		for k, v := range change {
			r[k] = v
		}
		return r
	}
	list := func(jobs ...obj) obj { return obj{"total_count": len(jobs), "jobs": jobs} }
	ok := func(name string) obj { return rerunJob(name, "success", 8, 1000) }
	starved := rerunJob("macos", "cancelled", 0, 0)
	skipped := rerunJob("publish", "skipped", 0, nil)
	noRunner := list(ok("ref"), ok("build"), ok("macos-client-upgrade"), starved, skipped)

	const rerun = "re-run: attempt "
	const fails = "HTTP 502" // as an answer: the call fails
	twice := func(v obj) string {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return string(b) + "\n" + string(b)
	}
	cases := []struct {
		name    string
		attempt string // the event's, default 1
		id      string // the event's, default 42
		first   any    // the run as first read; a string is the answer as it is
		second  any    // and after the wait; default as first
		jobs    any    // default noRunner
		jobs2   any    // and after the wait; default as jobs
		waits   bool
		reruns  bool // the request for the re-run is made
		refused bool // and GitHub refuses it
		exit    int
		says    string
	}{
		{name: "row 1 no runner for macos", first: run(nil), waits: true, reruns: true, says: rerun + "2 of run 42"},
		{name: "row 1 at attempt 3", attempt: "3", first: run(obj{"run_attempt": 3}), waits: true, reruns: true, says: rerun + "4 of run 42"},
		{name: "row 1 no runner for both macOS jobs", first: run(nil), waits: true, reruns: true, says: rerun,
			jobs: list(ok("ref"), ok("build"), rerunJob("macos-client-upgrade", "cancelled", 0, 0), starved, skipped)},
		{name: "row 1 only the check nobody waits for", first: run(nil), waits: true, reruns: true, says: rerun,
			jobs: list(ok("ref"), ok("build"), ok("macos"), ok("publish"), rerunJob("macos-client-upgrade", "cancelled", 0, 0))},
		{name: "row 1 a run started by hand", first: run(obj{"event": "workflow_dispatch"}), waits: true, reruns: true, says: rerun},
		{name: "row 2 attempt 4", attempt: "4", first: run(obj{"run_attempt": 4}), says: "the limit of 3 re-runs is reached"},
		{name: "row 2 attempt 5", attempt: "5", first: run(obj{"run_attempt": 5}), says: "the limit of 3 re-runs is reached"},
		{name: "row 3 no runner for one job, another failed", first: run(nil), says: `job "macos-client-upgrade" ended as "failure"`,
			jobs: list(ok("ref"), ok("build"), rerunJob("macos-client-upgrade", "failure", 7, 1000), starved, skipped)},
		{name: "row 3 no runner for one job, another timed out", first: run(nil), says: `ended as "timed_out"`,
			jobs: list(ok("ref"), ok("build"), rerunJob("macos-client-upgrade", "timed_out", 7, 1000), starved, skipped)},
		{name: "row 3 another job failed at the second reading", first: run(nil), waits: true, says: `job "macos-client-upgrade" ended as "failure"`,
			jobs2: list(ok("ref"), ok("build"), rerunJob("macos-client-upgrade", "failure", 7, 1000), starved, skipped)},
		{name: "row 4 a job failed", first: run(nil), says: `job "macos" ended as "failure"`,
			jobs: list(ok("ref"), ok("build"), rerunJob("macos", "failure", 5, 1000), skipped)},
		{name: "row 4 a job failed before its first step", first: run(nil), says: `job "macos" ended as "failure"`,
			jobs: list(ok("ref"), ok("build"), rerunJob("macos", "failure", 0, 0), skipped)},
		{name: "row 5 cancelled after a step started", first: run(nil), says: `job "macos" ended as "cancelled"`,
			jobs: list(ok("ref"), ok("build"), rerunJob("macos", "cancelled", 1, 1000), skipped)},
		{name: "row 5 a step started and no runner is named", first: run(nil), says: `job "macos" ended as "cancelled"`,
			jobs: list(ok("ref"), ok("build"), rerunJob("macos", "cancelled", 1, 0), skipped)},
		{name: "row 6 cancelled with a runner and no step", first: run(nil), says: `job "macos" ended as "cancelled"`,
			jobs: list(ok("ref"), ok("build"), rerunJob("macos", "cancelled", 0, 1000), skipped)},
		{name: "row 7 a person cancelled the run before a step started", first: run(obj{"conclusion": "cancelled"}), says: `it ended as "cancelled"`},
		{name: "row 8 success", first: run(obj{"conclusion": "success"}), says: `it ended as "success"`, jobs: list(ok("ref"), ok("publish"))},
		{name: "row 9 timed out", first: run(obj{"conclusion": "timed_out"}), says: `it ended as "timed_out"`},
		{name: "row 9 startup failure", first: run(obj{"conclusion": "startup_failure"}), says: `it ended as "startup_failure"`},
		{name: "row 9 no conclusion", first: run(obj{"conclusion": nil}), says: "it ended as null"},
		{name: "row 9 failure and no failed job", first: run(nil), says: "no job of it failed", jobs: list(ok("ref"), ok("publish"))},
		{name: "row 10 re-run by hand before the first reading", first: run(obj{"run_attempt": 2}), says: "attempt 1 is not the last one"},
		{name: "row 10 re-run by hand during the wait", first: run(nil), second: run(obj{"run_attempt": 2, "status": "in_progress", "conclusion": nil}),
			waits: true, says: "attempt 1 is not the last one"},
		{name: "row 10 not completed after the wait", first: run(nil), second: run(obj{"status": "queued", "conclusion": nil}), waits: true, says: "it is not completed"},
		{name: "row 11 the run cannot be read", first: fails, exit: 1, says: "::error::not re-run: the run or its jobs cannot be read"},
		{name: "row 11 the run cannot be read after the wait", first: run(nil), second: fails, waits: true, exit: 1, says: "cannot be read"},
		{name: "row 11 the jobs cannot be read", first: run(nil), jobs: fails, exit: 1, says: "cannot be read"},
		{name: "row 11 the answer is not JSON", first: "<html>", exit: 1, says: "cannot be read"},
		{name: "row 11 no jobs", first: run(nil), jobs: list(), exit: 1, says: "the list of its jobs is not complete"},
		{name: "row 11 an answer without jobs", first: run(nil), jobs: obj{"message": "Not Found"}, exit: 1, says: "the list of its jobs is not complete"},
		{name: "row 11 the run is an empty answer", first: "", exit: 1, says: "the answers are not one run and one list of jobs"},
		{name: "row 11 the run is an empty answer after the wait", first: run(nil), second: "", waits: true, exit: 1, says: "the answers are not one run"},
		{name: "row 11 the run is null", first: "null", exit: 1, says: "the answers are not one run"},
		{name: "row 11 both answers are empty", first: "", jobs: "", exit: 1, says: "the answers are not one run"},
		{name: "row 11 the list of jobs twice", first: run(nil), jobs: twice(noRunner), exit: 1, says: "the answers are not one run"},
		{name: "row 12 a file of another name", first: run(obj{"path": ".github/workflows/other.yml"}), says: `its workflow file is ".github/workflows/other.yml"`},
		{name: "row 12 the release file on a pull request", first: run(obj{"event": "pull_request"}), says: `its event is "pull_request"`},
		{name: "row 12 no event", first: run(obj{"event": nil}), says: "its event is null"},
		{name: "row 12 a fork", first: run(obj{"head_repository": obj{"full_name": "someone/repo"}}), says: "a run of another repository"},
		{name: "row 12 a fork that is gone", first: run(obj{"head_repository": nil}), says: "a run of another repository"},
		{name: "row 13 no run number", id: "-", first: run(nil), exit: 1, says: "::error::not re-run: the event does not name a run"},
		{name: "row 13 a run number that is none", id: "42/../43", first: run(nil), exit: 1, says: "the event does not name a run"},
		{name: "row 13 no attempt", attempt: "-", first: run(nil), exit: 1, says: "the event does not name a run"},
		{name: "row 13 attempt 0", attempt: "0", first: run(nil), exit: 1, says: "the event does not name a run"},
		{name: "row 14 more jobs than one page", first: run(nil), exit: 1, says: "the list of its jobs is not complete",
			jobs: obj{"total_count": 101, "jobs": noRunner["jobs"]}},
		{name: "row 15 GitHub refuses the re-run", first: run(nil), waits: true, reruns: true, refused: true, exit: 1, says: "HTTP 403"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			write := func(name string, v any, mode os.FileMode) {
				b, isText := v.(string)
				if !isText {
					j, err := json.Marshal(v)
					if err != nil {
						t.Fatal(err)
					}
					b = string(j)
				}
				if err := os.WriteFile(filepath.Join(dir, name), []byte(b), mode); err != nil {
					t.Fatal(err)
				}
			}
			if c.second == nil {
				c.second = c.first
			}
			if c.jobs == nil {
				c.jobs = noRunner
			}
			if c.jobs2 == nil {
				c.jobs2 = c.jobs
			}
			for name, v := range map[string]any{"run1": c.first, "run2": c.second, "jobs1": c.jobs, "jobs2": c.jobs2} {
				write(name, v, 0o644)
			}
			write("gh", `#!/bin/sh
echo "gh $*" >> "$STUB/calls"
n=1; [ ! -e "$STUB/slept" ] || n=2
case "$*" in
*rerun-failed-jobs) [ ! -e "$STUB/refused" ] || { echo "HTTP 403" >&2; exit 1; }; exit 0 ;;
*/jobs*) f=jobs$n ;;
*) f=run$n ;;
esac
case $(cat "$STUB/$f") in "`+fails+`") echo "`+fails+`" >&2; exit 1 ;; esac
cat "$STUB/$f"
`, 0o755)
			if c.refused {
				write("refused", "", 0o644)
			}
			write("sleep", "#!/bin/sh\necho \"sleep $*\" >> \"$STUB/calls\"\n: > \"$STUB/slept\"\n", 0o755)
			value := func(given, def string) string {
				switch given {
				case "":
					return def
				case "-":
					return ""
				}
				return given
			}
			cmd := exec.Command(bash, "--noprofile", "--norc", "-eo", "pipefail", "-c", script)
			cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "STUB="+dir, "GITHUB_REPOSITORY="+repo,
				"RUN_ID="+value(c.id, "42"), "ATTEMPT="+value(c.attempt, "1"), "WAIT_MINUTES=15", "MAX_RERUNS=3")
			out, err := cmd.CombinedOutput()
			if _, isExit := err.(*exec.ExitError); err != nil && !isExit {
				t.Fatal(err)
			}
			calls, _ := os.ReadFile(filepath.Join(dir, "calls"))
			if got := strings.Contains(string(calls), "rerun-failed-jobs"); got != c.reruns {
				t.Errorf("re-run: %v, want %v\n%s%s", got, c.reruns, out, calls)
			}
			if c.reruns && strings.Count(string(calls), "gh api -X POST repos/owner/repo/actions/runs/42/rerun-failed-jobs\n") != 1 {
				t.Errorf("not one re-run of the failed jobs of run 42:\n%s", calls)
			}
			if got, want := strings.Contains(string(out), rerun), c.reruns && !c.refused; got != want {
				t.Errorf("it says that it re-ran the jobs: %v, want %v\n%s", got, want, out)
			}
			if got := strings.Contains(string(calls), "sleep 900\n"); got != c.waits {
				t.Errorf("waited 15 minutes: %v, want %v\n%s%s", got, c.waits, out, calls)
			}
			if got := cmd.ProcessState.ExitCode(); got != c.exit {
				t.Errorf("exit %d, want %d\n%s", got, c.exit, out)
			}
			if !strings.Contains(string(out), c.says) {
				t.Errorf("it does not say %q:\n%s", c.says, out)
			}
		})
	}
}
