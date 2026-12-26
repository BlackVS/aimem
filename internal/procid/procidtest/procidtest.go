// Package procidtest runs a real process under a client's program name for
// the tests that look at one.
package procidtest

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"
	"time"

	"aimem/internal/procid"
)

const (
	runEnv  = "AIMEM_PROCIDTEST_CLIENT" // the client: its value is the test binary
	lookEnv = "AIMEM_PROCIDTEST_LOOK"   // a hook of the client
)

// Seen is what a program that the client runs finds above it.
type Seen struct {
	Client procid.Process // the zero process when it finds none
	Host   string
}

// Main is called first in the TestMain of a package that uses Start. It
// returns false in a test run, and true in a process of this package, whose
// work is then done.
func Main() bool {
	if os.Getenv(lookEnv) != "" {
		var s Seen
		s.Client, _ = procid.Client()
		_, s.Host, _ = procid.Host()
		json.NewEncoder(os.Stdout).Encode(s)
		return true
	}
	self := os.Getenv(runEnv)
	if self == "" {
		return false
	}
	// Each line of the input runs one hook; the client ends with its input.
	for in := bufio.NewScanner(os.Stdin); in.Scan(); {
		c := exec.Command(self)
		c.Env = append(os.Environ(), lookEnv+"=1")
		c.Stdout, c.Stderr = os.Stdout, os.Stderr
		if err := c.Run(); err != nil {
			// The client ends without the hook's answer, so the test that
			// waits for one fails at once.
			fmt.Fprintln(os.Stderr, "procidtest: the hook:", err)
			return true
		}
	}
	return true
}

// Client is a running process.
type Client struct {
	Process procid.Process
	// File is its program's file; Rename moves it.
	File string
	t    *testing.T
	stop func()
	in   io.Writer
	out  *json.Decoder
}

// Start runs a copy of the test binary as program.
func Start(t *testing.T, program string) *Client {
	t.Helper()
	switch runtime.GOOS {
	case "linux", "darwin", "windows":
	default:
		t.Skip("no process lookup on " + runtime.GOOS)
	}
	if runtime.GOOS == "windows" {
		program += ".exe"
	}
	self, err := filepath.Abs(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	c := &Client{t: t, File: filepath.Join(t.TempDir(), program)}
	src, err := os.Open(self)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	dst, err := os.OpenFile(c.File, os.O_CREATE|os.O_WRONLY, 0o700)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(dst, src); err != nil {
		t.Fatal(err)
	}
	if err := dst.Close(); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(c.File)
	cmd.Env = append(os.Environ(), runEnv+"="+self)
	cmd.Stderr = os.Stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	c.in, c.out = in, json.NewDecoder(out)
	c.stop = func() {
		in.Close()
		cmd.Wait()
	}
	t.Cleanup(c.Stop)
	p, st := procid.Lookup(int64(cmd.Process.Pid))
	if st != procid.Alive {
		t.Fatalf("the process reads as %v", st)
	}
	c.Process = p
	return c
}

// Stop ends the process.
func (c *Client) Stop() {
	if c.stop != nil {
		c.stop()
		c.stop = nil
	}
}

// Look runs a program under the client, as the client runs a hook and an
// MCP server, and gives what that program sees.
func (c *Client) Look() Seen {
	c.t.Helper()
	if _, err := io.WriteString(c.in, "look\n"); err != nil {
		c.t.Fatal(err)
	}
	var s Seen
	if err := c.out.Decode(&s); err != nil {
		c.t.Fatal(err)
	}
	return s
}

// Rename gives the running client's file another name in its directory. On
// Windows another process can hold the new file for a moment, so a sharing
// violation is tried again.
func (c *Client) Rename(name string) {
	c.t.Helper()
	to := filepath.Join(filepath.Dir(c.File), name)
	if err := rename(c.File, to, retryUntil(c.t), func() { time.Sleep(10 * time.Millisecond) }); err != nil {
		c.t.Fatal(err)
	}
	c.File = to
}

// retryUntil is nine tenths of the time left before the test binary's own
// deadline (-timeout), so a file that stays held fails its test with the
// error. The zero time, without a deadline, sets no end.
func retryUntil(t *testing.T) time.Time {
	end, ok := t.Deadline()
	if !ok {
		return time.Time{}
	}
	return time.Now().Add(time.Until(end) * 9 / 10)
}

// rename is os.Rename, tried again after a sharing violation until the
// given time; wait runs before each further try.
func rename(from, to string, until time.Time, wait func()) error {
	const errSharingViolation = syscall.Errno(32) // on Windows; another error elsewhere
	for {
		err := os.Rename(from, to)
		if runtime.GOOS != "windows" || !errors.Is(err, errSharingViolation) || !until.IsZero() && !time.Now().Before(until) {
			return err
		}
		wait()
	}
}
