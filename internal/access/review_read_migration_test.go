package access

import (
	"slices"
	"testing"
	"time"
)

// Schema 12 widens the peer credential CHECK to review.read by a table
// rebuild: every credential of schema 11 keeps its id, secret and
// operation, a schema-11 table refuses review.read, and the migrated one
// takes it.
func TestAccessSchema11KeepsCredentialsAndAllowsReviewRead(t *testing.T) {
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
	type issued struct{ id, secret, op string }
	var creds []issued
	for _, op := range []string{PeerOperationRedeem, PeerOperationReservationRead, PeerOperationTeamRegister, PeerOperationTeamRead, PeerOperationBoardRead, PeerOperationTaskRead} {
		c, secret, err := s.IssuePeerCredential("admin", "aicrew-example", []string{op}, time.Now().Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		creds = append(creds, issued{c.ID, secret, op})
	}
	// Back to schema 11: the CHECK without review.read.
	if _, err := s.db.Exec(backToSchema12 + `
CREATE TABLE c11(
 id TEXT PRIMARY KEY,
 service_id TEXT NOT NULL REFERENCES identity_peers(service_id),
 digest TEXT NOT NULL UNIQUE,
 created_at INTEGER NOT NULL,
 expires_at INTEGER NOT NULL,
 revoked INTEGER NOT NULL DEFAULT 0 CHECK(revoked IN (0,1)),
 operation TEXT NOT NULL DEFAULT 'identity.redeem'
  CHECK(operation IN ('identity.redeem','reservation.read','team.register','team.read','board.read','task.read'))
);
INSERT INTO c11 SELECT id,service_id,digest,created_at,expires_at,revoked,operation FROM identity_peer_credentials;
DROP TABLE identity_peer_credentials;
ALTER TABLE c11 RENAME TO identity_peer_credentials;
PRAGMA user_version=11;`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec("INSERT INTO identity_peer_credentials(id,service_id,digest,created_at,expires_at,operation) VALUES('x','aicrew-example','d',1,2,?)", PeerOperationReviewRead); err == nil {
		t.Fatal("the schema-11 table took a review.read credential")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	for range 2 { // migration, then an ordinary reopen
		if s, err = Open(root); err != nil {
			t.Fatal(err)
		}
		var version int
		if err := s.db.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != accessSchema || accessSchema != 14 {
			t.Fatalf("schema version %d: %v", version, err)
		}
		for _, c := range creds {
			p, err := s.AuthenticatePeer(c.secret)
			if err != nil || p.CredentialID != c.id || !slices.Equal(p.Operations, []string{c.op}) {
				t.Fatalf("a migrated %s credential: %+v %v", c.op, p, err)
			}
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if s, err = Open(root); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	c, secret, err := s.IssuePeerCredential("admin", "aicrew-example", []string{PeerOperationReviewRead}, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatalf("issue review.read after the migration: %v", err)
	}
	if p, err := s.AuthenticatePeer(secret); err != nil || p.CredentialID != c.ID || !slices.Equal(p.Operations, []string{PeerOperationReviewRead}) {
		t.Fatalf("a review.read credential authenticates as %+v: %v", p, err)
	}
}
