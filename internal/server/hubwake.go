package server

// Waking an idle session for a message through the hub (docs/MESSAGES.md,
// "Waking through the hub"), on the machine where the session runs. The
// session's waiter asks its local service for the names of its checkout;
// for the hub name the service holds one request at the hub, only while
// the session is idle and waking is on for that name here, and decides on
// the hub's answer by this machine's own setting, bound and record.

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"sync"
	"time"

	"aimem/internal/msgstore"
)

const (
	// hubAskGap is the least time between the starts of two requests for
	// one name, whatever the hub answers.
	hubAskGap = time.Second
	// hubAskFirst and hubAskMost bound the wait after a request that the
	// hub did not answer or refused: it doubles from the one to the other.
	hubAskFirst = 2 * time.Second
	hubAskMost  = time.Minute
	// hubAskLinger is how long after its last waiter's request a name still
	// reads as asked for: a waiter asks again at once.
	hubAskLinger = 3 * time.Second
)

// The states of a hub name's asking that are not an end of a request
// (msgstore.HubWaitAnswer).
const (
	hubAskWaiting = "waiting"
	hubAskInTurn  = "in_turn"
	hubAskOff     = "off"
	hubAskNone    = "none" // no session's waiter asks here
)

// hubPointEnd is the hub channel's point at a session's end.
const hubPointEnd = "end"

// hubAsk is what the service knows of one session's asking for a hub name,
// in memory. It is kept per session: another session of the checkout, which
// does not hold the name, neither takes the holder's request nor delays it.
type hubAsk struct {
	open  int       // the session's requests open here
	ended time.Time // when the last of them ended
	state string
	code  string
	since time.Time
	fails int
	// paused is why no request may start, hubAskOff or hubAskInTurn. It
	// covers state while it lasts and leaves it as it was.
	paused      string
	pausedSince time.Time
	started     time.Time // when the last request started
	next        time.Time // no request starts before it
	at          int       // the name's points at the last look
}

// hubPointCount is the delivery points of one hub name: how many run now, and
// how many ever began. An answer from before a point is not acted on,
// because the point may have given its messages; and a refusal from before
// it says nothing, because the claim may be another.
type hubPointCount struct{ running, begun int }

// hubAskBoard holds both, by the hub name's key and, for the asks, the
// session.
type hubAskBoard struct {
	mu     sync.Mutex
	asks   map[[2]string]*hubAsk
	points map[string]hubPointCount
}

// hubKey names a hub name on this machine: by its hub's address and its
// name. As a key of the turn board it meets no local name, which holds no
// line break.
func hubKey(base, name string) string { return base + "\n" + name }

func (b *hubAskBoard) with(key, session string, f func(a *hubAsk, p hubPointCount)) {
	b.mu.Lock()
	defer b.mu.Unlock()
	k := [2]string{key, session}
	a := b.asks[k]
	if a == nil {
		if b.asks == nil {
			b.asks = map[[2]string]*hubAsk{}
		}
		for old, o := range b.asks {
			if o.open == 0 && time.Since(o.ended) > 2*hubAskMost {
				delete(b.asks, old)
			}
		}
		a = &hubAsk{}
		b.asks[k] = a
	}
	f(a, b.points[key])
}

// begin counts a request of a waiter. After a break longer than the linger
// nobody asked for a while, so what the asking shows holds since now.
func (a *hubAsk) begin(now time.Time) {
	if a.open == 0 && now.Sub(a.ended) > hubAskLinger {
		a.since, a.pausedSince = now, now
	}
	a.open++
}

func (a *hubAsk) set(state, code string, now time.Time) {
	if a.state != state || a.code != code {
		a.state, a.code, a.since = state, code, now
	}
}

func (a *hubAsk) pause(why string, now time.Time) {
	if a.paused != why {
		a.paused, a.pausedSince = why, now
	}
}

// failed plans the next request after one that gave nothing.
func (a *hubAsk) failed(state, code string, now time.Time) {
	a.set(state, code, now)
	d := hubAskMost
	if a.fails < 5 {
		d = hubAskFirst << a.fails
	}
	a.fails++
	a.next = now.Add(d)
}

