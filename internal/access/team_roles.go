package access

import (
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"aimem/internal/uuidv7"
)

// Team roles: architect and reviewer, held by a user in one aicrew team
// profile. The hub administrator assigns them (the only way a role is
// assigned); a user the administrator marked may_take_roles may also take
// one for a time, in a team that grants a project the user holds a grant
// on. aimem stores and reports the roles; it counts no review and makes no
// gate decision (aicrew does).

// TeamRoleNames is the closed set of team roles, in their listing order.
var TeamRoleNames = []string{"architect", "reviewer"}

// MaxRoleTaking bounds one taking: a role taken through MCP lasts at most a
// day.
const MaxRoleTaking = 24 * time.Hour

var (
	// ErrRoleUnknown refuses a role outside TeamRoleNames.
	ErrRoleUnknown = errors.New("role_unknown")
	// ErrRoleTakingNotAllowed refuses a taking by a user the administrator
	// did not mark may_take_roles.
	ErrRoleTakingNotAllowed = errors.New("role_taking_not_allowed")
	// ErrTeamNotFound answers a taking in a team that is unknown, disabled,
	// or grants no project the user holds a grant on: one answer for all
	// three, so a taking reveals no other team.
	ErrTeamNotFound = errors.New("team_not_found")
	// ErrRoleTakingUnknown names a taking that is not the caller's, does
	// not exist, or has already ended.
	ErrRoleTakingUnknown = errors.New("role_taking_not_found")
	// ErrUserUnknown names a user that does not exist.
	ErrUserUnknown = errors.New("user_not_found")
	// ErrUserDisabled refuses an assignment to a disabled user.
	ErrUserDisabled = errors.New("user_disabled")
)

// TeamRole is one role a user holds in one team.
type TeamRole struct {
	ServiceID string `json:"service_id"`
	TeamID    string `json:"team_id"`
	TeamName  string `json:"team_name"`
	UserID    string `json:"user_id"`
	UserName  string `json:"user_name,omitempty"`
	Role      string `json:"role"`
	// Source is "assigned" (by the administrator, until revoked) or
	// "taken" (by the user, until Until or an earlier end).
	Source string `json:"source"`
	// By is the assigning administrator's actor, or the taking user's
	// token ID.
	By      string     `json:"by,omitempty"`
	Since   time.Time  `json:"since"`
	Until   *time.Time `json:"until,omitempty"`
	TakenID string     `json:"taking_id,omitempty"`
}

func validRole(role string) bool {
	for _, r := range TeamRoleNames {
		if r == role {
			return true
		}
	}
	return false
}

// normalRoles validates and sorts a role set, refusing a duplicate.
func normalRoles(roles []string) ([]string, error) {
	seen := map[string]bool{}
	out := []string{}
	for _, r := range roles {
		if !validRole(r) {
			return nil, fmt.Errorf("%w: %q (the roles are %s)", ErrRoleUnknown, r, strings.Join(TeamRoleNames, ", "))
		}
		if seen[r] {
			return nil, fmt.Errorf("%w: role %q is named twice", ErrInvalidRequest, r)
		}
		seen[r] = true
		out = append(out, r)
	}
	sort.Strings(out)
	return out, nil
}

func roleAuditSubject(p TeamProfile, user, roles string) string {
	return fmt.Sprintf("%s user=%s roles=%s", teamAuditSubject(p, ""), user, roles)
}

