// Package store owns the per-project SQLite journal databases. Storage is
// project-oriented and physical: one database file per project under
// <state-root>/projects/<project-id>/journal.db. Isolation, retention,
// deletion, export, and backup are all per-project file operations.
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	_ "modernc.org/sqlite"

	"aimem/internal/redact"
	"aimem/internal/schema"
	"aimem/internal/uuidv7"
)

// Registry opens and caches per-project stores under one state root.
type Registry struct {
	root      string
	mu        sync.Mutex
	teamMu    sync.RWMutex // team configuration versus project lifecycle; acquire before mu
	dbs       map[string]*DB
	hints     *taskHints   // where tasks were last seen; see taskloc.go
	taskScans atomic.Int64 // full project scans by LocateTask (observability, tests)
	// lifecycleGen counts project lifecycle changes (rename, merge, drop),
	// twice each: once as one begins and once as it ends. A task scan
	// that saw it move overlapped a change, so its project list may have
	// been stale; LocateTask scans again and never remembers such a result.
	lifecycleGen atomic.Int64
	scanHook     func() // tests: runs after a scan enumerated the projects
	// ClaimBudget bounds one reservation claim or transition, from the
	// lifecycle lock to the commit; zero is dependencyClaimTimeout. A
	// test whose SQLite work runs slowly on a loaded machine sets its
	// own; production never does.
	ClaimBudget time.Duration
}

// DB is one project's journal database.
type DB struct {
	sql       *sql.DB
	projectID string
	path      string
	hints     *taskHints // the registry's; a create records its task here
}

// StoredEvent is an event row as returned by queries.
type StoredEvent struct {
	ID string `json:"id"`
	schema.Event
	Truncated bool   `json:"truncated,omitempty"`
	CreatedAt string `json:"created_at"`
}

// NewRegistry prepares the state root with restrictive permissions.
func NewRegistry(root string) (*Registry, error) {
	if err := os.MkdirAll(filepath.Join(root, "projects"), 0o700); err != nil {
		return nil, err
	}
	// Never operate through a symlinked state root.
	if fi, err := os.Lstat(root); err != nil || fi.Mode()&os.ModeSymlink != 0 {
		if err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("state root %s is a symlink; refusing", root)
	}
	return &Registry{root: root, dbs: map[string]*DB{}, hints: newTaskHints()}, nil
}

// Root returns the state root path.
func (r *Registry) Root() string { return r.root }

// Projects lists project IDs present under the state root.
func (r *Registry) Projects() ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(r.root, "projects"))
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, e := range entries {
		if e.IsDir() && schema.ValidProjectID(e.Name()) {
			ids = append(ids, e.Name())
		}
	}
	return ids, nil
}

// HasJournal reports whether a project's database file exists, without
// opening (and so creating or migrating) it.
func (r *Registry) HasJournal(projectID string) (bool, error) {
	_, err := os.Stat(filepath.Join(r.root, "projects", projectID, "journal.db"))
	if os.IsNotExist(err) {
		return false, nil
	}
	return err == nil, err
}

// EmbedKeyRows counts the vectors and bytes stored under model in one
// project, read-only: a missing database is 0, and the file is opened
// read-only, so nothing is created or migrated. A database older than
// the embeddings table holds none.
func (r *Registry) EmbedKeyRows(projectID, model string) (EmbedKeyUsage, error) {
	u := EmbedKeyUsage{Model: model}
	path := filepath.Join(r.root, "projects", projectID, "journal.db")
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return u, nil
	}
	sdb, err := sql.Open("sqlite", "file:"+path+"?mode=ro&_pragma=busy_timeout(5000)")
	if err != nil {
		return u, err
	}
	defer sdb.Close()
	var tables int
	if err := sdb.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='memory_embeddings'`).Scan(&tables); err != nil || tables == 0 {
		return u, err
	}
	err = sdb.QueryRow(`SELECT COUNT(*), COALESCE(SUM(LENGTH(vec)),0) FROM memory_embeddings WHERE model = ?`, model).Scan(&u.Rows, &u.Bytes)
	return u, err
}

// peek opens a project's database read-only on a connection of its own, so
// that the reader neither waits for the store's one connection nor holds it,
// and creates and migrates nothing. A missing database is ErrNoSuchProject.
func (r *Registry) peek(projectID string) (*sql.DB, error) {
	path := filepath.Join(r.root, "projects", projectID, "journal.db")
	if !schema.ValidProjectID(projectID) {
		return nil, fmt.Errorf("%w: invalid project id %q", ErrNoSuchProject, projectID)
	}
	if _, err := os.Stat(path); err != nil {
		return nil, classifyMissing(projectID, err)
	}
	return sql.Open("sqlite", "file:"+path+"?mode=ro&_pragma=busy_timeout(1000)")
}

// PeekMeta is GetMeta over peek; a missing key is "".
func (r *Registry) PeekMeta(ctx context.Context, projectID, key string) (string, error) {
	sdb, err := r.peek(projectID)
	if err != nil {
		return "", err
	}
	defer sdb.Close()
	var v string
	err = sdb.QueryRowContext(ctx, `SELECT value FROM meta WHERE key=?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return v, err
}

// PeekCurateRuns gives each run at or after since to visit, over peek. Only
// what a budget counts is filled in: the time, the host, the tokens and the
// cost.
func (r *Registry) PeekCurateRuns(ctx context.Context, projectID, since string, visit func(*CurateRun)) error {
	sdb, err := r.peek(projectID)
	if err != nil {
		return err
	}
	defer sdb.Close()
	rows, err := sdb.QueryContext(ctx, `SELECT ts, host, input_tokens, output_tokens, cost_usd FROM curate_runs WHERE ts >= ?`, since)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var c CurateRun
		if err := rows.Scan(&c.TS, &c.Host, &c.InputTokens, &c.OutputTokens, &c.CostUSD); err != nil {
			return err
		}
		visit(&c)
	}
	return rows.Err()
}

// Open returns the store for one project, creating it if needed.
func (r *Registry) Open(projectID string) (*DB, error) {
	if !schema.ValidProjectID(projectID) {
		return nil, fmt.Errorf("invalid project id %q", projectID)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if db, ok := r.dbs[projectID]; ok {
		return db, nil
	}
	dir := filepath.Join(r.root, "projects", projectID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "journal.db")
	// _txlock=immediate: every database/sql transaction here writes
	// (PutDoc's CAS, migration steps), and a deferred BEGIN that reads
	// before writing can die with a non-retryable SQLITE_BUSY_SNAPSHOT
	// under WAL when another PROCESS (CLI beside the daemon) wrote in
	// between. Taking the write lock up front lets busy_timeout do its
	// job instead.
	dsn := "file:" + path + "?_txlock=immediate&_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(ON)&_pragma=synchronous(NORMAL)"
	sdb, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	sdb.SetMaxOpenConns(1) // serialize writers; modernc + single file
	db := &DB{sql: sdb, projectID: projectID, path: path, hints: r.hints}
	if err := db.migrate(); err != nil {
		sdb.Close()
		return nil, err
	}
	// SQLite creates the file with umask defaults; tighten it. Aux files
	// (-wal/-shm) inherit the database file's permissions.
	if err := os.Chmod(path, 0o600); err != nil {
		sdb.Close()
		return nil, err
	}
	r.dbs[projectID] = db
	return db, nil
}

// OpenExisting is Open for read paths: it never creates the project,
// returning an error when no such project exists. Reads that auto-create
// resurrect deleted projects as empty husks (e.g. a stale MCP facade
// polling a dropped id).
func (r *Registry) OpenExisting(projectID string) (*DB, error) {
	if !schema.ValidProjectID(projectID) {
		return nil, fmt.Errorf("%w: invalid project id %q", ErrNoSuchProject, projectID)
	}
	r.mu.Lock()
	cached := r.dbs[projectID]
	r.mu.Unlock()
	if cached != nil {
		return cached, nil
	}
	if _, err := os.Stat(filepath.Join(r.root, "projects", projectID)); err != nil {
		return nil, classifyMissing(projectID, err)
	}
	return r.Open(projectID)
}

// closeAndDrain closes a cached handle and waits until every connection
// it had lent out is back and closed. database/sql.Close refuses new work
// but does not end a transaction already running — nor one whose
// BEGIN IMMEDIATE is still in SQLite's busy loop behind another writer.
// Such a writer would otherwise outlive the file check that follows and
// commit into a directory that was just removed (seen on Linux, where an
// unlinked file stays writable). The wait is bounded by the busy timeout
// plus margin; a handle that will not drain refuses the operation.
func closeAndDrain(sdb *sql.DB) error {
	sdb.Close()
	deadline := time.Now().Add(15 * time.Second)
	for sdb.Stats().InUse > 0 {
		if time.Now().After(deadline) {
			return errors.New("a write on this project is still in flight")
		}
		time.Sleep(5 * time.Millisecond)
	}
	return nil
}

// ErrNoSuchProject marks an OpenExisting miss (absent or invalid id), as
// opposed to a project that exists but cannot be opened.
var ErrNoSuchProject = errors.New("no such project")

// CodeNoSuchProject is the error code the service sends with a read
// refused by ErrNoSuchProject, so a client can tell an absent store from
// any other failure without matching the message.
const CodeNoSuchProject = "no_such_project"

// classifyMissing turns a stat failure into ErrNoSuchProject only when the
// path does not exist; a permission or I/O failure on an existing tree is
// a storage fault and must never read as absence.
func classifyMissing(projectID string, err error) error {
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%w: %q", ErrNoSuchProject, projectID)
	}
	return fmt.Errorf("project %q: %w", projectID, err)
}

