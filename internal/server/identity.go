package server

// identity.v1 HTTP wire (docs/DESIGN-AIFORGE-IDENTITY-WIRE.md) over the
// access-store proof ledger. Every route here requires TLS terminated by this
// hub (r.TLS): plain HTTP and the unix socket are refused, and forwarded
// headers never count. None of these routes is an MCP tool: a proof receipt
// is a secret that must never enter a model-visible tool result, transcript
// or log. Introspection and team mode live in teamcontext.go.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"aimem/internal/access"
	"aimem/internal/msgstore"
	"aimem/internal/uuidv7"
)

const identityVersionHeader = "X-Aimem-Identity-Version"

// identityWait bounds how long a proof or redemption waits for the store; an
// identical in-flight request that is still running past it gets the
// retryable request_in_progress and nothing is applied. identityWait is
// a var only so that TestMain can raise it; the contract is
// identityWaitContract.
const identityWaitContract = 5 * time.Second

var identityWait = identityWaitContract

// identityRefusal is the context contract's refusal envelope. It never
// carries a bearer, receipt or another actor's identity.
type identityRefusalBody struct {
	Code       string `json:"code"`
	Message    string `json:"message"`
	ActiveMode string `json:"active_mode,omitempty"`
	// DeniedAction and ActiveRole describe only the caller's own request:
	// the operation refused and, in team mode, its verified role (19f6).
	DeniedAction  string `json:"denied_action,omitempty"`
	ActiveRole    string `json:"active_role,omitempty"`
	Retryable     bool   `json:"retryable"`
	NextAction    string `json:"next_action"`
	CorrelationID string `json:"correlation_id"`
	// Detail is what was wrong with the caller's own input, on the
	// reservation codes that carry it (reservationDetailCodes).
	Detail string `json:"detail,omitempty"`
}

var identityRefusals = map[string]struct {
	status    int
	retryable bool
	message   string
	next      string
}{
	"invalid_request":            {400, false, "The request is malformed.", "Correct the request."},
	"unsupported_version":        {400, false, "This identity version is not supported.", "Use identity version 1."},
	"tls_required":               {403, false, "This route requires TLS terminated by the hub.", "Connect to the hub's TLS listener with certificate verification."},
	"invalid_credential":         {401, false, "The individual credential is missing, expired or revoked.", "Recover the individual credential through its authorized flow."},
	"peer_unauthenticated":       {401, false, "The peer credential is not valid.", "Operator checks the peer registration and credential."},
	"credential_scope_forbidden": {403, false, "This kind of credential is not accepted for this request.", "Use the installation's user-scoped individual credential."},
	"peer_unknown":               {403, false, "No such peer is registered for this hub.", "Verify the hub and aicrew service locators."},
	"peer_forbidden":             {403, false, "The peer credential does not permit this operation.", "Operator checks the peer's permitted operations."},
	"proof_invalid":              {403, false, "The proof receipt is not valid for this redemption.", "Obtain a new receipt, or begin a new challenge."},
	"credential_inactive":        {403, false, "The proven credential is no longer active.", "Recover the individual credential; do not link."},
	"idempotency_conflict":       {409, false, "This request key was used with different input.", "Investigate the changed input; never reuse the key for other input."},
	"rate_limited":               {429, true, "Too many requests were made with this credential.", "Wait, then request again."},
	"request_in_progress":        {503, true, "An identical request is still being processed.", "Retry later with the same key; nothing was applied."},
	"identity_unavailable":       {503, true, "Identity storage is unavailable.", "Retry later with the same key; nothing was applied."},
	"team_operation_unsupported": {403, false, "This operation is not available in team mode.", "Use the aicrew flow for this work; team mode does not serve this operation."},
	"context_unavailable":        {503, true, "The team context could not be verified with aicrew.", "Retry later; nothing was authorized or applied."},
	"context_stale":              {403, false, "The team session is no longer current.", "Revalidate the session through aicrew, and reconcile pending work before retrying."},
	"identity_mismatch":          {403, false, "The team session belongs to another identity.", "Stop and reconcile the configured identity; there is no automatic rebind."},
	"grant_denied":               {403, false, "The team has no current grant for this project.", "Request an authorized grant change for the team; do not switch credentials."},
	"role_forbidden":             {403, false, "The verified team role cannot perform this operation.", "Use the role's permitted aicrew flow."},
	"task_held":                  {409, false, "The task is under a reservation; triage is not available while it is held.", "Triage after the hold is released, or after the attempt is withdrawn; never edit a held task."},
	"team_name_taken":            {409, false, "Another team of this peer holds this name.", "Rename the team in aicrew, then register it again."},
	"profile_disabled":           {403, false, "The operator disabled this team's profile on the hub.", "The operator re-enables the profile on the hub; aicrewd does not."},
	"not_found":                  {404, false, "This peer has no team with this ID on the hub.", "Register the team with team.register, or check the team ID."},
	"invalid_cursor":             {400, false, "The board cursor is malformed or was issued to another peer.", "Read the feed with the cursor this hub last returned to this peer, or without one."},
	"cursor_ahead":               {409, false, "The board cursor is past this hub's board feed; the hub's state was restored or replaced.", "Reconcile the board by reading its tasks, then read the feed without a cursor."},
	"task_not_found":             {404, false, "No such task in a project granted to this peer's teams.", "Check the project and task ID against the board feed, and the team's grant on the hub."},
	// team.names (section 10.2 of docs/DESIGN-agent-messaging.md).
	"redemption_unknown": {403, false, "No redemption of this peer with this ID is inside the redemption window.", "Redeem the member's identity proof again, then ensure the name within 15 minutes."},
	"user_disabled":      {403, false, "The hub user the redemption proved is disabled.", "The operator re-enables the hub user; the peer does not."},
	"owner_mismatch":     {409, false, "The proof's user is not this name's owner.", "A name's owner never changes: prove the owner's identity, or the operator registers the name anew."},
	"name_taken":         {409, false, "The hub name is registered with another origin.", "Choose another label for the member, or the operator frees the name."},
	"name_invalid":       {400, false, "A hub name this request forms or names is not valid.", "Correct the label, the client, the role or the sender; a team name that cannot form a name is renamed in aicrew."},
	"name_disabled":      {403, false, "The hub name is disabled by the hub's administrator.", "The operator enables the name on the hub; the peer does not."},
	"name_inactive":      {409, false, "The hub name is disabled; a right is given only to an active name.", "Ensure the member's name, then give the right."},
	"name_not_found":     {404, false, "This peer has no hub name for this member.", "Ensure the member's name first."},
}

