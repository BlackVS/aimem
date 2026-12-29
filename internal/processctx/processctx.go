// Package processctx builds the session-start process context: the
// enablement signal and the selected reference from the hub, the set from
// this machine's cache, the hub (the default path) or Git (an older hub),
// rendered as the bootstrap the session-start hook injects. Every step is bounded and fails to a notice, never to a blocked
// session start. The CLI (`aimem session-start`, `aimem process show`,
// `aimem teams setup`) and the checkout-bound local MCP facade share it.
//
// Load is the typed form: it says which state the process context is in
// (docs/DESIGN-portable-team-context.md, decision 3) and carries the set and
// the complete unit. Bootstrap renders the same result as the notice text
// the hook and the CLI have always printed.
package processctx

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"aimem/internal/adapter"
	"aimem/internal/ident"
	"aimem/internal/process"
	"aimem/internal/taskcred"
)

// hubLookupTimeout bounds each hub contact at session start; the Git
// fetch has its own bound in the process package and is paid only on a
// cache miss. Tests raise it so a loaded machine never decides an outcome.
var hubLookupTimeout = 1500 * time.Millisecond

// SetTimeoutsForTest sets the bounds of every hub contact of this package
// for a test: each lookup and the read of a set to d, and the content step
// of a set read to 2*d. It returns the function that restores all three.
// Only tests call it: a test package whose fake hub answers on loopback
// raises the bounds so that a loaded machine never decides an outcome.
func SetTimeoutsForTest(d time.Duration) (restore func()) {
	oldLookup, oldRead, oldFetch := hubLookupTimeout, setReadTimeout, setFetchDeadline
	hubLookupTimeout, setReadTimeout, setFetchDeadline = d, d, 2*d
	return func() {
		hubLookupTimeout, setReadTimeout, setFetchDeadline = oldLookup, oldRead, oldFetch
	}
}

// Deadline, when set, ends every hub contact and fetch of this process:
// the session-start hook sets it to the end of its run, so the lookups,
// the set read and a Git fetch on a cache miss all fit the hook's budget.
var Deadline time.Time

// bounded is a context for one contact: at most d, and never past Deadline.
func bounded(d time.Duration) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(context.Background(), d)
	if Deadline.IsZero() {
		return ctx, cancel
	}
	ctx2, cancel2 := context.WithDeadline(ctx, Deadline)
	return ctx2, func() { cancel2(); cancel() }
}

// State is what Load could establish about the project's process context.
type State string

const (
	// Ready: the hub named the selection just now and the complete set is
	// here, read from the hub, fetched from Git or from this machine's cache.
	Ready State = "ready"
	// LastObserved: the hub could not be reached; the set is the exact
	// cached commit of the selection this machine last observed. Complete,
	// possibly stale, and never authorization for a task write.
	LastObserved State = "last_observed"
	// Disabled: tasks are off for the project (or the hub predates the
	// signal), so there is no process context by design.
	Disabled State = "disabled"
	// NotSelected: tasks are on but no process reference is selected.
	NotSelected State = "not_selected"
	// Denied: the hub refused this checkout's credential, or Git refused
	// this machine's access to the process repository. Never masked by a
	// cached selection.
	Denied State = "denied"
	// Unavailable: anything else that prevents a complete set; Detail says
	// what.
	Unavailable State = "unavailable"
	// TooLarge: the complete unit exists but is over MaxDeliveryBytes, so
	// it is not delivered in part.
	TooLarge State = "too_large"
)

// MaxDeliveryBytes bounds the complete unit a tool delivers in one result
// (decision 2): over it, nothing is delivered and the state is TooLarge.
const MaxDeliveryBytes = 32 << 10

// Source says where a complete set came from: the hub's stored set, a Git
// fetch of the commit (an older hub), or this machine's cache of either.
const (
	SourceHub     = "hub"
	SourceFetched = "fetched"
	SourceCache   = "cache"
)

