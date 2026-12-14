package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"aimem/internal/adapter"
	"aimem/internal/confine"
	"aimem/internal/ident"
	"aimem/internal/redact"
)

const (
	// handoffMarker separates the current state (above) from history
	// (below) in docs/SESSION-STATE.md; compact moves what is below it.
	handoffMarker    = "<!-- aimem: history below -->"
	handoffLineLimit = 50
	// A trailing closing section (handoffClosingNames) longer than this is
	// not a pick-up line but a section compact treats like any other.
	handoffTailMaxLines = 10
	// The summary block --summarize adds, at most.
	handoffSummaryMaxLines = 12
	handoffSummaryMaxBytes = 1024
)

func handoffCmd(args []string) error {
	usage := "usage: aimem handoff compact [--file docs/SESSION-STATE.md] [--lines N] [--summarize] [--dry-run]\n" +
		"A file without the line " + handoffMarker + " keeps its head within the limits and a closing section of up to " +
		fmt.Sprint(handoffTailMaxLines) + " lines whose heading is one of: " + strings.Join(handoffClosingNames, ", ") + " (any case)."
	if len(args) == 0 || args[0] != "compact" {
		return fmt.Errorf("%s", usage)
	}
	fs := flag.NewFlagSet("handoff compact", flag.ExitOnError)
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), usage)
		fs.PrintDefaults()
	}
	file := fs.String("file", filepath.Join("docs", "SESSION-STATE.md"), "the handoff to compact")
	lines := fs.Int("lines", handoffLineLimit, "line limit for the current state when the file has no marker")
	summarize := fs.Bool("summarize", false, "add a short summary of the moved part, written by the curation backend")
	backend := fs.String("backend", envOr("AIMEM_CURATE_BACKEND", "claude"), "summary backend for an unbound model: claude or openai")
	model := fs.String("model", "", "summary model (default: AIMEM_CURATE_MODEL, else haiku for the claude backend)")
	dry := fs.Bool("dry-run", false, "print what would move and write nothing")
	fs.Parse(args[1:])

	archive := filepath.Join(filepath.Dir(*file), "SESSION-STATE-ARCHIVE.md")
	// A handoff inside the checkout is never read or rewritten through a
	// link there, nor named by a spelling that could pass one; a handoff
	// named outside the checkout is the caller's own choice.
	for _, p := range []string{*file, archive} {
		if err := confine.Check(ident.ProjectDir("."), p); err != nil && !errors.Is(err, confine.ErrOutside) {
			return err
		}
	}
	raw, err := os.ReadFile(*file)
	if err != nil {
		return fmt.Errorf("no handoff to compact: %w", err)
	}
	body := strings.TrimPrefix(string(raw), "\xef\xbb\xbf")
	// A handoff that has not reached the hub is said here too, since
	// compact rewrites the file whose text the hub is missing.
	if line := handoffUnpublishedLine(*file); line != "" {
		fmt.Println(line)
	}
	var reserveLines, reserveBytes int
	if *summarize {
		// The summary block, with its heading and blank lines.
		reserveLines, reserveBytes = handoffSummaryMaxLines+3, handoffSummaryMaxBytes+128
	}
	plan := planCompact(body, *lines, handoffInjectLimit, reserveLines, reserveBytes)
	if plan.marker && (countLines(plan.current) > *lines || len(plan.current) > handoffInjectLimit) {
		fmt.Printf("warning: the current state above %s is %d lines, %d bytes, over %d lines or %d bytes; "+
			"compact moves only what is below the line, so shorten the current state itself.\n",
			handoffMarker, countLines(plan.current), len(plan.current), *lines, handoffInjectLimit)
	}
	if plan.moved == "" {
		fmt.Printf("aimem handoff compact: %s is already compact (%d lines, %d bytes); nothing moved.\n",
			*file, countLines(body), len(body))
		return nil
	}

	now := time.Now().UTC()
	heading := fmt.Sprintf("## Archived %s from %s", now.Format("2006-01-02 15:04Z"), filepath.ToSlash(*file))
	fmt.Printf("aimem handoff compact: moving lines %d-%d of %s (%d lines, %d bytes) to %s under %q.\n",
		plan.first, plan.last, *file, countLines(plan.moved), len(plan.moved), archive, heading)
	if hs := markdownHeadings(plan.moved); len(hs) > 0 {
		fmt.Printf("moved headings: %s\n", strings.Join(hs, "; "))
	}

	summary := ""
	if *summarize && *dry {
		fmt.Println("summary: not requested in a dry run.")
	} else if *summarize {
		head := "## Summary of archived history (" + now.Format("2006-01-02") + ")" + plan.eol + plan.eol
		// The room left for its bullet lines once the block's heading and
		// blank lines and the marker line are counted: the result stays
		// within both limits, also above a marker, where nothing was cut.
		roomLines := min(*lines-strings.Count(plan.current, "\n")-4, handoffSummaryMaxLines)
		roomBytes := min(handoffInjectLimit-len(plan.current)-len(handoffMarker)-len(head)-3*len(plan.eol), handoffSummaryMaxBytes)
		s, why := "", "no room left within the limits"
		if roomLines > 0 && roomBytes > 0 {
			s, why = handoffSummary(plan.moved, *model, *backend, roomLines, roomBytes, len(plan.eol))
		}
		if why != "" {
			fmt.Printf("summary: not added (%s); the moved part is archived only.\n", why)
		} else {
			summary = head + strings.ReplaceAll(s, "\n", plan.eol) + plan.eol + plan.eol
			fmt.Printf("summary: added %d lines to the current state.\n", countLines(s))
		}
	}
	current := insertBeforePickUp(plan.current, summary, plan.closing)
	out := current + handoffMarker + plan.eol
	if *dry {
		fmt.Printf("dry run: would keep %d lines (%d bytes); nothing written.\n", countLines(out), len(out))
		return nil
	}

	// The handoff is rewritten only while it still holds the text this run
	// read: the hub's answer and a summary take time, and an edit saved
	// meanwhile must not be lost. It is checked before each write.
	unchanged := func() error {
		now, err := os.ReadFile(*file)
		if err != nil {
			return err
		}
		if !bytes.Equal(now, raw) {
			return fmt.Errorf("%s changed while compact was running; nothing more written, run it again", *file)
		}
		return nil
	}
	if err := unchanged(); err != nil {
		return err
	}
	// The archive first: a run that stops between the two writes leaves
	// the history in both files, and the rerun finds it already archived.
	old, err := os.ReadFile(archive)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if strings.HasSuffix(strings.TrimRight(string(old), "\r\n"), plan.moved) {
		fmt.Printf("%s already ends with this block; not appended again.\n", archive)
	} else {
		a := string(old)
		if a == "" {
			a = "# Session state archive" + plan.eol + plan.eol +
				"History moved out of " + filepath.ToSlash(*file) + " by `aimem handoff compact`. It is never injected into a session." + plan.eol
		}
		a = strings.TrimRight(a, "\r\n") + plan.eol + plan.eol + heading + plan.eol + plan.eol + plan.moved + plan.eol
		if err := writeFileAtomic(archive, []byte(a)); err != nil {
			return err
		}
	}
	if err := unchanged(); err != nil {
		return err
	}
	if err := writeFileAtomic(*file, []byte(out)); err != nil {
		return err
	}
	fmt.Printf("kept %d lines (%d bytes) in %s; history goes below the line %s.\n", countLines(out), len(out), *file, handoffMarker)
	return nil
}

