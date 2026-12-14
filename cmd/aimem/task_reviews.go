package main

// aimem task review: a task's review records (docs/KANBAN-QUICKSTART.md,
// "Review records"). add appends one with the checkout's task credential,
// or, under AIMEM_TEAM_SESSION, as that verified team conversation; list
// reads them. The hub stamps the writer, the team and the context, and
// decides who may write.

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"aimem/internal/mcp"
	"aimem/internal/uuidv7"
)

const taskReviewUsage = `usage: aimem task review add  --task ID --pr URL --head SHA --verdict V --level L --body-file PATH
                             [--owner-risk LINE] [--service S] [--team T] [--attempt A] [--key K]
       aimem task review list --task ID [--json]

add appends a review record to the task: the pull request's URL, the full
commit SHA reviewed (40 or 64 lowercase hex digits), the verdict
(READY_FOR_HUMAN_MERGE, RETURN_TO_IMPLEMENTATION or REVIEW_COULD_NOT_RUN),
the level (low, medium, high, max or ultra), an optional line beginning
OWNER-RISK:, and the Markdown body from the file (at most 64 KiB). The hub
stamps you as the writer, the team and the context. Outside a team
conversation you need an architect or reviewer role in the team (aimem
roles lists yours) and a grant on the task's project, read or write; a
token whose own scope is read-only does not write. Name the team with
--service and --team when you hold roles in more than one. --key makes a
retry safe: the same key and record again answer the first write; without
it each run is a new record. Records are never changed or deleted.

list prints the task's records in their order, one line each, or the hub's
JSON with --json.`

// taskReviewCall runs one review tool; a test replaces it.
var taskReviewCall = mcp.ReviewCommand

func taskCmd(args []string) error {
	return runTask(args, os.Stdout)
}

func runTask(args []string, out io.Writer) error {
	if len(args) > 0 && args[0] == "size" {
		return runTaskSize(args[1:], out)
	}
	usage := errors.New(taskReviewUsage + "\n\n" + taskSizeUsage)
	if len(args) < 2 || args[0] != "review" {
		return usage
	}
	verb := args[1]
	fs := flag.NewFlagSet("aimem task review "+verb, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	task := fs.String("task", "", "")
	asJSON := fs.Bool("json", false, "")
	pr := fs.String("pr", "", "")
	head := fs.String("head", "", "")
	verdict := fs.String("verdict", "", "")
	level := fs.String("level", "", "")
	bodyFile := fs.String("body-file", "", "")
	ownerRisk := fs.String("owner-risk", "", "")
	service := fs.String("service", "", "")
	team := fs.String("team", "", "")
	attempt := fs.String("attempt", "", "")
	key := fs.String("key", "", "")
	if err := fs.Parse(args[2:]); err != nil || fs.NArg() > 0 || *task == "" {
		return usage
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	switch verb {
	case "list":
		if *pr != "" || *head != "" || *verdict != "" || *level != "" || *bodyFile != "" || *ownerRisk != "" || *service != "" || *team != "" || *attempt != "" || *key != "" {
			return usage
		}
		text, err := taskReviewCall(ctx, "list_task_reviews", map[string]any{"id": *task})
		if err != nil {
			return err
		}
		if *asJSON {
			fmt.Fprintln(out, strings.TrimSpace(text))
			return nil
		}
		return printReviews(out, text)
	case "add":
		if *asJSON {
			return usage
		}
		if *pr == "" || *head == "" || *verdict == "" || *level == "" || *bodyFile == "" {
			return fmt.Errorf("add needs --pr, --head, --verdict, --level and --body-file\n\n%s", taskReviewUsage)
		}
		raw, err := os.ReadFile(*bodyFile)
		if err != nil {
			return fmt.Errorf("--body-file: %w", err)
		}
		if !utf8.Valid(raw) || strings.TrimSpace(string(raw)) == "" {
			return errors.New("--body-file must hold the review as UTF-8 text")
		}
		if *key == "" {
			*key = uuidv7.New()
		}
		a := map[string]any{"id": *task, "pull_request": *pr, "head": *head, "verdict": *verdict, "level": *level,
			"body": strings.TrimRight(string(raw), "\r\n"), "idempotency_key": *key}
		// A flag given on the command line goes to the hub as given, an empty
		// one too: a team conversation refuses a team selector that is
		// present at all (D5).
		given := map[string]bool{}
		fs.Visit(func(f *flag.Flag) { given[f.Name] = true })
		if *ownerRisk != "" {
			a["owner_risk"] = *ownerRisk
		}
		for flagName, arg := range map[string]struct{ key, value string }{
			"service": {"service_id", *service}, "team": {"team_id", *team}, "attempt": {"attempt_id", *attempt}} {
			if given[flagName] {
				a[arg.key] = arg.value
			}
		}
		text, err := taskReviewCall(ctx, "add_task_review", a)
		if err != nil {
			return err
		}
		var v reviewLine
		if json.Unmarshal([]byte(text), &v) != nil || v.ID == "" {
			return errors.New("the hub's answer is not a review record")
		}
		fmt.Fprintf(out, "recorded %s\n", v.line())
		return nil
	}
	return usage
}

// reviewLine is what a line shows of a record.
type reviewLine struct {
	ID           string `json:"id"`
	TaskSequence int64  `json:"task_sequence"`
	At           string `json:"at"`
	Writer       struct {
		Name string `json:"name"`
	} `json:"writer"`
	Team struct {
		ServiceID string `json:"service_id"`
		TeamID    string `json:"team_id"`
	} `json:"team"`
	Context struct {
		Mode string `json:"mode"`
		Role string `json:"role"`
	} `json:"context"`
	Changed *struct {
		Form string `json:"form"`
	} `json:"changed"`
	Record struct {
		PullRequest string `json:"pull_request"`
		Subject     struct {
			Value string `json:"value"`
		} `json:"subject"`
		Verdict   string `json:"verdict"`
		Level     string `json:"level"`
		OwnerRisk *struct {
			Line string `json:"line"`
		} `json:"owner_risk"`
	} `json:"record"`
}

func (v reviewLine) line() string {
	ctx := v.Context.Mode
	if v.Context.Role != "" {
		ctx += " " + v.Context.Role
	}
	s := fmt.Sprintf("#%d %s  %s %s  head %s  %s  by %s for %s/%s (%s)  at %s", v.TaskSequence, v.ID, v.Record.Verdict, v.Record.Level,
		v.Record.Subject.Value, v.Record.PullRequest, v.Writer.Name, v.Team.ServiceID, v.Team.TeamID, ctx, v.At)
	if v.Record.OwnerRisk != nil {
		s += "  " + v.Record.OwnerRisk.Line
	}
	if v.Changed != nil {
		s += "  (" + v.Changed.Form + ")"
	}
	return s
}

func printReviews(out io.Writer, text string) error {
	var page struct {
		Reviews []reviewLine `json:"reviews"`
	}
	if err := json.Unmarshal([]byte(text), &page); err != nil || page.Reviews == nil {
		return errors.New("the hub's answer is not a review list")
	}
	if len(page.Reviews) == 0 {
		fmt.Fprintln(out, "no review records")
	}
	for _, v := range page.Reviews {
		fmt.Fprintln(out, v.line())
	}
	return nil
}

// errOlderReviewHub is the admin command's answer from a hub without
// review records.
const errOlderReviewHub = mcp.OlderReviewHub
