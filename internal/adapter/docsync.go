package adapter

// Per-checkout sync records for shared documents. Each checkout of a
// project on a machine (the directory ident.ProjectDir names: a clone, or a
// linked worktree with its own .aimem.json) keeps its own record of the
// revision each bound document last synced at, under
// <state-root>/docsync/<project>/<key>.json. One record per project made
// the checkouts publish over each other: a checkpoint in one checkout
// published its file against the revision another checkout had synced, and
// the hub accepted it.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"aimem/internal/confine"
	"aimem/internal/filelock"
	"aimem/internal/ident"
)

// docState is one document's bookkeeping in one checkout: the revision and
// content hash this checkout last pushed or pulled. A document this
// checkout has never synced has Rev 0. Own marks a never-synced file that
// the hub's retained revisions showed to differ from every one of them, set
// only after that lookup. Since and Updates count what has not reached the
// hub: when the first local change that could not be published was found,
// and how many different local texts were found since; Seen is the hash of
// the last one counted. Told records that the session was given the full
// explanation of an own copy. Markers is the file's conflict-marker flag
// as written for versions before 0.22, which keep it per entry; this
// version keeps it per file in docRecord.Marked and writes it on the
// name's entry too. CmpRev and CmpHash are the hub revision and the local text an
// own copy was last compared with, so an unchanged pair is not read again.
// Hub is the identity of the hub the entry was synced with (hubIdentity);
// an entry of another hub reads as never synced. "" is an entry written
// before 0.22, which is taken as the hub the checkout binds now.
type docState struct {
	Rev     int64  `json:"rev"`
	Hash    string `json:"hash"`
	Own     bool   `json:"own,omitempty"`
	Since   string `json:"since,omitempty"`
	Updates int    `json:"updates,omitempty"`
	Seen    string `json:"seen,omitempty"`
	Told    bool   `json:"told,omitempty"`
	Markers bool   `json:"markers,omitempty"`
	CmpRev  int64  `json:"cmp_rev,omitempty"`
	CmpHash string `json:"cmp_hash,omitempty"`
	Hub     string `json:"hub,omitempty"`
	// Repeat is the older hub revision the unpublished text Seen equals:
	// an automatic writer said so once and does not publish it again.
	Repeat int64 `json:"repeat,omitempty"`
	// Gated is the text an automatic writer said it leaves alone off the
	// documents branch, and GatedRev the hub revision the sync said it did
	// not take there: each is said once.
	Gated    string `json:"gated,omitempty"`
	GatedRev int64  `json:"gated_rev,omitempty"`
}

// synced reports whether this checkout has synced the document.
func (s docState) synced() bool { return s.Rev > 0 && !s.Own }

// docRecord is one checkout's record. Absent is when the sync first found
// the directory missing (an unmounted volume, a renamed parent): the record
// is kept, and skipped, until the directory is back or DocAbsentKeep has
// passed. Marked names the files `aimem docs merge` left with conflict
// markers: while such a file still holds one of the labels it is neither
// published to any hub nor merged, since the local side of the conflict is
// only there. The flag belongs to the file, not to one hub's entry, so it
// survives a rebind. hub is the identity of the hub this writer read the
// record for and asked; a write while the binding names another hub
// records none of that hub's answers (HubChangedError). base, baseAbsent
// and baseMarked are what this writer loaded, so saveRecord writes back
// only what this writer changed.
type docRecord struct {
	Dir    string              `json:"dir"`
	Docs   map[string]docState `json:"docs"`
	Absent string              `json:"absent,omitempty"`
	Marked map[string]bool     `json:"marked,omitempty"`

	hub        string
	base       map[string]docState
	baseAbsent string
	baseMarked map[string]bool
}

// DocAbsentKeep is how long the record of a recorded checkout that is
// missing is kept, so a checkout that comes back keeps its sync base.
const DocAbsentKeep = 30 * 24 * time.Hour

// recordLockWait bounds the wait for another writer's record lock, which is
// held only for a read and a write of the record, never across a hub call.
const recordLockWait = 2 * time.Second