// compactPlan is how compact splits a handoff. current is the new current
// state without the marker line; moved is the history to archive, trimmed
// of blank lines at either end ("" when nothing moves); first and last are
// its 1-based line range in the file. closing is the byte offset in current
// of the closing section the cut kept, or -1 when the plan did not cut one.
type compactPlan struct {
	current, moved string
	first, last    int
	eol            string
	marker         bool // the file has the marker line
	closing        int
}

// planCompact splits body. With the marker, everything below it moves.
// Without one, a file within lineLimit and byteLimit stays as it is;
// otherwise the current state is the head that fits the limits less the
// reserve (room for a summary block), ending
// before a heading or blank line where one falls in its second half, plus
// a short trailing closing section, and the rest moves.
func planCompact(body string, lineLimit, byteLimit, reserveLines, reserveBytes int) compactPlan {
	p := compactPlan{eol: "\n", closing: -1}
	if strings.Contains(body, "\r\n") {
		p.eol = "\r\n"
	}
	lines := strings.SplitAfter(body, "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	if len(lines) > 0 && !strings.HasSuffix(lines[len(lines)-1], "\n") {
		lines[len(lines)-1] += p.eol
	}
	for i, l := range lines {
		if strings.TrimSpace(l) == handoffMarker {
			p.current, p.marker = strings.Join(lines[:i], ""), true
			p.setMoved(lines, i+1, len(lines))
			return p
		}
	}
	if len(lines) <= lineLimit && len(body) <= byteLimit {
		p.current = body
		return p
	}
	// The closing section starts at the first closing line in the last
	// handoffTailMaxLines lines, so a "Next:" line inside it is not taken
	// for its start.
	pre, tail := lines, []string(nil)
	if i := firstPickUp(lines, handoffTailMaxLines); i >= 0 {
		pre, tail = lines[:i], lines[i:]
	}
	tailText := strings.Join(tail, "")
	// The marker line and up to two blank lines are added around the tail.
	budgetLines := lineLimit - reserveLines - len(tail) - 3
	budgetBytes := byteLimit - reserveBytes - len(tailText) - len(handoffMarker) - 3*len(p.eol)
	n, size := 0, 0
	for n < len(pre) && n < budgetLines && size+len(pre[n]) <= budgetBytes {
		size += len(pre[n])
		n++
	}
	if n < len(pre) {
		n = cutBoundary(pre, n)
	}
	head := strings.Join(pre[:n], "")
	if head != "" && !strings.HasSuffix(head, p.eol+p.eol) && tailText != "" {
		head += p.eol
	}
	p.current = head + tailText
	if tail != nil {
		p.closing = len(head)
	}
	p.setMoved(pre, n, len(pre))
	if p.moved == "" {
		p.current, p.closing = body, -1
	}
	if p.current != "" && !strings.HasSuffix(p.current, p.eol+p.eol) {
		p.current += p.eol
	}
	return p
}

