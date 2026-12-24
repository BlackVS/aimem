package msgstore

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

// holdsPhrase is what a delivery's opening says of the name.
const holdsPhrase = ", the name this session holds"

// headStart begins the second line of a delivery, which holds holdsPhrase.
const headStart = "aimem delivered them to "

// RefusedCall is a call of send or find that was refused because it came
// from a process with another session id than the claim's (OtherSession).
type RefusedCall struct {
	// Holder is the session the claim recorded at the refusal: the only
	// one that is told.
	Holder string
	Tool   string // "send" or "find"
	At     string
	n      uint64 // tells two refusals of one second apart
}

// Line tells the holder of addr about the call. It tells and proves
// nothing: the service cannot know who made the call, and nothing is
// decided by it. It carries no session id, which can be a key given by
// mistake.
func (c RefusedCall) Line(addr string) string {
	return fmt.Sprintf("aimem: a call of `%s` as %s was refused at %s, because it came from a process with another session id than this session's. "+
		"If you made that call, your message tools `send` and `find` do not work until the aimem MCP server is reconnected: "+
		"tell your person to run /mcp, choose aimem, then Reconnect. If you did not make it, nothing is wrong in this session.", c.Tool, addr, c.At)
}

// RefusedCalls keeps the last refused call of each name until its holder
// is told. An entry belongs to the session it names, its Holder: only an
// event of that session, or a claim by another, ends it. It is memory
// only, and holds at most one entry for a name that a person registered or
// bound: a refusal without a holder makes none.
type RefusedCalls struct {
	mu    sync.Mutex
	n     uint64
	calls map[string]RefusedCall
}

// Note keeps the call of tool that err refused, in place of an earlier one
// of the name key. Any other refusal than another session's is not kept.
func (r *RefusedCalls) Note(key, tool string, err error) {
	var ref *Refusal
	if !errors.As(err, &ref) || ref.Holder == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.calls == nil {
		r.calls = map[string]RefusedCall{}
	}
	r.n++
	r.calls[key] = RefusedCall{Holder: ref.Holder, Tool: tool, At: time.Now().UTC().Format(time.RFC3339), n: r.n}
}

// Get is the name's entry, if it has one.
func (r *RefusedCalls) Get(key string) (RefusedCall, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	c, ok := r.calls[key]
	return c, ok
}

// Drop ends the name's entry, whoever it is for: nobody holds the name now.
func (r *RefusedCalls) Drop(key string) {
	r.end(key, func(RefusedCall) bool { return true })
}

// EndOf ends the entry for holder: its own call succeeded, or its claim
// ended.
func (r *RefusedCalls) EndOf(key, holder string) {
	r.end(key, func(c RefusedCall) bool { return c.Holder == holder })
}

// EndOthers ends the entry for any other session than holder, which now
// claims the name. One already made for holder stays.
func (r *RefusedCalls) EndOthers(key, holder string) {
	r.end(key, func(c RefusedCall) bool { return c.Holder != holder })
}

// Take ends the entry c and reports whether it was still there, so that of
// several deliveries that read it one gives its line. A call refused since
// is another entry, and stays.
func (r *RefusedCalls) Take(key string, c RefusedCall) bool {
	return r.end(key, func(now RefusedCall) bool { return now == c })
}

// end deletes the name's entry when which says so.
func (r *RefusedCalls) end(key string, which func(RefusedCall) bool) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	c, ok := r.calls[key]
	if !ok || !which(c) {
		return false
	}
	delete(r.calls, key)
	return true
}

// WithoutHolds is a delivery's text whose opening does not say that the
// session holds the name. Only the opening's second line is read, and only
// where it starts as aimem writes it: a hub's delivery is written by the
// hub, and one that words its opening otherwise is left as it is. A
// message's text, on the lines after it, is never changed.
func WithoutHolds(text string) string {
	first, rest, ok := strings.Cut(text, "\n")
	if !ok || !strings.HasPrefix(rest, headStart) {
		return text
	}
	second, after, more := strings.Cut(rest, "\n")
	out := first + "\n" + strings.ReplaceAll(second, holdsPhrase, "")
	if more {
		out += "\n" + after
	}
	return out
}

// TakesLine reports whether a line may go after this local delivery: at the
// end of a turn only with a text that refuses the end anyway, and never past
// the hook's deadline, when the hook would no longer print it.
func (d Delivery) TakesLine(req DeliverRequest) bool {
	if d.Text == "" && req.Point == PointStop {
		return false
	}
	if req.Deadline == "" {
		return true
	}
	by, err := time.Parse(time.RFC3339Nano, req.Deadline)
	return err == nil && time.Now().Before(by)
}
