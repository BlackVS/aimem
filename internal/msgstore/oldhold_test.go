package msgstore

import (
	"database/sql"
	"testing"
	"time"

	"aimem/internal/msgstore/holdtest"
)

// oldHold holds conv as versions up to 0.29.0 did at a bound; refused are
// the names whose sends the hold refused, the first the one that reached it.
func oldHold(t *testing.T, s *Store, conv int64, b Bound, key string, refused ...string) {
	t.Helper()
	if err := holdAsBefore(s, conv, b, key, refused...); err != nil {
		t.Fatal(err)
	}
}

func holdAsBefore(s *Store, conv int64, b Bound, key string, refused ...string) error {
	at, err := time.Parse(timeLayout, s.now())
	if err != nil {
		return err
	}
	return s.write(func(tx *sql.Tx) error {
		return holdtest.Insert(tx, holdtest.Hold{Reg: string(s.reg), Conv: conv, Bound: b.Name, Kind: b.Kind, Key: key, Limit: b.Limit, At: at, Refused: refused})
	})
}
