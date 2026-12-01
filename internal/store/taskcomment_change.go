package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// A hub administrator's change to a task comment (docs/DESIGN-access-control.md,
// "Redacting a comment"). Comments are append-only for every role; this is
// the one exception, for text that must not be there. The removed text is
// kept nowhere: the row is rewritten in place, the search index follows by
// trigger (schema v27) and the comment's retry receipt is rewritten. Then
// the residue steps run: an index merge, a rewrite of the store's file
// (VACUUM) from its live content only, which also drops what earlier
// deletes and index merges left in freed pages, and a WAL checkpoint, so no
// page of the store's files still holds it.

// The two forms of a change.
const (
	CommentRedacted = "redacted"
	CommentEdited   = "edited"
)

// MaxCommentReasonBytes bounds the administrator's reason.
const MaxCommentReasonBytes = 256

// CommentChange records a hub administrator's change to a comment: the
// form, when, which administrator, and the reason the administrator wrote.
type CommentChange struct {
	Form   string `json:"form"`
	At     string `json:"at"`
	By     string `json:"by"`
	Reason string `json:"reason,omitempty"`
}

// Line is the visible line the stored body begins with, so that every
// reader, an older client included, sees that the comment was changed. A
// redacted body is this line alone.
func (c CommentChange) Line() string {
	s := "[" + c.Form + " by a hub administrator (" + c.By + ") on " + c.At
	if c.Reason != "" {
		s += "; reason: " + c.Reason
	}
	return s + "]"
}

// commentText is the comment's text without the change line: empty for a
// redacted comment.
func commentText(c TaskComment) string {
	switch {
	case c.Changed == nil:
		return c.Body
	case c.Changed.Form == CommentRedacted:
		return ""
	default:
		return strings.TrimPrefix(c.Body, c.Changed.Line()+"\n\n")
	}
}

// ErrCommentResidue is returned with the comment when its change stands but
// a residue step did not finish (the store was busy, the disk had no room,
// readers held the WAL): the removed text may remain in the store's files.
// The same change again writes nothing and runs the residue steps again.
var ErrCommentResidue = errors.New("the change is written, but the removed text may remain in the project's store file; run the same change again to complete it")

// residueError is ErrCommentResidue with the step's own error.
type residueError struct{ cause error }

func (e residueError) Error() string        { return ErrCommentResidue.Error() + " (" + e.cause.Error() + ")" }
func (e residueError) Is(target error) bool { return target == ErrCommentResidue }
func (e residueError) Unwrap() error        { return e.cause }

// ScrubBound bounds the residue steps of one change. The rewrite takes time
// in proportion to the project's store; the bound is set from a measured
// rewrite (docs/KANBAN-QUICKSTART.md, "Redact or edit a comment").
const ScrubBound = 8 * time.Minute

// checkpointWait bounds the checkpoint while readers hold the WAL: each try
// gives up at once on a busy reader instead of waiting out busy_timeout.
var checkpointWait = 10 * time.Second

// FindTaskComment reads one comment by its id alone.
func (d *DB) FindTaskComment(id string) (TaskComment, error) {
	if !taskIDRE.MatchString(id) {
		return TaskComment{}, ErrTaskNotFound
	}
	return scanTaskComment(d.sql.QueryRow(`SELECT `+taskCommentColumns+` FROM task_comments WHERE id=?`, id))
}

// ChangeTaskComment redacts a comment (form CommentRedacted, text empty) or
// replaces its text (form CommentEdited, text the new text). by names the
// hub administrator. It returns the comment as it now is and whether it
// was written: the same change again writes nothing, and still finishes
// the index merge and the checkpoint.
func (d *DB) ChangeTaskComment(ctx context.Context, id, form, text, by, reason string) (TaskComment, bool, error) {
	if !taskIDRE.MatchString(id) {
		return TaskComment{}, false, ErrTaskNotFound
	}
	if err := commentChangeArgs(form, text, by, reason); err != nil {
		return TaskComment{}, false, err
	}
	conn, err := d.sql.Conn(ctx)
	if err != nil {
		return TaskComment{}, false, err
	}
	defer conn.Close()

	c, wrote, err := changeComment(ctx, conn, id, form, text, by, reason)
	if err != nil {
		return c, false, err
	}
	// The change is committed: the residue steps run to their own bound
	// even if the caller goes away, and run again when the change is
	// already in place, so a repeat completes an interrupted one.
	scrubCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), ScrubBound)
	defer cancel()
	if err := scrubResidue(scrubCtx, conn); err != nil {
		return c, wrote, residueError{err}
	}
	return c, wrote, nil
}

// scrubResidue clears the removed text from the store's files: optimize
// merges the index's segments (the trigger's deletes leave old tokens in
// them until a merge), VACUUM rewrites the file from its live content only,
// the journal's and the memories' indexes are rebuilt because VACUUM may
// renumber the rowids they are keyed on, and the checkpoint copies all of
// that into the file and truncates the WAL. A
// variable so that a test can stop between the write and these steps.
var scrubResidue = func(ctx context.Context, conn *sql.Conn) error {
	if _, err := conn.ExecContext(ctx, `INSERT INTO task_fts(task_fts) VALUES('optimize')`); err != nil {
		return fmt.Errorf("index merge: %w", err)
	}
	if _, err := conn.ExecContext(ctx, `VACUUM`); err != nil {
		return fmt.Errorf("rewrite: %w", err)
	}
	// VACUUM may renumber the implicit rowids that the journal's and the
	// memories' indexes are keyed on, as after compaction's VACUUM
	// (RebuildFTS; architecture review C5).
	for _, ix := range []string{"events_fts", "memories_fts"} {
		if _, err := conn.ExecContext(ctx, `INSERT INTO `+ix+`(`+ix+`) VALUES('rebuild')`); err != nil {
			return fmt.Errorf("rebuild %s: %w", ix, err)
		}
	}
	return checkpoint(ctx, conn)
}

