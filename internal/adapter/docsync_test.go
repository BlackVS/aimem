package adapter

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The record of a recorded checkout that is missing is kept, with the time
// it was first found missing, until DocAbsentKeep has passed on the
// records' clock.
func TestDocRecordOfAMissingCheckoutIsKeptForDocAbsentKeep(t *testing.T) {
	root, dir := t.TempDir(), t.TempDir()
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	docNow = func() time.Time { return now }
	t.Cleanup(func() { docNow = time.Now })
	d := normDirKeepCase(dir)
	saveRecord(root, "p", docRecord{Dir: d, Docs: map[string]docState{"D": {Rev: 3, Hash: "h"}}})
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	c := NewClient(root)
	kept := func() (docRecord, bool) {
		return readRecordFile(recordPath(root, "p", d))
	}

	if dirs := c.docDirs("p", true); len(dirs) != 0 {
		t.Fatalf("the missing checkout was walked: %v", dirs)
	}
	rec, ok := kept()
	if !ok || rec.Absent != now.Format(time.RFC3339) || rec.Docs["D"].Rev != 3 {
		t.Fatalf("first found missing: %+v %v", rec, ok)
	}
	start := now
	now = start.Add(29 * 24 * time.Hour)
	c.docDirs("p", true)
	if rec, ok := kept(); !ok || rec.Docs["D"].Rev != 3 {
		t.Fatalf("dropped after 29 days missing: %+v %v", rec, ok)
	}
	now = start.Add(30*24*time.Hour + time.Minute)
	c.docDirs("p", true)
	if _, ok := kept(); ok {
		t.Fatal("kept after 30 days missing")
	}
}

// A writer that loaded the record before another writer changed one of
// its documents writes back only its own change.
func TestDocRecordSaveWritesBackOnlyItsOwnChanges(t *testing.T) {
	root, dir := t.TempDir(), t.TempDir()
	saveRecord(root, "p", docRecord{Dir: normDirKeepCase(dir), Docs: map[string]docState{
		"A": {Rev: 1, Hash: "a1"}, "B": {Rev: 1, Hash: "b1"}}})
	slow := loadRecord(root, "p", dir, checkoutHub(root, dir)) // a checkpoint, about to wait on the hub
	other := loadRecord(root, "p", dir, checkoutHub(root, dir))
	other.Docs["A"] = docState{Rev: 2, Hash: "a2"}
	other.Marked["A"] = true
	saveRecord(root, "p", other)
	st := slow.Docs["A"]
	st.noteUnpublished("x")
	slow.Docs["A"] = st
	slow.Docs["B"] = docState{Rev: 5, Hash: "b5"}
	saveRecord(root, "p", slow)
	got := loadRecord(root, "p", dir, checkoutHub(root, dir))
	if got.Docs["A"] != (docState{Rev: 2, Hash: "a2"}) || !got.Marked["A"] {
		t.Fatalf("the other writer's change was undone: %+v %v", got.Docs["A"], got.Marked)
	}
	if got.Docs["B"] != (docState{Rev: 5, Hash: "b5"}) {
		t.Fatalf("this writer's own change was lost: %+v", got.Docs["B"])
	}
}

// A document name only builds a file name under the state directory when
// it matches the hub's pattern, whatever a hub or a command line gives.
func TestDocNamesNeverLeaveTheDocsyncDirectory(t *testing.T) {
	root := t.TempDir()
	c := NewClient(root)
	for _, n := range []string{"../x", `..\x`, "C:x", "a/b", "..", ".", "", "x y", "SESSION-STATE/../x"} {
		if p := previewPath(root, "p", t.TempDir(), n); p != "" {
			t.Errorf("preview path for %q: %s", n, p)
		}
		if p, err := c.DocSaveReplaced("p", n, []byte("t")); err == nil {
			t.Errorf("saved %q at %s", n, p)
		}
	}
	p, err := c.DocSaveReplaced("p", "SESSION-STATE", []byte("t"))
	if err != nil || filepath.Dir(p) != filepath.Join(root, "docsync", "p", "saved") {
		t.Fatalf("a valid name: %s %v", p, err)
	}
	filepath.WalkDir(root, func(path string, e fs.DirEntry, err error) error {
		if err == nil && !e.IsDir() && !strings.HasPrefix(path, filepath.Join(root, "docsync", "p")) {
			t.Errorf("a file outside the project's docsync directory: %s", path)
		}
		return nil
	})
}

