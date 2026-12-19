package msgstore

import (
	"database/sql"
	"errors"
	"regexp"
	"strings"
)

// migrate12 adds version 12: a hub name's origin (section 10.2 of
// docs/DESIGN-agent-messaging.md). A name is of operator origin (the
// administrator registered it), of team origin (a service's peer ensured it
// for one membership: the service, the agent and the team), or of a retired
// origin (its service's peer was retired). disabled_by says who disabled a
// disabled name, so that a peer's ensure never undoes the administrator's
// act. Every existing name is of operator origin, and an existing disabled
// hub name was disabled by the administrator, the only one who could; a
// machine's own names have no origin and no disabled_by.
func migrate12(tx *sql.Tx) error {
	_, err := tx.Exec(`
ALTER TABLE names ADD COLUMN origin TEXT NOT NULL DEFAULT 'operator' CHECK(origin IN ('operator','team','retired'));
ALTER TABLE names ADD COLUMN origin_service TEXT NOT NULL DEFAULT '';
ALTER TABLE names ADD COLUMN origin_agent TEXT NOT NULL DEFAULT '';
ALTER TABLE names ADD COLUMN origin_team TEXT NOT NULL DEFAULT '';
ALTER TABLE names ADD COLUMN disabled_by TEXT NOT NULL DEFAULT '' CHECK(disabled_by IN ('','peer','admin'));
UPDATE names SET disabled_by = 'admin' WHERE registry = 'hub' AND state = 'disabled';
CREATE UNIQUE INDEX names_team_membership ON names(origin_service, origin_agent, origin_team) WHERE origin = 'team';`)
	return err
}

// Origins of a hub name.
const (
	OriginOperator = "operator"
	OriginTeam     = "team"
	OriginRetired  = "retired"
)

// TeamOrigin is one membership of a service's team: the record of a name
// of team origin is keyed by it, so one membership has one name.
type TeamOrigin struct {
	Service string
	Agent   string
	Team    string
}

// teamLabel is aicrew's label: lowercase letters, digits and '-', at most
// 32 characters, starting with a letter or a digit.
var teamLabel = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

// teamRow reads the record of a membership inside tx.
func (s *Store) teamRow(tx *sql.Tx, o TeamOrigin) (name, owner, state, disabledBy string, err error) {
	err = tx.QueryRow(`SELECT name, owner, state, disabled_by FROM names
WHERE registry = ? AND origin = 'team' AND origin_service = ? AND origin_agent = ? AND origin_team = ?`,
		s.registry, o.Service, o.Agent, o.Team).Scan(&name, &owner, &state, &disabledBy)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", "", "", refuse("not_found", "no hub name is registered for this member")
	}
	return name, owner, state, disabledBy, err
}

