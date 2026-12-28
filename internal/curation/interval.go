package curation

import (
	"fmt"
	"strconv"
	"strings"
)

// IntervalEnv is where the schedule states its interval in seconds. The
// hub's curation script sets it.
const IntervalEnv = "AIMEM_CURATE_INTERVAL"

// The bounds of a stated interval: a minute and 31 days.
const (
	MinInterval = 60
	MaxInterval = 31 * 24 * 3600
)

// ParseInterval reads a stated interval. Empty states none (nil), and 0
// states that the runs have no interval, so none is ever overdue.
func ParseInterval(s string) (*int64, error) {
	if s = strings.TrimSpace(s); s == "" {
		return nil, nil
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n != 0 && (n < MinInterval || n > MaxInterval) {
		return nil, fmt.Errorf("%s wants a number of seconds from %d to %d, or 0 for no fixed interval; it is ignored",
			IntervalEnv, MinInterval, MaxInterval)
	}
	return &n, nil
}