// point counts a delivery point of the name that begins (1) or ends (-1).
func (b *hubAskBoard) point(key string, d int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.points == nil {
		b.points = map[string]hubPointCount{}
	}
	p := b.points[key]
	p.running += d
	if d > 0 {
		p.begun++
	}
	b.points[key] = p
}

// hubAskView is a name's asking as `aimem names wakes` shows it.
type hubAskView struct {
	State string `json:"state"`
	Code  string `json:"code,omitempty"`
	Since string `json:"since,omitempty"`
}

// view is the asking of the session that holds the name, when its waiter
// asks; else of any that asks.
func (b *hubAskBoard) view(key string) hubAskView {
	b.mu.Lock()
	defer b.mu.Unlock()
	var got *hubAsk
	for k, a := range b.asks {
		if k[0] != key || a.state == "" && a.paused == "" || a.open == 0 && time.Since(a.ended) > hubAskLinger {
			continue
		}
		if got == nil || got.state == msgstore.HubWaitUnclaimed {
			got = a
		}
	}
	if got == nil {
		return hubAskView{State: hubAskNone}
	}
	if got.paused != "" {
		return hubAskView{State: got.paused, Since: got.pausedSince.UTC().Format(time.RFC3339)}
	}
	return hubAskView{State: got.state, Code: got.code, Since: got.since.UTC().Format(time.RFC3339)}
}

