package hubchan

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"unicode/utf8"

	"aimem/internal/msgstore"
	"aimem/internal/procid"
)

// hubTextLimit is the most of a hub's own refusal text a tool answer
// carries, in characters.
const hubTextLimit = 2000

// Send stores a message from the checkout's hub name, for the session that
// holds its claim. fields are the tool's arguments; the service adds the
// name, the session and the handle.
func (c *Channel) Send(checkout, session string, req msgstore.SendRequest) (msgstore.Message, error) {
	var m msgstore.Message
	err := c.toolCall(checkout, session, "/v1/hub/messages", true, req, &m)
	return m, err
}

// Find reads or searches the hub name's conversations, for the session
// that holds its claim.
func (c *Channel) Find(checkout, session string, req msgstore.FindRequest) (msgstore.Thread, error) {
	var th msgstore.Thread
	err := c.toolCall(checkout, session, "/v1/hub/messages/find", false, req, &th)
	return th, err
}

// Directory is the names the hub name may write to, for the session that
// holds its claim: each with its address, its role and whether it is
// enabled, as the hub answers them.
func (c *Channel) Directory(checkout, session string) ([]msgstore.DirEntry, error) {
	var out struct {
		Names []msgstore.DirEntry `json:"names"`
	}
	err := c.toolCall(checkout, session, directoryPath, false, struct{}{}, &out)
	if out.Names == nil {
		out.Names = []msgstore.DirEntry{}
	}
	return out.Names, err
}

// HolderIn is the session whose claim of the checkout's hub name this
// machine's claim file records for exactly the client process proc, "" when
// there is none (msgstore.Store.HolderIn's rule, for a Claude Code name).
// It gives the session in every state of the file: a call made as it is
// answered by that state.
func (c *Channel) HolderIn(checkout string, proc procid.Process) (string, error) {
	t, err := c.resolve(checkout)
	if errors.Is(err, errUnbound) {
		return "", ErrUnbound
	} else if err != nil {
		return "", err
	}
	if t.b.Client != msgstore.ClaudeCode {
		return "", nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), ToolBound)
	defer cancel()
	unlock, ok := c.lock(ctx, t.lockID)
	if !ok {
		return "", refusal("busy", "another call for %s is running; try again", t.addr())
	}
	f, err := readClaim(t.claim)
	unlock()
	if err != nil || f == nil || !procid.SameClaude(f.Process.proc(), proc, c.check) {
		return "", nil
	}
	return f.Session, nil
}

// LocalHolder is the session that holds the binding's hub name by this
// machine's own claim file, "" when none does or it cannot be read.
func LocalHolder(root string, b msgstore.HubBinding) string {
	p, err := claimPath(root, b.Hub, b.Base, b.Name)
	if err != nil {
		return ""
	}
	f, err := readClaim(p)
	if err != nil || f == nil || f.State != stateHeld {
		return ""
	}
	return f.Session
}

// ErrUnbound is the refusal of a tool call in a checkout bound to no hub
// name.
var ErrUnbound = refusal("unbound", "this checkout is bound to no hub name: an operator binds one with `aimem names bind hub:NAME`")

func (c *Channel) toolCall(checkout, session, path string, send bool, req any, out any) error {
	if msgstore.ValidSession(session) != nil {
		return refusal("invalid", "the client gave this session no id that aimem accepts, so it holds no hub name")
	}
	raw, err := json.Marshal(req)
	if err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	t, err := c.resolve(checkout)
	if errors.Is(err, errUnbound) {
		return ErrUnbound
	} else if err != nil {
		return err
	}
	tool := "find"
	switch {
	case send:
		tool = "send"
	case path == directoryPath:
		tool = "" // the list of names: its refusal is not told, as on the local channel
	}
	ctx, cancel := context.WithTimeout(context.Background(), ToolBound)
	defer cancel()
	// The lock is held only to read the claim: the hub call itself would
	// cost the points of this session their bound.
	unlock, ok := c.lock(ctx, t.lockID)
	if !ok {
		return refusal("busy", "another call for %s is running; try again", t.addr())
	}
	f, rerr := readClaim(t.claim)
	unlock()
	if why := holds(t, f, rerr, session, startsLater(f, rerr)); why != nil {
		if tool != "" {
			c.refused.Note(t.lockID, tool, why)
		}
		return why
	}
	body := map[string]json.RawMessage{}
	for k, v := range fields {
		body[k] = v
	}
	body["name"], _ = json.Marshal(t.b.Name)
	body["session"], _ = json.Marshal(session)
	body["handle"], _ = json.Marshal(f.Handle)
	a := c.call(ctx, t, http.MethodPost, path, body)
	switch {
	case a.none && send:
		return refusal("hub_unavailable", "the hub did not answer; sending the same again with the same idempotency_key stores it once")
	case a.none:
		return refusal("hub_unavailable", "the hub did not answer; try again")
	case a.old && path == directoryPath:
		// The session holds its claim, so the hub has the channel: a hub
		// of 0.26.0 or earlier, which has no directory.
		return refusal("no_directory", "the hub's release lists no names: upgrade the hub to a release with the directory")
	case a.old:
		return refusal("no_channel", "%s", toolReason("no_channel", t.addr()))
	case a.code == "not_holder":
		c.lost(ctx, t, session, f.Handle, "not_holder")
		return refusal("not_holder", "%s", toolReason("not_holder", t.addr()))
	case a.code != "":
		return c.hubRefusal(ctx, t, a, f.Handle, session)
	}
	if json.Unmarshal(a.body, out) != nil {
		return refusal("hub_unavailable", "the hub's answer could not be read; try again")
	}
	if tool != "" {
		c.refused.EndOf(t.lockID, session)
	}
	return nil
}

