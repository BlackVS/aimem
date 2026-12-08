package codexapp_test

import (
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"aimem/internal/codexapp"
	"aimem/internal/codexapp/codexapptest"
)

func dial(t *testing.T, s *codexapptest.Server) *codexapp.Conn {
	t.Helper()
	c, err := codexapp.Dial(s.Path, "test", time.Now().Add(10*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

// The client sends initialize, initialized, thread/read and turn/start,
// and nothing else; turn/start carries the thread and one text item only.
func TestCallsAndTheirFields(t *testing.T) {
	s := codexapptest.New(t)
	c := dial(t, s)
	if c.Version != "0.174.0" {
		t.Errorf("version %q: the text after the first slash, whatever the prefix", c.Version)
	}
	st, err := c.ThreadStatus("T")
	if err != nil || st != codexapp.Idle {
		t.Fatalf("status %q %v", st, err)
	}
	if err := c.StartTurn("T", "the line"); err != nil {
		t.Fatal(err)
	}
	c.Close()
	time.Sleep(100 * time.Millisecond)
	if m := s.Methods(); !slices.Equal(m, []string{"initialize", "initialized", "thread/read", "turn/start"}) {
		t.Errorf("methods %v", m)
	}
	reqs := s.Requests()
	if p := reqs[2].Params; !reflect.DeepEqual(p, map[string]any{"threadId": "T"}) {
		t.Errorf("thread/read params %v", p)
	}
	want := map[string]any{"threadId": "T", "input": []any{map[string]any{"type": "text", "text": "the line"}}}
	if p := reqs[3].Params; !reflect.DeepEqual(p, want) {
		t.Errorf("turn/start params %v, want only the thread and one text item", p)
	}
}

func TestStatusesAndRefusals(t *testing.T) {
	s := codexapptest.New(t)
	for _, want := range []string{codexapp.Active, codexapp.NotLoaded, codexapp.SystemError} {
		s.SetStatus(want)
		if st, err := dial(t, s).ThreadStatus("T"); err != nil || st != want {
			t.Errorf("%s: %q %v", want, st, err)
		}
	}
	s.SetStatus("")
	var rpc *codexapp.RPCError
	if _, err := dial(t, s).ThreadStatus("T"); !errors.As(err, &rpc) || rpc.Code != -32600 {
		t.Errorf("an error answer: %v", err)
	}
}

// Answers in a form the client does not know are ErrForm, never a status;
// fields it does not read are ignored. One row per form of the closed
// list (the owner's criterion 5, 2026-12-08).
func TestUnknownForms(t *testing.T) {
	s := codexapptest.New(t)
	for _, c := range []struct{ name, raw string }{
		{"a renamed status", `{"thread":{"id":"T","state":{"type":"idle"}}}`},
		{"no thread", `{"threads":[]}`},
		{"no id", `{"thread":{"status":{"type":"idle"}}}`},
		{"another thread", `{"thread":{"id":"U","status":{"type":"idle"}}}`},
		{"an unknown status type", `{"thread":{"id":"T","status":{"type":"sleeping"}}}`},
		{"a status that is not an object", `{"thread":{"id":"T","status":"idle"}}`},
		{"a result that is not an object", `[1]`},
		{"a lone renamed type", `{"thread":{"id":"T","status":{"Type":"idle"}}}`},
		{"a renamed thread", `{"Thread":{"id":"T","status":{"type":"idle"}}}`},
		{"a renamed id", `{"thread":{"ID":"T","status":{"type":"idle"}}}`},
	} {
		s.SetRaw("thread/read", c.raw)
		if st, err := dial(t, s).ThreadStatus("T"); !errors.Is(err, codexapp.ErrForm) {
			t.Errorf("%s: %q %v", c.name, st, err)
		}
	}
	// Keys are read by their exact spelling: a renamed "Type" beside the
	// known "type" is an extra field, and cannot turn active into idle.
	s.SetRaw("thread/read", `{"thread":{"id":"T","status":{"type":"active","Type":"idle"}}}`)
	if st, err := dial(t, s).ThreadStatus("T"); err != nil || st != codexapp.Active {
		t.Errorf("the pair of spellings: %q %v", st, err)
	}
	s.SetRaw("thread/read", `{"thread":{"id":"T","extra":1,"status":{"type":"idle","activeFlags":[]}},"more":true}`)
	if st, err := dial(t, s).ThreadStatus("T"); err != nil || st != codexapp.Idle {
		t.Errorf("extra fields: %q %v", st, err)
	}
	for _, raw := range []string{`{"started":true}`, `{"turn":false}`, `{"turn":"u1"}`, `{"turn":null}`, `{"Turn":{"id":"u1"}}`} {
		s.SetRaw("turn/start", raw)
		if err := dial(t, s).StartTurn("T", "x"); !errors.Is(err, codexapp.ErrForm) {
			t.Errorf("turn/start answered %s: %v", raw, err)
		}
	}
	s.SetRaw("initialize", `{"UserAgent":"x/0.174.0"}`)
	if _, err := codexapp.Dial(s.Path, "test", time.Now().Add(5*time.Second)); !errors.Is(err, codexapp.ErrForm) {
		t.Errorf("a renamed userAgent: %v", err)
	}
	s.SetRaw("initialize", `{"codexHome":"/x"}`)
	if _, err := codexapp.Dial(s.Path, "test", time.Now().Add(5*time.Second)); !errors.Is(err, codexapp.ErrForm) {
		t.Errorf("no userAgent: %v", err)
	}
}

// A request of the server's carries its own id, which may equal the
// client's: it is skipped, not taken for the answer.
func TestServerRequestWithOurID(t *testing.T) {
	s := codexapptest.New(t)
	s.AskFirst()
	c := dial(t, s)
	if st, err := c.ThreadStatus("T"); err != nil || st != codexapp.Idle {
		t.Fatalf("status %q %v", st, err)
	}
	if err := c.StartTurn("T", "x"); err != nil {
		t.Fatal(err)
	}
}

func TestNoSocket(t *testing.T) {
	if _, err := codexapp.Dial(t.TempDir()+"/none.sock", "test", time.Now().Add(time.Second)); err == nil {
		t.Error("dialled nothing")
	}
}
