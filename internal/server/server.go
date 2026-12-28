// Package server exposes the store over a local HTTP API bound to a Unix
// socket. The API is deliberately small: append, list, timeline, latest,
// search, retention, health. No LLM in any write path; recall optionally
// embeds the query (read-side, best-effort) when this machine opts in.
package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"aimem/internal/access"
	"aimem/internal/curate"
	"aimem/internal/embed"
	"aimem/internal/introspect"
	"aimem/internal/isolation"
	"aimem/internal/llmrate"
	"aimem/internal/msgstore"
	"aimem/internal/schema"
	"aimem/internal/skills"
	"aimem/internal/store"
	"aimem/internal/textcheck"
)

// maxBodyBytes caps one ingestion request (all fields are further capped
// individually by the redaction layer).
const maxBodyBytes = 1 << 20

// Version is stamped by main so /v1/health (and the admin header) can
// show which binary is serving — indispensable when a browser tab may
// be running a stale copy of the GUI.
var Version = ""

// Server routes API requests onto a store registry.
type Server struct {
	// redeemLimits bound enrollment redemption per address and subcode.
	redeemLimits redeemLimits
	reg          *store.Registry
	log          *slog.Logger
	// emb is the embedding client queries are embedded with; nil means
	// semantic recall is off (BM25 only). The models PUT swaps it, so
	// every reader loads it through embedder().
	emb      atomic.Pointer[embed.Client]
	embModel atomic.Pointer[string] // the configured model name behind emb, for the reason it is off
	// modelsMu serializes the models PUT (env file rewrite and client
	// swap as one step) with the embeddings drop, so a save can neither
	// interleave with another save nor make a key live mid-drop.
	modelsMu     sync.Mutex
	ring         *LogRing // nil = no admin Log tab data
	accessMu     sync.Mutex
	accessDB     *access.Store
	accessClosed bool
	// msgDB is the messages store (names.go), opened on first use by a
	// local-only route.
	// hub is the hub channel, which cmd/aimem gives (WithHubChannel).
	hub       HubChannel
	msgMu     sync.Mutex
	msgDB     *msgstore.Store
	msgClosed bool
	// hubDB is the hub's store of hub names (hubnames.go), messages/hub.db,
	// opened on first use by a hub names route; a read on a root without
	// the file creates nothing.
	hubMu     sync.Mutex
	hubDB     *msgstore.Store
	hubClosed bool
	// waits tells the open wake requests that something changed or that
	// the service stops (wake.go).
	waits        waitBoard
	hubWaits     hubWaits    // as the hub: the open wait of each hub name
	hubHeld      hubWaits    // as a session's machine: the open wait of each session for its hub name
	hubAsks      hubAskBoard // the same machine's asking at the hub
	turns        turnBoard
	refused      msgstore.RefusedCalls // send and find of a local name, refused since its holder was last told
	muxOnce      sync.Once
	mux          http.Handler // route-table handler for in-process task dispatch
	ordOnce      sync.Once
	ord          *http.ServeMux // ordinary-token allow-list, built from ordinaryRoutes
	pubOnce      sync.Once
	pub          map[string]http.HandlerFunc // publicGETs, built once
	introspect   *introspect.Client          // aicrew introspection (teamcontext.go)
	budget       budgetView                  // the hub's curation budget, for health (curationhealth.go)
	readOnce     sync.Once
	readLimit    *readScopeLimiter // aicrew's read scope, per credential (reservation_readscope.go)
	actionOnce   sync.Once
	actionMux    *http.ServeMux // names a refused request's route (refusal_actions.go)
	skillsOnce   sync.Once
	skillsSt     *skills.Store // the hub-wide skills store under the state root (skills.go)
	judge        textJudge     // the readability check's second stage; nil = the filter alone (textcheck.go)
	textCheck    *textcheck.Judge
	textCheckWhy string // why the second stage is off
	textOff      bool   // AIMEM_TEXT_CHECK=off: task text is stored unchecked
}

// embedder is the embedding client in effect now; nil when semantic
// recall is off.
func (s *Server) embedder() *embed.Client { return s.emb.Load() }

// setEmbedModel resolves model and makes it the client queries use.
func (s *Server) setEmbedModel(model string) {
	s.embModel.Store(&model)
	s.emb.Store(embed.ForModel(s.reg.Root(), model))
}

func New(reg *store.Registry, log *slog.Logger) *Server {
	s := &Server{reg: reg, log: log, introspect: newIntrospectionClient()}
	s.budget.ctx, s.budget.stop = context.WithCancel(context.Background())
	s.budget.now = time.Now
	s.budget.wait = func() <-chan time.Time { return time.After(budgetWait) }
	s.budget.compute = func(ctx context.Context) curate.Use { return curate.GlobalUse(ctx, reg, time.Now()) }
	s.setEmbedModel(os.Getenv("AIMEM_EMBED_MODEL"))
	// Semantic recall degrading to BM25 must never be silent: an
	// embedding model that is configured but cannot resolve is a
	// misconfiguration, and this line is the only place it would show.
	if s.embedder() == nil && os.Getenv("AIMEM_EMBED_MODEL") != "" {
		log.Warn("semantic recall off", "why", embed.Why(reg.Root()))
	}
	s.setupTextCheck()
	return s
}

// WithLogRing exposes ring on /v1/logs for the admin GUI's Log tab.
func (s *Server) WithLogRing(ring *LogRing) *Server { s.ring = ring; return s }

// SocketPath returns the canonical socket location: AIMEM_SOCKET when set;
// otherwise, when the state root was named explicitly (AIMEM_STATE_DIR), the
// socket inside it, so several installations under one OS user each have
// their own service; otherwise XDG_RUNTIME_DIR, then the default root.
// Unix socket paths are limited to about 104 bytes: a deep explicit root
// needs AIMEM_SOCKET, and the listener says so (ListenAndServe).
//
// In a test binary the result must lie in the temporary directory, or it
// panics (package isolation): an inherited AIMEM_SOCKET or the real
// XDG_RUNTIME_DIR would otherwise connect a test to the developer's service.
func SocketPath(root string) string {
	p := socketPath(root)
	isolation.Require("local socket", p, "set AIMEM_STATE_DIR or AIMEM_SOCKET to a t.TempDir() path")
	return p
}

func socketPath(root string) string {
	if v := os.Getenv("AIMEM_SOCKET"); v != "" {
		return v
	}
	if os.Getenv("AIMEM_STATE_DIR") != "" {
		return filepath.Join(root, "aimem.sock")
	}
	if rd := os.Getenv("XDG_RUNTIME_DIR"); rd != "" {
		return filepath.Join(rd, "aimem.sock")
	}
	return filepath.Join(root, "aimem.sock")
}

// ClientSocketPath is where a client dials the service: SocketPath, except
// for a client started with none of AIMEM_SOCKET, AIMEM_STATE_DIR and
// XDG_RUNTIME_DIR (Codex starts its MCP servers with six variables only)
// while nothing is at <root>/aimem.sock. Then, on Linux, the socket of the
// account's systemd user unit in /run/user/<uid> is used when it is there
// and the account's own. Every case that resolved before resolves the same,
// and the listener never moves (it keeps SocketPath).
func ClientSocketPath(root string) string {
	p := clientSocketPath(root)
	isolation.Require("local socket", p, "set AIMEM_STATE_DIR or AIMEM_SOCKET to a t.TempDir() path")
	return p
}

