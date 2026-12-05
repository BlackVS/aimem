package adapter

import (
	"os"
	"strings"
	"testing"
	"time"
)

// The wrapper Codex puts around a Stop hook's refusal when it continues the
// turn (codex-cli 0.172.0, lab probe of 2026-12-04).
const hookPromptItem = `<hook_prompt hook_run_id=\"stop:1:/root/.codex/hooks.json\">aimem: messages from other agents on this machine.\naimem delivered them to local:b ...</hook_prompt>`

func userItem(turn, id, text string) string {
	return `{"type":"event_msg","payload":{"type":"item_completed","turn_id":"` + turn + `","item":{"type":"UserMessage","id":"` + id + `","content":[{"type":"text","text":"` + text + `"}]}}}`
}

func agentItem(turn, id, text string) string {
	return `{"type":"event_msg","payload":{"type":"item_completed","turn_id":"` + turn + `","item":{"type":"AgentMessage","id":"` + id + `","content":[{"type":"Text","text":"` + text + `"}]}}}`
}

// A refused stop's continuation is a user item in the same turn; the turn
// keeps the person's prompt as its request.
func TestCodexSkipsHookPrompt(t *testing.T) {
	tp := writeTranscript(t, []string{
		`{"type":"event_msg","payload":{"type":"task_started","turn_id":"t1"}}`,
		userItem("t1", "i1", "the person's prompt"),
		agentItem("t1", "m1", "first reply"),
		userItem("t1", "i2", hookPromptItem),
		agentItem("t1", "m2", "reply to the mail"),
		`{"type":"event_msg","payload":{"type":"task_complete","turn_id":"t1","last_agent_message":"reply to the mail"}}`,
	})
	p := buildCodex(t, map[string]any{
		"session_id": "s", "turn_id": "t1", "transcript_path": tp,
		"cwd": t.TempDir(), "hook_event_name": "Stop", "stop_hook_active": true,
	})
	if p.Event.UserRequest != "the person's prompt" {
		t.Fatalf("request %q, want the person's prompt", p.Event.UserRequest)
	}
}

// A person's prompt that contains the wrapper's text after its start is the
// person's, and is recorded.
func TestCodexKeepsPromptMentioningHookPrompt(t *testing.T) {
	for _, prompt := range []string{
		`explain this: ` + hookPromptItem,
		` ` + hookPromptItem,
		`<hook_prompt>no attribute</hook_prompt>`,
	} {
		tp := writeTranscript(t, []string{
			`{"type":"event_msg","payload":{"type":"task_started","turn_id":"t1"}}`,
			userItem("t1", "i1", prompt),
			`{"type":"event_msg","payload":{"type":"task_complete","turn_id":"t1","last_agent_message":"done"}}`,
		})
		p := buildCodex(t, map[string]any{
			"session_id": "s", "turn_id": "t1", "transcript_path": tp,
			"cwd": t.TempDir(), "hook_event_name": "Stop",
		})
		want := strings.ReplaceAll(prompt, `\"`, `"`)
		want = strings.ReplaceAll(want, `\n`, "\n")
		if p.Event.UserRequest != want {
			t.Fatalf("request %q, want %q", p.Event.UserRequest, want)
		}
	}
}

// A refused stop is one turn (lab rollouts of 2026-12-05): task_started,
// the prompt, the first reply, the wrapper, the reply to the mail, and
// task_complete only after the continuation. submit-codex runs at both
// Stops under one key, so the journal, which keeps the first record of a
// key (TestAppendIdempotent), holds the turn once, as it stood at the first
// Stop: the person's prompt and the first reply.
func TestCodexRefusedStopIsOneTurn(t *testing.T) {
	old := TranscriptShare
	TranscriptShare = 300 * time.Millisecond
	defer func() { TranscriptShare = old }()
	tp := writeTranscript(t, []string{
		`{"type":"event_msg","payload":{"type":"task_started","turn_id":"t1"}}`,
		userItem("t1", "i1", "the person's prompt"),
		agentItem("t1", "m1", "first reply"),
	})
	first := buildCodex(t, map[string]any{
		"session_id": "s", "turn_id": "t1", "transcript_path": tp,
		"cwd": t.TempDir(), "hook_event_name": "Stop", "last_assistant_message": "first reply",
	})
	f, err := os.OpenFile(tp, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString(strings.Join([]string{
		userItem("t1", "i2", hookPromptItem),
		agentItem("t1", "m2", "reply to the mail"),
		`{"type":"event_msg","payload":{"type":"task_complete","turn_id":"t1","last_agent_message":"reply to the mail"}}`,
	}, "\n") + "\n")
	f.Close()
	second := buildCodex(t, map[string]any{
		"session_id": "s", "turn_id": "t1", "transcript_path": tp,
		"cwd": t.TempDir(), "hook_event_name": "Stop", "stop_hook_active": true, "last_assistant_message": "reply to the mail",
	})
	if first.Event.IdempotencyKey != "codex:s:t1" || second.Event.IdempotencyKey != first.Event.IdempotencyKey {
		t.Fatalf("keys %q and %q, want one key", first.Event.IdempotencyKey, second.Event.IdempotencyKey)
	}
	if first.Event.UserRequest != "the person's prompt" || first.Event.AssistantReply != "first reply" {
		t.Fatalf("first Stop: %q / %q", first.Event.UserRequest, first.Event.AssistantReply)
	}
	// The first Stop finds no task_complete: the turn goes on after it.
	if first.Degraded == "" {
		t.Fatal("first Stop: want the wait for task_complete to run out")
	}
	if second.Event.UserRequest != "the person's prompt" {
		t.Fatalf("second Stop: request %q", second.Event.UserRequest)
	}
}
