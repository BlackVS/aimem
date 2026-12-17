// Claude Code adapter: converts a Stop/StopFailure hook payload plus the
// session transcript JSONL into one normalized turn event. Reads the
// transcript file only — never Claude Code's internal state.
package adapter

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"aimem/internal/ident"
	"aimem/internal/msgstore"
	"aimem/internal/schema"
)

// ClaudeHookPayload is the subset of the hook stdin JSON the adapter needs.
type ClaudeHookPayload struct {
	SessionID      string `json:"session_id"`
	TranscriptPath string `json:"transcript_path"`
	CWD            string `json:"cwd"`
	HookEventName  string `json:"hook_event_name"`
	Trigger        string `json:"trigger"` // PreCompact: "manual" | "auto"
}

// transcriptEntry is one line of the session JSONL (lenient subset).
type transcriptEntry struct {
	Type    string `json:"type"`
	UUID    string `json:"uuid"`
	Message struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	} `json:"message"`
}

type contentItem struct {
	Type string `json:"type"`
	Text string `json:"text"`
	Name string `json:"name"` // tool_use
}

// BuildClaudeEvent parses the hook payload and transcript into a Payload.
func BuildClaudeEvent(raw []byte) (*Payload, error) {
	// PowerShell 5.1 pipes prepend a UTF-8 BOM; tolerate it so manual
	// hook invocations on Windows work the same as real ones.
	raw = bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF})
	var hp ClaudeHookPayload
	if err := json.Unmarshal(raw, &hp); err != nil {
		return nil, fmt.Errorf("bad hook payload: %w", err)
	}
	if hp.SessionID == "" || hp.TranscriptPath == "" {
		return nil, errors.New("hook payload missing session_id or transcript_path")
	}
	// The Stop hook can fire before Claude Code flushes the final assistant
	// entry to the transcript; retry briefly until it appears.
	var userReq, reply string
	var tools []string
	var turnID, lastAssistant string
	var degraded string
	deadline := time.Now().Add(TranscriptShare)
	for attempt := range 6 {
		if attempt > 0 {
			if time.Now().Add(250 * time.Millisecond).After(deadline) {
				degraded = "the transcript did not show the reply within its time share"
				break
			}
			time.Sleep(250 * time.Millisecond)
		}
		u, r, t, id, last, err := parseTranscript(hp.TranscriptPath, deadline)
		if errors.Is(err, errShare) {
			// Keep what an earlier, whole read found; with none, the
			// event carries what the payload has.
			degraded = "the transcript read ran out of its time share"
			break
		}
		if err != nil {
			return nil, err
		}
		userReq, reply, tools, turnID, lastAssistant = u, r, t, id, last
		if turnID != "" {
			// On tool-using turns the tool_use entries provide turnID
			// before the final text block is flushed; a Stop hook must
			// also wait for the reply or it journals an empty response.
			// (Failed or compacting turns may legitimately have none.)
			if reply != "" || hp.HookEventName != "Stop" {
				break
			}
			continue
		}
		// PreCompact can fire right after a user prompt (e.g. /compact)
		// opens a turn with no assistant reply yet; anchor to the previous
		// assistant message instead of waiting for one that never comes.
		if hp.HookEventName == "PreCompact" && lastAssistant != "" {
			turnID = lastAssistant
			break
		}
	}
	if turnID == "" {
		turnID = fmt.Sprintf("no-assistant-%d", time.Now().Unix())
	}
	outcome := schema.OutcomeOK
	kind := schema.KindTurn
	switch hp.HookEventName {
	case "StopFailure":
		outcome, kind = schema.OutcomeFailed, schema.KindFailure
	case "PreCompact":
		// Compaction marker: anchored to the last assistant turn so a
		// re-fired hook stays idempotent (one marker per compaction point).
		outcome, kind = schema.OutcomePreCompaction, schema.KindCompactionMarker
		turnID += "-compact"
		userReq = "compaction trigger: " + hp.Trigger
		reply = ""
		tools = nil
	}
	cwd := hp.CWD
	if cwd == "" {
		cwd = "."
	}
	// A session standing in a subdirectory or a linked worktree belongs to
	// the project whose .aimem.json governs it, and its bound files live
	// there too; the branch is still the one checked out where it stands.
	dir := ident.ProjectDir(cwd)
	pid, err := ident.ProjectID(dir)
	if err != nil {
		return nil, err
	}
	return &Payload{
		ProjectID:  pid,
		ProjectDir: dir,
		Degraded:   degraded,
		Event: schema.Event{
			SchemaVersion:  schema.Version,
			IdempotencyKey: "claude-code:" + hp.SessionID + ":" + turnID,
			Client:         "claude-code",
			SessionID:      hp.SessionID,
			TurnID:         turnID,
			Kind:           kind,
			Outcome:        outcome,
			TS:             time.Now().UTC().Format(time.RFC3339),
			UserRequest:    userReq,
			AssistantReply: reply,
			ToolSummary:    tools,
			GitBranch:      ident.GitBranch(cwd),
		},
	}, nil
}

