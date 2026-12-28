package main

// The operator's view of the waiters on this machine (docs/MESSAGES.md,
// "Seeing the waiters"): `aimem names list` shows, per name, whether a
// waiter of this machine waits for it, and `aimem names status` the
// detail. It reads the waiters' state files (internal/waitstate) under
// their lock and asks nothing of the service. "Armed" means a waiter's
// process lives, never that a person watches the session.

import (
	"fmt"
	"io"
	"path/filepath"
	"time"

	"aimem/internal/msgstore"
	"aimem/internal/procid"
	"aimem/internal/waitstate"
)

// waiterLook is what the view found for one name.
type waiterLook struct {
	word  string // armed, ended, unknown or none (no waiter could be armed); "" when no file names it
	state waitstate.State
}

// checkProcess is procid.Check, replaced by tests.
var checkProcess = procid.Check

// waiterLooks reads the state files once and decides for each name.
//
// Which file speaks for a name: the holder's session's file when there is
// one, else the most recently armed of the files that name it (a file of
// an ended session stays until its SessionEnd or the prune).
//
// A file is "armed" only while a process with its recorded id and start
// time runs, so an id the system reused for another process reads as
// "ended". A file without a process (an older waiter wrote it), a process
// that cannot be looked at, a file that cannot be read, or files that
// could not be read at all leave the names they may concern "unknown".
//
// "none" is the holder's file alone: its last turn's end could arm no
// waiter, for the reason the file keeps, and no earlier one still runs.
func waiterLooks(root string, names []msgstore.Name) map[string]waiterLook {
	out := make(map[string]waiterLook, len(names))
	ents, err := waitstate.All(root)
	if err != nil {
		for _, n := range names {
			out[n.Name] = waiterLook{word: "unknown"}
		}
		return out
	}
	unreadable := false
	byName := map[string][]waitstate.State{}
	for _, e := range ents {
		if e.Err != nil {
			unreadable = true
			continue
		}
		if e.State.Name != "" && (e.State.Token != "" || e.State.NoWaiter == "") {
			byName[e.State.Name] = append(byName[e.State.Name], e.State)
		}
	}
	for _, n := range names {
		if l, ok := holderLook(root, ents, n.Holder, n.Name); ok {
			out[n.Name] = l
			continue
		}
		files := byName[n.Name]
		if len(files) == 0 {
			if unreadable {
				out[n.Name] = waiterLook{word: "unknown"}
			}
			continue
		}
		f := speaker(files, n.Holder)
		out[n.Name] = waiterLook{word: liveness(f), state: f}
	}
	return out
}

// holderWaiter is the waiter of the session that holds the name, from that
// session's own file alone: what `aimem names status` shows. Unlike the
// list, it never lets another session's file, a former holder's for
// example, speak for the name.
func holderWaiter(root, holder, name string) waiterLook {
	ents, err := waitstate.All(root)
	if err != nil {
		return waiterLook{word: "unknown"}
	}
	l, _ := holderLook(root, ents, holder, name)
	return l
}

// waiterName is the local name that a file's waiter waits for, "" for one
// that waits for its checkout's hub name alone. A waiter that recorded its
// process also records its name; a file with neither may be an older
// release's, which kept no name, so its name is not known.
func waiterName(s waitstate.State) (name string, known bool) {
	return s.Name, s.Name != "" || s.PID != 0
}

// holderLook reads the holder's own file, found by its session's file
// name, which a state file keeps whatever it holds: an unreadable file,
// or one with an armed waiter but no process (written before the waiter
// recorded its process), is unknown. A holder's file without an armed
// waiter, one whose waiter polls another name (a session that holds two
// names waits for one) or its checkout's hub name alone, or none, leaves
// the name to the files that name it.
func holderLook(root string, ents []waitstate.Entry, holder, name string) (waiterLook, bool) {
	if holder == "" {
		return waiterLook{}, false
	}
	base := filepath.Base(waitstate.Path(root, holder))
	for _, e := range ents {
		if e.File != base {
			continue
		}
		s := e.State
		if s.Session == "" {
			s.Session = holder
		}
		polls, known := waiterName(s)
		switch {
		case e.Err != nil:
			return waiterLook{word: "unknown"}, true
		case known && polls != name, s.Token == "" && s.NoWaiter == "":
			return waiterLook{}, false
		}
		l := waiterLook{word: "none", state: s}
		if s.Token != "" {
			if w := liveness(s); s.NoWaiter == "" || w != "ended" {
				l.word = w
			}
		}
		return l, true
	}
	return waiterLook{}, false
}

// speaker is the file that speaks for a name: the holder's, else the
// most recently armed.
func speaker(files []waitstate.State, holder string) waitstate.State {
	pick := files[0]
	for _, f := range files {
		if holder != "" && f.Session == holder {
			return f
		}
		if f.ArmedAt.After(pick.ArmedAt) {
			pick = f
		}
	}
	return pick
}

func liveness(s waitstate.State) string {
	if s.PID <= 0 || s.PIDStart == "" {
		return "unknown"
	}
	switch checkProcess(procid.Process{PID: s.PID, Start: s.PIDStart}) {
	case procid.Alive:
		return "armed"
	case procid.Gone:
		return "ended"
	}
	return "unknown"
}

// column is the WAITER column of `aimem names list`.
func (l waiterLook) column() string {
	switch l.word {
	case "":
		return "-"
	case "armed":
		return "armed since " + l.state.ArmedAt.Local().Format(time.DateTime)
	case "none":
		if why := noWaiterReason(l.state.NoWaiter); why != "" {
			return "none: " + why
		}
	}
	return l.word
}

// printWaiter writes `aimem names status`'s line about the waiter.
func printWaiter(w io.Writer, l waiterLook) {
	s := l.state
	switch l.word {
	case "":
		fmt.Fprintln(w, "waiter: none on this machine")
		return
	case "unknown":
		if s.Session == "" {
			fmt.Fprintln(w, "waiter: unknown (a waiter's state file could not be read)")
			return
		}
	case "none":
		fmt.Fprintf(w, "waiter: %s, session %s, client %s, since %s\n", l.column(), s.Session, s.Client, s.NoWaiterAt.Local().Format(time.DateTime))
		return
	}
	line := fmt.Sprintf("waiter: %s, session %s, client %s, process %d, armed at %s",
		l.word, s.Session, s.Client, s.PID, s.ArmedAt.Local().Format(time.DateTime))
	if s.Turn != "" {
		line += fmt.Sprintf("; turn %s since %s", s.Turn, s.TurnAt.Local().Format(time.DateTime))
	}
	if !s.OwedAt.IsZero() {
		line += "; a wake is owed since " + s.OwedAt.Local().Format(time.DateTime)
	}
	if !s.HubOwedAt.IsZero() {
		line += "; a wake for its hub name is owed since " + s.HubOwedAt.Local().Format(time.DateTime)
	}
	if s.CodexStatus != "" {
		line += fmt.Sprintf("; Codex said %s at its last wake check, %s", s.CodexStatus, s.CodexStatusAt.Local().Format(time.DateTime))
	}
	fmt.Fprintln(w, line)
}