// Result is Load's outcome. Set and Unit are present for Ready and
// LastObserved; Set alone for TooLarge (the session-start budget still
// applies to it); neither otherwise.
type Result struct {
	State      State
	Project    string
	Ref        *process.Ref // the selection the set belongs to, when one is known
	Source     string       // SourceFetched or SourceCache, with a set
	ObservedAt string       // when this machine last read the selection from the hub, for a last-observed one
	// FromLastObserved: the hub was not asked successfully and the selection
	// is this machine's last observed one (or the pinned one, unconfirmed),
	// so the result is never Ready.
	FromLastObserved bool
	// Unconfirmed: the hub answered for the selection, but the conditional
	// read of this machine's cached set got neither 304, the set, nor a
	// refusal; why, redacted. The cached set is then last observed, never
	// Ready.
	Unconfirmed string
	// Pinned: Ref is a version the caller supplied from trusted local state
	// (LoadRef), not the hub's current selection; Current is that current
	// selection when the hub answered it.
	Pinned    bool
	Current   *process.Ref
	PinnedFor string // whose version a pinned result is, for its notice
	Detail    string // what happened, for every state but Ready
	Fix       string // who does what about it, when someone can
	Set       *process.Set
	Unit      string // the complete unit, as `aimem process show --full` prints it
	// notice is the text Bootstrap has always returned for this outcome;
	// "" where it said nothing.
	notice string
	// The hub and credential connect selected, for the content step.
	hub       *adapter.HubConfig
	hubClient *http.Client
	hubName   string
	onHub     string // the hub LoadOn was given: the lookup is bound to it and writes nothing
	// ungranted: the hub's identity answer said this credential has no
	// current grant on the project (task_write false).
	ungranted bool
}

// identityAnswer is the part of GET /v1/access/identity a load reads.
// TaskWrite is the hub's grant check for a user token, the same one the
// set route applies; it is absent for other credentials and on hubs
// before project grants.
type identityAnswer struct {
	TasksEnabled *bool `json:"tasks_enabled"`
	TaskWrite    *bool `json:"task_write"`
}

func (a *identityAnswer) ungranted() bool { return a.TaskWrite != nil && !*a.TaskWrite }

// Complete reports whether the result carries the whole unit.
func (r *Result) Complete() bool { return r.State == Ready || r.State == LastObserved }

func (r *Result) set(state State, detail, fix, notice string) *Result {
	r.State, r.Detail, r.Fix, r.notice = state, detail, fix, notice
	return r
}

// Bootstrap builds the session-start process context for the project in
// dir (or projectID when given), with root as the state root: the enablement signal and
// the handbook when the hub says tasks are on and a process reference
// is selected, or an explicit availability notice otherwise. Every step
// is bounded and fails to a notice, never to a blocked session start.
// The returned Set is non-nil only when a process set was obtained. full
// skips the injection budget: the read path the over-budget notice names.
func Bootstrap(dir, root, projectID string, full bool) (string, *process.Set) {
	return Load(dir, root, projectID).Bootstrap(dir, full)
}

// Bootstrap renders a loaded result as the package-level Bootstrap does,
// for a caller that also needs the result's state when the text is empty.
func (r *Result) Bootstrap(dir string, full bool) (string, *process.Set) {
	if r.Set == nil {
		return r.notice, nil
	}
	home, _ := os.UserHomeDir()
	var text string
	if full {
		text = process.BootstrapFull(r.Set, r.Project, process.SkillStateOn(dir, home))
	} else {
		var err error
		if text, err = process.Bootstrap(r.Set, r.Project, process.SkillStateOn(dir, home)); err != nil {
			return "process context unavailable: " + err.Error(), r.Set
		}
	}
	text = r.staleNote() + text // whether or not it fits a delivery
	return text, r.Set
}

// staleNote says why a cached set is served without the hub's word for
// it, or "" when the hub vouched for it.
func (r *Result) staleNote() string {
	switch {
	case r.FromLastObserved:
		return lastObservedNote(r.ObservedAt)
	case r.Unconfirmed != "":
		return "NOTE: the hub did not confirm this machine's cached process set (" + r.Unconfirmed + "); it is served as last observed, may be stale or no longer granted, and never authorizes a task write.\n"
	}
	return ""
}

// lastSelection is process/last-PROJECT.json: the selection this machine
// last read for a project, and from which hub. Hub and HubURL are "" in a
// file of aimem 0.35.0 and earlier.
type lastSelection struct {
	Ref        process.Ref `json:"ref"`
	ObservedAt string      `json:"observed_at"`
	Hub        string      `json:"hub"`
	HubURL     string      `json:"hub_url"`
}