// waitHub asks the hub for the hub name of ask until its session is to be
// woken (true), the time ends, a later waiter of the session takes its place,
// the service stops or ctx ends. An error is the store's: the caller must
// not answer it as "nothing waits", which a waiter asks again at once.
func (s *Server) waitHub(ctx context.Context, db *msgstore.Store, ask msgstore.HubWaitAsk, end time.Time) (bool, error) {
	key := hubKey(ask.Base, ask.Name)
	over, done := s.hubHeld.open(key + "\n" + ask.Session)
	defer done()
	s.hubAsks.with(key, ask.Session, func(a *hubAsk, _ hubPointCount) { a.begin(time.Now()) })
	defer s.hubAsks.with(key, ask.Session, func(a *hubAsk, _ hubPointCount) { a.open--; a.ended = time.Now() })
	answered := false // the hub answered a request of this wait
	for {
		changed, stopped := s.waits.next()
		if replaced(over) || ctx.Err() != nil {
			return false, nil
		}
		on, err := s.hubWakeOn(db, ask)
		if err != nil {
			s.log.Error("hub wake setting", "name", msgstore.HubReg.Name(ask.Name), "err", err)
			return false, err
		}
		now := time.Now()
		left := end.Sub(now)
		if left <= 0 {
			return false, nil
		}
		running := s.turns.running(key, ask.Session)
		pause, point := min(left, waitRecheck), 0
		s.hubAsks.with(key, ask.Session, func(a *hubAsk, p hubPointCount) {
			point = p.begun
			if a.at != p.begun {
				// A point ends the pause after a failure, not the least
				// time between two requests.
				a.at, a.fails, a.next = p.begun, 0, a.started.Add(hubAskGap)
			}
			why := ""
			if !on {
				why = hubAskOff
			} else if running {
				why = hubAskInTurn
			}
			a.pause(why, now)
			switch {
			case why != "" || p.running > 0:
			case a.next.After(now):
				pause = min(pause, a.next.Sub(now))
			case left < time.Second && answered:
				// The next wait asks.
			default:
				pause, a.started, a.next = 0, now, now.Add(hubAskGap)
				ask.Seconds = min(max(int(left/time.Second), 1), msgstore.HubWaitMax)
				if a.fails > 0 {
					// A short one first: its answer says at once that the
					// hub is back.
					ask.Seconds = 1
				} else if a.state != msgstore.HubWaitUnclaimed {
					a.set(hubAskWaiting, "", now)
				}
			}
		})
		if pause > 0 {
			t := time.NewTimer(pause)
			s.waits.parked.Add(1)
			ended := false
			select {
			case <-changed:
			case <-t.C:
			case <-over:
				ended = true
			case <-stopped:
				ended = true
			case <-ctx.Done():
				ended = true
			}
			s.waits.parked.Add(-1)
			t.Stop()
			if ended {
				return false, nil
			}
			continue
		}
		// A request longer than the time left ends with this wait. Any other
		// may outlast it by the margin of an answer that does not come, so
		// that a silent hub is seen.
		askCtx, done := ctx, context.CancelFunc(func() {})
		if left < time.Second {
			askCtx, done = context.WithDeadline(ctx, end)
		}
		got, open := s.askHub(askCtx, db, ask, point, over)
		done()
		if !open {
			return false, nil
		}
		if got == nil {
			continue
		}
		now = time.Now()
		if got.State != msgstore.HubWaitAnswered {
			s.hubAsks.with(key, ask.Session, func(a *hubAsk, _ hubPointCount) {
				if got.State == msgstore.HubWaitUnclaimed {
					// Nothing was asked of the hub: a point claims the name.
					a.set(got.State, "", now)
					a.next = now.Add(waitRecheck)
					return
				}
				a.failed(got.State, got.Code, now)
			})
			continue
		}
		s.hubAsks.with(key, ask.Session, func(a *hubAsk, _ hubPointCount) { a.fails = 0; a.set(hubAskWaiting, "", now) })
		answered = true
		if len(got.Wait.Messages) == 0 {
			continue
		}
		// known moves only with a record: an answer that was not acted on
		// comes again at once.
		stale := false
		// Read before the record's transaction: the lookup goes to the
		// checkout's own path, and a drive that hangs there would hold every
		// other write to the messages.
		bound := s.stillBound(ask)
		a, err := db.HubWake(ask.Base, ask.Name, got.Wait.Messages, func() bool {
			// Nor is it acted on for a waiter that asks no more here: the
			// next request brings the messages again. Nor for a checkout
			// that is no longer bound to the name: the woken turn would
			// not fetch them.
			stale = !s.hubAnswerStands(ask, point) || replaced(over) || ctx.Err() != nil || !bound
			return !stale
		})
		switch {
		case err != nil:
			s.log.Error("hub wake check", "name", msgstore.HubReg.Name(ask.Name), "err", err)
			return false, err
		case a == msgstore.WakeYes:
			s.log.Info("wake", "name", msgstore.HubReg.Name(ask.Name))
			// Nobody asks until the woken turn ends.
			s.hubAsks.with(key, ask.Session, func(a *hubAsk, _ hubPointCount) { a.set("", "", time.Now()) })
			return true, nil
		case a == msgstore.WakeNothing && !stale:
			ask.Known = got.Wait.Mark
		}
	}
}

func (s *Server) hubWakeOn(db *msgstore.Store, ask msgstore.HubWaitAsk) (bool, error) {
	ws, err := db.HubWakeSetting(ask.Base, ask.Name)
	return ws.On, err
}

// hubAnswerStands reports whether the session is idle and no delivery point
// of the name began since the one numbered point.
func (s *Server) hubAnswerStands(ask msgstore.HubWaitAsk, point int) bool {
	key := hubKey(ask.Base, ask.Name)
	same := false
	s.hubAsks.with(key, ask.Session, func(_ *hubAsk, p hubPointCount) { same = p.running == 0 && p.begun == point })
	return same && !s.turns.running(key, ask.Session)
}

// stillBound reports whether the checkout of ask is bound to the hub name
// that its wait began for.
func (s *Server) stillBound(ask msgstore.HubWaitAsk) bool {
	base, name, err := s.hub.BoundName(ask.Checkout)
	return err == nil && base == ask.Base && name == ask.Name
}

