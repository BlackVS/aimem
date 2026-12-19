package access

import (
	"database/sql"
	"errors"
)

// The refusals of team.names' proof (section 10.2 of
// docs/DESIGN-agent-messaging.md): a redemption the service did not make,
// or made longer ago than the window, answers as unknown; one of a user
// disabled since answers as such.
// ErrUserDisabled is team_roles.go's.
var ErrRedemptionUnknown = errors.New("redemption_unknown")

// TeamNameProof is the hub user that this service's redemption redemptionID
// proved, when the redemption is inside the redemption window and the user
// is not disabled. A redemption of another service, an unknown one and one
// older than the window answer ErrRedemptionUnknown alike: the window is
// checked here, not left to the pruning, which runs only on writes.
func (s *Store) TeamNameProof(serviceID, redemptionID string) (string, error) {
	if serviceID == "" || redemptionID == "" {
		return "", ErrRedemptionUnknown
	}
	var userID string
	var redeemed int64
	var disabled bool
	err := s.db.QueryRow(`SELECT r.user_id, r.redeemed_ms, u.disabled FROM identity_redemptions r JOIN users u ON u.id = r.user_id
WHERE r.service_id = ? AND r.id = ?`, serviceID, redemptionID).Scan(&userID, &redeemed, &disabled)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return "", ErrRedemptionUnknown
	case err != nil:
		return "", err
	case redeemed < s.now().Add(-redemptionRetention).UnixMilli():
		return "", ErrRedemptionUnknown
	case disabled:
		return "", ErrUserDisabled
	}
	return userID, nil
}
