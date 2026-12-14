package adapter

// Shared-document publishing (docs/DESIGN-shared-docs.md): after each
// checkpoint's event push, bound files whose content hash changed are
// PUT to the project's hub with compare-and-swap. The doc body is never
// embedded in the event payload — POST /v1/events is idempotent by
// contract and a CAS write is not — and doc publishes never enter the
// event spool: a failed or conflicted publish leaves the local hash
// stale, so the very next checkpoint retries it for free.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"aimem/internal/confine"
	"aimem/internal/diff3"
	"aimem/internal/ident"
	"aimem/internal/redact"
	"aimem/internal/store"
)

func hashBody(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// DocBodyHash is the content hash the sidecar bookkeeping keys on,
// exported for callers (MCP update_doc) that record a push themselves.
func DocBodyHash(b []byte) string { return hashBody(b) }

// DocPushResult reports one bound doc's publish outcome (for `aimem docs
// push` output; the checkpoint path prints warnings instead).
type DocPushResult struct {
	Name string
	Rev  int64
	Err  error
	// Withheld marks a document a person's choice holds back (an own copy
	// already reported): the checkpoint and the sync do not repeat it, and
	// an explicit push counts it as not published.
	Withheld bool
}

// PublishDocs pushes every bound file of the checkout projectDir whose text
// differs from the revision this checkout last synced. A file the checkout
// has never synced is first looked up among the hub's retained revisions:
// one equal to a revision is recorded as synced at it, and one equal to
// none is the checkout's own copy, which is not published until a person
// chooses (`aimem docs push <name> --force` or `aimem docs pull <name> --force`).
// Failures never block anything: capture must not fail because a document
// diverged.
//
// The documents go to the hub the checkout's binding names when it is
// read, before any file is: hubName is the hub the caller chose (the
// checkpoint's payload, the sync's hub), and a binding that names another
// hub by now publishes nothing here; that hub gets them from the
// checkout's next checkpoint. The record is read and written for that one
// hub, so an answer of it is never recorded while the binding names
// another (saveRecord).
func (c *Client) PublishDocs(projectDir, projectID, hubName, by string) []DocPushResult {
	return c.publishDocs(projectDir, projectID, hubName, by, false)
}

// PublishDocsAuto is PublishDocs for an automatic writer (a checkpoint, the
// periodic sync, `aimem docs sync`). A checkout whose binding sets
// "docs_auto": false publishes nothing. A bound file that git tracks is
// published only while its checkout has the documents branch checked out
// (autoGate), and a text equal to an older revision the hub kept is not
// published again (RepeatError).
func (c *Client) PublishDocsAuto(projectDir, projectID, hubName, by string) []DocPushResult {
	return c.publishDocs(projectDir, projectID, hubName, by, true)
}

func (c *Client) publishDocs(projectDir, projectID, hubName, by string, auto bool) []DocPushResult {
	paths := ident.ProjectDocs(projectDir)
	if len(paths) == 0 || (auto && ident.DocsAutoOff(projectDir)) {
		return nil
	}
	c.freshGate()
	every := func(err error) []DocPushResult {
		var out []DocPushResult
		for _, rel := range paths {
			out = append(out, DocPushResult{Name: ident.DocName(rel), Err: err})
		}
		return out
	}
	// A binding file that does not parse chooses no hub: read leniently it
	// would name the default hub, and the documents would go there.
	bound, err := ident.ProjectHubNameStrict(projectDir)
	if err != nil {
		return every(&BindingError{Dir: projectDir, Err: err})
	}
	// The caller's choice is compared whatever it is: "" is the default
	// hub, which the caller chose as much as a named one.
	boundName, hub := ResolveHub(c.root, bound)
	want, wantHub := ResolveHub(c.root, hubName)
	if hub == nil {
		switch {
		case hubName == bound:
			// The caller's own choice, unconfigured already: the
			// checkpoint's journal push says so.
			return nil
		case boundName == "":
			return every(fmt.Errorf("this checkout binds the default hub, and this machine has none configured now; nothing was published"))
		default:
			return every(fmt.Errorf("this checkout now binds hub %q, which is not configured on this machine (aimem hub add %s <url> <token>); nothing was published", boundName, boundName))
		}
	}
	if hubID(wantHub) != hubID(hub) {
		return every(fmt.Errorf("this checkout now binds hub %q, not %q; its next checkpoint publishes it there", boundName, want))
	}
	rec, stored := c.record(projectID, projectDir, hubID(hub))
	var out []DocPushResult
	changed := !stored          // the first run registers the checkout for the sync
	seen := map[string]string{} // doc name -> first bound path
	for _, rel := range paths {
		if !c.deadline.IsZero() && c.left() < hubRequestMin {
			// The rest is not even read: a changed one keeps its old
			// hash, so a later run publishes it.
			c.deferred("checking the shared documents (out of time)")
			break
		}
		docName := ident.DocName(rel)
		// Two bound files with one base name would publish as the same
		// document and fight each other on every checkpoint — the first
		// binding wins (the default handoff, then declared order) and the
		// later one refuses loudly until renamed or unbound.
		if first, dup := seen[docName]; dup {
			out = append(out, DocPushResult{Name: docName,
				Err: fmt.Errorf("%s and %s both bind document name %q; rename one or remove a binding", first, rel, docName)})
			continue
		}
		seen[docName] = rel
		// The same holds across a nested binding of the same project in
		// one checkout: both sides refuse until one binding is removed.
		if other := c.nestedBinding(projectDir, projectID, docName); other != "" {
			out = append(out, DocPushResult{Name: docName,
				Err: fmt.Errorf("%s here and the binding in %s both publish document %s of project %s; remove one binding", rel, other, docName, projectID)})
			continue
		}
		body, err := confine.ReadFile(projectDir, filepath.Join(projectDir, filepath.FromSlash(rel)))
		if errors.Is(err, confine.ErrLink) {
			out = append(out, DocPushResult{Name: docName, Err: fmt.Errorf("%w; not published", err)})
			continue
		}
		if errors.Is(err, fs.ErrNotExist) {
			continue // a removed file is not published as a deletion; `docs rm` retires deliberately
		}
		if err != nil {
			out = append(out, DocPushResult{Name: docName, Err: fmt.Errorf("%s cannot be read (%v); not published", rel, err)})
			continue
		}
		if len(body) > store.MaxDocBytes {
			out = append(out, DocPushResult{Name: docName,
				Err: fmt.Errorf("%s is %d bytes (limit %d); not published", rel, len(body), store.MaxDocBytes)})
			continue
		}
		// Docs publish AS WRITTEN — the journal's redact-on-write does not
		// run here, so scan instead with the document policy the hub applies
		// too (failing here names the file and spares the hub call), and
		// warn on the rest. A refused doc retries (and re-warns) on every
		// checkpoint until the secret is removed or the file opted out.
		warn, refuse := redact.ScanDocument(string(body))
		if len(refuse) > 0 {
			out = append(out, DocPushResult{Name: docName,
				Err: fmt.Errorf("%s contains secret-shaped content (%s) — %s, or opt the file out via .aimem.json \"docs\"", rel, strings.Join(refuse, ", "), redact.DocumentFix)})
			continue
		}
		if len(warn) > 0 {
			c.note("aimem: project %s: shared doc %s may hold a secret (%s) — it publishes as written to every machine on the project",
				projectID, docName, strings.Join(warn, ", "))
		}
		h := hashBody(body)
		st := rec.Docs[docName]
		if rec.Marked[docName] {
			// A `docs merge` left conflict markers: unresolved, and
			// published to no hub, while any of its labels remain.
			if line := FirstMarkerLine(body); line != "" {
				out = append(out, DocPushResult{Name: docName, Err: &MarkersError{Rel: rel, Name: docName, Line: line}})
				continue
			}
			delete(rec.Marked, docName)
			changed = true
		}
		if st.synced() && st.Hash == h {
			if st.Since != "" { // the text went back to the synced one
				st.published()
				rec.Docs[docName] = st
				changed = true
			}
			continue // unchanged since last publish: the normal, free case
		}
		if st.Own {
			// The checkout's own copy waits for a person's choice; a new
			// text is only counted, with no hub request.
			if st.Seen != h {
				st.noteUnpublished(h)
				rec.Docs[docName] = st
				changed = true
			}
			out = append(out, DocPushResult{Name: docName, Err: &OwnCopyWaitingError{Name: docName, Rel: rel}, Withheld: true})
			continue
		}
		// A document left unpublished keeps its old hash, so a later run
		// publishes it.
		if c.left() < hubRequestMin {
			out = c.leaveDoc(out, docName, "out of time")
			continue
		}
		if c.hubFailed[hub.URL] {
			out = c.leaveDoc(out, docName, "the hub failed earlier in this run")
			continue
		}
		if !st.synced() {
			// A held text already said is withheld without a word or a hub
			// request; otherwise the hub is read first, since a file equal
			// to a revision it kept is adopted on any branch.
			why := c.gateWhy(auto, projectDir, rel)
			if why != "" && c.toldAlready(projectID, projectDir, docName, "pub", h) {
				out = append(out, DocPushResult{Name: docName, Err: &DocGateError{Name: docName, Reason: why}, Withheld: true})
				continue
			}
			m, err := c.matchRevision(hub, projectID, docName, body, adoptReads)
			if err != nil {
				out = c.docFailed(out, hub, docName, err)
				continue
			}
			switch {
			case m.rev > 0:
				// Equal to a revision the hub kept: synced at it. An older
				// one is then behind, and the sync fast-forwards it.
				rec.Docs[docName] = docState{Rev: m.rev, Hash: h}
				changed = true
				continue
			case !m.none:
				st.Own = true
				st.noteUnpublished(h)
				st.CmpRev, st.CmpHash = m.newest.Rev, h
				rec.Docs[docName] = st
				changed = true
				out = append(out, DocPushResult{Name: docName, Err: &OwnCopyError{Name: docName, Rel: rel, Hub: m.newest}})
				continue
			}
			// The hub holds no such document: publish it as a new one.
			if why != "" {
				told := c.toldOnce(projectID, projectDir, docName, "pub", h)
				out = append(out, DocPushResult{Name: docName, Err: &DocGateError{Name: docName, Reason: why}, Withheld: told})
				continue
			}
		} else if auto {
			// A text an automatic writer already said it leaves alone is
			// withheld without a word or a hub request until it changes.
			if why := c.autoGate(projectDir, rel); why != "" {
				told := c.toldOnce(projectID, projectDir, docName, "pub", h)
				out = append(out, DocPushResult{Name: docName, Err: &DocGateError{Name: docName, Reason: why}, Withheld: told})
				continue
			}
			if st.Repeat > 0 && st.Seen == h {
				out = append(out, DocPushResult{Name: docName, Err: &RepeatError{Name: docName, Rel: rel, Rev: st.Repeat}, Withheld: true})
				continue
			}
			m, err := c.matchRevision(hub, projectID, docName, body, allReads)
			if err != nil {
				out = c.docFailed(out, hub, docName, err)
				continue
			}
			if m.rev > 0 && m.rev == m.newest.Rev {
				// The hub's newest already holds this text: synced at it.
				rec.Docs[docName] = docState{Rev: m.rev, Hash: h}
				changed = true
				continue
			}
			if m.rev > 0 {
				st.noteUnpublished(h)
				st.Repeat = m.rev
				rec.Docs[docName] = st
				changed = true
				out = append(out, DocPushResult{Name: docName, Err: &RepeatError{Name: docName, Rel: rel, Rev: m.rev, Newest: m.newest.Rev}})
				continue
			}
			st.Repeat = 0
		}
		doc, err := c.PutHubDoc(hub, projectID, docName, string(body), by, st.Rev)
		if err != nil {
			if errors.As(err, new(*DocConflictError)) {
				st.noteUnpublished(h)
				rec.Docs[docName] = st
				changed = true
			}
			out = c.docFailed(out, hub, docName, err)
			continue
		}
		rec.Docs[docName] = docState{Rev: doc.Rev, Hash: h}
		changed = true
		out = append(out, DocPushResult{Name: docName, Rev: doc.Rev})
	}
	if changed {
		if err := saveRecord(c.root, projectID, rec); err != nil {
			c.note("aimem: project %s: the shared-document record of %s: %v", projectID, rec.Dir, err)
		}
	}
	return out
}

// docFailed records a hub request for a document that failed.
func (c *Client) docFailed(out []DocPushResult, hub *HubConfig, name string, err error) []DocPushResult {
	if c.outOfTime(err) || errors.Is(err, errNoTime) {
		return c.leaveDoc(out, name, "out of time")
	}
	if errors.As(err, new(hubUnavailable)) {
		c.markHubFailed(hub)
	}
	if !c.deadline.IsZero() {
		c.deferred(fmt.Sprintf("publishing %s (%v)", name, err))
	}
	return append(out, DocPushResult{Name: name, Err: err})
}

// OwnCopyError is a bound file this checkout never synced whose text
// equals none of the hub's retained revisions. It is not published until a
// person chooses which text the hub keeps.
type OwnCopyError struct {
	Name, Rel string
	Hub       HubDoc // the hub's newest revision, without its body
}

func (e *OwnCopyError) Error() string {
	if e.Hub.Deleted {
		return fmt.Sprintf("%s was never synced here, and the hub retired %s at rev %d (by %s); `aimem docs push %s --force` publishes this file again",
			e.Rel, e.Name, e.Hub.Rev, e.Hub.UpdatedBy, e.Name)
	}
	return fmt.Sprintf("%s was never synced here and equals none of the revisions the hub kept (the hub holds rev %d by %s at %s): "+
		"take the hub's with `aimem docs pull %s --force` (this text is saved first), or publish this one over it with `aimem docs push %s --force`",
		e.Rel, e.Hub.Rev, e.Hub.UpdatedBy, e.Hub.UpdatedAt, e.Name, e.Name)
}

// BindingError is a checkout whose .aimem.json does not parse: its
// documents choose no hub until the file is fixed.
type BindingError struct {
	Dir string
	Err error
}

func (e *BindingError) Error() string {
	return fmt.Sprintf("the binding in %s cannot be read (%v); its shared documents go to no hub until the file is fixed", e.Dir, e.Err)
}

func (e *BindingError) Unwrap() error { return e.Err }

// OwnCopyWaitingError is an own copy already reported, which still waits
// for a person's choice.
type OwnCopyWaitingError struct{ Name, Rel string }

func (e *OwnCopyWaitingError) Error() string {
	return fmt.Sprintf("%s is this checkout's own copy, never synced, and waits for your choice: "+
		"take the hub's with `aimem docs pull %s --force` (this text is saved first), or publish this one over it with `aimem docs push %s --force`",
		e.Rel, e.Name, e.Name)
}

// errNoTime stops a lookup that has no time left for its next request.
var errNoTime = errors.New("out of time")

// adoptReads bounds the retained revisions an adoption lookup reads in
// full. The repeat check (outcome b) reads every one (allReads).
const (
	adoptReads = 3
	allReads   = 0
)

// revMatch is what the hub's retained revisions say about a local text:
// the revision it equals (0 for none), the newest revision (without its
// body), and whether the hub holds no such document at all.
type revMatch struct {
	rev    int64
	newest HubDoc
	none   bool
}

// matchRevision looks body up among the hub's retained revisions of name.
// The log gives every revision's size, so only revisions of the same size
// are read, newest first and at most limit of them (allReads: every one).
// A lookup that cannot finish is an error, never "no match". The hub measures
// a body in characters, which for UTF-8 text with other than ASCII is not
// its length in bytes, so both are accepted as a candidate.
func (c *Client) matchRevision(hub *HubConfig, projectID, name string, body []byte, limit int) (revMatch, error) {
	var res struct {
		Revisions []HubDoc `json:"revisions"`
	}
	if err := c.HubDocGetJSON(hub, projectID, name, "/log", &res); err != nil {
		if errors.As(err, new(DocNotFoundError)) {
			return revMatch{none: true}, nil
		}
		return revMatch{}, err
	}
	if len(res.Revisions) == 0 {
		return revMatch{none: true}, nil
	}
	sort.Slice(res.Revisions, func(i, j int) bool { return res.Revisions[i].Rev > res.Revisions[j].Rev })
	m := revMatch{newest: res.Revisions[0]}
	if m.newest.Deleted {
		return m, nil
	}
	chars, reads := utf8.RuneCount(body), 0
	for _, r := range res.Revisions {
		if r.Deleted || (r.Size != len(body) && r.Size != chars) {
			continue
		}
		if limit != allReads && reads == limit {
			break
		}
		if c.left() < hubRequestMin {
			return revMatch{}, errNoTime
		}
		reads++
		d, err := c.GetHubDoc(hub, projectID, name, r.Rev)
		if err != nil {
			return revMatch{}, err
		}
		if !d.Deleted && !d.BodyTruncated && d.Body == string(body) {
			m.rev = r.Rev
			return m, nil
		}
	}
	return m, nil
}

// leaveDoc records a document this run does not publish: inside a hook
// in the run's adapter.log line, otherwise as the caller's result.
func (c *Client) leaveDoc(out []DocPushResult, name, why string) []DocPushResult {
	if !c.deadline.IsZero() {
		c.deferred("publishing " + name + " (" + why + ")")
		return out
	}
	return append(out, DocPushResult{Name: name, Err: errors.New("not published: " + why)})
}

// DocNotFoundError is the hub's answer to a read of a document (or a
// revision) it does not hold.
type DocNotFoundError struct{ msg string }

func (e DocNotFoundError) Error() string {
	if e.msg != "" {
		return "hub: " + e.msg
	}
	return "hub: no such document"
}

// hubUnavailable marks a document request that failed for the hub, not
// for the document: no answer, or a server error. The run asks that hub
// nothing more.
type hubUnavailable struct{ error }

func (e hubUnavailable) Unwrap() error { return e.error }

// hubStatusErr marks a server error as the hub's, any other as the document's.
func hubStatusErr(code int, err error) error {
	if code >= 500 {
		return hubUnavailable{err}
	}
	return err
}

// publishDocsQuiet is the checkpoint-path wrapper: outcomes go to stderr
// where the agent sees them, and nothing propagates.
func (c *Client) publishDocsQuiet(p *Payload) {
	if p.ProjectDir == "" {
		return
	}
	hubName := ""
	if p.Hub != nil {
		hubName = *p.Hub
	}
	host, _ := os.Hostname()
	for _, r := range c.PublishDocsAuto(p.ProjectDir, p.ProjectID, hubName, Writer(host, p.Event.Client, p.ProjectDir, p.Event.SessionID)) {
		if r.Err != nil && !r.Withheld {
			c.note("%s", DocNotPublished(p.ProjectID, r))
		}
	}
	c.NoteGateLines(p.ProjectID, p.Event.SessionID)
}

// gateWhy is autoGate for an automatic writer, and "" for a hand one.
func (c *Client) gateWhy(auto bool, projectDir, rel string) string {
	if !auto {
		return ""
	}
	return c.autoGate(projectDir, rel)
}

// Writer is the updated_by label of a revision this client writes:
// "<host>/<client>", the checkout's record key, and the session where
// there is one, so `aimem docs log` tells two writers of one machine
// apart. The hub stores it as text and prefixes a named token's name.
func Writer(host, client, dir, session string) string {
	w := host + "/" + client
	if dir != "" {
		w += " @" + checkoutKey(dir)[:8]
	}
	if session != "" {
		w += " s:" + clipID(session, 8)
	}
	return w
}

// clipID is the first n bytes of an id, or the id when shorter.
func clipID(id string, n int) string {
	if len(id) > n {
		return id[:n]
	}
	return id
}

// RepeatError is a bound document whose text equals an older revision the
// hub kept: an automatic writer does not publish it again. It is said once
// for the text; a new text, or `aimem docs push`, publishes.
type RepeatError struct {
	Name, Rel   string
	Rev, Newest int64
}

func (e *RepeatError) Error() string {
	newer := "the hub's newest"
	if e.Newest > 0 {
		newer = fmt.Sprintf("the hub's rev %d", e.Newest)
	}
	return fmt.Sprintf("%s holds the text of rev %d, older than %s, so it is not published again automatically; `aimem docs push %s` publishes it by hand, `aimem docs pull %s` takes the hub's",
		e.Rel, e.Rev, newer, e.Name, e.Name)
}

// DocNotPublished is the one line every caller of PublishDocs shows for a
// document that failed: it names the project as well as the document, since
// one sync may cover several projects.
func DocNotPublished(projectID string, r DocPushResult) string {
	return fmt.Sprintf("aimem: project %s: shared doc %s not published: %v", projectID, r.Name, r.Err)
}

// HubDoc mirrors the hub's document representation (a subset of
// store.Doc plus the conflict fields).
type HubDoc struct {
	Name          string `json:"name"`
	Body          string `json:"body"`
	Rev           int64  `json:"rev"`
	UpdatedAt     string `json:"updated_at"`
	UpdatedBy     string `json:"updated_by"`
	Deleted       bool   `json:"deleted"`
	BodyTruncated bool   `json:"body_truncated"`
	Size          int    `json:"size"`
}

// DocConflictError is the client-side CAS refusal, carrying the hub's
// current document so the caller (or the agent) can merge.
type DocConflictError struct {
	Doc HubDoc
}

func (e *DocConflictError) Error() string {
	if e.Doc.Deleted {
		return fmt.Sprintf("deleted on the hub at rev %d by %s (republish deliberately with that base rev)",
			e.Doc.Rev, e.Doc.UpdatedBy)
	}
	return fmt.Sprintf("diverged on the hub: rev %d by %s at %s — pull, merge, and push again",
		e.Doc.Rev, e.Doc.UpdatedBy, e.Doc.UpdatedAt)
}

func hubDocURL(hub *HubConfig, projectID, name, suffix string) string {
	return strings.TrimRight(hub.URL, "/") + "/v1/projects/" + url.PathEscape(projectID) +
		"/docs" + suffix + url.PathEscape(name)
}

// GetHubDoc fetches the current document (or, with rev > 0, a retained
// revision) from a hub.
func (c *Client) GetHubDoc(hub *HubConfig, projectID, name string, rev int64) (HubDoc, error) {
	u := hubDocURL(hub, projectID, name, "/")
	if rev > 0 {
		u += fmt.Sprintf("?rev=%d", rev)
	}
	var doc HubDoc
	return doc, c.hubDocDo(hub, "GET", u, nil, &doc)
}

// ListHubDocs enumerates a project's documents on a hub.
func (c *Client) ListHubDocs(hub *HubConfig, projectID string) ([]HubDoc, error) {
	var res struct {
		Docs []HubDoc `json:"docs"`
	}
	u := strings.TrimRight(hub.URL, "/") + "/v1/projects/" + url.PathEscape(projectID) + "/docs"
	return res.Docs, c.hubDocDo(hub, "GET", u, nil, &res)
}

// PutHubDoc is the CAS write. A *DocConflictError result carries the
// hub's current document.
func (c *Client) PutHubDoc(hub *HubConfig, projectID, name, body, by string, baseRev int64) (HubDoc, error) {
	payload, _ := json.Marshal(map[string]any{"body": body, "base_rev": baseRev, "updated_by": by})
	var res HubDoc
	err := c.hubDocDo(hub, "PUT", hubDocURL(hub, projectID, name, "/"), payload, &res)
	res.Name = name
	return res, err
}

// DeleteHubDoc writes the tombstone.
func (c *Client) DeleteHubDoc(hub *HubConfig, projectID, name, by string, baseRev int64) error {
	u := hubDocURL(hub, projectID, name, "/") + fmt.Sprintf("?base_rev=%d&by=%s", baseRev, url.QueryEscape(by))
	return c.hubDocDo(hub, "DELETE", u, nil, &struct{}{})
}

func (c *Client) hubDocDo(hub *HubConfig, method, u string, body []byte, into any) error {
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	ctx, cancel := c.reqCtx()
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+hub.Token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := hub.HTTPClient().Do(req)
	if err != nil {
		return hubUnavailable{fmt.Errorf("hub unreachable: %w", err)}
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, store.MaxDocBytes*2))
	if err != nil {
		return hubUnavailable{fmt.Errorf("hub response cut off: %w", err)}
	}
	if resp.StatusCode == http.StatusConflict {
		var doc HubDoc
		json.Unmarshal(raw, &doc)
		return &DocConflictError{Doc: doc}
	}
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Error string `json:"error"`
		}
		json.Unmarshal(raw, &e)
		if resp.StatusCode == http.StatusNotFound && method == "GET" {
			return DocNotFoundError{e.Error}
		}
		if e.Error != "" {
			return hubStatusErr(resp.StatusCode, fmt.Errorf("hub: %s", e.Error))
		}
		return hubStatusErr(resp.StatusCode, fmt.Errorf("hub returned HTTP %d", resp.StatusCode))
	}
	return json.Unmarshal(raw, into)
}