func lastObservedNote(at string) string {
	return fmt.Sprintf("NOTE: the hub is unreachable; the process selection below is as last observed at %s and tasks availability is unknown. Cached context never authorizes a task write.\n", at)
}

// Load resolves the process context for the project in dir (or projectID
// when given) with root as the state root, and says which state it is in.
// The credential is the checkout's, selected strictly: a required local
// credential that is missing or refused ends the lookup, never falls back.
func Load(dir, root, projectID string) *Result { return load(dir, root, projectID, "") }

// LoadOn is the lookup of a command that asks the configured hub named
// hubName, for a directory that may not be bound to it yet. It is bound to
// that hub: a directory's own credential for another hub is refused before
// anything is sent, and only a selection observed on that hub stands in for
// it. It writes nothing under root.
func LoadOn(dir, root, projectID, hubName string) *Result {
	return load(dir, root, projectID, hubName)
}

func load(dir, root, projectID, onHub string) *Result {
	r := &Result{Project: projectID, onHub: onHub}
	hub, hubClient, ok := r.connect(dir, root)
	if !ok {
		return r
	}
	id := r.Project
	lastPath := filepath.Join(root, "process", "last-"+id+".json")
	// 1. Enablement and the selection, from the hub, bounded.
	var identity identityAnswer
	ierr := hubGetJSONClient(hub, hubClient, "/v1/access/identity?project="+url.QueryEscape(id), &identity)
	var sel struct {
		Current *process.Ref `json:"current"`
	}
	var serr error
	if ierr == nil {
		serr = hubGetJSONClient(hub, hubClient, "/v1/projects/"+url.PathEscape(id)+"/process", &sel)
	}
	var refused *hubRefusal
	switch {
	case errors.As(ierr, &refused) && refused.denied():
		// The hub answered and refused this credential: a denial, never
		// disguised as an outage by a cached selection.
		return r.set(Denied, "the hub refused this checkout's credential: "+ierr.Error(), credentialFix,
			fmt.Sprintf("process context unavailable: the hub refused this checkout's credential (%v); no cached selection is used", ierr))
	case errors.As(ierr, &refused) && refused.hidden():
		return r.set(Denied, hiddenDetail(id), hiddenFix,
			"process context unavailable: "+hiddenDetail(id)+"; no cached selection is used")
	case ierr != nil && !unreachable(ierr):
		return r.set(Unavailable, "the hub answered with an error: "+ierr.Error(), "retry; if it persists, check the hub's log", "process context unavailable: "+ierr.Error())
	case ierr != nil:
		// Hub offline or unreachable: availability unknown. Use the last
		// observed selection, saying so, or report unavailable.
		b, rerr := os.ReadFile(lastPath)
		var last lastSelection
		if rerr != nil || json.Unmarshal(b, &last) != nil || last.Ref.Validate() != nil || !validTime(last.ObservedAt) {
			return r.set(Unavailable, fmt.Sprintf("hub unreachable (%v) and no last-observed selection on this machine", ierr), "retry when the hub is reachable",
				fmt.Sprintf("process context unavailable: hub unreachable (%v) and no last-observed selection on this machine; tasks availability unknown", ierr))
		}
		if r.onHub != "" && (last.Hub != r.hubName || last.HubURL != hub.URL) {
			return r.set(Unavailable, fmt.Sprintf("the hub %s is unreachable (%v), and the selection last observed on this machine is not known to be that hub's", r.onHub, ierr), "retry when the hub is reachable", "")
		}
		r.Ref, r.ObservedAt, r.FromLastObserved = &last.Ref, last.ObservedAt, true
	case identity.TasksEnabled == nil || !*identity.TasksEnabled:
		return r.set(Disabled, "tasks are not enabled for project "+id+" (or the hub predates the signal)", "an admin enables tasks for the project on the hub", "") // by design, nothing to say
	case errors.As(serr, &refused) && refused.denied():
		return r.set(Denied, "the hub refused to read the process selection: "+serr.Error(), credentialFix, "process context unavailable: "+serr.Error())
	case serr != nil && strings.Contains(serr.Error(), "no process reference"):
		return r.set(NotSelected, "tasks are on for project "+id+" but no process reference is selected", "an admin selects one on the hub host: aimem process select <repo> <tag>",
			"Tasks (Kanban) are ON for project "+id+", but no process reference is selected: process context unavailable until an admin selects one (`aimem process select <repo> <tag>` on the hub host).")
	case serr != nil:
		return r.set(Unavailable, serr.Error(), "retry; if it persists, check the hub's log", "process context unavailable: "+serr.Error())
	case sel.Current == nil:
		return r.set(NotSelected, "tasks are on for project "+id+" but no process reference is selected", "an admin selects one on the hub host: aimem process select <repo> <tag>",
			"Tasks (Kanban) are ON for project "+id+", but no process reference is selected: process context unavailable until an admin selects one.")
	default:
		r.Ref, r.ungranted = sel.Current, identity.ungranted()
		if r.ungranted && r.Ref.Digest == "" {
			// content denies it; a selection the hub refused this
			// credential is not recorded as observed.
			break
		}
		if r.onHub != "" {
			break
		}
		if b, err := json.Marshal(lastSelection{Ref: *r.Ref, ObservedAt: time.Now().UTC().Format(time.RFC3339), Hub: r.hubName, HubURL: hub.URL}); err == nil {
			os.MkdirAll(filepath.Dir(lastPath), 0o700)
			os.WriteFile(lastPath, b, 0o600)
		}
	}
	return r.finish(dir, root)
}