func clientSocketPath(root string) string {
	p := socketPath(root)
	if os.Getenv("AIMEM_SOCKET") != "" || os.Getenv("AIMEM_STATE_DIR") != "" || os.Getenv("XDG_RUNTIME_DIR") != "" {
		return p
	}
	// Anything at the root, or an error other than its absence, keeps
	// the root as before.
	if _, err := os.Lstat(p); !errors.Is(err, fs.ErrNotExist) {
		return p
	}
	if rs := accountRuntimeSocket(); rs != "" {
		return rs
	}
	return p
}

// maxSocketPath is the longest Unix socket path every supported platform
// accepts (sun_path is 104 bytes on macOS and BSD, 108 on Linux, NUL
// included).
const maxSocketPath = 103

// SentinelPath is the clean-shutdown marker location for a state root.
func SentinelPath(root string) string { return filepath.Join(root, "clean-shutdown") }

// Route is one entry of the API surface. The table is the single
// source of truth: the mux is built from it, admin-only gating hangs
// off it, and the OpenAPI parity test walks it — so a route cannot
// exist without appearing in the spec, or carry the wrong gate.
type Route struct {
	Method  string
	Pattern string // net/http mux pattern; "/{$}" is the root page
	handler http.HandlerFunc
	Admin   bool // admin-only over the authenticated TCP listener
}

// Ordinary reports whether an ordinary (scoped user) token may reach the
// route: exactly the patterns in ordinaryRoutes (tasks.go).
func (rt Route) Ordinary() bool { return ordinaryRoutes[rt.Method+" "+rt.Pattern] }

// Routes enumerates the complete HTTP surface. Admin marks operator
// actions (config, destructive project ops, logs); everything else is
// available to writer tokens. The unauthenticated pages are exempted
// from auth in authWrapper via publicGETs, not here.
func (s *Server) Routes() []Route {
	return append(append(append(s.baseRoutes(), s.hubNameRoutes()...), s.hubMessageRoutes()...), s.hubRightRoutes()...)
}

