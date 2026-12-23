package server

// The hub's wait (docs/MESSAGES.md, "Waking through the hub"): the service
// of an agent's machine holds one request here for a hub name whose session
// is idle, and is answered when a message that may wake waits for the name.
// The hub delivers nothing by it, changes no status and records nothing;
// whether the session is woken is the machine's decision.

import (
	"net/http"
	"strconv"
	"sync"
	"time"

	"aimem/internal/msgstore"
)

// hubWaits holds the open wait of each hub name. One name has one: a second
// ends the first, so a client that lost its connection leaves none behind
// beside its next one.
type hubWaits struct {
	mu sync.Mutex
	m  map[string]chan struct{}
}

// open makes a wait the name's only one: over is closed when a later one
// takes its place, and done ends it.
func (h *hubWaits) open(name string) (over <-chan struct{}, done func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if c := h.m[name]; c != nil {
		close(c)
	}
	if h.m == nil {
		h.m = map[string]chan struct{}{}
	}
	mine := make(chan struct{})
	h.m[name] = mine
	return mine, func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.m[name] == mine {
			delete(h.m, name)
		}
	}
}

// hubWaitMessages answers when the messages that may wake the name are
// others than the ones the caller knows (known, the mark of the answer it
// had last), and at the wait's end with no message. The claim is proved
// before the wait takes the place of another, which it does also when it is
// answered at once, and again at each look, so a
// claim that moved ends the wait with the refusal every call gets.
func (s *Server) hubWaitMessages(w http.ResponseWriter, r *http.Request, by msgstore.HubActor) {
	if !s.hubAgentOnly(w, by) {
		return
	}
	var req struct {
		WaitSeconds int    `json:"wait_seconds"`
		Known       string `json:"known"`
	}
	name, f, err := hubAgent(w, r, &req, nil, "session", "handle")
	switch {
	case err != nil:
	case req.WaitSeconds < 1 || req.WaitSeconds > msgstore.HubWaitMax:
		err = &msgstore.Refusal{Kind: "invalid", Reason: "wait_seconds is from 1 to " + strconv.Itoa(msgstore.HubWaitMax)}
	case req.Known != "" && !msgstore.ValidHubMark(req.Known):
		err = &msgstore.Refusal{Kind: "invalid", Reason: "known is the mark of an earlier answer"}
	}
	if err != nil {
		s.nameError(w, err)
		return
	}
	db, ok := s.hubNameStore(w, false)
	if !ok {
		return
	}
	if db == nil {
		s.unknownHubName(w, name)
		return
	}
	end := time.Now().Add(time.Duration(req.WaitSeconds) * time.Second)
	var over <-chan struct{}
	for {
		changed, stopped := s.waits.next()
		got, err := db.HubWaiting(name, f["session"], f["handle"], by)
		if err != nil {
			s.nameError(w, err)
			return
		}
		if over == nil {
			var done func()
			over, done = s.hubWaits.open(name)
			defer done()
		}
		if got.Mark != "" && got.Mark != req.Known {
			s.ok(w, got)
			return
		}
		left := time.Until(end)
		if left > 0 {
			t := time.NewTimer(min(left, waitRecheck))
			s.waits.parked.Add(1)
			again := false
			select {
			case <-changed:
				again = true
			case <-t.C:
				again = true
			case <-over:
			case <-stopped:
			case <-r.Context().Done():
			}
			s.waits.parked.Add(-1)
			t.Stop()
			if again {
				continue
			}
		}
		s.ok(w, msgstore.HubWait{Messages: []string{}})
		return
	}
}