// LoadRef resolves one exact process version the caller holds as trusted
// local state (the version an accepted attempt was taken under) instead of
// the hub's current selection. The live checks are Load's: the checkout's
// credential, strictly selected and validated; a refusal is a denial; tasks
// must be on. The hub's current selection is read only to report it
// (Current), never to replace the pinned one. The content is the pinned
// commit exactly, from the cache or a bounded fetch of that commit; when the
// hub cannot be asked, from the cache only, and never ready.
func LoadRef(dir, root, projectID string, pinned process.Ref) *Result {
	r := &Result{Project: projectID, Pinned: true}
	hub, hubClient, ok := r.connect(dir, root)
	if !ok {
		return r
	}
	id := r.Project
	if err := pinned.Validate(); err != nil {
		return r.set(Unavailable, "the recorded process version is malformed: "+err.Error(), "", "")
	}
	r.Ref = &pinned
	var identity identityAnswer
	ierr := hubGetJSONClient(hub, hubClient, "/v1/access/identity?project="+url.QueryEscape(id), &identity)
	var refused *hubRefusal
	switch {
	case errors.As(ierr, &refused) && refused.denied():
		return r.set(Denied, "the hub refused this checkout's credential: "+ierr.Error(), credentialFix, "")
	case errors.As(ierr, &refused) && refused.hidden():
		return r.set(Denied, hiddenDetail(id), hiddenFix, "")
	case ierr != nil && !unreachable(ierr):
		return r.set(Unavailable, "the hub answered with an error: "+ierr.Error(), "retry; if it persists, check the hub's log", "")
	case ierr != nil:
		// The hub cannot be asked: no live check ran, so the content comes
		// only from the exact cache and is never ready.
		r.FromLastObserved = true
	case identity.TasksEnabled == nil || !*identity.TasksEnabled:
		return r.set(Disabled, "tasks are not enabled for project "+id+" (or the hub predates the signal)", "an admin enables tasks for the project on the hub", "")
	default:
		r.ungranted = identity.ungranted()
		var sel struct {
			Current *process.Ref `json:"current"`
		}
		serr := hubGetJSONClient(hub, hubClient, "/v1/projects/"+url.PathEscape(id)+"/process", &sel)
		if errors.As(serr, &refused) && refused.denied() {
			// A refusal of this credential is a denial wherever it comes
			// from; the pinned cache does not stand in for it.
			return r.set(Denied, "the hub refused to read the process selection: "+serr.Error(), credentialFix, "")
		}
		var unreadable *unreadableAnswer
		if errors.As(serr, &unreadable) {
			// The answer may have been a refusal: its status is not
			// believed, and the pinned cache does not stand in for it.
			return r.set(Unavailable, "the process selection could not be read: "+serr.Error(), "retry; if it persists, check the hub's log", "")
		}
		if serr == nil && sel.Current != nil {
			r.Current = sel.Current
		}
	}
	return r.finish(dir, root)
}