// docNamePattern is the hub's pattern for a document name. A name used in
// a file name under the state directory must match it, so no name can
// leave the docsync directory whatever the hub answers.
var docNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// statRecord is the migration's look at the new record; tests replace it.
var statRecord = os.Stat

// docNow is the clock the records use; tests replace it.
var docNow = time.Now

// checkoutKey names a checkout's record: the cleaned absolute directory,
// case folded on Windows, hashed.
func checkoutKey(dir string) string {
	sum := sha256.Sum256([]byte(normDir(dir)))
	return hex.EncodeToString(sum[:8])
}

func normDir(dir string) string {
	dir = normDirKeepCase(dir)
	if runtime.GOOS == "windows" {
		dir = strings.ToLower(dir)
	}
	return dir
}

func sameDir(a, b string) bool { return normDir(a) == normDir(b) }

func recordDir(root, projectID string) string {
	return filepath.Join(root, "docsync", projectID)
}

func recordPath(root, projectID, dir string) string {
	return filepath.Join(recordDir(root, projectID), checkoutKey(dir)+".json")
}

// previewPath is where a conflicted reconcile leaves its merge preview for
// one document of one checkout: beside the checkout's record, never inside
// the checkout, so `git add` never picks one up. "" for a name the hub's
// pattern refuses.
func previewPath(root, projectID, dir, name string) string {
	if !docNamePattern.MatchString(name) {
		return ""
	}
	return filepath.Join(recordDir(root, projectID), checkoutKey(dir)+"."+name+".merge")
}

// The records before 0.22 (one per project): <project>.json, and in
// <project>.dir the last checkout a publisher ran from.
func legacyPath(root, projectID string) string {
	return filepath.Join(root, "docsync", projectID+".json")
}

func legacyDirPath(root, projectID string) string {
	return filepath.Join(root, "docsync", projectID+".dir")
}

// migrateLegacy turns the project's old record into the record of the
// checkout it last named, when that checkout still exists and binds the
// project, and then removes the old files; a new record that could not be
// written keeps them, for the next run. Every other checkout
// starts as never synced, so it goes through adoption or the own-copy
// question, never through a publish against another checkout's revision.
func migrateLegacy(root, projectID string, binds func(dir string) bool) {
	raw, err := os.ReadFile(legacyPath(root, projectID))
	if err != nil {
		return
	}
	dirRaw, err := os.ReadFile(legacyDirPath(root, projectID))
	if err != nil && !os.IsNotExist(err) {
		return // which checkout the old record belongs to is not known: keep the old files for the next run
	}
	dir := strings.TrimSpace(string(dirRaw))
	if dir != "" && binds(dir) {
		_, err := statRecord(recordPath(root, projectID, dir))
		if err != nil && !os.IsNotExist(err) {
			return // the new record's state is not known: keep the old files for the next run
		}
		if os.IsNotExist(err) {
			rec := docRecord{Dir: dir, Docs: map[string]docState{}, hub: checkoutHub(root, dir)}
			json.Unmarshal(bytes.TrimPrefix(raw, []byte("\xef\xbb\xbf")), &rec.Docs)
			foldMarkers(&rec)
			if saveRecord(root, projectID, rec) != nil {
				return
			}
		}
	}
	os.Remove(legacyPath(root, projectID))
	os.Remove(legacyDirPath(root, projectID))
}

// loadRecord reads the record of the checkout dir as the hub hub sees it
// (ofHub); an absent or unreadable one is empty, so every document reads
// as never synced.
func loadRecord(root, projectID, dir, hub string) docRecord {
	rec := docRecord{Dir: normDirKeepCase(dir), Docs: map[string]docState{}, hub: hub}
	if got, ok := readRecordFile(recordPath(root, projectID, dir)); ok {
		rec.Docs, rec.Absent, rec.Marked = ofHub(got.Docs, hub), got.Absent, got.Marked
	}
	rec.Marked = cloneMarked(rec.Marked)
	rec.base, rec.baseAbsent, rec.baseMarked = cloneDocs(rec.Docs), rec.Absent, cloneMarked(rec.Marked)
	return rec
}