// askHub makes one request to the hub. It gives nil when the request was
// given up because the session's turn, the setting or a delivery point
// changed meanwhile, and false when the wait itself is over.
func (s *Server) askHub(ctx context.Context, db *msgstore.Store, ask msgstore.HubWaitAsk, point int, over <-chan struct{}) (*msgstore.HubWaitAnswer, bool) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	res := make(chan msgstore.HubWaitAnswer, 1)
	go func() { res <- s.hub.Wait(ctx, ask) }()
	for {
		changed, stopped := s.waits.next()
		if on, err := s.hubWakeOn(db, ask); err != nil || !on || !s.hubAnswerStands(ask, point) {
			return nil, true
		}
		select {
		case a := <-res:
			if a.State == msgstore.HubWaitNoAnswer && ctx.Err() != nil {
				return nil, false // given up here, not a silent hub
			}
			return &a, true
		case <-changed:
		case <-over:
			return nil, false
		case <-stopped:
			return nil, false
		case <-ctx.Done():
			return nil, false
		}
	}
}

// hubChannelWait is the waiter's request in a checkout bound to a hub name:
// for that name, and for the local name of the checkout when it has one.
// The answer says which of them woke. A fault of one never ends the wait of
// the other.
func (s *Server) hubChannelWait(w http.ResponseWriter, r *http.Request) {
	if s.noHubChannel(w) {
		return
	}
	db, ok := s.messages(w)
	if !ok {
		return
	}
	var req struct {
		WaitSeconds int    `json:"wait_seconds"`
		Turn        string `json:"turn"`
	}
	f, err := decodeCall(w, r, &req, nil, "checkout", "session", "name")
	name, session := "", f["session"]
	if err == nil && f["name"] != "" {
		name, err = msgstore.ParseAddress(f["name"])
	}
	if err == nil {
		err = msgstore.ValidSession(session)
	}
	if err == nil {
		err = validMark("turn", req.Turn)
	}
	if err == nil && (req.WaitSeconds < 1 || req.WaitSeconds > msgstore.HubWaitMax) {
		err = &msgstore.Refusal{Kind: "invalid", Reason: "wait_seconds is from 1 to " + strconv.Itoa(msgstore.HubWaitMax)}
	}
	ask := msgstore.HubWaitAsk{Checkout: f["checkout"], Session: session}
	if err == nil {
		ask.Base, ask.Name, err = s.hub.BoundName(ask.Checkout)
	}
	if err != nil {
		s.nameError(w, err)
		return
	}
	end := time.Now().Add(time.Duration(req.WaitSeconds) * time.Second)
	http.NewResponseController(w).SetWriteDeadline(end.Add(LocalDeadline))
	s.turns.set(hubKey(ask.Base, ask.Name), session, req.Turn)
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	local, hub := make(chan bool, 1), make(chan bool, 1)
	var hubErr error // read after hub gave its answer
	go func() {
		var yes bool
		yes, hubErr = s.waitHub(ctx, db, ask, end)
		hub <- yes
	}()
	if name == "" {
		local <- false
	} else {
		s.turns.set(name, session, req.Turn)
		go func() {
			yes, err := s.waitLocal(ctx, db, name, session, end)
			var ref *msgstore.Refusal
			if err != nil && !errors.As(err, &ref) {
				s.log.Error("wake check", "name", name, "err", err)
			}
			local <- yes
		}()
	}
	var a struct {
		Waits bool `json:"waits"`
		Local bool `json:"local"`
		Hub   bool `json:"hub"`
	}
	for range 2 {
		select {
		case a.Local = <-local:
		case a.Hub = <-hub:
		}
		if a.Local || a.Hub {
			cancel() // the other ends now; what it recorded meanwhile counts too
		}
	}
	a.Waits = a.Local || a.Hub
	if !a.Waits && hubErr != nil {
		s.nameError(w, hubErr)
		return
	}
	s.ok(w, a)
}

