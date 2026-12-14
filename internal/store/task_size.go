package store

// A task's typed size: one of TaskSizes, or not set (empty). It is the only
// source of a task's size; a size written in a title stays free text and is
// never read. Triage sets it (task_triage.go), under triage's limits: never
// while the task is reserved, managed by a team or archived, and never on a
// feature. Every other write keeps it, since it is beside the content that
// an update replaces. Each change is a revision in the task's history.

import (
	"errors"
	"slices"
)

// TaskSizes are the sizes a task may have, in their exact spellings.
var TaskSizes = []string{"XS", "S", "M", "L", "XL"}

// ValidTaskSize reports whether s is one of TaskSizes, exactly.
func ValidTaskSize(s string) bool { return slices.Contains(TaskSizes, s) }

var errTaskSize = errors.New(`size must be one of XS, S, M, L, XL (exactly, uppercase), or "" to clear it`)
