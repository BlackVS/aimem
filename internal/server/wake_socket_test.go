package server

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"aimem/internal/msgstore"
	"aimem/internal/store"
)

// wakeSocket is the service on a real socket, as `aimem serve` runs it,
// with b claimed by s-b and waking on, and a client of that socket.
func wakeSocket(t *testing.T) (*http.Server, *Server, *http.Client) {
	t.Helper()
	root := t.TempDir()
	sock := filepath.Join(os.TempDir(), fmt.Sprintf("aimem-wake-%d.sock", os.Getpid()))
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
	db, ok := s.messages(httptest.NewRecorder())
	if !ok {
		t.Fatal("no messages store")
	}
	for _, n := range []string{"a", "b"} {
		if _, err := db.Register(msgstore.NewName{Name: n, Client: "claude-code", Role: "r", KeyDigest: msgstore.Digest("k-" + n)}, "op", "box"); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Claim(n, "k-"+n, "s-"+n, false); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.SetWake("b", true, "op"); err != nil {
		t.Fatal(err)
	}
	c := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", sock)
	}}}
	return srv, s, c
}

// socketWait opens b's wait on the socket and gives its answer, or the
// error that ended it.
func socketWait(c *http.Client, seconds int) <-chan string {
	done := make(chan string, 1)
	go func() {
		resp, err := c.Post("http://aimem/v1/messages/wait", "application/json", strings.NewReader(fmt.Sprintf(`{"name":"b","session":"s-b","wait_seconds":%d}`, seconds)))
		if err != nil {
			done <- "error: " + err.Error()
			return
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		if err != nil {
			done <- "error: " + err.Error()
			return
		}
		done <- fmt.Sprintf("%d %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}()
	return done
}

// TestWaitEndsAtShutdown: the service's stop ends an open wait with false
// at once; without it, Shutdown would wait for the request to end.
func TestWaitEndsAtShutdown(t *testing.T) {
	srv, s, c := wakeSocket(t)
	done := socketWait(c, 600)
	time.Sleep(300 * time.Millisecond)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		t.Fatalf("shutdown: %v", err)
	}
	if got := <-done; got != `200 {"waits":false}` {
		t.Fatalf("the open wait: %s", got)
	}
	db, _ := s.messages(httptest.NewRecorder())
	if rs, _ := db.Wakes("b"); len(rs) != 0 {
		t.Fatalf("recorded at the stop: %v", rs)
	}
}

// TestWaitOutlivesWriteTimeout: a wait longer than the socket's write
// timeout of 30 seconds still answers. It takes about 31 seconds.
func TestWaitOutlivesWriteTimeout(t *testing.T) {
	_, _, c := wakeSocket(t)
	done := socketWait(c, 60)
	time.Sleep(31 * time.Second)
	resp, err := c.Post("http://aimem/v1/messages", "application/json", strings.NewReader(`{"name":"a","session":"s-a","to":["b"],"subject":"q","text":"t","reply_required":true,"idempotency_key":"q"}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	select {
	case got := <-done:
		if got != `200 {"waits":true}` {
			t.Fatalf("after 31 seconds: %s", got)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no answer")
	}
}
