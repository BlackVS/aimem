// Package procid tells whether a process that held a name is still the
// same process: by its id together with its start time, so that an id the
// system gave to a later process is not taken for the holder. Every answer
// it cannot be sure of is Unknown, and a caller decides for the safe side
// there.
package procid

import (
	"os"
	"strings"
)

// Process is a process as a claim records it. Start is opaque: it is
// compared for equality only, and only with a value this machine's same
// code read.
type Process struct {
	PID   int64
	Start string
	Exe   string
}

// State is what a look at a recorded process found.
type State int

const (
	// Unknown: the look failed or the platform cannot answer.
	Unknown State = iota
	// Alive: a process with this id and this start time runs.
	Alive
	// Gone: no process has this id, it has exited, or the id belongs to a
	// process with another start time.
	Gone
)

func (s State) String() string {
	switch s {
	case Alive:
		return "alive"
	case Gone:
		return "gone"
	}
	return "unknown"
}

// info is one process as the platform reports it.
type info struct {
	Process
	ppid int64
}

// Check looks at a recorded process.
func Check(p Process) State {
	if p.PID <= 0 || p.Start == "" {
		return Unknown
	}
	cur, st := lookup(p.PID)
	if st != Alive {
		return st
	}
	if cur.Start != p.Start {
		return Gone
	}
	return Alive
}

// Lookup reads the process with this id now.
func Lookup(pid int64) (Process, State) {
	if pid <= 0 {
		return Process{}, Unknown
	}
	i, st := lookup(pid)
	return i.Process, st
}

// clients are the programs a client's process runs as: Claude Code's own
// binary, or Node for an install that runs it as a script. Only such a
// process is recorded as a holder.
var clients = map[string]bool{"claude": true, "node": true}

// shells are the programs between a client and its hook's command.
var shells = map[string]bool{"sh": true, "bash": true, "dash": true, "zsh": true, "ksh": true, "fish": true, "cmd": true}

// hostShells are the programs Host walks past: the shells, and Windows
// PowerShell and PowerShell 7, since Codex on Windows runs every hook as
// powershell.exe, a child of codex.exe (codex-cli 0.171.0 and the desktop
// app's 0.178.0-alpha.5). Client keeps to shells: a hook run through
// PowerShell under Claude Code records no holder, as before.
var hostShells = func() map[string]bool {
	m := map[string]bool{"powershell": true, "pwsh": true}
	for s := range shells {
		m[s] = true
	}
	return m
}()

func base(exe string) string {
	e := strings.ToLower(exe)
	if i := strings.LastIndexAny(e, `/\`); i >= 0 {
		e = e[i+1:]
	}
	return strings.TrimSuffix(e, ".exe")
}

// IsClient reports a program a client runs as.
func IsClient(exe string) bool { return clients[base(exe)] }

// SameClaude reports that asked is the very process rec records, that it
// runs Claude Code's own program, and that look finds it alive. A number
// alone never decides, and every other answer of look, a failed one
// included, is no. A client that runs as `node` is left out: whether one
// such process hosts several sessions was not measured.
func SameClaude(rec, asked Process, look func(Process) State) bool {
	return asked.PID > 0 && asked.Start != "" && rec.PID == asked.PID && rec.Start == asked.Start &&
		base(rec.Exe) == "claude" && look(rec) == Alive
}

// Client is the process of the client that ran this hook: the nearest
// ancestor that is not a shell. ok is false when the walk fails or that
// ancestor is not a client's program: a wrapper or a host that is not the
// client is never recorded, so it can never read as a gone holder.
func Client() (Process, bool) { return clientFrom(int64(os.Getppid()), lookup) }

// Host is the nearest ancestor of this process that is not one of
// hostShells, and its program's base name without ".exe", whatever that
// program is. Codex runs its hooks from its shared app server (comm
// `codex`, observed on app server 0.174.0), so a hook knows it runs under
// Codex by Host's name `codex`; Client never records that process.
func Host() (Process, string, bool) {
	p, ok := hostFrom(int64(os.Getppid()), lookup)
	return p, base(p.Exe), ok
}

func hostFrom(pid int64, look func(int64) (info, State)) (Process, bool) {
	for range 8 {
		i, st := look(pid)
		if st != Alive {
			return Process{}, false
		}
		if !hostShells[base(i.Exe)] {
			return i.Process, true
		}
		pid = i.ppid
	}
	return Process{}, false
}

func clientFrom(pid int64, look func(int64) (info, State)) (Process, bool) {
	for range 8 {
		i, st := look(pid)
		if st != Alive {
			return Process{}, false
		}
		if !shells[base(i.Exe)] {
			if !IsClient(i.Exe) {
				return Process{}, false
			}
			return i.Process, true
		}
		pid = i.ppid
	}
	return Process{}, false
}
