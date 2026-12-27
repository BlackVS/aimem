package curation

import (
	"errors"
	"time"
)

// The states of an entry in the health answer, beside OK, Idle, Partly,
// Failed and Off.
const (
	NoRun      = "no_run"     // no run is recorded
	Unreadable = "unreadable" // the record cannot be read
)

// overdueAfter is how many intervals may pass without the end of a run.
const overdueAfter = 3

// EntryView is an entry as the health answer gives it. Every value is
// checked on the way: a class is one of the fixed list, a time is a time.
type EntryView struct {
	State        string `json:"state"`
	Class        string `json:"class,omitempty"`
	Call         string `json:"call,omitempty"`
	Status       int    `json:"http_status,omitempty"`
	Window       string `json:"window,omitempty"`
	NoCallSince  bool   `json:"no_call_since,omitempty"`
	Projects     int    `json:"projects,omitempty"`
	Read         int    `json:"read,omitempty"`
	Failed       int    `json:"failed,omitempty"`
	Waiting      int64  `json:"waiting,omitempty"`
	EndedAt      string `json:"ended_at,omitempty"`
	LastSuccess  string `json:"last_success,omitempty"`
	FailingSince string `json:"failing_since,omitempty"`
	IntervalS    int64  `json:"interval_s,omitempty"`
	// Overdue says that no run has ended for more than three intervals.
	Overdue bool `json:"overdue,omitempty"`
	// ClockAhead says that the recorded end lies in this host's future.
	ClockAhead bool `json:"clock_ahead,omitempty"`
	// Newer says that a later version of aimem wrote the record.
	Newer bool `json:"newer_version,omitempty"`
}

// View is the record as the health answer gives it. Mark is the worst of
// its parts: OK, Partly or Failed.
type View struct {
	Mark       string    `json:"mark"`
	Runs       EntryView `json:"runs"`
	Embeddings EntryView `json:"embeddings"`
}

var (
	calls   = map[string]bool{"completions": true, "embeddings": true, "claude_cli": true}
	windows = map[string]bool{"daily": true, "weekly": true, "monthly": true}
	states  = map[string]bool{OK: true, Idle: true, Partly: true, Failed: true, Off: true}
)

// Look reads the record for the health answer. started is when the service
// started: a hub that was off is given its intervals again before a run is
// overdue.
func Look(root string, now, started time.Time) View {
	r, err := Read(root)
	if err != nil {
		e := EntryView{State: Unreadable, Newer: errors.Is(err, ErrNewer)}
		return View{Mark: Partly, Runs: e, Embeddings: e}
	}
	v := View{Runs: look(r.Curate, now), Embeddings: look(r.Embed, now)}
	if r.Embed == nil && r.EmbedOff {
		v.Embeddings.State = Off
	}
	// The schedule runs both commands, and the first one states its interval.
	limit := time.Duration(v.Runs.IntervalS) * time.Second * overdueAfter
	v.Runs.Overdue = overdue(v.Runs, limit, now, started)
	v.Embeddings.Overdue = overdue(v.Embeddings, limit, now, started)
	v.Mark = OK
	for _, e := range []EntryView{v.Runs, v.Embeddings} {
		switch {
		case e.State == Failed || e.Overdue:
			v.Mark = Failed
		case e.State == Partly && v.Mark == OK:
			v.Mark = Partly
		}
	}
	return v
}

// overdue says that more than limit has passed since the entry's last end or
// the start of the service, whichever is later. An end in the future does not
// count. An entry without a run, or one that is off, is never overdue.
func overdue(e EntryView, limit time.Duration, now, started time.Time) bool {
	if limit <= 0 || e.State == Off || e.State == NoRun {
		return false
	}
	base := started
	if ended, err := time.Parse(time.RFC3339, e.EndedAt); err == nil && ended.After(base) && !e.ClockAhead {
		base = ended
	}
	return now.Sub(base) > limit
}

func look(e *Entry, now time.Time) EntryView {
	if e == nil {
		return EntryView{State: NoRun}
	}
	v := EntryView{State: e.Outcome, NoCallSince: e.Idle,
		Projects: max(e.Projects, 0), Read: max(e.Read, 0), Failed: max(e.Failed, 0), Waiting: max(e.Waiting, 0),
		EndedAt: checkTime(e.EndedAt), LastSuccess: checkTime(e.LastSuccess), FailingSince: checkTime(e.FailingSince)}
	if !states[e.Outcome] {
		v.State = Failed
	}
	if v.State == Partly || v.State == Failed {
		if v.Class = e.Class; !classes[e.Class] {
			v.Class = Other
		}
		if calls[e.Call] {
			v.Call = e.Call
		}
		if windows[e.Window] {
			v.Window = e.Window
		}
		if e.Status >= 100 && e.Status <= 599 {
			v.Status = e.Status
		}
	}
	if e.IntervalS > 0 && e.IntervalS <= MaxInterval {
		v.IntervalS = e.IntervalS
	}
	if t, err := time.Parse(time.RFC3339, v.EndedAt); err == nil && t.After(now) {
		v.ClockAhead = true
	}
	return v
}

// checkTime gives a time back in the form it is written, or nothing.
func checkTime(s string) string {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}