func (s *Server) identityRefuse(w http.ResponseWriter, code string) {
	s.identityRefuseWith(w, code, "", uuidv7.New())
}

// identityRefuseWith writes the envelope with a given active mode ("" omits
// it) and correlation ID, so an audited refusal and its answer share the ID.
func (s *Server) identityRefuseWith(w http.ResponseWriter, code, mode, correlationID string) {
	s.identityRefuseIn(w, code, mode, correlationID, refusalContext{})
}

// identityRefuseIn is identityRefuseWith with the refusal's context: the
// denied operation, the caller's role, and the next action they select.
func (s *Server) identityRefuseIn(w http.ResponseWriter, code, mode, correlationID string, rc refusalContext) {
	ref, ok := identityRefusals[code]
	if !ok {
		code, ref = "identity_unavailable", identityRefusals["identity_unavailable"]
	}
	next := ref.next
	if t, ok := teamNextActions[code]; ok && mode == "team" {
		next = t
	}
	s.log.Warn("identity request refused", "code", code, "correlation_id", correlationID)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(ref.status)
	message := ref.message
	if rc.Message != "" {
		message = rc.Message
	}
	json.NewEncoder(w).Encode(identityRefusalBody{Code: code, Message: message, ActiveMode: mode, DeniedAction: rc.Action,
		ActiveRole: rc.Role, Retryable: ref.retryable, NextAction: nextActionFor(code, rc, next), CorrelationID: correlationID})
}

// identityTLS reports whether the request arrived over TLS terminated by this
// hub. Headers such as X-Forwarded-Proto are deliberately ignored.
func identityTLS(r *http.Request) bool {
	return r.TLS != nil && r.TLS.HandshakeComplete
}

