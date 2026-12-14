//go:build !windows

package waitstate

import "testing"

func dirDACL(t *testing.T, dir string) (dacl, me string) {
	t.Fatal("no DACL outside Windows")
	return "", ""
}
