// Package curation keeps the record of the hub's curation runs: how the
// last `aimem curate --all` and the last `aimem embed --all` ended, for the
// health answer and the board page.
//
// Those two commands write it, each once, when it ends; the service only
// reads it. A run that is killed writes nothing, so the record then says the
// last recorded end and its age. The record holds a class from a fixed list,
// an HTTP status, times and counts: no project name, and nothing of what a
// provider answered.
package curation

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"aimem/internal/filelock"
)

// The classes of a failure. The page has its own words for each.
const (
	NotConfigured  = "not_configured"  // no provider serves the model
	KeyRefused     = "key_refused"     // the provider refuses the key
	NoCredit       = "no_credit"       // the provider account has no credit or quota
	Unreachable    = "unreachable"     // no answer: connection, TLS, timeout
	ProviderError  = "provider_error"  // the provider answers with an error or a block
	Budget         = "budget"          // the hub's own budget is spent
	BudgetUnpriced = "budget_unpriced" // the hub's cap is in USD and no price is set
	ProjectBudget  = "project_budget"  // a project's own cap stopped that project
	Other          = "other"           // anything else; the journal has it
)

var classes = map[string]bool{NotConfigured: true, KeyRefused: true, NoCredit: true, Unreachable: true,
	ProviderError: true, Budget: true, BudgetUnpriced: true, ProjectBudget: true, Other: true}

// The outcomes of a run.
const (
	OK     = "ok"     // everything unread was read
	Idle   = "idle"   // nothing was unread, so no provider was called
	Partly = "partly" // some projects failed
	Failed = "failed"
	Off    = "off" // no model or no key is set, and no run succeeded before
)

// Entry is how the last run of one command ended.
type Entry struct {
	EndedAt string `json:"ended_at"`
	Outcome string `json:"outcome"`
	Class   string `json:"class,omitempty"`
	Call    string `json:"call,omitempty"`        // the kind of call a provider refused
	Status  int    `json:"http_status,omitempty"` // of the failure
	Window  string `json:"window,omitempty"`      // the budget window that stopped the run
	// Idle marks a failure kept over a later run that called no provider.
	Idle         bool   `json:"no_call_since,omitempty"`
	Projects     int    `json:"projects,omitempty"` // tried, with unread events
	Read         int    `json:"read,omitempty"`     // of them, read at least in part
	Failed       int    `json:"failed,omitempty"`   // of them, ended with an error
	Waiting      int64  `json:"waiting,omitempty"`  // events left unread by the failure
	FailingSince string `json:"failing_since,omitempty"`
	LastSuccess  string `json:"last_success,omitempty"`
	// IntervalS is the schedule's interval as a run stated it; 0 when none
	// did, and then no run is ever overdue.
	IntervalS int64 `json:"interval_s,omitempty"`
}

// Record is the file.
type Record struct {
	Version int    `json:"version"`
	Curate  *Entry `json:"curate,omitempty"`
	Embed   *Entry `json:"embed,omitempty"`
	// EmbedOff says that the last run found no embedding model set.
	EmbedOff bool `json:"embed_off,omitempty"`
}

const (
	fileName  = "curation.json"
	lockName  = "curation.lock"
	version   = 1
	maxRecord = 64 << 10
	lockWait  = 5 * time.Second

	renameTries = 10
)

// Path is the record's file under the state root.
func Path(root string) string { return filepath.Join(root, fileName) }

// ErrNewer is a record written by a later version of aimem.
var ErrNewer = errors.New("the record was written by a newer version")

// Read returns the record; a missing file is an empty one. What it reads is
// bounded, and only a regular file is opened.
func Read(root string) (Record, error) {
	var r Record
	fi, err := os.Lstat(Path(root))
	if errors.Is(err, os.ErrNotExist) {
		return r, nil
	}
	if err != nil {
		return r, err
	}
	if !fi.Mode().IsRegular() {
		return r, errors.New("the record is not a regular file")
	}
	f, err := os.Open(Path(root))
	if err != nil {
		return r, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxRecord+1))
	if err != nil {
		return r, err
	}
	if len(raw) > maxRecord {
		return r, fmt.Errorf("the record is larger than %d bytes", maxRecord)
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return Record{}, errors.New("the record is not valid JSON")
	}
	switch {
	case r.Version > version:
		return Record{}, ErrNewer
	case r.Version < 1:
		return Record{}, errors.New("the record states no version")
	}
	return r, nil
}