// identityWireMux holds exactly the peer-facing wire patterns, so the gate
// classifies a request by the same matching the route mux dispatches with,
// including its segment-by-segment unescaping: every spelling that reaches a
// wire handler (for example /v1/identity/%70roofs) is classified as that
// route.
var identityWireMux = func() *http.ServeMux {
	m := http.NewServeMux()
	for _, p := range []string{identityProofPattern, identityRedeemPattern, readReceiptByProofPattern, readReceiptByKeyPattern, readHoldPattern,
		teamRegisterPattern, teamReadAllPattern, teamReadOnePattern, teamRoleHoldersPattern, boardReadPattern, taskReadPattern, reviewFeedPattern, reviewTaskPattern,
		teamNameEnsurePattern, teamNameDisablePattern, teamNameAllowPattern, teamNameDisallowPattern} {
		m.HandleFunc(p, func(http.ResponseWriter, *http.Request) {})
	}
	return m
}()

const (
	identityProofPattern  = "POST /v1/identity/proofs"
	identityRedeemPattern = "POST /v1/identity/peers/{service_id}/redemptions"
	// Aicrew's read scope (task C6b; coordination wire §2).
	readReceiptByProofPattern = "GET /v1/identity/peers/{service_id}/reservation-receipts/{proof_digest}"
	readReceiptByKeyPattern   = "GET /v1/identity/peers/{service_id}/reservations/{task_id}/receipts/{operation}/{request_key_digest}"
	readHoldPattern           = "GET /v1/identity/peers/{service_id}/reservations/{task_id}"
	// aicrewd's team operations (DESIGN-AIFORGE-PILOT-1 §3).
	teamRegisterPattern = "PUT /v1/identity/peers/{service_id}/team-registrations/{team_id}"
	teamReadAllPattern  = "GET /v1/identity/peers/{service_id}/team-reads"
	teamReadOnePattern  = "GET /v1/identity/peers/{service_id}/team-reads/{team_id}"
	// aicrewd's board feed (aicrew's control-plane design, A0).
	boardReadPattern = "GET /v1/identity/peers/{service_id}/board-changes"
	// One task's text, which aicrew freezes on an attempt at the offer.
	taskReadPattern = "GET /v1/identity/peers/{service_id}/task-reads/{project}/{task_id}"
)

// identityWireRoute names the peer-facing wire route a request targets:
// "proof", "redeem", "read" (the three read-scope routes) or "" for any
// other request.
func identityWireRoute(r *http.Request) string {
	if !canonicalPath(r) {
		return ""
	}
	switch _, pattern := identityWireMux.Handler(r); pattern {
	case identityProofPattern:
		return "proof"
	case identityRedeemPattern:
		return "redeem"
	case readReceiptByProofPattern, readReceiptByKeyPattern, readHoldPattern:
		return "read"
	case teamRegisterPattern:
		return "team_register"
	case teamReadAllPattern, teamReadOnePattern, teamRoleHoldersPattern:
		return "team_read"
	case boardReadPattern:
		return "board_read"
	case taskReadPattern:
		return "task_read"
	case reviewFeedPattern, reviewTaskPattern:
		return "review_read"
	case teamNameEnsurePattern, teamNameDisablePattern, teamNameAllowPattern, teamNameDisallowPattern:
		return "team_names"
	}
	return ""
}

// gateAuthHook, when set by a test, sees each request just before the bearer
// gate authenticates it. It is nil in production.
var gateAuthHook func(*http.Request)

// identityUnauthenticated is the envelope code for a wire request whose bearer
// is missing, unknown, or not the kind of credential the route requires.
var identityUnauthenticated = map[string]string{"proof": "invalid_credential", "redeem": "peer_unauthenticated", "read": "peer_unauthenticated",
	"team_register": "peer_unauthenticated", "team_read": "peer_unauthenticated", "board_read": "peer_unauthenticated", "task_read": "peer_unauthenticated", "review_read": "peer_unauthenticated",
	"team_names": "peer_unauthenticated"}

// peerWireOperations is the whole surface of a peer credential: the operation
// each peer wire route needs. A credential reaches a route only when that
// operation is on its list; the handler then checks that the path names the
// credential's own peer.
var peerWireOperations = map[string]string{"redeem": access.PeerOperationRedeem, "read": access.PeerOperationReservationRead,
	"team_register": access.PeerOperationTeamRegister, "team_read": access.PeerOperationTeamRead,
	"board_read": access.PeerOperationBoardRead, "task_read": access.PeerOperationTaskRead,
	"review_read": access.PeerOperationReviewRead, "team_names": access.PeerOperationTeamNames}

// peerRouteOperation names the operation the request's peer route needs, or
// "" for any other request.
func peerRouteOperation(r *http.Request) string {
	return peerWireOperations[identityWireRoute(r)]
}