// ReconcileDocs is the git-like pull half of DESIGN-doc-collab, run from
// the periodic sync of the hub hubName for every checkout of the project
// recorded on this machine whose own binding names that hub; a checkout
// bound to another hub is left to that hub's sync. A recorded directory
// that no longer binds the project loses its record and is not touched:
// nothing is ever created at a recorded path. It returns the checkouts it
// reconciled, which the caller publishes to the same hub.
func (c *Client) ReconcileDocs(hub *HubConfig, hubName, projectID string) []string {
	var out []string
	for _, dir := range c.docDirs(projectID, true) {
		if !c.bindsHub(dir, hubName) {
			continue
		}
		c.ReconcileDocsIn(hub, projectID, dir)
		out = append(out, dir)
	}
	return out
}

// bindsHub reports whether the checkout dir's binding resolves to the hub
// hubName. A binding that cannot be read resolves to none.
func (c *Client) bindsHub(dir, hubName string) bool {
	n, err := ident.ProjectHubNameStrict(dir)
	if err != nil {
		return false
	}
	resolved, _ := ResolveHub(c.root, n)
	return resolved != "" && resolved == hubName
}

// ReconcileDocsIn reconciles the bound files of one checkout: an unchanged
// local file fast-forwards to a newer hub revision; a diverged one gets a
// three-way merge, written when clean (PublishDocs then pushes it) and
// left as a preview under the state directory when conflicted, the bound
// file untouched. A bound document the checkout has never had is created
// from the hub's text; one it synced and then lost is not, since that is a
// local removal. Every action notes to adapter.log. Only unchanged files
// are overwritten, and only absent ones created. A newer hub revision the
// documents-branch rule holds back is noted once per revision.
func (c *Client) ReconcileDocsIn(hub *HubConfig, projectID, dir string) {
	c.reconcileDocsIn(hub, projectID, dir, false)
}

