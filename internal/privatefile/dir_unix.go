//go:build !windows

package privatefile

import (
	"errors"
	"io/fs"
	"os"
)

// MkdirPrivate creates the directory path, whose parent must exist,
// readable, writable and searchable by the current user only. A directory
// already there is kept as it is.
func MkdirPrivate(path string) error {
	if err := os.Mkdir(path, 0o700); err != nil {
		if errors.Is(err, fs.ErrExist) {
			if fi, serr := os.Stat(path); serr == nil && fi.IsDir() {
				return nil
			}
		}
		return err
	}
	return os.Chmod(path, 0o700) // the umask can only narrow it; be explicit anyway
}
