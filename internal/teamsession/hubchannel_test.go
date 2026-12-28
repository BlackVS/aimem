package teamsession

import (
	"errors"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// HubChannel by the spellings of AIMEM_STATE_DIR and AIMEM_SOCKET (task R2,
// the architect's addition 3): the same socket, or refused, and never
// another root's.
func TestHubChannelSpellings(t *testing.T) {
	root := t.TempDir()
	sock := filepath.Join(root, SocketName)
	sep := string(filepath.Separator)
	type row struct {
		label, dir, socket string
		want               error // nil: root and sock
	}
	rows := []row{
		{"the home's variables as aicrew gives them", root, sock, nil},
		{"no AIMEM_SOCKET", root, "", nil},
		{"AIMEM_STATE_DIR unset", "", sock, ErrNoHomeRoot},
		{"AIMEM_STATE_DIR relative", "aimem", "", ErrNoHomeRoot},
		{"AIMEM_STATE_DIR with a .. segment", filepath.Join(root, "x") + sep + ".." + sep + filepath.Base(root), "", ErrNoHomeRoot},
		{"AIMEM_STATE_DIR with a trailing separator", root + sep, sock, nil},
		{"AIMEM_STATE_DIR with a . segment", root + sep + "." + sep, sock, nil},
		{"AIMEM_SOCKET with a trailing separator", root, sock + sep, nil},
		{"AIMEM_SOCKET with a . segment", root, root + sep + "." + sep + SocketName, nil},
		{"AIMEM_SOCKET with a doubled separator", root, root + sep + sep + SocketName, nil},
		{"AIMEM_SOCKET with a .. segment", root, root + sep + "x" + sep + ".." + sep + SocketName, ErrForeignSocket},
		{"AIMEM_SOCKET relative", root, SocketName, ErrForeignSocket},
		{"AIMEM_SOCKET another file in the root", root, filepath.Join(root, "other.sock"), ErrForeignSocket},
		{"AIMEM_SOCKET the user's own socket", root, filepath.Join(t.TempDir(), SocketName), ErrForeignSocket},
	}
	if runtime.GOOS == "windows" {
		rows = append(rows,
			row{"another case of the same path (Windows)", root, strings.ToUpper(sock), nil},
			row{"the other separator (Windows)", root, filepath.ToSlash(sock), nil},
			row{"AIMEM_STATE_DIR with the other separator (Windows)", filepath.ToSlash(root), sock, nil},
			row{"AIMEM_STATE_DIR rooted without a drive (Windows)", root[len(filepath.VolumeName(root)):], "", ErrNoHomeRoot},
			row{"AIMEM_STATE_DIR relative to a drive (Windows)", filepath.VolumeName(root) + "x", "", ErrNoHomeRoot},
			row{"AIMEM_SOCKET in the extended-length form (Windows)", root, `\\?\` + sock, ErrForeignSocket})
	} else {
		rows = append(rows, row{"another case is another path", root, strings.ToUpper(sock), ErrForeignSocket})
	}
	for _, r := range rows {
		t.Run(r.label, func(t *testing.T) {
			env := map[string]string{StateDirVar: r.dir, SocketVar: r.socket}
			gotRoot, gotSock, err := HubChannel(func(k string) string { return env[k] })
			if r.want != nil {
				if !errors.Is(err, r.want) || gotRoot != "" || gotSock != "" {
					t.Fatalf("got %q %q %v, want %v", gotRoot, gotSock, err, r.want)
				}
				return
			}
			if err != nil || gotRoot != filepath.Clean(root) || gotSock != sock {
				t.Fatalf("got %q %q %v, want %q %q", gotRoot, gotSock, err, root, sock)
			}
		})
	}
}
