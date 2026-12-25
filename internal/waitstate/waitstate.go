// Package waitstate keeps, for each Claude Code session that holds a name,
// what the message waiter needs to know (docs/MESSAGES.md, "The waiter in
// Claude Code"): whether a turn runs, and which waiter is the session's
// current one.
//
// Who writes which field:
//   - turn and turn_at: `aimem deliver` at every point it runs (idle at a
//     session's start and at a turn's end, running at a prompt and before
//     it refuses a turn's end), and the waiter when it wakes the session
//     (running);
//   - token and armed_at: the waiter, when it is armed; with them, for
//     the operator's list, the session id, the name it waits for, its
//     client, and its own process id and start time;
//   - codex_status and codex_status_at: Codex's waiter, the status of the
//     session's thread as Codex last answered it, and when;
//   - no_waiter and no_waiter_at: Codex's waiter on Windows, why the turn's
//     end armed none, with the session id, the name and the client; an
//     arming clears both;
//   - asked_at: `aimem deliver`, after the service answered its asking,
//     with the time that asking began; it also clears owed_at when the
//     wake owed is older than that asking;
//   - owed_at: the waiter, when it got true while a turn ran and no
//     delivery has asked since (the wake is owed), and cleared when a
//     waiter wakes the session;
//   - hub_asked_at and hub_owed_at: the same for the checkout's hub name.
//
// The files live under the state root in a directory only the current
// user can read, one file per session, each only the user's. Every write is
// a whole file put in place by a rename, and every read and write is made
// under one lock for the directory.
package waitstate

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"aimem/internal/filelock"
	"aimem/internal/privatefile"
	"aimem/internal/uuidv7"
)

// The values of a session's turn.
const (
	Idle    = "idle"
	Running = "running"
)

// State is one session's file.
type State struct {
	Turn    string    `json:"turn,omitempty"`
	TurnAt  time.Time `json:"turn_at,omitzero"`
	Token   string    `json:"token,omitempty"`
	ArmedAt time.Time `json:"armed_at,omitzero"`
	AskedAt time.Time `json:"asked_at,omitzero"`
	OwedAt  time.Time `json:"owed_at,omitzero"`
	// The same two times of the session's hub name: a delivery of one
	// channel gives nothing of the other's messages.
	HubAskedAt time.Time `json:"hub_asked_at,omitzero"`
	HubOwedAt  time.Time `json:"hub_owed_at,omitzero"`
	// The operator's view (`aimem names list`): which session, name and
	// client the armed waiter serves, and which process it is. A process
	// is the waiter only while one with this id and this start time runs.
	Session  string `json:"session,omitempty"`
	Name     string `json:"name,omitempty"`
	Client   string `json:"client,omitempty"`
	PID      int64  `json:"pid,omitempty"`
	PIDStart string `json:"pid_start,omitempty"`
	// Start says that the session's start armed this waiter, and NotAtStart
	// why its last start armed none; the next arming clears NotAtStart.
	Start      bool   `json:"start,omitempty"`
	NotAtStart string `json:"not_at_start,omitempty"`
	// Codex's waiter: the thread's status as Codex last gave it.
	CodexStatus   string    `json:"codex_status,omitempty"`
	CodexStatusAt time.Time `json:"codex_status_at,omitzero"`
	// Why the session's last turn's end armed no waiter, and when; an
	// arming clears both.
	NoWaiter   string    `json:"no_waiter,omitempty"`
	NoWaiterAt time.Time `json:"no_waiter_at,omitzero"`
}

// Entry is one file as All found it: its state, or why it could not be
// read. A file that cannot be read is reported, never left out.
type Entry struct {
	File  string
	State State
	Err   error
}

// All reads every session's file under the directory's lock, as Read
// reads one. It reports each file's state or its error; a missing
// directory is no files.
func All(root string) ([]Entry, error) {
	if !exists(Dir(root)) {
		return nil, nil
	}
	var out []Entry
	err := locked(root, ReadWait, func() error {
		ents, err := os.ReadDir(Dir(root))
		if err != nil {
			return err
		}
		for _, e := range ents {
			if !e.Type().IsRegular() || !strings.HasSuffix(e.Name(), ".json") {
				continue
			}
			s, ok, err := read(filepath.Join(Dir(root), e.Name()))
			if !ok && err == nil {
				continue // removed since the directory was listed
			}
			out = append(out, Entry{File: e.Name(), State: s, Err: err})
		}
		return nil
	})
	return out, err
}

// maxFile bounds a read: a state file is about 200 bytes.
const maxFile = 4 << 10

// Dir is the directory of the state files under the state root.
func Dir(root string) string { return filepath.Join(root, "waiters") }

// Path is the session's file. A session id may hold characters a file
// name cannot (':' on Windows) or be "." or "..", so the name is a digest.
func Path(root, session string) string {
	sum := sha256.Sum256([]byte(session))
	return filepath.Join(Dir(root), hex.EncodeToString(sum[:16])+".json")
}

