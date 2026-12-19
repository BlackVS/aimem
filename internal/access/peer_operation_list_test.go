package access

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

// The operator's list: names matched exactly, none twice, never empty, and
// kept in PeerOperations order. A name it does not know is never repeated
// in the refusal.
func TestPeerOperationListRules(t *testing.T) {
	unknown := "x-" + strings.Repeat("u", 200)
	for name, in := range map[string][]string{
		"nil": nil, "empty": {}, "unknown": {unknown}, "other case": {"Team.Read"}, "padded": {" team.read"},
		"empty entry": {"team.read", ""}, "comma": {"team.read,task.read"}, "twice": {"task.read", "task.read"},
		"a prefix": {"team"}, "a longer name": {"team.read.all"},
	} {
		_, err := PeerOperationList(in)
		if !errors.Is(err, ErrInvalidRequest) {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if strings.Contains(err.Error(), unknown[:20]) {
			t.Errorf("%s: the refusal repeats the unknown name", name)
		}
	}
	got, err := PeerOperationList([]string{PeerOperationReviewRead, PeerOperationRedeem, PeerOperationTeamRead})
	if err != nil || !slices.Equal(got, []string{PeerOperationRedeem, PeerOperationTeamRead, PeerOperationReviewRead}) {
		t.Fatalf("a valid list: %v %v", got, err)
	}
}

// A list is issued, authenticated, listed and audited as one credential; a
// list of one is audited with the action of a single-operation credential.
func TestPeerCredentialListIssueAndAudit(t *testing.T) {
	e := newIdentityEnv(t)
	c, secret, err := e.s.IssuePeerCredential("admin", "aicrew-example", []string{PeerOperationTaskRead, PeerOperationTeamRead}, e.now.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	e.secrets = append(e.secrets, secret)
	want := []string{PeerOperationTeamRead, PeerOperationTaskRead}
	if !slices.Equal(c.Operations, want) {
		t.Fatalf("issued %v", c.Operations)
	}
	p, err := e.s.AuthenticatePeer(secret)
	if err != nil || !slices.Equal(p.Operations, want) || !p.Permits(PeerOperationTaskRead) || p.Permits(PeerOperationRedeem) {
		t.Fatalf("authenticated as %+v: %v", p, err)
	}
	list, err := e.s.ListPeerCredentials("aicrew-example")
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range list {
		if l.ID == c.ID && !slices.Equal(l.Operations, want) {
			t.Fatalf("listed %v", l.Operations)
		}
	}
	actions := peerAuditActions(t, e.s)
	for _, a := range []string{"identity_peer.credential.issue.team.read+task.read", "identity_peer.credential.issue.identity.redeem"} {
		if !slices.Contains(actions, a) {
			t.Errorf("audit has no %s: %v", a, actions)
		}
	}
}

func peerAuditActions(t *testing.T, s *Store) []string {
	t.Helper()
	rows, err := s.db.Query("SELECT action FROM audit")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var a string
		if err := rows.Scan(&a); err != nil {
			t.Fatal(err)
		}
		out = append(out, a)
	}
	return out
}

// A list changed while a write runs: the write authenticated with the old
// list re-checks the new one in its transaction and is refused; the bearer
// itself keeps working for what the new list holds.
func TestPeerCredentialListChangedDuringAWrite(t *testing.T) {
	e := newIdentityEnv(t)
	c, secret, err := e.s.IssuePeerCredential("admin", "aicrew-example", []string{PeerOperationRedeem, PeerOperationTeamRegister}, e.now.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	stale, err := e.s.AuthenticatePeer(secret)
	if err != nil {
		t.Fatal(err)
	}
	before, after, err := e.s.SetPeerCredentialOperations("admin", "aicrew-example", c.ID, []string{PeerOperationTeamRead})
	if err != nil || !slices.Equal(before, []string{PeerOperationRedeem, PeerOperationTeamRegister}) || !slices.Equal(after, []string{PeerOperationTeamRead}) {
		t.Fatalf("change: %v %v %v", before, after, err)
	}
	receipt := e.proof(t, "challenge-list")
	if _, err := e.s.RedeemProof(context.Background(), stale, RedeemRequest{HubID: e.hub, ChallengeID: "challenge-list",
		Receipt: receipt.Receipt, RequestKey: "k1_" + strings.Repeat("L", 43)}); !errors.Is(err, ErrPeerUnauthenticated) {
		t.Fatalf("a redemption with the list before the change: %v", err)
	}
	if _, err := e.s.RegisterTeam("peer:aicrew-example", stale, "01a27602-0000-7000-8000-000000000001", "team-a"); !errors.Is(err, ErrPeerUnauthenticated) {
		t.Fatalf("a team registration with the list before the change: %v", err)
	}
	fresh, err := e.s.AuthenticatePeer(secret)
	if err != nil || !slices.Equal(fresh.Operations, []string{PeerOperationTeamRead}) {
		t.Fatalf("the same bearer after the change: %+v %v", fresh, err)
	}
	// A forged identity claiming an operation the credential does not list
	// is refused the same way.
	forged := fresh
	forged.Operations = []string{PeerOperationRedeem}
	if _, err := e.s.RedeemProof(context.Background(), forged, RedeemRequest{HubID: e.hub, ChallengeID: "challenge-list",
		Receipt: receipt.Receipt, RequestKey: "k1_" + strings.Repeat("M", 43)}); !errors.Is(err, ErrPeerUnauthenticated) {
		t.Fatalf("a forged list redeemed: %v", err)
	}
	if !slices.Contains(peerAuditActions(t, e.s), "identity_peer.credential.operations") {
		t.Fatal("the change is not audited")
	}
}

// A change reaches only an active credential of the named peer, and a
// refused change leaves the list as it was.
func TestPeerCredentialListChangeRefusals(t *testing.T) {
	e := newIdentityEnv(t)
	own, _, err := e.s.IssuePeerCredential("admin", "aicrew-example", []string{PeerOperationTeamRead}, e.now.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	revoked, _, err := e.s.IssuePeerCredential("admin", "aicrew-example", []string{PeerOperationTaskRead}, e.now.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if err := e.s.RevokePeerCredential("admin", "aicrew-example", revoked.ID); err != nil {
		t.Fatal(err)
	}
	expired, _, err := e.s.IssuePeerCredential("admin", "aicrew-example", []string{PeerOperationBoardRead}, e.now.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.db.Exec("UPDATE identity_peer_credentials SET expires_at=? WHERE id=?", e.now.Add(-time.Second).Unix(), expired.ID); err != nil {
		t.Fatal(err)
	}
	for name, id := range map[string]string{"revoked": revoked.ID, "expired": expired.ID, "unknown": "01a27602-0000-7000-8000-00000000dead"} {
		if _, _, err := e.s.SetPeerCredentialOperations("admin", "aicrew-example", id, []string{PeerOperationRedeem}); !errors.Is(err, ErrPeerCredentialUnknown) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, _, err := e.s.SetPeerCredentialOperations("admin", "aicrew-other", own.ID, []string{PeerOperationRedeem}); !errors.Is(err, ErrPeerCredentialUnknown) {
		t.Errorf("under another peer: %v", err)
	}
	if _, _, err := e.s.SetPeerCredentialOperations("admin", "aicrew-example", own.ID, []string{"Team.Read"}); !errors.Is(err, ErrInvalidRequest) {
		t.Errorf("another letter case: %v", err)
	}
	// A disabled peer's active credential: refused as issue refuses, with
	// nothing changed and no audit line.
	if err := e.s.SetIdentityPeerDisabled("admin", "aicrew-example", true); err != nil {
		t.Fatal(err)
	}
	audited := len(peerAuditActions(t, e.s))
	if _, _, err := e.s.SetPeerCredentialOperations("admin", "aicrew-example", own.ID, PeerOperations); !errors.Is(err, ErrPeerDisabled) {
		t.Errorf("a disabled peer's credential: %v", err)
	}
	if _, _, err := e.s.IssuePeerCredential("admin", "aicrew-example", []string{PeerOperationRedeem}, e.now.Add(time.Hour)); !errors.Is(err, ErrPeerDisabled) {
		t.Errorf("issue for a disabled peer: %v", err)
	}
	if n := len(peerAuditActions(t, e.s)); n != audited {
		t.Errorf("the refusals for a disabled peer wrote %d audit lines", n-audited)
	}
	for _, c := range []PeerCredential{own, revoked, expired} {
		got, err := peerOperationsOf(e.s.db, c.ID)
		if err != nil || !slices.Equal(got, c.Operations) {
			t.Errorf("%s after the refusals: %v %v", c.ID, got, err)
		}
	}
}

// Retiring a peer removes its credentials' lists with them.
func TestPeerRetireRemovesLists(t *testing.T) {
	e := newIdentityEnv(t)
	if _, _, err := e.s.IssuePeerCredential("admin", "aicrew-example", PeerOperations, e.now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := e.s.SetIdentityPeerDisabled("admin", "aicrew-example", true); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.RetireIdentityPeer("admin", "aicrew-example"); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := e.s.db.QueryRow("SELECT count(*) FROM identity_peer_credential_operations").Scan(&n); err != nil || n != 0 {
		t.Fatalf("lists left after retirement: %d %v", n, err)
	}
}

// Schema 13 on a store that holds every kind of credential row of schema
// 12: active, revoked, expired, two active for one operation and a disabled
// peer's. Each keeps its id, secret digest, times and state, becomes a list
// of its one operation, and authenticates exactly as before.
func TestAccessSchema12CredentialsBecomeListsOfOne(t *testing.T) {
	root := t.TempDir()
	s, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	hub, err := s.HubID()
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RegisterIdentityPeer("admin", IdentityPeer{ServiceID: "aicrew-old", HubID: hub,
		Endpoint: "https://aicrew.example/v1/crew/introspect", TLSMode: "ca_dns", TLSValue: "aicrew.example"}); err != nil {
		t.Fatal(err)
	}
	type row struct {
		kind, id, secret, op string
		live                 bool
	}
	var rows []row
	issue := func(svc, kind, op string, live bool) row {
		c, secret, err := s.IssuePeerCredential("admin", svc, []string{op}, time.Now().Add(time.Hour))
		if err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
		r := row{kind, c.ID, secret, op, live}
		rows = append(rows, r)
		return r
	}
	issue("aicrew-old", "a disabled peer's", PeerOperationTeamRead, false)
	if err := s.SetIdentityPeerDisabled("admin", "aicrew-old", true); err != nil {
		t.Fatal(err)
	}
	if err := s.RegisterIdentityPeer("admin", IdentityPeer{ServiceID: "aicrew-example", HubID: hub,
		Endpoint: "https://aicrew.example/v1/crew/introspect", TLSMode: "ca_dns", TLSValue: "aicrew.example"}); err != nil {
		t.Fatal(err)
	}
	for _, op := range PeerOperations {
		if op == PeerOperationTeamNames {
			continue // schema 14's: a credential of schema 12 cannot carry it
		}
		issue("aicrew-example", "active", op, true)
	}
	issue("aicrew-example", "second active", PeerOperationTeamRead, true)
	revoked := issue("aicrew-example", "revoked", PeerOperationBoardRead, false)
	if err := s.RevokePeerCredential("admin", "aicrew-example", revoked.id); err != nil {
		t.Fatal(err)
	}
	expired := issue("aicrew-example", "expired", PeerOperationTaskRead, false)
	if _, err := s.db.Exec("UPDATE identity_peer_credentials SET expires_at=? WHERE id=?", time.Now().Add(-time.Minute).Unix(), expired.id); err != nil {
		t.Fatal(err)
	}
	// Back to schema 12 and note every row as it stands there.
	if _, err := s.db.Exec(backToSchema12 + "PRAGMA user_version=12;"); err != nil {
		t.Fatal(err)
	}
	type stored struct {
		service, digest, op string
		created, expires    int64
		revoked             int
	}
	read := func(q string, id string) stored {
		t.Helper()
		var st stored
		if err := s.db.QueryRow(q, id).Scan(&st.service, &st.digest, &st.created, &st.expires, &st.revoked, &st.op); err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		return st
	}
	before := map[string]stored{}
	for _, r := range rows {
		before[r.id] = read("SELECT service_id,digest,created_at,expires_at,revoked,operation FROM identity_peer_credentials WHERE id=?", r.id)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	for range 2 { // the migration, then an ordinary reopen
		if s, err = Open(root); err != nil {
			t.Fatal(err)
		}
		var version, n int
		if err := s.db.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != accessSchema {
			t.Fatalf("schema version %d: %v", version, err)
		}
		if err := s.db.QueryRow("SELECT count(*) FROM identity_peer_credentials").Scan(&n); err != nil || n != len(rows) {
			t.Fatalf("%d credentials after the migration, want %d: %v", n, len(rows), err)
		}
		for _, r := range rows {
			after := read(`SELECT c.service_id,c.digest,c.created_at,c.expires_at,c.revoked,group_concat(o.operation)
FROM identity_peer_credentials c JOIN identity_peer_credential_operations o ON o.credential_id=c.id WHERE c.id=? GROUP BY c.id`, r.id)
			if after != before[r.id] {
				t.Errorf("%s credential changed: %+v, was %+v", r.kind, after, before[r.id])
			}
			p, err := s.AuthenticatePeer(r.secret)
			switch {
			case r.live && (err != nil || p.CredentialID != r.id || !slices.Equal(p.Operations, []string{r.op})):
				t.Errorf("%s %s: %+v %v", r.kind, r.op, p, err)
			case !r.live && !errors.Is(err, ErrPeerUnauthenticated):
				t.Errorf("%s %s authenticates: %+v %v", r.kind, r.op, p, err)
			}
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
	}
	// The list's CHECK refuses a name it does not know.
	if s, err = Open(root); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.db.Exec(`INSERT INTO identity_peer_credential_operations(credential_id,operation) VALUES(?,'Team.Read')`, rows[1].id); err == nil {
		t.Fatal("the list took a name the CHECK does not know")
	}
}
