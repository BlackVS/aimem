// Command fakeaimem stands in for aimem in scripts/test-opencode-delivery.mjs.
// It records every call (its arguments, its input, its working directory
// and CLAUDE_PROJECT_DIR) as one JSON line in $FAKE_AIMEM_LOG. A
// `deliver` call answers with the next entry of $FAKE_AIMEM_SCRIPT, a JSON
// list of {out, exit, sleep_ms}; past its end it prints nothing.
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"time"
)

type answer struct {
	Out     string `json:"out"`
	Exit    int    `json:"exit"`
	SleepMs int    `json:"sleep_ms"`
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
	line, _ := json.Marshal(map[string]any{
		"args": args, "stdin": string(in), "cwd": wd,
		"claude_project_dir": os.Getenv("CLAUDE_PROJECT_DIR"),
	})
	if f, err := os.OpenFile(logPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
		_, _ = f.Write(append(line, '\n'))
		_ = f.Close()
	}
	if !deliver {
		return
	}
	var script []answer
	if b, err := os.ReadFile(os.Getenv("FAKE_AIMEM_SCRIPT")); err == nil {
		_ = json.Unmarshal(b, &script)
	}
	if n >= len(script) {
		return
	}
	a := script[n]
	time.Sleep(time.Duration(a.SleepMs) * time.Millisecond)
	fmt.Print(a.Out)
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