// cutBoundary moves a cut before line n back to the nearest heading in the
// second half of the head, so no section is split and no heading is left
// without its body, or else to the nearest blank line there.
func cutBoundary(lines []string, n int) int {
	for _, boundary := range []func(string) bool{
		func(l string) bool { return strings.HasPrefix(l, "#") },
		func(l string) bool { return l == "" },
	} {
		for j := n; j > n/2; j-- {
			if boundary(strings.TrimSpace(lines[j])) {
				return j
			}
		}
	}
	return n
}

// setMoved sets the moved text to lines[from:to] without the blank lines at
// either end, and its 1-based line range.
func (p *compactPlan) setMoved(lines []string, from, to int) {
	for from < to && strings.TrimSpace(lines[from]) == "" {
		from++
	}
	for to > from && strings.TrimSpace(lines[to-1]) == "" {
		to--
	}
	if from == to {
		return
	}
	p.moved = strings.TrimRight(strings.Join(lines[from:to], ""), "\r\n")
	p.first, p.last = from+1, to
}

// handoffClosingNames are the names of a handoff's closing section, the
// one compact keeps after the head, matched without regard to case.
var handoffClosingNames = []string{"Pick up here", "Pick up", "Exact next action", "Next action", "Next", "Next steps"}

// isPickUp reports whether a line opens the handoff's closing section, as a
// heading or as a bold or plain lead-in: one of handoffClosingNames, alone
// or followed by a colon, a parenthesis or a dash ("## Next steps",
// "**Exact next action:** ...", "Next (Monday)"), but not a longer phrase
// that only starts with a name ("## Next week"). "Pick up here" matches with
// any continuation, as it did before the other names.
func isPickUp(line string) bool {
	l := strings.ToLower(strings.TrimLeft(strings.TrimSpace(line), "#*_ "))
	if strings.HasPrefix(l, "pick up here") {
		return true // as before the other names existed: any continuation
	}
	for _, name := range handoffClosingNames {
		rest, ok := strings.CutPrefix(l, strings.ToLower(name))
		if !ok {
			continue
		}
		rest = strings.TrimLeft(rest, "*_# ")
		if rest == "" || strings.ContainsAny(rest[:1], ":(-") || strings.HasPrefix(rest, "—") || strings.HasPrefix(rest, "–") {
			return true
		}
	}
	return false
}

// insertBeforePickUp puts block before the current state's closing
// section, or at its end when it has none. closing is where the plan put
// that section (-1 when it cut none); otherwise, as above a marker, the
// section is looked for among the last lines, trailing blank lines aside.
func insertBeforePickUp(current, block string, closing int) string {
	if block == "" {
		return current
	}
	if closing >= 0 {
		return current[:closing] + block + current[closing:]
	}
	lines := strings.SplitAfter(current, "\n")
	end := len(lines)
	for end > 0 && strings.TrimSpace(lines[end-1]) == "" {
		end--
	}
	if i := firstPickUp(lines[:end], handoffTailMaxLines); i >= 0 {
		return strings.Join(lines[:i], "") + block + strings.Join(lines[i:], "")
	}
	return current + block
}

// firstPickUp returns the index of the first line among the last window
// lines (never the first line) that opens a closing section, or -1.
func firstPickUp(lines []string, window int) int {
	for i := max(1, len(lines)-window); i < len(lines); i++ {
		if isPickUp(lines[i]) {
			return i
		}
	}
	return -1
}

