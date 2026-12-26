package msgstore

// Critical messages (docs/MESSAGES.md, "Critical messages"). A critical
// message is given in the middle of the receiver's turn, after a tool call
// (PointStep); at every other point, and for the wake, it is an important
// one. Its own rate bounds how many pass from one sender to one receiver.

import "database/sql"

// PointStep is the point after a tool call of a running turn. It gives
// critical messages only, and says nothing of any other.
const PointStep = "step"

// criticalStart is the start value of the critical rate, an hour's.
const criticalStart = 3

// CriticalRule says to whoever sends when to use the mark. It stands beside
// ReplyRule in every text that has it, except the hub's delivery: no
// critical message goes through the hub.
const CriticalRule = "Mark a message critical only when the receiver's work of this moment is wrong or harmful without it: it is put into the running turn, " +
	"and only 3 an hour pass to one receiver (the operator can change that)."

// criticalLine stands above a critical message that a delivery puts in.
const criticalLine = "critical: decide whether this message changes what you are doing now; then answer it.\n"

// errCriticalHub: no critical message goes through a hub.
var errCriticalHub = refuse("invalid", "a critical message goes only to an agent on this machine: the hub does not take the mark yet, so send it as important")

// ThroughHub refuses what a hub does not take, before the request leaves
// this machine: a hub older than the mark would refuse it as a field it does
// not know.
func (r SendRequest) ThroughHub() error {
	if r.Critical {
		return errCriticalHub
	}
	return nil
}

// validCritical checks the mark against the request's other fields.
func (r SendRequest) validCritical(reg Reg) error {
	switch {
	case !r.Critical:
		return nil
	case reg == HubReg:
		return errCriticalHub
	case !r.ReplyRequired:
		return refuse("invalid", "a critical message asks for a reply: give reply_required too, so that you learn that it was seen")
	case len(r.To) == 1 && r.To[0] == "all":
		return refuse("invalid", "a critical message is not sent to all: name the agent whose work of this moment it concerns")
	}
	return nil
}

// migrate15 adds version 15: the mark. No message stored before has it.
func migrate15(tx *sql.Tx) error {
	_, err := tx.Exec(`ALTER TABLE messages ADD COLUMN critical INTEGER NOT NULL DEFAULT 0`)
	return err
}