// ReconcileDocsByHand is ReconcileDocsIn for `aimem docs sync`, run by a
// person: it returns a line for every newer hub revision held back, on
// every run, since a hand command reports the full state each time.
func (c *Client) ReconcileDocsByHand(hub *HubConfig, projectID, dir string) []string {
	return c.reconcileDocsIn(hub, projectID, dir, true)
}

func (c *Client) reconcileDocsIn(hub *HubConfig, projectID, dir string, hand bool) (held []string) {
	paths := ident.ProjectDocs(dir)
	if len(paths) == 0 || ident.DocsAutoOff(dir) {
		return // "docs_auto": false: nothing is updated or created automatically
	}
	c.freshGate()
	hubDocs, err := c.ListHubDocs(hub, projectID)
	if err != nil {
		return // sync already reports transport trouble
	}
	byName := map[string]HubDoc{}
	for _, d := range hubDocs {
		byName[d.Name] = d
	}
	rec, stored := c.record(projectID, dir, hubID(hub))
	changed := !stored
	for _, rel := range paths {
		name := ident.DocName(rel)
		abs := filepath.Join(dir, filepath.FromSlash(rel))
		DropLegacyPreview(dir, abs)
		hd, ok := byName[name]
		if !ok || hd.Deleted {
			continue // nothing hub-side to reconcile with (tombstones stay manual)
		}
		// A file git tracks off the documents branch is neither
		// fast-forwarded, merged nor created: a feature branch's file stays
		// the branch's. It is said while the hub holds a newer revision.
		// Each newer hub revision is said once.
		if why := c.autoGate(dir, rel); why != "" {
			if hd.Rev > rec.Docs[name].Rev {
				line := fmt.Sprintf("aimem: project %s: shared doc %s not updated from the hub's rev %d: %s; `aimem docs pull %s` takes it by hand",
					projectID, name, hd.Rev, why, name)
				switch {
				case hand:
					held = append(held, line)
				case !c.toldOnce(projectID, dir, name, "recv", strconv.FormatInt(hd.Rev, 10)):
					c.note("%s", line)
				}
			}
			continue
		}
		if c.reconcileDoc(hub, projectID, dir, rel, hd, &rec) {
			changed = true
		}
	}
	if changed {
		if err := saveRecord(c.root, projectID, rec); err != nil {
			c.note("aimem: project %s: the shared-document record of %s: %v", projectID, rec.Dir, err)
		}
	}
	return held
}

