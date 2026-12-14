// Command fakeaimem stands in for aimem in scripts/test-opencode-delivery.mjs.
// It records every call (its arguments, its input, its working directory
// CLAUDE_PROJECT_DIR and its own executable) as one JSON line in
// $FAKE_AIMEM_LOG. A `deliver` call answers with the next entry of
// $FAKE_AIMEM_SCRIPT, a JSON list of {out, exit, sleep_ms, split_at}; past
// its end it prints nothing. A `failure-recall` call answers with the one
// entry in $FAKE_AIMEM_RECALL.
// With split_at the answer is written in two writes, split at that byte,
// with a pause between them.
// A `waiter --once` call reads only its first line (the plugin keeps stdin
// open) and answers with the next entry of $FAKE_AIMEM_WAIT; past its end,
// and for an entry with hold, it waits until stdin ends, records that as a
// call `waiter-stdin-ended` and prints nothing.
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
	Hold    bool   `json:"hold"`
}

func main() {
	args := os.Args[1:]
	logPath := os.Getenv("FAKE_AIMEM_LOG")
	waiter := len(args) == 2 && args[0] == "waiter" && args[1] == "--once"
	stdin := bufio.NewReader(os.Stdin)
	var in []byte
	if waiter {
		in, _ = stdin.ReadBytes('\n')
	} else {
		in, _ = io.ReadAll(stdin)
	}
	deliver := len(args) > 0 && args[0] == "deliver"
	n := 0
	if deliver {
		n = count(logPath, "deliver")
	} else if waiter {
		n = count(logPath, "waiter")
	}
	wd, _ := os.Getwd()
	self, _ := os.Executable()
	record(logPath, map[string]any{
		"args": args, "stdin": string(in), "cwd": wd, "exe": self,
		"claude_project_dir": os.Getenv("CLAUDE_PROJECT_DIR"),
	})
	var a answer
	switch {
	case waiter:
		var script []answer
		if b, err := os.ReadFile(os.Getenv("FAKE_AIMEM_WAIT")); err == nil {
			_ = json.Unmarshal(b, &script)
		}
		if n >= len(script) || script[n].Hold {
			_, _ = io.Copy(io.Discard, stdin)
			record(logPath, map[string]any{"args": []string{"waiter-stdin-ended"}, "stdin": "", "cwd": wd, "exe": self})
			return
		}
		a = script[n]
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

// record appends one call to the log.
func record(logPath string, rec map[string]any) {
	line, _ := json.Marshal(rec)
	if f, err := os.OpenFile(logPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
		_, _ = f.Write(append(line, '\n'))
		_ = f.Close()
	}
}

// count counts the calls of one command recorded before this one.
func count(logPath, command string) int {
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
		if json.Unmarshal(sc.Bytes(), &rec) == nil && len(rec.Args) > 0 && rec.Args[0] == command {
			n++
		}
	}
	return n
}
