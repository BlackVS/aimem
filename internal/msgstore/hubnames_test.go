package msgstore

import (
	"bytes"
	"errors"
	"os"
	"strings"
	"testing"
)

var (
	hubAdmin = HubActor{Admin: true, Label: "env"}
	hubOwner = HubActor{UserID: "u-owner", TokenID: "t-owner"}
	hubOther = HubActor{UserID: "u-other", TokenID: "t-other"}
)

const (
	hubKey   = "aimem-name-key-AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8"
	hubKey2  = "aimem-name-key-ZGVmZ2hpamtsbW5vcHFyc3R1dnd4eXp7fH1-f4CBgoM"
	hubSess1 = "sess-one"
	hubSess2 = "sess-two"
)

func openHub(t *testing.T) (*Store, string) {
	t.Helper()
	root := t.TempDir()
	s, err := OpenHub(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s, root
}

// keyedHub registers name for hubOwner and sets hubKey.
func keyedHub(t *testing.T, s *Store, name string) {
	t.Helper()
	if _, err := s.HubRegister(name, "codex", "the worker", hubOwner.UserID, hubAdmin); err != nil {
		t.Fatal(err)
	}
	if _, err := s.HubSetKey(name, Digest(hubKey), hubOwner); err != nil {
		t.Fatal(err)
	}
}

func refusalKind(err error) string {
	var r *Refusal
	if errors.As(err, &r) {
		return r.Kind
	}
	if err == nil {
		return ""
	}
	return "error: " + err.Error()
}

// noSecret fails when text holds the key or its digest.
func noSecret(t *testing.T, where, text string) {
	t.Helper()
	for _, k := range []string{hubKey, hubKey2} {
		if strings.Contains(text, k) || strings.Contains(text, Digest(k)) {
			t.Fatalf("%s repeats a key or its digest: %s", where, text)
		}
	}
}

func TestHubCallsRefusedOnTheLocalStore(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.HubRegister("w1", "codex", "r", "u", hubAdmin); err == nil {
		t.Fatal("the local store registered a hub name")
	}
	if _, err := s.HubClaim("w1", hubKey, hubSess1, false, hubOwner); err == nil {
		t.Fatal("the local store claimed a hub name")
	}
}

// TestHubAndLocalSeeOnlyTheirOwnRows registers one name string in both
// stores, and forges a row of the other registry into each file.
func TestHubAndLocalSeeOnlyTheirOwnRows(t *testing.T) {
	root := t.TempDir()
	local, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer local.Close()
	hub, err := OpenHub(root)
	if err != nil {
		t.Fatal(err)
	}
	defer hub.Close()
	if _, err := local.Register(NewName{Name: "both", Client: "codex", Role: "r", KeyDigest: Digest("local-key")}, "osuser", "host"); err != nil {
		t.Fatal(err)
	}
	keyedHub(t, hub, "both")
	if n, err := local.Get("both"); err != nil || n.Registry != RegistryLocal || n.Address != "local:both" {
		t.Fatalf("local reads %+v, %v", n, err)
	}
	if n, err := hub.HubGet("both", hubOwner); err != nil || n.Registry != RegistryHub || n.Address != "hub:both" || n.Owner != hubOwner.UserID {
		t.Fatalf("hub reads %+v, %v", n, err)
	}
	// A claim on one does not touch the other.
	if _, err := hub.HubClaim("both", hubKey, hubSess1, false, hubOwner); err != nil {
		t.Fatal(err)
	}
	if n, _ := local.Get("both"); n.Holder != "" {
		t.Fatalf("the hub claim reached the local row: %+v", n)
	}
	// Forged rows of the other registry are not names to either store.
	if _, err := local.db.Exec(`INSERT INTO names(name, registry, owner, client, host, checkout, role, state, key_digest, key_generation, created_at, updated_at) VALUES('forged','hub','u-owner','codex','','','r','active',?,1,'t','t')`, Digest(hubKey)); err != nil {
		t.Fatal(err)
	}
	if _, err := local.db.Exec(`INSERT INTO claims(name, holder, generation, claimed_at) VALUES('forged',?,1,'t')`, hubSess1); err != nil {
		t.Fatal(err)
	}
	if _, err := hub.db.Exec(`INSERT INTO names(name, registry, owner, client, host, checkout, role, state, key_digest, key_generation, created_at, updated_at) VALUES('forgedl','local','u-owner','codex','','','r','active',?,1,'t','t')`, Digest(hubKey)); err != nil {
		t.Fatal(err)
	}
	if _, err := hub.db.Exec(`INSERT INTO claims(name, holder, generation, claimed_at) VALUES('forgedl','',0,'')`); err != nil {
		t.Fatal(err)
	}
	if _, err := local.Get("forged"); refusalKind(err) != "not_found" {
		t.Fatalf("local Get of a hub row = %v", err)
	}
	if _, err := local.Claim("forged", hubKey, hubSess1, false); refusalKind(err) != "not_found" {
		t.Fatalf("local Claim of a hub row = %v", err)
	}
	if _, err := local.SetState("forged", "disabled"); refusalKind(err) != "not_found" {
		t.Fatalf("local SetState of a hub row = %v", err)
	}
	if _, err := local.SetKey("forged", ""); refusalKind(err) != "not_found" {
		t.Fatalf("local SetKey of a hub row = %v", err)
	}
	if ok, _, err := local.Holds("forged", hubSess1); ok || err != nil {
		t.Fatalf("local Holds of a hub row = %v, %v", ok, err)
	}
	if list, _ := local.List(); len(list) != 1 || list[0].Name != "both" {
		t.Fatalf("local List = %+v", list)
	}
	if _, err := local.SetWake("forged", true, "osuser"); refusalKind(err) != "not_found" {
		t.Fatalf("local SetWake of a hub row = %v", err)
	}
	if ws, err := local.WakeSettings(""); err != nil || len(ws) != 1 || ws[0].Name != "both" {
		t.Fatalf("local WakeSettings = %+v, %v", ws, err)
	}
	if _, err := hub.HubGet("forgedl", hubAdmin); refusalKind(err) != "not_found" {
		t.Fatalf("hub Get of a local row = %v", err)
	}
	if _, err := hub.HubClaim("forgedl", hubKey, hubSess1, false, hubOwner); refusalKind(err) != "not_found" {
		t.Fatalf("hub Claim of a local row = %v", err)
	}
	if _, err := hub.HubSetKey("forgedl", Digest(hubKey2), hubOwner); refusalKind(err) != "not_found" {
		t.Fatalf("hub SetKey of a local row = %v", err)
	}
	if _, err := hub.HubSetState("forgedl", "disabled", hubAdmin); refusalKind(err) != "not_found" {
		t.Fatalf("hub SetState of a local row = %v", err)
	}
	if list, _, _ := hub.HubList(hubAdmin, HubPage{}); len(list) != 1 || list[0].Name != "both" {
		t.Fatalf("hub List = %+v", list)
	}
}

// TestHubActorsByAction is the credential-by-action table at the store:
// the administrator, the owner's token and another user's token. The
// credential kinds the store never sees (read-only, project-scoped, peer,
// none, revoked) are the server's rows.
func TestHubActorsByAction(t *testing.T) {
	type row struct {
		action string
		do     func(s *Store, by HubActor) error
		allow  map[string]bool // by actor label
	}
	actors := map[string]HubActor{"admin": hubAdmin, "owner": hubOwner, "other": hubOther}
	rows := []row{
		{"disable", func(s *Store, by HubActor) error { _, err := s.HubSetState("w1", "disabled", by); return err }, map[string]bool{"admin": true}},
		{"enable", func(s *Store, by HubActor) error { _, err := s.HubSetState("w1", "active", by); return err }, map[string]bool{"admin": true}},
		{"set key", func(s *Store, by HubActor) error { _, err := s.HubSetKey("w1", Digest(hubKey2), by); return err }, map[string]bool{"owner": true}},
		{"revoke key", func(s *Store, by HubActor) error { _, err := s.HubRevokeKey("w1", by); return err }, map[string]bool{"admin": true, "owner": true}},
		{"claim", func(s *Store, by HubActor) error { _, err := s.HubClaim("w1", hubKey, hubSess1, false, by); return err }, map[string]bool{"owner": true}},
		{"release", func(s *Store, by HubActor) error {
			if _, err := s.HubClaim("w1", hubKey, hubSess1, false, hubOwner); err != nil {
				return err
			}
			_, err := s.HubRelease("w1", hubKey, hubSess1, by)
			return err
		}, map[string]bool{"owner": true}},
		{"show", func(s *Store, by HubActor) error { _, err := s.HubGet("w1", by); return err }, map[string]bool{"admin": true, "owner": true}},
		{"events", func(s *Store, by HubActor) error { _, _, err := s.HubEvents("w1", by, HubPage{}); return err }, map[string]bool{"admin": true, "owner": true}},
	}
	for _, r := range rows {
		for label, by := range actors {
			t.Run(r.action+"/"+label, func(t *testing.T) {
				s, _ := openHub(t)
				keyedHub(t, s, "w1")
				err := r.do(s, by)
				if r.allow[label] {
					if err != nil {
						t.Fatalf("refused: %v", err)
					}
					return
				}
				// Refused as if the name did not exist, with the same
				// text as an unregistered name.
				if refusalKind(err) != "not_found" {
					t.Fatalf("got %v, want the unknown name's answer", err)
				}
				_, unreg := s.HubGet("nosuch", hubAdmin)
				if strings.ReplaceAll(err.Error(), "w1", "X") != strings.ReplaceAll(unreg.Error(), "nosuch", "X") {
					t.Fatalf("refusal %q differs from the unregistered name's %q", err, unreg)
				}
			})
		}
	}
	t.Run("list", func(t *testing.T) {
		s, _ := openHub(t)
		keyedHub(t, s, "w1")
		if _, err := s.HubRegister("w2", "codex", "r", hubOther.UserID, hubAdmin); err != nil {
			t.Fatal(err)
		}
		for label, want := range map[string]string{"admin": "w1,w2", "owner": "w1", "other": "w2"} {
			list, _, err := s.HubList(actors[label], HubPage{})
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, n := range list {
				got = append(got, n.Name)
			}
			if strings.Join(got, ",") != want {
				t.Fatalf("%s lists %v, want %s", label, got, want)
			}
		}
	})
}

// TestHubClaimByStateAndKey is the name-state-by-key table for a claim
// with the owner's token, and the five events that end a claim.
func TestHubClaimByStateAndKey(t *testing.T) {
	t.Run("unregistered", func(t *testing.T) {
		s, _ := openHub(t)
		if _, err := s.HubClaim("w1", hubKey, hubSess1, false, hubOwner); refusalKind(err) != "not_found" {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("active with no key", func(t *testing.T) {
		s, _ := openHub(t)
		if _, err := s.HubRegister("w1", "codex", "r", hubOwner.UserID, hubAdmin); err != nil {
			t.Fatal(err)
		}
		_, err := s.HubClaim("w1", hubKey, hubSess1, false, hubOwner)
		if refusalKind(err) != "key" || !strings.Contains(err.Error(), "has no key") {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("a key that is not a name key, even with its digest stored", func(t *testing.T) {
		s, _ := openHub(t)
		if _, err := s.HubRegister("w1", "codex", "r", hubOwner.UserID, hubAdmin); err != nil {
			t.Fatal(err)
		}
		// 40 characters and three line breaks have a key's length, and the
		// decoder skips line breaks: 30 bytes are no key.
		forty := strings.TrimPrefix(hubKey, KeyPrefix)[:40]
		for _, odd := range []string{"short", KeyPrefix + "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", hubKey + "=", strings.ToUpper(hubKey),
			KeyPrefix + forty + "\n\n\n", KeyPrefix + forty + "\r\r\r", KeyPrefix + forty + "\r\n\n", KeyPrefix + forty[:20] + "\n\r\n" + forty[20:]} {
			if _, err := s.HubSetKey("w1", Digest(odd), hubOwner); err != nil {
				t.Fatal(err)
			}
			if _, err := s.HubClaim("w1", odd, hubSess1, false, hubOwner); refusalKind(err) != "key" || !strings.Contains(err.Error(), "does not match") {
				t.Fatalf("claim with %q: %v", odd, err)
			}
			if _, err := s.HubRelease("w1", odd, hubSess1, hubOwner); refusalKind(err) != "key" {
				t.Fatalf("release with %q: %v", odd, err)
			}
		}
	})
	t.Run("free, then held by this session, then released and taken back", func(t *testing.T) {
		s, _ := openHub(t)
		keyedHub(t, s, "w1")
		n, err := s.HubClaim("w1", hubKey, hubSess1, false, hubOwner)
		if err != nil || n.Holder != hubSess1 || n.Claim != 1 || !n.HolderChanged {
			t.Fatalf("first claim %+v, %v", n, err)
		}
		n, err = s.HubClaim("w1", hubKey, hubSess1, false, hubOwner)
		if err != nil || n.Claim != 1 || n.HolderChanged {
			t.Fatalf("repeat claim %+v, %v", n, err)
		}
		if n, err = s.HubRelease("w1", hubKey, hubSess1, hubOwner); err != nil || n.Holder != "" || n.ReleasedBy != hubSess1 {
			t.Fatalf("release %+v, %v", n, err)
		}
		if n, err = s.HubClaim("w1", hubKey, hubSess1, false, hubOwner); err != nil || n.Claim != 1 {
			t.Fatalf("take back %+v, %v", n, err)
		}
	})
	t.Run("held by another session, refused, then taken over", func(t *testing.T) {
		s, _ := openHub(t)
		keyedHub(t, s, "w1")
		if _, err := s.HubClaim("w1", hubKey, hubSess1, false, hubOwner); err != nil {
			t.Fatal(err)
		}
		if _, err := s.HubClaim("w1", hubKey, hubSess2, false, hubOwner); refusalKind(err) != "held" {
			t.Fatalf("second session without take-over: %v", err)
		}
		n, err := s.HubClaim("w1", hubKey, hubSess2, true, hubOwner)
		if err != nil || n.Holder != hubSess2 || n.Claim != 2 {
			t.Fatalf("take-over %+v, %v", n, err)
		}
		if _, err := s.HubRelease("w1", hubKey, hubSess1, hubOwner); refusalKind(err) != "not_holder" {
			t.Fatalf("the old holder's release: %v", err)
		}
	})
	t.Run("a session released by another is not taken back", func(t *testing.T) {
		s, _ := openHub(t)
		keyedHub(t, s, "w1")
		s.HubClaim("w1", hubKey, hubSess1, false, hubOwner)
		s.HubRelease("w1", hubKey, hubSess1, hubOwner)
		n, err := s.HubClaim("w1", hubKey, hubSess2, false, hubOwner)
		if err != nil || n.Claim != 2 {
			t.Fatalf("another session after a release %+v, %v", n, err)
		}
	})
	wrongKeys := map[string]string{
		"wrong":                 hubKey2,
		"none":                  "",
		"other case":            strings.ToUpper(hubKey),
		"trailing whitespace":   hubKey + " ",
		"leading whitespace":    " " + hubKey,
		"trailing newline":      hubKey + "\n",
		"another prefix":        "aimem-peer-key-" + strings.TrimPrefix(hubKey, "aimem-name-key-"),
		"the digest as the key": Digest(hubKey),
	}
	for label, key := range wrongKeys {
		t.Run("key "+label, func(t *testing.T) {
			s, _ := openHub(t)
			keyedHub(t, s, "w1")
			_, err := s.HubClaim("w1", key, hubSess1, false, hubOwner)
			if refusalKind(err) != "key" || err.Error() != "the key does not match the hub name w1" {
				t.Fatalf("got %v", err)
			}
			_, err = s.HubRelease("w1", key, hubSess1, hubOwner)
			if refusalKind(err) != "key" || err.Error() != "the key does not match the hub name w1" {
				t.Fatalf("release got %v", err)
			}
		})
	}
	ends := map[string]func(s *Store) error{
		"release": func(s *Store) error { _, err := s.HubRelease("w1", hubKey, hubSess1, hubOwner); return err },
		"key set again": func(s *Store) error {
			_, err := s.HubSetKey("w1", Digest(hubKey2), hubOwner)
			return err
		},
		"key revoked by the owner": func(s *Store) error { _, err := s.HubRevokeKey("w1", hubOwner); return err },
		"key revoked by the admin": func(s *Store) error { _, err := s.HubRevokeKey("w1", hubAdmin); return err },
		"disable":                  func(s *Store) error { _, err := s.HubSetState("w1", "disabled", hubAdmin); return err },
	}
	for label, end := range ends {
		t.Run("ended by "+label, func(t *testing.T) {
			s, _ := openHub(t)
			keyedHub(t, s, "w1")
			if _, err := s.HubClaim("w1", hubKey, hubSess1, false, hubOwner); err != nil {
				t.Fatal(err)
			}
			if err := end(s); err != nil {
				t.Fatal(err)
			}
			n, _ := s.HubGet("w1", hubOwner)
			if n.Holder != "" {
				t.Fatalf("the claim survived %s: %+v", label, n)
			}
			// The old key, or the name itself, claims no more.
			_, err := s.HubClaim("w1", hubKey, hubSess2, false, hubOwner)
			switch label {
			case "release":
				if err != nil {
					t.Fatalf("a claim after a release: %v", err)
				}
			case "key set again":
				if err == nil || err.Error() != "the key does not match the hub name w1" {
					t.Fatalf("the old key after a reissue: %v", err)
				}
			case "disable":
				if refusalKind(err) != "disabled" {
					t.Fatalf("a claim while disabled: %v", err)
				}
				if _, err := s.HubSetState("w1", "active", hubAdmin); err != nil {
					t.Fatal(err)
				}
				if n, _ := s.HubGet("w1", hubOwner); n.Holder != "" {
					t.Fatalf("enable restored the claim: %+v", n)
				}
			default:
				if refusalKind(err) != "key" || !strings.Contains(err.Error(), "has no key") {
					t.Fatalf("a claim after a revoke: %v", err)
				}
			}
		})
	}
	t.Run("no key is set while disabled", func(t *testing.T) {
		s, _ := openHub(t)
		keyedHub(t, s, "w1")
		s.HubSetState("w1", "disabled", hubAdmin)
		if _, err := s.HubSetKey("w1", Digest(hubKey2), hubOwner); refusalKind(err) != "disabled" {
			t.Fatalf("got %v", err)
		}
	})
}

func TestHubNameSpellings(t *testing.T) {
	s, _ := openHub(t)
	keyedHub(t, s, "w1")
	for _, name := range []string{"W1", " w1", "w1 ", "w1\n", "hub:w1", "local:w1", "wı", ""} {
		if _, err := s.HubRegister(name, "codex", "r", hubOwner.UserID, hubAdmin); refusalKind(err) != "invalid" {
			t.Fatalf("register %q: %v", name, err)
		}
		if _, err := s.HubClaim(name, hubKey, hubSess1, false, hubOwner); refusalKind(err) != "invalid" {
			t.Fatalf("claim %q: %v", name, err)
		}
	}
	if _, err := s.HubRegister("w1", "codex", "r", hubOwner.UserID, hubAdmin); refusalKind(err) != "exists" {
		t.Fatalf("a second register: %v", err)
	}
	for _, d := range []string{strings.ToUpper(Digest(hubKey)), Digest(hubKey)[:63], Digest(hubKey) + "0", hubKey} {
		if _, err := s.HubSetKey("w1", d, hubOwner); refusalKind(err) != "invalid" {
			t.Fatalf("digest %q: %v", d, err)
		}
	}
	for _, sess := range []string{"", "a b", strings.Repeat("s", 129), "sessé"} {
		if _, err := s.HubClaim("w1", hubKey, sess, false, hubOwner); refusalKind(err) != "invalid" {
			t.Fatalf("session %q: %v", sess, err)
		}
	}
}

// TestHubKeyIsNeverKept runs every action with a known key and its
// digest, then scans each answer, each refusal, the history and the whole
// database file for the key's bytes. The digest is the one stored value,
// in its column only.
func TestHubKeyIsNeverKept(t *testing.T) {
	s, root := openHub(t)
	keyedHub(t, s, "w1")
	var texts []string
	note := func(n Name, err error) {
		if err != nil {
			texts = append(texts, err.Error())
		}
		texts = append(texts, n.Name+n.Holder+n.Owner+n.Role+n.State+n.Address)
	}
	note(s.HubClaim("w1", hubKey, hubSess1, false, hubOwner))
	note(s.HubClaim("w1", hubKey2, hubSess2, false, hubOwner))
	note(s.HubClaim("w1", hubKey, hubSess2, false, hubOwner))
	note(s.HubRelease("w1", hubKey2, hubSess1, hubOwner))
	note(s.HubRelease("w1", hubKey, hubSess1, hubOwner))
	note(s.HubSetKey("w1", Digest(hubKey2), hubOwner))
	note(s.HubClaim("w1", hubKey, hubSess1, false, hubOwner))
	note(s.HubRevokeKey("w1", hubAdmin))
	note(s.HubClaim("w1", hubKey2, hubSess1, false, hubOwner))
	events, _, err := s.HubEvents("w1", hubAdmin, HubPage{})
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range events {
		texts = append(texts, e.Actor+" "+e.Action+" "+e.Detail)
	}
	for _, text := range texts {
		noSecret(t, "an answer or a record", text)
	}
	s.Close()
	raw, err := os.ReadFile(HubPath(root))
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{hubKey, hubKey2} {
		if bytes.Contains(raw, []byte(k)) {
			t.Fatal("the database file holds a key")
		}
	}
}

// TestHubRegisterIsWholeOrAbsent stops a register, a key set and a claim
// at their write step: the store keeps the last complete state, and a
// rerun completes it.
func TestHubRegisterIsWholeOrAbsent(t *testing.T) {
	s, _ := openHub(t)
	stopAt := func(step string) {
		s.fault = func(at string) error {
			if at == step {
				return errors.New("stopped")
			}
			return nil
		}
	}
	stopAt("register")
	if _, err := s.HubRegister("w1", "codex", "r", hubOwner.UserID, hubAdmin); err == nil {
		t.Fatal("the stopped register succeeded")
	}
	if _, err := s.HubGet("w1", hubAdmin); refusalKind(err) != "not_found" {
		t.Fatalf("a stopped register left a name: %v", err)
	}
	var claims int
	s.db.QueryRow(`SELECT count(*) FROM claims`).Scan(&claims)
	if claims != 0 {
		t.Fatalf("a stopped register left %d claim rows", claims)
	}
	s.fault = nil
	keyedHub(t, s, "w1")
	stopAt("key")
	if _, err := s.HubSetKey("w1", Digest(hubKey2), hubOwner); err == nil {
		t.Fatal("the stopped key set succeeded")
	}
	s.fault = nil
	if _, err := s.HubClaim("w1", hubKey, hubSess1, false, hubOwner); err != nil {
		t.Fatalf("the earlier key no longer claims after a stopped key set: %v", err)
	}
	stopAt("claim")
	if _, err := s.HubClaim("w1", hubKey, hubSess2, true, hubOwner); err == nil {
		t.Fatal("the stopped take-over succeeded")
	}
	s.fault = nil
	if n, _ := s.HubGet("w1", hubOwner); n.Holder != hubSess1 || n.Claim != 1 {
		t.Fatalf("a stopped take-over changed the claim: %+v", n)
	}
	if n, err := s.HubClaim("w1", hubKey, hubSess2, true, hubOwner); err != nil || n.Claim != 2 {
		t.Fatalf("the rerun: %+v, %v", n, err)
	}
}

// TestValidKeyDecodesToThirtyTwoBytes: the shared key check takes only a
// text that decodes to 32 bytes, for the local names as for the hub's; a
// text of a key's length with line breaks in it is refused.
func TestValidKeyDecodesToThirtyTwoBytes(t *testing.T) {
	k, err := NewKey()
	if err != nil {
		t.Fatal(err)
	}
	if !ValidKey(k) || !ValidKey(hubKey) {
		t.Fatal("a key NewKey makes must be valid")
	}
	rest := strings.TrimPrefix(k, KeyPrefix)
	for _, odd := range []string{rest[:40] + "\n\n\n", rest[:40] + "\r\n\r", "\n" + rest[1:41] + "\r\n", rest[:42] + "\n"} {
		if ValidKey(KeyPrefix + odd) {
			t.Errorf("%q passed", odd)
		}
	}
}