// readRecordFile reads a record file; ok is false when it is absent or
// unreadable.
func readRecordFile(p string) (docRecord, bool) {
	raw, err := os.ReadFile(p)
	if err != nil {
		return docRecord{}, false
	}
	var got docRecord
	if json.Unmarshal(bytes.TrimPrefix(raw, []byte("\xef\xbb\xbf")), &got) != nil || got.Docs == nil {
		return docRecord{}, false
	}
	foldMarkers(&got)
	return got, true
}

// foldMarkers moves the per-entry conflict-marker flags (any hub's, and
// those of versions before 0.22) into the record's per-file Marked.
func foldMarkers(rec *docRecord) {
	for k, v := range rec.Docs {
		if v.Markers {
			if rec.Marked == nil {
				rec.Marked = map[string]bool{}
			}
			rec.Marked[k] = true
			v.Markers = false
			rec.Docs[k] = v
		}
	}
}

func cloneMarked(m map[string]bool) map[string]bool {
	out := make(map[string]bool, len(m))
	for k, v := range m {
		if v {
			out[k] = true
		}
	}
	return out
}

// mergeMarked is mergeDocs for the per-file flags: each name whose flag
// this writer changed is written back unless another writer changed it
// meanwhile.
func mergeMarked(base, mine, cur map[string]bool) map[string]bool {
	out := cloneMarked(cur)
	names := map[string]bool{}
	for k := range base {
		names[k] = true
	}
	for k := range mine {
		names[k] = true
	}
	for name := range names {
		if base[name] == mine[name] || cur[name] != base[name] {
			continue
		}
		if mine[name] {
			out[name] = true
		} else {
			delete(out, name)
		}
	}
	return out
}

