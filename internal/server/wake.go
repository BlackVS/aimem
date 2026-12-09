package server

// Waking an idle session (docs/DESIGN-agent-messaging.md, section 6a): the
// waiter's request and the operator's settings and record. The request
// answers only {"waits":true} or {"waits":false}; it delivers nothing and
// changes no status (the store's Wake decides and records).

import (
	"errors"
	"net"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"aimem/internal/msgstore"
)

// waitMax is the longest wait a request may ask for.
const waitMax = 600

// waitRecheck is how often an open wait looks again without a signal: a
// backstop for a signal it missed, not the mechanism.
var waitRecheck = 10 * time.Second

// waitBoard tells the open waits that something changed (a send, a
// release, a claim, a setting) and that the service stops.
type waitBoard struct {
	mu      sync.Mutex
	changed chan struct{}
	stopped chan struct{}
	stop1   sync.Once
	// parked counts the waits between two checks, so a test can act
	// once a wait is open rather than after a guessed delay.
	parked atomic.Int32
}

func (b *waitBoard) init() {
	if b.changed == nil {
		b.changed = make(chan struct{})
		b.stopped = make(chan struct{})
	}
}

// next is the channel the next change closes, and the stop channel.
func (b *waitBoard) next() (changed, stopped <-chan struct{}) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.init()
	return b.changed, b.stopped
}

// signal wakes every open wait to look again.
func (b *waitBoard) signal() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.init()
	close(b.changed)
	b.changed = make(chan struct{})
}

// stop ends every open wait, now and later.
func (b *waitBoard) stop() {
	b.mu.Lock()
	b.init()
	b.mu.Unlock()
	b.stop1.Do(func() { close(b.stopped) })
}

// turnBoard is the service's reading of each name's session's turn, from
// the marks its delivery points and its waiter's askings carry; the latest
// mark wins. It lives in memory only, so a restart reads every turn idle,
// and it is kept per name and session, so a new claim reads idle.
// A false mark can only keep a wake from being given ("running") or give
// the counted yes a session would get without marks ("idle"); no mark
// makes a wake that W3 counts uncounted.
type turnBoard struct {
	mu  sync.Mutex
	m   map[[2]string]bool // {name, session}: running
	gen map[string]int64   // name: the claim generation the board last saw
}

