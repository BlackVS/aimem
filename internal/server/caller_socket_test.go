//go:build linux || windows

package server

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"aimem/internal/msgstore"
	"aimem/internal/msgstore/holdtest"
	"aimem/internal/store"
)

// TestReleaseGuardOverTheSocket runs the release route through the real
// socket, with a child process as the caller: this test binary posting raw
// HTTP, so the aimem command line plays no part. On Linux a child on a
// pseudo-terminal passes the guard, one without a terminal or with a
// client's marker is refused; on Windows those two are carried out (the
// stated limit). On both, a child started by an executable named like a
// client is refused by its ancestor.
func TestReleaseGuardOverTheSocket(t *testing.T) {
	if os.Getenv("AIMEM_W4_CHILD") != "" {
		t.Skip("the child's own run")
	}
	pc, pc2 := net.Pipe()
	pc.Close()
	pc2.Close()
	if sign, err := agentSign(selfConn{}, pc); err != nil || sign != "" {
		skipOutsideCI(t, fmt.Sprintf("this test runs inside a client's session (%s %v): its children inherit it", sign, err))
	}
	root := t.TempDir()
	sock := filepath.Join(os.TempDir(), fmt.Sprintf("aimem-w4-%d.sock", os.Getpid()))
	t.Setenv("AIMEM_SOCKET", sock)
	reg, err := store.NewRegistry(root)
	if err != nil {
		t.Fatal(err)
	}
	s := New(reg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	srv, ln, err := s.ListenAndServe(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { srv.Close(); ln.Close(); s.Close(); reg.Close(); os.Remove(sock) })

	held := seedHold(t, s, root)

	passed := func(name, got string) {
		t.Helper()
		if strings.HasPrefix(got, "403") || strings.Contains(got, "operator's command") || !strings.Contains(got, "local:c1") {
			t.Fatalf("%s: refused or not at the store: %s", name, got)
		}
	}
	refused := func(name, got, sign string) {
		t.Helper()
		if !strings.HasPrefix(got, "403") || !strings.Contains(got, sign) || !strings.Contains(got, "aimem conversations release local:c1") {
			t.Fatalf("%s: %s", name, got)
		}
		if !held() {
			t.Fatalf("%s: the hold is gone after a refusal", name)
		}
	}
	// The refusals come first, while the conversation is held.
	refused("under a client's executable", child(t, sock, true, nil, clientExe), "runs under claude")
	if !ancestorsOnly {
		refused("no terminal", child(t, sock, false, nil, ""), "has no terminal")
		refused("a marker on a terminal", child(t, sock, true, []string{"OPENCODE=1"}, ""), "carries OPENCODE")
	}
	// A person on a terminal releases the hold.
	if got := child(t, sock, true, nil, ""); !strings.HasPrefix(got, "200") || !strings.Contains(got, "local:c1") || held() {
		t.Fatalf("a person on a terminal: %s (held afterwards: %v)", got, held())
	}
	if ancestorsOnly {
		// Windows reads neither sign: these pass the guard (the stated
		// limit), and the store answers that nothing is held now.
		passed("no terminal, on Windows", child(t, sock, false, nil, ""))
		passed("a marker, on Windows", child(t, sock, true, []string{"OPENCODE=1"}, ""))
	}
}

// seedHold holds local:c1 in the service's own store as a version up to
// 0.29.0 did, and answers whether c1 is still held as GET /v1/holds lists
// it. The hold comes after the service opened the store, which ends holds.
func seedHold(t *testing.T, s *Server, root string) func() bool {
	t.Helper()
	db, err := msgstore.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, n := range []string{"arch", "worker"} {
		if _, err := db.Register(msgstore.NewName{Name: n, Client: "claude-code", Role: "r", KeyDigest: msgstore.Digest("k-" + n)}, "op", "box"); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Claim(n, "k-"+n, "s-"+n, false); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Send("arch", "s-arch", msgstore.SendRequest{To: []string{"worker"}, Subject: "ping", Text: "t", IdempotencyKey: "p0"}); err != nil {
		t.Fatal(err)
	}
	held := func() bool {
		r := httptest.NewRequest("GET", "/v1/holds", nil)
		w := httptest.NewRecorder()
		s.LocalHandler().ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("GET /v1/holds: %d %s", w.Code, w.Body)
		}
		return strings.Contains(w.Body.String(), "local:c1")
	}
	if held() {
		t.Fatal("held before the hold")
	}
	if err := holdtest.Write(filepath.Join(msgstore.Dir(root), "messages.db"), holdtest.Hold{Reg: "local", Conv: 1, Bound: "pair per minute", Kind: "pair",
		Key: "arch>worker", Limit: 4, At: time.Now(), Refused: []string{"arch"}}); err != nil {
		t.Fatal(err)
	}
	return held
}

// skipOutsideCI skips a case that cannot run here, except in CI, where the
// case must run: there it fails, so a pin cannot pass by being skipped.
func skipOutsideCI(t *testing.T, why string) {
	t.Helper()
	if os.Getenv("CI") != "" {
		t.Fatalf("in CI this case must run: %s", why)
	}
	t.Skip(why)
}

// selfConn makes agentSign read this process, to learn whether the test
// itself runs inside a client's session.
type selfConn struct{}

func (selfConn) peerPID(net.Conn) (int, error) { return os.Getpid(), nil }
func (selfConn) read(pid int, env bool, uid int) (proc, error) {
	p, err := osProcs{}.read(pid, env, uid)
	p.tty = true // only the client signs matter here
	return p, err
}

// child runs this test binary as the caller, with the client markers of
// this environment removed and extra added; via names a copy of the binary
// that starts it, standing in for a client's executable. It answers
// "<status> <body>".
func child(t *testing.T, sock string, tty bool, extra []string, via string) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	env := []string{"AIMEM_W4_CHILD=" + sock}
	if via != "" {
		relay := filepath.Join(t.TempDir(), via)
		b, err := os.ReadFile(exe)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(relay, b, 0o755); err != nil {
			t.Fatal(err)
		}
		env = append(env, "AIMEM_W4_RELAY="+exe)
		exe = relay
	}
	cmd := exec.Command(exe, "-test.run=^TestW4Child$", "-test.count=1")
	for _, kv := range os.Environ() {
		if marker([]string{kv}) == "" {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	cmd.Env = append(append(cmd.Env, env...), extra...)
	out, err := os.CreateTemp(t.TempDir(), "out")
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	cmd.Stdout, cmd.Stderr = out, out
	done := childStdin(t, cmd, tty)
	defer done()
	if err := cmd.Run(); err != nil {
		b, _ := os.ReadFile(out.Name())
		t.Fatalf("child: %v\n%s", err, b)
	}
	b, _ := os.ReadFile(out.Name())
	for _, line := range strings.Split(string(b), "\n") {
		if rest, ok := strings.CutPrefix(strings.TrimSpace(line), "W4RESULT "); ok {
			return rest
		}
	}
	t.Fatalf("child gave no result:\n%s", b)
	return ""
}

// TestW4Child is the caller's side of TestReleaseGuardOverTheSocket. As a
// relay it starts the real test binary and passes its output on, so that
// the caller's parent carries the relay's file name.
func TestW4Child(t *testing.T) {
	sock := os.Getenv("AIMEM_W4_CHILD")
	if sock == "" {
		t.Skip("run by TestReleaseGuardOverTheSocket only")
	}
	if real := os.Getenv("AIMEM_W4_RELAY"); real != "" {
		cmd := exec.Command(real, "-test.run=^TestW4Child$", "-test.count=1")
		for _, kv := range os.Environ() {
			if !strings.HasPrefix(kv, "AIMEM_W4_RELAY=") {
				cmd.Env = append(cmd.Env, kv)
			}
		}
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			t.Fatal(err)
		}
		return
	}
	c, err := net.DialTimeout("unix", sock, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	req, _ := http.NewRequestWithContext(context.Background(), "POST", "http://aimem/v1/conversations/c1/release", nil)
	if err := req.Write(c); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(c), req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	fmt.Printf("W4RESULT %d %s\n", resp.StatusCode, strings.TrimSpace(string(body)))
}
