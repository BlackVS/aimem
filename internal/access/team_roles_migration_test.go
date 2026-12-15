package access

import (
	"reflect"
	"testing"
	"time"
)

// Schema 11 adds the team roles. A store at schema 10, with users (one
// disabled), team profiles with grants, user grants and tokens, migrates
// with every row kept, no user marked to take a role and no role held;
// roles are assigned and taken after it as on a new store.
func TestAccessSchema11AddsRolesAndKeepsRows(t *testing.T) {
	root := t.TempDir()
	s, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	registerTestPeer(t, s, "service-1")
	alice, _ := s.CreateUser("admin", "alice")
	bob, _ := s.CreateUser("admin", "bob")
	if err := s.SetUser("admin", bob.ID, "bob", true); err != nil {
		t.Fatal(err)
	}
	team, err := s.CreateTeamProfile("admin", "service-1", "team-a")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetTeamGrant("admin", "p1", team.ID, true); err != nil {
		t.Fatal(err)
	}
	if err := s.SetGrant("admin", "p1", "user", alice.ID, true); err != nil {
		t.Fatal(err)
	}
	tok, _, err := s.IssueScoped("admin", alice.ID, "alice", ScopeUser, "", time.Now().Add(48*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	before, err := s.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	// Back to schema 10: no role tables, no mark.
	if _, err := s.db.Exec(backToSchema12 + "DROP TABLE team_role_takings; DROP TABLE team_roles; ALTER TABLE users DROP COLUMN may_take_roles; PRAGMA user_version=10;"); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	for i := range 2 { // the migration, then an ordinary reopen
		if s, err = Open(root); err != nil {
			t.Fatal(err)
		}
		var version int
		if err := s.db.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != accessSchema || accessSchema != 13 {
			t.Fatalf("schema version %d: %v", version, err)
		}
		after, err := s.Snapshot()
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(after.Users, before.Users) || !reflect.DeepEqual(after.Grants, before.Grants) || !reflect.DeepEqual(after.Tokens, before.Tokens) {
			t.Fatalf("rows changed:\nbefore %+v\nafter  %+v", before, after)
		}
		for _, u := range []User{alice, bob}[:2*(1-i)] { // the first open only: the second sees what it set
			if may, err := s.MayTakeRoles(u.ID); err != nil || may {
				t.Fatalf("%s marked after the migration: %v %v", u.Name, may, err)
			}
			if roles, err := s.RolesOf(u.ID); err != nil || len(roles) != 0 {
				t.Fatalf("%s holds roles after the migration: %+v %v", u.Name, roles, err)
			}
		}
		if p, err := s.TeamProfileByKey("service-1", "team-a"); err != nil || p.ID != team.ID {
			t.Fatalf("team profile: %+v %v", p, err)
		}
		if i == 0 {
			// Roles work on the migrated store.
			if _, err := s.SetTeamRoles("admin", "service-1", "team-a", alice.ID, []string{"reviewer"}); err != nil {
				t.Fatal(err)
			}
			if err := s.SetMayTakeRoles("admin", alice.ID, true); err != nil {
				t.Fatal(err)
			}
			if _, created, err := s.TakeTeamRole(liveAll, alice.ID, tok.ID, "service-1", "team-a", "architect", time.Hour); err != nil || !created {
				t.Fatalf("take: %v %v", created, err)
			}
		} else if roles, err := s.RolesOf(alice.ID); err != nil || len(roles) != 2 {
			t.Fatalf("roles across a reopen: %+v %v", roles, err)
		}
		s.Close()
	}
}
