package access

import (
	"errors"
	"slices"
	"testing"
	"time"
)

// team.names' proof: a redemption of this service inside the window, for a
// user who is not disabled. Every other state answers as unknown, or as the
// user disabled, and names no user.
func TestTeamNameProofRows(t *testing.T) {
	e := newIdentityEnv(t)
	red, err := e.redeem(e.proof(t, "c-names"), fixtureKey("k-names"))
	if err != nil {
		t.Fatal(err)
	}
	if user, err := e.s.TeamNameProof(e.peer.ServiceID, red.ID); err != nil || user != e.user {
		t.Fatalf("inside the window: %q %v", user, err)
	}
	for _, c := range []struct{ what, service, id string }{
		{"absent", e.peer.ServiceID, ""},
		{"unknown", e.peer.ServiceID, "0196a3e0-0000-7000-8000-00000000dead"},
		{"another service's", "aicrew-other", red.ID},
		{"no service", "", red.ID},
	} {
		if _, err := e.s.TeamNameProof(c.service, c.id); !errors.Is(err, ErrRedemptionUnknown) {
			t.Errorf("%s: %v", c.what, err)
		}
	}
	// A disabled user, then enabled again.
	if err := e.s.SetUser("admin", e.user, "Agent", true); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.TeamNameProof(e.peer.ServiceID, red.ID); !errors.Is(err, ErrUserDisabled) {
		t.Fatalf("a disabled user: %v", err)
	}
	if err := e.s.SetUser("admin", e.user, "Agent", false); err != nil {
		t.Fatal(err)
	}
	// The window's edge, judged here and not by the pruning (no write ran).
	e.advance(redemptionRetention)
	if _, err := e.s.TeamNameProof(e.peer.ServiceID, red.ID); err != nil {
		t.Fatalf("at the window's edge: %v", err)
	}
	e.advance(time.Millisecond)
	if _, err := e.s.TeamNameProof(e.peer.ServiceID, red.ID); !errors.Is(err, ErrRedemptionUnknown) {
		t.Fatalf("past the window, not yet pruned: %v", err)
	}
	var n int
	if err := e.s.db.QueryRow("SELECT count(*) FROM identity_redemptions WHERE id=?", red.ID).Scan(&n); err != nil || n != 1 {
		t.Fatalf("the row was pruned (%d, %v): the case did not test the window", n, err)
	}
}

// Schema 13 to 14 keeps every credential's list and lets a list carry
// team.names; a reopen changes nothing.
func TestAccessSchema13CredentialsKeepTheirListsAndTakeTeamNames(t *testing.T) {
	root := t.TempDir()
	s, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	hub, err := s.HubID()
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RegisterIdentityPeer("admin", IdentityPeer{ServiceID: "aicrew-example", HubID: hub,
		Endpoint: "https://aicrew.example/v1/crew/introspect", TLSMode: "ca_dns", TLSValue: "aicrew.example"}); err != nil {
		t.Fatal(err)
	}
	older := slices.DeleteFunc(slices.Clone(PeerOperations), func(op string) bool { return op == PeerOperationTeamNames })
	c, secret, err := s.IssuePeerCredential("admin", "aicrew-example", older, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`
CREATE TABLE o13(
 credential_id TEXT NOT NULL REFERENCES identity_peer_credentials(id) ON DELETE CASCADE,
 operation TEXT NOT NULL
  CHECK(operation IN ('identity.redeem','reservation.read','team.register','team.read','board.read','task.read','review.read')),
 PRIMARY KEY(credential_id,operation)
) WITHOUT ROWID;
INSERT INTO o13 SELECT credential_id,operation FROM identity_peer_credential_operations;
DROP TABLE identity_peer_credential_operations;
ALTER TABLE o13 RENAME TO identity_peer_credential_operations;
PRAGMA user_version=13;`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec("INSERT INTO identity_peer_credential_operations VALUES(?,?)", c.ID, PeerOperationTeamNames); err == nil {
		t.Fatal("the schema-13 table took team.names")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	for range 2 { // the migration, then an ordinary reopen
		if s, err = Open(root); err != nil {
			t.Fatal(err)
		}
		var version int
		if err := s.db.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != 14 || accessSchema != 14 {
			t.Fatalf("schema version %d: %v", version, err)
		}
		p, err := s.AuthenticatePeer(secret)
		if err != nil || p.CredentialID != c.ID || !slices.Equal(p.Operations, older) {
			t.Fatalf("after the migration: %+v %v", p, err)
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if s, err = Open(root); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, _, err := s.SetPeerCredentialOperations("admin", "aicrew-example", c.ID, PeerOperations); err != nil {
		t.Fatalf("a list with team.names: %v", err)
	}
	if p, err := s.AuthenticatePeer(secret); err != nil || !slices.Contains(p.Operations, PeerOperationTeamNames) {
		t.Fatalf("after the change: %+v %v", p, err)
	}
	// The credential goes with its peer's retirement, its list with it.
	if err := s.SetIdentityPeerDisabled("admin", "aicrew-example", true); err != nil {
		t.Fatal(err)
	}
	if err := s.PeerRetirable("aicrew-example"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RetireIdentityPeer("admin", "aicrew-example"); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := s.db.QueryRow("SELECT count(*) FROM identity_peer_credential_operations").Scan(&n); err != nil || n != 0 {
		t.Fatalf("%d operations after the retirement: %v", n, err)
	}
	if err := s.PeerRetirable("aicrew-example"); !errors.Is(err, ErrPeerUnknown) {
		t.Fatalf("a retired peer: %v", err)
	}
}

func TestPeerRetirableAnswersAsRetirement(t *testing.T) {
	e := newIdentityEnv(t)
	if err := e.s.PeerRetirable(e.peer.ServiceID); !errors.Is(err, ErrPeerEnabled) {
		t.Fatalf("an enabled peer: %v", err)
	}
	if err := e.s.PeerRetirable("aicrew-nobody"); !errors.Is(err, ErrPeerUnknown) {
		t.Fatalf("an unknown peer: %v", err)
	}
}