func commentChangeArgs(form, text, by, reason string) error {
	if err := taskText(by, maxTaskActorName, true); err != nil || strings.ContainsAny(by, "\r\n[]") {
		return invalid(errors.New("the administrator's name must be one line without brackets"))
	}
	if err := taskText(reason, MaxCommentReasonBytes, false); err != nil {
		return invalid(fmt.Errorf("reason: %w", err))
	}
	if strings.ContainsAny(reason, "\r\n]") {
		return invalid(errors.New("reason: one line, without a closing bracket"))
	}
	switch form {
	case CommentRedacted:
		if text != "" {
			return invalid(errors.New("a redaction takes no text"))
		}
	case CommentEdited:
		if strings.TrimSpace(text) == "" {
			return invalid(errors.New("an edit that leaves no text is a redaction: redact the comment instead"))
		}
		if err := taskText(text, MaxTaskCommentBytes, true); err != nil {
			return invalid(fmt.Errorf("text: %w", err))
		}
	default:
		return invalid(fmt.Errorf("form must be %s or %s", CommentRedacted, CommentEdited))
	}
	return nil
}

func changeComment(ctx context.Context, conn *sql.Conn, id, form, text, by, reason string) (TaskComment, bool, error) {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return TaskComment{}, false, err
	}
	defer tx.Rollback()
	c, err := scanTaskComment(tx.QueryRowContext(ctx, `SELECT `+taskCommentColumns+` FROM task_comments WHERE id=?`, id))
	if err != nil {
		return c, false, err
	}
	if c.Changed != nil && c.Changed.Form == form && c.Changed.Reason == reason && commentText(c) == text {
		return c, false, nil
	}
	ch := CommentChange{Form: form, At: nowUTC(), By: by, Reason: reason}
	body := ch.Line()
	if form == CommentEdited {
		body += "\n\n" + text
	}
	if len(body) > MaxTaskCommentBytes {
		return c, false, invalid(fmt.Errorf("text: the body with the change line is %d bytes; the limit is %d", len(body), MaxTaskCommentBytes))
	}
	raw, err := json.Marshal(ch)
	if err != nil {
		return c, false, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE task_comments SET body=?, changed=? WHERE id=?`, body, string(raw), id); err != nil {
		return c, false, err
	}
	c.Body, c.Changed = body, &ch
	if err := rewriteCommentReceipts(ctx, tx, c); err != nil {
		return c, false, err
	}
	return c, true, tx.Commit()
}

// rewriteCommentReceipts rewrites the retry receipt that created the
// comment: its result becomes the comment as it now is, and its digest the
// digest of the body as it now is. A retry with the original key and the
// original text then conflicts and inserts nothing; deleting the receipt
// instead would let that retry write the text again.
func rewriteCommentReceipts(ctx context.Context, tx *sql.Tx, c TaskComment) error {
	result, err := json.Marshal(c)
	if err != nil {
		return err
	}
	digest, err := receiptDigest(c.Body)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE task_requests SET result=?, digest=? WHERE operation='comment' AND json_extract(result,'$.id')=?`,
		string(result), digest, c.ID)
	return err
}

// checkpoint copies the WAL into the store's file and truncates it, so the
// WAL holds no frame of a page from before the change. Each try gives up at
// once on a busy reader; the tries end at checkpointWait.
func checkpoint(ctx context.Context, conn *sql.Conn) error {
	if _, err := conn.ExecContext(ctx, `PRAGMA busy_timeout=0`); err != nil {
		return err
	}
	defer conn.ExecContext(context.Background(), `PRAGMA busy_timeout=5000`)
	deadline := time.Now().Add(checkpointWait)
	for {
		var busy, logFrames, done int
		if err := conn.QueryRowContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`).Scan(&busy, &logFrames, &done); err != nil {
			return fmt.Errorf("checkpoint: %w", err)
		}
		if busy == 0 {
			return nil
		}
		if time.Now().After(deadline) {
			return errors.New("checkpoint: readers held the write-ahead log")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// LocateComment finds a comment by its id alone across every ordinary
// project: the hub administrator's lookup. It scans again while a project's
// rename, merge or drop overlaps the scan.
func (r *Registry) LocateComment(id string) (string, *DB, TaskComment, error) {
	if !taskIDRE.MatchString(id) {
		return "", nil, TaskComment{}, ErrTaskNotFound
	}
	var (
		p   string
		db  *DB
		c   TaskComment
		err error
	)
	for attempt := 0; attempt < 3; attempt++ {
		gen := r.lifecycleGen.Load()
		p, db, c, err = r.scanForComment(id)
		if r.lifecycleGen.Load() == gen {
			break
		}
	}
	return p, db, c, err
}

func (r *Registry) scanForComment(id string) (string, *DB, TaskComment, error) {
	projects, err := r.Projects()
	if err != nil {
		return "", nil, TaskComment{}, err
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
		c, err := db.FindTaskComment(id)
		switch {
		case err == nil:
			return p, db, c, nil
		case !errors.Is(err, ErrTaskNotFound):
			unreadable = fmt.Errorf("project %q could not be read: %w", p, err)
		}
	}
	if unreadable != nil {
		return "", nil, TaskComment{}, fmt.Errorf("comment lookup incomplete: %w", unreadable)
	}
	return "", nil, TaskComment{}, ErrTaskNotFound
}
