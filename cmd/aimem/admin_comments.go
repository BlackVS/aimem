package main

// aimem admin comments: the hub administrator's redaction and edit of task
// comments (docs/DESIGN-access-control.md, "Redacting a comment"), over the
// hub's TLS listener with the admin token, as aimem reservation recover.
// A list is shown first, and nothing changes without a confirmation.

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"aimem/internal/mcp"
	"aimem/internal/store"
)

const adminUsage = `usage: aimem admin comments find   ID... [hub flags]
       aimem admin comments redact [--reason TEXT] [--yes] ID... [hub flags]
       aimem admin comments edit   --text-file PATH [--reason TEXT] [--yes] ID [hub flags]
       aimem admin reviews  find | redact | edit   (the same, for review records)

The hub administrator's change to a task comment that holds text which must
not be there. Comments are append-only for every agent and ordinary role;
this is the one exception, for the person who administers the hub.

aimem admin reviews does the same for a task's review record: only its
body changes. Its pull request, head, verdict, level, owner risk, writer,
team and context never change. find shows the record's team, verdict and
head besides where it is, and never its body.

find shows where each comment is: project, task, sequence, author, time and
the body's length, never the body. redact replaces each body with a line
saying it was redacted, by whom, when and why. edit replaces one comment's
text with the file's and puts the same line, "edited", before it. Either
way the comment keeps its id, sequence, author and time, and the removed
text is kept nowhere the hub writes.

redact and edit first show what they will change. Without --yes they ask
for "yes" on the terminal; any other answer, or no terminal, changes
nothing. The same change again writes nothing and completes the removal,
so a batch that stopped can be run again. The reason is one line; do not
repeat what you remove.

Each change ends by rewriting the project's store file, so that no freed
page keeps the removed text, and then rebuilding its journal and memory
search indexes. This needs free disk space of up to twice the store's
size, and the project's reads and writes on the hub wait for the whole
time. On a development
machine, a 1 GB store took 11 seconds for the rewrite alone and 85
seconds in all; a hub's disk decides. The command waits up to 10 minutes
for each comment; past that, the answer says the text may remain and the
same command completes it.

IDs may also be given one per line in a file with --ids-file PATH.

Hub flags (after the other arguments), as for aimem reservation recover:
  --hub https://HOST:PORT    the hub's TLS listener (required; http is refused)
  --admin-token-file PATH    a hub-admin bearer on one line, in a file only you
                             can read (required)
  --hub-ca-file PATH         trust only this CA bundle for the hub
  --hub-pin sha256-BASE64    trust only a hub certificate with this SPKI SHA-256

What this does not reach: the session journal and the memories of sessions
that read or wrote the text, the clients' local queues and transcripts, the
hub's backups (the upgrade's own copies of the state included), and another
hub the data was copied to (docs/KANBAN-QUICKSTART.md, "Redact or edit a
comment").`

func adminCmd(args []string) error {
	return runAdmin(args, os.Stdin, os.Stdout, stdinIsTerminal())
}

// stdinIsTerminal reports whether standard input is a character device, so
// a confirmation can be asked there.
func stdinIsTerminal() bool {
	st, err := os.Stdin.Stat()
	return err == nil && st.Mode()&os.ModeCharDevice != 0
}

// adminFound is the lookup's answer.
type adminFound struct {
	// A review record's fields (aimem admin reviews).
	TaskSequence int64  `json:"task_sequence"`
	At           string `json:"at"`
	Verdict      string `json:"verdict"`
	Writer       struct {
		Name string `json:"name"`
	} `json:"writer"`
	Team struct {
		ServiceID string `json:"service_id"`
		TeamID    string `json:"team_id"`
	} `json:"team"`
	Subject struct {
		Value string `json:"value"`
	} `json:"subject"`

	ID        string `json:"id"`
	Project   string `json:"project"`
	TaskID    string `json:"task_id"`
	Sequence  int64  `json:"sequence"`
	CreatedAt string `json:"created_at"`
	BodyBytes int    `json:"body_bytes"`
	Actor     struct {
		Name string `json:"name"`
	} `json:"actor"`
	Changed *struct {
		Form string `json:"form"`
	} `json:"changed"`
	Written bool   `json:"written"`
	Residue string `json:"residue"`
}