// Read reads the session's state under the directory's lock, which it
// holds for one open and read of at most maxFile bytes. On Windows an open
// fails, or finds no file, while the file is being replaced, and a
// replacement fails while the file is open; under the lock neither meets
// the other. ok is false when the session has no file. Without the
// directory nothing is created.
func Read(root, session string) (s State, ok bool, err error) {
	if !exists(Dir(root)) {
		return State{}, false, nil
	}
	err = locked(root, ReadWait, func() error {
		var rerr error
		s, ok, rerr = read(Path(root, session))
		return rerr
	})
	return s, ok, err
}

// ReadWait is how long a read waits for the lock. A variable only so that
// tests can let a read wait for a holder the test paused; nothing else
// sets it.
var ReadWait = 2 * time.Second

func read(path string) (State, bool, error) {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return State{}, false, nil
	}
	if err != nil {
		return State{}, false, err
	}
	defer f.Close()
	var s State
	if err := json.NewDecoder(&limited{f, maxFile}).Decode(&s); err != nil {
		return State{}, false, fmt.Errorf("%w: %v", ErrDamaged, err)
	}
	return s, true, nil
}

// ErrDamaged is a state file that does not hold a state.
var ErrDamaged = errors.New("the waiter's state file is damaged")

// Update runs fn on the session's state under the lock and writes the
// state back when fn returns true. ok tells fn whether a file was there;
// a damaged file counts as none, so the next write replaces it. The lock
// is waited for at most wait.
func Update(root, session string, wait time.Duration, fn func(s *State, ok bool) bool) error {
	return locked(root, wait, func() error {
		p := Path(root, session)
		s, ok, err := read(p)
		if errors.Is(err, ErrDamaged) {
			s, ok, err = State{}, false, nil
		}
		if err != nil {
			return err
		}
		if !fn(&s, ok) {
			return nil
		}
		return write(p, s)
	})
}

// Remove removes the session's file. Without the directory there is
// nothing to remove, and it is not created.
func Remove(root, session string, wait time.Duration) error {
	if !exists(Dir(root)) {
		return nil
	}
	return locked(root, wait, func() error {
		err := os.Remove(Path(root, session))
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	})
}

// Prune removes the files of sessions that have not changed since before
// cutoff: a session whose client was killed leaves its file, which no
// SessionEnd removes. A live session's file changes at each of its turns.
// It also removes a temporary file that old, left by a write that was
// killed before its rename; a live write's is seconds old.
func Prune(root string, cutoff time.Time, wait time.Duration) error {
	if !exists(Dir(root)) {
		return nil
	}
	return locked(root, wait, func() error {
		ents, err := os.ReadDir(Dir(root))
		if err != nil {
			return err
		}
		for _, e := range ents {
			if !e.Type().IsRegular() || !strings.HasSuffix(e.Name(), ".json") && !strings.HasSuffix(e.Name(), ".tmp") {
				continue
			}
			if fi, err := e.Info(); err == nil && fi.ModTime().Before(cutoff) {
				os.Remove(filepath.Join(Dir(root), e.Name()))
			}
		}
		return nil
	})
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return !errors.Is(err, fs.ErrNotExist)
}

func write(path string, s State) error {
	data, err := json.Marshal(s)
	if err != nil {
		return err
	}
	tmp := path + "." + uuidv7.New() + ".tmp"
	f, err := privatefile.Create(tmp)
	if err != nil {
		return err
	}
	_, werr := f.Write(data)
	cerr := f.Close()
	if werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Rename(tmp, path)
	}
	if werr != nil {
		os.Remove(tmp)
	}
	return werr
}

// errBusy is a lock not had within the wait.
var errBusy = errors.New("the waiters' state is locked by another aimem process")

// locked runs fn holding the directory's lock, creating the directory,
// only the user's, when it is missing. The OS releases the lock when the
// process dies, so it is never stale.
func locked(root string, wait time.Duration, fn func() error) error {
	if err := privatefile.MkdirPrivate(Dir(root)); err != nil {
		return err
	}
	lf, err := os.OpenFile(filepath.Join(Dir(root), ".lock"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	defer lf.Close()
	deadline := time.Now().Add(wait)
	for {
		ok, err := filelock.TryLock(lf)
		if err != nil {
			return err
		}
		if ok {
			break
		}
		if !time.Now().Before(deadline) {
			return errBusy
		}
		time.Sleep(5 * time.Millisecond)
	}
	defer filelock.Unlock(lf)
	return fn()
}

// limited reads at most n bytes and fails past them, so a damaged file
// is refused instead of read in part.
type limited struct {
	f *os.File
	n int64
}

func (l *limited) Read(p []byte) (int, error) {
	if l.n <= 0 {
		return 0, errors.New("the file is larger than a state file can be")
	}
	if int64(len(p)) > l.n {
		p = p[:l.n]
	}
	n, err := l.f.Read(p)
	l.n -= int64(n)
	return n, err
}