func cloneDocs(m map[string]docState) map[string]docState {
	out := make(map[string]docState, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// mergeDocs is the record a writer leaves: the record as it is now (cur),
// with each document this writer changed since it loaded (base -> mine)
// written back only where nobody else changed it meanwhile. A newer entry
// from another writer wins; this writer derives it again on its next run.
func mergeDocs(base, mine, cur map[string]docState) map[string]docState {
	out := cloneDocs(cur)
	names := map[string]bool{}
	for k := range base {
		names[k] = true
	}
	for k := range mine {
		names[k] = true
	}
	for name := range names {
		b, inB := base[name]
		m, inM := mine[name]
		if inB == inM && b == m {
			continue // not this writer's change
		}
		if c, inC := cur[name]; inC != inB || c != b {
			continue // another writer changed it since this one loaded
		}
		if inM {
			out[name] = m
		} else {
			delete(out, name)
		}
	}
	return out
}

// adoptSameDir moves the record of another spelling of dir (a Windows
// junction, which Go does not resolve, or any path to the same directory)
// to dir's key, previews with it, so one checkout keeps one record.
func adoptSameDir(root, projectID, dir string) bool {
	fi, err := os.Stat(dir)
	if err != nil {
		return false
	}
	for _, other := range recordedDirs(root, projectID) {
		if sameDir(other, dir) {
			continue
		}
		ofi, err := os.Stat(other)
		if err != nil || !os.SameFile(fi, ofi) {
			continue
		}
		old := recordPath(root, projectID, other)
		rec, ok := readRecordFile(old)
		if !ok {
			continue
		}
		rec.Dir = normDirKeepCase(dir)
		if writeRecordFile(recordPath(root, projectID, dir), rec) != nil {
			return false
		}
		oldKey, newKey := checkoutKey(other)+".", checkoutKey(dir)+"."
		entries, _ := os.ReadDir(recordDir(root, projectID))
		for _, e := range entries {
			if n := e.Name(); strings.HasPrefix(n, oldKey) && strings.HasSuffix(n, ".merge") {
				os.Rename(filepath.Join(recordDir(root, projectID), n),
					filepath.Join(recordDir(root, projectID), newKey+strings.TrimPrefix(n, oldKey)))
			}
		}
		os.Remove(old)
		os.Remove(old + ".lock")
		return true
	}
	return false
}

// normDirKeepCase is the absolute, cleaned directory as the record shows it.
// Links are resolved, which on Windows also expands short (8.3) names, so
// every spelling of one checkout keys the same record.
func normDirKeepCase(dir string) string {
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		dir = real
	}
	return filepath.Clean(dir)
}

// saveRecord writes a checkout's record. A record loaded by loadRecord is
// written back per document (mergeDocs): the checkpoint, the sync and the
// docs commands each load the record, may wait on the hub, and save; a
// save never undoes what another writer recorded meanwhile, such as the
// markers and base of a `docs merge`. The re-read and the write run under
// the record's lock, which is never held across a hub call. The entries
// are written only while the binding still names the hub the record was
// loaded for (rec.hub): otherwise they hold that hub's answers, and the
// save writes only the per-file marker flags and Absent, and returns a
// HubChangedError when an entry changed.
func saveRecord(root, projectID string, rec docRecord) error {
	p := recordPath(root, projectID, rec.Dir)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	var err error
	withRecordLock(p, func() {
		cur, ok := readRecordFile(p)
		if !ok {
			cur = docRecord{Docs: map[string]docState{}}
		}
		out := docRecord{Dir: rec.Dir, Docs: cur.Docs, Absent: cur.Absent}
		if rec.base == nil || rec.Absent != rec.baseAbsent {
			out.Absent = rec.Absent
		}
		out.Marked = mergeMarked(rec.baseMarked, rec.Marked, cur.Marked)
		same := boundNow(root, rec.Dir) == rec.hub
		switch {
		case !same:
			if !sameDocs(rec.base, rec.Docs) {
				err = &HubChangedError{Dir: rec.Dir, Was: rec.hub}
			}
			if out.Absent == cur.Absent && sameMarked(out.Marked, cur.Marked) {
				return // nothing of the file's to write: no record is made or touched
			}
		case rec.base == nil:
			out.Docs = cloneDocs(rec.Docs)
		default:
			out.Docs = mergeDocs(rec.base, rec.Docs, ofHub(cur.Docs, rec.hub))
		}
		if out.Docs == nil {
			out.Docs = map[string]docState{}
		}
		if same {
			out.Docs = stampHub(out.Docs, rec.hub)
			keepOtherHubs(out.Docs, cur.Docs, rec.hub)
		}
		if werr := writeRecordFile(p, out); err == nil {
			err = werr
		}
	})
	return err
}

func sameMarked(a, b map[string]bool) bool {
	a, b = cloneMarked(a), cloneMarked(b)
	if len(a) != len(b) {
		return false
	}
	for k := range a {
		if !b[k] {
			return false
		}
	}
	return true
}

// sameDocs reports whether a writer left the entries it loaded as they were.
func sameDocs(a, b map[string]docState) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if w, ok := b[k]; !ok || w != v {
			return false
		}
	}
	return true
}

// HubChangedError is a checkout whose binding names another hub than the
// one a writer read its record for and asked: what that hub answered is
// neither recorded nor written to the checkout's files.
type HubChangedError struct {
	Dir, Was string
}

func (e *HubChangedError) Error() string {
	was := "the hub it asked"
	if e.Was != "" {
		was = "the hub at " + e.Was
	}
	return fmt.Sprintf("the hub binding of %s changed while aimem worked on it, so what %s answered is not recorded or written there", e.Dir, was)
}

// hubID is the identity of a configured hub, "" for none.
func hubID(h *HubConfig) string {
	if h == nil {
		return ""
	}
	return hubIdentity(h.URL)
}

// StillBinds checks, right before a writer changes a bound file with what
// the hub hub answered, that the checkout dir still binds that hub.
func (c *Client) StillBinds(dir string, hub *HubConfig) error {
	if boundNow(c.root, dir) != hubID(hub) {
		return &HubChangedError{Dir: normDirKeepCase(dir), Was: hubID(hub)}
	}
	return nil
}

// checkoutHub is the identity of the hub the checkout dir binds: its
// configured URL, so an alias renamed in the hub list is the same hub, and
// a binding moved to another hub is a different one. "" when the binding
// does not parse or names no configured hub; records are then read and
// written as they are.
func checkoutHub(root, dir string) string {
	name, err := ident.ProjectHubNameStrict(dir)
	if err != nil {
		return ""
	}
	_, h := ResolveHub(root, name)
	if h == nil {
		return ""
	}
	return hubIdentity(h.URL)
}