// baseRoutes is the route table before the hub's registry of hub names.
func (s *Server) baseRoutes() []Route {
	return []Route{
		{"GET", "/v1/access", s.getAccess, true},
		{"GET", "/v1/access/audit", s.getAccessAudit, true},
		{"DELETE", "/v1/access/grants/{instance}/{kind}/{id}", s.removeAccessGrant, true},
		{"GET", "/v1/access/identity", s.accessIdentity, false},
		{"POST", "/v1/access/users", s.createAccessUser, true},
		{"PUT", "/v1/access/users/{id}", s.updateAccessUser, true},
		{"PUT", "/v1/access/users/{id}/role-taking", s.setRoleTaking, true},
		{"GET", "/v1/access/roles", s.ownRoles, false},
		{"POST", "/v1/access/roles/takings", s.takeRole, false},
		{"DELETE", "/v1/access/roles/takings/{id}", s.endRoleTaking, false},
		{"POST", "/v1/access/groups", s.createAccessGroup, true},
		{"PUT", "/v1/access/groups/{g}/members/{u}", s.setAccessMember, true},
		{"DELETE", "/v1/access/groups/{g}/members/{u}", s.setAccessMember, true},
		{"PUT", "/v1/projects/{p}/access/{kind}/{id}", s.setAccessGrant, true},
		{"DELETE", "/v1/projects/{p}/access/{kind}/{id}", s.setAccessGrant, true},
		{"POST", "/v1/access/tokens", s.issueAccessToken, true},
		{"DELETE", "/v1/access/tokens/{id}", s.revokeAccessToken, true},
		{"POST", strings.TrimPrefix(identityProofPattern, "POST "), s.identityProof, false},
		{"POST", strings.TrimPrefix(identityRedeemPattern, "POST "), s.identityRedeem, false},
		{"GET", strings.TrimPrefix(readReceiptByProofPattern, "GET "), s.readReceiptByProof, false},
		{"GET", strings.TrimPrefix(readReceiptByKeyPattern, "GET "), s.readReceiptByKey, false},
		{"GET", strings.TrimPrefix(readHoldPattern, "GET "), s.readHold, false},
		{"PUT", strings.TrimPrefix(teamRegisterPattern, "PUT "), s.registerTeam, false},
		{"GET", strings.TrimPrefix(teamReadAllPattern, "GET "), s.readTeams, false},
		{"GET", strings.TrimPrefix(teamReadOnePattern, "GET "), s.readTeams, false},
		{"GET", strings.TrimPrefix(teamRoleHoldersPattern, "GET "), s.readTeamRoleHolders, false},
		{"GET", strings.TrimPrefix(boardReadPattern, "GET "), s.readBoard, false},
		{"GET", strings.TrimPrefix(taskReadPattern, "GET "), s.readTaskText, false},
		{"GET", strings.TrimPrefix(reviewFeedPattern, "GET "), s.readReviewFeed, false},
		{"GET", strings.TrimPrefix(reviewTaskPattern, "GET "), s.readReviewTask, false},
		{"PUT", strings.TrimPrefix(teamNameEnsurePattern, "PUT "), s.ensureTeamName, false},
		{"POST", strings.TrimPrefix(teamNameDisablePattern, "POST "), s.disableTeamName, false},
		{"PUT", strings.TrimPrefix(teamNameAllowPattern, "PUT "), s.allowTeamName, false},
		{"DELETE", strings.TrimPrefix(teamNameDisallowPattern, "DELETE "), s.disallowTeamName, false},
		{"GET", "/v1/identity/peers", s.listIdentityPeers, true},
		{"POST", "/v1/identity/peers", s.registerIdentityPeer, true},
		{"PUT", "/v1/identity/peers/{service_id}", s.updateIdentityPeer, true},
		{"POST", "/v1/identity/peers/{service_id}/retirement", s.retireIdentityPeer, true},
		{"GET", "/v1/identity/peers/{service_id}/credentials", s.listPeerCredentials, true},
		{"POST", "/v1/identity/peers/{service_id}/credentials", s.issuePeerCredential, true},
		{"PUT", "/v1/identity/peers/{service_id}/credentials/{credential_id}/operations", s.setPeerCredentialOperations, true},
		{"DELETE", "/v1/identity/peers/{service_id}/credentials/{credential_id}", s.revokePeerCredential, true},
		{"POST", "/v1/identity/peers/{service_id}/check", s.checkIdentityPeer, true},
		{"POST", "/v1/identity/enrollments", s.issueEnrollment, true},
		{"GET", "/v1/identity/enrollments", s.listEnrollments, true},
		{"POST", "/v1/identity/enrollments/{bundle_id}/revocation", s.revokeEnrollment, true},
		{"POST", "/v1/identity/enrollments/redemptions", s.redeemEnrollment, false},
		{"GET", "/v1/identity/peers/{service_id}/teams", s.listTeamProfiles, true},
		{"POST", "/v1/identity/peers/{service_id}/teams", s.createTeamProfile, true},
		{"PUT", "/v1/identity/peers/{service_id}/teams/{team_id}", s.updateTeamProfile, true},
		{"GET", "/v1/identity/peers/{service_id}/teams/{team_id}/grants", s.listTeamGrants, true},
		{"PUT", "/v1/identity/peers/{service_id}/teams/{team_id}/grants/{project}", s.grantTeamProject, true},
		{"DELETE", "/v1/identity/peers/{service_id}/teams/{team_id}/grants/{project}", s.revokeTeamProject, true},
		{"DELETE", "/v1/identity/peers/{service_id}/teams/{team_id}/grant-instances/{instance}", s.revokeTeamInstance, true},
		{"GET", "/v1/identity/peers/{service_id}/teams/{team_id}/roles", s.listTeamRoles, true},
		{"PUT", "/v1/identity/peers/{service_id}/teams/{team_id}/roles/{user_id}", s.setTeamRoles, true},
		{"DELETE", "/v1/identity/peers/{service_id}/teams/{team_id}/roles/{user_id}", s.setTeamRoles, true},
		{"POST", "/v1/projects/{p}/tasks/{task_id}/reservation/claim", s.reservationMutate(store.ReservationClaim), false},
		{"POST", "/v1/projects/{p}/tasks/{task_id}/reservation/transfer", s.reservationMutate(store.ReservationTransfer), false},
		{"POST", "/v1/projects/{p}/tasks/{task_id}/reservation/update", s.reservationMutate(store.ReservationUpdate), false},
		{"POST", "/v1/projects/{p}/tasks/{task_id}/reservation/release", s.reservationMutate(store.ReservationRelease), false},
		{"POST", "/v1/projects/{p}/tasks/{task_id}/reservation/finalize", s.reservationMutate(store.ReservationFinalize), false},
		{"GET", "/v1/projects/{p}/tasks/{task_id}/reservation", s.reservationStatusRoute, false},
		{"GET", "/v1/projects/{p}/tasks/{task_id}/reservation/receipts/{operation}/{request_key}", s.reservationReceiptRoute, false},
		{"POST", "/v1/admin/reservations/{task_id}/recovery/release", s.recoverRelease, true},
		{"POST", "/v1/admin/reservations/{task_id}/recovery/cancel", s.recoverCancel, true},
		{"GET", "/v1/admin/reservations/{task_id}/recovery", s.recoveryStatus, true},
		{"GET", "/v1/admin/comments/{id}", s.adminFindComment, true},
		{"POST", "/v1/admin/comments/{id}/change", s.adminChangeComment, true},
		{"GET", "/v1/admin/reviews/{rid}", s.adminFindReview, true},
		{"POST", "/v1/admin/reviews/{rid}/change", s.adminChangeReview, true},
		{"GET", "/v1/admin/reservations/{task_id}/recovery/receipts/{operation}/{request_key_digest}", s.recoveryReceipts, true},
		{"GET", "/v1/projects/{p}/tasks", s.listTasks, false},
		{"GET", "/v1/projects/{p}/tasks/counts", s.countTasks, false},
		{"POST", "/v1/projects/{p}/tasks", s.createTask, false},
		{"GET", "/v1/tasks/{id}", s.getTask, false},
		{"PUT", "/v1/tasks/{id}", s.updateTask, false},
		{"POST", "/v1/tasks/{id}/triage", s.triageTask, false},
		{"GET", "/v1/tasks/{id}/history", s.taskHistory, false},
		{"GET", "/v1/tasks/{id}/comments", s.listTaskComments, false},
		{"POST", "/v1/tasks/{id}/comments", s.addTaskComment, false},
		{"GET", "/v1/tasks/{id}/comments/{c}", s.getTaskComment, false},
		{"GET", "/v1/tasks/{id}/reviews", s.listTaskReviews, false},
		{"POST", "/v1/tasks/{id}/reviews", s.addTaskReview, false},
		{"GET", "/v1/tasks/{id}/reviews/{rid}", s.getTaskReview, false},
		{"PUT", "/v1/tasks/{id}/feature", s.setFeature, false},
		{"POST", "/v1/tasks/{id}/feature/tasks", s.confirmFeatureTask, false},
		{"GET", "/v1/projects/{p}/process", s.getProcessRef, false},
		{"GET", strings.TrimPrefix(processSetReadRoute, "GET "), s.getProcessSet, false},
		{"GET", strings.TrimPrefix(skillsIndexReadRoute, "GET "), s.getProjectSkills, false},
		{"GET", strings.TrimPrefix(skillsSetReadRoute, "GET "), s.getProjectSkillsSet, false},
		{"GET", "/v1/projects/{p}/repository", s.getRepository, false},
		{"GET", "/v1/projects/{p}/review-gates", s.getReviewGates, false},
		{"GET", "/v1/projects/{p}/epics", s.listEpics, false},
		{"POST", "/v1/projects/{p}/epics", s.createEpic, false},
		{"GET", "/v1/projects/{p}/epics/{e}", s.getEpic, false},
		{"PUT", "/v1/projects/{p}/epics/{e}", s.updateEpic, false},
		{"GET", "/v1/projects/{p}/epics/{e}/features", s.listFeatures, false},
		{"GET", "/v1/access/directory", s.accessDirectory, false},
		{"PUT", "/v1/projects/{p}/process", s.putProcessRef, true},
		{"GET", "/v1/processes", s.listProcesses, true},
		{"GET", "/v1/process-default", s.getProcessDefault, true},
		{"PUT", "/v1/process-default", s.putProcessDefault, true},
		{"DELETE", "/v1/process-default", s.deleteProcessDefault, true},
		{"GET", "/v1/process-default/set", s.getProcessDefaultSet, true},
		{"GET", "/v1/skills", s.getSkills, true},
		{"GET", "/v1/skills/{source}", s.getSkillsSet, true},
		{"PUT", "/v1/skills/{source}", s.putSkillsSet, true},
		{"PUT", "/v1/projects/{p}/repository", s.putRepository, true},
		{"PUT", "/v1/projects/{p}/review-gates", s.putReviewGates, true},
		{"GET", "/v1/projects/{p}/grants", s.getProjectGrants, true},
		{"GET", "/v1/projects/{p}/teams", s.listTeams, true},
		{"POST", "/v1/projects/{p}/teams", s.configureTeam, true},
		{"GET", "/v1/projects/{p}/teams/{team}", s.getTeam, true},
		{"PUT", "/v1/projects/{p}/teams/{team}", s.configureTeam, true},
		{"GET", "/v1/projects/{p}/teams/{team}/events", s.teamEvents, true},
		{"GET", "/v1/projects/{p}/teams/{team}/export", s.teamExport, true},
		{"POST", "/v1/projects/{p}/teams/{team}/join", s.joinTeam, false},
		{"GET", "/v1/projects/{p}/teams/{team}/members", s.teamMembers, false},
		{"GET", "/v1/projects/{p}/teams/mine", s.myTeams, false},
		{"POST", "/v1/projects/{p}/teams/{team}/heartbeat", s.changeTeamSession, false},
		{"POST", "/v1/projects/{p}/teams/{team}/resume", s.changeTeamSession, false},
		{"POST", "/v1/projects/{p}/teams/{team}/leave", s.changeTeamSession, false},
		{"POST", "/v1/projects/{p}/teams/{team}/profile", s.changeTeamSession, false},
		{"POST", "/v1/projects/{p}/teams/{team}/messages", s.sendTeamMessage, false},
		{"GET", "/v1/projects/{p}/teams/{team}/messages", s.teamMessages, false},
		{"GET", "/v1/projects/{p}/teams/{team}/inbox", s.teamMessages, false},
		{"POST", "/v1/projects/{p}/teams/{team}/ack", s.ackTeamMessages, false},
		{"POST", "/v1/projects/{p}/teams/{team}/assignments", s.offerTeamAssignment, false},
		{"GET", "/v1/projects/{p}/teams/{team}/assignments/{attempt}", s.getTeamAssignment, false},
		{"POST", "/v1/projects/{p}/teams/{team}/assignments/{attempt}/accept", s.changeTeamAssignment, false},
		{"POST", "/v1/projects/{p}/teams/{team}/assignments/{attempt}/decline", s.changeTeamAssignment, false},
		{"POST", "/v1/projects/{p}/teams/{team}/assignments/{attempt}/withdraw", s.changeTeamAssignment, false},
		{"GET", "/v1/projects/{p}/teams/{team}/assignments/reserved", s.reservedTeamAssignment, false},
		{"POST", "/v1/projects/{p}/teams/{team}/assignments/{attempt}/submit", s.changeTeamExecution, false},
		{"POST", "/v1/projects/{p}/teams/{team}/assignments/{attempt}/review", s.changeTeamExecution, false},
		{"POST", "/v1/projects/{p}/teams/{team}/assignments/{attempt}/block", s.changeTeamExecution, false},
		{"POST", "/v1/projects/{p}/teams/{team}/assignments/{attempt}/resume-work", s.changeTeamExecution, false},
		{"POST", "/v1/projects/{p}/teams/{team}/assignments/{attempt}/cancel", s.changeTeamExecution, false},
		{"POST", "/v1/projects/{p}/teams/{team}/assignments/{attempt}/stopped", s.changeTeamExecution, false},
		{"POST", "/v1/projects/{p}/teams/{team}/assignments/{attempt}/close-stop", s.changeTeamExecution, false},
		{"POST", "/v1/projects/{p}/teams/{team}/handoff", s.handoffTeamCoordinator, false},
		{"POST", "/v1/projects/{p}/teams/{team}/tasks/{task}/edit", s.changeManagedTask, false},
		{"POST", "/v1/projects/{p}/teams/{team}/tasks/{task}/finalize", s.changeManagedTask, false},
		{"POST", "/v1/projects/{p}/teams/{team}/assignments/{attempt}/recover", s.recoverTeamAssignment, true},
		{"POST", "/v1/projects/{p}/teams/{team}/tasks/{task}/unmanage", s.unmanageTask, true},
		{"POST", "/v1/projects/{p}/teams/{team}/sessions/{session}/rebind-token", s.rebindTeamSessionToken, true},
		{"GET", "/v1/health", s.health, false},
		{"POST", "/v1/events", s.append, false},
		{"GET", "/v1/projects", s.projects, false},
		{"GET", "/v1/projects/{p}/sessions", s.sessions, false},
		{"GET", "/v1/projects/{p}/sessions/{s}/timeline", s.timeline, false},
		{"GET", "/v1/projects/{p}/sessions/{s}/latest", s.latest, false},
		{"GET", "/v1/projects/{p}/search", s.search, false},
		{"POST", "/v1/projects/{p}/retention", s.retention, true},
		{"POST", "/v1/projects/{p}/memories", s.remember, false},
		{"GET", "/v1/projects/{p}/memories", s.memories, false},
		{"GET", "/v1/projects/{p}/memories/recall", s.recall, false},
		{"GET", "/v1/projects/{p}/memories/review", s.reviewQueue, false},
		{"POST", "/v1/projects/{p}/memories/{id}/confirm", s.confirmMemory, false},
		{"POST", "/v1/projects/{p}/memories/import", s.importMemory, false},
		{"POST", "/v1/projects/{p}/curate-runs/import", s.importCurateRun, false},
		{"POST", "/v1/projects/{p}/memories/{id}/forget", s.forget, false},
		{"POST", "/v1/projects/{p}/memories/{id}/supersede", s.supersede, false},
		{"POST", "/v1/projects/{p}/memories/{id}/pin", s.pin, false},
		{"POST", "/v1/projects/{p}/memories/{id}/link", s.link, false},
		{"POST", "/v1/projects/{p}/memories/{id}/tag", s.tag, false},
		{"POST", "/v1/projects/{p}/memories/{id}/untag", s.untag, false},
		{"GET", "/v1/projects/{p}/meta/{key}", s.getMeta, false},
		{"PUT", "/v1/projects/{p}/meta/{key}", s.putMeta, false},
		{"GET", "/v1/projects/{p}/curate-runs", s.curateRuns, false},
		{"GET", "/v1/projects/{p}/audit", s.auditLog, false},
		{"GET", "/v1/overview", s.overview, false},
		{"DELETE", "/v1/projects/{p}", s.dropProject, true},
		{"POST", "/v1/projects/{p}/rename", s.renameProject, true},
		{"POST", "/v1/projects/{p}/merge-into", s.mergeProject, true},
		{"GET", "/v1/projects/{p}/docs", s.listDocs, false},
		{"GET", "/v1/projects/{p}/docs/{name}", s.getDoc, false},
		{"GET", "/v1/projects/{p}/docs/{name}/log", s.docLog, false},
		{"POST", "/v1/projects/{p}/docs/{name}/merge", s.mergeDoc, false},
		{"PUT", "/v1/projects/{p}/docs/{name}", s.putDoc, false},
		{"DELETE", "/v1/projects/{p}/docs/{name}", s.deleteDoc, false},
		{"GET", "/v1/projects/{p}/collections", s.listCollections, false},
		{"GET", "/v1/projects/{p}/collections/{c}/records", s.listRecords, false},
		{"GET", "/v1/projects/{p}/collections/{c}/log/{id...}", s.recordLog, false},
		{"GET", "/v1/projects/{p}/collections/{c}/records/{id...}", s.getRecord, false},
		{"PUT", "/v1/projects/{p}/collections/{c}/records/{id...}", s.putRecord, false},
		{"DELETE", "/v1/projects/{p}/collections/{c}/records/{id...}", s.deleteRecord, false},
		{"GET", "/v1/sync/events", s.syncEventsOut, false},
		{"POST", "/v1/sync/events", s.syncEventsIn, false},
		{"GET", "/v1/sync/memories", s.syncMemoriesOut, false},
		{"POST", "/v1/sync/memories", s.syncMemoriesIn, false},
		{"GET", "/v1/sync/group-config", s.syncConfigOut, false},
		{"POST", "/v1/sync/group-config", s.syncConfigIn, false},
		{"GET", "/v1/config/models", s.getModels, true},
		{"PUT", "/v1/config/models", s.putModels, true},
		{"POST", "/v1/config/embeddings/drop", s.dropEmbeddings, true},
		{"GET", "/v1/config/providers", s.getProviders, true},
		{"PUT", "/v1/config/providers", s.putProviders, true},
		{"POST", "/v1/config/providers/test", s.testProvider, true},
		{"GET", "/v1/config/providers/{name}/models", s.providerModels, true},
		{"GET", "/v1/logs", s.logs, true},
		{"POST", "/v1/projects/{p}/chapter-proposal", s.proposeChapters, true},
		{"POST", "/v1/projects/{p}/chapter-proposal/apply", s.applyChapters, true},
		{"GET", "/v1/openapi.json", s.openAPI, false},
		{"GET", "/admin", s.adminPage, false},
		{"GET", "/tasks", s.tasksPage, false},
		{"GET", "/v1/status", s.status, false},
		{"GET", "/{$}", s.statusPage, false},
	}
}