// Result is what one run found.
type Result struct {
	Outcome                string
	Class, Call, Window    string
	Status                 int
	Projects, Read, Failed int
	Waiting                int64
}

// next is the entry after a run that ended at now with r. interval is the
// schedule's interval when the run states one; a run without one keeps what
// an earlier run stated.
func next(prev *Entry, r Result, interval *int64, now time.Time) *Entry {
	at := now.UTC().Format(time.RFC3339)
	n := &Entry{EndedAt: at, Outcome: r.Outcome, Class: r.Class, Call: r.Call, Status: r.Status, Window: r.Window,
		Projects: r.Projects, Read: r.Read, Failed: r.Failed, Waiting: r.Waiting}
	if prev == nil {
		prev = &Entry{}
	}
	failing := prev.Outcome == Failed || prev.Outcome == Partly
	switch r.Outcome {
	case OK:
		prev.LastSuccess = at
	case Idle:
		// The run called no provider, so it proves nothing about one that
		// failed. That a model resolves again it does prove.
		if failing && prev.Class != NotConfigured {
			kept := *prev
			kept.EndedAt, kept.Idle = at, true
			n = &kept
		}
	case Off:
		if prev.LastSuccess != "" {
			n.Outcome = Failed
		}
	}
	n.LastSuccess, n.IntervalS = prev.LastSuccess, prev.IntervalS
	if interval != nil {
		n.IntervalS = *interval
	}
	n.FailingSince = ""
	if n.Outcome == Failed || n.Outcome == Partly {
		n.FailingSince = at
		if failing && prev.FailingSince != "" {
			n.FailingSince = prev.FailingSince
		}
	}
	return n
}

// WriteCurate records the end of `aimem curate --all`. embedOff says that no
// embedding model is set: the hub's schedule then runs no `aimem embed`, so
// an entry left from before would never change again, and it goes.
func WriteCurate(root string, r Result, embedOff bool, interval *int64, now time.Time) error {
	return update(root, func(rec *Record) {
		rec.Curate = next(rec.Curate, r, interval, now)
		if rec.EmbedOff = embedOff; embedOff {
			rec.Embed = nil
		}
	})
}

// WriteEmbed records the end of `aimem embed --all`; Off says that no
// embedding model is set.
func WriteEmbed(root string, r Result, now time.Time) error {
	return update(root, func(rec *Record) {
		if rec.EmbedOff = r.Outcome == Off; rec.EmbedOff {
			rec.Embed = nil
			return
		}
		rec.Embed = next(rec.Embed, r, nil, now)
	})
}

// update changes the record under a lock, so that of two runs ending at once
// neither drops what the other wrote. A record that cannot be read is
// started anew.
func update(root string, change func(*Record)) error {
	lock, err := os.OpenFile(filepath.Join(root, lockName), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close() // releases the lock
	for deadline := time.Now().Add(lockWait); ; time.Sleep(20 * time.Millisecond) {
		ok, err := filelock.TryLock(lock)
		if err != nil {
			return fmt.Errorf("the record's lock: %w", err)
		}
		if ok {
			break
		}
		if time.Now().After(deadline) {
			return errors.New("the record's lock is held by another process")
		}
	}
	rec, err := Read(root)
	if err != nil {
		rec = Record{}
	}
	rec.Version = version
	change(&rec)
	raw, err := json.MarshalIndent(rec, "", " ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(root, "."+fileName+"-*") // mode 0600
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(append(raw, '\n'))
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	// Windows refuses to replace a file while the service reads it.
	for try := 0; ; try++ {
		if err = os.Rename(tmp.Name(), Path(root)); err == nil || try == renameTries {
			return err
		}
		time.Sleep(20 * time.Millisecond)
	}
}