// reconcileDoc reconciles one bound document and reports whether the
// record changed.
func (c *Client) reconcileDoc(hub *HubConfig, projectID, dir, rel string, hd HubDoc, rec *docRecord) bool {
	name := ident.DocName(rel)
	abs := filepath.Join(dir, filepath.FromSlash(rel))
	st, known := rec.Docs[name]
	local, err := confine.ReadFile(dir, abs)
	if errors.Is(err, confine.ErrLink) {
		c.note("aimem: shared doc %s not reconciled: %v", name, err)
		return false
	}
	if errors.Is(err, fs.ErrNotExist) {
		if known {
			return false // synced here, then removed: a local removal, never undone here
		}
		return c.createFromHub(hub, projectID, dir, rel, rec)
	}
	if err != nil {
		c.note("aimem: shared doc %s in %s not reconciled: %v", name, dir, err)
		return false
	}
	h := hashBody(local)
	if st.Own {
		// An own copy is adopted only when it now equals the hub's text,
		// which is read only when the local text or the hub's revision
		// changed since the last comparison.
		if st.CmpRev == hd.Rev && st.CmpHash == h {
			return false
		}
		st.CmpRev, st.CmpHash = hd.Rev, h
		rec.Docs[name] = st
		if hd.Size != len(local) && hd.Size != utf8.RuneCount(local) {
			return true
		}
		cur, err := c.GetHubDoc(hub, projectID, name, 0)
		if err != nil {
			st.CmpRev, st.CmpHash = 0, "" // compare again next time
			rec.Docs[name] = st
			return true
		}
		if cur.Deleted || cur.Body != string(local) {
			return true
		}
		rec.Docs[name] = docState{Rev: cur.Rev, Hash: h}
		c.note("aimem: shared doc %s in %s now equals hub rev %d; recorded as synced", name, dir, cur.Rev)
		return true
	}
	changed := false
	if !st.synced() {
		m, err := c.matchRevision(hub, projectID, name, local, adoptReads)
		if err != nil || m.none {
			return false
		}
		if m.rev == 0 {
			st.Own = true
			st.noteUnpublished(h)
			st.CmpRev, st.CmpHash = m.newest.Rev, h
			rec.Docs[name] = st
			c.note("aimem: project %s: shared doc %s: %v", projectID, name, &OwnCopyError{Name: name, Rel: rel, Hub: m.newest})
			return true
		}
		st = docState{Rev: m.rev, Hash: h}
		rec.Docs[name] = st
		changed = true
		c.note("aimem: shared doc %s in %s equals hub rev %d; recorded as synced", name, dir, m.rev)
	}
	if rec.Marked[name] {
		// The conflict markers `docs merge` wrote hold the local side;
		// a fast-forward would drop it, and a merge would carry them.
		if FirstMarkerLine(local) != "" {
			if hd.Rev > st.Rev {
				c.note("aimem: shared doc %s in %s still holds the conflict markers of `aimem docs merge`; not updated to hub rev %d until they are resolved", name, dir, hd.Rev)
			}
			return changed
		}
		delete(rec.Marked, name)
		changed = true
	}
	preview := previewPath(c.root, projectID, dir, name)
	if hd.Rev <= st.Rev {
		os.Remove(preview) // the hub has nothing newer: an old preview is settled
		return changed
	}
	cur, err := c.GetHubDoc(hub, projectID, name, 0)
	if err != nil || cur.Deleted {
		return changed
	}
	if h == st.Hash || string(local) == cur.Body {
		// Fast-forward: nothing local to lose.
		if string(local) != cur.Body {
			if err := c.replaceFromHub(hub, dir, abs, local, []byte(cur.Body)); err != nil {
				c.note("aimem: shared doc %s not fast-forwarded: %v", name, err)
				return changed
			}
			c.note("aimem: shared doc %s fast-forwarded to rev %d (by %s)", name, cur.Rev, cur.UpdatedBy)
		}
		rec.Docs[name] = docState{Rev: cur.Rev, Hash: hashBody([]byte(cur.Body))}
		os.Remove(preview)
		return true
	}
	// Diverged: three-way merge against the last-synced revision.
	base := ""
	if bd, err := c.GetHubDoc(hub, projectID, name, st.Rev); err == nil && !bd.Deleted {
		base = bd.Body
	}
	merged, conflicts, err := diff3.MergeText(base, string(local), cur.Body,
		"local ("+rel+")", fmt.Sprintf("hub rev %d by %s", cur.Rev, cur.UpdatedBy))
	if err != nil {
		c.note("aimem: shared doc %s diverged and cannot auto-merge (%v) — run `aimem docs merge %s`", name, err, name)
		return changed
	}
	if conflicts == 0 {
		// Same record semantics as `docs merge`: rebase onto the hub rev
		// with the HUB body's hash, so PublishDocs pushes the merged file
		// with a valid CAS base on this very sync.
		if err := c.replaceFromHub(hub, dir, abs, local, []byte(merged)); err != nil {
			c.note("aimem: shared doc %s not merged: %v", name, err)
			return changed
		}
		st.Rev, st.Hash = cur.Rev, hashBody([]byte(cur.Body))
		rec.Docs[name] = st
		os.Remove(preview)
		c.note("aimem: shared doc %s auto-merged with hub rev %d — pushing the result", name, cur.Rev)
		return true
	}
	// Conflicted: never touch the bound file unasked. The preview goes
	// under the state directory, beside this checkout's record, so no
	// `git add` in the checkout picks it up. The header makes it
	// self-describing, because the hub may have moved again by the time
	// anyone reads it.
	header := fmt.Sprintf("aimem merge preview: base rev %d + local %s vs hub rev %d by %s — %d conflict(s); disposable, resolve with `aimem docs merge %s` in %s\n\n",
		st.Rev, rel, cur.Rev, cur.UpdatedBy, conflicts, name, dir)
	err = os.MkdirAll(filepath.Dir(preview), 0o700)
	if err == nil {
		err = os.WriteFile(preview, []byte(header+merged), 0o600)
	}
	if err != nil {
		c.note("aimem: shared doc %s conflict preview not written: %v", name, err)
		return changed
	}
	c.note("aimem: shared doc %s in %s CONFLICTS with hub rev %d (%d overlap(s)) — preview in %s; resolve with `aimem docs merge %s`",
		name, dir, cur.Rev, conflicts, preview, name)
	return changed
}

