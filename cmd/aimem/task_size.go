package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"aimem/internal/mcp"
	"aimem/internal/store"
	"aimem/internal/uuidv7"
)

const taskSizeUsage = `usage: aimem task size --task ID --size XS|S|M|L|XL|clear --revision N [--key K] [--json]

Sets the task's typed size, or clears it, through triage: the same right as
triage_task (in a team conversation, the coordinator only), refused while
the task is reserved, managed by a team or archived. --revision is the
revision you read; a stale one is refused with the current task. A size
written in a title is free text and never read. --key makes a retry safe.`

// taskTriageCall runs triage_task; a test replaces it.
var taskTriageCall = mcp.TriageCommand

func runTaskSize(args []string, out io.Writer) error {
	usage := errors.New(taskSizeUsage)
	fs := flag.NewFlagSet("aimem task size", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	task := fs.String("task", "", "")
	size := fs.String("size", "", "")
	revision := fs.Int64("revision", 0, "")
	key := fs.String("key", "", "")
	asJSON := fs.Bool("json", false, "")
	if err := fs.Parse(args); err != nil || fs.NArg() > 0 || *task == "" || *size == "" || *revision < 1 {
		return usage
	}
	value := *size
	switch {
	case value == "clear":
		value = ""
	case !store.ValidTaskSize(value):
		return fmt.Errorf("--size must be one of XS, S, M, L, XL (exactly, uppercase) or clear, not %q", value)
	}
	if *key == "" {
		*key = uuidv7.New()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	text, err := taskTriageCall(ctx, map[string]any{"id": *task, "expected_revision": *revision, "size": value, "idempotency_key": *key})
	if err != nil {
		if strings.Contains(err.Error(), `unknown field "size"`) {
			return fmt.Errorf("the hub predates typed task sizes (it refused the size field): %w", err)
		}
		return err
	}
	if *asJSON {
		fmt.Fprintln(out, strings.TrimSpace(text))
		return nil
	}
	var t struct {
		ID       string `json:"id"`
		Revision int64  `json:"revision"`
		Size     string `json:"size"`
	}
	if json.Unmarshal([]byte(text), &t) != nil || t.ID == "" {
		return errors.New("the hub's answer is not a task")
	}
	shown := t.Size
	if shown == "" {
		shown = "not set"
	}
	fmt.Fprintf(out, "task %s revision %d: size %s\n", t.ID, t.Revision, shown)
	return nil
}
