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
// trigger (schema v27), the comment's retry receipt is rewritten, and the
// write runs with secure_delete and ends in an index merge and a WAL
// checkpoint, so no page of the store's files still holds it.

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

// ErrCommentResidue is returned with a written change when the WAL could
// not be checkpointed because readers held it: the old text may remain in
// the WAL until a checkpoint. Running the same change again finishes it.
var ErrCommentResidue = errors.New("the change is written, but the write-ahead log could not be checkpointed while readers held it; run the same change again to finish it")

// checkpointTries bounds the checkpoint's retries while readers hold the WAL.
var checkpointTries = 20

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
	// secure_delete overwrites what a write frees, in a page and on the
	// freelist; it is set on this connection only, and reset before the
	// connection goes back to the pool.
	if _, err := conn.ExecContext(ctx, `PRAGMA secure_delete=ON`); err != nil {
		return TaskComment{}, false, err
	}
	defer conn.ExecContext(context.Background(), `PRAGMA secure_delete=OFF`)

	c, wrote, err := changeComment(ctx, conn, id, form, text, by, reason)
	if err != nil {
		return c, false, err
	}
	// The trigger's deletes leave the old tokens in the index's segments
	// until a merge: optimize rewrites the index into one segment.
	if _, err := conn.ExecContext(ctx, `INSERT INTO task_fts(task_fts) VALUES('optimize')`); err != nil {
		return c, wrote, err
	}
	return c, wrote, checkpoint(ctx, conn)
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
// WAL holds no frame of a page from before the change.
func checkpoint(ctx context.Context, conn *sql.Conn) error {
	for i := 0; i < checkpointTries; i++ {
		var busy, logFrames, done int
		if err := conn.QueryRowContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`).Scan(&busy, &logFrames, &done); err != nil {
			return err
		}
		if busy == 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
	return ErrCommentResidue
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
