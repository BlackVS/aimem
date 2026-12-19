package teamsession

// The home's local service, for a team conversation's hub name
// (docs/DESIGN-agent-messaging.md section 10.2, answer 6; docs/MESSAGES.md,
// "A team conversation"). A team conversation reaches the hub channel only
// through the service of the home's state root, never another one: the
// service reads the hub binding under its own root, so another service
// would act as another root's names.

import (
	"errors"

	"path/filepath"
	"runtime"
	"strings"
)

// The variables that name the home's installation; aicrew gives both
// (AIMEM_SOCKET as <AIMEM_STATE_DIR>/aimem.sock).
const (
	StateDirVar = "AIMEM_STATE_DIR"
	SocketVar   = "AIMEM_SOCKET"
)

// SocketName is the socket's file under the home's state root.
const SocketName = "aimem.sock"

var (
	// ErrNoHomeRoot: no state root of the home.
	ErrNoHomeRoot = errors.New("a team conversation's messages need the home's state root: AIMEM_STATE_DIR is not set to an absolute path without a .. segment")
	// ErrForeignSocket: AIMEM_SOCKET names another socket.
	ErrForeignSocket = errors.New("a team conversation's messages go only through the home's local service: AIMEM_SOCKET does not name <AIMEM_STATE_DIR>/aimem.sock")
)

// HubChannel answers the home's state root and the socket of its local
// service, both cleaned, or why a team conversation has neither. The root
// is AIMEM_STATE_DIR. The socket is <root>/aimem.sock; an AIMEM_SOCKET
// that names another path is refused, and the socket dialled is always
// <root>/aimem.sock, never AIMEM_SOCKET's own spelling. A path counts only
// when it is absolute with no ".." segment: a link before a ".." would make
// the cleaned path another directory than the one the system resolves.
// On Windows a path in another case, or with the other separator, is the
// same path.
func HubChannel(getenv func(string) string) (root, socket string, err error) {
	root, ok := cleanAbs(getenv(StateDirVar))
	if !ok {
		return "", "", ErrNoHomeRoot
	}
	socket = filepath.Join(root, SocketName)
	if v := getenv(SocketVar); v != "" {
		s, ok := cleanAbs(v)
		if !ok || !samePath(s, socket) {
			return "", "", ErrForeignSocket
		}
	}
	return root, socket, nil
}

func cleanAbs(p string) (string, bool) {
	if p == "" || !filepath.IsAbs(p) {
		return "", false
	}
	for _, seg := range strings.Split(filepath.ToSlash(p), "/") {
		if seg == ".." {
			return "", false
		}
	}
	return filepath.Clean(p), true
}

func samePath(a, b string) bool {
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}
