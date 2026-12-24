//go:build windows

// Command limited runs a command as the same user without administrator
// rights: the caller's token without its privileges, with the
// Administrators group for denying only, at medium integrity, as a program
// gets it that nobody started elevated. It exits with the command's code,
// and with 2 where it cannot make that token. With -keep-admin only the
// privileges go: the group and the integrity stay. It is a tool of the tests
// and of scripts/check-client-upgrade.ps1 only; no release holds it.
package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	disableMaxPrivilege = 0x1
	luaToken            = 0x4
)

func main() {
	args := os.Args[1:]
	keepAdmin := len(args) > 0 && args[0] == "-keep-admin"
	if keepAdmin {
		args = args[1:]
	}
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: limited [-keep-admin] COMMAND [ARGUMENT...]")
		os.Exit(2)
	}
	token, err := limitedToken(keepAdmin)
	if err != nil {
		fmt.Fprintln(os.Stderr, "limited:", err)
		os.Exit(2)
	}
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	// Without this Go gives a process with a token the account's default
	// environment, and a caller's sandbox variables are lost.
	cmd.Env = os.Environ()
	// A console of its own, without a window: the caller's belongs to the
	// administrator, and PowerShell fails where it may not read it.
	cmd.SysProcAttr = &syscall.SysProcAttr{Token: syscall.Token(token), CreationFlags: windows.CREATE_NO_WINDOW}
	var ee *exec.ExitError
	if err := cmd.Run(); errors.As(err, &ee) {
		os.Exit(ee.ExitCode())
	} else if err != nil {
		fmt.Fprintln(os.Stderr, "limited:", err)
		os.Exit(2)
	}
}

func limitedToken(keepAdmin bool) (windows.Token, error) {
	var own, limited windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_ALL_ACCESS, &own); err != nil {
		return 0, fmt.Errorf("open the token: %w", err)
	}
	defer own.Close()
	flags := uintptr(disableMaxPrivilege | luaToken)
	if keepAdmin {
		flags = disableMaxPrivilege
	}
	create := windows.NewLazySystemDLL("advapi32.dll").NewProc("CreateRestrictedToken")
	if r, _, err := create.Call(uintptr(own), flags, 0, 0, 0, 0, 0, 0, uintptr(unsafe.Pointer(&limited))); r == 0 {
		return 0, fmt.Errorf("restrict the token: %w", err)
	}
	user, err := own.GetTokenUser()
	if err != nil {
		return 0, err
	}
	// What the command creates belongs to the user, not to Administrators,
	// and the user can open it.
	owner := user.User.Sid
	if err := set(limited, windows.TokenOwner, unsafe.Pointer(&owner), unsafe.Sizeof(owner)); err != nil {
		return 0, fmt.Errorf("set the owner: %w", err)
	}
	system, err := windows.CreateWellKnownSid(windows.WinLocalSystemSid)
	if err != nil {
		return 0, err
	}
	var full []windows.EXPLICIT_ACCESS
	for _, sid := range []*windows.SID{owner, system} {
		full = append(full, windows.EXPLICIT_ACCESS{
			AccessPermissions: windows.GENERIC_ALL,
			AccessMode:        windows.GRANT_ACCESS,
			Trustee:           windows.TRUSTEE{TrusteeForm: windows.TRUSTEE_IS_SID, TrusteeValue: windows.TrusteeValueFromSID(sid)},
		})
	}
	acl, err := windows.ACLFromEntries(full, nil)
	if err != nil {
		return 0, err
	}
	if err := set(limited, windows.TokenDefaultDacl, unsafe.Pointer(&acl), unsafe.Sizeof(acl)); err != nil {
		return 0, fmt.Errorf("set the default permissions: %w", err)
	}
	if keepAdmin {
		return limited, nil
	}
	medium, err := windows.CreateWellKnownSid(windows.WinMediumLabelSid)
	if err != nil {
		return 0, err
	}
	label := windows.Tokenmandatorylabel{Label: windows.SIDAndAttributes{Sid: medium, Attributes: windows.SE_GROUP_INTEGRITY}}
	if err := set(limited, windows.TokenIntegrityLevel, unsafe.Pointer(&label), uintptr(label.Size())); err != nil {
		return 0, fmt.Errorf("set the integrity: %w", err)
	}
	return limited, nil
}

func set(t windows.Token, class uint32, p unsafe.Pointer, n uintptr) error {
	return windows.SetTokenInformation(t, class, (*byte)(p), uint32(n))
}