// BindingCheckHook, when set, runs right before a writer reads the
// checkout's binding to check it against the hub it asked: after that
// hub's answer, before the write. It is nil in the product; a test sets it
// to change the binding at that moment.
var BindingCheckHook func(dir string)

func boundNow(root, dir string) string {
	if BindingCheckHook != nil {
		BindingCheckHook(dir)
	}
	return checkoutHub(root, dir)
}

// hubIdentity normalises a hub URL: scheme and host case-folded, the
// trailing slash dropped.
func hubIdentity(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return strings.TrimRight(strings.ToLower(raw), "/")
	}
	return strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host) + strings.TrimRight(u.Path, "/")
}

// ofHub is the record as the hub hub sees it: an entry synced with another
// hub is left out, so the document reads as never synced and goes through
// adoption or the own-copy question. Entries without a hub (written before
// 0.22) count as this hub's. With hub "" every entry is kept.
func ofHub(docs map[string]docState, hub string) map[string]docState {
	out := make(map[string]docState, len(docs))
	for k, v := range docs {
		if hub == "" || v.Hub == "" || v.Hub == hub {
			out[k] = v
		}
	}
	return out
}

// keepOtherHubs puts back the entries of other hubs that ofHub left out,
// for every name the write does not hold: a checkout bound back to its
// first hub finds that hub's entries again.
func keepOtherHubs(docs map[string]docState, cur map[string]docState, hub string) {
	if hub == "" {
		return
	}
	for k, v := range cur {
		if _, ok := docs[k]; !ok && v.Hub != "" && v.Hub != hub {
			docs[k] = v
		}
	}
}

// stampHub names the hub on every entry that has none: the hub the
// checkout binds when the entry is written. This is the migration of the
// entries written before 0.22.
func stampHub(docs map[string]docState, hub string) map[string]docState {
	if hub == "" {
		return docs
	}
	for k, v := range docs {
		if v.Hub == "" {
			v.Hub = hub
			docs[k] = v
		}
	}
	return docs
}

// writeRecordFile writes rec, with the per-file marker flag also on every
// entry of the name, where versions before 0.22 read it.
func writeRecordFile(p string, rec docRecord) error {
	docs := make(map[string]docState, len(rec.Docs))
	for k, v := range rec.Docs {
		v.Markers = rec.Marked[k]
		docs[k] = v
	}
	rec.Docs, rec.Marked = docs, cloneMarked(rec.Marked)
	if len(rec.Marked) == 0 {
		rec.Marked = nil
	}
	b, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// withRecordLock runs fn holding the exclusive lock of the record at p.
// The lock is advisory and released by the OS when its holder exits; a
// holder only reads and writes the record, so a wait past recordLockWait
// means something else is wrong, and fn runs without it rather than lose
// the write.
func withRecordLock(p string, fn func()) {
	lf, err := os.OpenFile(p+".lock", os.O_RDWR|os.O_CREATE, 0o600)
	if err == nil {
		defer lf.Close()
		deadline := time.Now().Add(recordLockWait)
		for {
			ok, err := filelock.TryLock(lf)
			if ok {
				defer filelock.Unlock(lf)
			}
			if ok || err != nil || time.Now().After(deadline) {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	fn()
}

// removeRecord drops a checkout's record and its previews.
func removeRecord(root, projectID, dir string) {
	key := checkoutKey(dir)
	entries, _ := os.ReadDir(recordDir(root, projectID))
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), key+".") {
			os.Remove(filepath.Join(recordDir(root, projectID), e.Name()))
		}
	}
}

// recordedDirs lists the checkouts recorded for a project, in the order of
// their keys.
func recordedDirs(root, projectID string) []string {
	entries, _ := os.ReadDir(recordDir(root, projectID))
	var out []string
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".json") || e.IsDir() {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(recordDir(root, projectID), name))
		if err != nil {
			continue
		}
		var rec docRecord
		if json.Unmarshal(bytes.TrimPrefix(raw, []byte("\xef\xbb\xbf")), &rec) == nil && rec.Dir != "" {
			out = append(out, rec.Dir)
		}
	}
	return out
}

