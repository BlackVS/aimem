package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
)

func TestTaskSizeCommand(t *testing.T) {
	var sent map[string]any
	answer, fail := `{"id":"01a27321-3c3e-7000-b513-1c755a8c66ab","revision":4,"size":"M"}`, error(nil)
	old := taskTriageCall
	taskTriageCall = func(_ context.Context, args map[string]any) (string, error) {
		sent = args
		return answer, fail
	}
	t.Cleanup(func() { taskTriageCall = old })
	var out bytes.Buffer
	if err := runTask([]string{"size", "--task", "01a27321-3c3e", "--size", "M", "--revision", "3", "--key", "k1"}, &out); err != nil {
		t.Fatal(err)
	}
	if sent["size"] != "M" || sent["expected_revision"] != int64(3) || sent["id"] != "01a27321-3c3e" || sent["idempotency_key"] != "k1" {
		t.Fatalf("sent %v", sent)
	}
	if got := out.String(); got != "task 01a27321-3c3e-7000-b513-1c755a8c66ab revision 4: size M\n" {
		t.Fatalf("printed %q", got)
	}
	// clear sends the empty size.
	answer = `{"id":"01a27321-3c3e-7000-b513-1c755a8c66ab","revision":5}`
	out.Reset()
	if err := runTask([]string{"size", "--task", "01a27321-3c3e", "--size", "clear", "--revision", "4"}, &out); err != nil || sent["size"] != "" || !strings.Contains(out.String(), "size not set") {
		t.Fatalf("clear: %v %v %q", err, sent, out.String())
	}
	// Every other spelling is refused before any call.
	for _, bad := range []string{"m", "Medium", "XXL", " M", "none"} {
		sent = nil
		if err := runTask([]string{"size", "--task", "x", "--size", bad, "--revision", "1"}, &out); err == nil || sent != nil {
			t.Fatalf("size %q: %v %v", bad, err, sent)
		}
	}
	for _, args := range [][]string{{"size"}, {"size", "--task", "x", "--size", "M"}, {"size", "--task", "x", "--size", "M", "--revision", "0"}} {
		if err := runTask(args, &out); err == nil || !strings.Contains(err.Error(), "usage: aimem task size") {
			t.Fatalf("%v: %v", args, err)
		}
	}
	// An older hub refuses the field: said in plain words.
	fail = errors.New(`invalid JSON body: json: unknown field "size"`)
	if err := runTask([]string{"size", "--task", "x", "--size", "M", "--revision", "1"}, &out); err == nil || !strings.Contains(err.Error(), "predates typed task sizes") {
		t.Fatalf("older hub: %v", err)
	}
}