// set records mark for name's session; "" records nothing.
func (b *turnBoard) set(name, session, mark string) {
	if mark != msgstore.MarkRunning && mark != msgstore.MarkIdle {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	k := [2]string{name, session}
	if mark == msgstore.MarkIdle {
		delete(b.m, k) // idle reads as no mark, so the board holds only turns
		return
	}
	if b.m == nil {
		b.m = map[[2]string]bool{}
	}
	b.m[k] = true
}

// claimed records a claim of name at generation gen. A claim that changed
// the holder or the generation (a take-over, a claim after the name was
// released or disabled, the first claim the board sees) drops every mark
// of the name, the claiming session's included; the same holder claiming
// again at the same generation keeps its mark.
func (b *turnBoard) claimed(name string, gen int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if seen, ok := b.gen[name]; ok && seen == gen {
		return
	}
	for k := range b.m {
		if k[0] == name {
			delete(b.m, k)
		}
	}
	if b.gen == nil {
		b.gen = map[string]int64{}
	}
	b.gen[name] = gen
}

// running reports whether name's session is in a turn by the latest mark.
func (b *turnBoard) running(name, session string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.m[[2]string{name, session}]
}

// validMark refuses a mark that is neither running, idle nor absent.
func validMark(field, mark string) error {
	switch mark {
	case "", msgstore.MarkRunning, msgstore.MarkIdle:
		return nil
	}
	return &msgstore.Refusal{Kind: "invalid", Reason: field + " is running or idle"}
}

func (s *Server) wakeRoutes() []Route {
	return []Route{
		{"POST", "/v1/messages/wait", s.waitMessage, false},
		{"POST", "/v1/names/{name}/wake/on", s.wakeOn, false},
		{"POST", "/v1/names/{name}/wake/off", s.wakeOff, false},
		{"PUT", "/v1/names/{name}/wake/bound", s.wakeBound, false},
		{"GET", "/v1/wakes", s.listWakes, false},
	}
}

// waitMessage holds the request open until a message that may wake waits
// for the name, the claim is lost, its own time ends or the service stops.
// While waking is off it stays open to its time too, so a waiter that asks
// again after false does not spin against the service, and turning waking
// on takes effect in a wait already open. The claim is checked before any
// message is read, with the refusal every agent's call gives.
func (s *Server) waitMessage(w http.ResponseWriter, r *http.Request) {
	db, ok := s.messages(w)
	if !ok {
		return
	}
	var req struct {
		WaitSeconds int `json:"wait_seconds"`
		// Turn is the waiter's own reading of its session's turn when it
		// asked: running, idle, or absent where it could not read one.
		Turn string `json:"turn"`
	}
	name, session, err := decodeAgent(w, r, &req, nil)
	if err == nil {
		err = validMark("turn", req.Turn)
	}
	if err != nil {
		s.nameError(w, err)
		return
	}
	if req.WaitSeconds < 1 || req.WaitSeconds > waitMax {
		s.nameError(w, &msgstore.Refusal{Kind: "invalid", Reason: "wait_seconds is from 1 to " + strconv.Itoa(waitMax)})
		return
	}
	end := time.Now().Add(time.Duration(req.WaitSeconds) * time.Second)
	// The socket's server cuts a response after its write timeout; this
	// request extends its own deadline past its wait.
	http.NewResponseController(w).SetWriteDeadline(end.Add(LocalDeadline))
	answer := func(waits bool) { s.ok(w, map[string]bool{"waits": waits}) }
	// A mark is kept per session, so one from a session that does not
	// hold the name reads for no other session; Wake refuses it, and the
	// mark is dropped then.
	s.turns.set(name, session, req.Turn)
	for first := true; ; first = false {
		changed, stopped := s.waits.next()
		a, err := db.Wake(name, session, func() bool { return s.turns.running(name, session) })
		var ref *msgstore.Refusal
		if errors.As(err, &ref) {
			s.turns.set(name, session, msgstore.MarkIdle) // the session does not hold the name: no turn of it stays
		}
		switch {
		case err != nil && first:
			s.nameError(w, err)
			return
		case err != nil:
			// The claim was taken over or the store failed while the
			// request was open: nothing waits for this session.
			if ref == nil {
				s.log.Error("wake check", "name", name, "err", err)
			}
			answer(false)
			return
		case a == msgstore.WakeYes:
			s.log.Info("wake", "name", name)
			answer(true)
			return
		}
		left := time.Until(end)
		if left <= 0 {
			answer(false)
			return
		}
		t := time.NewTimer(min(left, waitRecheck))
		s.waits.parked.Add(1)
		stop, gone := false, false
		select {
		case <-changed:
		case <-t.C:
		case <-stopped:
			stop = true
		case <-r.Context().Done():
			gone = true
		}
		s.waits.parked.Add(-1)
		t.Stop()
		if stop {
			answer(false)
		}
		if stop || gone {
			return
		}
	}
}

// wakeOn is an operator's command, guarded by rule W4.
func (s *Server) wakeOn(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !s.operatorOnly(w, r, "turning waking on for a name", "they turn it on in their own terminal with `aimem names wake on "+displayName(name)+"`") {
		return
	}
	s.putWake(w, func(db *msgstore.Store) (msgstore.WakeSetting, error) { return db.SetWake(name, true, localOwner()) })
}

// wakeOff only narrows, so it is open to any caller of the socket; the
// setting keeps who turned it off.
func (s *Server) wakeOff(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	by := callerLabel(r)
	s.putWake(w, func(db *msgstore.Store) (msgstore.WakeSetting, error) { return db.SetWake(name, false, by) })
}

// wakeBound is an operator's command, guarded by rule W4.
func (s *Server) wakeBound(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !s.operatorOnly(w, r, "changing a name's bound of wakes", "they change it in their own terminal with `aimem names wake bound "+displayName(name)+" N`") {
		return
	}
	var req struct {
		PerHour int `json:"per_hour"`
	}
	if err := decodeName(w, r, &req); err != nil {
		s.nameError(w, err)
		return
	}
	s.putWake(w, func(db *msgstore.Store) (msgstore.WakeSetting, error) {
		return db.SetWakeBound(name, req.PerHour, localOwner())
	})
}

func (s *Server) putWake(w http.ResponseWriter, set func(*msgstore.Store) (msgstore.WakeSetting, error)) {
	db, ok := s.messages(w)
	if !ok {
		return
	}
	ws, err := set(db)
	if err != nil {
		s.nameError(w, err)
		return
	}
	s.log.Info("wake setting", "name", ws.Name, "on", ws.On, "per_hour", ws.PerHour, "by", ws.UpdatedBy)
	s.waits.signal()
	s.ok(w, ws)
}

// listWakes is the settings and the records, newest first, without any
// message text; open to a session.
func (s *Server) listWakes(w http.ResponseWriter, r *http.Request) {
	db, ok := s.messages(w)
	if !ok {
		return
	}
	name := r.URL.Query().Get("name")
	settings, err := db.WakeSettings(name)
	if err != nil {
		s.nameError(w, err)
		return
	}
	records, err := db.Wakes(name)
	if err != nil {
		s.nameError(w, err)
		return
	}
	if settings == nil {
		settings = []msgstore.WakeSetting{}
	}
	if records == nil {
		records = []msgstore.WakeRecord{}
	}
	s.ok(w, map[string]any{"settings": settings, "wakes": records})
}

// displayName is the name as a command line takes it: a valid name as it
// is, anything else not repeated.
func displayName(name string) string {
	if msgstore.ValidName(name) != nil {
		return "NAME"
	}
	return name
}

// callerLabel is who a caller of the socket is, for a setting's
// updated_by: the OS user, and for an agent's session also the sign that
// tells it, read as rule W4's guard reads it.
func callerLabel(r *http.Request) string {
	c, _ := r.Context().Value(connKey{}).(net.Conn)
	sign, err := agentSign(callerProcs, c)
	switch {
	case err != nil:
		return localOwner() + ", a caller the service could not read"
	case sign != "":
		return localOwner() + ", an agent's session (" + sign + ")"
	}
	return localOwner()
}
