package main

import (
	"fmt"
	"maps"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"

	"aimem/internal/access"
	"aimem/internal/msgstore"
	"aimem/internal/store"
)

// noArgCommands take no flags and no arguments. Any argument, -h and
// --help included, prints usage and exits 2 before stdin is read, the
// service is asked or the state root is touched: an ignored -h once ran a
// real serve that migrated every store of an installed client. No release
// ever wrote an argument after one of these in a hook or service line.
var noArgCommands = []string{
	"serve", "tui", "import-group-config",
	"health", "projects", "state-root", "version", "--version", "-v",
	"append", "submit", "submit-claude", "submit-codex", "failure-recall",
	"import-events", "import-memories", "spool-flush",
}

// refusesArgs reports whether cmd takes no arguments and was given some.
func refusesArgs(cmd string, args []string) bool {
	return len(args) > 0 && slices.Contains(noArgCommands, cmd)
}

// releaseVersion is a release's stamp, exactly vX.Y.Z.
var releaseVersion = regexp.MustCompile(`^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)

// devMigrateEnv names the one state root a build that is not a release may
// migrate.
const devMigrateEnv = "AIMEM_DEV_MIGRATE"

// devMigrateGate is the gate a build gives the stores: nil for a release, or
// for a build told to migrate this root with AIMEM_DEV_MIGRATE; otherwise a
// function that refuses every migration of an existing store under root. A
// store's schema says nothing of which build wrote it, so the gate also
// refuses a root that an earlier source build migrated: the safe side.
func devMigrateGate(version, root, allow string) func(path string, from, to int) error {
	if releaseVersion.MatchString(version) || sameRoot(allow, root) {
		return nil
	}
	return func(path string, from, to int) error {
		return fmt.Errorf("%w: this build (version %q) is not a release, so it does not migrate %s from schema %d to %d under the state root %s; to migrate this root, set %s=%s",
			store.ErrMigrateRefused, version, path, from, to, root, devMigrateEnv, root)
	}
}

// sameRoot compares two state root spellings after making both absolute and
// clean (a relative path, a trailing separator, a doubled one), and case
// blind on Windows. An empty value is never the root.
func sameRoot(a, b string) bool {
	if strings.TrimSpace(a) == "" || b == "" {
		return false
	}
	aa, err := filepath.Abs(a)
	if err != nil {
		return false
	}
	bb, err := filepath.Abs(b)
	if err != nil {
		return false
	}
	if runtime.GOOS == "windows" {
		return strings.EqualFold(aa, bb)
	}
	return aa == bb
}

// installMigrateGate gives the gate for this build and root to each
// database that migrates on its own: the project stores, the access
// database and the messages database.
func installMigrateGate(version, root, allow string) func(path string, from, to int) error {
	g := devMigrateGate(version, root, allow)
	store.MigrateGate = g
	access.MigrateGate = g
	msgstore.MigrateGate = g
	return g
}

// localStoreCommands open project stores in this process. A build refused a
// migration stops them before they open anything, so none of them skips a
// refused store and exits 0. serve does the same itself, after its socket
// check. drop-project (and project drop) never migrate: with no service
// answering, they read the file without opening the store and delete it.
var localStoreCommands = []string{
	"tui", "import-group-config", "meta", "group", "fts-rebuild", "doc",
	"dedup", "budget", "export-events", "export-memories",
	"export-group-config", "curate", "embed", "sync",
}

// gateMigrations installs this build's migration gate, and refuses a
// command of localStoreCommands when the gate refuses a store under the root.
// allow is AIMEM_DEV_MIGRATE as the command's own environment gave it, read
// before the environment file was loaded: a saved value never opens a
// migration, and an explicit empty value refuses.
func gateMigrations(cmd, allow string) error {
	root := stateRoot()
	gate := installMigrateGate(version, root, allow)
	if !slices.Contains(localStoreCommands, cmd) {
		return nil
	}
	return refusePendingMigrations(root, gate)
}

// refusePendingMigrations asks gate about every database under root that
// this binary would migrate (the project stores, access.db,
// messages/messages.db and a hub's messages/hub.db), and returns the first
// refusal. serve calls it before
// it opens anything, so a refused build stops whole instead of running with
// some stores skipped.
func refusePendingMigrations(root string, gate func(path string, from, to int) error) error {
	if gate == nil {
		return nil
	}
	pending, err := store.PendingMigrations(root)
	if err != nil {
		return err
	}
	for _, path := range slices.Sorted(maps.Keys(pending)) {
		if err := gate(path, pending[path], store.CurrentSchema); err != nil {
			return err
		}
	}
	v, err := access.PendingMigration(root)
	if err != nil {
		return err
	}
	if v > 0 {
		if err := gate(filepath.Join(root, "access.db"), v, access.Schema); err != nil {
			return err
		}
	}
	v, err = msgstore.PendingMigration(root)
	if err != nil {
		return err
	}
	if v > 0 {
		if err := gate(filepath.Join(msgstore.Dir(root), "messages.db"), v, msgstore.Schema); err != nil {
			return err
		}
	}
	v, err = msgstore.PendingMigrationHub(root)
	if err != nil {
		return err
	}
	if v > 0 {
		return gate(msgstore.HubPath(root), v, msgstore.Schema)
	}
	return nil
}