func peerRouteAllowed(r *http.Request, p access.PeerIdentity) bool {
	op := peerRouteOperation(r)
	return op != "" && p.Permits(op)
}

// peerReadKey is the read limiter's key: one budget per credential and
// operation, so one credential listing several reads gets each read the
// budget a credential of that read alone has.
func peerReadKey(r *http.Request, p access.PeerIdentity) string {
	return p.CredentialID + " " + peerRouteOperation(r)
}

// identityStoreError maps a ledger error to its stable refusal code. A store
// that stayed busy past identityWait is an in-flight retry.
func identityStoreError(err error) string {
	switch {
	case errors.Is(err, access.ErrDenied):
		return "invalid_credential"
	case errors.Is(err, access.ErrCredentialScope):
		return "credential_scope_forbidden"
	case errors.Is(err, access.ErrPeerUnknown):
		return "peer_unknown"
	case errors.Is(err, access.ErrPeerUnauthenticated):
		return "peer_unauthenticated"
	case errors.Is(err, access.ErrPeerForbidden):
		return "peer_forbidden"
	case errors.Is(err, access.ErrTeamNameTaken):
		return "team_name_taken"
	case errors.Is(err, access.ErrTeamProfileDisabled):
		return "profile_disabled"
	case errors.Is(err, access.ErrProofInvalid):
		return "proof_invalid"
	case errors.Is(err, access.ErrCredentialInactive):
		return "credential_inactive"
	case errors.Is(err, access.ErrIdempotencyConflict):
		return "idempotency_conflict"
	case errors.Is(err, access.ErrRateLimited):
		return "rate_limited"
	case errors.Is(err, access.ErrInvalidRequest):
		return "invalid_request"
	case errors.Is(err, context.DeadlineExceeded),
		strings.Contains(err.Error(), "SQLITE_BUSY") || strings.Contains(err.Error(), "database is locked"):
		return "request_in_progress"
	}
	return "identity_unavailable"
}

func decodeIdentity(r *http.Request, w http.ResponseWriter, v any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16*1024))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return false
	}
	return dec.Decode(&struct{}{}) == io.EOF
}

// identityWireGate applies the checks shared by the two identity.v1 wire
// routes: TLS, then the protocol version.
func (s *Server) identityWireGate(w http.ResponseWriter, r *http.Request) bool {
	if !identityTLS(r) {
		s.identityRefuse(w, "tls_required")
		return false
	}
	if r.Header.Get(identityVersionHeader) != "1" {
		s.identityRefuse(w, "unsupported_version")
		return false
	}
	return true
}

func (s *Server) identityProof(w http.ResponseWriter, r *http.Request) {
	if !s.identityWireGate(w, r) {
		return
	}
	id, ok := IdentityFrom(r.Context())
	if !ok || id.Role != "user" {
		s.identityRefuse(w, "credential_scope_forbidden")
		return
	}
	var req struct {
		PeerServiceID string `json:"peer_service_id"`
		HubID         string `json:"hub_id"`
		ChallengeID   string `json:"challenge_id"`
	}
	if !decodeIdentity(r, w, &req) {
		s.identityRefuse(w, "invalid_request")
		return
	}
	db, err := s.openAccess(false)
	if err != nil {
		s.identityRefuse(w, "identity_unavailable")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), identityWait)
	defer cancel()
	rec, err := db.IssueProof(ctx, id.UserID, id.TokenID, access.ProofRequest{PeerServiceID: req.PeerServiceID, HubID: req.HubID, ChallengeID: req.ChallengeID})
	if err != nil {
		s.identityRefuse(w, identityStoreError(err))
		return
	}
	type binding struct {
		HubID         string `json:"hub_id"`
		PeerServiceID string `json:"peer_service_id"`
		ChallengeID   string `json:"challenge_id"`
		UserID        string `json:"user_id"`
		TokenID       string `json:"token_id"`
	}
	w.Header().Set("Cache-Control", "no-store")
	s.ok(w, struct {
		Receipt   string    `json:"receipt"`
		ReceiptID string    `json:"receipt_id"`
		ExpiresAt time.Time `json:"expires_at"`
		Binding   binding   `json:"binding"`
	}{rec.Receipt, rec.ID, rec.ExpiresAt, binding{rec.HubID, rec.PeerServiceID, rec.ChallengeID, rec.UserID, rec.TokenID}})
}