// createFromHub writes a bound document the checkout has never had from
// the hub's current text, only where no file is, and records it as synced.
func (c *Client) createFromHub(hub *HubConfig, projectID, dir, rel string, rec *docRecord) bool {
	name := ident.DocName(rel)
	cur, err := c.GetHubDoc(hub, projectID, name, 0)
	if err != nil || cur.Deleted || cur.BodyTruncated {
		return false
	}
	if err := c.StillBinds(dir, hub); err != nil {
		c.note("aimem: shared doc %s not created: %v", name, err)
		return false
	}
	if err := confine.CreateFile(dir, filepath.Join(dir, filepath.FromSlash(rel)), []byte(cur.Body), 0o644); err != nil {
		if !errors.Is(err, fs.ErrExist) {
			c.note("aimem: shared doc %s not created: %v", name, err)
		}
		return false // a file made meanwhile is the checkout's, and is looked at next time
	}
	rec.Docs[name] = docState{Rev: cur.Rev, Hash: hashBody([]byte(cur.Body))}
	c.note("aimem: shared doc %s created at %s from hub rev %d (by %s)", name, rel, cur.Rev, cur.UpdatedBy)
	return true
}

// replaceFromHub is ReplaceIfUnchanged for a text the hub hub answered:
// nothing is written once the checkout binds another hub.
func (c *Client) replaceFromHub(hub *HubConfig, dir, abs string, was, body []byte) error {
	if err := c.StillBinds(dir, hub); err != nil {
		return err
	}
	return ReplaceIfUnchanged(dir, abs, was, body)
}

