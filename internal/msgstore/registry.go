package msgstore

import (
	"fmt"
	"strconv"
	"strings"
)

// Reg is a registry as the store spells it in every text it generates: an
// address, a refusal, a notice and a delivery's opening. A store holds one
// (Store.reg): the local service's store speaks for this machine, and a
// hub's store for the hub. The package's own functions (Address,
// ConversationAddress, ParseConversation and the others) are the local
// registry's, and their texts do not change.
type Reg string

// The registries' spellings.
const (
	LocalReg Reg = Reg(RegistryLocal)
	HubReg   Reg = Reg(RegistryHub)
)

// regOf is the registry an address names before its colon; the local one
// for anything else, as an address without a registry is read locally.
func regOf(addr string) Reg {
	if reg, _, ok := strings.Cut(addr, ":"); ok && Reg(reg) == HubReg {
		return HubReg
	}
	return LocalReg
}

// where names the service that holds the registry, as a refusal says it.
func (r Reg) where() string {
	if r == HubReg {
		return "this hub"
	}
	return "this machine's local service"
}

// Name is how a tool shows a name: the registry, a colon and the name.
func (r Reg) Name(name string) string { return string(r) + ":" + name }

// Address is how a tool shows a name given in either spelling, bare or
// with this registry's prefix; a value it cannot parse is shown as given.
func (r Reg) Address(given string) string {
	if name, err := r.ParseName(given); err == nil {
		return r.Name(name)
	}
	return given
}

// Conv is how a tool shows a conversation: REGISTRY:cN.
func (r Reg) Conv(num int64) string { return fmt.Sprintf("%s:c%d", string(r), num) }

// Msg is how a message is named from outside its conversation:
// REGISTRY:cN#SEQ.
func (r Reg) Msg(num, seq int64) string { return fmt.Sprintf("%s#%d", r.Conv(num), seq) }

// ParseConv reads "REGISTRY:cN" or "cN".
func (r Reg) ParseConv(addr string) (int64, error) {
	c := addr
	if reg, rest, ok := strings.Cut(addr, ":"); ok {
		if Reg(reg) != r {
			return 0, refuse("invalid", "the address %s names the registry %s; %s knows only %q conversations", quote(addr), quote(reg), r.where(), string(r))
		}
		c = rest
	}
	n := conversationNumber(c)
	if n == 0 {
		return 0, refuse("invalid", "%s is not a conversation: a conversation is %s:cN, such as %s:c12", quote(addr), string(r), string(r))
	}
	return n, nil
}

// ParseMsg reads "REGISTRY:cN#SEQ" or "cN#SEQ".
func (r Reg) ParseMsg(addr string) (int64, int64, error) {
	c, s, ok := strings.Cut(addr, "#")
	if !ok {
		return 0, 0, refuse("invalid", "%s is not a message: a message is %s:cN#SEQ, such as %s:c12#3", quote(addr), string(r), string(r))
	}
	num, err := r.ParseConv(c)
	if err != nil {
		return 0, 0, err
	}
	seq, err := strconv.ParseInt(s, 10, 64)
	if err != nil || seq <= 0 {
		return 0, 0, refuse("invalid", "%s is not a message: its number after '#' is 1 or more", quote(addr))
	}
	return num, seq, nil
}

// ParseName reads a name as a person or a tool gives it: "REGISTRY:NAME",
// or a bare NAME, which is a name of this registry.
func (r Reg) ParseName(addr string) (string, error) {
	name := addr
	if reg, rest, ok := strings.Cut(addr, ":"); ok {
		if Reg(reg) != r {
			return "", refuse("invalid", "the address %s names the registry %s; %s knows only %q names", quote(addr), quote(reg), r.where(), string(r))
		}
		name = rest
	}
	if err := r.ValidName(name); err != nil {
		return "", err
	}
	return name, nil
}

// releaseHint says who releases a held conversation, and with what.
func (r Reg) releaseHint(conv int64) string {
	if r == HubReg {
		return fmt.Sprintf("the hub's administrator releases it with `aimem conversations hub release %s --hold N`, N from `aimem conversations hub held`", r.Conv(conv))
	}
	return fmt.Sprintf("the operator releases it with `aimem conversations release %s`", r.Conv(conv))
}

// addHint says who admits a name to a conversation, and with what.
func (r Reg) addHint() string {
	if r == HubReg {
		return "the hub's administrator adds a name with `aimem conversations hub add`"
	}
	return "the operator adds a name with `aimem conversations add`"
}

// HubDeliveryOpening is the first line of a delivery from a hub's store.
// The journal's adapter knows only DeliveryOpening, so no client reads a
// delivery from the hub before it knows this line too (part H3).
const HubDeliveryOpening = "aimem: messages from other agents through the hub."

// opening is the fixed first line of a delivery.
func (r Reg) opening() string {
	if r == HubReg {
		return HubDeliveryOpening
	}
	return DeliveryOpening
}

// deliveredBy names who delivered a message, in a delivery's head.
func (r Reg) deliveredBy() string {
	if r == HubReg {
		return "the hub"
	}
	return "aimem's local service"
}