func (f adminFound) line() string {
	if f.Verdict != "" {
		s := fmt.Sprintf("%s  project %s  task %s  #%d  by %s  for %s/%s  at %s  %s  head %s  %d bytes", f.ID, f.Project, f.TaskID,
			f.TaskSequence, f.Writer.Name, f.Team.ServiceID, f.Team.TeamID, f.At, f.Verdict, f.Subject.Value, f.BodyBytes)
		if f.Changed != nil {
			s += "  (" + f.Changed.Form + ")"
		}
		return s
	}
	s := fmt.Sprintf("%s  project %s  task %s  #%d  by %s  at %s  %d bytes", f.ID, f.Project, f.TaskID, f.Sequence, f.Actor.Name, f.CreatedAt, f.BodyBytes)
	if f.Changed != nil {
		s += "  (" + f.Changed.Form + ")"
	}
	return s
}

func runAdmin(args []string, stdin io.Reader, out io.Writer, terminal bool) error {
	usage := fmt.Errorf("%s", adminUsage)
	if len(args) < 2 || args[0] != "comments" && args[0] != "reviews" {
		return usage
	}
	kind, verb := args[0], args[1]
	noun := map[string]string{"comments": "comment", "reviews": "review record"}[kind]
	fs := flag.NewFlagSet("aimem admin "+kind+" "+verb, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	hub := fs.String("hub", "", "")
	tokenFile := fs.String("admin-token-file", "", "")
	caFile := fs.String("hub-ca-file", "", "")
	pin := fs.String("hub-pin", "", "")
	reason := fs.String("reason", "", "")
	textFile := fs.String("text-file", "", "")
	idsFile := fs.String("ids-file", "", "")
	yes := fs.Bool("yes", false, "")
	// IDs and flags may come in any order: parse, take one ID, go on.
	var pos []string
	for rest := args[2:]; ; {
		if err := fs.Parse(rest); err != nil {
			return fmt.Errorf("%v\n\n%s", err, adminUsage)
		}
		if rest = fs.Args(); len(rest) == 0 {
			break
		}
		pos, rest = append(pos, rest[0]), rest[1:]
	}
	ids, err := adminIDs(pos, *idsFile)
	if err != nil {
		return err
	}
	if len(ids) == 0 {
		return usage
	}
	body := map[string]any{}
	switch verb {
	case "find":
		if *reason != "" || *textFile != "" || *yes {
			return usage
		}
	case "redact":
		if *textFile != "" {
			return fmt.Errorf("redact takes no --text-file; use edit to keep part of a %s", noun)
		}
		body["form"] = "redacted"
	case "edit":
		if len(ids) != 1 || *textFile == "" {
			return fmt.Errorf("edit takes one %s ID and --text-file", noun)
		}
		raw, err := os.ReadFile(*textFile)
		if err != nil {
			return fmt.Errorf("--text-file: %w", err)
		}
		if !utf8.Valid(raw) || strings.TrimSpace(string(raw)) == "" {
			return errors.New("--text-file must hold the new text as UTF-8; an edit that leaves no text is a redaction")
		}
		body["form"], body["text"] = "edited", strings.TrimRight(string(raw), "\r\n")
	default:
		return usage
	}
	if verb != "find" && *reason != "" {
		body["reason"] = *reason
	}
	c, err := newIdentityClient(*hub, *tokenFile, *caFile, *pin)
	if err != nil {
		return err
	}
	// A change waits for the hub's rewrite of the project's store.
	c.http.Timeout = adminCommentWait

	// The list first: where each one is, never its text.
	var found []string
	missing := 0
	for _, id := range ids {
		f, status, err := adminCall(c, http.MethodGet, "/v1/admin/"+kind+"/"+url.PathEscape(id), nil)
		switch {
		case err != nil && verb != "find":
			// Every lookup comes before the first change.
			return fmt.Errorf("%w\nno change was attempted in this run", err)
		case err != nil:
			return err
		case status == http.StatusNotFound:
			missing++
			fmt.Fprintf(out, "%s  not found\n", id)
		default:
			found = append(found, id)
			fmt.Fprintln(out, f.line())
		}
	}
	if verb == "find" {
		if missing > 0 {
			return fmt.Errorf("%d of %d %ss not found", missing, len(ids), noun)
		}
		return nil
	}
	if len(found) == 0 {
		return fmt.Errorf("no %s to change", noun)
	}
	if !*yes {
		if !terminal {
			fmt.Fprintf(out, "Nothing changed: %s %d %ss with --yes, or answer at a terminal.\n", verb, len(found), noun)
			return nil
		}
		fmt.Fprintf(out, "%s %d %ss? The removed text cannot be recovered. Type yes: ", verb, len(found), noun)
		answer, _ := bufio.NewReader(stdin).ReadString('\n')
		if strings.TrimSpace(answer) != "yes" {
			fmt.Fprintln(out, "Nothing changed.")
			return nil
		}
	}

	// The change, one at a time; a stop names what was written,
	// what was already so, and what is not confirmed.
	var changed, already []string
	residue := false
	past := map[string]string{"redact": "redacted", "edit": "edited"}[verb]
	for i, id := range found {
		f, _, err := adminCall(c, http.MethodPost, "/v1/admin/"+kind+"/"+url.PathEscape(id)+"/change", body)
		if err != nil {
			return fmt.Errorf("%w\nchanged: %s\nalready so: %s\nnot confirmed: %s\nThe same command again changes only what is left.",
				err, orNoneList(changed), orNoneList(already), strings.Join(found[i:], " "))
		}
		state := "already so, unchanged"
		if f.Written {
			changed, state = append(changed, id), past
		} else {
			already = append(already, id)
		}
		if f.Residue != "" {
			residue = true
			state += ", but the removed text may remain in the hub's store file"
		}
		fmt.Fprintf(out, "%s  %s\n", id, state)
	}
	switch {
	case residue:
		return errors.New("the removed text may remain in a project's store file: run the same command again to complete it")
	case missing > 0:
		return fmt.Errorf("%d of %d %ss not found", missing, len(ids), noun)
	}
	return nil
}

// adminCommentWait is how long the command waits for one change: the hub's
// bound for the residue steps, and room for the write and the answer.
const adminCommentWait = store.ScrubBound + 2*time.Minute

// adminIDs reads the comment IDs from the arguments and an optional file.
func adminIDs(args []string, file string) ([]string, error) {
	ids := append([]string{}, args...)
	if file != "" {
		raw, err := os.ReadFile(file)
		if err != nil {
			return nil, fmt.Errorf("--ids-file: %w", err)
		}
		for _, l := range strings.Split(string(raw), "\n") {
			if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "#") {
				ids = append(ids, l)
			}
		}
	}
	return ids, nil
}

// adminCall sends one request and decodes the answer; a refusal other than
// not found is an error.
func adminCall(c *identityClient, method, path string, body any) (adminFound, int, error) {
	var raw []byte
	if body != nil {
		var err error
		if raw, err = mcp.PlainJSON(body); err != nil {
			return adminFound{}, 0, err
		}
	}
	status, data, err := c.doKeyed(method, path, raw, "")
	if err != nil {
		return adminFound{}, 0, err
	}
	var f adminFound
	switch status {
	case http.StatusOK:
		if err := json.Unmarshal(data, &f); err != nil {
			return f, status, errors.New("unreadable answer from the hub")
		}
		return f, status, nil
	case http.StatusNotFound:
		// A hub before review records answers from its route mux.
		if strings.HasPrefix(path, "/v1/admin/reviews/") && !bytes.Contains(data, []byte(`"error"`)) {
			return f, status, errors.New(errOlderReviewHub)
		}
		if method == http.MethodGet {
			return f, status, nil
		}
	}
	return f, status, c.hubRefusal(status, data)
}

func orNoneList(ids []string) string {
	if len(ids) == 0 {
		return "none"
	}
	return strings.Join(ids, " ")
}