// connect resolves the project, its hub binding and the checkout's
// credential, strictly: a required local credential that is missing or
// refused ends the lookup, never falls back. ok false means r is set.
func (r *Result) connect(dir, root string) (*adapter.HubConfig, *http.Client, bool) {
	if r.Project == "" {
		id, err := ident.ProjectID(dir)
		if err != nil {
			r.set(Unavailable, "not a project checkout: "+err.Error(), "", "")
			return nil, nil, false
		}
		r.Project = id
	}
	fail := func(state State, detail, fix, notice string) (*adapter.HubConfig, *http.Client, bool) {
		r.set(state, detail, fix, notice)
		return nil, nil, false
	}
	hubName, err := ident.ProjectHubNameStrict(dir)
	if err != nil {
		return fail(Unavailable, err.Error(), "fix the checkout's .aimem.json hub binding", "process context unavailable: "+err.Error())
	}
	if r.onHub != "" {
		hubName = r.onHub
	}
	name, hub := adapter.ResolveHub(root, hubName)
	r.hubName = name
	if hub == nil {
		// No hub: no tasks anywhere; the hook says nothing.
		return fail(Unavailable, "no hub is configured for this checkout", "configure the hub this project syncs with (aimem hub add)", "")
	}
	hubClient := hub.HTTPClient()
	local, err := taskcred.LocalRequired(dir)
	if err != nil {
		return fail(Unavailable, err.Error(), "fix the checkout's .aimem.json", "process context unavailable: "+err.Error())
	}
	if local {
		selected, err := taskcred.Resolve(dir, root)
		if err != nil {
			return fail(Unavailable, err.Error(), "install this checkout's project credential with `aimem task-token set`, as the account that runs aimem; no other credential is used", "process context unavailable: "+err.Error())
		}
		if r.onHub != "" && selected.HubName != r.onHub {
			return fail(Unavailable, fmt.Sprintf("%s has a task credential of its own for the hub %s, and such a credential is never sent to another hub, here %s", dir, selected.HubName, r.onHub),
				fmt.Sprintf("name the hub %s, or bind the directory to the other one first, with `aimem wire --hub %s` and then `aimem task-token set` there", selected.HubName, r.onHub), "")
		}
		// An entry that may not carry the credential is refused before
		// anything is sent; it is not an outage, so no retry is offered.
		strict, err := selected.Client()
		if err != nil {
			return fail(Unavailable, err.Error(), "re-add the hub entry with an https URL and its pin or CA (aimem hub add NAME URL TOKEN --pin sha256-BASE64 or --ca-file PATH), or repair its unreadable ca_file; aimem hub list shows each entry's trust", "process context unavailable: "+err.Error())
		}
		ctx, cancel := bounded(hubLookupTimeout)
		err = selected.Validate(ctx)
		cancel()
		if err != nil {
			var rejected *taskcred.Rejected
			if errors.As(err, &rejected) && (rejected.Status == http.StatusUnauthorized || rejected.Status == http.StatusForbidden) {
				detail := fmt.Sprintf("the hub refused %s (HTTP %d); no other credential is used", rejected.Credential, rejected.Status)
				return fail(Denied, detail, rejected.Fix, "process context unavailable: "+detail+"; replace it: "+rejected.Fix)
			}
			if errors.Is(err, taskcred.ErrProjectHidden) {
				return fail(Denied, hiddenDetail(r.Project), hiddenFix, "process context unavailable: "+hiddenDetail(r.Project))
			}
			// A local credential that cannot be validated is not used, and
			// nothing cached stands in for it.
			return fail(Unavailable, err.Error(), "retry when the hub is reachable", "process context unavailable: "+err.Error())
		}
		copyHub := *hub
		copyHub.Token = selected.Token
		hub = &copyHub
		hubClient = strict
	}
	r.hub, r.hubClient = hub, hubClient
	return hub, hubClient, true
}