// DropLegacyPreview removes a <file>.merge preview an older version left
// inside the checkout, recognised by its header line; any other file of
// that name is the person's and stays.
func DropLegacyPreview(dir, abs string) {
	p := abs + ".merge"
	if confine.Check(dir, p) != nil {
		return
	}
	f, err := os.Open(p)
	if err != nil {
		return
	}
	head := make([]byte, len(legacyPreviewHeader))
	n, _ := io.ReadFull(f, head)
	f.Close()
	if string(head[:n]) == legacyPreviewHeader {
		os.Remove(p)
	}
}

const legacyPreviewHeader = "aimem merge preview:"

// DocSync is one bound document's record in one checkout. Known is false
// for a document the checkout has no record of.
type DocSync struct {
	Known   bool
	Rev     int64
	Hash    string
	Own     bool
	Since   string
	Updates int
	Told    bool
	Markers bool   // the file `aimem docs merge` left with conflict markers
	Preview string // the conflict preview's path, "" when there is none

	entry docState // the entry as read, for DocSyncRecordIf
	hub   string   // the identity of the hub it was read for
}

// Synced reports whether the checkout has synced the document.
func (s DocSync) Synced() bool { return s.Rev > 0 && !s.Own }

// DocSyncOf returns a document's record in the checkout dir, as the hub its
// binding names now sees it: for what is shown.
func (c *Client) DocSyncOf(projectID, dir, name string) DocSync {
	return c.docSyncFor(projectID, dir, name, checkoutHub(c.root, dir))
}

