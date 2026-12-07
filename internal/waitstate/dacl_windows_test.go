//go:build windows

package waitstate

import (
	"os/user"
	"testing"

	"golang.org/x/sys/windows"
)

// dirDACL is the DACL of dir in SDDL, with the current user's SID.
func dirDACL(t *testing.T, dir string) (dacl, me string) {
	t.Helper()
	sd, err := windows.GetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	u, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	return sd.String(), u.Uid
}