// A legacy record whose replacement could not be written stays, with its
// base, for the next run.
func TestDocLegacyRecordKeptWhenTheNewOneFails(t *testing.T) {
	root, dir := t.TempDir(), t.TempDir()
	os.MkdirAll(filepath.Join(root, "docsync"), 0o700)
	os.WriteFile(legacyPath(root, "p"), []byte(`{"D":{"rev":7,"hash":"h7"}}`), 0o600)
	os.WriteFile(legacyDirPath(root, "p"), []byte(dir+"\n"), 0o600)
	blocker := recordPath(root, "p", dir) + ".tmp"
	os.MkdirAll(blocker, 0o700) // the new record's write fails
	migrateLegacy(root, "p", func(string) bool { return true })
	if _, err := os.Stat(legacyPath(root, "p")); err != nil {
		t.Fatal("the legacy record was removed although its replacement was not written")
	}
	os.Remove(blocker)
	migrateLegacy(root, "p", func(string) bool { return true })
	if got := loadRecord(root, "p", dir, checkoutHub(root, dir)).Docs["D"]; got.Rev != 7 || got.Hash != "h7" {
		t.Fatalf("the retried migration: %+v", got)
	}
	if _, err := os.Stat(legacyPath(root, "p")); err == nil {
		t.Fatal("the legacy record stayed after the migration")
	}
}

// A migration whose look at the new record fails for another reason than
// "no such file" keeps the old files, with their base.
func TestDocLegacyRecordKeptWhenTheLookFails(t *testing.T) {
	root, dir := t.TempDir(), t.TempDir()
	os.MkdirAll(filepath.Join(root, "docsync"), 0o700)
	os.WriteFile(legacyPath(root, "p"), []byte(`{"D":{"rev":7,"hash":"h7"}}`), 0o600)
	os.WriteFile(legacyDirPath(root, "p"), []byte(dir+"\n"), 0o600)
	statRecord = func(string) (fs.FileInfo, error) { return nil, fs.ErrPermission }
	defer func() { statRecord = os.Stat }()
	migrateLegacy(root, "p", func(string) bool { return true })
	if _, err := os.Stat(legacyPath(root, "p")); err != nil {
		t.Fatal("the legacy record was removed although the new record's state was not known")
	}
}

// A record entry names the hub it was synced with: one of another hub reads
// as never synced, and one written before 0.22 (no hub) is the hub the
// checkout binds now, named on the next write.
func TestDocRecordEntriesNameTheirHub(t *testing.T) {
	root, dir := t.TempDir(), t.TempDir()
	os.WriteFile(filepath.Join(dir, ".aimem.json"), []byte(`{"project":"p","hub":"one"}`), 0o644)
	hubs := map[string]*HubConfig{"one": {URL: "https://One.example:8440/", Token: "t"}, "two": {URL: "https://two.example:8440", Token: "t"}}
	if err := SaveHubs(root, hubs, "one"); err != nil {
		t.Fatal(err)
	}
	p := recordPath(root, "p", dir)
	os.MkdirAll(filepath.Dir(p), 0o700)
	os.WriteFile(p, []byte(`{"dir":`+strconvQuote(normDirKeepCase(dir))+`,"docs":{"OLD":{"rev":3,"hash":"h3"},"TWO":{"rev":5,"hash":"h5","hub":"https://two.example:8440"}}}`), 0o600)
	rec := loadRecord(root, "p", dir, checkoutHub(root, dir))
	if rec.Docs["OLD"].Rev != 3 {
		t.Fatalf("an entry from before 0.22 is not this hub's: %+v", rec.Docs)
	}
	if _, ok := rec.Docs["TWO"]; ok {
		t.Fatalf("an entry of another hub reads as synced: %+v", rec.Docs)
	}
	rec.Docs["NEW"] = docState{Rev: 1, Hash: "n"}
	saveRecord(root, "p", rec)
	got, _ := readRecordFile(p)
	if got.Docs["OLD"].Hub != "https://one.example:8440" || got.Docs["NEW"].Hub != "https://one.example:8440" {
		t.Fatalf("the entries were not named with the bound hub: %+v", got.Docs)
	}
	// An alias renamed in the hub list is the same hub.
	os.WriteFile(filepath.Join(dir, ".aimem.json"), []byte(`{"project":"p","hub":"renamed"}`), 0o644)
	SaveHubs(root, map[string]*HubConfig{"renamed": hubs["one"], "two": hubs["two"]}, "renamed")
	if rec := loadRecord(root, "p", dir, checkoutHub(root, dir)); rec.Docs["OLD"].Rev != 3 {
		t.Fatalf("a renamed alias read as another hub: %+v", rec.Docs)
	}
	// Rebound to the other hub: this hub's entries read as never synced.
	os.WriteFile(filepath.Join(dir, ".aimem.json"), []byte(`{"project":"p","hub":"two"}`), 0o644)
	rec = loadRecord(root, "p", dir, checkoutHub(root, dir))
	if len(rec.Docs) != 1 || rec.Docs["TWO"].Rev != 5 {
		t.Fatalf("after the rebind, the record as hub two sees it: %+v", rec.Docs)
	}
	// A write under hub two keeps hub one's entries for its return.
	rec.Docs["THREE"] = docState{Rev: 1, Hash: "t"}
	saveRecord(root, "p", rec)
	os.WriteFile(filepath.Join(dir, ".aimem.json"), []byte(`{"project":"p","hub":"renamed"}`), 0o644)
	if rec := loadRecord(root, "p", dir, checkoutHub(root, dir)); rec.Docs["OLD"].Rev != 3 || rec.Docs["NEW"].Rev != 1 {
		t.Fatalf("a write under another hub dropped this hub's entries: %+v", rec.Docs)
	}
}

func strconvQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// The old record is kept when the file naming its checkout cannot be read
// (an error other than its absence).
func TestDocLegacyRecordKeptWhenItsDirectoryFileCannotBeRead(t *testing.T) {
	root := t.TempDir()
	os.MkdirAll(legacyDirPath(root, "p"), 0o700) // reads fail with an error other than "no such file"
	os.WriteFile(legacyPath(root, "p"), []byte(`{"D":{"rev":7,"hash":"h7"}}`), 0o600)
	migrateLegacy(root, "p", func(string) bool { return true })
	if _, err := os.Stat(legacyPath(root, "p")); err != nil {
		t.Fatal("the legacy record was removed although its checkout could not be read")
	}
}

// The conflict-marker flag is the file's: an entry of another hub, or one
// from before 0.22, carries it to every hub's view, a write keeps it on
// every entry of the name (where older versions read it), and clearing it
// clears it there too.
func TestDocMarkersFlagBelongsToTheFile(t *testing.T) {
	root, dir := t.TempDir(), t.TempDir()
	os.WriteFile(filepath.Join(dir, ".aimem.json"), []byte(`{"project":"p","hub":"two"}`), 0o644)
	hubs := map[string]*HubConfig{"one": {URL: "https://one.example", Token: "t"}, "two": {URL: "https://two.example", Token: "t"}}
	if err := SaveHubs(root, hubs, "one"); err != nil {
		t.Fatal(err)
	}
	p := recordPath(root, "p", dir)
	os.MkdirAll(filepath.Dir(p), 0o700)
	os.WriteFile(p, []byte(`{"dir":`+strconvQuote(normDirKeepCase(dir))+`,"docs":{"D":{"rev":3,"hash":"h3","markers":true,"hub":"https://one.example"}}}`), 0o600)
	rec := loadRecord(root, "p", dir, checkoutHub(root, dir))
	if _, ok := rec.Docs["D"]; ok || !rec.Marked["D"] {
		t.Fatalf("the second hub's view: %+v %v", rec.Docs, rec.Marked)
	}
	rec.Docs["D"] = docState{Rev: 1, Hash: "x"}
	if err := saveRecord(root, "p", rec); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(p)
	var got docRecord
	json.Unmarshal(raw, &got)
	if got.Docs["D"].Hub != "https://two.example" || !got.Marked["D"] {
		t.Fatalf("after the write: %s", raw)
	}
	for _, v := range got.Docs {
		if !v.Markers {
			t.Fatalf("an entry lost the flag older versions read: %s", raw)
		}
	}
	rec = loadRecord(root, "p", dir, checkoutHub(root, dir))
	delete(rec.Marked, "D")
	saveRecord(root, "p", rec)
	raw, _ = os.ReadFile(p)
	if strings.Contains(string(raw), "markers") || strings.Contains(string(raw), "marked") {
		t.Fatalf("the cleared flag stayed: %s", raw)
	}
}