// parseTranscript scans the JSONL for the last completed turn: the last real
// user prompt (string content or text items — tool_result carriers are not
// prompts), the assistant text after it, and the tools used in between. The
// last assistant entry's uuid becomes the stable turn id.
//
// A transcript grows by the whole session while the turn is at its end:
// the read first finds where the last turn starts from the end of the file
// (transcriptTurnStart), then scans forward from there, so its cost
// follows the turn. Both halves stop at the deadline with errShare.
func parseTranscript(path string, deadline time.Time) (userReq, reply string, tools []string, turnID, lastAssistant string, err error) {
	f, err := os.Open(path)
	if err != nil {
		return "", "", nil, "", "", err
	}
	defer f.Close()
	start, err := transcriptTurnStart(f, deadline)
	if err != nil {
		return "", "", nil, "", "", err
	}
	if _, err := f.Seek(start, io.SeekStart); err != nil {
		return "", "", nil, "", "", err
	}
	type turnState struct {
		user   string
		reply  string
		tools  []string
		turnID string
	}
	var cur turnState
	err = forwardLines(f, deadline, func(b []byte) {
		var e transcriptEntry
		if json.Unmarshal(b, &e) != nil {
			return // tolerate unknown/corrupt lines
		}
		switch e.Type {
		case "user":
			if text, isPrompt := promptText(e.Message.Content); isPrompt {
				cur = turnState{user: text} // new turn begins
			}
		case "assistant":
			var items []contentItem
			if json.Unmarshal(e.Message.Content, &items) != nil {
				return
			}
			for _, it := range items {
				switch it.Type {
				case "text":
					if it.Text != "" {
						cur.reply = it.Text // keep last text block of the turn
					}
				case "tool_use":
					if it.Name != "" {
						cur.tools = append(cur.tools, it.Name)
					}
				}
			}
			if e.UUID != "" {
				cur.turnID = e.UUID
				lastAssistant = e.UUID
			}
		}
	})
	if err != nil {
		return "", "", nil, "", "", err
	}
	return cur.user, cur.reply, cur.tools, cur.turnID, lastAssistant, nil
}

// promptText extracts a human prompt from a user entry's content, reporting
// false for tool_result carrier entries.
func promptText(raw json.RawMessage) (string, bool) {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s, s != "" && !isDelivery(s)
	}
	var items []contentItem
	if json.Unmarshal(raw, &items) != nil {
		return "", false
	}
	text := ""
	for _, it := range items {
		switch it.Type {
		case "tool_result":
			return "", false
		case "text":
			if text != "" {
				text += "\n"
			}
			text += it.Text
		}
	}
	return text, text != "" && !isDelivery(text)
}

// stopFeedback is how Claude Code opens the user turn that carries a
// refused stop's reason (lab probe, 2.1.286).
const stopFeedback = "Stop hook feedback:"

// isDelivery reports a user turn that carries the message delivery's
// refused stop: the client's stop-feedback line, a line break, and the
// fixed first line of a delivery from this machine or from the hub as the
// whole next line. Its text is another
// agent's message, never the person's request, so it does not start a
// turn. A person's own prompt is skipped only when its first two lines are
// both lines exactly. The text a delivery puts in at a session's start or
// a new prompt never reaches here: the client records a hook's added
// context as an attachment, not a user turn.
func isDelivery(text string) bool {
	for _, br := range []string{"\n", "\r\n"} {
		for _, opening := range []string{msgstore.DeliveryOpening, msgstore.HubDeliveryOpening} {
			rest, ok := strings.CutPrefix(text, stopFeedback+br+opening)
			if ok && (rest == "" || strings.HasPrefix(rest, "\n") || strings.HasPrefix(rest, "\r\n")) {
				return true
			}
		}
	}
	return false
}

// transcriptTurnStart returns where parseTranscript starts reading: the
// last real user prompt, or, when no assistant entry with a uuid follows
// that prompt yet, the last such assistant entry before it, which
// parseTranscript reports as lastAssistant. A transcript without a prompt
// is read from its start, as before.
func transcriptTurnStart(f *os.File, deadline time.Time) (int64, error) {
	start, sawAssistant := int64(-1), false
	err := scanBack(f, deadline, func(b []byte, off int64) bool {
		var head struct {
			Type string `json:"type"`
			UUID string `json:"uuid"`
		}
		if json.Unmarshal(b, &head) != nil {
			return false
		}
		switch head.Type {
		case "assistant":
			if head.UUID == "" {
				return false
			}
			if start >= 0 {
				start = off
				return true
			}
			sawAssistant = true
		case "user":
			if start >= 0 {
				return false
			}
			var e transcriptEntry
			if json.Unmarshal(b, &e) != nil {
				return false
			}
			if _, isPrompt := promptText(e.Message.Content); isPrompt {
				start = off
				return sawAssistant
			}
		}
		return false
	})
	if err != nil {
		return 0, err
	}
	if start < 0 {
		return 0, nil
	}
	return start, nil
}
