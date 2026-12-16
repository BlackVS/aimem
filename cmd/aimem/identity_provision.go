package main

// `aimem identity peer provision`: one command registers an identity peer
// and writes one credential, listing every operation the team service
// uses, and the hub's ID into a directory aicrew reads them from (aicrew
// hub add --cred-dir). A rerun keeps what exists and issues only what is
// missing, so a provisioning cut short is finished by running it again.

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"aimem/internal/access"
	"aimem/internal/privatefile"
)

// provisionDefaultExpiry is the life of a provisioned credential when
// --expires is not given.
const provisionDefaultExpiry = "90d"

// provisionMaxLife is the hub's limit on a peer credential's life.
const provisionMaxLife = 366 * 24 * time.Hour

// provisionFile is the one credential file a provisioned peer gets; its
// credential lists provisionOperations.
const provisionFile = "aimem-peer.token"

// provisionOperations are the operations the team service uses: all of
// them.
var provisionOperations = slices.Clone(access.PeerOperations)

// legacyProvisionFiles are the per-operation files earlier releases wrote,
// one credential each. Provision no longer writes them, never reads them
// and never revokes their credentials: it names them, so the operator
// retires them once the team service reads provisionFile.
var legacyProvisionFiles = []struct{ operation, name string }{
	{"identity.redeem", "aimem-redeem.token"},
	{"reservation.read", "aimem-read.token"},
	{"team.register", "aimem-team-register.token"},
	{"team.read", "aimem-team-read.token"},
	{"board.read", "aimem-board-read.token"},
	{"task.read", "aimem-task-read.token"},
	{"review.read", "aimem-review-read.token"},
}

// provisionHubIDFile holds the hub's ID, one line, next to the credentials.
const provisionHubIDFile = "aimem-hub-id"

// identityPeerView is a registered peer as the hub lists it.
type identityPeerView struct {
	ServiceID     string `json:"service_id"`
	HubID         string `json:"hub_id"`
	Endpoint      string `json:"introspection_endpoint"`
	Disabled      bool   `json:"disabled"`
	Introspection bool   `json:"introspection_operational"`
	TLSTrust      struct {
		Mode  string `json:"mode"`
		Value string `json:"value"`
	} `json:"tls_trust"`
}

func (c *identityClient) peers() ([]identityPeerView, error) {
	var resp struct {
		Peers []identityPeerView `json:"peers"`
	}
	if err := c.call("GET", "/v1/identity/peers", nil, http.StatusOK, &resp); err != nil {
		return nil, err
	}
	return resp.Peers, nil
}