// Drop closes a project's database and deletes it from disk — journal,
// memories, embeddings, everything. Meant for stale duplicates (e.g. a
// path-derived id after pinning); the caller is responsible for having
// migrated anything worth keeping.
func (r *Registry) Drop(projectID string) error {
	r.teamMu.Lock()
	defer r.teamMu.Unlock()
	if !schema.ValidProjectID(projectID) {
		return fmt.Errorf("invalid project id %q", projectID)
	}
	if projectID == UserScopeProject {
		return fmt.Errorf("refusing to drop the user memory DB")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lifecycleGen.Add(1)
	defer r.lifecycleGen.Add(1)
	if db, ok := r.dbs[projectID]; ok {
		if has, err := db.HasTeams(); err != nil {
			return err
		} else if has {
			return ErrProjectHasTeams
		}
		// Through the live handle first, so a refusal leaves the handle
		// other callers still hold usable. The read waits for the single
		// connection, so a write in flight commits before we look.
		if has, err := db.HasTasks(); err != nil {
			return fmt.Errorf("project %q not removed: cannot verify it holds no tasks: %w", projectID, err)
		} else if has {
			return fmt.Errorf("project %q: %w", projectID, ErrProjectHasTasks)
		}
		err := closeAndDrain(db.sql)
		delete(r.dbs, projectID) // closed either way; the next Open reopens
		if err != nil {
			return fmt.Errorf("project %q not removed: %w", projectID, err)
		}
	}
	dir := filepath.Join(r.root, "projects", projectID)
	if _, err := os.Stat(dir); err != nil {
		return fmt.Errorf("no such project %q", projectID)
	}
	// Tasks have no export/removal path yet, so a task-bearing project is
	// never deleted. Checked again AFTER the handle is closed and under the
	// lock every writer must take to reopen; fileHasTasks itself waits for
	// a transaction that was still in flight on the closed handle, so a
	// create that raced us either commits first (and we refuse) or fails.
	if has, err := fileHasTasks(filepath.Join(dir, "journal.db")); err != nil {
		return fmt.Errorf("project %q not removed: cannot verify it holds no tasks: %w", projectID, err)
	} else if has {
		return fmt.Errorf("project %q: %w", projectID, ErrProjectHasTasks)
	}
	if has, err := fileHasRows(filepath.Join(dir, "journal.db"), 14, `SELECT EXISTS(SELECT 1 FROM teams)`); err != nil {
		return err
	} else if has {
		return ErrProjectHasTeams
	}
	return os.RemoveAll(dir)
}

// Rename moves a project to a new id: the journal, its memories, its
// embeddings, everything, under one directory rename. Group databases
// cite their contributors as "project:<id>" source rows, so those are
// rewritten too — otherwise the KB's origin facet keeps naming a project
// that no longer exists.
//
// This changes the key, not a label. A client that still DERIVES the old
// id (see ident.ProjectID) will re-create it on its next checkpoint; the
// durable fix on that machine is a {"project": "<new id>"} pin in
// .aimem.json. Callers should say so.
func (r *Registry) Rename(oldID, newID string) error {
	r.teamMu.Lock()
	defer r.teamMu.Unlock()
	for _, id := range []string{oldID, newID} {
		if !schema.ValidProjectID(id) {
			return fmt.Errorf("invalid project id %q", id)
		}
		// The user DB and the group DBs are addressed by convention, not
		// by derivation: renaming one orphans every reference to it.
		if id == UserScopeProject || strings.HasPrefix(id, "group-") {
			return fmt.Errorf("refusing to rename reserved project %q", id)
		}
	}
	if oldID == newID {
		return nil
	}
	if err := r.moveProject(oldID, newID); err != nil {
		return err
	}
	// Citations are rewritten outside the registry lock, because reaching
	// a group DB may mean opening it. The move already succeeded; a
	// failure here leaves stale origin labels, not lost data.
	r.renameSources(oldID, newID)
	return nil
}

// moveProject is the locked half of Rename: validate, evict cached
// handles, move the directory.
func (r *Registry) moveProject(oldID, newID string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lifecycleGen.Add(1)
	defer r.lifecycleGen.Add(1)
	dir := filepath.Join(r.root, "projects", oldID)
	if _, err := os.Stat(dir); err != nil {
		return fmt.Errorf("no such project %q", oldID)
	}
	dst := filepath.Join(r.root, "projects", newID)
	if _, err := os.Stat(dst); err == nil {
		// Merging two histories is a different operation with different
		// failure modes (duplicate facts, interleaved journals). Refuse
		// rather than silently do half of it.
		return fmt.Errorf("project %q already exists; rename would merge two histories", newID)
	}
	// Close both handles first: an open SQLite file must not be moved out
	// from under its connection, and a cached handle keeps the old path.
	for _, id := range []string{oldID, newID} {
		if db, ok := r.dbs[id]; ok {
			db.sql.Close()
			delete(r.dbs, id)
		}
	}
	return os.Rename(dir, dst)
}

// renameSources rewrites "project:<old>" citations in every group DB,
// returning how many rows it touched. OR IGNORE covers the case where a
// fact already cites the new id (a re-rename); the leftover old rows
// are then deleted outright.
func (r *Registry) renameSources(oldID, newID string) int {
	entries, err := os.ReadDir(filepath.Join(r.root, "projects"))
	if err != nil {
		return 0
	}
	touched := 0
	for _, e := range entries {
		if !e.IsDir() || !strings.HasPrefix(e.Name(), "group-") {
			continue
		}
		db, err := r.Open(e.Name())
		if err != nil {
			continue
		}
		// The local rewrite alone is not durable: sync UNIONS sources, so
		// a peer copy that still holds the old label pushes it right back
		// (lived 2026-08-30: a machine with only ssh down kept
		// resurrecting a merged id every 10 minutes). ApplyOriginAliases
		// records the alias so addSources normalizes every future import
		// (chains re-point), relabels existing rows, and — since the
		// aliases ride group-config sync — propagates the repair to peers
		// that never ran this merge.
		n, _, _ := db.ApplyOriginAliases(map[string]string{oldID: newID})
		touched += n
	}
	return touched
}

// MergeProject folds one project's history into another and removes the
// source — the cure for one real project living under two ids (a derived
// id from before a {"project": ...} pin, plus the pinned name), which
// splits the KB's origin facet and the project catalog. Every copy path
// is machinery anti-entropy sync already trusts: events dedup on their
// idempotency key, memories merge staleness-wins with id preserved,
// curate runs are id-idempotent — so re-running a partially failed merge
// completes it rather than duplicating. Group citations relabel like
// Rename. Two deliberate limits: shared docs and collections are NOT
// merged (their CAS name spaces could collide silently), so a source
// holding any is refused — migrate or retire them first; and the
// target's next curation pass re-reads the merged events (they carry
// fresh ids past its cursor) — the source's distilled facts are already
// imported, so that pass mostly corroborates.
//
// A source that no longer exists as a project but is still CITED by
// group facts (dropped before this operation existed) degrades to a
// pure citation relabel; zero citations then means a typo and refuses.
func (r *Registry) MergeProject(oldID, newID string) (events, mems, runs, cites int, err error) {
	r.teamMu.Lock()
	defer r.teamMu.Unlock()
	for _, id := range []string{oldID, newID} {
		if !schema.ValidProjectID(id) {
			return 0, 0, 0, 0, fmt.Errorf("invalid project id %q", id)
		}
		if id == UserScopeProject || strings.HasPrefix(id, "group-") {
			return 0, 0, 0, 0, fmt.Errorf("refusing to merge reserved project %q", id)
		}
	}
	if oldID == newID {
		return 0, 0, 0, 0, fmt.Errorf("source and target are the same project")
	}
	r.lifecycleGen.Add(1)
	defer r.lifecycleGen.Add(1)
	dst, err := r.OpenExisting(newID)
	if err != nil {
		return 0, 0, 0, 0, fmt.Errorf("no such target project %q — a missing target makes this a rename, not a merge", newID)
	}
	if has, err := dst.HasTeams(); err != nil {
		return 0, 0, 0, 0, err
	} else if has {
		return 0, 0, 0, 0, ErrProjectHasTeams
	}
	src, err := r.OpenExisting(oldID)
	if err != nil {
		// Orphaned-origin case: nothing to copy, only labels to fix.
		if cites = r.renameSources(oldID, newID); cites == 0 {
			return 0, 0, 0, 0, fmt.Errorf("no such project %q and no group facts cite it — nothing to merge", oldID)
		}
		return 0, 0, 0, cites, nil
	}
	if docs, _ := src.ListDocs(); len(docs) > 0 {
		return 0, 0, 0, 0, fmt.Errorf("source %q holds %d shared document(s); migrate or retire them first — doc names could collide silently", oldID, len(docs))
	}
	if has, err := src.HasTeams(); err != nil {
		return 0, 0, 0, 0, err
	} else if has {
		return 0, 0, 0, 0, ErrProjectHasTeams
	}
	if cols, _ := src.ListCollections(); len(cols) > 0 {
		return 0, 0, 0, 0, fmt.Errorf("source %q holds %d collection(s); migrate them first — record ids could collide silently", oldID, len(cols))
	}
	if has, err := src.HasTasks(); err != nil {
		return 0, 0, 0, 0, err
	} else if has {
		return 0, 0, 0, 0, fmt.Errorf("source %q: %w", oldID, ErrProjectHasTasks)
	}
	since := ""
	for {
		evs, err := src.EventsSince(since, 500)
		if err != nil {
			return events, mems, runs, 0, err
		}
		if len(evs) == 0 {
			break
		}
		for i := range evs {
			if _, inserted, err := dst.Append(&evs[i].Event); err == nil && inserted {
				events++
			}
			since = evs[i].ID
		}
	}
	msrc, err := src.Memories(true)
	if err != nil {
		return events, mems, runs, 0, err
	}
	for i := range msrc {
		if err := dst.ImportMemory(&msrc[i]); err == nil {
			mems++
		}
	}
	if rsrc, err := src.CurateRuns(); err == nil {
		for i := range rsrc {
			rc := rsrc[i]
			if err := dst.AddCurateRun(&rc); err == nil {
				runs++
			}
		}
	}
	cites = r.renameSources(oldID, newID)
	// Everything copied; retire the source (evict the handle first, as
	// moveProject does — an open SQLite file must not be deleted under
	// its connection).
	r.mu.Lock()
	defer r.mu.Unlock()
	// The early HasTasks check above ran without the lock; a task created
	// while the copy was in flight would otherwise be deleted with the
	// source. Re-check under the lock — through the live handle first, so
	// a refusal keeps it usable, then after eviction (see Drop). The
	// history is already folded into the target by now (idempotently), so
	// the source is kept as is; a re-run is refused by the early check
	// until the task is gone — see the design doc's lifecycle follow-up.
	kept := func(err error) error {
		return fmt.Errorf("history merged, but the source was kept: %w (remove its tasks, then re-run)", err)
	}
	if db, ok := r.dbs[oldID]; ok {
		if has, err := db.HasTasks(); err != nil {
			return events, mems, runs, cites, kept(err)
		} else if has {
			return events, mems, runs, cites, kept(ErrProjectHasTasks)
		}
		err := closeAndDrain(db.sql)
		delete(r.dbs, oldID) // closed either way; the next Open reopens
		if err != nil {
			return events, mems, runs, cites, kept(err)
		}
	}
	srcPath := filepath.Join(r.root, "projects", oldID, "journal.db")
	if has, err := fileHasTasks(srcPath); err != nil {
		return events, mems, runs, cites, kept(err)
	} else if has {
		return events, mems, runs, cites, kept(ErrProjectHasTasks)
	}
	if err := os.RemoveAll(filepath.Join(r.root, "projects", oldID)); err != nil {
		return events, mems, runs, cites, fmt.Errorf("history merged, but the source was not removed: %w (safe to re-run)", err)
	}
	return events, mems, runs, cites, nil
}

// Close closes all open project databases.
func (r *Registry) Close() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, db := range r.dbs {
		db.sql.Close()
	}
	r.dbs = map[string]*DB{}
}

