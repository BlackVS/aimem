package server

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"aimem/internal/msgstore"
)

// hubWaitCall opens w2's wait at the hub and gives its answer.
func (g *hubRig) hubWaitCall(t *testing.T, handle, rest string) <-chan identityResp {
	done := make(chan identityResp, 1)
	go func() {
		done <- g.do(t, "POST", "/v1/hub/messages/wait", g.alice, agentBody("w2", handle, rest))
	}()
	return done
}

func hubWaitAnswer(t *testing.T, r identityResp) msgstore.HubWait {
	t.Helper()
	var w msgstore.HubWait
	if r.status != 200 || json.Unmarshal(r.body, &w) != nil || w.Messages == nil || !w.Valid() {
		t.Fatalf("%d %s", r.status, r.body)
	}
	return w
}

// wakes sends w1's message to w2 that asks for a reply.
func (g *hubRig) wakes(t *testing.T, handle, key string) string {
	t.Helper()
	var m msgstore.Message
	json.Unmarshal(g.mustDo(t, "POST", "/v1/hub/messages", g.alice, agentBody("w1", handle,
		`"conversation":"hub:c1","to":["w2"],"subject":"s","text":"`+hubSecretText+`","reply_required":true,"idempotency_key":"`+key+`"`), 200), &m)
	return m.Address
}

func TestHubWait(t *testing.T) {
	g := newHubRig(t)
	h := g.hubTalk(t)
	// hub:c1#1 asks for nothing, so the wait stays open until the send.
	open := g.hubWaitCall(t, h["w2"], `"wait_seconds":60`)
	parked(t, g.s, 1)
	addr := g.wakes(t, h["w1"], "q1")
	first := <-open
	w := hubWaitAnswer(t, first)
	if len(w.Messages) != 1 || w.Messages[0] != addr || strings.Contains(string(first.body), "w1") || strings.Contains(string(first.body), hubSecretText) {
		t.Fatalf("the answer: %s", first.body)
	}
	// Without known, the same set answers at once; with it, it holds.
	if again := hubWaitAnswer(t, <-g.hubWaitCall(t, h["w2"], `"wait_seconds":60`)); again.Mark != w.Mark {
		t.Fatalf("asked again: %+v", again)
	}
	if end := hubWaitAnswer(t, <-g.hubWaitCall(t, h["w2"], `"wait_seconds":1,"known":"`+w.Mark+`"`)); len(end.Messages) != 0 {
		t.Fatalf("the known set: %+v", end)
	}
	known := `"wait_seconds":60,"known":"` + w.Mark + `"`
	open = g.hubWaitCall(t, h["w2"], known)
	parked(t, g.s, 1)
	// A second wait of the claim ends the first with nothing.
	second := g.hubWaitCall(t, h["w2"], known)
	if got := hubWaitAnswer(t, <-open); len(got.Messages) != 0 {
		t.Fatalf("the first of two: %+v", got)
	}
	parked(t, g.s, 1)
	// One that does not prove the claim ends none.
	if r := <-g.hubWaitCall(t, h["w1"], known); r.status != 403 || r.code() != "not_holder" {
		t.Fatalf("another handle: %d %s", r.status, r.body)
	}
	if n := g.s.waits.parked.Load(); n != 1 {
		t.Fatalf("%d open waits after a refused one", n)
	}
	// One that is answered at once ends the open one too: without a known
	// mark, and with the mark of another set.
	for _, rest := range []string{`"wait_seconds":60`, `"wait_seconds":60,"known":"` + strings.Repeat("0", 32) + `"`} {
		if got := hubWaitAnswer(t, <-g.hubWaitCall(t, h["w2"], rest)); got.Mark != w.Mark {
			t.Fatalf("answered at once: %+v", got)
		}
		select {
		case r := <-second:
			if got := hubWaitAnswer(t, r); len(got.Messages) != 0 {
				t.Fatalf("the open one beside it: %+v", got)
			}
		case <-time.After(20 * time.Second):
			t.Fatal("a wait answered at once left the open one")
		}
		second = g.hubWaitCall(t, h["w2"], known)
		parked(t, g.s, 1)
	}
	next := g.wakes(t, h["w1"], "q2")
	if got := hubWaitAnswer(t, <-second); len(got.Messages) != 2 || got.Messages[1] != next {
		t.Fatalf("the second: %+v", got)
	}
	g.assertNoSecretLeak(t)
}