// noteUnpublished counts a local text that did not reach the hub: the time
// of the first one, and each different text once.
func (s *docState) noteUnpublished(hash string) {
	if s.Since == "" {
		s.Since = docNow().UTC().Format(time.RFC3339)
	}
	if hash != s.Seen {
		s.Updates++
		s.Seen = hash
	}
}

// published clears what noteUnpublished counted.
func (s *docState) published() {
	s.Since, s.Updates, s.Seen, s.Own, s.Told, s.Repeat, s.Gated = "", 0, "", false, false, 0, ""
}

// DocSaveReplaced keeps a bound file's text that a deliberate pull is about
// to replace, under <state-root>/docsync/<project>/saved/, and returns the
// path. It never overwrites an earlier save.
func (c *Client) DocSaveReplaced(projectID, name string, body []byte) (string, error) {
	if !docNamePattern.MatchString(name) {
		return "", fmt.Errorf("document name %q is not one the hub accepts; nothing saved", name)
	}
	dir := filepath.Join(recordDir(c.root, projectID), "saved")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	stamp := docNow().UTC().Format("20060102T150405Z")
	for i := 0; ; i++ {
		p := filepath.Join(dir, name+"-"+stamp+".md")
		if i > 0 {
			p = filepath.Join(dir, fmt.Sprintf("%s-%s-%d.md", name, stamp, i))
		}
		f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		if _, err := f.Write(body); err != nil {
			f.Close()
			return "", err
		}
		if err := f.Close(); err != nil {
			return "", err
		}
		return p, nil
	}
}

// updateRecord applies fn to the checkout's current record, as the hub
// hub sees it, under its lock and writes it, for the deliberate writers (a
// push, pull or merge the person ran, and the session-start bookkeeping),
// whose change rests on no hub answer older than the record. When the
// binding names another hub at the write, only a marker flag fn set is
// written, and a changed entry gives a HubChangedError.
func (c *Client) updateRecord(projectID, dir, hub string, fn func(rec *docRecord) bool) error {
	c.record(projectID, dir, hub) // migrates, and adopts another spelling's record
	p := recordPath(c.root, projectID, dir)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	var err error
	withRecordLock(p, func() {
		got, ok := readRecordFile(p)
		if !ok {
			got = docRecord{Dir: normDirKeepCase(dir), Docs: map[string]docState{}}
		}
		rec := docRecord{Dir: normDirKeepCase(dir), Docs: ofHub(got.Docs, hub), Absent: got.Absent, Marked: cloneMarked(got.Marked)}
		before := cloneDocs(rec.Docs)
		if !fn(&rec) {
			return
		}
		if boundNow(c.root, dir) != hub {
			if !sameDocs(before, rec.Docs) {
				err = &HubChangedError{Dir: rec.Dir, Was: hub}
			}
			// Only a flag set is written: it withholds the file, while a
			// clear rests on the other hub's answer.
			set := cloneMarked(got.Marked)
			for k := range rec.Marked {
				set[k] = true
			}
			if !sameMarked(got.Marked, set) {
				got.Dir, got.Marked = rec.Dir, set
				if werr := writeRecordFile(p, got); werr != nil {
					err = werr
				}
			}
			return
		}
		rec.Docs = stampHub(rec.Docs, hub)
		keepOtherHubs(rec.Docs, got.Docs, hub)
		err = writeRecordFile(p, rec)
	})
	return err
}

// ErrRecordChanged is an entry another writer changed after this one read
// it; the other writer's entry stays.
var ErrRecordChanged = errors.New("the document's record changed meanwhile; it is left as the other writer recorded it")

