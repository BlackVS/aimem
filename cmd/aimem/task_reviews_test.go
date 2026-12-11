package main

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aimem/internal/store"
)

const cliReviewHead = "0123456789abcdef0123456789abcdef01234567"

// aimem task review maps its flags onto the tools' arguments, reads the
// body from its file, makes a key when none is given, and prints one line
// per record; a usage error reaches no hub.
func TestTaskReviewCLI(t *testing.T) {
	var calls []map[string]any
	var names []string
	answer := map[string]string{
		"add_task_review": `{"id":"r1","task_sequence":3,"at":"2026-12-11T10:00:00Z","writer":{"name":"carol"},"team":{"service_id":"aicrew-example","team_id":"T"},` +
			`"context":{"mode":"personal"},"changed":null,"record":{"pull_request":"https://forge.example/o/r/pull/4","subject":{"kind":"head","value":"` + cliReviewHead + `"},` +
			`"verdict":"READY_FOR_HUMAN_MERGE","level":"high","owner_risk":{"line":"OWNER-RISK: the cache"}}}`,
		"list_task_reviews": `{"reviews":[{"id":"r0","task_sequence":1,"at":"2026-12-11T09:00:00Z","writer":{"name":"dan"},"team":{"service_id":"aicrew-example","team_id":"T"},` +
			`"context":{"mode":"team","role":"worker"},"changed":{"form":"redacted"},"record":{"pull_request":"https://forge.example/o/r/pull/4","subject":{"kind":"head","value":"` + cliReviewHead + `"},` +
			`"verdict":"RETURN_TO_IMPLEMENTATION","level":"medium","owner_risk":null}}]}`,
	}
	saved := taskReviewCall
	t.Cleanup(func() { taskReviewCall = saved })
	taskReviewCall = func(_ context.Context, name string, args map[string]any) (string, error) {
		names, calls = append(names, name), append(calls, args)
		return answer[name], nil
	}
	body := filepath.Join(t.TempDir(), "review.md")
	if err := os.WriteFile(body, []byte("No blocker.\r\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) (string, error) {
		var out bytes.Buffer
		err := runTask(args, &out)
		return out.String(), err
	}

	for _, bad := range [][]string{
		{"review"},
		{"review", "add", "--task", "01a2"},
		{"review", "list"},
		{"review", "list", "--task", "01a2", "--verdict", "x"},
		{"review", "add", "--task", "01a2", "--json"},
		{"comment", "add", "--task", "01a2"},
		{"review", "remove", "--task", "01a2"},
	} {
		if _, err := run(bad...); err == nil {
			t.Fatalf("%v: no usage error", bad)
		}
	}
	if len(calls) != 0 {
		t.Fatalf("a usage error reached the hub: %v", names)
	}

	out, err := run("review", "add", "--task", "01a2", "--pr", "https://forge.example/o/r/pull/4", "--head", cliReviewHead, "--verdict", "READY_FOR_HUMAN_MERGE",
		"--level", "high", "--body-file", body, "--owner-risk", "OWNER-RISK: the cache", "--team", "T", "--key", "k1")
	if err != nil || !strings.Contains(out, "recorded #3 r1  READY_FOR_HUMAN_MERGE high  head "+cliReviewHead) || !strings.Contains(out, "OWNER-RISK: the cache") {
		t.Fatalf("add: %v\n%s", err, out)
	}
	a := calls[0]
	if names[0] != "add_task_review" || a["id"] != "01a2" || a["body"] != "No blocker." || a["idempotency_key"] != "k1" || a["team_id"] != "T" ||
		a["owner_risk"] != "OWNER-RISK: the cache" || a["head"] != cliReviewHead || a["service_id"] != nil || a["attempt_id"] != nil {
		t.Fatalf("add's arguments: %v", a)
	}
	// Without --key, each run makes its own.
	for range 2 {
		if _, err := run("review", "add", "--task", "01a2", "--pr", "u", "--head", "h", "--verdict", "v", "--level", "l", "--body-file", body); err != nil {
			t.Fatal(err)
		}
	}
	if k1, k2 := calls[1]["idempotency_key"], calls[2]["idempotency_key"]; k1 == "" || k1 == k2 {
		t.Fatalf("generated keys: %v %v", k1, k2)
	}
	// A flag given empty goes to the hub as given (D5: a team conversation
	// refuses a selector that is present); one not given is not sent.
	if _, err := run("review", "add", "--task", "01a2", "--pr", "u", "--head", "h", "--verdict", "v", "--level", "l", "--body-file", body, "--team", "", "--service", ""); err != nil {
		t.Fatal(err)
	}
	if a := calls[len(calls)-1]; a["team_id"] != "" || a["service_id"] != "" || a["owner_risk"] != nil || a["attempt_id"] != nil {
		t.Fatalf("empty flags: %v", a)
	}
	if _, ok := calls[1]["team_id"]; ok {
		t.Fatalf("a flag not given was sent: %v", calls[1])
	}
	out, err = run("review", "list", "--task", "01a2")
	if err != nil || !strings.Contains(out, "#1 r0  RETURN_TO_IMPLEMENTATION medium") || !strings.Contains(out, "(team worker)") || !strings.Contains(out, "(redacted)") {
		t.Fatalf("list: %v\n%s", err, out)
	}
	out, err = run("review", "list", "--task", "01a2", "--json")
	if err != nil || strings.TrimSpace(out) != answer["list_task_reviews"] {
		t.Fatalf("list --json: %v\n%s", err, out)
	}
	// The tool's refusal is the command's error, as the hub said it.
	taskReviewCall = func(context.Context, string, map[string]any) (string, error) {
		return "", errors.New(errOlderReviewHub)
	}
	if _, err := run("review", "list", "--task", "01a2"); err == nil || err.Error() != "the hub does not support review records: upgrade the hub to a release with review records" {
		t.Fatalf("an older hub: %v", err)
	}
}

// aimem admin reviews finds a record without its body and changes the body
// only on confirmation, as aimem admin comments does for a comment.
func TestAdminReviewsCLI(t *testing.T) {
	g := newIdentityCLIRig(t, nil)
	db, err := g.reg.Open("alpha")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetMeta(store.TasksMetaKey, "on"); err != nil {
		t.Fatal(err)
	}
	actor := store.TaskActor{Kind: "admin", Name: "carol"}
	task, err := db.CreateTask(store.TaskContent{Title: "reviewed", State: "READY"}, actor, "t1")
	if err != nil {
		t.Fatal(err)
	}
	rec := store.ReviewRecord{PullRequest: "https://forge.example/o/r/pull/4", Subject: store.ReviewSubject{Kind: "head", Value: cliReviewHead},
		Verdict: "READY_FOR_HUMAN_MERGE", Level: "high", Body: "a jabberwick slipped in"}
	v, err := db.AddTaskReview(task.ID, rec, store.ReviewTeam{ServiceID: "aicrew-example", TeamID: "T"}, store.ReviewContext{Mode: store.ReviewModePersonal}, actor, "r1")
	if err != nil {
		t.Fatal(err)
	}
	run := func(stdin string, terminal bool, args ...string) (string, error) {
		full := append(append([]string{"reviews"}, args...), "--hub", g.ts.URL, "--admin-token-file", g.tokenFile, "--hub-ca-file", g.caFile)
		var out bytes.Buffer
		err := runAdmin(full, strings.NewReader(stdin), &out, terminal)
		return out.String(), err
	}
	unknown := "01a00000-0000-7000-8000-000000000000"
	out, err := run("", false, "find", v.ID, unknown)
	if err == nil || !strings.Contains(err.Error(), "1 of 2 review records not found") || strings.Contains(out, "jabberwick") ||
		!strings.Contains(out, v.ID+"  project alpha  task "+task.ID+"  #1  by carol  for aicrew-example/T") || !strings.Contains(out, "READY_FOR_HUMAN_MERGE  head "+cliReviewHead) {
		t.Fatalf("find: %v\n%s", err, out)
	}
	if out, err := run("", false, "redact", v.ID); err != nil || !strings.Contains(out, "Nothing changed: redact 1 review records") {
		t.Fatalf("dry run: %v\n%s", err, out)
	}
	if out, err := run("yes\n", true, "redact", "--reason", "not ours", v.ID); err != nil || !strings.Contains(out, v.ID+"  redacted") || strings.Contains(out, "jabberwick") {
		t.Fatalf("redact: %v\n%s", err, out)
	}
	got, err := db.GetTaskReview(task.ID, v.ID)
	if err != nil || strings.Contains(got.Record.Body, "jabberwick") || got.Changed == nil || got.Record.Verdict != rec.Verdict || got.Record.Subject != rec.Subject {
		t.Fatalf("after the redaction: %v %+v", err, got)
	}
	if out, err := run("", false, "redact", "--yes", "--reason", "not ours", v.ID); err != nil || !strings.Contains(out, "already so") {
		t.Fatalf("again: %v\n%s", err, out)
	}
}

// D9 for the administrator: a hub before review records answers the admin
// review routes from its route mux, and the command names the upgrade.
func TestAdminReviewsCLIOlderHub(t *testing.T) {
	g := newIdentityCLIRig(t, func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.URL.Path, "/v1/admin/reviews/") {
				http.NotFound(w, r)
				return
			}
			h.ServeHTTP(w, r)
		})
	})
	full := []string{"reviews", "find", "01a00000-0000-7000-8000-000000000000", "--hub", g.ts.URL, "--admin-token-file", g.tokenFile, "--hub-ca-file", g.caFile}
	var out bytes.Buffer
	if err := runAdmin(full, strings.NewReader(""), &out, false); err == nil || err.Error() != errOlderReviewHub {
		t.Fatalf("an older hub: %v\n%s", err, out.String())
	}
}