// Handler builds the HTTP mux from the route table.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	for _, rt := range s.Routes() {
		h := rt.handler
		if rt.Admin {
			h = s.requireAdmin(h)
		}
		mux.HandleFunc(rt.Method+" "+rt.Pattern, h)
	}
	return s.observeTeamRequests(mux)
}

type memoryRequest struct {
	Text    string   `json:"text"`
	Actor   string   `json:"actor"`
	ValidAt string   `json:"valid_at"`
	Kind    string   `json:"kind"`
	Tags    []string `json:"tags"`
	Sources []string `json:"sources"`
	Pinned  *bool    `json:"pinned"`
	To      string   `json:"to"`  // link target
	Rel     string   `json:"rel"` // link relation
}

func (s *Server) decodeMem(w http.ResponseWriter, r *http.Request) (*memoryRequest, bool) {
	var req memoryRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64*1024)).Decode(&req); err != nil {
		s.fail(w, http.StatusBadRequest, err)
		return nil, false
	}
	return &req, true
}

func (s *Server) remember(w http.ResponseWriter, r *http.Request) {
	db := s.withDB(w, r)
	if db == nil {
		return
	}
	req, ok := s.decodeMem(w, r)
	if !ok {
		return
	}
	id, reasserted, err := db.Remember(req.Text, req.Actor, store.RememberOpts{
		ValidAt: req.ValidAt, Kind: req.Kind, Tags: req.Tags, Sources: req.Sources,
	})
	if err != nil {
		s.fail(w, http.StatusBadRequest, err)
		return
	}
	s.log.Info("remember", "project", r.PathValue("p"), "id", id, "reasserted", reasserted)
	s.ok(w, map[string]any{"id": id, "reasserted": reasserted})
}

