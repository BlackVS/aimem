package hubchan

import (
	"errors"
	"os"
	"strings"
	"testing"

	"aimem/internal/msgstore"
)

// pendingKey is a second key, as a key command writes it into its
// temporary file before the hub takes it.
var pendingKey = msgstore.KeyPrefix + strings.Repeat("Q", 43)

// A key command stopped after the hub took its new key and before the
// rename leaves <key file>.<pid>.tmp with this name's key. A start whose
// claim the hub refuses as key says so then, and only for such a file:
// the temporary file as an input, by each shape it can have.
func TestStartKeyPending(t *testing.T) {
	const pendingLine = "a key command for hub:w1 did not finish after the hub took its new key (or is running now), so the key file holds the earlier key: its owner runs `aimem names hub key w1` again"
	const keyLine = "the key of hub:w1 is refused or its key file cannot be used: its owner sets a new one with `aimem names hub key w1`"
	cases := []struct {
		label string
		temps func(t *testing.T, b *msgstore.HubBinding)
		want  string
	}{
		{"absent", func(*testing.T, *msgstore.HubBinding) {}, keyLine},
		{"this name's key", func(t *testing.T, b *msgstore.HubBinding) {
			writePrivate(t, b.KeyFile+".4242.tmp", msgstore.HubKeyHeader("w1", b.Base)+"\n"+pendingKey+"\n")
		}, pendingLine},
		{"two of this name's", func(t *testing.T, b *msgstore.HubBinding) {
			writePrivate(t, b.KeyFile+".4242.tmp", msgstore.HubKeyHeader("w1", b.Base)+"\n"+pendingKey+"\n")
			writePrivate(t, b.KeyFile+".4343.tmp", msgstore.HubKeyHeader("w1", b.Base)+"\n"+testKey+"\n")
		}, pendingLine},
		{"empty", func(t *testing.T, b *msgstore.HubBinding) {
			writePrivate(t, b.KeyFile+".4242.tmp", "")
		}, keyLine},
		{"truncated after its header", func(t *testing.T, b *msgstore.HubBinding) {
			writePrivate(t, b.KeyFile+".4242.tmp", msgstore.HubKeyHeader("w1", b.Base)+"\n")
		}, keyLine},
		{"truncated in its key", func(t *testing.T, b *msgstore.HubBinding) {
			writePrivate(t, b.KeyFile+".4242.tmp", msgstore.HubKeyHeader("w1", b.Base)+"\n"+pendingKey[:20])
		}, keyLine},
		{"unreadable: a directory in its place", func(t *testing.T, b *msgstore.HubBinding) {
			if err := os.MkdirAll(b.KeyFile+".4242.tmp", 0o700); err != nil {
				t.Fatal(err)
			}
		}, keyLine},
		{"another name's", func(t *testing.T, b *msgstore.HubBinding) {
			writePrivate(t, b.KeyFile+".4242.tmp", msgstore.HubKeyHeader("w2", b.Base)+"\n"+pendingKey+"\n")
		}, keyLine},
		{"another hub's", func(t *testing.T, b *msgstore.HubBinding) {
			writePrivate(t, b.KeyFile+".4242.tmp", msgstore.HubKeyHeader("w1", "https://other.example.test:8443")+"\n"+pendingKey+"\n")
		}, keyLine},
		{"not a pid in its name", func(t *testing.T, b *msgstore.HubBinding) {
			writePrivate(t, b.KeyFile+".x.tmp", msgstore.HubKeyHeader("w1", b.Base)+"\n"+pendingKey+"\n")
		}, keyLine},
	}
	for _, tc := range cases {
		t.Run(tc.label, func(t *testing.T) {
			w := newWorld(t, "")
			b, err := msgstore.FindHubBinding(w.root, w.checkout)
			if err != nil || b == nil {
				t.Fatal(err)
			}
			tc.temps(t, b)
			w.hub.set(routeClaim, refused(403, "key", "the key does not match the hub name w1"))
			line := w.point(sessA, 0, PointStart)
			if !strings.Contains(line, tc.want) {
				t.Fatalf("line %q, want %q", line, tc.want)
			}
			// No shape of the file turns the refusal into a claim.
			f := w.file()
			if f.State != stateLost || f.Handle != "" {
				t.Fatalf("after a refused claim: %+v", f)
			}
			if strings.Contains(line, pendingKey) || strings.Contains(line, testKey) || strings.Contains(line, b.KeyFile) {
				t.Fatalf("the line names a key or a path: %q", line)
			}
			// The start counts the files and changes none of them.
			if tc.label != "absent" && tc.label != "unreadable: a directory in its place" {
				left, _ := os.ReadDir(b.KeyFile[:strings.LastIndexAny(b.KeyFile, `/\`)])
				n := 0
				for _, e := range left {
					if strings.HasSuffix(e.Name(), ".tmp") {
						n++
					}
				}
				if n == 0 {
					t.Fatal("the start removed a temporary file")
				}
			}
			// A tool reports the state as key, the hub's own code.
			_, err = w.ch.Find(w.checkout, sessA, msgstore.FindRequest{})
			var r *msgstore.Refusal
			if !errors.As(err, &r) || r.Kind != "key" || !strings.Contains(r.Reason, "aimem names hub key w1") {
				t.Fatalf("a tool after the refusal: %v", err)
			}
		})
	}
}

// Stop 1: the temporary file holds a key the hub never took, and the key
// file the one it holds. The start claims as before and gives no line.
func TestStartClaimsBesideAPendingKey(t *testing.T) {
	w := newWorld(t, "")
	b, err := msgstore.FindHubBinding(w.root, w.checkout)
	if err != nil || b == nil {
		t.Fatal(err)
	}
	writePrivate(t, b.KeyFile+".4242.tmp", msgstore.HubKeyHeader("w1", b.Base)+"\n"+pendingKey+"\n")
	w.hub.set(routeClaim, claimed(handleA))
	if line := w.point(sessA, 0, PointStart); line != "" {
		t.Fatalf("a claim that succeeded gave %q", line)
	}
	reqs := w.hub.requests(routeClaim)
	if f := w.file(); f.State != stateHeld || len(reqs) != 1 || reqs[0].body["key"] != testKey {
		t.Fatalf("the claim: %+v, %+v", f, reqs)
	}
}

// A pending key beside the key file changes only the hub's key refusal:
// every other refusal keeps its own code and line.
func TestStartOtherRefusalsBesideAPendingKey(t *testing.T) {
	cases := []struct {
		code  string
		reply reply
		line  string
	}{
		{"disabled", refused(403, "disabled", "the hub name w1 is disabled"), "is disabled on the hub"},
		{"held", refused(409, "held", "held"), "held by another session"},
		{"not_found", refused(404, "not_found", "no hub name w1 is registered for you"), "not registered on the hub"},
	}
	for _, tc := range cases {
		t.Run(tc.code, func(t *testing.T) {
			w := newWorld(t, "")
			b, err := msgstore.FindHubBinding(w.root, w.checkout)
			if err != nil || b == nil {
				t.Fatal(err)
			}
			writePrivate(t, b.KeyFile+".4242.tmp", msgstore.HubKeyHeader("w1", b.Base)+"\n"+pendingKey+"\n")
			w.hub.set(routeClaim, tc.reply)
			line := w.point(sessA, 0, PointStart)
			if f := w.file(); f.State != stateLost || f.Lost != tc.code {
				t.Fatalf("the claim file: %+v", f)
			}
			if !strings.Contains(line, tc.line) || strings.Contains(line, "did not finish") {
				t.Fatalf("line %q", line)
			}
		})
	}
}