// SetTeamRoles replaces the roles the administrator assigned to user in the
// team profile (service, team) and returns the set it held before. An empty
// set revokes every assigned role; takings are not touched. The profile must
// exist and be enabled, and the user must exist and be enabled; the call is
// for the administrator only (the routes are admin-only).
func (s *Store) SetTeamRoles(actor, serviceID, teamID, userID string, roles []string) (previous []string, err error) {
	want, err := normalRoles(roles)
	if err != nil {
		return nil, err
	}
	p, err := s.TeamProfileByKey(serviceID, teamID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrTeamNotFound
	}
	if err != nil {
		return nil, err
	}
	if p.Disabled {
		return nil, ErrTeamProfileDisabled
	}
	previous = []string{}
	err = s.change(actor, "team_roles.set", roleAuditSubject(p, userID, strings.Join(want, ",")), func(tx *sql.Tx) error {
		var disabled bool
		switch err := tx.QueryRow("SELECT disabled FROM users WHERE id=?", userID).Scan(&disabled); {
		case errors.Is(err, sql.ErrNoRows):
			return ErrUserUnknown
		case err != nil:
			return err
		case disabled && len(want) > 0:
			return ErrUserDisabled
		}
		var still int
		if err := tx.QueryRow("SELECT count(*) FROM team_access_profiles WHERE id=? AND disabled=0", p.ID).Scan(&still); err != nil {
			return err
		}
		if still != 1 {
			return ErrTeamProfileDisabled
		}
		rows, err := tx.Query("SELECT role FROM team_roles WHERE profile_id=? AND user_id=? ORDER BY role", p.ID, userID)
		if err != nil {
			return err
		}
		for rows.Next() {
			var r string
			if err := rows.Scan(&r); err != nil {
				rows.Close()
				return err
			}
			previous = append(previous, r)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if _, err := tx.Exec("DELETE FROM team_roles WHERE profile_id=? AND user_id=?", p.ID, userID); err != nil {
			return err
		}
		now := s.now().Unix()
		for _, r := range want {
			if _, err := tx.Exec("INSERT INTO team_roles(profile_id,user_id,role,assigned_by,assigned_at) VALUES(?,?,?,?,?)",
				p.ID, userID, r, actor, now); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return previous, nil
}

// SetMayTakeRoles marks or unmarks a user as allowed to take a team role
// for a time. Unmarking ends no taking already made; the administrator
// ends one with EndRoleTaking.
func (s *Store) SetMayTakeRoles(actor, userID string, allowed bool) error {
	return s.change(actor, fmt.Sprintf("user.may_take_roles.%t", allowed), userID, func(tx *sql.Tx) error {
		if err := requireRow(tx, "users", userID); err != nil {
			return ErrUserUnknown
		}
		_, err := tx.Exec("UPDATE users SET may_take_roles=? WHERE id=?", allowed, userID)
		return err
	})
}

// MayTakeRoles reports whether an enabled user is marked may_take_roles.
func (s *Store) MayTakeRoles(userID string) (bool, error) {
	var n int
	err := s.db.QueryRow("SELECT count(*) FROM users WHERE id=? AND disabled=0 AND may_take_roles=1", userID).Scan(&n)
	return n == 1, err
}

// sharedGrant is the condition that the team profile p (the query's alias)
// grants a project instance on which the user holds a direct or
// access-group grant, read or write. It binds the user's ID twice.
const sharedGrant = `EXISTS(SELECT 1 FROM team_profile_grants tg JOIN grants g ON g.project=tg.project
WHERE tg.profile_id=p.id AND ((g.kind='user' AND g.subject=?) OR (g.kind='group' AND EXISTS
(SELECT 1 FROM members m WHERE m.group_id=g.subject AND m.user_id=?))))`

// TakeTeamRole is the exception: the user takes role in the team (service,
// team) for d (1 minute to MaxRoleTaking), with its own live user-scoped
// token. It needs the may_take_roles mark and a team that is enabled and
// grants a project the user holds a grant on; any other team is
// ErrTeamNotFound. A role the user already holds in that team, assigned or
// taken and unexpired, is returned as it is, created false, and nothing is
// written. Every outcome is audited under the user.
func (s *Store) TakeTeamRole(userID, tokenID, serviceID, teamID, role string, d time.Duration) (TeamRole, bool, error) {
	if !validRole(role) {
		return TeamRole{}, false, fmt.Errorf("%w: %q (the roles are %s)", ErrRoleUnknown, role, strings.Join(TeamRoleNames, ", "))
	}
	if d < time.Minute || d > MaxRoleTaking {
		return TeamRole{}, false, fmt.Errorf("%w: a role is taken for 1 to %d minutes", ErrInvalidRequest, int(MaxRoleTaking/time.Minute))
	}
	actor := "user:" + userID
	subject := fmt.Sprintf("service=%s team=%s user=%s token=%s role=%s", serviceID, teamID, userID, tokenID, role)
	now := s.now().Truncate(time.Second) // stored in seconds: the answer equals every later read
	var out TeamRole
	created := false
	tx, err := s.db.Begin()
	if err != nil {
		return TeamRole{}, false, err
	}
	defer tx.Rollback()
	err = func() error {
		var marked int
		if err := tx.QueryRow(`SELECT count(*) FROM users u JOIN tokens t ON t.user_id=u.id
WHERE u.id=? AND u.disabled=0 AND u.may_take_roles=1 AND t.id=? AND t.revoked=0 AND t.expires_at>?
AND t.scope='user' AND t.project=''`, userID, tokenID, now.Unix()).Scan(&marked); err != nil {
			return err
		}
		if marked != 1 {
			return ErrRoleTakingNotAllowed
		}
		var p TeamProfile
		err := tx.QueryRow(`SELECT p.id,p.service_id,p.team_id,p.team_name FROM team_access_profiles p
WHERE p.service_id=? AND p.team_id=? AND p.disabled=0 AND `+sharedGrant, serviceID, teamID, userID, userID).
			Scan(&p.ID, &p.ServiceID, &p.TeamID, &p.TeamName)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrTeamNotFound
		}
		if err != nil {
			return err
		}
		held, err := rolesIn(tx, p, userID, now)
		if err != nil {
			return err
		}
		for _, h := range held {
			if h.Role == role {
				out = h
				return nil
			}
		}
		until := now.Add(d)
		out = TeamRole{ServiceID: p.ServiceID, TeamID: p.TeamID, TeamName: p.TeamName, UserID: userID, Role: role,
			Source: "taken", By: tokenID, Since: now.UTC(), Until: &until, TakenID: uuidv7.New()}
		*out.Until = out.Until.UTC()
		created = true
		_, err = tx.Exec(`INSERT INTO team_role_takings(id,profile_id,user_id,role,taken_by_token,taken_at,until) VALUES(?,?,?,?,?,?,?)`,
			out.TakenID, p.ID, userID, role, tokenID, now.Unix(), until.Unix())
		return err
	}()
	outcome := "taken"
	switch {
	case err == nil && !created:
		outcome = "held"
	case errors.Is(err, ErrRoleTakingNotAllowed):
		outcome = "refused.role_taking_not_allowed"
	case errors.Is(err, ErrTeamNotFound):
		outcome = "refused.team_not_found"
	case err != nil:
		return TeamRole{}, false, err
	}
	if err != nil {
		tx.Rollback()
		if aerr := s.change(actor, "team_role.take."+outcome, subject, func(*sql.Tx) error { return nil }); aerr != nil {
			return TeamRole{}, false, aerr
		}
		return TeamRole{}, false, err
	}
	if created {
		subject += " taking=" + out.TakenID + " until=" + out.Until.Format(time.RFC3339)
	}
	if err := audit(tx, actor, "team_role.take."+outcome, subject); err != nil {
		return TeamRole{}, false, err
	}
	return out, created, tx.Commit()
}

// EndRoleTaking ends a taking before its time. A user ends only its own
// (admin false); the administrator ends any. A taking that is unknown,
// another user's, already ended or expired is ErrRoleTakingUnknown.
func (s *Store) EndRoleTaking(actor, userID, takingID string, admin bool) error {
	return s.change(actor, "team_role.end", "taking="+takingID, func(tx *sql.Tx) error {
		query := "UPDATE team_role_takings SET ended_at=?, ended_by=? WHERE id=? AND ended_at IS NULL AND until>?"
		args := []any{s.now().Unix(), actor, takingID, s.now().Unix()}
		if !admin {
			query += " AND user_id=?"
			args = append(args, userID)
		}
		res, err := tx.Exec(query, args...)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return ErrRoleTakingUnknown
		}
		return nil
	})
}

// rolesIn lists the roles user holds in profile p at now: the assigned ones,
// then the takings that have neither ended nor expired.
func rolesIn(q querier, p TeamProfile, userID string, now time.Time) ([]TeamRole, error) {
	return roleRows(q, now, `p.id=? AND u.id=?`, p.ID, userID)
}

type querier interface {
	Query(query string, args ...any) (*sql.Rows, error)
}

// roleRows reads roles under a condition on the profile p and the user u,
// enabled profiles and enabled users only, in team, user, role and source
// order. Its arguments are bound twice: once for the assignments and once
// for the takings.
func roleRows(q querier, now time.Time, cond string, args ...any) ([]TeamRole, error) {
	query := `SELECT p.service_id, p.team_id, p.team_name, u.id, u.name, r.role, 'assigned', r.assigned_by, r.assigned_at, 0, ''
FROM team_roles r JOIN team_access_profiles p ON p.id=r.profile_id AND p.disabled=0 JOIN users u ON u.id=r.user_id AND u.disabled=0
WHERE ` + cond + `
UNION ALL SELECT p.service_id, p.team_id, p.team_name, u.id, u.name, t.role, 'taken', t.taken_by_token, t.taken_at, t.until, t.id
FROM team_role_takings t JOIN team_access_profiles p ON p.id=t.profile_id AND p.disabled=0 JOIN users u ON u.id=t.user_id AND u.disabled=0
WHERE ` + cond + ` AND t.ended_at IS NULL AND t.until>?
ORDER BY 1, 2, 4, 6, 7`
	all := append(append(append([]any{}, args...), args...), now.Unix())
	rows, err := q.Query(query, all...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TeamRole{}
	for rows.Next() {
		var r TeamRole
		var since, until int64
		if err := rows.Scan(&r.ServiceID, &r.TeamID, &r.TeamName, &r.UserID, &r.UserName, &r.Role, &r.Source, &r.By, &since, &until, &r.TakenID); err != nil {
			return nil, err
		}
		r.Since = time.Unix(since, 0).UTC()
		if r.Source == "taken" {
			u := time.Unix(until, 0).UTC()
			r.Until = &u
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// RolesOf lists every role the enabled user holds, in every enabled team,
// for the user's own read at session start.
func (s *Store) RolesOf(userID string) ([]TeamRole, error) {
	return roleRows(s.db, s.now(), "u.id=?", userID)
}

// TeamRoleHolders lists who holds a role in the team profile (service,
// team): the administrator's listing and the team service's read of its
// own team. A disabled profile holds no roles (an empty list).
func (s *Store) TeamRoleHolders(serviceID, teamID string) ([]TeamRole, error) {
	return roleRows(s.db, s.now(), "p.service_id=? AND p.team_id=?", serviceID, teamID)
}