const currentSchema = 29

// SetMeta / GetMeta store small key-value project metadata (e.g. the
// project's declared knowledge groups, stamped from event pushes so the
// hub curator can see membership). GetMeta returns "" for a missing key.
func (d *DB) SetMeta(key, value string) error {
	_, err := d.sql.Exec(`INSERT INTO meta(key,value) VALUES(?,?)
		ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, value)
	return err
}

// MetaTx runs fn inside one IMMEDIATE transaction over the meta table, so
// a read, a comparison and the writes that depend on it are one atomic
// step: two callers that both read the same value cannot both write —
// the second one's fn sees the first one's result. fn returning an error
// rolls everything back and that error is returned.
func (d *DB) MetaTx(fn func(get func(key string) (string, error), set func(key, value string) error) error) error {
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	get := func(key string) (string, error) {
		var v string
		err := tx.QueryRow(`SELECT value FROM meta WHERE key=?`, key).Scan(&v)
		if errors.Is(err, sql.ErrNoRows) {
			return "", nil
		}
		return v, err
	}
	set := func(key, value string) error {
		_, err := tx.Exec(`INSERT INTO meta(key,value) VALUES(?,?)
			ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, value)
		return err
	}
	if err := fn(get, set); err != nil {
		return err
	}
	return tx.Commit()
}

