package hubchan

// The wait of a hub name at its hub (docs/MESSAGES.md, "Waking through the
// hub"). The service asks for the session that holds the claim, and decides
// itself what the answer does: this file only asks.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"aimem/internal/msgstore"
)

const waitPath = "/v1/hub/messages/wait"

// waitMargin is what a wait's request may take beyond the time it asks the
// hub to hold it.
const waitMargin = 10 * time.Second

// BoundName is the hub name the checkout is bound to, with its hub's
// address: ErrUnbound when it is bound to none.
func (c *Channel) BoundName(checkout string) (base, name string, err error) {
	t, err := c.resolve(checkout)
	switch {
	case errors.Is(err, errUnbound):
		return "", "", ErrUnbound
	case err != nil:
		return "", "", err
	}
	return t.b.Base, t.b.Name, nil
}

// Wait asks the hub once whether messages that may wake the name wait, for
// the session that holds its claim. Its answer holds the messages only when
// the session still holds the same claim after it.
func (c *Channel) Wait(ctx context.Context, ask msgstore.HubWaitAsk) msgstore.HubWaitAnswer {
	unclaimed := msgstore.HubWaitAnswer{State: msgstore.HubWaitUnclaimed}
	t, err := c.resolve(ask.Checkout)
	if err != nil || t.b.Base != ask.Base || t.b.Name != ask.Name {
		return unclaimed
	}
	if p := t.hubProblem(); p != "" {
		return msgstore.HubWaitAnswer{State: msgstore.HubWaitRefused, Code: p}
	}
	handle := c.heldHandle(ctx, t, ask.Session)
	if handle == "" {
		return unclaimed
	}
	body := map[string]any{"name": t.b.Name, "session": ask.Session, "handle": handle, "wait_seconds": ask.Seconds}
	if ask.Known != "" {
		body["known"] = ask.Known
	}
	a := c.callWithin(ctx, t, http.MethodPost, waitPath, body, time.Duration(ask.Seconds)*time.Second+waitMargin)
	switch {
	case a.none:
		return msgstore.HubWaitAnswer{State: msgstore.HubWaitNoAnswer}
	case a.old:
		return msgstore.HubWaitAnswer{State: msgstore.HubWaitOldHub}
	case a.code == "not_holder":
		rec, cancel := context.WithTimeout(context.Background(), ToolBound)
		defer cancel()
		c.lost(rec, t, ask.Session, handle, "not_holder")
		return msgstore.HubWaitAnswer{State: msgstore.HubWaitRefused, Code: "not_holder"}
	case a.code != "":
		return msgstore.HubWaitAnswer{State: msgstore.HubWaitRefused, Code: safeCode(a.code)}
	}
	// Both fields are required: a body without them is no answer of a hub.
	var got struct {
		Messages *[]string `json:"messages"`
		Mark     *string   `json:"mark"`
	}
	if json.Unmarshal(a.body, &got) != nil || got.Messages == nil || got.Mark == nil {
		return msgstore.HubWaitAnswer{State: msgstore.HubWaitNoAnswer}
	}
	w := msgstore.HubWait{Messages: *got.Messages, Mark: *got.Mark}
	if !w.Valid() {
		return msgstore.HubWaitAnswer{State: msgstore.HubWaitNoAnswer}
	}
	if len(w.Messages) > 0 && c.heldHandle(ctx, t, ask.Session) != handle {
		return unclaimed
	}
	return msgstore.HubWaitAnswer{State: msgstore.HubWaitAnswered, Wait: w}
}

// heldHandle is the handle of the session's live claim, "" when it holds
// none by the claim file.
func (c *Channel) heldHandle(ctx context.Context, t *target, session string) string {
	ctx, cancel := context.WithTimeout(ctx, ToolBound)
	defer cancel()
	unlock, ok := c.lock(ctx, t.lockID)
	if !ok {
		return ""
	}
	defer unlock()
	f, err := readClaim(t.claim)
	if err != nil || f == nil || f.Session != session || f.State != stateHeld {
		return ""
	}
	return f.Handle
}