// DocSyncAt returns a document's record in the checkout dir as the hub hub
// sees it: for a writer that asks that hub and records its answer with
// DocSyncRecordIf, which records nothing once the binding names another.
func (c *Client) DocSyncAt(projectID, dir, name string, hub *HubConfig) DocSync {
	return c.docSyncFor(projectID, dir, name, hubID(hub))
}

func (c *Client) docSyncFor(projectID, dir, name, hub string) DocSync {
	rec, _ := c.record(projectID, dir, hub)
	st, ok := rec.Docs[name]
	out := DocSync{Known: ok, Rev: st.Rev, Hash: st.Hash, Own: st.Own, Since: st.Since, Updates: st.Updates, Told: st.Told, Markers: rec.Marked[name], entry: st, hub: hub}
	if p := previewPath(c.root, projectID, dir, name); fileExists(p) {
		out.Preview = p
	}
	return out
}

func fileExists(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && !fi.IsDir()
}

// DocSyncRev returns the revision the checkout dir last synced a doc at.
func (c *Client) DocSyncRev(projectID, dir, name string) int64 {
	return c.DocSyncOf(projectID, dir, name).Rev
}

// DocSyncHash returns the content hash the checkout dir last synced.
func (c *Client) DocSyncHash(projectID, dir, name string) string {
	return c.DocSyncOf(projectID, dir, name).Hash
}

// DocSyncRecord records the document as synced at rev with hash, and its
// file as free of conflict markers, for the hub the checkout binds now. It
// rests on no hub answer: a writer that asked a hub records with
// DocSyncRecordIf, for the hub it asked.
func (c *Client) DocSyncRecord(projectID, dir, name string, rev int64, hash string) {
	c.updateRecord(projectID, dir, checkoutHub(c.root, dir), func(rec *docRecord) bool {
		rec.Docs[name] = docState{Rev: rev, Hash: hash}
		delete(rec.Marked, name)
		return true
	})
	os.Remove(previewPath(c.root, projectID, dir, name))
}

// DocSyncRecordMarkers records a merge that left conflict markers in the
// file: synced at rev of the hub was was read for, with the hash of the
// written file, so neither the checkpoint nor the sync touches it until a
// person edits it. The file's flag is set whatever the binding names by
// now; the entry only while it still names that hub (else a
// HubChangedError).
func (c *Client) DocSyncRecordMarkers(projectID, dir, name string, was DocSync, rev int64, hash string) error {
	err := c.updateRecord(projectID, dir, was.hub, func(rec *docRecord) bool {
		rec.Docs[name] = docState{Rev: rev, Hash: hash}
		rec.Marked[name] = true
		return true
	})
	os.Remove(previewPath(c.root, projectID, dir, name))
	return err
}

// DocSyncMarkFile sets the file's conflict-marker flag alone, before a
// merge writes the markers into the file, so the file is never without
// the flag that withholds it from every hub. It is written whatever hub the
// binding names; an error means the flag is not durable and the file must
// not be written.
func (c *Client) DocSyncMarkFile(projectID, dir, name string) error {
	return c.updateRecord(projectID, dir, checkoutHub(c.root, dir), func(rec *docRecord) bool {
		if rec.Marked[name] {
			return false
		}
		rec.Marked[name] = true
		return true
	})
}

// DocSyncTold records that the session was given the full explanation of
// the document's own copy, so later sessions get one line.
func (c *Client) DocSyncTold(projectID, dir, name string) {
	c.updateRecord(projectID, dir, checkoutHub(c.root, dir), func(rec *docRecord) bool {
		st, ok := rec.Docs[name]
		if ok && !st.Told {
			st.Told = true
			rec.Docs[name] = st
		}
		return ok
	})
}

// DocSyncForget drops a document's entry of the hub hub from the
// checkout's record (retired on that hub). The file's conflict-marker flag
// stays: it is the file's.
func (c *Client) DocSyncForget(projectID, dir, name string, hub *HubConfig) error {
	err := c.updateRecord(projectID, dir, hubID(hub), func(rec *docRecord) bool {
		_, ok := rec.Docs[name]
		delete(rec.Docs, name)
		return ok
	})
	if err == nil {
		os.Remove(previewPath(c.root, projectID, dir, name))
	}
	return err
}

// DocCheckout registers the checkout dir for the periodic sync without
// asking the hub anything; an existing record is left as it is.
func (c *Client) DocCheckout(projectID, dir string) {
	if rec, stored := c.record(projectID, dir, checkoutHub(c.root, dir)); !stored {
		saveRecord(c.root, projectID, rec)
	}
}

// DocDirs lists the checkouts of the project recorded on this machine that
// still exist and bind it.
func (c *Client) DocDirs(projectID string) []string { return c.docDirs(projectID, false) }