// handoffSummary asks the curation backend for a short summary of the moved
// history. The text is redacted before it leaves the machine. It returns a
// reason instead when there is no backend or the call fails. The summary
// is at most maxLines lines and maxBytes bytes with eolLen-byte line ends.
func handoffSummary(moved, model, backend string, maxLines, maxBytes, eolLen int) (string, string) {
	syn, _, err := curateBackend(stateRoot(), model, backend)
	if err != nil {
		return "", "no curation backend: " + err.Error()
	}
	text, _ := redact.String(moved, 64<<10)
	prompt := "Below is history being moved out of a coding project's session handoff into an archive. " +
		"Summarize it in at most 8 short Markdown bullet lines, each starting with \"- Done:\", \"- Decision:\" or \"- Open:\". " +
		"Keep commit hashes, PR numbers, task IDs and file paths exact. Output only the bullet lines.\n\n<history>\n" +
		text + "\n</history>\n"
	out, _, err := syn.Complete(prompt)
	if err != nil {
		return "", "the curation backend failed: " + llmClip(err.Error())
	}
	s := clipSummary(out, maxLines, maxBytes, eolLen)
	if s == "" {
		return "", "the curation backend returned no summary"
	}
	return s, ""
}

// clipSummary keeps the non-empty lines of out, outside code fences, within
// maxLines lines and maxBytes bytes (each line counted with an eolLen-byte
// end), as valid UTF-8.
func clipSummary(out string, maxLines, maxBytes, eolLen int) string {
	var kept []string
	size := 0
	for _, l := range strings.Split(strings.ToValidUTF8(out, ""), "\n") {
		l = strings.TrimRight(l, "\r \t")
		if strings.TrimSpace(l) == "" || strings.HasPrefix(strings.TrimSpace(l), "```") {
			continue
		}
		if len(kept) == maxLines || size+len(l)+eolLen > maxBytes {
			break
		}
		kept = append(kept, l)
		size += len(l) + eolLen
	}
	return strings.Join(kept, "\n")
}

func llmClip(s string) string {
	if len(s) > 200 {
		return strings.ToValidUTF8(s[:200], "") + "..."
	}
	return s
}

func countLines(s string) int {
	if s == "" {
		return 0
	}
	return strings.Count(strings.TrimRight(s, "\r\n"), "\n") + 1
}

// markdownHeadings lists the Markdown headings in s, outside code fences.
func markdownHeadings(s string) []string {
	var hs []string
	fence := false
	for _, l := range strings.Split(s, "\n") {
		t := strings.TrimSpace(l)
		if strings.HasPrefix(t, "```") {
			fence = !fence
			continue
		}
		if !fence && strings.HasPrefix(t, "#") {
			hs = append(hs, t)
		}
	}
	return hs
}

// handoffUnpublishedLine is the unpublished line for file when it is this
// checkout's bound handoff, "" otherwise or when nothing waits.
func handoffUnpublishedLine(file string) string {
	dir := ident.ProjectDir(".")
	id, err := ident.ProjectID(dir)
	if err != nil {
		return ""
	}
	bound, _ := docsBindings(dir)
	rel := bound[ident.HandoffName]
	a, err1 := filepath.Abs(file)
	b, err2 := filepath.Abs(filepath.Join(dir, filepath.FromSlash(rel)))
	if rel == "" || err1 != nil || err2 != nil || !strings.EqualFold(filepath.Clean(a), filepath.Clean(b)) {
		return ""
	}
	c := adapter.NewClient(stateRoot())
	st := c.DocSyncOf(id, dir, ident.HandoffName)
	line := unpublishedLine(rel, ident.HandoffName, st)
	if line == "" {
		return ""
	}
	return line + hubRevisionNote(c, dir, id, ident.HandoffName)
}

// hubRevisionNote names the hub's current revision of a document, read in
// one request bounded by compactHubWait. When the hub does not answer in
// that time the note says so, and compact goes on without it.
func hubRevisionNote(c *adapter.Client, dir, id, name string) string {
	hubName, err := ident.ProjectHubNameStrict(dir)
	if err != nil {
		return ""
	}
	_, hub := adapter.ResolveHub(stateRoot(), hubName)
	if hub == nil {
		return ""
	}
	doc, err := c.WithDeadline(time.Now().Add(compactHubWait)).GetHubDoc(hub, id, name, 0)
	switch {
	case errors.As(err, new(adapter.DocNotFoundError)):
		return " The hub holds no copy of it yet."
	case errors.Is(err, context.DeadlineExceeded) || os.IsTimeout(err):
		return fmt.Sprintf(" The hub did not answer within %s, so its current revision is not shown.", compactHubWait)
	case err != nil:
		return fmt.Sprintf(" The hub's current revision could not be read (%v).", err)
	case doc.Deleted:
		return " The hub holds no live copy of it."
	}
	return fmt.Sprintf(" The hub holds rev %d (%s by %s).", doc.Rev, doc.UpdatedAt, doc.UpdatedBy)
}

// compactHubWait bounds compact's one hub request (a variable so a test
// can hold the hub without waiting on real time).
var compactHubWait = 1500 * time.Millisecond