// finish reads the files of r.Ref and sets the final state. A selection
// the hub just confirmed comes from this machine's cache (the set route
// vouching for it, see content), from the hub's
// stored set (verified against the selection's digest, then cached by it)
// or, only when the hub stored no set, from Git, bounded; one the hub did
// not confirm now (last observed, or pinned while the hub cannot be asked)
// only from this machine's cache (docs/DESIGN-kanban-docs.md: the cache
// must match that selection), never from the network. Neither substitutes
// another version. No text here names the repository URL: it is the
// admin's, shown by `aimem process show --full` outside the unit.
func (r *Result) finish(dir, root string) *Result {
	id := r.Project
	var res process.Result
	switch {
	case r.FromLastObserved:
		res = process.Cached(root, *r.Ref)
	default:
		res = r.content(root)
	}
	name := r.Ref.DisplayName()
	switch res.Status {
	case process.StatusDenied:
		why := redactRepo(res.Err, r.Ref.Repo)
		return r.set(Denied, fmt.Sprintf("access to the process set %s @ %s was refused on this machine: %s", name, short(r.Ref.Commit), why), credentialFix+"; for a hub without stored sets, the account running aimem needs read access to the process repository (aimem process show --full names it)",
			fmt.Sprintf("process context unavailable: access to the process set was DENIED on this machine (%s); no cached selection is used", why))
	case process.StatusUnavailable:
		why := redactRepo(res.Err, r.Ref.Repo)
		return r.set(Unavailable, fmt.Sprintf("%s (selection %s @ %s, manifest %s)", why, name, short(r.Ref.Commit), r.Ref.Manifest), "retry when the hub is reachable; only the exact selected version is used",
			fmt.Sprintf("process context unavailable: %s (selection %s @ %s, manifest %s)", why, name, short(r.Ref.Commit), r.Ref.Manifest))
	}
	r.Set = res.Set
	switch res.Status {
	case process.StatusCached:
		r.Source = SourceCache
	case process.StatusFetched:
		r.Source = SourceFetched
	default:
		r.Source = SourceHub
	}
	home, _ := os.UserHomeDir()
	unit := process.BootstrapFull(res.Set, id, process.SkillStateOn(dir, home))
	if len(unit) > MaxDeliveryBytes {
		r.State, r.Detail, r.Fix = TooLarge, fmt.Sprintf("the complete process unit is %d bytes, over the %d-byte delivery limit; it is not delivered in part", len(unit), MaxDeliveryBytes),
			"the process owner splits the handbook so the complete unit fits; `aimem process show --full` prints it on this machine"
		return r
	}
	r.Unit = unit
	r.State = Ready
	switch {
	case r.FromLastObserved && r.Pinned:
		r.State = LastObserved
		r.Detail = "the hub could not be asked, so no live check ran; this is the exact cached commit of the pinned version and never authorizes a task write"
	case r.FromLastObserved:
		r.State = LastObserved
		r.Detail = "the hub is unreachable; this is the exact cached commit of the selection last observed at " + r.ObservedAt + "; it may be stale and never authorizes a task write"
	case r.Unconfirmed != "":
		r.State = LastObserved
		r.Detail = "the hub did not confirm this machine's cached set (" + r.Unconfirmed + "); this is the exact cached set of the selection, it may be stale or no longer granted, and it never authorizes a task write"
		r.Fix = "retry when the hub answers the set read; a set the hub no longer keeps is restored or re-selected on the hub"
	}
	return r
}