func (s *Server) identityRedeem(w http.ResponseWriter, r *http.Request) {
	if !s.identityWireGate(w, r) {
		return
	}
	id, ok := IdentityFrom(r.Context())
	if !ok || id.Role != "peer" {
		s.identityRefuse(w, "peer_unauthenticated")
		return
	}
	if r.PathValue("service_id") != id.Peer.ServiceID {
		s.identityRefuse(w, "peer_forbidden")
		return
	}
	var req struct {
		HubID       string `json:"hub_id"`
		ChallengeID string `json:"challenge_id"`
		Receipt     string `json:"receipt"`
	}
	if !decodeIdentity(r, w, &req) {
		s.identityRefuse(w, "invalid_request")
		return
	}
	db, err := s.openAccess(false)
	if err != nil {
		s.identityRefuse(w, "identity_unavailable")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), identityWait)
	defer cancel()
	red, err := db.RedeemProof(ctx, id.Peer, access.RedeemRequest{HubID: req.HubID, ChallengeID: req.ChallengeID,
		Receipt: req.Receipt, RequestKey: r.Header.Get("Idempotency-Key")})
	if err != nil {
		s.identityRefuse(w, identityStoreError(err))
		return
	}
	type verified struct {
		HubID   string `json:"hub_id"`
		UserID  string `json:"user_id"`
		TokenID string `json:"token_id"`
	}
	w.Header().Set("Cache-Control", "no-store")
	s.ok(w, struct {
		RedemptionID  string    `json:"redemption_id"`
		RequestKey    string    `json:"request_key"`
		Replayed      bool      `json:"replayed"`
		PeerServiceID string    `json:"peer_service_id"`
		ChallengeID   string    `json:"challenge_id"`
		Identity      verified  `json:"identity"`
		TokenState    string    `json:"token_state"`
		RedeemedAt    time.Time `json:"redeemed_at"`
	}{red.ID, red.RequestKey, red.Replayed, red.PeerServiceID, red.ChallengeID, verified{red.HubID, red.UserID, red.TokenID}, "active", red.RedeemedAt})
}

// Peer management is hub-admin only (the route table marks it Admin) and,
// like the wire, requires TLS terminated by this hub.

type peerView struct {
	ServiceID string `json:"service_id"`
	HubID     string `json:"hub_id"`
	Operation string `json:"operation"`
	Endpoint  string `json:"introspection_endpoint"`
	TLSTrust  struct {
		Mode  string `json:"mode"`
		Value string `json:"value"`
	} `json:"tls_trust"`
	Disabled      bool `json:"disabled"`
	Introspection bool `json:"introspection_operational"`
}

type peerCredentialView struct {
	ID         string   `json:"id"`
	ServiceID  string   `json:"service_id"`
	Operations []string `json:"operations"`
	// Operation is the list's one name, or "" for a longer list; it stays
	// for one release, for an older CLI reading this hub.
	Operation string    `json:"operation"`
	CreatedAt time.Time `json:"created_at"`
	ExpiresAt time.Time `json:"expires_at"`
	Revoked   bool      `json:"revoked"`
}

func toPeerView(p access.IdentityPeer) peerView {
	v := peerView{ServiceID: p.ServiceID, HubID: p.HubID, Operation: "identity.redeem", Endpoint: p.Endpoint, Disabled: p.Disabled}
	v.TLSTrust.Mode, v.TLSTrust.Value = p.TLSMode, p.TLSValue
	return v
}

func toCredentialView(c access.PeerCredential) peerCredentialView {
	v := peerCredentialView{ID: c.ID, ServiceID: c.ServiceID, Operations: c.Operations, CreatedAt: c.CreatedAt, ExpiresAt: c.ExpiresAt, Revoked: c.Revoked}
	if len(c.Operations) == 1 {
		v.Operation = c.Operations[0]
	}
	return v
}

// peerAdminStore applies the admin routes' TLS rule and opens the store,
// creating it if the hub has never enabled ordinary credentials.
func (s *Server) peerAdminStore(w http.ResponseWriter, r *http.Request) (*access.Store, bool) {
	if !identityTLS(r) {
		s.identityRefuse(w, "tls_required")
		return nil, false
	}
	db, err := s.openAccess(true)
	if err != nil {
		s.fail(w, http.StatusServiceUnavailable, fmt.Errorf("access store unavailable"))
		return nil, false
	}
	return db, true
}

