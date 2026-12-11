package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"aimem/internal/uuidv7"
)

// Review records on a task (schema v28): typed, validated when written and
// append-only. A record names the team it was written for; the hub stamps
// its writer, context, time and per-task sequence. No route changes or
// deletes one; the hub administrator's change rewrites the body only, in a
// comment change's two forms. aimem counts nothing: the team service reads
// the records and decides.

// The fixed sets of a record.
var (
	ReviewVerdicts     = []string{"READY_FOR_HUMAN_MERGE", "RETURN_TO_IMPLEMENTATION", "REVIEW_COULD_NOT_RUN"}
	ReviewLevels       = []string{"low", "medium", "high", "max", "ultra"}
	ReviewSubjectKinds = []string{"head"}
)

// The context modes of a record.
const (
	ReviewModeTeam     = "team"
	ReviewModePersonal = "personal"
)

const (
	// MaxTaskReviewBodyBytes bounds a record's Markdown body.
	MaxTaskReviewBodyBytes = 64 * 1024
	// MaxTaskReviews bounds the records of one task, so the read of one
	// task answers all of them in one response.
	MaxTaskReviews       = 200
	maxReviewURLBytes    = 512
	maxReviewAttemptByte = 128
	maxReviewRiskBytes   = 512
	maxReviewTeamBytes   = 128
)

// ErrTaskReviewLimit refuses a record past MaxTaskReviews.
var ErrTaskReviewLimit = fmt.Errorf("the task has %d review records, the most it can hold, and nothing removes one: it takes no further review; continue the work on a new task", MaxTaskReviews)

var reviewHeadRE = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)

// ReviewSubject is what a record reviews: a head is a full commit SHA.
type ReviewSubject struct {
	Kind  string `json:"kind"`
	Value string `json:"value"`
}

// ReviewOwnerRisk is a record's explicit owner-risk line.
type ReviewOwnerRisk struct {
	Line string `json:"line"`
}

// ReviewRecord is the record as its writer sent it.
type ReviewRecord struct {
	PullRequest string           `json:"pull_request,omitempty"`
	AttemptID   string           `json:"attempt_id,omitempty"`
	Subject     ReviewSubject    `json:"subject"`
	Verdict     string           `json:"verdict"`
	Level       string           `json:"level"`
	OwnerRisk   *ReviewOwnerRisk `json:"owner_risk"`
	Body        string           `json:"body"`
}

// ReviewTeam is the aicrew team a record was written for.
type ReviewTeam struct {
	ServiceID string `json:"service_id"`
	TeamID    string `json:"team_id"`
}

// ReviewContext is the writer's context at write time: team mode with the
// aicrew role verified then, or personal mode with no role.
type ReviewContext struct {
	Mode string `json:"mode"`
	Role string `json:"role,omitempty"`
}

// TaskReview is one stored record.
type TaskReview struct {
	ID           string         `json:"id"`
	TaskID       string         `json:"task_id"`
	TaskSequence int64          `json:"task_sequence"`
	Sequence     int64          `json:"sequence"`
	Writer       TaskActor      `json:"writer"`
	Team         ReviewTeam     `json:"team"`
	Context      ReviewContext  `json:"context"`
	At           string         `json:"at"`
	Changed      *CommentChange `json:"changed"`
	Record       ReviewRecord   `json:"record"`
}

func oneOf(v string, set []string) bool {
	for _, s := range set {
		if v == s {
			return true
		}
	}
	return false
}

// oneLine checks a short single-line field.
func oneLine(name, v string, max int, required bool) error {
	if err := taskText(v, max, required); err != nil {
		return invalid(fmt.Errorf("%s: %w", name, err))
	}
	if strings.ContainsAny(v, "\r\n\t") {
		return invalid(fmt.Errorf("%s: one line", name))
	}
	return nil
}