// content obtains the set for a selection the hub just confirmed. A
// selection that carries a digest was recorded by a hub that stores sets,
// so its files come from this machine's cache by that digest, once the
// hub answers the conditional set read with 304 under a current grant
// (any answer but 304, the set or a refusal leaves the cache Unconfirmed:
// last observed), else from the hub's stored set, verified and cached; a
// refusal by the hub is then a denial, never masked by the cache or a Git
// attempt, and without a cache a hub that no longer keeps the set (a
// pruned pinned version) leaves Git. A selection without a
// digest (an older hub's, or one recorded before sets; a pinned version
// from an accept before this record carried the digest) is fetched from
// Git as before, and the set route is not asked: an older hub refuses the
// route it does not know with 403, which must not read as a denial. Its
// grant is the identity answer's instead (task_write, the set route's own
// check, on every hub with grants): when that says no current grant, the
// selection is denied and neither the cache nor Git is read.
func (r *Result) content(root string) process.Result {
	if r.hub != nil && r.Ref.Digest == "" && r.ungranted {
		return process.Result{Status: process.StatusDenied, Err: fmt.Errorf("the hub reports no current grant on project %s for this checkout's credential", r.Project)}
	}
	// A set that is not cached is stored to be read; a lookup that writes
	// nothing stores it in a directory of its own.
	store := root
	if r.onHub != "" {
		tmp, err := os.MkdirTemp("", "aimem-process-")
		if err != nil {
			return process.Result{Status: process.StatusUnavailable, Err: err}
		}
		defer os.RemoveAll(tmp)
		store = tmp
	}
	var cached *process.Set
	if r.Ref.Digest != "" {
		if set, err := process.CachedSet(root, *r.Ref); err == nil {
			if r.hub == nil {
				return process.Result{Set: set, Status: process.StatusCached}
			}
			cached = set
		}
	}
	if r.hub != nil && r.Ref.Digest != "" {
		byVersion := r.Pinned && (r.Current == nil || r.Current.Commit != r.Ref.Commit || r.Current.Manifest != r.Ref.Manifest)
		outcome, err := hubSet(r.hub, r.hubClient, store, r.Project, r.Ref, byVersion, cached != nil)
		// A cached set is served Ready only when the hub vouches for it
		// under a current grant (304, or the set again); a refusal is a
		// denial below; any other answer leaves it last observed.
		if cached != nil && outcome != hubSetStored && outcome != hubSetDenied {
			if outcome != hubSetNotModified {
				r.Unconfirmed = redactRepo(err, r.Ref.Repo)
			}
			return process.Result{Set: cached, Status: process.StatusCached}
		}
		switch outcome {
		case hubSetStored:
			set, err := process.CachedSet(store, *r.Ref)
			if err != nil {
				return process.Result{Status: process.StatusUnavailable, Err: err}
			}
			set.FromCache = false
			return process.Result{Set: set, Status: statusHub}
		case hubSetDenied:
			return process.Result{Status: process.StatusDenied, Err: fmt.Errorf("the hub refused the set read: %w", err)}
		case hubSetFailed:
			return process.Result{Status: process.StatusUnavailable, Err: err}
		}
		// Unsupported: the hub stores no set for this selection; Git as
		// before, with the digest dropped so the cache entry is the commit's.
	}
	ctx, cancel := bounded(setFetchDeadline)
	defer cancel()
	ref := *r.Ref
	ref.Digest = ""
	res := process.Cached(root, ref)
	if res.Set == nil {
		res = process.Fetch(ctx, store, ref)
	}
	if res.Set != nil {
		res.Set.Ref = *r.Ref
	}
	return res
}

// statusHub marks a set read from the hub just now, as distinct from a
// Git fetch or the cache.
const statusHub process.Status = "hub"

// redactRepo returns err's text with the process repository's URL and host
// removed: Git names the repository in its own messages, and no notice an
// agent sees may carry it (the URL is the admin's, printed by
// `aimem process show --full`). The failure's category stays readable.
func redactRepo(err error, repo string) string {
	s := err.Error()
	bare := strings.TrimSuffix(repo, ".git")
	for _, form := range []string{repo + "/", repo, bare + "/", bare} {
		if len(form) > 1 {
			s = strings.ReplaceAll(s, form, "the process repository")
		}
	}
	for _, host := range repoHosts(repo) {
		s = regexp.MustCompile(`(^|[^A-Za-z0-9.\-])`+regexp.QuoteMeta(host)+`([^A-Za-z0-9.\-]|$)`).ReplaceAllString(s, "${1}its host${2}")
	}
	return s
}

// repoHosts is the repository's host as Git may print it: with and
// without the port for a URL, the part between @ and : for an scp form.
func repoHosts(repo string) []string {
	var hosts []string
	if u, err := url.Parse(repo); err == nil && u.Host != "" {
		hosts = append(hosts, u.Host)
		if h := u.Hostname(); h != u.Host {
			hosts = append(hosts, h)
		}
	} else if i := strings.IndexByte(repo, '@'); i >= 0 {
		rest := repo[i+1:]
		if j := strings.IndexAny(rest, ":/"); j > 0 {
			hosts = append(hosts, rest[:j])
		}
	}
	return hosts
}

// validTime reports an RFC 3339 observation time: a last-observed record
// without one cannot say how old it is and is not used.
func validTime(s string) bool {
	_, err := time.Parse(time.RFC3339, s)
	return err == nil
}