func (d *DB) GetMeta(key string) (string, error) {
	var v string
	err := d.sql.QueryRow(`SELECT value FROM meta WHERE key=?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return v, err
}

// ProjectStats is a cheap read-only snapshot for dashboards.
type ProjectStats struct {
	Events      int    `json:"events"`
	Sessions    int    `json:"sessions"`
	LastEventTS string `json:"last_event_ts"`
	LastClient  string `json:"last_client"`
	Memories    int    `json:"memories"` // live only
	Pinned      int    `json:"pinned"`
	// Embedded counts live memories with a vector under EmbedModel, the
	// embedding key the reader queries with; vectors of any other key
	// are not coverage. Both are empty when no key is given.
	Embedded   int    `json:"embedded"`
	EmbedModel string `json:"embed_model,omitempty"`
	Docs       int    `json:"docs"`    // live shared documents
	Records    int    `json:"records"` // live wiki/collection records
}

// Stats snapshots the project. embedModel is the embedding key that
// recall queries with (embed.Client.Key()); "" counts no coverage.
func (d *DB) Stats(embedModel string) (ProjectStats, error) {
	s := ProjectStats{EmbedModel: embedModel}
	if err := d.sql.QueryRow(`SELECT COUNT(*), COUNT(DISTINCT session_id),
			COALESCE(MAX(ts),'') FROM events`).Scan(&s.Events, &s.Sessions, &s.LastEventTS); err != nil {
		return s, err
	}
	d.sql.QueryRow(`SELECT client FROM events ORDER BY id DESC LIMIT 1`).Scan(&s.LastClient)
	if err := d.sql.QueryRow(`SELECT COUNT(*), COALESCE(SUM(pinned),0) FROM memories
			WHERE expired_at IS NULL`).Scan(&s.Memories, &s.Pinned); err != nil {
		return s, err
	}
	if embedModel != "" {
		if err := d.sql.QueryRow(`SELECT COUNT(*) FROM memory_embeddings e
			JOIN memories m ON m.id = e.memory_id WHERE m.expired_at IS NULL AND e.model = ?`,
			embedModel).Scan(&s.Embedded); err != nil {
			return s, err
		}
	}
	// Docs and wiki records ride the same one-shot stats so consumers
	// (the console's content-aware dropdowns, the TUI) never need an
	// N+1 sweep to learn which projects hold content. Docs counts
	// tombstones too: the console's Docs tab lists retired docs (their
	// version history is restorable), so retiring a project's last doc
	// must not make the project — and the way back — unreachable.
	// Records stays live-only: the wiki tab hides deleted records, and
	// its "all projects…" switch is the escape hatch docs don't have.
	if err := d.sql.QueryRow(`SELECT COUNT(*) FROM docs`).Scan(&s.Docs); err != nil {
		return s, err
	}
	if err := d.sql.QueryRow(`SELECT COUNT(*) FROM col_records WHERE deleted = 0`).Scan(&s.Records); err != nil {
		return s, err
	}
	return s, nil
}

// step applies one migration version atomically: the DDL and the
// schema_version bump inside the SQL commit together, so a crash
// mid-step leaves either the old schema or the new — never a partial
// schema under the old version number, which a re-run would trip over.
func (d *DB) step(stmts string) error {
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(stmts); err != nil {
		return err
	}
	return tx.Commit()
}

func (d *DB) migrate() error {
	if _, err := d.sql.Exec(`CREATE TABLE IF NOT EXISTS meta(key TEXT PRIMARY KEY, value TEXT NOT NULL)`); err != nil {
		return err
	}
	var v int
	err := d.sql.QueryRow(`SELECT value FROM meta WHERE key='schema_version'`).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		v = 0
	} else if err != nil {
		return err
	}
	if v > currentSchema {
		return fmt.Errorf("database schema v%d is newer than this binary (v%d)", v, currentSchema)
	}
	if v > 0 && v < currentSchema && MigrateGate != nil {
		if err := MigrateGate(d.path, v, currentSchema); err != nil {
			return err
		}
	}
	// INVARIANT for both FTS pairs below (events_fts here, memories_fts in
	// v2): external-content FTS5 synced by INSERT/DELETE triggers only.
	// Nothing may UPDATE an indexed column (events.user_request/
	// assistant_response, memories.text) — there is no UPDATE trigger, so
	// such a write would silently desynchronize search. Supersede inserts
	// a new row and ImportMemory deliberately never touches text for
	// exactly this reason; a future column update needs an AFTER UPDATE
	// trigger pair or a RebuildFTS call.
	if v < 1 {
		if err := d.step(`
CREATE TABLE events(
  id TEXT PRIMARY KEY,
  idempotency_key TEXT NOT NULL UNIQUE,
  schema_version INTEGER NOT NULL,
  client TEXT NOT NULL,
  session_id TEXT NOT NULL,
  turn_id TEXT NOT NULL,
  kind TEXT NOT NULL,
  outcome TEXT NOT NULL,
  ts TEXT NOT NULL,
  user_request TEXT NOT NULL DEFAULT '',
  assistant_response TEXT NOT NULL DEFAULT '',
  tool_summary TEXT NOT NULL DEFAULT '[]',
  touched_paths TEXT NOT NULL DEFAULT '[]',
  git_branch TEXT NOT NULL DEFAULT '',
  git_status TEXT NOT NULL DEFAULT '',
  handoff_path TEXT NOT NULL DEFAULT '',
  handoff_hash TEXT NOT NULL DEFAULT '',
  parent_event_id TEXT,
  truncated INTEGER NOT NULL DEFAULT 0,
  created_at TEXT NOT NULL
);
CREATE INDEX idx_events_session ON events(session_id, id);
CREATE VIRTUAL TABLE events_fts USING fts5(
  user_request, assistant_response, content='events', content_rowid='rowid'
);
CREATE TRIGGER events_ai AFTER INSERT ON events BEGIN
  INSERT INTO events_fts(rowid, user_request, assistant_response)
  VALUES (new.rowid, new.user_request, new.assistant_response);
END;
CREATE TRIGGER events_ad AFTER DELETE ON events BEGIN
  INSERT INTO events_fts(events_fts, rowid, user_request, assistant_response)
  VALUES ('delete', old.rowid, old.user_request, old.assistant_response);
END;
INSERT INTO meta(key,value) VALUES('schema_version','1')
  ON CONFLICT(key) DO UPDATE SET value='1';
`); err != nil {
			return err
		}
	}
	if v < 2 {
		if err := d.step(`
CREATE TABLE memories(
  id TEXT PRIMARY KEY,
  text TEXT NOT NULL,
  created_at TEXT NOT NULL,
  expired_at TEXT,
  valid_at TEXT,
  invalid_at TEXT,
  superseded_by TEXT,
  pinned INTEGER NOT NULL DEFAULT 0,
  actor TEXT NOT NULL DEFAULT ''
);
CREATE VIRTUAL TABLE memories_fts USING fts5(
  text, content='memories', content_rowid='rowid'
);
CREATE TRIGGER memories_ai AFTER INSERT ON memories BEGIN
  INSERT INTO memories_fts(rowid, text) VALUES (new.rowid, new.text);
END;
CREATE TRIGGER memories_ad AFTER DELETE ON memories BEGIN
  INSERT INTO memories_fts(memories_fts, rowid, text)
  VALUES ('delete', old.rowid, old.text);
END;
CREATE TABLE memory_sources(
  memory_id TEXT NOT NULL,
  event_id TEXT NOT NULL,
  quote TEXT NOT NULL DEFAULT '',
  PRIMARY KEY(memory_id, event_id)
);
CREATE TABLE memory_audit(
  id TEXT PRIMARY KEY,
  memory_id TEXT NOT NULL,
  op TEXT NOT NULL,
  old_text TEXT,
  new_text TEXT,
  actor TEXT,
  ts TEXT NOT NULL
);
UPDATE meta SET value='2' WHERE key='schema_version';
`); err != nil {
			return err
		}
	}
	if v < 3 {
		// Knowledge-db structure (reference-app parity where it earns it):
		// typed facts, entity tags, inter-fact links, confidence with a
		// reinforcement rule. No graph server, no embeddings — plain tables.
		if err := d.step(`
ALTER TABLE memories ADD COLUMN kind TEXT NOT NULL DEFAULT 'fact';
ALTER TABLE memories ADD COLUMN confidence REAL NOT NULL DEFAULT 0.6;
CREATE TABLE memory_tags(
  memory_id TEXT NOT NULL,
  tag TEXT NOT NULL,
  PRIMARY KEY(memory_id, tag)
);
CREATE INDEX idx_memory_tags_tag ON memory_tags(tag);
CREATE TABLE memory_links(
  from_id TEXT NOT NULL,
  to_id TEXT NOT NULL,
  rel TEXT NOT NULL DEFAULT 'related',
  PRIMARY KEY(from_id, to_id, rel)
);
UPDATE meta SET value='3' WHERE key='schema_version';
`); err != nil {
			return err
		}
	}
	if v < 4 {
		// Semantic recall: one embedding per (memory, model), float32 blob.
		// Machine-local derived data — rebuildable, so not part of sync.
		if err := d.step(`
CREATE TABLE memory_embeddings(
  memory_id TEXT NOT NULL,
  model TEXT NOT NULL,
  dim INTEGER NOT NULL,
  vec BLOB NOT NULL,
  PRIMARY KEY(memory_id, model)
);
UPDATE meta SET value='4' WHERE key='schema_version';
`); err != nil {
			return err
		}
	}
	if v < 5 {
		// Curation run history: the token/cost meter over time. Synced
		// between machines (id-idempotent) so dashboards see hub runs.
		if err := d.step(`
CREATE TABLE curate_runs(
  id TEXT PRIMARY KEY,
  ts TEXT NOT NULL,
  host TEXT NOT NULL DEFAULT '',
  events_read INTEGER NOT NULL DEFAULT 0,
  written INTEGER NOT NULL DEFAULT 0,
  reasserted INTEGER NOT NULL DEFAULT 0,
  skipped INTEGER NOT NULL DEFAULT 0,
  input_tokens INTEGER NOT NULL DEFAULT 0,
  output_tokens INTEGER NOT NULL DEFAULT 0,
  cost_usd REAL NOT NULL DEFAULT 0
);
CREATE INDEX curate_runs_ts ON curate_runs(ts);
UPDATE meta SET value='5' WHERE key='schema_version';
`); err != nil {
			return err
		}
	}
	if v < 6 {
		// Which model produced the tokens — per-model cost breakdown.
		if err := d.step(`
ALTER TABLE curate_runs ADD COLUMN model TEXT NOT NULL DEFAULT '';
UPDATE meta SET value='6' WHERE key='schema_version';
`); err != nil {
			return err
		}
	}
	if v < 7 {
		// The consumed journal window per run: a zero-yield run (events
		// consumed, nothing written — possibly a guardrail's clean [])
		// stays auditable and its exact window re-curable.
		if err := d.step(`
ALTER TABLE curate_runs ADD COLUMN first_event TEXT NOT NULL DEFAULT '';
ALTER TABLE curate_runs ADD COLUMN last_event TEXT NOT NULL DEFAULT '';
UPDATE meta SET value='7' WHERE key='schema_version';
`); err != nil {
			return err
		}
	}
	// v8: shared documents (docs/DESIGN-shared-docs.md) — CAS-versioned
	// whole files, deliberately distinct from memories: a document is not
	// a fact, and supersession/dedup/ranking are the wrong operations on
	// a runbook.
	if v < 8 {
		if err := d.step(`
CREATE TABLE docs(
  name TEXT PRIMARY KEY,
  body TEXT NOT NULL,
  rev INTEGER NOT NULL,
  updated_at TEXT NOT NULL,
  updated_by TEXT NOT NULL DEFAULT '',
  deleted INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE doc_revisions(
  name TEXT NOT NULL,
  rev INTEGER NOT NULL,
  body TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  updated_by TEXT NOT NULL DEFAULT '',
  deleted INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY(name, rev)
);
UPDATE meta SET value='8' WHERE key='schema_version';`); err != nil {
			return err
		}
	}
	// v9: structured collections (docs/DESIGN-structured-docs.md) —
	// record-granular CAS for authored structured state; the record pair
	// mirrors the docs pair with a composite (collection, id) key.
	if v < 9 {
		if err := d.step(`
CREATE TABLE col_records(
  collection TEXT NOT NULL,
  id TEXT NOT NULL,
  body TEXT NOT NULL,
  rev INTEGER NOT NULL,
  updated_at TEXT NOT NULL,
  updated_by TEXT NOT NULL DEFAULT '',
  deleted INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY(collection, id)
);
CREATE TABLE col_revisions(
  collection TEXT NOT NULL,
  id TEXT NOT NULL,
  rev INTEGER NOT NULL,
  body TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  updated_by TEXT NOT NULL DEFAULT '',
  deleted INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY(collection, id, rev)
);
UPDATE meta SET value='9' WHERE key='schema_version';`); err != nil {
			return err
		}
	}
	// v10: memory_audit is only ever probed per-memory (MAX(ts) for the
	// review-staleness predicate) yet its sole index was the PK — a full
	// table scan per live memory, multiplied across every project once
	// /v1/overview began carrying per-window review counts (PR #20).
	// (memory_id, ts) serves that MAX with an index-only descent.
	if v < 10 {
		if err := d.step(`
CREATE INDEX idx_memory_audit_memory ON memory_audit(memory_id, ts);
UPDATE meta SET value='10' WHERE key='schema_version';`); err != nil {
			return err
		}
	}
	if v < 11 {
		// Task tables (tasks.go): additive, one transaction with the
		// version bump. Reserved stores (user, group-*) get the tables too
		// — the schema is uniform — but tasks.go refuses to write there.
		// Like every step above this is a one-shot migration literal:
		// later schema changes get their own step, never an edit here.
		if err := d.step(`
CREATE TABLE tasks(
  id TEXT PRIMARY KEY,
  state TEXT NOT NULL,
  archived INTEGER NOT NULL,
  assignee TEXT NOT NULL,
  body TEXT NOT NULL);
CREATE INDEX idx_tasks_state ON tasks(archived, state, id);
CREATE INDEX idx_tasks_assignee ON tasks(assignee, id);
CREATE TABLE task_history(
  task_id TEXT NOT NULL REFERENCES tasks(id),
  revision INTEGER NOT NULL,
  body TEXT NOT NULL,
  PRIMARY KEY(task_id, revision));
CREATE TABLE task_comments(
  sequence INTEGER PRIMARY KEY AUTOINCREMENT,
  id TEXT NOT NULL UNIQUE,
  task_id TEXT NOT NULL REFERENCES tasks(id),
  body TEXT NOT NULL,
  actor TEXT NOT NULL,
  created_at TEXT NOT NULL);
CREATE INDEX idx_task_comments_task ON task_comments(task_id, sequence);
CREATE TABLE task_requests(
  actor TEXT NOT NULL,
  operation TEXT NOT NULL,
  scope TEXT NOT NULL,
  key TEXT NOT NULL,
  digest TEXT NOT NULL,
  result TEXT NOT NULL,
  PRIMARY KEY(actor, operation, scope, key));
UPDATE meta SET value='11' WHERE key='schema_version';`); err != nil {
			return err
		}
	}
	if v < 12 {
		// Epics (epics.go): a task-shaped grouping table with its own
		// history, and the task's optional epic column, indexed for the
		// filter. Additive; one transaction with the version bump.
		if err := d.step(`
CREATE TABLE epics(
  id TEXT PRIMARY KEY,
  state TEXT NOT NULL,
  body TEXT NOT NULL);
CREATE INDEX idx_epics_state ON epics(state, id);
CREATE TABLE epic_history(
  epic_id TEXT NOT NULL REFERENCES epics(id),
  revision INTEGER NOT NULL,
  body TEXT NOT NULL,
  PRIMARY KEY(epic_id, revision));
ALTER TABLE tasks ADD COLUMN epic TEXT NOT NULL DEFAULT '';
CREATE INDEX idx_tasks_epic ON tasks(epic, id);
UPDATE meta SET value='12' WHERE key='schema_version';`); err != nil {
			return err
		}
	}
	if v < 13 {
		// Typed references (taskrefs.go): a data rewrite of the stored
		// string references and a recomputation of the task receipts,
		// in Go, one transaction with the version bump. No DDL.
		if err := d.migrateTypedRefs(); err != nil {
			return err
		}
	}
	if v < 14 {
		if err := d.step(`
CREATE TABLE teams(id TEXT PRIMARY KEY, name TEXT NOT NULL UNIQUE, body TEXT NOT NULL);
CREATE TABLE team_events(sequence INTEGER PRIMARY KEY AUTOINCREMENT, team_id TEXT NOT NULL REFERENCES teams(id), body TEXT NOT NULL);
CREATE INDEX idx_team_events_team ON team_events(team_id,sequence);
UPDATE meta SET value='14' WHERE key='schema_version';`); err != nil {
			return err
		}
	}
	if v < 15 {
		if err := d.step(`
CREATE TABLE team_sessions(id TEXT PRIMARY KEY, team_id TEXT NOT NULL REFERENCES teams(id), role TEXT NOT NULL, state TEXT NOT NULL, body TEXT NOT NULL);
CREATE INDEX idx_team_sessions_team ON team_sessions(team_id,id);
CREATE UNIQUE INDEX idx_team_coordinator ON team_sessions(team_id) WHERE role='coordinator' AND state='active';
CREATE TABLE team_session_control(team_id TEXT PRIMARY KEY REFERENCES teams(id), coordinator_generation INTEGER NOT NULL DEFAULT 0);
UPDATE meta SET value='15' WHERE key='schema_version';`); err != nil {
			return err
		}
	}
	if v < 16 {
		if err := d.step(`
CREATE TABLE team_messages(sequence INTEGER PRIMARY KEY AUTOINCREMENT,id TEXT NOT NULL UNIQUE,team_id TEXT NOT NULL REFERENCES teams(id),body TEXT NOT NULL);
CREATE INDEX idx_team_messages_team ON team_messages(team_id,sequence);
CREATE TABLE team_deliveries(message_id TEXT NOT NULL REFERENCES team_messages(id),session_id TEXT NOT NULL REFERENCES team_sessions(id),delivered_at TEXT NOT NULL DEFAULT '',delivery_count INTEGER NOT NULL DEFAULT 0,acked_at TEXT NOT NULL DEFAULT '',PRIMARY KEY(message_id,session_id));
CREATE INDEX idx_team_deliveries_inbox ON team_deliveries(session_id,acked_at,message_id);
UPDATE meta SET value='16' WHERE key='schema_version';`); err != nil {
			return err
		}
	}
	if v < 17 {
		if err := d.step(`
CREATE TABLE team_managed_tasks(task_id TEXT PRIMARY KEY REFERENCES tasks(id),team_id TEXT NOT NULL REFERENCES teams(id));
CREATE TABLE team_assignments(id TEXT PRIMARY KEY,team_id TEXT NOT NULL REFERENCES teams(id),task_id TEXT NOT NULL REFERENCES team_managed_tasks(task_id),worker_id TEXT NOT NULL REFERENCES team_sessions(id),state TEXT NOT NULL,reserved INTEGER NOT NULL CHECK(reserved IN (0,1)),body TEXT NOT NULL);
CREATE UNIQUE INDEX idx_team_assignment_task ON team_assignments(task_id) WHERE reserved=1;
CREATE UNIQUE INDEX idx_team_assignment_worker ON team_assignments(worker_id) WHERE reserved=1;
CREATE INDEX idx_team_assignment_team ON team_assignments(team_id,id);
UPDATE meta SET value='17' WHERE key='schema_version';`); err != nil {
			return err
		}
	}
	if v < 18 {
		// Assignments reference the management row under enforced foreign keys,
		// so releasing a task from team management flips a flag instead of
		// deleting the row; historical attempts keep their reference.
		if err := d.step(`
ALTER TABLE team_managed_tasks ADD COLUMN managed INTEGER NOT NULL DEFAULT 1 CHECK(managed IN (0,1));
UPDATE meta SET value='18' WHERE key='schema_version';`); err != nil {
			return err
		}
	}
	if v < 19 {
		// Reservation ledger (task_reservations.go). Rows persist after release
		// so a later claim cannot reuse an earlier fence. Existing task rows and
		// legacy team tables are unchanged. The version bump makes older binaries
		// refuse this database instead of silently ignoring active holds.
		if err := d.step(`
CREATE TABLE task_reservations(
  task_id TEXT PRIMARY KEY REFERENCES tasks(id),
  fence INTEGER NOT NULL CHECK(fence >= 1),
  active_id TEXT NOT NULL DEFAULT '',
  holder_mode TEXT NOT NULL DEFAULT '',
  holder_ref TEXT NOT NULL DEFAULT '',
  CHECK ((active_id = '' AND holder_mode = '' AND holder_ref = '') OR
         (active_id <> '' AND holder_mode <> '' AND holder_ref <> '')));
CREATE TABLE task_reservation_events(
  sequence INTEGER PRIMARY KEY AUTOINCREMENT,
  task_id TEXT NOT NULL REFERENCES tasks(id),
  fence INTEGER NOT NULL,
  operation TEXT NOT NULL,
  body TEXT NOT NULL);
CREATE INDEX idx_task_reservation_events_task ON task_reservation_events(task_id, sequence);
CREATE TABLE task_reservation_requests(
  principal TEXT NOT NULL,
  operation TEXT NOT NULL,
  task_id TEXT NOT NULL,
  key TEXT NOT NULL,
  digest TEXT NOT NULL,
  result TEXT NOT NULL,
  PRIMARY KEY(principal, operation, task_id, key));
UPDATE meta SET value='19' WHERE key='schema_version';`); err != nil {
			return err
		}
	}
	if v < 20 {
		// The verified binding of a reservation's holder (task C5a): who holds
		// it, in which mode and under which team profile, role, session and
		// generation. A hold from before this version has no binding and so
		// matches no caller: it stays held until recovery (C5c) closes it.
		if err := d.step(`
ALTER TABLE task_reservations ADD COLUMN bound_user TEXT NOT NULL DEFAULT '';
ALTER TABLE task_reservations ADD COLUMN bound_mode TEXT NOT NULL DEFAULT '';
ALTER TABLE task_reservations ADD COLUMN bound_profile TEXT NOT NULL DEFAULT '';
ALTER TABLE task_reservations ADD COLUMN bound_team TEXT NOT NULL DEFAULT '';
ALTER TABLE task_reservations ADD COLUMN bound_role TEXT NOT NULL DEFAULT '';
ALTER TABLE task_reservations ADD COLUMN bound_session TEXT NOT NULL DEFAULT '';
ALTER TABLE task_reservations ADD COLUMN bound_generation TEXT NOT NULL DEFAULT '';
UPDATE meta SET value='20' WHERE key='schema_version';`); err != nil {
			return err
		}
	}
	if v < 21 {
		// Recovery and closure evidence (tasks C5c and C5c-w). The service
		// whose verified team context set the hold, and, per task and
		// service, the last reservation that service established and how it
		// closed, so aicrew's read scope can answer "closed" after someone
		// else takes the task.
		if err := d.step(`
ALTER TABLE task_reservations ADD COLUMN bound_service TEXT NOT NULL DEFAULT '';
CREATE TABLE task_reservation_services(
  task_id TEXT NOT NULL REFERENCES tasks(id),
  service_id TEXT NOT NULL,
  reservation_id TEXT NOT NULL,
  closing_fence INTEGER NOT NULL DEFAULT 0,
  closed_by TEXT NOT NULL DEFAULT '',
  closed_at TEXT NOT NULL DEFAULT '',
  task_revision INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY(task_id, service_id));
UPDATE meta SET value='21' WHERE key='schema_version';`); err != nil {
			return err
		}
	}
	if v < 22 {
		// Coordination-backed transitions (task C5b). An offer's hold records
		// the worker aicrew named, so only that worker's accepted attempt can
		// take it over.
		if err := d.step(`
ALTER TABLE task_reservations ADD COLUMN intended_user TEXT NOT NULL DEFAULT '';
ALTER TABLE task_reservations ADD COLUMN intended_agent TEXT NOT NULL DEFAULT '';
UPDATE meta SET value='22' WHERE key='schema_version';`); err != nil {
			return err
		}
	}
	if v < 23 {
		// Aicrew's read scope (task C6b, decision D6-4). A receipt records the
		// reservation its transition acted on and when it committed. A
		// transition committed under a verified coordination fact also records
		// the service that answered and the proof's p1_ digest. The read scope
		// sees exactly the records that carry its own service, so a receipt
		// from before this version reads as none.
		if err := d.step(`
ALTER TABLE task_reservation_requests ADD COLUMN service_id TEXT NOT NULL DEFAULT '';
ALTER TABLE task_reservation_requests ADD COLUMN proof_digest TEXT NOT NULL DEFAULT '';
ALTER TABLE task_reservation_requests ADD COLUMN reservation_id TEXT NOT NULL DEFAULT '';
ALTER TABLE task_reservation_requests ADD COLUMN committed_at TEXT NOT NULL DEFAULT '';
CREATE INDEX idx_task_reservation_requests_proof ON task_reservation_requests(service_id, proof_digest);
CREATE INDEX idx_task_reservation_requests_task ON task_reservation_requests(task_id, operation);
UPDATE meta SET value='23' WHERE key='schema_version';`); err != nil {
			return err
		}
	}
	if v < 24 {
		// The board feed (aicrew's board.read). Every write that sets a
		// task's state appends one row; the AUTOINCREMENT sequence is the
		// feed's cursor, stable across VACUUM, unlike task_history's rowid.
		// The rows are backfilled from the history: a task's first revision
		// is a change from no state, and a later one counts when its state
		// differs from the revision before it.
		if err := d.step(`
CREATE TABLE task_state_changes(
  sequence INTEGER PRIMARY KEY AUTOINCREMENT,
  task_id TEXT NOT NULL REFERENCES tasks(id),
  revision INTEGER NOT NULL,
  from_state TEXT NOT NULL,
  to_state TEXT NOT NULL,
  at TEXT NOT NULL,
  UNIQUE(task_id, revision));
INSERT INTO task_state_changes(task_id, revision, from_state, to_state, at)
SELECT task_id, revision, COALESCE(prev, ''), state, at FROM (
  SELECT task_id, revision,
    COALESCE(json_extract(body, '$.task.state'), '') AS state,
    LAG(COALESCE(json_extract(body, '$.task.state'), '')) OVER (PARTITION BY task_id ORDER BY revision) AS prev,
    COALESCE(json_extract(body, '$.task.updated_at'), '') AS at
  FROM task_history)
WHERE prev IS NULL OR prev <> state
ORDER BY at, task_id, revision;
UPDATE meta SET value='24' WHERE key='schema_version';`); err != nil {
			return err
		}
	}
	// v25: task search. One FTS5 table holds a row per task (its title,
	// and its objective, acceptance criteria and non-goals as text) and a
	// row per comment. Triggers keep it in step with every writer of
	// tasks and task_comments, so no writer can forget it; it stores its
	// own copy of the text, so a VACUUM that renumbers the base tables'
	// rowids cannot desynchronize it.
	if v < 25 {
		if err := d.step(`
CREATE VIRTUAL TABLE IF NOT EXISTS task_fts USING fts5(task_id UNINDEXED, kind UNINDEXED, title, text);
CREATE TRIGGER IF NOT EXISTS tasks_fts_ai AFTER INSERT ON tasks BEGIN
  INSERT INTO task_fts(task_id, kind, title, text) VALUES (new.id, 'task', ` + taskFTSTitle("new.body") + `, ` + taskFTSText("new.body") + `);
END;
CREATE TRIGGER IF NOT EXISTS tasks_fts_au AFTER UPDATE OF body ON tasks BEGIN
  DELETE FROM task_fts WHERE task_id = old.id AND kind = 'task';
  INSERT INTO task_fts(task_id, kind, title, text) VALUES (new.id, 'task', ` + taskFTSTitle("new.body") + `, ` + taskFTSText("new.body") + `);
END;
CREATE TRIGGER IF NOT EXISTS tasks_fts_ad AFTER DELETE ON tasks BEGIN
  DELETE FROM task_fts WHERE task_id = old.id;
END;
CREATE TRIGGER IF NOT EXISTS task_comments_fts_ai AFTER INSERT ON task_comments BEGIN
  INSERT INTO task_fts(task_id, kind, title, text) VALUES (new.task_id, 'comment', '', new.body);
END;
` + taskFTSFill + `
UPDATE meta SET value='25' WHERE key='schema_version';`); err != nil {
			return err
		}
	}
	if v < 26 {
		// A feature is a task row of kind feature (DESIGN-feature-record.md).
		// The column is added only when missing, so the step is safe to run
		// again over a schema version that was set back.
		var has bool
		if err := d.sql.QueryRow(`SELECT EXISTS(SELECT 1 FROM pragma_table_info('tasks') WHERE name='kind')`).Scan(&has); err != nil {
			return err
		}
		add := ""
		if !has {
			add = "ALTER TABLE tasks ADD COLUMN kind TEXT NOT NULL DEFAULT 'task' CHECK(kind IN ('task','feature'));\n"
		}
		if err := d.step(add + `CREATE INDEX IF NOT EXISTS idx_tasks_kind ON tasks(kind, archived, state, id);
UPDATE meta SET value='26' WHERE key='schema_version';`); err != nil {
			return err
		}
	}
	if v < 27 {
		// A hub administrator's change to a comment (DESIGN-access-control.md,
		// "Redacting a comment"): changed records it, and the trigger keeps
		// the task search index in step with the new body. The index row of
		// a comment has no comment id, so the trigger removes the rows of the
		// task whose text is the old body and puts back those of any other
		// comment of the task with the same body. The step is one-way: an
		// older binary refuses a newer store.
		var has bool
		if err := d.sql.QueryRow(`SELECT EXISTS(SELECT 1 FROM pragma_table_info('task_comments') WHERE name='changed')`).Scan(&has); err != nil {
			return err
		}
		add := ""
		if !has {
			add = "ALTER TABLE task_comments ADD COLUMN changed TEXT NOT NULL DEFAULT '';\n"
		}
		if err := d.step(add + `CREATE TRIGGER IF NOT EXISTS task_comments_fts_au AFTER UPDATE OF body ON task_comments BEGIN
  DELETE FROM task_fts WHERE task_id = old.task_id AND kind = 'comment' AND text = old.body;
  INSERT INTO task_fts(task_id, kind, title, text) VALUES (new.task_id, 'comment', '', new.body);
  INSERT INTO task_fts(task_id, kind, title, text) SELECT task_id, 'comment', '', body FROM task_comments
    WHERE task_id = old.task_id AND body = old.body AND id <> old.id;
END;
UPDATE meta SET value='27' WHERE key='schema_version';`); err != nil {
			return err
		}
	}
	if v < 28 {
		// Review records on a task (taskreviews.go): typed, append-only,
		// with a per-task total order. Not in the task search index. The
		// step is one-way: an older binary refuses a newer store.
		if err := d.step(`CREATE TABLE IF NOT EXISTS task_reviews(
  sequence INTEGER PRIMARY KEY AUTOINCREMENT,
  id TEXT NOT NULL UNIQUE,
  task_id TEXT NOT NULL REFERENCES tasks(id),
  task_sequence INTEGER NOT NULL,
  actor TEXT NOT NULL,
  team_service TEXT NOT NULL,
  team_id TEXT NOT NULL,
  context TEXT NOT NULL,
  created_at TEXT NOT NULL,
  changed TEXT NOT NULL DEFAULT '',
  record TEXT NOT NULL,
  UNIQUE(task_id, task_sequence));
UPDATE meta SET value='28' WHERE key='schema_version';`); err != nil {
			return err
		}
	}
	if v < 29 {
		// A task's typed size (task_size.go): a column beside the snapshot,
		// set only by triage, kept by every other write. No backfill: a
		// task without one reads as not set. The column is added only when
		// missing, so the step is safe to run again over a schema version
		// that was set back. One-way: an older binary refuses a newer store.
		var has bool
		if err := d.sql.QueryRow(`SELECT EXISTS(SELECT 1 FROM pragma_table_info('tasks') WHERE name='size')`).Scan(&has); err != nil {
			return err
		}
		add := ""
		if !has {
			add = "ALTER TABLE tasks ADD COLUMN size TEXT NOT NULL DEFAULT '' CHECK(size IN ('','XS','S','M','L','XL'));\n"
		}
		if err := d.step(add + `UPDATE meta SET value='29' WHERE key='schema_version';`); err != nil {
			return err
		}
	}
	return nil
}

// taskFTSTitle and taskFTSText read a task's indexed text from its stored
// body (the JSON column body names).
func taskFTSTitle(body string) string {
	return `COALESCE(json_extract(` + body + `,'$.title'),'')`
}

func taskFTSText(body string) string {
	return `COALESCE(json_extract(` + body + `,'$.objective'),'')||char(10)||COALESCE(json_extract(` + body + `,'$.acceptance_criteria'),'')||char(10)||COALESCE(json_extract(` + body + `,'$.non_goals'),'')`
}

// taskFTSFill refills the task search index from the base tables: the
// migration's first fill and RebuildFTS.
var taskFTSFill = `DELETE FROM task_fts;
INSERT INTO task_fts(task_id, kind, title, text) SELECT id, 'task', ` + taskFTSTitle("body") + `, ` + taskFTSText("body") + ` FROM tasks;
INSERT INTO task_fts(task_id, kind, title, text) SELECT task_id, 'comment', '', body FROM task_comments;`

// CurateRun is one recorded curation run (the maintenance cost meter).
type CurateRun struct {
	ID           string  `json:"id"`
	TS           string  `json:"ts"`
	Host         string  `json:"host,omitempty"`
	Model        string  `json:"model,omitempty"`
	EventsRead   int     `json:"events_read"`
	Written      int     `json:"written"`
	Reasserted   int     `json:"reasserted"`
	Skipped      int     `json:"skipped"`
	InputTokens  int64   `json:"input_tokens"`
	OutputTokens int64   `json:"output_tokens"`
	CostUSD      float64 `json:"cost_usd,omitempty"`
	FirstEvent   string  `json:"first_event,omitempty"` // consumed window,
	LastEvent    string  `json:"last_event,omitempty"`  // for re-curation audits
}

// AddCurateRun records a run; idempotent on ID (sync-safe).
func (d *DB) AddCurateRun(r *CurateRun) error {
	if r.ID == "" {
		r.ID = uuidv7.New()
	}
	_, err := d.sql.Exec(`INSERT OR IGNORE INTO curate_runs
		(id, ts, host, model, events_read, written, reasserted, skipped, input_tokens, output_tokens, cost_usd, first_event, last_event)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		r.ID, r.TS, r.Host, r.Model, r.EventsRead, r.Written, r.Reasserted, r.Skipped,
		r.InputTokens, r.OutputTokens, r.CostUSD, r.FirstEvent, r.LastEvent)
	return err
}

// LastCurateRun returns the newest run, or nil.
func (d *DB) LastCurateRun() (*CurateRun, error) {
	r := &CurateRun{}
	err := d.sql.QueryRow(`SELECT id, ts, host, model, events_read, written, reasserted,
		skipped, input_tokens, output_tokens, cost_usd, first_event, last_event FROM curate_runs
		ORDER BY ts DESC LIMIT 1`).Scan(&r.ID, &r.TS, &r.Host, &r.Model, &r.EventsRead,
		&r.Written, &r.Reasserted, &r.Skipped, &r.InputTokens, &r.OutputTokens, &r.CostUSD,
		&r.FirstEvent, &r.LastEvent)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return r, err
}

// CurateUsage sums token usage for runs at or after sinceTS ("" = all).
func (d *DB) CurateUsage(sinceTS string) (in, out int64, cost float64, runs int, err error) {
	err = d.sql.QueryRow(`SELECT COALESCE(SUM(input_tokens),0),
		COALESCE(SUM(output_tokens),0), COALESCE(SUM(cost_usd),0), COUNT(*)
		FROM curate_runs WHERE ts >= ?`, sinceTS).Scan(&in, &out, &cost, &runs)
	return
}

// CurateRuns lists runs newest-first for export/sync.
func (d *DB) CurateRuns() ([]CurateRun, error) {
	rows, err := d.sql.Query(`SELECT id, ts, host, model, events_read, written, reasserted,
		skipped, input_tokens, output_tokens, cost_usd, first_event, last_event
		FROM curate_runs ORDER BY ts DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CurateRun
	for rows.Next() {
		var r CurateRun
		if err := rows.Scan(&r.ID, &r.TS, &r.Host, &r.Model, &r.EventsRead, &r.Written,
			&r.Reasserted, &r.Skipped, &r.InputTokens, &r.OutputTokens, &r.CostUSD,
			&r.FirstEvent, &r.LastEvent); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// Append sanitizes and inserts one event. The insert is idempotent on
// idempotency_key: a duplicate resolves to the existing row and inserted is
// false. This is the entire synchronous ingestion path — no enrichment here.
func (d *DB) Append(ev *schema.Event) (id string, inserted bool, err error) {
	if err := ev.Validate(); err != nil {
		return "", false, err
	}
	var anyTrunc bool
	san := func(s string) string {
		out, t := redact.String(s, redact.DefaultMaxFieldBytes)
		anyTrunc = anyTrunc || t
		return out
	}
	userReq := san(ev.UserRequest)
	reply := san(ev.AssistantReply)
	tools, t1 := redact.Strings(ev.ToolSummary, 4096)
	paths, t2 := redact.Strings(ev.TouchedPaths, 1024)
	anyTrunc = anyTrunc || t1 || t2
	gitStatus := san(ev.GitStatus)
	toolsJSON, _ := json.Marshal(tools)
	pathsJSON, _ := json.Marshal(paths)

	id = uuidv7.New()
	res, err := d.sql.Exec(`
INSERT INTO events(id, idempotency_key, schema_version, client, session_id,
  turn_id, kind, outcome, ts, user_request, assistant_response, tool_summary,
  touched_paths, git_branch, git_status, handoff_path, handoff_hash,
  parent_event_id, truncated, created_at)
VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(idempotency_key) DO NOTHING`,
		id, ev.IdempotencyKey, ev.SchemaVersion, ev.Client, ev.SessionID,
		ev.TurnID, ev.Kind, ev.Outcome, ev.TS, userReq, reply, string(toolsJSON),
		string(pathsJSON), ev.GitBranch, gitStatus, ev.HandoffPath,
		ev.HandoffHash, nullable(ev.ParentEventID), boolInt(anyTrunc),
		time.Now().UTC().Format(time.RFC3339))
	if err != nil {
		return "", false, err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		// Idempotent retry: return the existing row's id.
		var existing string
		if err := d.sql.QueryRow(`SELECT id FROM events WHERE idempotency_key=?`,
			ev.IdempotencyKey).Scan(&existing); err != nil {
			return "", false, err
		}
		return existing, false, nil
	}
	return id, true, nil
}

// Sessions lists distinct session IDs with event counts and last activity.
func (d *DB) Sessions() ([]map[string]any, error) {
	rows, err := d.sql.Query(`
SELECT session_id, client, COUNT(*), MAX(ts) FROM events
GROUP BY session_id, client ORDER BY MAX(id) DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []map[string]any
	for rows.Next() {
		var sid, client, last string
		var n int
		if err := rows.Scan(&sid, &client, &n, &last); err != nil {
			return nil, err
		}
		out = append(out, map[string]any{
			"session_id": sid, "client": client, "events": n, "last_ts": last,
		})
	}
	return out, rows.Err()
}

// Timeline returns a session's events in insertion order, newest last.
// RecentEvents returns the newest events across all sessions, newest
// first (dashboard tail).
func (d *DB) RecentEvents(limit int) ([]StoredEvent, error) {
	if limit <= 0 || limit > 100 {
		limit = 10
	}
	rows, err := d.sql.Query(`SELECT `+cols+` FROM events ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	return scan(rows)
}

func (d *DB) Timeline(sessionID string, limit int) ([]StoredEvent, error) {
	if limit <= 0 || limit > 1000 {
		limit = 200
	}
	rows, err := d.sql.Query(`SELECT `+cols+` FROM events
WHERE session_id=? ORDER BY id DESC LIMIT ?`, sessionID, limit)
	if err != nil {
		return nil, err
	}
	evs, err := scan(rows)
	if err != nil {
		return nil, err
	}
	// Reverse to chronological order.
	for i, j := 0, len(evs)-1; i < j; i, j = i+1, j-1 {
		evs[i], evs[j] = evs[j], evs[i]
	}
	return evs, nil
}

// Latest returns a session's most recent event, or nil.
func (d *DB) Latest(sessionID string) (*StoredEvent, error) {
	rows, err := d.sql.Query(`SELECT `+cols+` FROM events
WHERE session_id=? ORDER BY id DESC LIMIT 1`, sessionID)
	if err != nil {
		return nil, err
	}
	evs, err := scan(rows)
	if err != nil || len(evs) == 0 {
		return nil, err
	}
	return &evs[0], nil
}

// ErrInvalidQuery refuses search terms that cannot reach an FTS5 MATCH.
var ErrInvalidQuery = errors.New("invalid query")

// checkFTSTerms is the one check every FTS entry point runs on its terms:
// SQLite ends a string at NUL, so a quoted MATCH term holding one fails as
// an unterminated string.
func checkFTSTerms(q string) error {
	if strings.ContainsRune(q, 0) {
		return fmt.Errorf("%w: search terms must not contain NUL", ErrInvalidQuery)
	}
	return nil
}

// ftsQuote turns a raw user query into a literal FTS5 phrase-per-token
// query: every token is double-quoted so hyphens, dots, and FTS operators
// in ordinary text cannot become syntax errors. Tokens AND together.
func ftsQuote(q string) string {
	fields := strings.Fields(q)
	for i, f := range fields {
		fields[i] = `"` + strings.ReplaceAll(f, `"`, `""`) + `"`
	}
	return strings.Join(fields, " ")
}

// Search runs deterministic FTS5 full-text search within this project.
func (d *DB) Search(query string, limit int) ([]StoredEvent, error) {
	if err := checkFTSTerms(query); err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 200 {
		limit = 20
	}
	rows, err := d.sql.Query(`SELECT `+cols+` FROM events
WHERE rowid IN (SELECT rowid FROM events_fts WHERE events_fts MATCH ? ORDER BY rank LIMIT ?)
ORDER BY id DESC`, ftsQuote(query), limit)
	if err != nil {
		return nil, err
	}
	return scan(rows)
}

// Retention deletes events older than maxAge (if >0) and then, if maxBytes>0,
// deletes oldest events until the database fits the byte budget. Scoped
// strictly to this project's database file; never follows links.
func (d *DB) Retention(maxAge time.Duration, maxBytes int64) (deleted int64, err error) {
	if maxAge > 0 {
		cutoff := time.Now().UTC().Add(-maxAge).Format(time.RFC3339)
		res, err := d.sql.Exec(`DELETE FROM events WHERE ts < ?`, cutoff)
		if err != nil {
			return deleted, err
		}
		n, _ := res.RowsAffected()
		deleted += n
	}
	if maxBytes > 0 {
		// events/memories carry TEXT primary keys, so their implicit
		// rowids are renumberable by VACUUM — and both FTS indexes are
		// external-content tables keyed on exactly those rowids. Every
		// exit from this loop after a VACUUM therefore rebuilds the FTS
		// indexes, or search could silently return wrong rows forever
		// (architecture review C5).
		vacuumed := false
		defer func() {
			if !vacuumed {
				return
			}
			if rerr := d.RebuildFTS(); rerr != nil && err == nil {
				err = rerr
			}
		}()
		for {
			size, serr := d.dbSize()
			if serr != nil || size <= maxBytes {
				return deleted, serr
			}
			res, derr := d.sql.Exec(`DELETE FROM events WHERE id IN
(SELECT id FROM events ORDER BY id ASC LIMIT 100)`)
			if derr != nil {
				return deleted, derr
			}
			n, _ := res.RowsAffected()
			deleted += n
			if n == 0 {
				return deleted, nil
			}
			if _, verr := d.sql.Exec(`VACUUM`); verr != nil {
				return deleted, verr
			}
			vacuumed = true
		}
	}
	return deleted, nil
}

// RebuildFTS rebuilds the search indexes from their base tables: both
// external-content indexes — the recovery path for any rowid/index
// desynchronization (VACUUM on the implicit-rowid base tables is the
// known cause) — and the task index. Safe to run any time; cost is
// proportional to the journal, KB and task sizes.
func (d *DB) RebuildFTS() error {
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(taskFTSFill); err != nil {
		return fmt.Errorf("rebuild task_fts: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("rebuild task_fts: %w", err)
	}
	if _, err := d.sql.Exec(`INSERT INTO events_fts(events_fts) VALUES('rebuild')`); err != nil {
		return fmt.Errorf("rebuild events_fts: %w", err)
	}
	if _, err := d.sql.Exec(`INSERT INTO memories_fts(memories_fts) VALUES('rebuild')`); err != nil {
		return fmt.Errorf("rebuild memories_fts: %w", err)
	}
	return nil
}

// MaxEventID returns the lexicographically largest event id (UUIDv7 order
// == time order), or "" for an empty journal. Used as the sync cursor.
func (d *DB) MaxEventID() (string, error) {
	var id string
	err := d.sql.QueryRow(`SELECT COALESCE(MAX(id),'') FROM events`).Scan(&id)
	return id, err
}

// DumpSince writes events with id > since (all events when since is empty).
func (d *DB) DumpSince(w io.Writer, since string) error {
	rows, err := d.sql.Query(`SELECT `+cols+` FROM events WHERE id > ? ORDER BY id ASC`, since)
	if err != nil {
		return err
	}
	evs, err := scan(rows)
	if err != nil {
		return err
	}
	enc := json.NewEncoder(w)
	for _, e := range evs {
		if err := enc.Encode(map[string]any{
			"project_id": d.projectID,
			"event":      e.Event,
		}); err != nil {
			return err
		}
	}
	return nil
}

// EventsSince returns up to limit events with id > since, oldest first.
func (d *DB) EventsSince(since string, limit int) ([]StoredEvent, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	rows, err := d.sql.Query(`SELECT `+cols+` FROM events WHERE id > ? ORDER BY id ASC LIMIT ?`,
		since, limit)
	if err != nil {
		return nil, err
	}
	return scan(rows)
}

// CountEventsSince counts the events with id > since.
func (d *DB) CountEventsSince(since string) (n int64, err error) {
	err = d.sql.QueryRow(`SELECT COUNT(*) FROM events WHERE id > ?`, since).Scan(&n)
	return n, err
}

// Dump writes every event as one JSON line in the adapter payload shape
// ({"project_id","event",...}), suitable for `aimem import-events` on
// another machine. Because idempotency keys are globally stable and inserts
// are ON CONFLICT DO NOTHING, importing a dump is a pure union — duplicates
// drop out, and cross-machine sync is conflict-free by construction.
func (d *DB) Dump(w io.Writer) error { return d.DumpSince(w, "") }

func (d *DB) dbSize() (int64, error) {
	var pageCount, pageSize int64
	if err := d.sql.QueryRow(`PRAGMA page_count`).Scan(&pageCount); err != nil {
		return 0, err
	}
	if err := d.sql.QueryRow(`PRAGMA page_size`).Scan(&pageSize); err != nil {
		return 0, err
	}
	return pageCount * pageSize, nil
}

const cols = `id, idempotency_key, schema_version, client, session_id, turn_id,
kind, outcome, ts, user_request, assistant_response, tool_summary,
touched_paths, git_branch, git_status, handoff_path, handoff_hash,
COALESCE(parent_event_id,''), truncated, created_at`

func scan(rows *sql.Rows) ([]StoredEvent, error) {
	defer rows.Close()
	var out []StoredEvent
	for rows.Next() {
		var e StoredEvent
		var tools, paths string
		var trunc int
		if err := rows.Scan(&e.ID, &e.IdempotencyKey, &e.SchemaVersion,
			&e.Client, &e.SessionID, &e.TurnID, &e.Kind, &e.Outcome, &e.TS,
			&e.UserRequest, &e.AssistantReply, &tools, &paths, &e.GitBranch,
			&e.GitStatus, &e.HandoffPath, &e.HandoffHash, &e.ParentEventID,
			&trunc, &e.CreatedAt); err != nil {
			return nil, err
		}
		json.Unmarshal([]byte(tools), &e.ToolSummary)
		json.Unmarshal([]byte(paths), &e.TouchedPaths)
		e.Truncated = trunc != 0
		out = append(out, e)
	}
	return out, rows.Err()
}

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
