//go:build windows

package privatefile

import (
	"errors"
	"os"
	"unsafe"

	"golang.org/x/sys/windows"
)

// MkdirPrivate creates the directory path, whose parent must exist, with a
// protected DACL that grants the current user alone and is inherited by
// what is created in it. A directory already there is kept as it is.
func MkdirPrivate(path string) error {
	me, err := currentUserSID()
	if err != nil {
		return err
	}
	sd, err := windows.SecurityDescriptorFromString("D:P(A;OICI;FA;;;" + me.String() + ")")
	if err != nil {
		return err
	}
	sa := &windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: sd}
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	if err := windows.CreateDirectory(name, sa); err != nil {
		if errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
			if fi, serr := os.Stat(path); serr == nil && fi.IsDir() {
				return nil
			}
		}
		return &os.PathError{Op: "mkdir", Path: path, Err: err}
	}
	return nil
}
