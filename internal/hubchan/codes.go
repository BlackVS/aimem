package hubchan

const directoryPath = "/v1/hub/messages/directory"

// DirectoryCodes places every code a refused Directory can carry: true
// when the channel or the hub refused this session as the name's holder, so
// it acts as no name through the hub; false when the check could not be
// made, or passed and the hub lists no names. A code that is not here says
// nothing about the name. TestDirectoryCodesAreClosed reads the source for
// codes this table does not place.
var DirectoryCodes = map[string]bool{
	// the session or its checkout
	"invalid": true,
	"unbound": true,
	// the claim this machine recorded, or the hub's answer about it
	"held":       true,
	"not_holder": true,
	"disabled":   true,
	"key":        true,
	"key_file":   true,
	"not_found":  true,
	"refused":    true,
	// the hub's entry and the credential it holds
	"hub_entry":          true,
	"hub_moved":          true,
	"token_missing":      true,
	"credential_refused": true,
	"owner_only":         true,
	"tls_required":       true,
	"hub_trust":          true,
	"no_channel":         true,

	"busy":            false,
	"hub_unavailable": false,
	"no_directory":    false,
}