func (c *Client) docDirs(projectID string, prune bool) []string {
	c.migrate(projectID)
	type found struct {
		dir    string
		fi     os.FileInfo
		synced int
	}
	var present []found
	for _, dir := range recordedDirs(c.root, projectID) {
		fi, err := os.Stat(dir)
		if err != nil {
			// Gone for now (an unmounted volume, a renamed parent): the
			// record and its base are kept, and the checkout skipped.
			if prune {
				c.keepAbsent(projectID, dir)
			}
			continue
		}
		// A binding that cannot be read says nothing about the project: the
		// record and its base are kept, and the checkout skipped and named.
		if _, err := ident.ProjectHubNameStrict(dir); err != nil && fi.IsDir() {
			if prune {
				c.note("aimem: project %s: shared documents in %s not reconciled: %v", projectID, dir, &BindingError{Dir: dir, Err: err})
			}
			continue
		}
		if !fi.IsDir() || !bindsProject(dir, projectID) {
			if prune {
				removeRecord(c.root, projectID, dir)
				c.note("aimem: project %s: dropped the shared-document record of %s (the directory no longer binds the project)", projectID, dir)
			}
			continue
		}
		rec := loadRecord(c.root, projectID, dir, checkoutHub(c.root, dir))
		n := 0
		for _, st := range rec.Docs {
			if st.synced() {
				n++
			}
		}
		if prune && rec.Absent != "" {
			rec.Absent = ""
			saveRecord(c.root, projectID, rec)
		}
		present = append(present, found{dir, fi, n})
	}
	// One directory, one record: of two records naming the same directory
	// (two spellings of it), the one with more synced documents stays.
	sort.SliceStable(present, func(i, j int) bool { return present[i].synced > present[j].synced })
	var out []string
	var kept []os.FileInfo
	for _, f := range present {
		dup := false
		for _, k := range kept {
			dup = dup || os.SameFile(k, f.fi)
		}
		if dup {
			if prune {
				removeRecord(c.root, projectID, f.dir)
				c.note("aimem: project %s: dropped a second shared-document record of the directory %s", projectID, f.dir)
			}
			continue
		}
		kept = append(kept, f.fi)
		out = append(out, f.dir)
	}
	sort.Strings(out)
	return out
}

// keepAbsent marks when a recorded checkout was first found missing, and
// drops its record once it has been missing for DocAbsentKeep.
func (c *Client) keepAbsent(projectID, dir string) {
	rec := loadRecord(c.root, projectID, dir, checkoutHub(c.root, dir))
	if rec.Absent == "" {
		rec.Absent = docNow().UTC().Format(time.RFC3339)
		saveRecord(c.root, projectID, rec)
		c.note("aimem: project %s: %s is missing; its shared-document record is kept for %d days in case it comes back", projectID, dir, int(DocAbsentKeep.Hours()/24))
		return
	}
	since, err := time.Parse(time.RFC3339, rec.Absent)
	if err == nil && docNow().Sub(since) < DocAbsentKeep {
		return
	}
	removeRecord(c.root, projectID, dir)
	c.note("aimem: project %s: dropped the shared-document record of %s (missing since %s)", projectID, dir, rec.Absent)
}

// record reads the checkout's record as the hub hub sees it, migrating the
// project's record from before 0.22 first. stored is false when the
// checkout has none yet.
func (c *Client) record(projectID, dir, hub string) (docRecord, bool) {
	c.migrate(projectID)
	_, err := os.Stat(recordPath(c.root, projectID, dir))
	if err != nil && adoptSameDir(c.root, projectID, dir) {
		err = nil
	}
	return loadRecord(c.root, projectID, dir, hub), err == nil
}

func (c *Client) migrate(projectID string) {
	migrateLegacy(c.root, projectID, func(dir string) bool { return bindsProject(dir, projectID) })
}

// bindsProject reports whether dir is still a checkout of the project: it
// exists, is its own project directory, and resolves to the project.
func bindsProject(dir, projectID string) bool {
	fi, err := os.Stat(dir)
	if err != nil || !fi.IsDir() || !sameDir(ident.ProjectDir(dir), dir) {
		return false
	}
	id, err := ident.ProjectID(dir)
	return err == nil && id == projectID
}

// nestedBinding names another directory in the same git working tree as
// dir that binds document name of the same project: an enclosing directory
// with its own .aimem.json, or a recorded checkout below dir. A directory
// that holds its own .git (a clone, or a linked worktree) is a checkout of
// its own, so the walk stops there.
func (c *Client) nestedBinding(dir, projectID, name string) string {
	dir = normDirKeepCase(dir)
	if !hasGit(dir) {
		for d, p := dir, filepath.Dir(dir); p != d; d, p = p, filepath.Dir(p) {
			if fileExists(filepath.Join(p, ".aimem.json")) && bindsProject(p, projectID) && bindsDoc(p, name) {
				return p
			}
			if hasGit(p) {
				break
			}
		}
	}
	for _, o := range recordedDirs(c.root, projectID) {
		if !below(o, dir) || !bindsProject(o, projectID) || !bindsDoc(o, name) {
			continue
		}
		own := false
		for d := normDirKeepCase(o); !sameDir(d, dir); d = filepath.Dir(d) {
			if hasGit(d) {
				own = true
				break
			}
		}
		if !own {
			return o
		}
	}
	return ""
}

func hasGit(dir string) bool {
	_, err := os.Lstat(filepath.Join(dir, ".git"))
	return err == nil
}

// below reports whether dir lies strictly inside root.
func below(dir, root string) bool {
	d, r := normDir(dir), normDir(root)
	return d != r && strings.HasPrefix(d, strings.TrimRight(r, string(filepath.Separator))+string(filepath.Separator))
}

// bindsDoc reports whether the checkout dir binds a file as document name.
func bindsDoc(dir, name string) bool {
	for _, rel := range ident.ProjectDocs(dir) {
		if ident.DocName(rel) == name {
			return true
		}
	}
	return false
}

// HubDocGetJSON fetches an arbitrary doc-scoped GET (e.g. "/log").
func (c *Client) HubDocGetJSON(hub *HubConfig, projectID, name, suffix string, into any) error {
	u := hubDocURL(hub, projectID, name, "/") + suffix
	return c.hubDocDo(hub, "GET", u, nil, into)
}

// DocNestedBinding names another directory in the same working tree as
// the checkout dir that binds document name of the same project, "" when
// there is none.
func (c *Client) DocNestedBinding(dir, projectID, name string) string {
	return c.nestedBinding(dir, projectID, name)
}