// A writer that read the record for one hub records nothing once the
// binding names another, except the file's marker flag.
func TestDocRecordWriteForAnotherHubIsRefused(t *testing.T) {
	root, dir := t.TempDir(), t.TempDir()
	os.WriteFile(filepath.Join(dir, ".aimem.json"), []byte(`{"project":"p","hub":"one"}`), 0o644)
	hubs := map[string]*HubConfig{"one": {URL: "https://one.example", Token: "t"}, "two": {URL: "https://two.example", Token: "t"}}
	if err := SaveHubs(root, hubs, "one"); err != nil {
		t.Fatal(err)
	}
	rec := loadRecord(root, "p", dir, checkoutHub(root, dir))
	os.WriteFile(filepath.Join(dir, ".aimem.json"), []byte(`{"project":"p","hub":"two"}`), 0o644)
	rec.Docs["D"] = docState{Rev: 1, Hash: "x"}
	rec.Marked["E"] = true
	var hc *HubChangedError
	if err := saveRecord(root, "p", rec); !errors.As(err, &hc) {
		t.Fatalf("the save: %v", err)
	}
	got, _ := readRecordFile(recordPath(root, "p", dir))
	if len(got.Docs) != 0 || !got.Marked["E"] {
		t.Fatalf("after the refused save: %+v", got)
	}
	c := NewClient(root)
	was := c.DocSyncAt("p", dir, "D", hubs["one"])
	if err := c.DocSyncRecordIf("p", dir, "D", was, 2, "y"); !errors.As(err, &hc) {
		t.Fatalf("DocSyncRecordIf: %v", err)
	}
	if err := c.DocSyncRecordMarkers("p", dir, "F", c.DocSyncAt("p", dir, "F", hubs["one"]), 2, "y"); !errors.As(err, &hc) {
		t.Fatalf("DocSyncRecordMarkers: %v", err)
	}
	if st := c.DocSyncOf("p", dir, "F"); !st.Markers || st.Known {
		t.Fatalf("the merge's flag: %+v", st)
	}
	// A record refused for the other hub never clears a flag: the clear
	// rests on that hub's answer.
	if err := c.DocSyncRecordIf("p", dir, "F", c.DocSyncAt("p", dir, "F", hubs["one"]), 3, "z"); !errors.As(err, &hc) {
		t.Fatalf("DocSyncRecordIf over the flag: %v", err)
	}
	if st := c.DocSyncOf("p", dir, "F"); !st.Markers {
		t.Fatalf("a refused record cleared the flag: %+v", st)
	}
	if err := c.StillBinds(dir, hubs["one"]); !errors.As(err, &hc) {
		t.Fatalf("StillBinds: %v", err)
	}
}

// A save refused for another hub, with nothing of the file's to write,
// makes no record: a migration retried later still finds none.
func TestDocRefusedSaveMakesNoRecord(t *testing.T) {
	root, dir := t.TempDir(), t.TempDir()
	os.WriteFile(filepath.Join(dir, ".aimem.json"), []byte(`{"project":"p","hub":"one"}`), 0o644)
	hubs := map[string]*HubConfig{"one": {URL: "https://one.example", Token: "t"}, "two": {URL: "https://two.example", Token: "t"}}
	if err := SaveHubs(root, hubs, "one"); err != nil {
		t.Fatal(err)
	}
	rec := docRecord{Dir: normDirKeepCase(dir), Docs: map[string]docState{"D": {Rev: 1, Hash: "x"}}, hub: checkoutHub(root, dir)}
	os.WriteFile(filepath.Join(dir, ".aimem.json"), []byte(`{"project":"p","hub":"two"}`), 0o644)
	var hc *HubChangedError
	if err := saveRecord(root, "p", rec); !errors.As(err, &hc) {
		t.Fatalf("the save: %v", err)
	}
	if _, err := os.Stat(recordPath(root, "p", dir)); err == nil {
		t.Fatal("a refused save made a record")
	}
}