func (s *Server) memories(w http.ResponseWriter, r *http.Request) {
	if db := s.withDB(w, r); db != nil {
		mems, err := db.Memories(r.URL.Query().Get("stale") == "1")
		if err != nil {
			s.fail(w, http.StatusInternalServerError, err)
			return
		}
		s.ok(w, map[string]any{"memories": mems})
	}
}

func (s *Server) recall(w http.ResponseWriter, r *http.Request) {
	if s.knowledgeReadDenied(w, r, false) {
		return
	}
	if db := s.withDB(w, r); db != nil {
		q := strings.TrimSpace(r.URL.Query().Get("q"))
		if q == "" {
			s.fail(w, http.StatusBadRequest, errors.New("missing q"))
			return
		}
		budget, _ := strconv.Atoi(r.URL.Query().Get("budget"))
		opts := store.RecallOpts{
			TokenBudget: budget,
			Tag:         r.URL.Query().Get("tag"),
			Kind:        r.URL.Query().Get("kind"),
		}
		// Semantic leg is best-effort: an embedding failure (proxy down,
		// egress blocked) degrades silently to BM25-only.
		var mm store.VectorMismatch
		if c := s.embedder(); c != nil {
			if vecs, _, err := c.Embed([]string{q}); err == nil {
				opts.QueryVec, opts.EmbedModel, opts.Mismatch = vecs[0], c.Key(), &mm
			} else {
				s.log.Warn("query embedding failed; BM25-only recall", "err", err)
			}
		}
		mems, err := db.Recall(q, opts)
		// Another model answering under the same name gives a query vector
		// of another length, which scores 0 against those rows: they were
		// ranked by their words alone, and the log says how many.
		if mm.Other > 0 {
			s.log.Warn("query embedding has another dimension than stored vectors of its key; those rows were not scored",
				"key", opts.EmbedModel, "stored", mm.StoredDim, "query", len(opts.QueryVec), "rows", mm.Rows, "other_length", mm.Other)
		}
		if err != nil {
			s.fail(w, http.StatusBadRequest, err)
			return
		}
		s.ok(w, map[string]any{"memories": mems})
	}
}

func (s *Server) importMemory(w http.ResponseWriter, r *http.Request) {
	db := s.withDB(w, r)
	if db == nil {
		return
	}
	var req struct {
		Memory store.Memory `json:"memory"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64*1024)).Decode(&req); err != nil {
		s.fail(w, http.StatusBadRequest, err)
		return
	}
	if err := store.CheckImportedMemory(&req.Memory); err != nil {
		s.fail(w, http.StatusBadRequest, err)
		return
	}
	if err := db.ImportMemory(&req.Memory); err != nil {
		s.fail(w, http.StatusBadRequest, err)
		return
	}
	s.ok(w, map[string]any{"imported": true})
}

func (s *Server) importCurateRun(w http.ResponseWriter, r *http.Request) {
	db := s.withDB(w, r)
	if db == nil {
		return
	}
	var req struct {
		Run store.CurateRun `json:"run"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64*1024)).Decode(&req); err != nil {
		s.fail(w, http.StatusBadRequest, err)
		return
	}
	if req.Run.ID == "" || req.Run.TS == "" {
		s.fail(w, http.StatusBadRequest, errors.New("run id and ts required"))
		return
	}
	if err := db.AddCurateRun(&req.Run); err != nil {
		s.fail(w, http.StatusBadRequest, err)
		return
	}
	s.ok(w, map[string]any{"imported": true})
}

func (s *Server) forget(w http.ResponseWriter, r *http.Request) {
	db := s.withDB(w, r)
	if db == nil {
		return
	}
	req, ok := s.decodeMem(w, r)
	if !ok {
		return
	}
	if err := db.Forget(r.PathValue("id"), req.Actor); err != nil {
		s.fail(w, http.StatusBadRequest, err)
		return
	}
	s.ok(w, map[string]any{"forgotten": r.PathValue("id")})
}

func (s *Server) supersede(w http.ResponseWriter, r *http.Request) {
	db := s.withDB(w, r)
	if db == nil {
		return
	}
	req, ok := s.decodeMem(w, r)
	if !ok {
		return
	}
	newID, err := db.Supersede(r.PathValue("id"), req.Text, req.Actor,
		store.RememberOpts{Kind: req.Kind, Tags: req.Tags, Sources: req.Sources})
	if err != nil {
		s.fail(w, http.StatusBadRequest, err)
		return
	}
	s.ok(w, map[string]any{"superseded": r.PathValue("id"), "id": newID})
}