// TestHubWaitReplacedAtItsLook: a later wait takes the place of one that
// has begun to look and has read nothing yet, and then a message that may
// wake is stored. The earlier one reads it and answers empty.
func TestHubWaitReplacedAtItsLook(t *testing.T) {
	g := newHubRig(t)
	h := g.hubTalk(t)
	defer func(d time.Duration) { waitRecheck = d }(waitRecheck)
	waitRecheck = 10 * time.Millisecond
	until := func(what string, ok func() bool) {
		t.Helper()
		for end := time.Now().Add(20 * time.Second); !ok(); time.Sleep(time.Millisecond) {
			if time.Now().After(end) {
				t.Fatal(what)
			}
		}
	}
	open := g.hubWaitCall(t, h["w2"], `"wait_seconds":60`)
	until("no wait took the place", func() bool {
		g.s.hubWaits.mu.Lock()
		defer g.s.hubWaits.mu.Unlock()
		return g.s.hubWaits.m["w2"] != nil
	})
	db, err := sql.Open("sqlite", msgstore.HubPath(g.s.reg.Root())+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	exec := func(q string) {
		t.Helper()
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	// While this holds the store, no look gets past its read, so a wait that
	// is not in its pause stays at it.
	exec(`BEGIN EXCLUSIVE`)
	until("the wait did not leave its pause", func() bool { return g.s.waits.parked.Load() == 0 })
	time.Sleep(50 * time.Millisecond) // into the read; without it the test only checks less
	_, done := g.s.hubWaits.open("w2")
	defer done()
	exec(`UPDATE messages SET reply_required = 1 WHERE conv = 1 AND seq = 1`)
	exec(`COMMIT`)
	if got := hubWaitAnswer(t, <-open); len(got.Messages) != 0 {
		t.Fatalf("the replaced wait answered %+v", got)
	}
	// The message is one that a wait in its place answers.
	if got := hubWaitAnswer(t, <-g.hubWaitCall(t, h["w2"], `"wait_seconds":60`)); len(got.Messages) != 1 {
		t.Fatalf("the later wait: %+v", got)
	}
}

// TestHubWaitEndsWithTheClaim: each change that ends a claim ends its open
// wait with the refusal at once, not at the wait's next look.
func TestHubWaitEndsWithTheClaim(t *testing.T) {
	defer func(d time.Duration) { waitRecheck = d }(waitRecheck)
	waitRecheck = time.Hour
	for _, c := range []struct {
		label, method, path, body string
		admin                     bool
	}{
		{"taken over", "POST", "/v1/hub/names/w2/claim", `{"key":"` + hubNameKey + `","session":"s-new","take_over":true}`, false},
		{"claimed again", "POST", "/v1/hub/names/w2/claim", `{"key":"` + hubNameKey + `","session":"s-w2"}`, false},
		{"released", "POST", "/v1/hub/names/w2/release", `{"key":"` + hubNameKey + `","session":"s-w2"}`, false},
		{"disabled", "PUT", "/v1/hub/names/w2/state", `{"state":"disabled"}`, true},
		{"a new key", "PUT", "/v1/hub/names/w2/key", `{"key_digest":"` + msgstore.Digest(hubNameKey2) + `"}`, false},
		{"the key revoked", "DELETE", "/v1/hub/names/w2/key", "", false},
	} {
		t.Run(c.label, func(t *testing.T) {
			g := newHubRig(t)
			h := g.hubTalk(t)
			open := g.hubWaitCall(t, h["w2"], `"wait_seconds":60`)
			parked(t, g.s, 1)
			bearer := g.alice
			if c.admin {
				bearer = g.env
			}
			g.mustDo(t, c.method, c.path, bearer, c.body, 200)
			if r := <-open; r.status != 403 || r.code() != "not_holder" {
				t.Fatalf("%d %s", r.status, r.body)
			}
		})
	}
}

func TestHubWaitRefusals(t *testing.T) {
	g := newHubRig(t)
	h := g.hubTalk(t)
	for label, rest := range map[string]string{
		"no wait_seconds":    ``,
		"zero":               `"wait_seconds":0`,
		"negative":           `"wait_seconds":-1`,
		"over":               `"wait_seconds":61`,
		"a fraction":         `"wait_seconds":1.5`,
		"text":               `"wait_seconds":"1"`,
		"null":               `"wait_seconds":null`,
		"a mark out of form": `"wait_seconds":1,"known":"SECRET-VALUE"`,
		"a mark, a number":   `"wait_seconds":1,"known":987654321`,
		"an unknown field":   `"wait_seconds":1,"turn":"idle"`,
	} {
		r := <-g.hubWaitCall(t, h["w2"], rest)
		if r.status != 400 || strings.Contains(string(r.body), "SECRET-VALUE") || strings.Contains(string(r.body), "987654321") {
			t.Errorf("%s: %d %s", label, r.status, r.body)
		}
	}
}

// TestHubWaitCountsToNoRate: no rate of the hub counts a wait, so a name at
// its bound is still told.
func TestHubWaitCountsToNoRate(t *testing.T) {
	g := newHubRig(t)
	h := g.hubTalk(t)
	g.mustDo(t, "PUT", "/v1/hub/bounds/pair/hour", g.env, `{"limit":2}`, 200)
	for range 3 {
		hubWaitAnswer(t, <-g.hubWaitCall(t, h["w2"], `"wait_seconds":1`))
	}
	g.wakes(t, h["w1"], "at-the-bound")
	if r := g.do(t, "POST", "/v1/hub/messages", g.alice, agentBody("w1", h["w1"], `"conversation":"hub:c1","to":["w2"],"subject":"s","text":"t","idempotency_key":"over"`)); r.status == 200 {
		t.Fatalf("over the bound: %s", r.body)
	}
	if w := hubWaitAnswer(t, <-g.hubWaitCall(t, h["w2"], `"wait_seconds":1`)); len(w.Messages) != 1 {
		t.Fatalf("at the bound: %+v", w)
	}
}

// TestHubWaitEndsAtShutdown: the stop of the hub's listener answers an open
// wait, which would hold the shutdown to its end otherwise.
func TestHubWaitEndsAtShutdown(t *testing.T) {
	g := newHubRig(t)
	h := g.hubTalk(t)
	addr := freeAddr(t)
	cert, key := testCert(t)
	srv, err := g.s.ListenTCP(addr, g.env, cert, key, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { srv.Close() })
	c := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
	body := []byte(agentBody("w2", h["w2"], `"wait_seconds":60`))
	done := make(chan string, 1)
	go func() {
		for i := 0; ; i++ {
			req, _ := http.NewRequest("POST", "https://"+addr+"/v1/hub/messages/wait", bytes.NewReader(body))
			req.Header.Set("Authorization", "Bearer "+g.alice)
			resp, err := c.Do(req)
			if err != nil && i < 100 && strings.Contains(err.Error(), "refused") {
				time.Sleep(50 * time.Millisecond) // the listener is not up yet
				continue
			}
			if err != nil {
				done <- err.Error()
				return
			}
			b, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			done <- fmt.Sprintf("%d %s", resp.StatusCode, strings.TrimSpace(string(b)))
			return
		}
	}()
	parked(t, g.s, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		t.Fatalf("shutdown: %v", err)
	}
	if got := <-done; got != `200 {"messages":[],"mark":""}` {
		t.Fatalf("the open wait: %s", got)
	}
}

func freeAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().String()
}

// testCert writes a certificate and its key for the test's own listener.
func testCert(t *testing.T) (cert, key string) {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &k.PublicKey, k)
	if err != nil {
		t.Fatal(err)
	}
	kder, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	cert, key = filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	for p, b := range map[string]*pem.Block{cert: {Type: "CERTIFICATE", Bytes: der}, key: {Type: "PRIVATE KEY", Bytes: kder}} {
		if err := os.WriteFile(p, pem.EncodeToMemory(b), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return cert, key
}