func (s *Server) listIdentityPeers(w http.ResponseWriter, r *http.Request) {
	db, ok := s.peerAdminStore(w, r)
	if !ok {
		return
	}
	peers, err := s.introspectionPeers(db)
	if err != nil {
		s.fail(w, http.StatusInternalServerError, fmt.Errorf("cannot list identity peers"))
		return
	}
	out := []peerView{}
	for _, p := range peers {
		out = append(out, p.view())
	}
	s.ok(w, map[string]any{"peers": out})
}

func (s *Server) registerIdentityPeer(w http.ResponseWriter, r *http.Request) {
	db, ok := s.peerAdminStore(w, r)
	if !ok {
		return
	}
	var req struct {
		ServiceID string `json:"service_id"`
		Endpoint  string `json:"introspection_endpoint"`
		TLSTrust  struct {
			Mode  string `json:"mode"`
			Value string `json:"value"`
		} `json:"tls_trust"`
	}
	if !decodeIdentity(r, w, &req) {
		s.fail(w, http.StatusBadRequest, fmt.Errorf("invalid peer registration"))
		return
	}
	hub, err := db.HubID()
	if err != nil {
		s.fail(w, http.StatusServiceUnavailable, fmt.Errorf("hub identity unavailable"))
		return
	}
	p := access.IdentityPeer{ServiceID: req.ServiceID, HubID: hub, Endpoint: req.Endpoint, TLSMode: req.TLSTrust.Mode, TLSValue: req.TLSTrust.Value}
	if err := db.RegisterIdentityPeer(accessActor(r), p); err != nil {
		s.fail(w, http.StatusBadRequest, err)
		return
	}
	peers, err := s.introspectionPeers(db)
	if err != nil {
		s.fail(w, http.StatusInternalServerError, fmt.Errorf("cannot read identity peer"))
		return
	}
	got, found := findPeer(peers, req.ServiceID)
	if !found {
		s.fail(w, http.StatusInternalServerError, fmt.Errorf("registered peer not found"))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(got.view())
}

func (s *Server) updateIdentityPeer(w http.ResponseWriter, r *http.Request) {
	db, ok := s.peerAdminStore(w, r)
	if !ok {
		return
	}
	var req struct {
		Disabled *bool `json:"disabled"`
	}
	if !decodeIdentity(r, w, &req) || req.Disabled == nil {
		s.fail(w, http.StatusBadRequest, fmt.Errorf("body must be {\"disabled\": true|false}"))
		return
	}
	if err := db.SetIdentityPeerDisabled(accessActor(r), r.PathValue("service_id"), *req.Disabled); err != nil {
		s.fail(w, http.StatusBadRequest, err)
		return
	}
	s.ok(w, map[string]bool{"ok": true})
}

// retireIdentityPeer removes a disabled peer's state so its name and teams
// can be registered again; an enabled peer is refused.
func (s *Server) retireIdentityPeer(w http.ResponseWriter, r *http.Request) {
	db, ok := s.peerAdminStore(w, r)
	if !ok {
		return
	}
	service := r.PathValue("service_id")
	// The peer's hub names are retired first, in the store of hub names: a stop
	// between the two stores leaves them disabled and of a retired origin
	// while the peer stands, and a repeated retirement completes it.
	names := 0
	err := db.PeerRetirable(service)
	if err == nil {
		var hub *msgstore.Store
		var ok bool
		if hub, ok = s.hubNameStore(w, false); !ok {
			return
		}
		if hub != nil {
			if names, err = hub.HubRetireOrigin(service, msgstore.HubActor{Admin: true, Label: accessActor(r)}); err != nil {
				s.log.Error("retire the peer's hub names", "service", service, "err", err)
				s.fail(w, http.StatusInternalServerError, fmt.Errorf("cannot retire identity peer"))
				return
			}
		}
	}
	var retired access.PeerRetirement
	if err == nil {
		retired, err = db.RetireIdentityPeer(accessActor(r), service)
	}
	switch {
	case errors.Is(err, access.ErrPeerUnknown):
		s.fail(w, http.StatusNotFound, fmt.Errorf("unknown identity peer"))
		return
	case errors.Is(err, access.ErrPeerEnabled):
		s.fail(w, http.StatusConflict, err)
		return
	case err != nil:
		s.fail(w, http.StatusInternalServerError, fmt.Errorf("cannot retire identity peer"))
		return
	}
	s.ok(w, map[string]any{"service_id": service, "retired": retired, "names_retired": names})
}

func (s *Server) listPeerCredentials(w http.ResponseWriter, r *http.Request) {
	db, ok := s.peerAdminStore(w, r)
	if !ok {
		return
	}
	creds, err := db.ListPeerCredentials(r.PathValue("service_id"))
	if err != nil {
		s.fail(w, http.StatusInternalServerError, fmt.Errorf("cannot list peer credentials"))
		return
	}
	out := []peerCredentialView{}
	for _, c := range creds {
		out = append(out, toCredentialView(c))
	}
	s.ok(w, map[string]any{"credentials": out})
}

// issuePeerCredential returns the bearer exactly once. A lost response is
// recovered by listing, revoking the unconfirmed credential and reissuing.
func (s *Server) issuePeerCredential(w http.ResponseWriter, r *http.Request) {
	db, ok := s.peerAdminStore(w, r)
	if !ok {
		return
	}
	var req struct {
		ExpiresAt time.Time `json:"expires_at"`
		// Operations is the credential's list; Operation, the older form, a
		// list of one. An empty Operation is as absent, as it was before
		// this change, so both given means both with a value. Neither
		// given: identity.redeem as before C6b.
		Operations []string `json:"operations"`
		Operation  string   `json:"operation"`
	}
	if !decodeIdentity(r, w, &req) {
		s.fail(w, http.StatusBadRequest, fmt.Errorf("body must be {\"expires_at\": RFC 3339 time, \"operations\": a list of %s}", strings.Join(access.PeerOperations, ", ")))
		return
	}
	ops := req.Operations
	switch {
	case req.Operations != nil && req.Operation != "":
		s.fail(w, http.StatusBadRequest, fmt.Errorf("operations and operation both carry a value; give one of them (an empty operation or a null operations is as absent)"))
		return
	case req.Operations == nil && req.Operation != "":
		ops = []string{req.Operation}
	case req.Operations == nil:
		ops = []string{access.PeerOperationRedeem}
	}
	cred, secret, err := db.IssuePeerCredential(accessActor(r), r.PathValue("service_id"), ops, req.ExpiresAt)
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, access.ErrPeerCredentialLimit) {
			status = http.StatusConflict
		}
		s.fail(w, status, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(struct {
		Credential peerCredentialView `json:"credential"`
		Secret     string             `json:"secret"`
	}{toCredentialView(cred), secret})
}

// setPeerCredentialOperations replaces an active credential's list; the
// secret is unchanged, so nothing changes where the peer keeps it.
func (s *Server) setPeerCredentialOperations(w http.ResponseWriter, r *http.Request) {
	db, ok := s.peerAdminStore(w, r)
	if !ok {
		return
	}
	var req struct {
		Operations []string `json:"operations"`
	}
	if !decodeIdentity(r, w, &req) {
		s.fail(w, http.StatusBadRequest, fmt.Errorf("body must be {\"operations\": a list of %s}", strings.Join(access.PeerOperations, ", ")))
		return
	}
	before, after, err := db.SetPeerCredentialOperations(accessActor(r), r.PathValue("service_id"), r.PathValue("credential_id"), req.Operations)
	switch {
	case errors.Is(err, access.ErrPeerCredentialUnknown):
		s.fail(w, http.StatusNotFound, err)
		return
	case errors.Is(err, access.ErrPeerCredentialLimit):
		s.fail(w, http.StatusConflict, err)
		return
	case errors.Is(err, access.ErrInvalidRequest), errors.Is(err, access.ErrPeerDisabled):
		s.fail(w, http.StatusBadRequest, err)
		return
	case err != nil:
		s.fail(w, http.StatusInternalServerError, fmt.Errorf("cannot change the peer credential's operations"))
		return
	}
	s.ok(w, map[string]any{"id": r.PathValue("credential_id"), "operations_before": before, "operations": after})
}

func (s *Server) revokePeerCredential(w http.ResponseWriter, r *http.Request) {
	db, ok := s.peerAdminStore(w, r)
	if !ok {
		return
	}
	if err := db.RevokePeerCredential(accessActor(r), r.PathValue("service_id"), r.PathValue("credential_id")); err != nil {
		s.fail(w, http.StatusNotFound, err)
		return
	}
	s.ok(w, map[string]bool{"ok": true})
}
