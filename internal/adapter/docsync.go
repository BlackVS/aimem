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
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// docState is one document's bookkeeping in one checkout: the revision and
// content hash this checkout last pushed or pulled. A document this
// checkout has never synced has Rev 0. Own marks a never-synced file that
// the hub's retained revisions showed to differ from every one of them, set
// only after that lookup. Since and Updates count what has not reached the
// hub: when the first local change that could not be published was found,
// and how many different local texts were found since; Seen is the hash of
// the last one counted. Told records that the session was given the full
// explanation of an own copy. Markers marks a file `aimem docs merge` left
// with conflict markers: while its text is the one recorded, the sync
// leaves it alone, since the local side of the conflict is only there.
type docState struct {
	Rev     int64  `json:"rev"`
	Hash    string `json:"hash"`
	Own     bool   `json:"own,omitempty"`
	Since   string `json:"since,omitempty"`
	Updates int    `json:"updates,omitempty"`
	Seen    string `json:"seen,omitempty"`
	Told    bool   `json:"told,omitempty"`
	Markers bool   `json:"markers,omitempty"`
}

// synced reports whether this checkout has synced the document.
func (s docState) synced() bool { return s.Rev > 0 && !s.Own }

// docRecord is one checkout's record.
type docRecord struct {
	Dir  string              `json:"dir"`
	Docs map[string]docState `json:"docs"`
}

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
// the checkout, so `git add` never picks one up.
func previewPath(root, projectID, dir, name string) string {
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
// project, and removes the old files either way. Every other checkout
// starts as never synced, so it goes through adoption or the own-copy
// question, never through a publish against another checkout's revision.
func migrateLegacy(root, projectID string, binds func(dir string) bool) {
	raw, err := os.ReadFile(legacyPath(root, projectID))
	if err != nil {
		return
	}
	dirRaw, _ := os.ReadFile(legacyDirPath(root, projectID))
	dir := strings.TrimSpace(string(dirRaw))
	if dir != "" && binds(dir) {
		if _, err := os.Stat(recordPath(root, projectID, dir)); os.IsNotExist(err) {
			docs := map[string]docState{}
			json.Unmarshal(bytes.TrimPrefix(raw, []byte("\xef\xbb\xbf")), &docs)
			saveRecord(root, projectID, docRecord{Dir: dir, Docs: docs})
		}
	}
	os.Remove(legacyPath(root, projectID))
	os.Remove(legacyDirPath(root, projectID))
}

// loadRecord reads the record of the checkout dir; an absent or unreadable
// one is empty, so every document reads as never synced.
func loadRecord(root, projectID, dir string) docRecord {
	rec := docRecord{Dir: normDirKeepCase(dir), Docs: map[string]docState{}}
	raw, err := os.ReadFile(recordPath(root, projectID, dir))
	if err != nil {
		return rec
	}
	var got docRecord
	if json.Unmarshal(bytes.TrimPrefix(raw, []byte("\xef\xbb\xbf")), &got) == nil && got.Docs != nil {
		rec.Docs = got.Docs
	}
	return rec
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

func saveRecord(root, projectID string, rec docRecord) {
	p := recordPath(root, projectID, rec.Dir)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return
	}
	b, err := json.Marshal(rec)
	if err != nil {
		return
	}
	tmp := p + ".tmp"
	if os.WriteFile(tmp, b, 0o600) == nil {
		os.Rename(tmp, p)
	}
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
	s.Since, s.Updates, s.Seen, s.Own, s.Told = "", 0, "", false, false
}

// DocSaveReplaced keeps a bound file's text that a deliberate pull is about
// to replace, under <state-root>/docsync/<project>/saved/, and returns the
// path. It never overwrites an earlier save.
func (c *Client) DocSaveReplaced(projectID, name string, body []byte) (string, error) {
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