// Validate checks a record as written.
func (r ReviewRecord) Validate() error {
	if !oneOf(r.Subject.Kind, ReviewSubjectKinds) {
		return invalid(fmt.Errorf("subject.kind must be one of %s", strings.Join(ReviewSubjectKinds, ", ")))
	}
	if r.Subject.Kind == "head" {
		if !reviewHeadRE.MatchString(r.Subject.Value) {
			return invalid(errors.New("subject.value: a head is a full commit SHA, 40 or 64 lowercase hex digits"))
		}
		if r.PullRequest == "" {
			return invalid(errors.New("pull_request: required when the subject is a head"))
		}
	}
	if r.PullRequest != "" {
		if err := oneLine("pull_request", r.PullRequest, maxReviewURLBytes, true); err != nil {
			return err
		}
		u, err := url.Parse(r.PullRequest)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil || strings.ContainsAny(r.PullRequest, " ") {
			return invalid(errors.New("pull_request: an http(s) URL of the pull request"))
		}
	}
	if err := oneLine("attempt_id", r.AttemptID, maxReviewAttemptByte, false); err != nil {
		return err
	}
	if !oneOf(r.Verdict, ReviewVerdicts) {
		return invalid(fmt.Errorf("verdict must be one of %s", strings.Join(ReviewVerdicts, ", ")))
	}
	if !oneOf(r.Level, ReviewLevels) {
		return invalid(fmt.Errorf("level must be one of %s", strings.Join(ReviewLevels, ", ")))
	}
	if r.OwnerRisk != nil {
		if err := oneLine("owner_risk.line", r.OwnerRisk.Line, maxReviewRiskBytes, true); err != nil {
			return err
		}
		if !strings.HasPrefix(r.OwnerRisk.Line, "OWNER-RISK:") {
			return invalid(errors.New("owner_risk.line must begin with OWNER-RISK:"))
		}
	}
	if err := taskText(r.Body, MaxTaskReviewBodyBytes, true); err != nil {
		return invalid(fmt.Errorf("body: %w", err))
	}
	return nil
}

func (t ReviewTeam) validate() error {
	if err := oneLine("service_id", t.ServiceID, maxReviewTeamBytes, true); err != nil {
		return err
	}
	return oneLine("team_id", t.TeamID, maxReviewTeamBytes, true)
}

func (c ReviewContext) validate() error {
	switch {
	case c.Mode == ReviewModeTeam && c.Role != "":
		return oneLine("context.role", c.Role, maxReviewTeamBytes, true)
	case c.Mode == ReviewModePersonal && c.Role == "":
		return nil
	}
	return invalid(errors.New("context: team mode with a role, or personal mode without one"))
}

// taskReviewColumns are the columns scanTaskReview reads.
const taskReviewColumns = `id, task_id, task_sequence, sequence, actor, team_service, team_id, context, created_at, changed, record`

func scanTaskReview(row rowScanner) (TaskReview, error) {
	var v TaskReview
	var actor, ctx, changed, record string
	err := row.Scan(&v.ID, &v.TaskID, &v.TaskSequence, &v.Sequence, &actor, &v.Team.ServiceID, &v.Team.TeamID, &ctx, &v.At, &changed, &record)
	if errors.Is(err, sql.ErrNoRows) {
		return v, ErrTaskNotFound
	}
	if err != nil {
		return v, err
	}
	if changed != "" {
		v.Changed = &CommentChange{}
		if err := json.Unmarshal([]byte(changed), v.Changed); err != nil {
			return v, err
		}
	}
	if err := json.Unmarshal([]byte(ctx), &v.Context); err != nil {
		return v, err
	}
	if err := json.Unmarshal([]byte(record), &v.Record); err != nil {
		return v, err
	}
	return v, json.Unmarshal([]byte(actor), &v.Writer)
}