// hubPointMarks tells the waits what a hook's point says of the hub name:
// that a delivery runs (until the returned function), and the session's
// turn. A prompt begins one before its delivery, and so does a start that
// OpenCode's plugin labels: it asks its first prompt, and one after a
// refusal, as a start. A stop ends one after it, unless text goes with it,
// which may refuse the end; then the session's next waiter says what the
// turn is. Any other start says nothing: it may come inside a turn, after a
// compaction.
func (s *Server) hubPointMarks(ask msgstore.HubPointAsk) func(msgstore.HubPointAnswer) {
	base, name, err := s.hub.BoundName(ask.Checkout)
	if err != nil || msgstore.ValidSession(ask.Session) != nil {
		return func(msgstore.HubPointAnswer) {}
	}
	key := hubKey(base, name)
	s.hubAsks.point(key, 1)
	if ask.Point == msgstore.PointPrompt || ask.Point == msgstore.PointStart && ask.Turn != "" {
		s.turns.set(key, ask.Session, msgstore.MarkRunning)
	}
	s.waits.signal()
	return func(a msgstore.HubPointAnswer) {
		if ask.Point == hubPointEnd || ask.Point == msgstore.PointStop && !a.Refuse && ask.BeforeBytes == 0 {
			s.turns.set(key, ask.Session, msgstore.MarkIdle)
		}
		s.hubAsks.point(key, -1)
		s.waits.signal()
	}
}

// hubWakeOnRoute is an operator's command, guarded by rule W4.
func (s *Server) hubWakeOnRoute(w http.ResponseWriter, r *http.Request) {
	if !s.operatorOnly(w, r, "turning waking on for a hub name", "they turn it on in their own terminal with `aimem names wake on hub:NAME`") {
		return
	}
	s.putHubWake(w, r, func(db *msgstore.Store, base, name string, _ int) (msgstore.WakeSetting, error) {
		return db.SetHubWake(base, name, true, localOwner())
	})
}

// hubWakeOffRoute only narrows, so it is open to any caller of the socket.
func (s *Server) hubWakeOffRoute(w http.ResponseWriter, r *http.Request) {
	by := callerLabel(r)
	s.putHubWake(w, r, func(db *msgstore.Store, base, name string, _ int) (msgstore.WakeSetting, error) {
		return db.SetHubWake(base, name, false, by)
	})
}

// hubWakeBoundRoute is an operator's command, guarded by rule W4.
func (s *Server) hubWakeBoundRoute(w http.ResponseWriter, r *http.Request) {
	if !s.operatorOnly(w, r, "changing a hub name's bound of wakes", "they change it in their own terminal with `aimem names wake bound hub:NAME N`") {
		return
	}
	s.putHubWake(w, r, func(db *msgstore.Store, base, name string, perHour int) (msgstore.WakeSetting, error) {
		return db.SetHubWakeBound(base, name, perHour, localOwner())
	})
}

// putHubWake reads a settings request: the hub's address, the name and, for
// the bound, per_hour.
func (s *Server) putHubWake(w http.ResponseWriter, r *http.Request, set func(db *msgstore.Store, base, name string, perHour int) (msgstore.WakeSetting, error)) {
	var req struct {
		Base    string `json:"hub_base"`
		Name    string `json:"name"`
		PerHour int    `json:"per_hour"`
	}
	if err := decodeName(w, r, &req); err != nil {
		s.nameError(w, err)
		return
	}
	s.putWake(w, func(db *msgstore.Store) (msgstore.WakeSetting, error) {
		return set(db, req.Base, req.Name, req.PerHour)
	})
}

// listHubWakes is a hub name's setting and record here, and how its asking
// at the hub goes; open to a session.
func (s *Server) listHubWakes(w http.ResponseWriter, r *http.Request) {
	db, ok := s.messages(w)
	if !ok {
		return
	}
	base, name := r.URL.Query().Get("hub_base"), r.URL.Query().Get("name")
	ws, err := db.HubWakeSetting(base, name)
	var records []msgstore.WakeRecord
	if err == nil {
		records, err = db.HubWakes(base, name)
	}
	if err != nil {
		s.nameError(w, err)
		return
	}
	if records == nil {
		records = []msgstore.WakeRecord{}
	}
	s.ok(w, map[string]any{"setting": ws, "wakes": records, "asking": s.hubAsks.view(hubKey(base, name))})
}