// peerTrust is the trust binding peer register sends for these flags.
func peerTrust(endpoint string, trustDNS bool, trustPin string) (map[string]string, error) {
	if !trustDNS {
		return map[string]string{"mode": "spki_sha256", "value": trustPin}, nil
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.Hostname() == "" {
		return nil, fmt.Errorf("--endpoint must be the peer's https introspection URL")
	}
	return map[string]string{"mode": "ca_dns", "value": u.Hostname()}, nil
}

type provisionRequest struct {
	service, endpoint, dir, replace string
	trustDNS                        bool
	trustPin                        string
	expiry                          time.Time
}

// peerProvision registers the peer unless it exists with the same endpoint
// and trust, then issues a credential for every file in the directory that
// is missing or empty. Everything that can refuse is checked before the hub
// changes: the files, the peer record and the one-active-peer rule. A
// non-empty credential file is never overwritten.
func (c *identityClient) peerProvision(req provisionRequest, out io.Writer) error {
	trust, err := peerTrust(req.endpoint, req.trustDNS, req.trustPin)
	if err != nil {
		return err
	}
	if req.replace == req.service {
		return fmt.Errorf("--replace names the peer being provisioned; nothing changed")
	}
	if err := os.MkdirAll(req.dir, 0o700); err != nil {
		return fmt.Errorf("--output-dir %s cannot be created (%v); nothing changed", req.dir, err)
	}
	peers, err := c.peers()
	if err != nil {
		return fmt.Errorf("cannot list the hub's identity peers (%v); nothing changed", err)
	}
	var existing, old *identityPeerView
	var blocking []string
	for i := range peers {
		p := &peers[i]
		switch {
		case p.ServiceID == req.service:
			existing = p
		case p.ServiceID == req.replace:
			old = p
		}
		if p.ServiceID != req.service && p.ServiceID != req.replace && !p.Disabled {
			blocking = append(blocking, p.ServiceID)
		}
	}
	if existing != nil {
		if existing.Disabled {
			return fmt.Errorf("identity peer %s is registered but disabled; enable it (%s) or retire it (%s); nothing changed",
				req.service, c.command("peer", "enable", req.service), c.command("peer", "retire", req.service))
		}
		if !sameEndpoint(existing.Endpoint, req.endpoint) || existing.TLSTrust.Mode != trust["mode"] || existing.TLSTrust.Value != trust["value"] {
			return fmt.Errorf("identity peer %s is registered with endpoint %s and trust %s %s, not the ones given; nothing changed",
				req.service, existing.Endpoint, existing.TLSTrust.Mode, existing.TLSTrust.Value)
		}
	}
	// An old peer that is no longer registered (retired after an earlier
	// run) needs nothing; any other enabled peer is refused below.
	if req.replace != "" && old == nil {
		fmt.Fprintf(out, "--replace %s: no such identity peer is registered; nothing to disable\n", req.replace)
	}
	if len(blocking) > 0 {
		return fmt.Errorf("the hub allows one enabled identity peer and %s is enabled; name it with --replace to disable it in the same step; nothing changed",
			strings.Join(blocking, ", "))
	}
	// Every peer carries the hub's own ID, so any listed one tells which hub
	// this is before anything changes.
	knownHub := ""
	if len(peers) > 0 {
		knownHub = peers[0].HubID
	}
	hubIDPath := filepath.Join(req.dir, provisionHubIDFile)
	hubIDKept, err := checkHubIDFile(hubIDPath, knownHub)
	if err != nil {
		return err
	}

	// The one file: a present one is kept, a missing or empty one is
	// reserved before anything is issued. A new peer starts with none.
	path := filepath.Join(req.dir, provisionFile)
	var sink *secretOutput
	fi, err := provisionLstat(path)
	switch {
	case err == nil && !fi.Mode().IsRegular():
		return fmt.Errorf("%s is not a regular file; nothing changed", path)
	case err == nil && fi.Size() > 0:
		if existing == nil {
			return fmt.Errorf("%s already holds a credential and is never overwritten, but %s is not registered; move the file away first; nothing changed", path, req.service)
		}
	case err == nil:
		if err := os.Remove(path); err != nil {
			return fmt.Errorf("%s is empty and cannot be replaced (%v); nothing changed", path, err)
		}
		fallthrough
	case os.IsNotExist(err):
		f, err := reserveSecretFile("--output-dir", path)
		if err != nil {
			return err
		}
		sink = &secretOutput{flag: "--output-dir", path: path, f: f}
	default:
		return fmt.Errorf("%s cannot be inspected (%v); nothing changed", path, err)
	}
	abandon := func() {
		if sink != nil {
			sink.abandon()
		}
	}
	// The per-operation files of an earlier release are never read: they
	// are named, and a peer registered by this run (a new one, or one that
	// --replace brings in) does not take a directory that holds them.
	// A name that is there but is not a regular file counts as present, and
	// one that cannot be inspected refuses: only a missing name is absent.
	var legacy []string
	for _, f := range legacyProvisionFiles {
		lp := filepath.Join(req.dir, f.name)
		fi, err := provisionLstat(lp)
		switch {
		case os.IsNotExist(err):
		case err != nil:
			abandon()
			return fmt.Errorf("%s cannot be inspected (%v); nothing changed", lp, err)
		case !fi.Mode().IsRegular() || fi.Size() > 0:
			legacy = append(legacy, f.name)
		}
	}
	if len(legacy) > 0 && existing == nil {
		abandon()
		return fmt.Errorf("%s holds the per-operation credential files of an earlier provisioning (%s), but %s is not registered; move them away first; nothing changed", req.dir, strings.Join(legacy, ", "), req.service)
	}
	// The hub allows two active credentials per operation. A full list
	// needs a slot of every operation, so a full operation is refused here,
	// before the hub changes, with the credentials that fill it.
	if existing != nil && sink != nil {
		creds, err := c.creds(req.service)
		if err != nil {
			abandon()
			return fmt.Errorf("cannot read the credentials of %s (%v); nothing changed", req.service, err)
		}
		if full := fullOperations(creds, time.Now()); len(full) > 0 {
			abandon()
			return fmt.Errorf("%s already has two active credentials for %s, the most the hub allows, so a credential listing every operation cannot be issued; nothing changed.\n%s",
				req.service, strings.Join(full, ", "), c.revokeHint(req.service, creds, full, time.Now()))
		}
	}

	// The hub changes from here on: the old peer steps aside, the new one
	// registers, and the old one is enabled again if that fails.
	if old != nil && !old.Disabled {
		if err := c.call("PUT", peerPath(req.replace), map[string]bool{"disabled": true}, http.StatusOK, nil); err != nil {
			abandon()
			return fmt.Errorf("cannot disable %s (%v); nothing changed", req.replace, err)
		}
		fmt.Fprintf(out, "identity peer %s disabled (replaced by %s)\n", req.replace, req.service)
	}
	if existing == nil {
		body := map[string]any{"service_id": req.service, "introspection_endpoint": req.endpoint, "tls_trust": trust}
		if err := c.call("POST", "/v1/identity/peers", body, http.StatusCreated, nil); err != nil {
			abandon()
			if old != nil && !old.Disabled {
				if rerr := c.call("PUT", peerPath(req.replace), map[string]bool{"disabled": false}, http.StatusOK, nil); rerr != nil {
					return fmt.Errorf("cannot register %s (%v), and enabling %s again FAILED (%v); enable it with: %s",
						req.service, err, req.replace, rerr, c.command("peer", "enable", req.replace))
				}
				return fmt.Errorf("cannot register %s (%v); %s is enabled again; nothing else changed", req.service, err, req.replace)
			}
			return fmt.Errorf("cannot register %s (%v); nothing changed", req.service, err)
		}
		fmt.Fprintf(out, "identity peer %s registered (endpoint trust %s %s)\n", req.service, trust["mode"], trust["value"])
	} else {
		fmt.Fprintf(out, "identity peer %s already registered with this endpoint and trust\n", req.service)
	}

	issued := ""
	if sink != nil {
		before, err := c.creds(req.service)
		if err != nil {
			abandon()
			return fmt.Errorf("cannot read the credentials of %s (%v); no credential was issued; run the same command again", req.service, err)
		}
		known := map[string]bool{}
		for _, cr := range before {
			known[cr.ID] = true
		}
		cred, err := c.issueOne(req.service, provisionOperations, req.expiry, sink, known, out)
		if err != nil {
			abandon()
			return fmt.Errorf("%s: %v; running the same command again issues it", path, err)
		}
		issued = cred.ID
		fmt.Fprintf(out, "issued credential %s (%s) into %s, expiring %s\n", cred.ID, cred.opsText(), path, cred.ExpiresAt.Format(time.RFC3339))
	}
	// A kept file is not read; the hub's list says whether a credential
	// with the whole list is active, and which credentials of an earlier
	// provisioning are still active.
	creds, credsErr := c.creds(req.service)
	now := time.Now()
	var whole, single []identityCred
	for _, cr := range creds {
		switch ops := cr.ops(); {
		case cr.state(now) != "active":
		case sameOperationSet(ops, provisionOperations):
			whole = append(whole, cr)
		case len(ops) == 1:
			single = append(single, cr)
		}
	}
	switch {
	case credsErr != nil:
		fmt.Fprintf(out, "warning: the credentials of %s could not be read (%v); %s was not checked against the hub\n", req.service, credsErr, path)
	case issued == "":
		fmt.Fprintf(out, "kept %s (exists; nothing issued for it)\n", path)
		if len(whole) == 0 {
			fmt.Fprintf(out, "warning: %s has no active credential listing every operation on the hub; %s may hold an expired or revoked one: move it away and run this again\n", req.service, path)
		}
	default:
		// Another active credential with the whole list is either one an
		// interrupted run never delivered or another directory's.
		var others []identityCred
		for _, cr := range whole {
			if cr.ID != issued {
				others = append(others, cr)
			}
		}
		if len(others) > 0 {
			fmt.Fprintf(out, "%s has other active credentials listing every operation; %s holds %s. Each other one was either never delivered (an interrupted run) or is held by another directory; revoke each one nothing holds:\n", req.service, path, issued)
			for _, cr := range others {
				fmt.Fprintf(out, "  %s  created %s  expires %s\n    %s\n", cr.ID, cr.CreatedAt.Format(time.RFC3339), cr.ExpiresAt.Format(time.RFC3339), c.command("cred", "revoke", "--peer", req.service, "--credential", cr.ID))
			}
		}
	}
	if len(single) > 0 {
		fmt.Fprintf(out, "%s still has %d active single-operation credentials; nothing revoked them. An earlier provisioning issued them, or another use still holds one: once the team service uses %s, revoke each one nothing uses any more, or let it expire on its date:\n", req.service, len(single), provisionFile)
		for _, cr := range single {
			fmt.Fprintf(out, "  %s  %s  expires %s\n    %s\n", cr.ID, cr.opsText(), cr.ExpiresAt.Format(time.RFC3339), c.command("cred", "revoke", "--peer", req.service, "--credential", cr.ID))
		}
	}
	if len(legacy) > 0 {
		fmt.Fprintf(out, "the per-operation files in %s (%s) are not read once the team service uses %s; delete them after that\n", req.dir, strings.Join(legacy, ", "), provisionFile)
	}
	hub := ""
	if peers, err := c.peers(); err == nil {
		for _, p := range peers {
			if p.ServiceID == req.service {
				hub = p.HubID
			}
		}
	}
	if hub == "" {
		return fmt.Errorf("identity peer %s is provisioned, but the hub ID could not be read back; see %s", req.service, c.command("peer", "list"))
	}
	fmt.Fprintf(out, "hub ID %s\n", hub)
	if hubIDKept {
		fmt.Fprintf(out, "%s already holds this hub ID\n", hubIDPath)
	} else {
		if err := writeHubIDFile(hubIDPath, hub); err != nil {
			return fmt.Errorf("identity peer %s is provisioned, but %v; running the same command again writes it", req.service, err)
		}
		fmt.Fprintf(out, "wrote the hub ID into %s\n", hubIDPath)
	}
	if issued == "" {
		fmt.Fprintf(out, "identity peer %s was already provisioned; nothing was issued\n", req.service)
	}
	if len(legacy) > 0 {
		fmt.Fprintf(out, "next: bind the team service to %s (aicrew hub add --cred-dir) with a release that reads %s; an older one keeps using the per-operation files\n", req.dir, provisionFile)
	} else {
		fmt.Fprintf(out, "next: bind the team service to %s (aicrew hub add --cred-dir); it needs a release that reads %s, and an older one refuses this directory for the missing per-operation files\n", req.dir, provisionFile)
	}
	return nil
}

// sameOperationSet reports whether two lists name the same operations.
func sameOperationSet(a, b []string) bool {
	return len(a) == len(b) && !slices.ContainsFunc(a, func(op string) bool { return !slices.Contains(b, op) })
}

// fullOperations lists the operations that already have two active
// credentials of this peer, in provisionOperations order.
func fullOperations(creds []identityCred, now time.Time) []string {
	var full []string
	for _, op := range provisionOperations {
		n := 0
		for _, cr := range creds {
			if cr.state(now) == "active" && slices.Contains(cr.ops(), op) {
				n++
			}
		}
		if n >= 2 {
			full = append(full, op)
		}
	}
	return full
}

// revokeHint lists the active credentials that fill the full operations,
// each with its revoke command, so the operator can free one slot.
func (c *identityClient) revokeHint(service string, creds []identityCred, full []string, now time.Time) string {
	var b strings.Builder
	b.WriteString("revoke one credential of each of these operations that nothing holds, then run this again:")
	for _, cr := range creds {
		if cr.state(now) != "active" || !slices.ContainsFunc(cr.ops(), func(op string) bool { return slices.Contains(full, op) }) {
			continue
		}
		fmt.Fprintf(&b, "\n  %s  %s  created %s\n    %s", cr.ID, cr.opsText(), cr.CreatedAt.Format(time.RFC3339), c.command("cred", "revoke", "--peer", service, "--credential", cr.ID))
	}
	return b.String()
}

// provisionLstat is os.Lstat for every file peer provision inspects; a test
// replaces it to make one inspection fail.
var provisionLstat = os.Lstat

// readHubIDFile reads the hub ID file: present reports whether it exists,
// and held is its trimmed content, so an empty or whitespace-only file
// holds nothing. The check and the write share this one definition.
func readHubIDFile(path string) (held string, present bool, err error) {
	fi, err := provisionLstat(path)
	switch {
	case os.IsNotExist(err):
		return "", false, nil
	case err != nil:
		return "", false, fmt.Errorf("%s cannot be inspected (%v)", path, err)
	case !fi.Mode().IsRegular():
		return "", false, fmt.Errorf("%s is not a regular file", path)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "", false, fmt.Errorf("%s cannot be read (%v)", path, err)
	}
	return strings.TrimSpace(string(b)), true, nil
}

// checkHubIDFile reports whether the hub ID file already holds this hub's
// ID, so it is kept. A missing file, or one that holds nothing, is written
// at the end. One holding another ID, or any ID while the hub has no peer
// to confirm it against, is refused.
func checkHubIDFile(path, knownHub string) (bool, error) {
	held, _, err := readHubIDFile(path)
	switch {
	case err != nil:
		return false, fmt.Errorf("%v; nothing changed", err)
	case held == "":
		return false, nil
	case knownHub == "":
		return false, fmt.Errorf("%s holds hub ID %s, but this hub has no identity peer to confirm its ID against; move the file away first; nothing changed", path, held)
	case held != knownHub:
		return false, fmt.Errorf("%s holds hub ID %s, but this hub's ID is %s: the directory belongs to another hub; nothing changed", path, held, knownHub)
	}
	return true, nil
}

// writeHubIDFile writes the hub ID as one line into an owner-only file,
// replacing one that holds nothing.
func writeHubIDFile(path, hub string) error {
	held, present, err := readHubIDFile(path)
	switch {
	case err != nil:
		return err
	case held != "":
		return fmt.Errorf("%s holds hub ID %s and is never overwritten", path, held)
	case present:
		if err := os.Remove(path); err != nil {
			return fmt.Errorf("the empty %s cannot be replaced (%v)", path, err)
		}
	}
	f, err := privatefile.Create(path)
	if err != nil {
		return fmt.Errorf("%s cannot be created (%v)", path, err)
	}
	_, werr := f.WriteString(hub + "\n")
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		os.Remove(path)
		return fmt.Errorf("%s cannot be written (%v)", path, werr)
	}
	return nil
}

// sameEndpoint compares a registered endpoint with a flag value the way the
// hub stores it (url.URL.String of the parsed value).
func sameEndpoint(registered, given string) bool {
	u, err := url.Parse(given)
	return err == nil && u.String() == registered
}