// AddTaskReview appends a review record to a task. The task's existence,
// its archive state and the per-task bound are checked in the insert's
// transaction; a reservation is not checked, because a review changes no
// task (the author holds the task while the reviewer writes). The record's
// per-task sequence is the next one in that transaction.
func (d *DB) AddTaskReview(taskID string, rec ReviewRecord, team ReviewTeam, rc ReviewContext, actor TaskActor, key string) (TaskReview, error) {
	if !taskIDRE.MatchString(taskID) {
		return TaskReview{}, ErrTaskNotFound
	}
	if err := rec.Validate(); err != nil {
		return TaskReview{}, err
	}
	if err := team.validate(); err != nil {
		return TaskReview{}, err
	}
	if err := rc.validate(); err != nil {
		return TaskReview{}, err
	}
	input := struct {
		Record  ReviewRecord  `json:"record"`
		Team    ReviewTeam    `json:"team"`
		Context ReviewContext `json:"context"`
	}{rec, team, rc}
	return checkedTaskMutation(d, actor, "review", taskID, key, input, nil, func(tx *sql.Tx) (TaskReview, error) {
		t, err := readTask(tx, taskID)
		if err != nil {
			return TaskReview{}, err
		}
		if t.Archived {
			return TaskReview{}, ErrTaskArchived
		}
		var n, last int64
		if err := tx.QueryRow(`SELECT COUNT(*), COALESCE(MAX(task_sequence),0) FROM task_reviews WHERE task_id=?`, taskID).Scan(&n, &last); err != nil {
			return TaskReview{}, err
		}
		if n >= MaxTaskReviews {
			return TaskReview{}, ErrTaskReviewLimit
		}
		v := TaskReview{ID: uuidv7.New(), TaskID: taskID, TaskSequence: last + 1, Writer: actor, Team: team, Context: rc, At: nowUTC(), Record: rec}
		a, err := json.Marshal(actor)
		if err != nil {
			return TaskReview{}, err
		}
		c, err := json.Marshal(rc)
		if err != nil {
			return TaskReview{}, err
		}
		r, err := json.Marshal(rec)
		if err != nil {
			return TaskReview{}, err
		}
		res, err := tx.Exec(`INSERT INTO task_reviews(id, task_id, task_sequence, actor, team_service, team_id, context, created_at, record) VALUES(?,?,?,?,?,?,?,?,?)`,
			v.ID, taskID, v.TaskSequence, string(a), team.ServiceID, team.TeamID, string(c), v.At, string(r))
		if err != nil {
			return TaskReview{}, err
		}
		v.Sequence, err = res.LastInsertId()
		return v, err
	})
}

// TaskReviews returns every record of a task in its per-task order.
func (d *DB) TaskReviews(taskID string) ([]TaskReview, error) {
	if _, err := d.GetTask(taskID); err != nil {
		return nil, err
	}
	return d.queryReviews(`SELECT `+taskReviewColumns+` FROM task_reviews WHERE task_id=? ORDER BY task_sequence`, taskID)
}

// GetTaskReview returns one record of a task; a wrong parent is "not found".
func (d *DB) GetTaskReview(taskID, id string) (TaskReview, error) {
	if !taskIDRE.MatchString(taskID) || !taskIDRE.MatchString(id) {
		return TaskReview{}, ErrTaskNotFound
	}
	return scanTaskReview(d.sql.QueryRow(`SELECT `+taskReviewColumns+` FROM task_reviews WHERE task_id=? AND id=?`, taskID, id))
}

// ReviewsAfter is the feed of the project's records: those inserted after
// sequence after, in insert order, at most limit, and the last sequence the
// project holds. An administrator's change rewrites a record in place and
// does not move it in the feed.
func (d *DB) ReviewsAfter(after int64, limit int) ([]TaskReview, int64, error) {
	var last int64
	if err := d.sql.QueryRow(`SELECT COALESCE(MAX(sequence),0) FROM task_reviews`).Scan(&last); err != nil {
		return nil, 0, err
	}
	out, err := d.queryReviews(`SELECT `+taskReviewColumns+` FROM task_reviews WHERE sequence > ? ORDER BY sequence LIMIT ?`, after, limit)
	return out, last, err
}