func (s *Server) link(w http.ResponseWriter, r *http.Request) {
	db := s.withDB(w, r)
	if db == nil {
		return
	}
	req, ok := s.decodeMem(w, r)
	if !ok {
		return
	}
	if err := db.Link(r.PathValue("id"), req.To, req.Rel, req.Actor); err != nil {
		s.fail(w, http.StatusBadRequest, err)
		return
	}
	s.ok(w, map[string]any{"from": r.PathValue("id"), "to": req.To, "rel": req.Rel})
}

func (s *Server) pin(w http.ResponseWriter, r *http.Request) {
	db := s.withDB(w, r)
	if db == nil {
		return
	}
	req, ok := s.decodeMem(w, r)
	if !ok {
		return
	}
	pinned := true
	if req.Pinned != nil {
		pinned = *req.Pinned
	}
	if err := db.Pin(r.PathValue("id"), pinned, req.Actor); err != nil {
		s.fail(w, http.StatusBadRequest, err)
		return
	}
	s.ok(w, map[string]any{"id": r.PathValue("id"), "pinned": pinned})
}

// LocalDeadline bounds the local socket's reads and writes, and the wake
// request's write past its wait. It is a var only so that test mains whose
// in-process services the machine may pause can raise it; no request,
// command or configuration changes it.
var LocalDeadline = 30 * time.Second

// CheckSocketFree reports whether another service answers on root's
// socket. A socket file that nothing answers on (a killed service's) is
// free. serve asks it before it opens any store, so a second serve leaves
// the state root as it found it.
func CheckSocketFree(root string) error {
	sock := SocketPath(root)
	if _, err := os.Stat(sock); err != nil {
		return nil
	}
	c, err := net.DialTimeout("unix", sock, time.Second)
	if err != nil {
		return nil
	}
	c.Close()
	return fmt.Errorf("another aimem is already serving on %s", sock)
}

// ListenAndServe serves on the Unix socket until the listener is closed.
// It manages the clean-shutdown sentinel: removed while running, written on
// graceful stop by the caller via WriteSentinel.
func (s *Server) ListenAndServe(root string) (*http.Server, net.Listener, error) {
	sock := SocketPath(root)
	if err := CheckSocketFree(root); err != nil {
		return nil, nil, err
	}
	// A leftover socket from a dead process would block binding.
	os.Remove(sock)
	if _, err := os.Stat(SentinelPath(root)); errors.Is(err, os.ErrNotExist) {
		s.log.Warn("no clean-shutdown sentinel: previous run may have crashed",
			"state_root", root)
	}
	os.Remove(SentinelPath(root))
	ln, err := net.Listen("unix", sock)
	if err != nil {
		if len(sock) > maxSocketPath {
			return nil, nil, fmt.Errorf("listen on %s: %w (the path is %d bytes; a Unix socket path allows at most %d: set AIMEM_SOCKET to a shorter path)", sock, err, len(sock), maxSocketPath)
		}
		return nil, nil, err
	}
	if err := os.Chmod(sock, 0o600); err != nil {
		ln.Close()
		return nil, nil, err
	}
	srv := &http.Server{Handler: s.localTeamGate(s.LocalHandler()), ReadTimeout: LocalDeadline, WriteTimeout: LocalDeadline, ConnContext: withConn}
	// A stop ends the open wake requests, which Shutdown would wait for.
	srv.RegisterOnShutdown(s.waits.stop)
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			s.log.Error("serve", "err", err)
		}
	}()
	s.log.Info("listening", "socket", sock)
	return srv, ln, nil
}

// authWrapper is the hub's entire auth surface, extracted so tests
// exercise the REAL gate rather than a re-implementation that can drift.
func (s *Server) authWrapper(token string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The unauthenticated surface is exactly publicGETs: two pages of
		// static chrome with zero data (they collect a token in the
		// browser and call the API with it) and two liveness answers.
		// Everything else stays token-gated. A team-mode request is never
		// public: it is authenticated and then refused below.
		team := teamMode(r)
		if r.Method == http.MethodGet && !team {
			if h := s.publicGETs()[r.URL.Path]; h != nil {
				h(w, r)
				return
			}
		}
		// Enrollment redemption takes no bearer: its authority is the
		// subcode in the body, so no Authorization header is evaluated.
		if !team && bearerFreeRoute(r) {
			next.ServeHTTP(w, r)
			return
		}
		// The identity.v1 wire routes bound the whole request, including
		// this authentication, by one deadline, and answer every gate
		// refusal with the contract's refusal envelope.
		wire := identityWireRoute(r)
		// The member reservation routes answer every gate refusal with the
		// reservation envelope (task C6a).
		resv := reservationRoute(r)
		if wire != "" {
			ctx, cancel := context.WithTimeout(r.Context(), identityWait)
			defer cancel()
			r = r.WithContext(ctx)
		}
		presented, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok {
			switch {
			case wire != "":
				s.identityRefuse(w, identityUnauthenticated[wire])
			case resv:
				s.reservationRefuse(w, r, "invalid_credential")
			case team:
				s.identityRefuse(w, "invalid_credential")
			default:
				w.WriteHeader(http.StatusUnauthorized)
			}
			return
		}
		if gateAuthHook != nil {
			gateAuthHook(r)
		}
		id, err := s.authenticateContext(r.Context(), token, presented)
		if err != nil {
			switch {
			case (wire != "" || team) && !errors.Is(err, errNotAuthenticated):
				s.identityRefuse(w, identityStoreError(err))
			case wire != "":
				s.identityRefuse(w, identityUnauthenticated[wire])
			case resv && !errors.Is(err, errNotAuthenticated):
				s.reservationRefuse(w, r, "context_unavailable")
			case resv:
				s.reservationRefuse(w, r, "invalid_credential")
			case team:
				s.identityRefuse(w, "invalid_credential")
			default:
				w.WriteHeader(http.StatusUnauthorized)
			}
			return
		}
		// The enrollment admin routes answer a non-admin bearer with
		// enrollment.v1's envelope before the generic gates below.
		if !team && s.enrollmentGateRefuse(w, r, id) {
			return
		}
		// Team mode is decided here, before any role check or handler: the
		// request is refused or carries its verified team context to the
		// handler. It is never served as a personal request.
		if team {
			tc, ok := s.teamGate(w, r, &id)
			if !ok {
				return
			}
			next.ServeHTTP(w, r.WithContext(context.WithValue(withIdentity(r.Context(), id), teamContextKey{}, tc)))
			return
		}
		// Ordinary tokens never get the legacy writer surface. They reach
		// their identity check, the task routes (which authorize every
		// write themselves), the pilot's knowledge reads (which check the
		// grant themselves) and POST /mcp (whose dispatcher hides every
		// other legacy tool from them) — exactly the routes in ordinaryRoutes.
		if id.Role == "user" && !(r.Method == "GET" && r.URL.Path == "/v1/access/identity") && !s.ordinaryAllowed(r) {
			if wire != "" {
				s.identityRefuse(w, identityUnauthenticated[wire])
				return
			}
			s.fail(w, http.StatusForbidden, fmt.Errorf("ordinary token is not authorized for this endpoint"))
			return
		}
		// A peer credential reaches exactly the route shapes of the
		// operations on its list. The handler then requires the path peer
		// to be its own.
		if id.Role == "peer" && !peerRouteAllowed(r, id.Peer) {
			switch wire {
			case "proof":
				s.identityRefuse(w, "credential_scope_forbidden")
				return
			case "team_register", "team_read", "board_read", "task_read", "review_read", "team_names":
				// Another operation's credential on a team operation's
				// route: refused and audited under its peer.
				s.teamOpRefuse(w, r, id.Peer, "peer_forbidden")
				return
			case "redeem", "read":
				// A route whose operation is not on the credential's list.
				s.identityRefuse(w, "peer_forbidden")
				return
			}
			if resv {
				// A peer credential is not an individual's: aicrew never
				// mutates a reservation (D4a).
				s.reservationRefuse(w, r, "invalid_credential")
				return
			}
			s.fail(w, http.StatusForbidden, fmt.Errorf("peer credential is not authorized for this endpoint"))
			return
		}
		next.ServeHTTP(w, r.WithContext(withIdentity(r.Context(), id)))
	})
}

