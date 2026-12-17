package hubchan

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"aimem/internal/msgstore"
	"aimem/internal/privatefile"
	"aimem/internal/procid"
)

// The claim's states, as the claim file keeps them (docs/MESSAGES.md,
// "A session on a hub name").
const (
	// stateHeld: the hub answered the claim; the handle is in the file.
	stateHeld = "held"
	// stateWanted: the claim got no answer, or its answer was lost; the
	// next point of this session claims again.
	stateWanted = "wanted"
	// stateLost: the hub refused the claim or ended it; only a start
	// claims again, so two sessions do not take the name from each other
	// in turns.
	stateLost = "lost"
	// stateEnding: the session's end has sent, or is about to send, its
	// release. A start of another session reads it as gone, also when the
	// client's process lives on and starts the next session itself.
	stateEnding = "ending"
)

// claimProcess is the client process a claim file records: the one the
// start hook named, as the service read it.
type claimProcess struct {
	PID   int64  `json:"pid,omitempty"`
	Start string `json:"start,omitempty"`
	Exe   string `json:"exe,omitempty"`
}

func (p claimProcess) proc() procid.Process {
	return procid.Process{PID: p.PID, Start: p.Start, Exe: p.Exe}
}

// fetchState is the delivery's last fetch under its key: written as
// pending before the first request is sent, and done once its answer was
// handed on or the fetch was settled otherwise (fetch.go). Session and
// Handle are the claim it was made under, which a repeat needs: a start
// that takes over another session's file carries that session's pending
// fetch with them.
type fetchState struct {
	Key     string `json:"key,omitempty"`
	Point   string `json:"point,omitempty"`
	Turn    string `json:"turn,omitempty"`
	State   string `json:"state,omitempty"`
	Session string `json:"session,omitempty"`
	Handle  string `json:"handle,omitempty"`
}

// The states of a fetch.
const (
	fetchPending = "pending"
	fetchDone    = "done"
)

func (f fetchState) pending() bool { return f.State == fetchPending }

// claimFile is one hub name's claim on this machine. Only the local
// service reads and writes it, under the name's lock.
type claimFile struct {
	Version int          `json:"version"`
	Session string       `json:"session"`
	Process claimProcess `json:"process"`
	Handle  string       `json:"handle,omitempty"`
	State   string       `json:"state"`
	// TakeOverFrom are the earlier sessions of this checkout whose claim
	// may still be the hub's holder: a session whose end began or whose
	// process is gone, and the ones it could take over from in turn, oldest
	// first, at most maxTakeOver. Every claim reads the hub's holder first
	// and takes over only when it is one of them; the list is cleared when
	// the hub grants the claim or names a holder that is none of them.
	TakeOverFrom []string `json:"take_over_from,omitempty"`
	// Lost is why the claim is lost: the refusal's code, for the reason a
	// refused tool call gives.
	Lost string `json:"lost,omitempty"`
	// Said is the lines of this session already given at its points, each
	// once.
	Said []string `json:"said,omitempty"`
	// NoChannelAt is when the hub answered as a release without the hub
	// channel; the points of this session then call it no more.
	NoChannelAt string     `json:"no_channel_at,omitempty"`
	Fetch       fetchState `json:"fetch"`
}

func (f *claimFile) said(key string) bool {
	return slices.Contains(f.Said, key)
}

// claimPath is the claim file of the hub name name on the configured hub
// hub at base: msgstore.HubDir's NAME.claim, beside its default key file.
func claimPath(root, hub, base, name string) (string, error) {
	dir, err := msgstore.HubDir(root, hub, base)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, name+".claim"), nil
}

// errUnreadable is a claim file that is there and cannot be used: it is
// read as none, and the start says so once.
var errUnreadable = errors.New("the claim file cannot be read")

// readClaim reads the claim file at path: nil and no error when there is
// none; errUnreadable for one that is not the service's own private file
// of this format.
func readClaim(path string) (*claimFile, error) {
	fh, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, errUnreadable
	}
	defer fh.Close()
	if privatefile.Check(path) != nil {
		return nil, errUnreadable
	}
	raw, err := io.ReadAll(io.LimitReader(fh, 64<<10))
	if err != nil {
		return nil, errUnreadable
	}
	var f claimFile
	if json.Unmarshal(raw, &f) != nil || f.Version != 1 || msgstore.ValidSession(f.Session) != nil {
		return nil, errUnreadable
	}
	switch f.State {
	case stateHeld, stateWanted, stateLost, stateEnding:
	default:
		return nil, errUnreadable
	}
	return &f, nil
}

// writeClaim writes the claim file at path atomically: a private temp
// file beside it, then a rename over it.
func writeClaim(path string, f *claimFile) error {
	f.Version = 1
	raw, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := fmt.Sprintf("%s.%d.tmp", path, os.Getpid())
	os.Remove(tmp)
	fh, err := privatefile.Create(tmp)
	if err != nil {
		return err
	}
	_, werr := fh.Write(append(raw, '\n'))
	if cerr := fh.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		os.Remove(tmp)
		return werr
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// removeTemps removes the temp files a write that stopped left beside the
// claim file at path.
func removeTemps(path string) {
	matches, _ := filepath.Glob(path + ".*.tmp")
	for _, m := range matches {
		if strings.HasSuffix(m, ".tmp") {
			os.Remove(m)
		}
	}
}