func (d *DB) queryReviews(query string, args ...any) ([]TaskReview, error) {
	rows, err := d.sql.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TaskReview{}
	for rows.Next() {
		v, err := scanTaskReview(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// FindTaskReview reads one record by its id alone.
func (d *DB) FindTaskReview(id string) (TaskReview, error) {
	if !taskIDRE.MatchString(id) {
		return TaskReview{}, ErrTaskNotFound
	}
	return scanTaskReview(d.sql.QueryRow(`SELECT `+taskReviewColumns+` FROM task_reviews WHERE id=?`, id))
}

// reviewText is the record's body without the change line.
func reviewText(v TaskReview) string {
	return commentText(TaskComment{Body: v.Record.Body, Changed: v.Changed})
}

// ChangeTaskReview is the hub administrator's change to a record's body:
// redacted (text empty) or edited (text the new body). Nothing else of the
// record changes. It returns the record as it now is and whether it was
// written, and runs the same residue steps as a comment's change.
func (d *DB) ChangeTaskReview(ctx context.Context, id, form, text, by, reason string) (TaskReview, bool, error) {
	if !taskIDRE.MatchString(id) {
		return TaskReview{}, false, ErrTaskNotFound
	}
	if err := changeArgs(form, text, by, reason, MaxTaskReviewBodyBytes); err != nil {
		return TaskReview{}, false, err
	}
	conn, err := d.sql.Conn(ctx)
	if err != nil {
		return TaskReview{}, false, err
	}
	defer conn.Close()
	v, wrote, err := changeReview(ctx, conn, id, form, text, by, reason)
	if err != nil {
		return v, false, err
	}
	scrubCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), ScrubBound)
	defer cancel()
	if err := scrubResidue(scrubCtx, conn); err != nil {
		return v, wrote, residueError{err}
	}
	return v, wrote, nil
}

func changeReview(ctx context.Context, conn *sql.Conn, id, form, text, by, reason string) (TaskReview, bool, error) {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return TaskReview{}, false, err
	}
	defer tx.Rollback()
	v, err := scanTaskReview(tx.QueryRowContext(ctx, `SELECT `+taskReviewColumns+` FROM task_reviews WHERE id=?`, id))
	if err != nil {
		return v, false, err
	}
	if v.Changed != nil && v.Changed.Form == form && v.Changed.Reason == reason && reviewText(v) == text {
		return v, false, nil
	}
	ch := CommentChange{Form: form, At: nowUTC(), By: by, Reason: reason}
	body := ch.Line()
	if form == CommentEdited {
		body += "\n\n" + text
	}
	if len(body) > MaxTaskReviewBodyBytes {
		return v, false, invalid(fmt.Errorf("text: the body with the change line is %d bytes; the limit is %d", len(body), MaxTaskReviewBodyBytes))
	}
	v.Record.Body, v.Changed = body, &ch
	raw, err := json.Marshal(ch)
	if err != nil {
		return v, false, err
	}
	rec, err := json.Marshal(v.Record)
	if err != nil {
		return v, false, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE task_reviews SET record=?, changed=? WHERE id=?`, string(rec), string(raw), id); err != nil {
		return v, false, err
	}
	// The receipt that created the record answers the record as it now is,
	// and a retry with the original body conflicts instead of writing the
	// removed text again.
	result, err := json.Marshal(v)
	if err != nil {
		return v, false, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE task_requests SET result=?, digest='changed' WHERE operation='review' AND json_extract(result,'$.id')=?`, string(result), id); err != nil {
		return v, false, err
	}
	return v, true, tx.Commit()
}

// LocateReview finds a record by its id alone across every ordinary
// project: the hub administrator's lookup.
func (r *Registry) LocateReview(id string) (string, *DB, TaskReview, error) {
	if !taskIDRE.MatchString(id) {
		return "", nil, TaskReview{}, ErrTaskNotFound
	}
	var (
		p   string
		db  *DB
		v   TaskReview
		err error
	)
	for attempt := 0; attempt < 3; attempt++ {
		gen := r.lifecycleGen.Load()
		p, db, v, err = scanProjects(r, func(db *DB) (TaskReview, error) { return db.FindTaskReview(id) })
		if r.lifecycleGen.Load() == gen {
			break
		}
	}
	return p, db, v, err
}

// scanProjects runs find on every ordinary project until one finds.
func scanProjects[T any](r *Registry, find func(*DB) (T, error)) (string, *DB, T, error) {
	var zero T
	projects, err := r.Projects()
	if err != nil {
		return "", nil, zero, err
	}
	var unreadable error
	for _, p := range projects {
		if IsReservedProject(p) {
			continue
		}
		db, err := r.OpenExisting(p)
		if err != nil {
			unreadable = fmt.Errorf("project %q could not be opened: %w", p, err)
			continue
		}
		v, err := find(db)
		switch {
		case err == nil:
			return p, db, v, nil
		case !errors.Is(err, ErrTaskNotFound):
			unreadable = fmt.Errorf("project %q could not be read: %w", p, err)
		}
	}
	if unreadable != nil {
		return "", nil, zero, fmt.Errorf("record lookup incomplete: %w", unreadable)
	}
	return "", nil, zero, ErrTaskNotFound
}