// publicGETs is the complete unauthenticated surface: the console and task
// page shells (no data), the status page and the status JSON (liveness,
// build, uptime — nothing about what the hub holds). The gate, the OpenAPI
// parity test and the ordinary-token gate test all read this one map.
func (s *Server) publicGETs() map[string]http.HandlerFunc {
	s.pubOnce.Do(func() {
		s.pub = map[string]http.HandlerFunc{
			"/admin":     s.adminPage,
			"/tasks":     s.tasksPage,
			"/":          s.statusPage,
			"/v1/status": s.status,
		}
	})
	return s.pub
}

// TCPHandler is the complete hub-mode surface behind the bearer gate: the
// route table plus the extra handlers (e.g. /mcp), every request
// authenticated by authWrapper. ListenTCP serves exactly this; tests in
// other packages exercise the real gate through it.
func (s *Server) TCPHandler(token string, extra map[string]http.Handler) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/", s.Handler())
	for pattern, h := range extra {
		mux.Handle(pattern, h)
	}
	return s.observeTeamRequests(s.authWrapper(token, mux))
}

// ListenTCP starts the optional authenticated TCP listener (hub mode):
// the full API plus extra routes (e.g. /mcp), every request gated by a
// bearer token. TLS is used when cert and key are provided; on a trusted
// segment plain HTTP is the operator's explicit choice.
func (s *Server) ListenTCP(addr, token, certFile, keyFile string, extra map[string]http.Handler) (*http.Server, error) {
	if token == "" {
		return nil, errors.New("AIMEM_HTTP_TOKEN is required when AIMEM_HTTP_LISTEN is set")
	}
	authed := s.TCPHandler(token, extra)
	srv := &http.Server{
		Addr: addr, Handler: authed,
		// Header timeout guards slowloris; the body timeouts are wide
		// because the /v1/sync streams legitimately run for minutes on a
		// first sync (DESIGN-hub-sync open question 3).
		ReadHeaderTimeout: 30 * time.Second,
		ReadTimeout:       15 * time.Minute, WriteTimeout: 15 * time.Minute,
	}
	srv.RegisterOnShutdown(s.waits.stop) // an open wait of a hub name would hold the shutdown
	go func() {
		var err error
		if certFile != "" && keyFile != "" {
			err = srv.ListenAndServeTLS(certFile, keyFile)
		} else {
			err = srv.ListenAndServe()
		}
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			s.log.Error("tcp serve", "err", err)
		}
	}()
	s.log.Info("tcp listening", "addr", addr, "tls", certFile != "")
	return srv, nil
}

// WriteSentinel records a graceful shutdown.
func WriteSentinel(root string) error {
	return os.WriteFile(SentinelPath(root), []byte(time.Now().UTC().Format(time.RFC3339)+"\n"), 0o600)
}

type appendRequest struct {
	ProjectID string       `json:"project_id"`
	Groups    *[]string    `json:"groups,omitempty"` // declared knowledge groups (nil = unknown)
	Hub       *string      `json:"hub,omitempty"`    // declared hub binding (nil = unknown)
	Event     schema.Event `json:"event"`
}

func (s *Server) append(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	if err != nil {
		s.fail(w, http.StatusRequestEntityTooLarge, err)
		return
	}
	var req appendRequest
	if err := json.Unmarshal(body, &req); err != nil {
		s.fail(w, http.StatusBadRequest, err)
		return
	}
	id, inserted, err := s.appendOne(&req)
	if err != nil {
		s.fail(w, http.StatusBadRequest, err)
		return
	}
	s.log.Info("append", "project", req.ProjectID, "session", req.Event.SessionID,
		"turn", req.Event.TurnID, "inserted", inserted)
	s.ok(w, map[string]any{"id": id, "inserted": inserted})
}

// appendOne is the storage core shared by the real-time push handler
// and the sync import stream (POST /v1/sync/events).
func (s *Server) appendOne(req *appendRequest) (id string, inserted bool, err error) {
	db, err := s.reg.Open(req.ProjectID)
	if err != nil {
		return "", false, err
	}
	id, inserted, err = db.Append(&req.Event)
	if err != nil {
		return "", false, err
	}
	// Group membership rides on event pushes; keep the project's meta
	// current so curation (here or on the hub) knows where group-scoped
	// facts may land. Best-effort — never fails the append.
	if req.Groups != nil {
		if b, err := json.Marshal(*req.Groups); err == nil {
			if cur, _ := db.GetMeta("groups"); cur != string(b) {
				if err := db.SetMeta("groups", string(b)); err != nil {
					s.log.Warn("groups meta", "project", req.ProjectID, "err", err)
				}
			}
		}
	}
	// Hub binding rides along the same way; recorded as project meta it
	// lets `aimem sync --hub` partition projects between hubs without
	// needing access to each project's working directory.
	if req.Hub != nil {
		if cur, _ := db.GetMeta("hub"); cur != *req.Hub {
			if err := db.SetMeta("hub", *req.Hub); err != nil {
				s.log.Warn("hub meta", "project", req.ProjectID, "err", err)
			}
		}
	}
	return id, inserted, nil
}

func (s *Server) health(w http.ResponseWriter, _ *http.Request) {
	ids, err := s.reg.Projects()
	if err != nil {
		s.fail(w, http.StatusInternalServerError, err)
		return
	}
	body := map[string]any{"status": "ok", "projects": len(ids), "state_root": s.reg.Root()}
	if Version != "" {
		body["version"] = Version
	}
	// A friendly name distinguishes hubs in browser tabs and headers;
	// without one the hostname already differs, so this never renders
	// two identical-looking consoles.
	if n := os.Getenv("AIMEM_HUB_NAME"); n != "" {
		body["hub_name"] = n
	}
	if hn, err := os.Hostname(); err == nil {
		// Lets clients (GUI usage view) separate this host's own runs
		// from imported history that traveled with migrated projects.
		body["host"] = hn
	}
	if res := resources(s.reg.Root()); len(res) > 0 {
		body["resources"] = res
	}
	// LLM call pacing: base interval, adaptive penalty, block count —
	// the first thing to look at when curation output goes quiet
	// (2026-09-04: upstream Cloudflare blocked curation bursts).
	body["llm_pace"] = llmrate.Status()
	// How curation goes: the last runs, and the hub's budget.
	body["curation"] = s.curationHealth()
	// The skills store: which sets are imported, or that its index exists
	// and cannot be read, which is a fault of the state root, never "no
	// skills".
	body["skills"] = s.skillsHealth()
	// The readability check's second stage: its model, or why it is off.
	body["text_check"] = textcheck.Describe(s.textCheck, s.textCheckWhy)
	s.ok(w, body)
}