// holds refuses a tool call of a session that holds no claim of the hub
// name, always with its reason; later is startsLater's answer, so the
// reason names the point that claims next.
func holds(t *target, f *claimFile, rerr error, session string, later bool) error {
	switch {
	case later:
		return refusal("not_holder", "this session holds no claim of %s; its next prompt claims it", t.addr())
	case rerr == nil && f != nil && f.Session != session && (f.State == stateHeld || f.State == stateWanted) && t.b.Client == msgstore.ClaudeCode:
		return &msgstore.Refusal{Kind: "held", Holder: f.Session, Reason: fmt.Sprintf("this session does not act as %s: %s.\n%s",
			t.addr(), msgstore.OtherSession(session, f.Session), msgstore.ReconnectStep)}
	case rerr == nil && f != nil && f.Session != session && (f.State == stateHeld || f.State == stateWanted):
		return refusal("held", "%s", toolReason("held", t.addr()))
	case rerr != nil, f == nil, f.Session != session, f.State == stateEnding:
		return refusal("not_holder", "this session holds no claim of %s; it claims at its next start", t.addr())
	case f.State == stateWanted:
		return refusal("not_holder", "the claim of %s that this session's start sent got no answer; the session's next prompt claims it again", t.addr())
	case f.State == stateLost && f.Lost == keyPendingCode:
		return refusal("key", "%s", toolReason(f.Lost, t.addr()))
	case f.State == stateLost:
		code := safeCode(f.Lost)
		if !DirectoryCodes[code] {
			code = "refused" // a later hub's code: the reason still names it
		}
		return refusal(code, "%s", toolReason(f.Lost, t.addr()))
	case f.Handle == "":
		return refusal("not_holder", "this session holds no claim of %s; it claims at its next start", t.addr())
	}
	if p := t.hubProblem(); p != "" {
		return refusal(p, "%s", toolReason(p, t.addr()))
	}
	return nil
}

// lost records that the hub ended the claim with handle, unless the file
// already moved on.
func (c *Channel) lost(ctx context.Context, t *target, session, handle, code string) {
	// Within the tool call's own bound: when it ends first, the loss is
	// not recorded, and the next call gets the same answer from the hub.
	if ctx.Err() != nil {
		return
	}
	unlock, ok := c.lock(ctx, t.lockID)
	if !ok {
		return
	}
	defer unlock()
	f, err := readClaim(t.claim)
	if err != nil || f == nil || f.Session != session || f.Handle != handle {
		return
	}
	f.State, f.Handle, f.Lost = stateLost, "", code
	writeClaim(t.claim, f)
	c.refused.EndOf(t.lockID, session)
}

// nameCodes are the refusals about the name, its key or the token: the
// tool says them in fixed words. Any other refusal is about the message or
// the conversation, and the hub's own text says which; it is passed on
// only when it carries nothing of the token, the key or the handle.
var nameCodes = map[string]bool{"key": true, "disabled": true, "credential_refused": true, "tls_required": true, "hub_trust": true, "held": true, "refused": true}

func (c *Channel) hubRefusal(ctx context.Context, t *target, a answer, handle, session string) error {
	if nameCodes[a.code] {
		if a.code == "key" || a.code == "disabled" {
			c.lost(ctx, t, session, handle, a.code)
		}
		return refusal(safeCode(a.code), "%s", toolReason(a.code, t.addr()))
	}
	text := a.text
	if text == "" || carriesSecret(text, t.hub.TaskToken, handle) {
		return refusal(safeCode(a.code), "the hub refused the call (%s)", safeCode(a.code))
	}
	if r := []rune(text); len(r) > hubTextLimit {
		text = string(r[:hubTextLimit-1]) + "…"
	}
	if !utf8.ValidString(text) {
		return refusal(safeCode(a.code), "the hub refused the call (%s)", safeCode(a.code))
	}
	return refusal(safeCode(a.code), "the hub refused the call: %s", text)
}

// carriesSecret says whether a hub's text holds the token, a key or a
// handle, or the prefix of any.
func carriesSecret(text, token, handle string) bool {
	if carriesPrefix(text) {
		return true
	}
	for _, s := range []string{token, handle} {
		if s != "" && strings.Contains(text, s) {
			return true
		}
	}
	return false
}

// carriesPrefix says whether text holds the prefix of a key, a handle or
// a hub user token, in any case.
func carriesPrefix(text string) bool {
	low := strings.ToLower(text)
	for _, p := range []string{msgstore.KeyPrefix, msgstore.HandlePrefix, "aimem_user_"} {
		if strings.Contains(low, strings.ToLower(p)) {
			return true
		}
	}
	return false
}

// Reason is a refusal's reason for a person's command, by its code.
func Reason(code, addr string) string { return toolReason(code, addr) }

// toolReason is a refused tool call's reason, by its code: the line a
// point gives, without its opening.
func toolReason(code, addr string) string {
	l := lineFor(code, addr)
	l = strings.TrimPrefix(l, "aimem: this session gets no messages through the hub: ")
	return strings.TrimSuffix(l, ".")
}
