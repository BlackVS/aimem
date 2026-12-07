//go:build windows

package waitstate

import (
	"os/user"
	"testing"

	"golang.org/x/sys/windows"
)

// dirDACL is the DACL of dir in SDDL, and the DACL that grants the current
// user alone, protected and inherited, as Windows renders it (a well-known
// account such as the built-in Administrator is rendered by its alias).
func dirDACL(t *testing.T, dir string) (dacl, want string) {
	t.Helper()
	sd, err := windows.GetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	u, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	w, err := windows.SecurityDescriptorFromString("D:P(A;OICI;FA;;;" + u.Uid + ")")
	if err != nil {
		t.Fatal(err)
	}
	return sd.String(), w.String()
}