func (s *Server) projects(w http.ResponseWriter, r *http.Request) {
	filterTasks := r.URL.Query().Has("tasks_enabled")
	var wantTasks bool
	if filterTasks {
		var err error
		wantTasks, err = strconv.ParseBool(r.URL.Query().Get("tasks_enabled"))
		if err != nil {
			s.fail(w, http.StatusBadRequest, errors.New("tasks_enabled must be a boolean"))
			return
		}
	}
	ids, err := s.reg.Projects()
	if err != nil {
		s.fail(w, http.StatusInternalServerError, err)
		return
	}
	// An ordinary token sees the ordinary projects its user holds a grant
	// on, the projects whose tasks it may read: the reserved stores (the
	// user memory DB, the knowledge groups) never hold tasks, and a project
	// without a grant is not within its view.
	if id, ok := IdentityFrom(r.Context()); ok && id.Role == "user" {
		visible := make([]string, 0, len(ids))
		for _, p := range ids {
			if store.IsReservedProject(p) {
				continue
			}
			readable, err := s.canReadTasks(r, p)
			if err != nil {
				s.log.Error("project list authorization", "project", p, "err", err)
				s.fail(w, http.StatusInternalServerError, errors.New("cannot check project access"))
				return
			}
			if readable {
				visible = append(visible, p)
			}
		}
		ids = visible
	}
	if filterTasks {
		filtered := make([]string, 0, len(ids))
		for _, project := range ids {
			if store.IsReservedProject(project) {
				continue
			}
			db, err := s.reg.OpenExisting(project)
			if errors.Is(err, store.ErrNoSuchProject) {
				continue // dropped since the directory listing; never recreate it
			}
			if err != nil {
				s.fail(w, http.StatusInternalServerError, errors.New("project task enablement unavailable"))
				return
			}
			enabled, err := db.TasksEnabled()
			if err != nil {
				s.fail(w, http.StatusInternalServerError, errors.New("project task enablement unavailable"))
				return
			}
			if enabled == wantTasks {
				filtered = append(filtered, project)
			}
		}
		ids = filtered
	}
	if ids == nil {
		ids = []string{}
	}
	s.ok(w, map[string]any{"projects": ids})
}

func (s *Server) withDB(w http.ResponseWriter, r *http.Request) *store.DB {
	// Reads must never create: a GET for a dropped/mistyped project would
	// otherwise resurrect it as an empty husk (stale MCP facades poll old
	// ids long after a rename). Writes keep create-on-open.
	open := s.reg.Open
	if r.Method == http.MethodGet {
		open = s.reg.OpenExisting
	}
	db, err := open(r.PathValue("p"))
	if errors.Is(err, store.ErrNoSuchProject) {
		// The code says on purpose that the store is absent, so a caller
		// can tell it from any other failure without reading the text.
		s.failCode(w, http.StatusBadRequest, err, store.CodeNoSuchProject)
		return nil
	}
	if err != nil {
		s.fail(w, http.StatusBadRequest, err)
		return nil
	}
	return db
}

func (s *Server) sessions(w http.ResponseWriter, r *http.Request) {
	if db := s.withDB(w, r); db != nil {
		list, err := db.Sessions()
		if err != nil {
			s.fail(w, http.StatusInternalServerError, err)
			return
		}
		s.ok(w, map[string]any{"sessions": list})
	}
}

func (s *Server) timeline(w http.ResponseWriter, r *http.Request) {
	if db := s.withDB(w, r); db != nil {
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		evs, err := db.Timeline(r.PathValue("s"), limit)
		if err != nil {
			s.fail(w, http.StatusInternalServerError, err)
			return
		}
		s.ok(w, map[string]any{"events": evs})
	}
}

func (s *Server) latest(w http.ResponseWriter, r *http.Request) {
	if db := s.withDB(w, r); db != nil {
		ev, err := db.Latest(r.PathValue("s"))
		if err != nil {
			s.fail(w, http.StatusInternalServerError, err)
			return
		}
		s.ok(w, map[string]any{"event": ev})
	}
}

func (s *Server) search(w http.ResponseWriter, r *http.Request) {
	if db := s.withDB(w, r); db != nil {
		q := strings.TrimSpace(r.URL.Query().Get("q"))
		if q == "" {
			s.fail(w, http.StatusBadRequest, errors.New("missing q"))
			return
		}
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		evs, err := db.Search(q, limit)
		if err != nil {
			s.fail(w, http.StatusBadRequest, err)
			return
		}
		// Shared documents ride the same query (FEATURE-PROPOSALS #4):
		// search FINDS a doc, retrieval stays fetch-by-name and whole —
		// never ranked into the event list.
		docs, err := db.SearchDocs(q, 5)
		if err != nil {
			s.fail(w, http.StatusInternalServerError, err)
			return
		}
		if docs == nil {
			docs = []store.DocMatch{}
		}
		// Wiki records too (arch review A1): search FINDS a record,
		// retrieval stays fetch-by-id.
		recs, err := db.SearchRecords(q, 5)
		if err != nil {
			s.fail(w, http.StatusInternalServerError, err)
			return
		}
		if recs == nil {
			recs = []store.ColMatch{}
		}
		s.ok(w, map[string]any{"events": evs, "docs": docs, "records": recs})
	}
}

func (s *Server) retention(w http.ResponseWriter, r *http.Request) {
	if db := s.withDB(w, r); db != nil {
		var req struct {
			MaxAgeDays int   `json:"max_age_days"`
			MaxBytes   int64 `json:"max_bytes"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
			s.fail(w, http.StatusBadRequest, err)
			return
		}
		n, err := db.Retention(time.Duration(req.MaxAgeDays)*24*time.Hour, req.MaxBytes)
		if err != nil {
			s.fail(w, http.StatusInternalServerError, err)
			return
		}
		s.log.Info("retention", "project", r.PathValue("p"), "deleted", n)
		s.ok(w, map[string]any{"deleted": n})
	}
}

func (s *Server) ok(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

func (s *Server) fail(w http.ResponseWriter, code int, err error) {
	s.failCode(w, code, err, "")
}

// failCode is fail with an error code in the body, for a refusal a client
// tells apart by the code rather than by the message.
func (s *Server) failCode(w http.ResponseWriter, code int, err error, errCode string) {
	s.log.Warn("request failed", "code", code, "err", err)
	body := map[string]string{"error": err.Error()}
	if errCode != "" {
		body["code"] = errCode
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(body)
}