// short is a commit's display prefix; a malformed commit from a damaged
// record or a misbehaving hub is shown as it is, never sliced past its end.
func short(commit string) string {
	if len(commit) > 12 {
		return commit[:12]
	}
	return commit
}

const credentialFix = "check the checkout's credential (aimem task-token show-source); an operator reissues or re-grants it; no other credential is substituted"

// hubRefusal is a hub response other than 200: the hub answered.
type hubRefusal struct {
	status int
	msg    string
}

func (e *hubRefusal) Error() string { return e.msg }

// denied reports a refusal of the credential itself.
func (e *hubRefusal) denied() bool {
	return e.status == http.StatusUnauthorized || e.status == http.StatusForbidden
}

// hidden reports the identity check's 404: the hub knows no such project,
// or this credential may not read it. A hub answers both alike, so the
// detail names both; neither is an outage a cached selection may cover.
func (e *hubRefusal) hidden() bool { return e.status == http.StatusNotFound }

func hiddenDetail(project string) string {
	return "the hub knows no project " + project + ", or this checkout's credential may not read it (no grant, or a token scoped to another project)"
}

const hiddenFix = "check the project in .aimem.json and the checkout's credential (aimem task-token show-source); an operator grants the project with `aimem access grant add`"

// unreachable reports whether err means the hub could not be asked: a
// transport failure, or a gateway in front of it saying so (502, 503, 504).
// Only then may a cached selection stand in for the hub's answer.
func unreachable(err error) bool {
	// The hub answered, and its answer could not be read: neither a
	// refusal nor an outage, so no cached selection stands in for it.
	var unreadable *unreadableAnswer
	if errors.As(err, &unreadable) {
		return false
	}
	var refused *hubRefusal
	if !errors.As(err, &refused) {
		return true
	}
	switch refused.status {
	case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return true
	}
	return false
}

// maxAnswer bounds one hub answer hubGetJSONClient reads.
const maxAnswer = 1 << 20

// unreadableAnswer is a hub answer, of any status, whose body was cut short
// or is over maxAnswer. The hub answered, so it is not an outage and no
// cached selection stands in for it (unreachable); its status and its
// prefix are not believed, so it is never a refusal or a "not found"
// either. Every reader reports it as a failed read.
type unreadableAnswer struct {
	status int
	why    string
}

func (e *unreadableAnswer) Error() string {
	return fmt.Sprintf("the hub answered HTTP %d, but its answer could not be read (%s)", e.status, e.why)
}

// hubGetJSONClient uses the selected credential and redirect policy for a
// bounded identity/process read; both routes admit ordinary tokens. An
// answer cut short or over maxAnswer is an *unreadableAnswer, whatever its
// status; any other non-200 answer is a *hubRefusal carrying the status.
func hubGetJSONClient(hub *adapter.HubConfig, client *http.Client, path string, into any) error {
	ctx, cancel := bounded(hubLookupTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(hub.URL, "/")+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+hub.Token)
	// The context (hubLookupTimeout, 1.5s) is the single bound: the copy
	// drops only the client's own timeout (5s, or 30s for the strict
	// client), which never bound first in production since both exceed
	// 1.5s, and keeps its transport and the entry's recorded trust.
	bounded := *client
	bounded.Timeout = 0
	resp, err := bounded.Do(req)
	if err != nil {
		return fmt.Errorf("hub unreachable: %w", err)
	}
	defer resp.Body.Close()
	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, maxAnswer+1))
	// An answer over the limit or cut short is a failed read, decided
	// before its status or its prefix is believed: a prefix may parse as a
	// whole answer, and a status whose body did not arrive is no answer.
	if len(raw) > maxAnswer {
		return &unreadableAnswer{status: resp.StatusCode, why: fmt.Sprintf("it exceeds %d bytes", maxAnswer)}
	}
	if readErr != nil {
		return &unreadableAnswer{status: resp.StatusCode, why: "cut short: " + readErr.Error()}
	}
	if resp.StatusCode != http.StatusOK {
		return &hubRefusal{status: resp.StatusCode, msg: hubErrorText(raw, resp.StatusCode)}
	}
	return json.Unmarshal(raw, into)
}