// DocSyncRecordIf records the document as synced at rev with hash, and its
// file as free of conflict markers, only while its entry and flag are
// still the ones was read and the binding still names the hub was was read
// for. A writer whose decision rests on a hub answer older than the record
// writes through it, so a merge or push recorded meanwhile wins. It
// returns nil when it recorded, ErrRecordChanged, or a HubChangedError.
func (c *Client) DocSyncRecordIf(projectID, dir, name string, was DocSync, rev int64, hash string) error {
	done := false
	err := c.updateRecord(projectID, dir, was.hub, func(rec *docRecord) bool {
		cur, ok := rec.Docs[name]
		if ok != was.Known || !sameEntry(cur, was.entry) || rec.Marked[name] != was.Markers {
			return false
		}
		rec.Docs[name] = docState{Rev: rev, Hash: hash}
		delete(rec.Marked, name)
		done = true
		return true
	})
	switch {
	case err != nil:
		return err
	case !done:
		return ErrRecordChanged
	}
	os.Remove(previewPath(c.root, projectID, dir, name))
	return nil
}

// sameEntry compares two entries, an entry without a hub matching the same
// entry once its hub was named.
func sameEntry(a, b docState) bool {
	if a.Hub == "" || b.Hub == "" {
		a.Hub, b.Hub = "", ""
	}
	return a == b
}

// SyncHubFile records, per project, the hub this machine's periodic sync
// last reconciled the project's documents with.
const syncHubFile = "sync-hub"

// DocNoteSyncHub records that this machine's sync reconciles the project's
// documents with the hub hubName.
func (c *Client) DocNoteSyncHub(projectID, hubName string) {
	d := recordDir(c.root, projectID)
	if os.MkdirAll(d, 0o700) == nil {
		if cur, err := os.ReadFile(filepath.Join(d, syncHubFile)); err != nil || string(cur) != hubName {
			os.WriteFile(filepath.Join(d, syncHubFile), []byte(hubName), 0o600)
		}
	}
}

// DocOtherSyncHub names the hub this machine's sync last reconciled the
// project's documents with when the checkout dir binds another one, so the
// sync does not reconcile this checkout's documents (the machine holds one
// hub per project). "" when they agree, or nothing is known.
func (c *Client) DocOtherSyncHub(projectID, dir string) (synced, bound string) {
	raw, err := os.ReadFile(filepath.Join(recordDir(c.root, projectID), syncHubFile))
	if err != nil || len(raw) == 0 {
		return "", ""
	}
	name, err := ident.ProjectHubNameStrict(dir)
	if err != nil {
		return "", ""
	}
	bound, _ = ResolveHub(c.root, name)
	if bound == "" || bound == string(raw) {
		return "", ""
	}
	return string(raw), bound
}

// ErrChangedMeanwhile is a bound file that changed between the read a
// writer decided on and its write; the file is left as it is.
var ErrChangedMeanwhile = errors.New("the file changed while aimem was working on it, so it was left as it is")

// ReplaceIfUnchanged writes body to the bound file abs only when the file
// still holds was, the text the caller read and decided on before its hub
// requests; otherwise it returns ErrChangedMeanwhile and writes nothing.
func ReplaceIfUnchanged(root, abs string, was, body []byte) error {
	now, err := confine.ReadFile(root, abs)
	if err != nil {
		return err
	}
	if !bytes.Equal(now, was) {
		return ErrChangedMeanwhile
	}
	return confine.WriteFile(root, abs, body, 0o644)
}

// The labels `aimem docs merge` writes around a conflict (diff3.MergeText
// with the local and hub labels of cmd/aimem docs.go).
const (
	markerLocal = "<<<<<<< local ("
	markerHub   = ">>>>>>> hub rev "
)

// FirstMarkerLine is the first line of body that begins with a conflict
// label `aimem docs merge` writes, "" when there is none. Only a document
// whose record has Markers set is scanned: a document that quotes such
// lines and was never merged by `docs merge` is never refused for them.
func FirstMarkerLine(body []byte) string {
	for _, line := range strings.Split(string(body), "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.HasPrefix(line, markerLocal) || strings.HasPrefix(line, markerHub) {
			return line
		}
	}
	return ""
}

// MarkersError is a document left unpublished while it still holds the
// conflict labels of the `aimem docs merge` that wrote them.
type MarkersError struct {
	Rel, Name, Line string
}

func (e *MarkersError) Error() string {
	return fmt.Sprintf("%s still holds the conflict markers `aimem docs merge %s` wrote (first: %q); resolve them and the next checkpoint publishes it", e.Rel, e.Name, e.Line)
}
