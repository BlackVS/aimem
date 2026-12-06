// Command fakeaimem stands in for aimem in scripts/test-opencode-delivery.mjs.
// It records every call (its arguments, its input, its working directory
// CLAUDE_PROJECT_DIR and its own executable) as one JSON line in
// $FAKE_AIMEM_LOG. A `deliver` call answers with the next entry of
// $FAKE_AIMEM_SCRIPT, a JSON list of {out, exit, sleep_ms, split_at}; past
// its end it prints nothing. A `failure-recall` call answers with the one
// entry in $FAKE_AIMEM_RECALL.
// With split_at the answer is written in two writes, split at that byte,
// with a pause between them.
package main

import (
	"bufio"
	"encoding/json"
	"io"
	"os"
	"time"
)

type answer struct {
	Out     string `json:"out"`
	Exit    int    `json:"exit"`
	SleepMs int    `json:"sleep_ms"`
	SplitAt int    `json:"split_at"`
}

func main() {
	in, _ := io.ReadAll(os.Stdin)
	args := os.Args[1:]
	logPath := os.Getenv("FAKE_AIMEM_LOG")
	deliver := len(args) > 0 && args[0] == "deliver"
	n := 0
	if deliver {
		n = delivers(logPath)
	}
	wd, _ := os.Getwd()
	self, _ := os.Executable()
	line, _ := json.Marshal(map[string]any{
		"args": args, "stdin": string(in), "cwd": wd, "exe": self,
		"claude_project_dir": os.Getenv("CLAUDE_PROJECT_DIR"),
	})
	if f, err := os.OpenFile(logPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
		_, _ = f.Write(append(line, '\n'))
		_ = f.Close()
	}
	var a answer
	switch {
	case deliver:
		var script []answer
		if b, err := os.ReadFile(os.Getenv("FAKE_AIMEM_SCRIPT")); err == nil {
			_ = json.Unmarshal(b, &script)
		}
		if n >= len(script) {
			return
		}
		a = script[n]
	case len(args) > 0 && args[0] == "failure-recall":
		if b, err := os.ReadFile(os.Getenv("FAKE_AIMEM_RECALL")); err == nil {
			_ = json.Unmarshal(b, &a)
		}
	default:
		return
	}
	time.Sleep(time.Duration(a.SleepMs) * time.Millisecond)
	out := []byte(a.Out)
	if a.SplitAt > 0 && a.SplitAt < len(out) {
		_, _ = os.Stdout.Write(out[:a.SplitAt])
		_ = os.Stdout.Sync()
		time.Sleep(300 * time.Millisecond)
		out = out[a.SplitAt:]
	}
	_, _ = os.Stdout.Write(out)
	os.Exit(a.Exit)
}

// delivers counts the deliver calls recorded before this one.
func delivers(logPath string) int {
	f, err := os.Open(logPath)
	if err != nil {
		return 0
	}
	defer f.Close()
	n := 0
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	for sc.Scan() {
		var rec struct {
			Args []string `json:"args"`
		}
		if json.Unmarshal(sc.Bytes(), &rec) == nil && len(rec.Args) > 0 && rec.Args[0] == "deliver" {
			n++
		}
	}
	return n
}
