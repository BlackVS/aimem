package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"aimem/internal/mcp"
	"aimem/internal/procview"
)

// processDraftCmd is `aimem process draft`: the course check's numbers for
// a goal, from the same reader as the MCP tool process_numbers, so the two
// cannot disagree. It prints a draft with gaps for the writer's judgement
// (Markdown), or with --json the numbers as process_numbers returns them.
// It never posts anything.
func processDraftCmd(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("process draft", flag.ContinueOnError)
	p := projectFlag(fs, "project id (default: current directory's project)")
	goal := fs.String("goal", "", "the goal's epic (default: the project's one open epic with a check)")
	logTask := fs.String("log", "", "the goal's log (default: its \"[goal's log]\" task)")
	since := fs.String("since", "", "the window's start, RFC 3339 (default: the log's last course check, else 24 hours before --until)")
	until := fs.String("until", "", "the window's end, RFC 3339 (default: now)")
	asJSON := fs.Bool("json", false, "print the numbers as JSON, as the MCP tool process_numbers returns them")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("usage: aimem process draft [--goal <epic>] [--log <task>] [--since T] [--until T] [--json] [-p <project>]")
	}
	proj, err := projectOrCurrent(*p)
	if err != nil {
		return err
	}
	raw, _ := json.Marshal(map[string]string{"project": proj, "goal": *goal, "log": *logTask, "since": *since, "until": *until})
	params, err := mcp.NumbersParams(raw, proj)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	n, err := mcp.ProcessNumbersIn(ctx, ".", stateRoot(), params)
	if err != nil {
		return err
	}
	if *asJSON {
		out, err := json.MarshalIndent(n, "", "  ")
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(stdout, string(out))
		return err
	}
	_, err = io.WriteString(stdout, draftText(n))
	return err
}

// draftText is the course check's draft in the trial's six lines, each
// number from the reader, each judgement a marked gap.
func draftText(n *procview.Numbers) string {
	var b strings.Builder
	t := func(x time.Time) string { return x.UTC().Format("2006-01-02 15:04Z") }
	fmt.Fprintf(&b, "**Course check (draft)**: goal %s, window %s to %s (%s), run %s. Only this project's board tasks are counted.\n\n",
		n.Goal.ID, t(n.Window.Since), t(n.Window.Until), n.Window.SinceSource, t(n.GeneratedAt))
	fmt.Fprintf(&b, "1. **The goal:** %s; target: %s. [architect: the criterion]\n", n.Goal.Title, n.Goal.Target)
	d := n.Distance
	var open []string
	for _, f := range d.MandatoryOpen {
		open = append(open, fmt.Sprintf("%s (position %d, %s)", f.ID, f.Position, f.State))
	}
	fmt.Fprintf(&b, "2. **The distance:** %d of %d mandatory features open: %s. Optional: %d of %d open.\n",
		d.MandatoryOpenCount, d.MandatoryTotal, orNone(strings.Join(open, ", ")), d.OptionalOpenCount, d.OptionalTotal)
	if n.NextTask != nil {
		fmt.Fprintf(&b, "3. **The wait:** the task the tiers give is %s (%s): %s. [architect: who holds the wait and why]\n", n.NextTask.ID, n.NextTask.Tier, n.NextTask.Ground)
	} else {
		fmt.Fprintf(&b, "3. **The wait:** %s. [architect: who holds the wait and why]\n", n.NextNote)
	}
	fmt.Fprintf(&b, "4. **The picks:** taken %s; closed %s.\n", perTier(n.Picks.Taken), perTier(n.Picks.Closed))
	for _, p := range n.Picks.Tasks {
		fmt.Fprintf(&b, "   - %s %s %s (%s): %s\n", t(p.At), p.Event, p.ID, p.Tier, p.Title)
	}
	for _, p := range n.Picks.Cancelled {
		fmt.Fprintf(&b, "   - %s cancelled %s (not counted): %s\n", t(p.At), p.ID, p.Title)
	}
	b.WriteString("5. **Out of order:** [architect: judge it]\n")
	w := n.Week
	ratio := w.RatioNote
	if w.Ratio != nil {
		ratio = fmt.Sprintf("%.2f support per path task", *w.Ratio)
	}
	fmt.Fprintf(&b, "6. **The change proposed:** [architect] (Support in %s: %d DONE against %d path DONE, %s; the budget of one for three allows %.2f.)\n\n",
		w.Week, w.SupportDone, w.PathDone, ratio, w.Budget)
	fmt.Fprintf(&b, "Open tasks in the tiers' order (%d; %d undecided):\n", len(n.OpenTasks), len(n.Undecided))
	for _, o := range n.OpenTasks {
		fmt.Fprintf(&b, "- %s %s %s: %s (%s)\n", o.Tier, o.State, o.ID, o.Title, o.Ground)
	}
	for _, o := range n.Undecided {
		fmt.Fprintf(&b, "- undecided %s %s: %s (%s)\n", o.State, o.ID, o.Title, o.Ground)
	}
	for _, m := range n.Unreadable {
		fmt.Fprintf(&b, "- not readable: %s, needed by %s (%s)\n", m.ID, m.Needed, m.Response)
	}
	fmt.Fprintf(&b, "\n%d reads. Rule: %s.\n", n.Reads, n.Rule)
	return b.String()
}

func perTier(m map[string]int) string {
	var parts []string
	for _, k := range []string{procview.Urgent, procview.Path, procview.Next, procview.Support, procview.Undecided} {
		parts = append(parts, fmt.Sprintf("%s %d", k, m[k]))
	}
	return strings.Join(parts, ", ")
}

func orNone(s string) string {
	if s == "" {
		return "none"
	}
	return s
}
