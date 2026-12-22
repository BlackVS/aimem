package msgstore

import (
	"errors"
	"strings"
	"testing"
)

// version9Hub is a hub store as H1's schema 9 left it: w1 registered for
// hubOwner with hubKey and claimed by hubSess1, step 10 taken out.
func version9Hub(t *testing.T) (string, string) {
	t.Helper()
	root := t.TempDir()
	s, err := OpenHub(root)
	if err != nil {
		t.Fatal(err)
	}
	keyedHub(t, s, "w1")
	if _, err := s.HubClaim("w1", hubKey, hubSess1, false, hubOwner); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(rollBack10 + `PRAGMA user_version = 9`); err != nil {
		t.Fatal(err)
	}
	s.Close()
	return root, HubPath(root)
}

// The step from H1's schema 9: the claim and its generation stay, and its
// session can no longer act, since its claim has no handle (comment 907,
// H5); a claim made again issues one.
func TestMigrate10FromVersion9KeepsTheClaim(t *testing.T) {
	root, path := version9Hub(t)
	_, before := fileState(t, path)
	s, err := OpenHub(root)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	v, after := fileState(t, path)
	if v != schemaVersion || after != before {
		t.Fatalf("version %d with rows\n%s\nwant %d with\n%s", v, after, schemaVersion, before)
	}
	var digest, key, point, items string
	var gen int64
	if err := s.db.QueryRow(`SELECT handle_digest, fetch_key, fetch_generation, fetch_point, fetch_items FROM claims WHERE name = 'w1'`).Scan(&digest, &key, &gen, &point, &items); err != nil {
		t.Fatal(err)
	}
	if digest != "" || key != "" || gen != 0 || point != "" || items != "" {
		t.Fatalf("the new columns start as %q %q %d %q %q", digest, key, gen, point, items)
	}
	_, err = s.HubDeliver("w1", hubSess1, "", hubOwner, DeliverRequest{Point: PointPrompt}, "k")
	if refusalKind(err) != "not_holder" {
		t.Fatalf("a claim made before handles acted: %v", err)
	}
	n, err := s.HubClaim("w1", hubKey, hubSess1, false, hubOwner)
	if err != nil || n.Claim != 1 || n.Handle == "" {
		t.Fatalf("the claim made again: %+v, %v", n, err)
	}
	if _, err := s.HubDeliver("w1", hubSess1, n.Handle, hubOwner, DeliverRequest{Point: PointPrompt}, "k"); err != nil {
		t.Fatalf("the new handle: %v", err)
	}
}

// One interruption of the step leaves version 9 with its rows, and the next
// open completes it.
func TestMigrate10StopBeforeCommitLeavesVersion9(t *testing.T) {
	root, path := version9Hub(t)
	_, before := fileState(t, path)
	beforeMigrateCommit = func() error { return errors.New("stopped before the commit") }
	_, err := OpenHub(root)
	beforeMigrateCommit = nil
	if err == nil || !strings.Contains(err.Error(), "stopped before the commit") {
		t.Fatalf("open = %v, want the stop", err)
	}
	if v, after := fileState(t, path); v != 9 || after != before {
		t.Fatalf("after a stop the file is at %d with rows\n%s", v, after)
	}
	s, err := OpenHub(root)
	if err != nil {
		t.Fatalf("the next open: %v", err)
	}
	s.Close()
	if v, after := fileState(t, path); v != schemaVersion || after != before {
		t.Fatalf("the next open left %d with rows\n%s", v, after)
	}
}

// Each step is one-way: a binary reads a file of a later version as newer
// and refuses it. The check is the store's own, so this holds the version
// number it compares.
func TestMigrateIsOneWay(t *testing.T) {
	if schemaVersion != 13 {
		t.Fatalf("schemaVersion %d", schemaVersion)
	}
	root, _ := version9Hub(t)
	s, err := OpenHub(root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`PRAGMA user_version = 14`); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if _, err := OpenHub(root); err == nil || !strings.Contains(err.Error(), "has schema 14, newer than this binary's 13") {
		t.Fatalf("a newer file: %v", err)
	}
}
