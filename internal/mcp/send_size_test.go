package mcp

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"aimem/internal/msgstore"
)

// A send inside every documented bound passes the route also when the
// client writes each character as a \u escape (Python's default): a
// 6,000-character text of a character outside the BMP is 72,000 bytes, and
// ten refs of 512 escaped characters 30,720 more. The facade passes the
// arguments through as written, so the route sees those bytes.
func TestSendEscapedLargestText(t *testing.T) {
	m := newMessaging(t)
	arch := m.named("arch")
	worker := m.named("worker")
	esc := `\u` // the escape's lead, as a client writes it
	text := strings.Repeat(esc+"d83d"+esc+"de00", msgstore.TextLimit)
	var refs []string
	for i := range 10 {
		refs = append(refs, `"`+strings.Repeat(esc+"0072", 511)+fmt.Sprint(i)+`"`)
	}
	args := `{"to":["worker"],"subject":"big","idempotency_key":"k","text":"` + text + `","refs":[` + strings.Join(refs, ",") + `]}`
	if len(args) < 100000 {
		t.Fatalf("the arguments are %d bytes; the case needs them past 100,000", len(args))
	}
	raw := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"send","arguments":` + args + `}}`
	var out struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
			IsError bool `json:"isError"`
		} `json:"result"`
	}
	if err := json.Unmarshal(arch.handle(t.Context(), []byte(raw)), &out); err != nil {
		t.Fatal(err)
	}
	if out.Result.IsError || len(out.Result.Content) == 0 {
		t.Fatalf("send refused: %+v", out.Result)
	}
	got, isErr := call(t, worker, "find", map[string]any{"message": "local:c1#1"})
	if isErr || strings.Count(got, "\U0001F600") != msgstore.TextLimit {
		t.Fatalf("the stored text is not the 6,000 characters sent:\n%.300s", got)
	}
}