// HubEnsureTeam ensures the name of one membership for the hub user owner,
// whom the caller has proved (a redemption of this service inside its
// window, for an active user). The first ensure registers
// <label>.<team name>, lowercased team name and label as given; a later one
// answers the membership's name and reads neither the label nor the team
// name, so a relabel or a renamed team keeps the name. A name disabled by
// the peer is enabled again; one the administrator disabled stays disabled.
// The owner of a name never changes: a proof of another user is refused.
// created says whether this call registered the name.
func (s *Store) HubEnsureTeam(o TeamOrigin, label, teamName, client, role, owner string) (out Name, created bool, err error) {
	if err := s.hubOnly(); err != nil {
		return Name{}, false, err
	}
	if o.Service == "" || o.Agent == "" || o.Team == "" || owner == "" {
		return Name{}, false, refuse("invalid", "the service, the agent, the team and the owner are required")
	}
	// The client and the role are checked on every ensure, before the
	// record is read: a refused request changes nothing, also of a disabled
	// name. The label and the team name are read only at the first one.
	if err := checkClientRole(client, role); err != nil {
		return Name{}, false, err
	}
	actor := "peer " + o.Service
	err = s.write(func(tx *sql.Tx) error {
		name, recOwner, state, by, err := s.teamRow(tx, o)
		switch {
		case err == nil:
			if recOwner != owner {
				return refuse("owner_mismatch", "the proof's user is not this name's owner")
			}
			if state == "disabled" {
				if by == "admin" {
					return refuse("disabled", "the hub name %s is disabled by the hub's administrator; only the administrator enables it", name)
				}
				if _, err := tx.Exec(`UPDATE names SET state = 'active', disabled_by = '', updated_at = ? WHERE name = ? AND registry = ?`, s.now(), name, s.registry); err != nil {
					return err
				}
				if err := s.step("ensure_enable"); err != nil {
					return err
				}
				if err := s.event(tx, name, actor, "enabled", ""); err != nil {
					return err
				}
			}
			out, err = s.get(tx, name)
			return err
		case !isRefusal(err, "not_found"):
			return err
		}
		if !teamLabel.MatchString(label) {
			return refuse("invalid", "the label is 1 to 32 lowercase letters, digits and '-', starting with a letter or a digit")
		}
		name = label + "." + strings.ToLower(teamName)
		if err := checkHubName(name, client, role, false); err != nil {
			return err
		}
		var one int
		switch err := tx.QueryRow(`SELECT 1 FROM names WHERE name = ?`, name).Scan(&one); {
		case err == nil:
			return refuse("exists", "the hub name %s is registered with another origin", name)
		case !errors.Is(err, sql.ErrNoRows):
			return err
		}
		now := s.now()
		if _, err := tx.Exec(`INSERT INTO names(name, registry, owner, client, host, checkout, role, state, key_digest, key_generation, created_at, updated_at,
 origin, origin_service, origin_agent, origin_team)
VALUES(?,?,?,?,'','',?,'active','',0,?,?,'team',?,?,?)`, name, RegistryHub, owner, client, role, now, now, o.Service, o.Agent, o.Team); err != nil {
			return err
		}
		if err := s.step("ensure_register"); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO claims(name, holder, generation, claimed_at) VALUES(?, '', 0, '')`, name); err != nil {
			return err
		}
		if err := s.event(tx, name, actor, "registered", "owner "+owner+", client "+client+", team origin"); err != nil {
			return err
		}
		created = true
		out, err = s.get(tx, name)
		return err
	})
	return out, created, err
}

// HubDisableTeam disables the name of one membership for its service's
// peer: idempotent, and it ends the live claim. A name the administrator
// already disabled stays the administrator's.
func (s *Store) HubDisableTeam(o TeamOrigin) (Name, error) {
	if err := s.hubOnly(); err != nil {
		return Name{}, err
	}
	var out Name
	err := s.write(func(tx *sql.Tx) error {
		name, _, state, _, err := s.teamRow(tx, o)
		if err != nil {
			return err
		}
		if state == "active" {
			if _, err := tx.Exec(`UPDATE names SET state = 'disabled', disabled_by = 'peer', updated_at = ? WHERE name = ? AND registry = ?`, s.now(), name, s.registry); err != nil {
				return err
			}
			if err := s.step("peer_disable"); err != nil {
				return err
			}
			if err := release(tx, name); err != nil {
				return err
			}
			if err := s.event(tx, name, "peer "+o.Service, "disabled", ""); err != nil {
				return err
			}
		}
		out, err = s.get(tx, name)
		return err
	})
	return out, err
}

// HubAllowTeam gives sender the right to write to the name of one
// membership, for its service's peer: only to an active name. A right that
// stands is given again with the same answer.
func (s *Store) HubAllowTeam(o TeamOrigin, sender string) (Right, error) {
	if err := s.hubOnly(); err != nil {
		return Right{}, err
	}
	var out Right
	err := s.write(func(tx *sql.Tx) error {
		name, _, state, _, err := s.teamRow(tx, o)
		if err != nil {
			return err
		}
		snd, err := s.teamSender(name, sender)
		if err != nil {
			return err
		}
		if state != "active" {
			return refuse("disabled", "the hub name %s is disabled; a right is given only to an active name", name)
		}
		res, err := tx.Exec(`INSERT OR IGNORE INTO rights(name, sender, given_at) VALUES(?,?,?)`, name, snd, s.now())
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n == 1 {
			if err := s.step("peer_allow"); err != nil {
				return err
			}
			if err := s.event(tx, name, "peer "+o.Service, "allowed", "sender "+s.reg.Name(snd)); err != nil {
				return err
			}
		}
		out, err = readRight(tx, s.reg, name, snd)
		return err
	})
	return out, err
}

// HubDisallowTeam withdraws sender's right to write to the name of one
// membership, for its service's peer, in any state of the name; withdrawing
// a right that is not there changes nothing.
func (s *Store) HubDisallowTeam(o TeamOrigin, sender string) error {
	if err := s.hubOnly(); err != nil {
		return err
	}
	return s.write(func(tx *sql.Tx) error {
		name, _, _, _, err := s.teamRow(tx, o)
		if err != nil {
			return err
		}
		snd, err := s.teamSender(name, sender)
		if err != nil {
			return err
		}
		res, err := tx.Exec(`DELETE FROM rights WHERE name = ? AND sender = ?`, name, snd)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n == 1 {
			if err := s.step("peer_disallow"); err != nil {
				return err
			}
			return s.event(tx, name, "peer "+o.Service, "disallowed", "sender "+s.reg.Name(snd))
		}
		return nil
	})
}

func (s *Store) teamSender(name, sender string) (string, error) {
	snd, err := s.reg.ParseName(sender)
	if err != nil {
		return "", err
	}
	if snd == name {
		return "", refuse("invalid", "a name does not need a right to itself")
	}
	return snd, nil
}

// HubRetireOrigin marks every name of service's team origin as of a retired
// origin and disables each one that is active, ending its claim, before the
// peer itself is retired. No later peer matches such a name, also one
// registered again with the same service id: its record is no longer of
// team origin. by is the administrator who retires the peer, as the names'
// history records it. It answers how many names it retired.
func (s *Store) HubRetireOrigin(service string, by HubActor) (int, error) {
	if err := s.hubOnly(); err != nil {
		return 0, err
	}
	if service == "" {
		return 0, refuse("invalid", "the service is required")
	}
	var count int
	err := s.write(func(tx *sql.Tx) error {
		rows, err := tx.Query(`SELECT name, state FROM names WHERE registry = ? AND origin = 'team' AND origin_service = ? ORDER BY name`, s.registry, service)
		if err != nil {
			return err
		}
		type row struct{ name, state string }
		var all []row
		for rows.Next() {
			var r row
			if err := rows.Scan(&r.name, &r.state); err != nil {
				rows.Close()
				return err
			}
			all = append(all, r)
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return err
		}
		for _, r := range all {
			if _, err := tx.Exec(`UPDATE names SET origin = 'retired', state = 'disabled',
 disabled_by = CASE WHEN state = 'disabled' THEN disabled_by ELSE 'peer' END, updated_at = ? WHERE name = ? AND registry = ?`, s.now(), r.name, s.registry); err != nil {
				return err
			}
			if r.state == "active" {
				if err := release(tx, r.name); err != nil {
					return err
				}
			}
			if err := s.event(tx, r.name, by.record(), "disabled", "the peer "+service+" is retired"); err != nil {
				return err
			}
		}
		if err := s.step("retire_origin"); err != nil {
			return err
		}
		count = len(all)
		return nil
	})
	return count, err
}

// isRefusal says whether err is a refusal of kind.
func isRefusal(err error, kind string) bool {
	var r *Refusal
	return errors.As(err, &r) && r.Kind == kind
}
